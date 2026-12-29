// INVARIANT(§6.3, §6.11, §6.12)

package io.github.xjogger.fakekomga115.reader.data

import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.Color
import android.graphics.Rect
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadRequest
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadResponseMeta
import io.github.xjogger.fakekomga115.reader.model.PageActionsHelper
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Semaphore
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import tachiyomi.decoder.ImageDecoder
import java.io.BufferedInputStream
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.FileInputStream
import java.io.FileNotFoundException
import java.io.FilterInputStream
import java.io.IOException
import java.io.InputStream
import java.util.UUID
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicReference
import kotlin.coroutines.coroutineContext
import kotlin.math.roundToInt

internal enum class PageHalf {
    FULL, LEFT, RIGHT;

    fun region(width: Int, height: Int): Rect = when (this) {
        FULL -> Rect(0, 0, width, height)
        LEFT -> Rect(0, 0, width / 2, height)
        RIGHT -> Rect(width / 2, 0, width, height)
    }
}

internal data class ExportedPageImage(val bytes: ByteArray, val mimeType: String, val extension: String)

internal data class PageCacheKey(
    val bookId: String,
    val number: Int,
    val lowBw: Boolean,
    val original: Boolean = false,
    val offloadKey: String = "",
)

internal data class PagePinId(
    val bookId: String,
    val pageNumber: Int,
)

internal enum class PageFailureKind {
    NETWORK,
    HTTP,
    DECODE,
    OTHER,
}

internal sealed class PageLoadState {
    data object Idle : PageLoadState()
    data object Loading : PageLoadState()
    data object Ready : PageLoadState()
    data class Failed(
        val kind: PageFailureKind,
        val statusCode: Int? = null,
        val message: String = "",
        val revision: Int = 0,
    ) : PageLoadState()
}

internal data class PrefetchWindowTarget(
    val page: ReaderPage,
    val offloadRequests: List<EinkOffloadRequest> = emptyList(),
)

internal data class PrefetchWindowUpdate(
    val keptPages: Set<Int>,
    val startedPages: Set<Int>,
    val cancelledPages: Set<Int>,
    val skippedFailedPages: Set<Int>,
)

/**
 * Page stream paired with authoritative [EinkOffloadResponseMeta] parsed from actual HTTP headers.
 * For uncached fallback deliveries (`X-MA-Offload-Fallback: 1`), closing the stream cleans up the
 * transient temp file without ever polluting the offload LRU cache (Contract §3.5 & §5.2).
 */
internal class OpenedPageStream(
    val stream: FileInputStream,
    val offloadMeta: EinkOffloadResponseMeta = EinkOffloadResponseMeta.NONE,
    private val duplicator: (() -> OpenedPageStream?)? = null,
    private val onClose: (() -> Unit)? = null,
) : java.io.Closeable {
    private val closed = AtomicBoolean(false)

    val isClosed: Boolean
        get() = closed.get()

    /**
     * Opens an independent [FileInputStream] backed by the same local cached or transient fallback
     * file while keeping [ReaderPageStore]'s reference count intact (zero extra HTTP requests).
     */
    fun duplicate(): OpenedPageStream? {
        if (closed.get()) return null
        return duplicator?.invoke()
    }

    override fun close() {
        if (!closed.compareAndSet(false, true)) return
        try {
            stream.close()
        } finally {
            onClose?.invoke()
        }
    }
}

/** A temporary LRU owned by one reader window. Every fetch stays scoped to its authenticated API. */
internal class ReaderPageStore private constructor(
    cacheDir: File,
    private val sessionCurrent: () -> Boolean,
    private val retryDelay: suspend (Long) -> Unit,
    private val fetchStatus: suspend (String, Int?) -> BookLoadStatus?,
    private val fetchPage: suspend (PageCacheKey, Boolean, (InputStream, Long) -> Unit) -> Unit,
    private val fetchOffloadPage: (suspend (PageCacheKey, EinkOffloadRequest, Boolean, (InputStream, Long, EinkOffloadResponseMeta) -> Unit) -> Unit)?,
    private val maxCacheBytes: Long = MAX_CACHE_BYTES,
) {
    constructor(
        cacheDir: File,
        sessionCurrent: () -> Boolean,
        retryDelay: suspend (Long) -> Unit = { delay(it) },
        fetchStatus: suspend (String, Int?) -> BookLoadStatus? = { _, _ -> null },
        fetchPage: suspend (PageCacheKey, Boolean, (InputStream, Long) -> Unit) -> Unit,
    ) : this(cacheDir, sessionCurrent, retryDelay, fetchStatus, fetchPage, null, MAX_CACHE_BYTES)

    constructor(cacheDir: File, api: ReaderApi) : this(
        cacheDir = cacheDir,
        sessionCurrent = api.session::current,
        retryDelay = { delay(it) },
        fetchStatus = api::loadStatus,
        fetchPage = { key, background, transfer ->
            if (key.original) api.originalImage(key.bookId, key.number, transfer)
            else api.image(key.bookId, key.number, background, key.lowBw, transfer)
        },
        fetchOffloadPage = { key, offloadRequest, background, transfer ->
            api.einkOffloadImage(key.bookId, key.number, background, offloadRequest, transfer)
        },
        maxCacheBytes = MAX_CACHE_BYTES,
    )

    suspend fun loadStatus(book: ReaderBook, page: ReaderPage): BookLoadStatus? = fetchStatus(book.id, page.number)

    @Volatile var lowBandwidth = false
    @Volatile internal var beforeStartInFlightForTest: (suspend () -> Unit)? = null

    private val directory = createTempPageDir(cacheDir)
    private data class Cached(
        val file: File,
        val bytes: Long,
        val offloadMeta: EinkOffloadResponseMeta? = null,
    )
    private class UncachedDelivery(
        val file: File,
        val meta: EinkOffloadResponseMeta,
        var pendingOpens: Int,
        var openStreams: Int = 0,
    )
    private class InFlightDownload(
        val key: PageCacheKey,
        val page: ReaderPage,
        val revision: Int,
        initialBackground: Boolean,
        val offloadRequest: EinkOffloadRequest? = null,
    ) {
        var foregroundWaiters: Int = if (initialBackground) 0 else 1
        var backgroundWaiters: Int = if (initialBackground) 1 else 0
        val promoted = CompletableDeferred<Unit>().apply {
            if (!initialBackground) complete(Unit)
        }
        val result = CompletableDeferred<Unit>()
        @Volatile var hasForeground: Boolean = !initialBackground
        var uncachedDelivery: UncachedDelivery? = null
        lateinit var job: Job
    }

    private class WaiterSignalForTest(
        val key: PageCacheKey,
        val background: Boolean,
        val attached: CompletableDeferred<Unit> = CompletableDeferred(),
    )

    private data class WindowPrefetchKey(
        val bookId: String,
        val pageNumber: Int,
        val lowBw: Boolean,
        val offloadKey: String,
    )

    private data class WindowPrefetchEntry(
        val book: ReaderBook,
        val page: ReaderPage,
        val offloadRequest: EinkOffloadRequest?,
    )

    private val storeScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private val files = LinkedHashMap<PageCacheKey, Cached>(16, 0.75f, true)
    private val inFlight = mutableMapOf<PageCacheKey, InFlightDownload>()
    private val pinnedRefCounts = mutableMapOf<PagePinId, Int>()
    private val pageStates = mutableMapOf<PagePinId, PageLoadState>()
    private val windowActiveJobs = linkedMapOf<WindowPrefetchKey, Job>()
    private val windowQueuedTargets = linkedMapOf<WindowPrefetchKey, WindowPrefetchEntry>()
    private val waiterSignalsForTest = mutableListOf<WaiterSignalForTest>()
    private val visibleFetches = Semaphore(3)
    private val backgroundFetches = Semaphore(1)
    private var bytes = 0L
    private var closed = false

    val hasActivePrefetchWindow: Boolean
        get() = synchronized(files) {
            windowQueuedTargets.isNotEmpty() || windowActiveJobs.values.any { it.isActive }
        }

    fun pinPage(bookId: String, pageNumber: Int) {
        if (bookId.isEmpty() || pageNumber <= 0) return
        synchronized(files) {
            val id = PagePinId(bookId, pageNumber)
            pinnedRefCounts[id] = (pinnedRefCounts[id] ?: 0) + 1
        }
    }

    fun pinPage(book: ReaderBook, pageNumber: Int) = pinPage(book.id, pageNumber)

    fun unpinPage(bookId: String, pageNumber: Int) {
        if (bookId.isEmpty() || pageNumber <= 0) return
        synchronized(files) {
            val id = PagePinId(bookId, pageNumber)
            val current = pinnedRefCounts[id] ?: return
            if (current <= 1) {
                pinnedRefCounts.remove(id)
                if (!closed && bytes > maxCacheBytes) {
                    trim(maxCacheBytes)
                }
            } else {
                pinnedRefCounts[id] = current - 1
            }
        }
    }

    fun unpinPage(book: ReaderBook, pageNumber: Int) = unpinPage(book.id, pageNumber)

    fun isPagePinned(bookId: String, pageNumber: Int): Boolean = synchronized(files) {
        isPagePinnedLocked(bookId, pageNumber)
    }

    fun pinnedRefCount(bookId: String, pageNumber: Int): Int = synchronized(files) {
        pinnedRefCounts[PagePinId(bookId, pageNumber)] ?: 0
    }

    fun hasCached(
        book: ReaderBook,
        page: ReaderPage,
        lowBw: Boolean = lowBandwidth,
        offloadRequest: EinkOffloadRequest? = null,
    ): Boolean = synchronized(files) {
        if (closed || !sessionCurrent()) return@synchronized false
        val key = PageCacheKey(
            bookId = book.id,
            number = page.number,
            lowBw = offloadRequest == null && lowBw,
            original = false,
            offloadKey = offloadRequest?.canonicalKey().orEmpty(),
        )
        files.containsKey(key)
    }

    fun pageState(bookId: String, pageNumber: Int): PageLoadState = synchronized(files) {
        pageStates[PagePinId(bookId, pageNumber)] ?: PageLoadState.Idle
    }

    fun markPageFailed(bookId: String, pageNumber: Int, error: Throwable, revision: Int = 0) {
        if (bookId.isEmpty() || pageNumber <= 0 || error is CancellationException) return
        synchronized(files) {
            pageStates[PagePinId(bookId, pageNumber)] = classifyPageFailure(error, revision)
        }
    }

    fun clearPageFailure(bookId: String, pageNumber: Int) {
        if (bookId.isEmpty() || pageNumber <= 0) return
        synchronized(files) {
            val id = PagePinId(bookId, pageNumber)
            if (pageStates[id] is PageLoadState.Failed) {
                pageStates.remove(id)
            }
        }
    }

    fun clearFailuresOutsideWindow(bookId: String, keepPages: Set<Int>) {
        if (bookId.isEmpty()) return
        synchronized(files) {
            clearFailuresOutsideWindowLocked(bookId, keepPages)
        }
    }

    /**
     * Evicts unpinned cached page files under system memory pressure while strictly sparing
     * currently visible pages with positive pin refcounts.
     */
    fun trimMemory(aggressive: Boolean = false) {
        synchronized(files) {
            if (closed) return
            val target = if (aggressive) 0L else (maxCacheBytes / 4L).coerceAtLeast(0L)
            trim(target)
        }
    }

    /**
     * Updates the sliding prefetch window atomically:
     * - Cancels ONLY in-flight prefetch jobs that slid outside the new window.
     * - Preserves and reuses overlapping in-flight jobs without duplicate HTTP fetches.
     * - Strictly skips pages in [PageLoadState.Failed] while resident in the current window.
     */
    fun updatePrefetchWindow(
        book: ReaderBook,
        targets: List<PrefetchWindowTarget>,
        activeWindowPages: Set<Int>? = null,
    ): PrefetchWindowUpdate {
        val keptPages = linkedSetOf<Int>()
        val startedPages = linkedSetOf<Int>()
        val cancelledPages = linkedSetOf<Int>()
        val skippedFailedPages = linkedSetOf<Int>()
        val jobsToCancel = ArrayList<Job>()
        val jobsToStart = ArrayList<Job>()

        synchronized(files) {
            if (closed || !sessionCurrent()) {
                windowActiveJobs.forEach { (k, job) ->
                    cancelledPages.add(k.pageNumber)
                    jobsToCancel.add(job)
                }
                windowActiveJobs.clear()
                windowQueuedTargets.keys.forEach { cancelledPages.add(it.pageNumber) }
                windowQueuedTargets.clear()
            } else {
                val keepFailurePages = linkedSetOf<Int>()
                if (activeWindowPages != null) {
                    keepFailurePages.addAll(activeWindowPages)
                } else {
                    for (t in targets) keepFailurePages.add(t.page.number)
                }
                for ((pinId, count) in pinnedRefCounts) {
                    if (pinId.bookId == book.id && count > 0) {
                        keepFailurePages.add(pinId.pageNumber)
                    }
                }
                clearFailuresOutsideWindowLocked(book.id, keepFailurePages)

                val desired = linkedMapOf<WindowPrefetchKey, WindowPrefetchEntry>()
                val currentLowBw = lowBandwidth
                for (target in targets) {
                    val pinId = PagePinId(book.id, target.page.number)
                    if (pageStates[pinId] is PageLoadState.Failed) {
                        skippedFailedPages.add(target.page.number)
                        continue
                    }
                    if (target.offloadRequests.isNotEmpty() && fetchOffloadPage != null) {
                        for (req in target.offloadRequests) {
                            val wKey = WindowPrefetchKey(
                                bookId = book.id,
                                pageNumber = target.page.number,
                                lowBw = false,
                                offloadKey = req.canonicalKey(),
                            )
                            if (!desired.containsKey(wKey)) desired[wKey] = WindowPrefetchEntry(book, target.page, req)
                        }
                    } else {
                        val wKey = WindowPrefetchKey(
                            bookId = book.id,
                            pageNumber = target.page.number,
                            lowBw = currentLowBw,
                            offloadKey = "",
                        )
                        if (!desired.containsKey(wKey)) desired[wKey] = WindowPrefetchEntry(book, target.page, null)
                    }
                }

                // Cancel ONLY in-flight or queued targets that slid outside the new window.
                val activeIter = windowActiveJobs.entries.iterator()
                while (activeIter.hasNext()) {
                    val (wKey, job) = activeIter.next()
                    if (wKey !in desired) {
                        jobsToCancel.add(job)
                        cancelledPages.add(wKey.pageNumber)
                        activeIter.remove()
                    }
                }
                val previousQueuedKeys = windowQueuedTargets.keys.toSet()
                for (oldKey in previousQueuedKeys) {
                    if (oldKey !in desired) {
                        cancelledPages.add(oldKey.pageNumber)
                    }
                }
                windowQueuedTargets.clear()

                // Preserve active/cached/already-queued overlap pages and enqueue only newly entered targets
                // in strict priority order.
                for ((wKey, entry) in desired) {
                    val activeJob = windowActiveJobs[wKey]
                    val cacheKey = PageCacheKey(
                        bookId = wKey.bookId,
                        number = wKey.pageNumber,
                        lowBw = wKey.lowBw,
                        original = false,
                        offloadKey = wKey.offloadKey,
                    )
                    when {
                        activeJob != null && activeJob.isActive -> {
                            keptPages.add(wKey.pageNumber)
                        }
                        files.containsKey(cacheKey) -> {
                            keptPages.add(wKey.pageNumber)
                        }
                        wKey in previousQueuedKeys -> {
                            keptPages.add(wKey.pageNumber)
                            windowQueuedTargets[wKey] = entry
                        }
                        else -> {
                            startedPages.add(wKey.pageNumber)
                            windowQueuedTargets[wKey] = entry
                        }
                    }
                }

                pumpPrefetchWindowLocked(jobsToStart)
            }
        }

        for (job in jobsToCancel) {
            job.cancel()
        }
        for (job in jobsToStart) {
            job.start()
        }
        return PrefetchWindowUpdate(
            keptPages = keptPages,
            startedPages = startedPages,
            cancelledPages = cancelledPages,
            skippedFailedPages = skippedFailedPages,
        )
    }

    private fun pumpPrefetchWindowLocked(jobsToStart: MutableList<Job>) {
        if (closed || !sessionCurrent() || windowActiveJobs.isNotEmpty()) return
        val iter = windowQueuedTargets.entries.iterator()
        while (iter.hasNext()) {
            val (wKey, entry) = iter.next()
            iter.remove()
            if (pageStates[PagePinId(wKey.bookId, wKey.pageNumber)] is PageLoadState.Failed) continue
            val cacheKey = PageCacheKey(
                bookId = wKey.bookId,
                number = wKey.pageNumber,
                lowBw = wKey.lowBw,
                original = false,
                offloadKey = wKey.offloadKey,
            )
            if (files.containsKey(cacheKey)) continue
            lateinit var job: Job
            job = storeScope.launch(start = CoroutineStart.LAZY) {
                try {
                    if (entry.offloadRequest != null) {
                        prefetchWithOffload(entry.book, entry.page, entry.offloadRequest)
                    } else {
                        prefetch(entry.book, entry.page)
                    }
                } catch (cancel: CancellationException) {
                    throw cancel
                } catch (_: Throwable) {
                    // Failure state already recorded; never retry implicitly while resident in window.
                } finally {
                    val nextJobs = ArrayList<Job>(1)
                    synchronized(files) {
                        if (windowActiveJobs[wKey] === job) {
                            windowActiveJobs.remove(wKey)
                        }
                        pumpPrefetchWindowLocked(nextJobs)
                    }
                    for (next in nextJobs) next.start()
                }
            }
            windowActiveJobs[wKey] = job
            jobsToStart.add(job)
            return
        }
    }

    fun cancelPrefetchWindow(bookId: String? = null) {
        val jobsToCancel = synchronized(files) {
            val cancelled = ArrayList<Job>()
            val activeIter = windowActiveJobs.entries.iterator()
            while (activeIter.hasNext()) {
                val (key, job) = activeIter.next()
                if (bookId == null || key.bookId == bookId) {
                    cancelled.add(job)
                    activeIter.remove()
                }
            }
            val queueIter = windowQueuedTargets.entries.iterator()
            while (queueIter.hasNext()) {
                val (key, _) = queueIter.next()
                if (bookId == null || key.bookId == bookId) {
                    queueIter.remove()
                }
            }
            cancelled
        }
        for (job in jobsToCancel) {
            job.cancel()
        }
    }

    private fun isPagePinnedLocked(bookId: String, pageNumber: Int): Boolean =
        (pinnedRefCounts[PagePinId(bookId, pageNumber)] ?: 0) > 0

    private fun clearFailuresOutsideWindowLocked(bookId: String, keepPages: Set<Int>) {
        val iter = pageStates.entries.iterator()
        while (iter.hasNext()) {
            val (pinId, state) = iter.next()
            if (pinId.bookId == bookId && state is PageLoadState.Failed && pinId.pageNumber !in keepPages) {
                iter.remove()
            }
        }
    }

    init {
        PageActionsHelper.pruneSharedPages(cacheDir)
        if (pruneOldDirectories.compareAndSet(false, true)) {
            cacheDir.listFiles { file -> file.name.startsWith("reader-pages-") }
                ?.filter { it != directory }?.forEach { it.deleteRecursively() }
        }
    }

    suspend fun open(book: ReaderBook, page: ReaderPage): InputStream = openFile(book, page)

    /**
     * Opens a page optionally using `eink_offload_v1`.
     * - When [offloadRequest] is `null` or offload transport is unavailable, opens the regular page stream
     *   with [EinkOffloadResponseMeta.NONE].
     * - When [offloadRequest] is non-null, isolates memory/disk cache keys by [EinkOffloadRequest.canonicalKey],
     *   propagates `X-MA-Orig-Size` to [ReaderPage.size] for cold spread/webtoon detection, and refuses to
     *   cache `X-MA-Offload-Fallback: 1` responses while seamlessly returning the original bytes to caller.
     */
    suspend fun openWithOffload(
        book: ReaderBook,
        page: ReaderPage,
        offloadRequest: EinkOffloadRequest?,
        background: Boolean = false,
    ): OpenedPageStream = openFileWithMeta(
        book = book,
        page = page,
        background = background,
        original = false,
        offloadRequest = offloadRequest.takeIf { fetchOffloadPage != null },
    )

    suspend fun prefetchWithOffload(
        book: ReaderBook,
        page: ReaderPage,
        offloadRequest: EinkOffloadRequest?,
    ) {
        openWithOffload(book, page, offloadRequest, background = true).close()
    }

    suspend fun <T> readWithOffload(
        book: ReaderBook,
        page: ReaderPage,
        offloadRequest: EinkOffloadRequest?,
        background: Boolean = false,
        consume: (FileInputStream, EinkOffloadResponseMeta) -> T,
    ): T = openWithOffload(book, page, offloadRequest, background).use { opened ->
        withContext(if (background) backgroundDecodes else visibleDecodes) {
            consume(opened.stream, opened.offloadMeta)
        }
    }

    fun cachedOffloadMeta(
        book: ReaderBook,
        page: ReaderPage,
        offloadRequest: EinkOffloadRequest,
    ): EinkOffloadResponseMeta? = synchronized(files) {
        if (closed || !sessionCurrent()) return@synchronized null
        val key = PageCacheKey(
            bookId = book.id,
            number = page.number,
            lowBw = false,
            original = false,
            offloadKey = offloadRequest.canonicalKey(),
        )
        files[key]?.offloadMeta
    }

    fun hasCachedOffload(
        book: ReaderBook,
        page: ReaderPage,
        offloadRequest: EinkOffloadRequest,
    ): Boolean = synchronized(files) {
        if (closed || !sessionCurrent()) return@synchronized false
        val key = PageCacheKey(
            bookId = book.id,
            number = page.number,
            lowBw = false,
            original = false,
            offloadKey = offloadRequest.canonicalKey(),
        )
        files.containsKey(key)
    }

    fun clearOffloadCache() {
        val jobsToCancel = synchronized(files) {
            val fileIter = files.entries.iterator()
            while (fileIter.hasNext()) {
                val (key, entry) = fileIter.next()
                if (key.offloadKey.isNotEmpty()) {
                    bytes -= entry.bytes
                    entry.file.delete()
                    fileIter.remove()
                }
            }
            val cancelled = ArrayList<Job>()
            val flightIter = inFlight.entries.iterator()
            while (flightIter.hasNext()) {
                val (key, entry) = flightIter.next()
                if (key.offloadKey.isNotEmpty()) {
                    cancelled.add(entry.job)
                    flightIter.remove()
                }
            }
            val activeIter = windowActiveJobs.entries.iterator()
            while (activeIter.hasNext()) {
                val (key, job) = activeIter.next()
                if (key.offloadKey.isNotEmpty()) {
                    cancelled.add(job)
                    activeIter.remove()
                }
            }
            val queueIter = windowQueuedTargets.entries.iterator()
            while (queueIter.hasNext()) {
                val (key, _) = queueIter.next()
                if (key.offloadKey.isNotEmpty()) {
                    queueIter.remove()
                }
            }
            cancelled
        }
        for (job in jobsToCancel) {
            job.cancel()
        }
    }

    /**
     * Pure local-cache read-only lookup for already-committed disk files.
     * Immediately returns `null` on cache miss, closed store, or inactive session without
     * ever invoking [fetchPage] or creating/awaiting [inFlight] downloads.
     */
    suspend fun openCachedOnly(
        book: ReaderBook,
        page: ReaderPage,
        fallbackToRegular: Boolean = false,
    ): InputStream? {
        val pending = AtomicReference<InputStream?>(null)
        return try {
            withContext(Dispatchers.IO) {
                val stream = synchronized(files) {
                    if (closed || !sessionCurrent()) return@synchronized null
                    val currentLowBw = lowBandwidth
                    val primaryKey = PageCacheKey(book.id, page.number, lowBw = currentLowBw)
                    cachedStreamLocked(primaryKey)?.let { return@synchronized it }
                    if (fallbackToRegular && currentLowBw) {
                        val regularKey = PageCacheKey(book.id, page.number, lowBw = false)
                        cachedStreamLocked(regularKey)?.let { return@synchronized it }
                    }
                    null
                }
                if (stream != null) {
                    pending.getAndSet(stream)?.let { stale -> runCatching { stale.close() } }
                }
            }
            pending.getAndSet(null)
        } finally {
            pending.getAndSet(null)?.let { leaked -> runCatching { leaked.close() } }
        }
    }

    suspend fun prefetch(book: ReaderBook, page: ReaderPage) {
        openFile(book, page, background = true).close()
    }

    suspend fun detectWebtoon(
        book: ReaderBook,
        pages: List<ReaderPage>,
        offloadRequestForPage: ((ReaderPage) -> EinkOffloadRequest?)? = null,
    ): Boolean {
        var tallPages = 0
        for (page in pages.take(5)) {
            val ratio = try {
                probeSize(book, page, offloadRequestForPage?.invoke(page))?.ratio
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (_: Exception) {
                null
            } catch (_: LinkageError) {
                null
            } catch (_: OutOfMemoryError) {
                null
            }
            if (ratio != null) {
                if (ratio >= 3.5f) return true
                if (ratio >= 2.5f && ++tallPages >= 2) return true
            }
        }
        return false
    }

    private suspend fun probeSize(
        book: ReaderBook,
        page: ReaderPage,
        offloadRequest: EinkOffloadRequest? = null,
    ): PageSize? {
        page.size?.let { return it }
        if (offloadRequest != null && fetchOffloadPage != null) {
            return openWithOffload(book, page, offloadRequest, background = true).use { opened ->
                opened.offloadMeta.origSize?.also { page.size = it }
                    ?: withContext(backgroundDecodes) {
                        resolvePageSizeFromStream(page, opened.stream, opened.offloadMeta)
                    }
            }
        }
        return withPageStream(book, page, background = true, consume = ::imageBounds)
    }

    suspend fun evict(book: ReaderBook, page: ReaderPage) {
        withContext(Dispatchers.IO) {
            page.inspectLock.withLock {
                val cancelledJobs = synchronized(files) {
                    page.cacheRevision++
                    val cancelled = ArrayList<Job>()
                    val flightIter = inFlight.entries.iterator()
                    while (flightIter.hasNext()) {
                        val (key, active) = flightIter.next()
                        if (key.bookId == book.id && key.number == page.number) {
                            cancelled.add(active.job)
                            flightIter.remove()
                        }
                    }
                    val activeIter = windowActiveJobs.entries.iterator()
                    while (activeIter.hasNext()) {
                        val (key, job) = activeIter.next()
                        if (key.bookId == book.id && key.pageNumber == page.number) {
                            cancelled.add(job)
                            activeIter.remove()
                        }
                    }
                    val queueIter = windowQueuedTargets.entries.iterator()
                    while (queueIter.hasNext()) {
                        val (key, _) = queueIter.next()
                        if (key.bookId == book.id && key.pageNumber == page.number) {
                            queueIter.remove()
                        }
                    }
                    pageStates.remove(PagePinId(book.id, page.number))
                    val fileIter = files.entries.iterator()
                    while (fileIter.hasNext()) {
                        val (key, entry) = fileIter.next()
                        if (key.bookId == book.id && key.number == page.number) {
                            bytes -= entry.bytes
                            entry.file.delete()
                            fileIter.remove()
                        }
                    }
                    page.transfer.value = null
                    page.size = null
                    page.splitRegions.clear()
                    cancelled
                }
                for (job in cancelledJobs) {
                    job.cancel()
                }
            }
        }
    }

    suspend fun size(
        book: ReaderBook,
        page: ReaderPage,
        background: Boolean = false,
        offloadRequest: EinkOffloadRequest? = null,
    ): PageSize =
        page.inspectLock.withLock {
            page.size?.let { return it }
            val size = if (offloadRequest != null && fetchOffloadPage != null) {
                openWithOffload(book, page, offloadRequest, background = background).use { opened ->
                    opened.offloadMeta.origSize?.also { page.size = it }
                        ?: withContext(if (background) backgroundDecodes else visibleDecodes) {
                            resolvePageSizeFromStream(page, opened.stream, opened.offloadMeta)
                        }
                } ?: throw IOException("Unsupported image")
            } else {
                withPageStream(book, page, background = background, consume = ::imageBounds)
                    ?: withPageStream(book, page, background = background) { stream ->
                        val decoder = ImageDecoder.newInstance(stream) ?: throw IOException("Unsupported image")
                        try {
                            if (decoder.width <= 0 || decoder.height <= 0) throw IOException("Invalid image dimensions")
                            PageSize(decoder.width, decoder.height)
                        } finally {
                            decoder.recycle()
                        }
                    }
            }
            size.also { page.size = it }
        }

    /**
     * Resolves and backfills [ReaderPage.size] from `X-MA-Orig-Size` or, if absent (such as
     * `X-MA-Offload-Fallback: 1`), decodes bounds from the already-open [FileInputStream] and
     * rewinds `channel.position(startPos)` with zero extra HTTP requests.
     */
    internal fun resolvePageSizeFromStream(
        page: ReaderPage,
        stream: FileInputStream,
        meta: EinkOffloadResponseMeta,
    ): PageSize? {
        page.size?.let { return it }
        meta.origSize?.let {
            page.size = it
            return it
        }
        val startPos = stream.channel.position()
        val nonClosing = object : FilterInputStream(stream) {
            override fun close() {}
        }
        val decoded = try {
            imageBounds(nonClosing) ?: run {
                stream.channel.position(startPos)
                val decoder = try {
                    ImageDecoder.newInstance(nonClosing, false)
                } catch (_: LinkageError) {
                    null
                }
                if (decoder != null) {
                    try {
                        if (decoder.width > 0 && decoder.height > 0) PageSize(decoder.width, decoder.height) else null
                    } finally {
                        decoder.recycle()
                    }
                } else {
                    null
                }
            }
        } finally {
            stream.channel.position(startPos)
        }
        if (decoded != null) {
            page.size = decoded
        }
        return decoded
    }

    private fun imageBounds(stream: InputStream): PageSize? {
        val options = BitmapFactory.Options().apply { inJustDecodeBounds = true }
        BitmapFactory.decodeStream(stream, null, options)
        return if (options.outWidth > 0 && options.outHeight > 0) PageSize(options.outWidth, options.outHeight) else null
    }

    suspend fun splitRegion(book: ReaderBook, page: ReaderPage, half: PageHalf, cropBorders: Boolean): Rect =
        page.inspectLock.withLock {
            val key = half to cropBorders
            val region = page.splitRegions[key] ?: run {
                // The reader may be displaying a low-bandwidth rendition with different pixel dimensions.
                val raw = if (cropBorders) null else read(book, page, ::imageBounds)
                raw?.let { half.region(it.width, it.height) } ?: read(book, page) { stream ->
                    val decoder = ImageDecoder.newInstance(stream) ?: throw IOException("Unsupported image")
                    try {
                        pageImageRegion(decoder, half, cropBorders)
                    } finally {
                        decoder.recycle()
                    }
                }
            }.also { page.splitRegions[key] = it }
            Rect(region)
        }

    suspend fun <T> read(book: ReaderBook, page: ReaderPage, consume: (InputStream) -> T): T =
        withPageStream(book, page, consume = consume)

    suspend fun exportImage(
        book: ReaderBook,
        page: ReaderPage,
        half: PageHalf = PageHalf.FULL,
        cropBorders: Boolean = false,
        forCover: Boolean = false,
    ): ExportedPageImage = openFile(book, page, original = true).use { input ->
        withContext(visibleDecodes) { export(input, half, cropBorders, forCover) }
    }.also {
        if (!sessionCurrent()) throw ReaderHttpError(409, "USER_CONTEXT_MISMATCH")
    }

    private fun export(input: FileInputStream, half: PageHalf, cropBorders: Boolean, forCover: Boolean): ExportedPageImage {
        var stream = input.buffered()
        if (half == PageHalf.FULL && !cropBorders && (!forCover || input.channel.size() <= MAX_ORIGINAL_COVER_BYTES)) {
            val extension = imageExtension(stream)
            if (extension != null) {
                val original = stream.readBytes()
                if (!forCover || fitsCover(original)) {
                    val mimeType = if (extension == "jpg") "image/jpeg" else "image/$extension"
                    return ExportedPageImage(original, mimeType, extension)
                }
                input.channel.position(0)
                stream = input.buffered()
            }
        }
        val decoder = ImageDecoder.newInstance(stream, cropBorders && half == PageHalf.FULL) ?: throw IOException("Unsupported image")
        try {
            val region = pageImageRegion(decoder, half, cropBorders)
            if (region.isEmpty) throw IOException("Invalid page dimensions")
            val maxDimension = maxOf(region.width(), region.height())
            var sample = 1
            while (region.width().toLong() * region.height() / sample / sample > MAX_EXPORT_PIXELS ||
                (forCover && maxDimension / sample > 2 * MAX_COVER_DIMENSION)
            ) sample *= 2
            val bitmap = decoder.decode(region, sample) ?: throw IOException("Unable to decode page")
            try {
                if (forCover) return encodeCover(bitmap, region)
                val output = ByteArrayOutputStream()
                val png = bitmap.hasAlpha()
                val format = if (png) Bitmap.CompressFormat.PNG else Bitmap.CompressFormat.JPEG
                if (!bitmap.compress(format, 95, output)) throw IOException("Unable to encode page")
                return ExportedPageImage(output.toByteArray(), if (png) "image/png" else "image/jpeg", if (png) "png" else "jpg")
            } finally {
                bitmap.recycle()
            }
        } finally {
            decoder.recycle()
        }
    }

    private fun imageExtension(stream: BufferedInputStream): String? {
        stream.mark(12)
        val header = ByteArray(12)
        var length = 0
        while (length < header.size) {
            val count = stream.read(header, length, header.size - length)
            if (count == -1) break
            length += count
        }
        stream.reset()
        return when {
            length >= 3 && header[0] == 0xff.toByte() && header[1] == 0xd8.toByte() &&
                header[2] == 0xff.toByte() -> "jpg"
            length >= 8 && header.copyOf(8).contentEquals(PNG_HEADER) -> "png"
            length >= 12 && String(header, 0, 4, Charsets.US_ASCII) == "RIFF" &&
                String(header, 8, 4, Charsets.US_ASCII) == "WEBP" -> "webp"
            length >= 6 && String(header, 0, 6, Charsets.US_ASCII) in listOf("GIF87a", "GIF89a") -> "gif"
            else -> null
        }
    }

    private fun fitsCover(original: ByteArray): Boolean {
        val options = BitmapFactory.Options().apply { inJustDecodeBounds = true }
        BitmapFactory.decodeByteArray(original, 0, original.size, options)
        return options.outWidth in 1..MAX_COVER_DIMENSION && options.outHeight in 1..MAX_COVER_DIMENSION
    }

    private fun encodeCover(bitmap: Bitmap, region: Rect): ExportedPageImage {
        val maxDimension = maxOf(region.width(), region.height())
        var limit = minOf(MAX_COVER_DIMENSION, maxOf(bitmap.width, bitmap.height))
        val output = ByteArrayOutputStream()
        while (true) {
            val scale = minOf(1.0, limit.toDouble() / maxDimension)
            val width = (region.width() * scale).roundToInt().coerceAtLeast(1)
            val height = (region.height() * scale).roundToInt().coerceAtLeast(1)
            val scaled = Bitmap.createScaledBitmap(bitmap, width, height, true)
            try {
                for (quality in intArrayOf(90, 80)) {
                    output.reset()
                    if (!scaled.compress(Bitmap.CompressFormat.JPEG, quality, output)) {
                        throw IOException("Unable to encode cover")
                    }
                    if (output.size() < MAX_COVER_BYTES) {
                        return ExportedPageImage(output.toByteArray(), "image/jpeg", "jpg")
                    }
                }
            } finally {
                if (scaled !== bitmap) scaled.recycle()
            }
            if (limit == 1) throw IOException("Cover exceeds upload limit")
            limit /= 2
        }
    }

    suspend fun edgeColor(book: ReaderBook, page: ReaderPage, half: PageHalf, cropBorders: Boolean): Int? {
        val sampled = if (cropBorders) null else read(book, page) { stream ->
            val options = BitmapFactory.Options().apply { inSampleSize = 16 }
            val bitmap = BitmapFactory.decodeStream(stream, null, options) ?: return@read null
            try {
                val region = half.region(bitmap.width, bitmap.height)
                if (region.isEmpty) return@read null
                averageColor(intArrayOf(
                    bitmap.getPixel(region.left, region.top), bitmap.getPixel(region.right - 1, region.top),
                    bitmap.getPixel(region.left, region.bottom - 1), bitmap.getPixel(region.right - 1, region.bottom - 1),
                ))
            } finally {
                bitmap.recycle()
            }
        }
        return sampled ?: read(book, page) { stream ->
            val decoder = ImageDecoder.newInstance(stream, cropBorders && half == PageHalf.FULL) ?: return@read null
            try {
                val bounds = pageImageRegion(decoder, half, cropBorders)
                if (bounds.isEmpty) return@read null
                val width = minOf(bounds.width(), 16)
                val height = minOf(bounds.height(), 16)
                val pixels = IntArray(4)
                for (index in pixels.indices) {
                    val left = if (index % 2 == 0) bounds.left else bounds.right - width
                    val top = if (index < 2) bounds.top else bounds.bottom - height
                    val corner = decoder.decode(Rect(left, top, left + width, top + height)) ?: continue
                    try {
                        pixels[index] = corner.getPixel(corner.width / 2, corner.height / 2)
                    } finally {
                        corner.recycle()
                    }
                }
                averageColor(pixels)
            } finally {
                decoder.recycle()
            }
        }
    }

    private fun averageColor(pixels: IntArray): Int? {
        val opaque = pixels.filter { Color.alpha(it) >= 128 }
        if (opaque.isEmpty()) return null
        return Color.rgb(
            opaque.sumOf(Color::red) / opaque.size,
            opaque.sumOf(Color::green) / opaque.size,
            opaque.sumOf(Color::blue) / opaque.size,
        )
    }

    private suspend fun <T> withPageStream(
        book: ReaderBook, page: ReaderPage, background: Boolean = false, consume: (FileInputStream) -> T,
    ): T = openFile(book, page, background).use { input ->
        withContext(if (background) backgroundDecodes else visibleDecodes) { consume(input) }
    }

    private suspend fun openFile(
        book: ReaderBook, page: ReaderPage, background: Boolean = false, original: Boolean = false,
    ): FileInputStream = openFileWithMeta(book, page, background, original, offloadRequest = null).stream

    private suspend fun openFileWithMeta(
        book: ReaderBook,
        page: ReaderPage,
        background: Boolean = false,
        original: Boolean = false,
        offloadRequest: EinkOffloadRequest? = null,
    ): OpenedPageStream {
        val activeOffload = if (!original) offloadRequest else null
        val key = PageCacheKey(
            bookId = book.id,
            number = page.number,
            lowBw = !original && activeOffload == null && lowBandwidth,
            original = original,
            offloadKey = activeOffload?.canonicalKey().orEmpty(),
        )
        var opened: OpenedPageStream? = null
        try {
            return withContext(Dispatchers.IO) {
                while (true) {
                    coroutineContext.ensureActive()
                    val streamOrDownload: Any = synchronized(files) {
                        checkOpen()
                        cachedOpenedStreamLocked(key)?.let { hit ->
                            val origSize = hit.offloadMeta.origSize
                            if (origSize != null && page.size == null) {
                                page.size = origSize
                            }
                            return@synchronized hit
                        }
                        val existing = inFlight[key]
                        if (existing != null && existing.revision == page.cacheRevision) {
                            if (background) {
                                existing.backgroundWaiters++
                            } else {
                                existing.foregroundWaiters++
                                existing.hasForeground = true
                                existing.promoted.complete(Unit)
                            }
                            notifyWaiterAttachedForTestLocked(key, background)
                            existing
                        } else {
                            val created = InFlightDownload(
                                key = key,
                                page = page,
                                revision = page.cacheRevision,
                                initialBackground = background,
                                offloadRequest = activeOffload,
                            )
                            // Singleflight per-page HTTP deduplication: LAZY start + invokeOnCompletion
                            // guarantees cancelling a prefetch waiter never hangs or aborts an active display page.
                            created.job = storeScope.launch(start = CoroutineStart.LAZY) {
                                runDownload(created)
                            }
                            created.job.invokeOnCompletion { cause ->
                                if (!created.result.isCompleted) {
                                    created.result.completeExceptionally(
                                        cause ?: CancellationException("Page download cancelled"),
                                    )
                                }
                            }
                            inFlight[key] = created
                            notifyWaiterAttachedForTestLocked(key, background)
                            created
                        }
                    }
                    if (streamOrDownload is OpenedPageStream) {
                        return@withContext streamOrDownload.also { opened = it }
                    }
                    val entry = streamOrDownload as InFlightDownload
                    beforeStartInFlightForTest?.invoke()
                    entry.job.start()
                    var completed = false
                    var consumedUncached = false
                    try {
                        entry.result.await()
                        completed = true
                    } finally {
                        val jobToCancel = synchronized(files) {
                            if (background) {
                                entry.backgroundWaiters = (entry.backgroundWaiters - 1).coerceAtLeast(0)
                            } else {
                                entry.foregroundWaiters = (entry.foregroundWaiters - 1).coerceAtLeast(0)
                            }
                            if (entry.foregroundWaiters == 0) {
                                entry.hasForeground = false
                            }
                            if (!completed) {
                                val uncached = entry.uncachedDelivery
                                if (uncached != null && !consumedUncached) {
                                    uncached.pendingOpens = (uncached.pendingOpens - 1).coerceAtLeast(0)
                                    if (uncached.pendingOpens == 0 && uncached.openStreams == 0) {
                                        uncached.file.delete()
                                    }
                                }
                            }
                            if (!completed && entry.foregroundWaiters == 0 && entry.backgroundWaiters == 0) {
                                if (inFlight[key] === entry) inFlight.remove(key)
                                entry.job
                            } else {
                                null
                            }
                        }
                        if (jobToCancel != null) {
                            withContext(NonCancellable) {
                                jobToCancel.cancelAndJoin()
                            }
                        }
                    }
                    val delivered = synchronized(files) {
                        val uncached = entry.uncachedDelivery
                        if (uncached != null) {
                            consumedUncached = true
                            uncached.pendingOpens = (uncached.pendingOpens - 1).coerceAtLeast(0)
                            try {
                                openUncachedStreamLocked(uncached)
                            } catch (err: Throwable) {
                                if (uncached.pendingOpens == 0 && uncached.openStreams == 0) {
                                    uncached.file.delete()
                                }
                                throw err
                            }
                        } else {
                            checkOpen()
                            cachedOpenedStreamLocked(key)
                        }
                    }
                    if (delivered != null) {
                        return@withContext delivered.also { opened = it }
                    }
                }
                @Suppress("UNREACHABLE_CODE")
                throw IllegalStateException("Unreachable")
            }
        } catch (error: Throwable) {
            runCatching { opened?.close() }
            throw error
        }
    }

    internal suspend fun awaitForegroundAttachedForTest(
        book: ReaderBook,
        page: ReaderPage,
        original: Boolean = false,
    ) = awaitWaiterAttachedForTest(book, page, background = false, original = original)

    internal suspend fun awaitBackgroundAttachedForTest(
        book: ReaderBook,
        page: ReaderPage,
        original: Boolean = false,
    ) = awaitWaiterAttachedForTest(book, page, background = true, original = original)

    private suspend fun awaitWaiterAttachedForTest(
        book: ReaderBook,
        page: ReaderPage,
        background: Boolean,
        original: Boolean,
    ) {
        val key = PageCacheKey(book.id, page.number, lowBw = !original && lowBandwidth, original = original)
        val signal = synchronized(files) {
            checkOpen()
            val active = inFlight[key]
            val attached = active != null && active.revision == page.cacheRevision &&
                if (background) active.backgroundWaiters > 0 else active.foregroundWaiters > 0
            if (attached) {
                null
            } else {
                WaiterSignalForTest(key, background).also { waiterSignalsForTest.add(it) }
            }
        } ?: return
        try {
            signal.attached.await()
        } finally {
            synchronized(files) {
                waiterSignalsForTest.remove(signal)
            }
        }
    }

    private fun notifyWaiterAttachedForTestLocked(key: PageCacheKey, background: Boolean) {
        if (waiterSignalsForTest.isEmpty()) return
        val iterator = waiterSignalsForTest.iterator()
        while (iterator.hasNext()) {
            val signal = iterator.next()
            if (signal.key == key && signal.background == background) {
                signal.attached.complete(Unit)
                iterator.remove()
            }
        }
    }

    private fun cachedStreamLocked(key: PageCacheKey): FileInputStream? =
        cachedOpenedStreamLocked(key)?.stream

    private fun cachedOpenedStreamLocked(key: PageCacheKey): OpenedPageStream? {
        val entry = files[key] ?: return null
        return try {
            openCachedEntryStreamLocked(entry)
        } catch (_: FileNotFoundException) {
            bytes -= entry.bytes
            files.remove(key)
            null
        }
    }

    private fun openCachedEntryStreamLocked(entry: Cached): OpenedPageStream {
        val fis = entry.file.inputStream()
        val meta = entry.offloadMeta ?: EinkOffloadResponseMeta.NONE
        var streamRef: OpenedPageStream? = null
        val opened = OpenedPageStream(
            stream = fis,
            offloadMeta = meta,
            duplicator = {
                synchronized(files) {
                    if (closed || !sessionCurrent() || streamRef?.isClosed != false) {
                        null
                    } else {
                        try {
                            openCachedEntryStreamLocked(entry)
                        } catch (_: IOException) {
                            null
                        }
                    }
                }
            },
        )
        streamRef = opened
        return opened
    }

    private fun openUncachedStreamLocked(uncached: UncachedDelivery): OpenedPageStream {
        checkOpen()
        val fis = uncached.file.inputStream()
        uncached.openStreams++
        var streamRef: OpenedPageStream? = null
        val opened = OpenedPageStream(
            stream = fis,
            offloadMeta = uncached.meta,
            duplicator = {
                synchronized(files) {
                    if (closed || !sessionCurrent() || streamRef?.isClosed != false || uncached.openStreams <= 0) {
                        null
                    } else {
                        try {
                            openUncachedStreamLocked(uncached)
                        } catch (_: IOException) {
                            null
                        }
                    }
                }
            },
            onClose = {
                synchronized(files) {
                    uncached.openStreams = (uncached.openStreams - 1).coerceAtLeast(0)
                    if (uncached.pendingOpens == 0 && uncached.openStreams == 0) {
                        uncached.file.delete()
                    }
                }
            },
        )
        streamRef = opened
        return opened
    }

    private suspend fun acquirePermit(entry: InFlightDownload): Pair<Semaphore, Boolean> {
        if (entry.promoted.isCompleted) {
            visibleFetches.acquire()
            return visibleFetches to false
        }
        val winner = CompletableDeferred<Boolean>()
        val bgPermitHeld = AtomicBoolean(false)
        val callerCancelled = AtomicBoolean(false)
        val bgWaiter = storeScope.launch {
            try {
                backgroundFetches.acquire()
                bgPermitHeld.set(true)
                if (callerCancelled.get() || !winner.complete(true)) {
                    if (bgPermitHeld.compareAndSet(true, false)) {
                        backgroundFetches.release()
                    }
                }
            } catch (cancel: CancellationException) {
                if (bgPermitHeld.compareAndSet(true, false)) {
                    backgroundFetches.release()
                }
                throw cancel
            }
        }
        val promoWaiter = storeScope.launch {
            entry.promoted.await()
            if (winner.complete(false)) {
                bgWaiter.cancel()
            }
        }
        try {
            val useBackground = winner.await()
            if (useBackground) {
                promoWaiter.cancel()
                bgPermitHeld.set(false)
                return backgroundFetches to true
            }
            bgWaiter.cancel()
            if (bgPermitHeld.compareAndSet(true, false)) {
                backgroundFetches.release()
            }
            visibleFetches.acquire()
            return visibleFetches to false
        } catch (cancel: CancellationException) {
            callerCancelled.set(true)
            bgWaiter.cancel()
            promoWaiter.cancel()
            if (bgPermitHeld.compareAndSet(true, false)) {
                backgroundFetches.release()
            }
            throw cancel
        }
    }

    private suspend fun runDownload(entry: InFlightDownload) {
        val key = entry.key
        val page = entry.page
        val pinId = PagePinId(key.bookId, key.number)
        var semaphore: Semaphore? = null
        var temporary: File? = null
        var reportedProgress = false
        var responseOffloadMeta: EinkOffloadResponseMeta? = null
        var uncachedOwned = false
        try {
            synchronized(files) {
                pageStates[pinId] = PageLoadState.Loading
            }
            val (acquired, startedAsBackground) = acquirePermit(entry)
            semaphore = acquired
            val alreadyCached = synchronized(files) {
                checkOpen()
                files.containsKey(key)
            }
            if (alreadyCached) {
                synchronized(files) {
                    if (inFlight[key] === entry) inFlight.remove(key)
                    pageStates[pinId] = PageLoadState.Ready
                }
                entry.result.complete(Unit)
                return
            }
            val downloadJob = coroutineContext[Job]
            val transfer: (InputStream, Long) -> Unit = { input, length ->
                if (length > MAX_PAGE_BYTES) throw IOException("Page exceeds cache limit")
                val file = synchronized(files) {
                    checkOpen()
                    temporary?.delete()
                    File.createTempFile("page-", ".part", directory).also { temporary = it }
                }
                val stream = if (key.original) input else input.withByteProgress(length) { loaded, total ->
                    if (entry.hasForeground) {
                        reportedProgress = true
                        page.transfer.value = PageTransfer(loaded, total)
                    }
                }
                file.outputStream().buffered().use { output ->
                    val buffer = ByteArray(32 * 1024)
                    var total = 0L
                    while (true) {
                        if (downloadJob?.isActive == false) throw CancellationException("Page download cancelled")
                        val count = stream.read(buffer)
                        if (count == -1) break
                        total += count
                        if (total > MAX_PAGE_BYTES) throw IOException("Page exceeds cache limit")
                        output.write(buffer, 0, count)
                    }
                    if (length >= 0 && total != length) throw IOException("Incomplete page download")
                    if (total == 0L) throw IOException("Empty page")
                }
            }
            val offloadReq = entry.offloadRequest
            val offloadFetcher = fetchOffloadPage
            val executeFetch: suspend (Boolean) -> Unit = { bg ->
                if (offloadReq != null && offloadFetcher != null) {
                    offloadFetcher(key, offloadReq, bg) { input, length, meta ->
                        responseOffloadMeta = meta
                        transfer(input, length)
                    }
                } else {
                    fetchPage(key, bg, transfer)
                }
            }
            try {
                executeFetch(startedAsBackground)
            } catch (error: ReaderHttpError) {
                if (!entry.hasForeground || (error.status != 502 && error.status != 503)) throw error
                retryDelay(VISIBLE_PAGE_RETRY_DELAY_MS)
                coroutineContext.ensureActive()
                synchronized(files) { checkOpen() }
                executeFetch(false)
            }
            coroutineContext.ensureActive()
            val written = temporary ?: throw IOException("Empty page")
            val meta = responseOffloadMeta
            // Contract §5.2: propagate true uncropped X-MA-Orig-Size for spread/webtoon detection.
            if (meta?.origSize != null) {
                page.size = meta.origSize
            }
            // Contract §3.5 & §5.2: fallback (`X-MA-Offload-Fallback: 1`) or headerless non-offload
            // responses must NEVER poison the offload persistent cache; deliver transiently instead.
            val cacheInFiles = offloadReq == null || (meta != null && meta.isCacheableOffloadResult)
            synchronized(files) {
                checkOpen()
                if (page.cacheRevision != entry.revision) throw CancellationException("Page invalidated")
                if (cacheInFiles) {
                    if (!files.containsKey(key)) {
                        val cached = Cached(written, written.length(), meta)
                        files[key] = cached
                        bytes += cached.bytes
                        trim(protectKey = key)
                    }
                } else {
                    val waiters = entry.foregroundWaiters + entry.backgroundWaiters
                    if (waiters > 0) {
                        entry.uncachedDelivery = UncachedDelivery(
                            file = written,
                            meta = meta ?: EinkOffloadResponseMeta.NONE,
                            pendingOpens = waiters,
                        )
                        uncachedOwned = true
                    }
                }
                if (inFlight[key] === entry) inFlight.remove(key)
                pageStates[pinId] = PageLoadState.Ready
            }
            entry.result.complete(Unit)
        } catch (error: Throwable) {
            synchronized(files) {
                if (inFlight[key] === entry) inFlight.remove(key)
                if (error is CancellationException) {
                    if (pageStates[pinId] is PageLoadState.Loading) {
                        pageStates.remove(pinId)
                    }
                } else {
                    pageStates[pinId] = classifyPageFailure(error, entry.revision)
                }
            }
            entry.result.completeExceptionally(error)
            if (error is CancellationException) throw error
        } finally {
            semaphore?.release()
            if (reportedProgress) page.transfer.value = null
            synchronized(files) {
                val file = temporary
                if (file != null && !uncachedOwned && files[key]?.file != file) file.delete()
            }
        }
    }

    private fun checkOpen() {
        if (closed) throw CancellationException("Reader closed")
        if (!sessionCurrent()) throw ReaderHttpError(409, "USER_CONTEXT_MISMATCH")
    }

    private fun trim(targetMaxBytes: Long = maxCacheBytes, protectKey: PageCacheKey? = null) {
        val iterator = files.entries.iterator()
        while (bytes > targetMaxBytes && iterator.hasNext()) {
            val (key, entry) = iterator.next()
            if (key == protectKey || isPagePinnedLocked(key.bookId, key.number)) continue
            bytes -= entry.bytes
            entry.file.delete()
            iterator.remove()
        }
    }

    fun close() {
        synchronized(files) {
            closed = true
            windowActiveJobs.values.forEach { it.cancel() }
            windowActiveJobs.clear()
            windowQueuedTargets.clear()
            inFlight.values.forEach { it.job.cancel() }
            inFlight.clear()
            pinnedRefCounts.clear()
            pageStates.clear()
            waiterSignalsForTest.forEach { it.attached.cancel(CancellationException("Reader closed")) }
            waiterSignalsForTest.clear()
            files.clear()
            bytes = 0L
            directory.deleteRecursively()
        }
        storeScope.cancel()
    }

    companion object {
        private val visibleDecodes = Dispatchers.IO.limitedParallelism(2)
        private val backgroundDecodes = Dispatchers.IO.limitedParallelism(1)
        private const val VISIBLE_PAGE_RETRY_DELAY_MS = 400L
        private const val MAX_PAGE_BYTES = 96L * 1024 * 1024
        private const val MAX_CACHE_BYTES = 192L * 1024 * 1024
        private const val MAX_EXPORT_PIXELS = 16L * 1024 * 1024
        private const val MAX_ORIGINAL_COVER_BYTES = 4L * 1024 * 1024
        private const val MAX_COVER_BYTES = 8 * 1024 * 1024
        private const val MAX_COVER_DIMENSION = 2400
        private val PNG_HEADER = byteArrayOf(0x89.toByte(), 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a)
        private val pruneOldDirectories = java.util.concurrent.atomic.AtomicBoolean()

        internal fun forCacheLimitTest(
            cacheDir: File,
            maxCacheBytes: Long,
            sessionCurrent: () -> Boolean = { true },
            retryDelay: suspend (Long) -> Unit = { delay(it) },
            fetchPage: suspend (PageCacheKey, Boolean, (InputStream, Long) -> Unit) -> Unit,
        ): ReaderPageStore = ReaderPageStore(
            cacheDir = cacheDir,
            sessionCurrent = sessionCurrent,
            retryDelay = retryDelay,
            fetchStatus = { _, _ -> null },
            fetchPage = fetchPage,
            fetchOffloadPage = null,
            maxCacheBytes = maxCacheBytes,
        )

        internal fun forOffloadTest(
            cacheDir: File,
            sessionCurrent: () -> Boolean = { true },
            fetchPage: suspend (PageCacheKey, Boolean, (InputStream, Long) -> Unit) -> Unit = { _, _, _ ->
                throw IOException("Unexpected regular fetch")
            },
            fetchOffloadPage: suspend (PageCacheKey, EinkOffloadRequest, Boolean, (InputStream, Long, EinkOffloadResponseMeta) -> Unit) -> Unit,
        ): ReaderPageStore = ReaderPageStore(
            cacheDir = cacheDir,
            sessionCurrent = sessionCurrent,
            retryDelay = { delay(it) },
            fetchStatus = { _, _ -> null },
            fetchPage = fetchPage,
            fetchOffloadPage = fetchOffloadPage,
            maxCacheBytes = MAX_CACHE_BYTES,
        )

        private fun classifyPageFailure(error: Throwable, revision: Int): PageLoadState.Failed = when (error) {
            is ReaderHttpError -> PageLoadState.Failed(
                kind = PageFailureKind.HTTP,
                statusCode = error.status,
                message = error.message.orEmpty(),
                revision = revision,
            )
            is OutOfMemoryError, is LinkageError -> PageLoadState.Failed(
                kind = PageFailureKind.DECODE,
                message = error.message.orEmpty(),
                revision = revision,
            )
            is IOException -> {
                val msg = error.message.orEmpty()
                val isDecode = msg.contains("Unsupported image", ignoreCase = true) ||
                    msg.contains("Invalid image", ignoreCase = true) ||
                    msg.contains("Unable to decode", ignoreCase = true)
                PageLoadState.Failed(
                    kind = if (isDecode) PageFailureKind.DECODE else PageFailureKind.NETWORK,
                    message = msg,
                    revision = revision,
                )
            }
            else -> PageLoadState.Failed(
                kind = PageFailureKind.OTHER,
                message = error.message.orEmpty(),
                revision = revision,
            )
        }

        private fun createTempPageDir(parent: File): File {
            if (!parent.isDirectory && !parent.mkdirs()) {
                throw IOException("Unable to create cache directory")
            }
            repeat(16) {
                val candidate = File(parent, "reader-pages-${UUID.randomUUID()}")
                if (!candidate.exists() && candidate.mkdirs()) return candidate
            }
            throw IOException("Unable to create temporary page directory")
        }
    }
}

internal fun selectSlidingPrefetchPages(
    pages: List<ReaderPage>,
    currentPage: Int,
    skipPages: Set<Int>,
    backwardCount: Int = 1,
    forwardCount: Int = 4,
): List<ReaderPage> {
    if (pages.isEmpty()) return emptyList()
    val forward = if (forwardCount > 0) {
        pages.asSequence()
            .drop(currentPage.coerceIn(0, pages.size))
            .filter { it.number !in skipPages }
            .take(forwardCount)
            .toList()
    } else {
        emptyList()
    }
    if (backwardCount <= 0 || currentPage <= 1) return forward
    val selected = forward.mapTo(linkedSetOf()) { it.number }
    val backward = buildList {
        var idx = (currentPage - 2).coerceAtMost(pages.lastIndex)
        while (idx >= 0 && size < backwardCount) {
            val candidate = pages[idx]
            if (candidate.number !in skipPages && candidate.number !in selected) {
                add(candidate)
            }
            idx--
        }
    }
    return forward + backward
}
