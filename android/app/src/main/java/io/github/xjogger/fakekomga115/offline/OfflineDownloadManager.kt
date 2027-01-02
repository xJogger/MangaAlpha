// INVARIANT(§6.12)

package io.github.xjogger.fakekomga115.offline

import android.content.Context
import android.net.ConnectivityManager
import android.net.NetworkCapabilities
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.shell.CellularNetworkGuard
import io.github.xjogger.fakekomga115.shell.DownloadFileNameResolver
import io.github.xjogger.fakekomga115.shell.EndpointSession
import io.github.xjogger.fakekomga115.shell.ServerHttp
import io.github.xjogger.fakekomga115.shell.TofuCertificateUntrustedException
import io.github.xjogger.fakekomga115.shell.executeCancellable
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Semaphore
import kotlinx.coroutines.sync.withPermit
import okhttp3.CacheControl
import okhttp3.OkHttpClient
import okhttp3.Request
import org.json.JSONArray
import org.json.JSONObject
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.FileOutputStream
import java.io.IOException
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import kotlin.coroutines.coroutineContext

enum class OfflineNetworkState {
    DISCONNECTED,
    METERED,
    UNMETERED_WIFI,
}

/**
 * Shared process-wide offline comic download queue & lifecycle coordinator for both
 * `standard` and `eink` editions (API 23+).
 *
 * Guarantees:
 * - Serial per-book execution with bounded page concurrency (`Semaphore(2)`) to avoid cloud rate limits.
 * - Atomic `.part` writes & resumable page scans across process restarts or pauses.
 * - `<= 10 Hz` source-side progress throttling guaranteed to emit first and terminal frames.
 * - Automatic Wi-Fi-only pause/resume, free-storage floor enforcement, and Android 15 FGS timeout pause.
 */
class OfflineDownloadManager internal constructor(
    val store: OfflineComicStore,
    val prefs: OfflinePrefs,
    private val httpClientProvider: () -> OkHttpClient = { defaultDownloadClient },
    private val networkStateProvider: () -> OfflineNetworkState = { OfflineNetworkState.UNMETERED_WIFI },
    private val startForegroundServiceFn: () -> Unit = {},
    private val clockNanos: () -> Long = System::nanoTime,
    private val wallClockMs: () -> Long = System::currentTimeMillis,
    private val sleepFn: suspend (Long) -> Unit = { delay(it) },
    private val pageConcurrency: Int = DEFAULT_PAGE_CONCURRENCY,
    private val onFrameEmitted: ((OfflineQueueSnapshot) -> Unit)? = null,
    scope: CoroutineScope = CoroutineScope(SupervisorJob() + Dispatchers.IO),
) {
    private data class ScopeRuntime(
        val scopeKey: OfflineScopeKey,
        val endpoint: EndpointSession,
        val deviceId: String,
    )

    private class NonRetryableHttpException(
        val statusCode: Int,
        val errorCode: String,
        message: String,
    ) : IOException(message)

    private class PauseRequestedException(
        val reason: OfflinePauseReason,
    ) : CancellationException("Download paused: ${reason.name}")

    private val workerScope = scope
    private val stateLock = Any()
    private val runtimes = LinkedHashMap<String, ScopeRuntime>()
    private var activeScopeHash: String = ""
    private var activeBookId: String? = null
    private var workerJob: Job? = null
    private var lastEmitNs: Long = 0L

    private val _queueState = MutableStateFlow(OfflineQueueSnapshot())
    val queueState: StateFlow<OfflineQueueSnapshot> = _queueState.asStateFlow()

    val settingsFlow: StateFlow<OfflineSettings>
        get() = prefs.settingsFlow

    fun bindScope(scope: OfflineScopeKey, endpoint: EndpointSession? = null, deviceId: String = "") {
        if (!scope.isValid) return
        synchronized(stateLock) {
            activeScopeHash = scope.scopeHash
            if (endpoint != null) {
                runtimes[scope.scopeHash] = ScopeRuntime(scope, endpoint, deviceId)
            }
        }
        emitSnapshot(scope.scopeHash, force = true)
    }

    fun currentScopeHash(): String = synchronized(stateLock) { activeScopeHash }

    fun refreshSnapshot(scopeHash: String? = null) {
        val target = scopeHash?.takeIf { OfflinePathSafety.isValidScopeHash(it) } ?: currentScopeHash()
        if (target.isEmpty()) return
        emitSnapshot(target, force = true)
    }

    fun enqueueBatch(
        scope: OfflineScopeKey,
        endpoint: EndpointSession,
        candidates: List<OfflineDownloadRequest>,
        preset: OfflineBatchPreset,
        deviceId: String = "",
        startService: Boolean = true,
    ): List<OfflineBookManifest> {
        if (!scope.isValid) return emptyList()
        val existingMap = LinkedHashMap<String, OfflineDownloadStatus>()
        for (m in store.listManifests(scope.scopeHash)) {
            existingMap[m.bookId] = m.status
        }
        val selected = OfflineBatchPlanner.selectBooks(candidates, preset, existingMap)
        return enqueueBooks(scope, endpoint, selected, deviceId, startService)
    }

    fun enqueueBooks(
        scope: OfflineScopeKey,
        endpoint: EndpointSession,
        requests: List<OfflineDownloadRequest>,
        deviceId: String = "",
        startService: Boolean = true,
    ): List<OfflineBookManifest> {
        if (!scope.isValid || requests.isEmpty()) return emptyList()
        val settings = prefs.load()
        val now = wallClockMs()
        val enqueued = ArrayList<OfflineBookManifest>(requests.size)

        synchronized(stateLock) {
            activeScopeHash = scope.scopeHash
            runtimes[scope.scopeHash] = ScopeRuntime(scope, endpoint, deviceId)
        }

        val net = networkStateProvider()
        val pausedByWifi = settings.wifiOnly && net != OfflineNetworkState.UNMETERED_WIFI
        val pausedByStorage = store.availableFreeStorageBytes() < settings.minFreeStorageBytes

        for (req in requests) {
            if (!OfflinePathSafety.isValidId(req.bookId) || req.seriesId.isBlank()) continue
            val existing = store.readManifest(scope.scopeHash, req.bookId)
            if (existing != null && existing.status == OfflineDownloadStatus.COMPLETED &&
                store.isBookReadyOffline(scope.scopeHash, req.bookId)
            ) {
                continue
            }
            val initialStatus = when {
                pausedByStorage -> OfflineDownloadStatus.PAUSED
                pausedByWifi -> OfflineDownloadStatus.PAUSED
                else -> OfflineDownloadStatus.QUEUED
            }
            val initialReason = when {
                pausedByStorage -> OfflinePauseReason.LOW_STORAGE
                pausedByWifi -> OfflinePauseReason.WIFI_ONLY
                else -> OfflinePauseReason.NONE
            }
            val manifest = OfflineBookManifest(
                scopeHash = scope.scopeHash,
                serverOrigin = scope.serverOrigin,
                userId = scope.userId,
                bookId = req.bookId,
                seriesId = req.seriesId,
                seriesTitle = req.seriesTitle.ifBlank { existing?.seriesTitle.orEmpty() },
                bookTitle = req.bookTitle.ifBlank { existing?.bookTitle ?: req.bookId },
                bookNumberLabel = req.bookNumberLabel.ifBlank { existing?.bookNumberLabel.orEmpty() },
                bookNumberSort = if (req.bookNumberSort != 0.0) req.bookNumberSort else (existing?.bookNumberSort ?: 0.0),
                mediaKind = req.mediaKind,
                qualityMode = existing?.takeIf { it.downloadedPages > 0 }?.qualityMode ?: settings.qualityMode,
                totalPages = maxOf(req.pagesCountHint, existing?.totalPages ?: 0),
                downloadedPages = existing?.downloadedPages ?: 0,
                bytesOnDisk = existing?.bytesOnDisk ?: 0L,
                status = initialStatus,
                pauseReason = initialReason,
                errorMessage = "",
                coverFile = existing?.coverFile ?: OfflineBookManifest.DEFAULT_COVER_FILE,
                readingDirection = req.readingDirection.ifBlank { existing?.readingDirection.orEmpty() },
                lastReadPage = maxOf(req.lastReadPage, existing?.lastReadPage ?: 0),
                readCompleted = req.readCompleted || existing?.readCompleted == true,
                updatedAtMs = now,
                epubFileName = existing?.epubFileName.orEmpty(),
                epubDownloadPath = req.epubDownloadPath.ifBlank { existing?.epubDownloadPath.orEmpty() },
            )
            store.writeManifest(manifest)
            enqueued.add(manifest)
        }

        emitSnapshot(scope.scopeHash, force = true)
        if (!pausedByStorage && !pausedByWifi && enqueued.isNotEmpty()) {
            ensureWorkerRunning(startService = startService)
        }
        return enqueued
    }

    fun pauseBook(scopeHash: String, bookId: String, reason: OfflinePauseReason = OfflinePauseReason.USER) {
        if (!OfflinePathSafety.isValidScopeHash(scopeHash) || !OfflinePathSafety.isValidId(bookId)) return
        val existing = store.readManifest(scopeHash, bookId) ?: return
        if (existing.status == OfflineDownloadStatus.COMPLETED) return
        val updated = existing.copy(
            status = OfflineDownloadStatus.PAUSED,
            pauseReason = reason,
            errorMessage = "",
            updatedAtMs = wallClockMs(),
        )
        store.writeManifest(updated)
        val shouldCancel = synchronized(stateLock) {
            activeScopeHash == scopeHash && activeBookId == bookId
        }
        if (shouldCancel) {
            cancelActiveWorkerLockedAndRestart()
        } else {
            emitSnapshot(scopeHash, force = true)
        }
    }

    fun pauseAll(scopeHash: String = currentScopeHash(), reason: OfflinePauseReason = OfflinePauseReason.USER) {
        if (!OfflinePathSafety.isValidScopeHash(scopeHash)) return
        val jobToCancel = synchronized(stateLock) {
            val j = workerJob
            workerJob = null
            activeBookId = null
            j
        }
        jobToCancel?.cancel(PauseRequestedException(reason))
        val now = wallClockMs()
        for (item in store.listManifests(scopeHash)) {
            if (item.status == OfflineDownloadStatus.DOWNLOADING || item.status == OfflineDownloadStatus.QUEUED) {
                store.writeManifest(
                    item.copy(
                        status = OfflineDownloadStatus.PAUSED,
                        pauseReason = reason,
                        errorMessage = "",
                        updatedAtMs = now,
                    ),
                )
            }
        }
        emitSnapshot(scopeHash, force = true)
    }

    /**
     * Android 15 (API 35) `Service.onTimeout(startId, fgsType)` handler.
     * Gracefully pauses active tasks with [OfflinePauseReason.FGS_TIMEOUT], flushes manifests
     * to disk synchronously, and emits the terminal snapshot so the service can `stopSelf()`.
     */
    fun pauseForFgsTimeout() {
        val targetScopes = synchronized(stateLock) {
            val set = LinkedHashSet<String>()
            if (OfflinePathSafety.isValidScopeHash(activeScopeHash)) set.add(activeScopeHash)
            set.addAll(runtimes.keys)
            val j = workerJob
            workerJob = null
            activeBookId = null
            j?.cancel(PauseRequestedException(OfflinePauseReason.FGS_TIMEOUT))
            set.toList()
        }
        val now = wallClockMs()
        for (scopeHash in targetScopes) {
            for (item in store.listManifests(scopeHash)) {
                if (item.status == OfflineDownloadStatus.DOWNLOADING || item.status == OfflineDownloadStatus.QUEUED) {
                    store.writeManifest(
                        item.copy(
                            status = OfflineDownloadStatus.PAUSED,
                            pauseReason = OfflinePauseReason.FGS_TIMEOUT,
                            errorMessage = "",
                            updatedAtMs = now,
                        ),
                    )
                }
            }
            emitSnapshot(scopeHash, force = true)
        }
    }

    fun resumeBook(
        scope: OfflineScopeKey,
        endpoint: EndpointSession,
        bookId: String,
        deviceId: String = "",
        startService: Boolean = true,
    ) {
        if (!scope.isValid || !OfflinePathSafety.isValidId(bookId)) return
        synchronized(stateLock) {
            activeScopeHash = scope.scopeHash
            runtimes[scope.scopeHash] = ScopeRuntime(scope, endpoint, deviceId)
        }
        val existing = store.readManifest(scope.scopeHash, bookId) ?: return
        if (existing.status == OfflineDownloadStatus.COMPLETED) return
        store.writeManifest(
            existing.copy(
                status = OfflineDownloadStatus.QUEUED,
                pauseReason = OfflinePauseReason.NONE,
                errorMessage = "",
                updatedAtMs = wallClockMs(),
            ),
        )
        emitSnapshot(scope.scopeHash, force = true)
        ensureWorkerRunning(startService = startService)
    }

    fun resumeAll(
        scope: OfflineScopeKey,
        endpoint: EndpointSession,
        deviceId: String = "",
        onlyReason: OfflinePauseReason? = null,
        startService: Boolean = true,
    ): Int {
        if (!scope.isValid) return 0
        synchronized(stateLock) {
            activeScopeHash = scope.scopeHash
            runtimes[scope.scopeHash] = ScopeRuntime(scope, endpoint, deviceId)
        }
        var count = 0
        val now = wallClockMs()
        for (item in store.listManifests(scope.scopeHash)) {
            val eligible = when {
                onlyReason != null -> item.status == OfflineDownloadStatus.PAUSED && item.pauseReason == onlyReason
                else -> item.status == OfflineDownloadStatus.PAUSED || item.status == OfflineDownloadStatus.FAILED
            }
            if (eligible) {
                store.writeManifest(
                    item.copy(
                        status = OfflineDownloadStatus.QUEUED,
                        pauseReason = OfflinePauseReason.NONE,
                        errorMessage = "",
                        updatedAtMs = now,
                    ),
                )
                count++
            }
        }
        emitSnapshot(scope.scopeHash, force = true)
        if (count > 0) {
            ensureWorkerRunning(startService = startService)
        }
        return count
    }

    fun cancelAndDeleteBook(scopeHash: String, bookId: String): Long {
        if (!OfflinePathSafety.isValidScopeHash(scopeHash) || !OfflinePathSafety.isValidId(bookId)) return 0L
        val wasActive = synchronized(stateLock) { activeScopeHash == scopeHash && activeBookId == bookId }
        if (wasActive) {
            val job = synchronized(stateLock) {
                val j = workerJob
                workerJob = null
                activeBookId = null
                j
            }
            job?.cancel()
        }
        val freed = store.deleteBook(scopeHash, bookId)
        emitSnapshot(scopeHash, force = true)
        if (wasActive) {
            ensureWorkerRunning(startService = false)
        }
        return freed
    }

    fun deleteSeries(scopeHash: String, seriesId: String): OfflineCleanupResult {
        val books = store.listBooksForSeries(scopeHash, seriesId)
        val activeInSeries = synchronized(stateLock) {
            activeScopeHash == scopeHash && books.any { it.bookId == activeBookId }
        }
        if (activeInSeries) {
            pauseAll(scopeHash, OfflinePauseReason.USER)
        }
        val result = store.deleteSeries(scopeHash, seriesId)
        emitSnapshot(scopeHash, force = true)
        return result
    }

    fun deleteCompletedBooks(scopeHash: String): OfflineCleanupResult {
        val result = store.deleteCompletedBooks(scopeHash)
        emitSnapshot(scopeHash, force = true)
        return result
    }

    fun clearScope(scopeHash: String): OfflineCleanupResult {
        pauseAll(scopeHash, OfflinePauseReason.USER)
        val result = store.clearScope(scopeHash)
        emitSnapshot(scopeHash, force = true)
        return result
    }

    fun setQualityMode(mode: OfflineQualityMode): OfflineSettings =
        prefs.update { it.copy(qualityMode = mode) }

    fun setWifiOnly(enabled: Boolean): OfflineSettings {
        val updated = prefs.update { it.copy(wifiOnly = enabled) }
        val net = networkStateProvider()
        if (enabled && net != OfflineNetworkState.UNMETERED_WIFI) {
            val scopeHash = currentScopeHash()
            if (OfflinePathSafety.isValidScopeHash(scopeHash)) {
                pauseAll(scopeHash, OfflinePauseReason.WIFI_ONLY)
            }
        }
        return updated
    }

    fun setMinFreeStorageMb(mb: Int): OfflineSettings =
        prefs.update { it.copy(minFreeStorageMb = mb) }

    fun setAutoDeleteCompleted(enabled: Boolean): OfflineSettings =
        prefs.update { it.copy(autoDeleteCompleted = enabled) }

    /**
     * Called when leaving a volume in `NativeReaderActivity`. If `autoDeleteCompleted` is enabled
     * and the book is completed, deletes its offline cache cleanly.
     */
    fun onBookReadingSessionClosed(scopeHash: String, bookId: String, readCompleted: Boolean): Boolean {
        if (!readCompleted || !prefs.load().autoDeleteCompleted) return false
        if (!OfflinePathSafety.isValidScopeHash(scopeHash) || !OfflinePathSafety.isValidId(bookId)) return false
        val existing = store.readManifest(scopeHash, bookId) ?: return false
        if (existing.status != OfflineDownloadStatus.COMPLETED) return false
        store.deleteBook(scopeHash, bookId)
        emitSnapshot(scopeHash, force = true)
        return true
    }

    /**
     * Invoked by [OfflineDownloadService] connectivity callback or tests when network status changes.
     * - Under `wifiOnly`, switching to cellular/disconnected pauses active jobs with `WIFI_ONLY`.
     * - Returning to unmetered Wi-Fi automatically resumes tasks paused with `WIFI_ONLY`.
     */
    fun onNetworkStateChanged(newState: OfflineNetworkState, startService: Boolean = true) {
        val settings = prefs.load()
        val scopeHash = currentScopeHash()
        if (!OfflinePathSafety.isValidScopeHash(scopeHash)) return
        if (settings.wifiOnly && newState != OfflineNetworkState.UNMETERED_WIFI) {
            pauseAll(scopeHash, OfflinePauseReason.WIFI_ONLY)
            return
        }
        if (newState == OfflineNetworkState.UNMETERED_WIFI) {
            val runtime = synchronized(stateLock) { runtimes[scopeHash] } ?: return
            resumeAll(
                scope = runtime.scopeKey,
                endpoint = runtime.endpoint,
                deviceId = runtime.deviceId,
                onlyReason = OfflinePauseReason.WIFI_ONLY,
                startService = startService,
            )
        }
    }

    /** Suspends until the active worker loop finishes (for deterministic tests). */
    internal suspend fun awaitIdleForTest() {
        while (true) {
            val job = synchronized(stateLock) { workerJob } ?: return
            job.join()
            val next = synchronized(stateLock) { workerJob }
            if (next == null || next === job) return
        }
    }

    private fun cancelActiveWorkerLockedAndRestart() {
        val scopeHash = currentScopeHash()
        val oldJob = synchronized(stateLock) {
            val j = workerJob
            workerJob = null
            activeBookId = null
            j
        }
        oldJob?.cancel()
        emitSnapshot(scopeHash, force = true)
        ensureWorkerRunning(startService = false)
    }

    private fun ensureWorkerRunning(startService: Boolean) {
        val shouldStart = synchronized(stateLock) {
            val existing = workerJob
            if (existing != null && existing.isActive) {
                false
            } else {
                workerJob = workerScope.launch {
                    runQueueLoop()
                }
                true
            }
        }
        if (shouldStart && startService) {
            runCatching { startForegroundServiceFn() }
        }
    }

    private suspend fun runQueueLoop() {
        try {
            while (true) {
                coroutineContext.ensureActive()
                val nextJob = pickNextQueuedBook() ?: break
                val (runtime, manifest) = nextJob
                val prePause = checkEnvironmentPreconditions()
                if (prePause != null) {
                    pauseRemainingQueue(runtime.scopeKey.scopeHash, prePause)
                    break
                }
                synchronized(stateLock) {
                    activeScopeHash = runtime.scopeKey.scopeHash
                    activeBookId = manifest.bookId
                }
                try {
                    processSingleBook(runtime, manifest)
                } finally {
                    synchronized(stateLock) {
                        if (activeBookId == manifest.bookId) {
                            activeBookId = null
                        }
                    }
                }
            }
        } finally {
            val scopeHash = synchronized(stateLock) {
                if (workerJob === coroutineContext[Job]) {
                    workerJob = null
                }
                activeBookId = null
                activeScopeHash
            }
            if (OfflinePathSafety.isValidScopeHash(scopeHash)) {
                emitSnapshot(scopeHash, force = true)
            }
        }
    }

    private fun pickNextQueuedBook(): Pair<ScopeRuntime, OfflineBookManifest>? {
        val snapshotRuntimes = synchronized(stateLock) {
            val list = ArrayList<ScopeRuntime>(runtimes.size)
            runtimes[activeScopeHash]?.let(list::add)
            for ((hash, rt) in runtimes) {
                if (hash != activeScopeHash) list.add(rt)
            }
            list
        }
        for (rt in snapshotRuntimes) {
            val manifests = store.listManifests(rt.scopeKey.scopeHash)
            val candidate = manifests.firstOrNull {
                it.status == OfflineDownloadStatus.DOWNLOADING || it.status == OfflineDownloadStatus.QUEUED
            }
            if (candidate != null) {
                return rt to candidate
            }
        }
        return null
    }

    private fun checkEnvironmentPreconditions(): OfflinePauseReason? {
        val settings = prefs.load()
        if (store.availableFreeStorageBytes() < settings.minFreeStorageBytes) {
            return OfflinePauseReason.LOW_STORAGE
        }
        val net = networkStateProvider()
        if (settings.wifiOnly && net != OfflineNetworkState.UNMETERED_WIFI) {
            return OfflinePauseReason.WIFI_ONLY
        }
        if (net == OfflineNetworkState.DISCONNECTED) {
            return OfflinePauseReason.WIFI_ONLY
        }
        return null
    }

    private fun pauseRemainingQueue(scopeHash: String, reason: OfflinePauseReason) {
        val now = wallClockMs()
        for (item in store.listManifests(scopeHash)) {
            if (item.status == OfflineDownloadStatus.DOWNLOADING || item.status == OfflineDownloadStatus.QUEUED) {
                store.writeManifest(
                    item.copy(
                        status = OfflineDownloadStatus.PAUSED,
                        pauseReason = reason,
                        errorMessage = "",
                        updatedAtMs = now,
                    ),
                )
            }
        }
        emitSnapshot(scopeHash, force = true)
    }

    private suspend fun processSingleBook(runtime: ScopeRuntime, initialManifest: OfflineBookManifest) {
        val scopeHash = runtime.scopeKey.scopeHash
        var manifest = initialManifest.copy(
            status = OfflineDownloadStatus.DOWNLOADING,
            pauseReason = OfflinePauseReason.NONE,
            errorMessage = "",
            updatedAtMs = wallClockMs(),
        )
        store.writeManifest(manifest)
        // Guarantee first frame emission on book start.
        emitSnapshot(scopeHash, force = true)

        try {
            fetchCoverBestEffort(runtime, manifest)
            if (manifest.mediaKind == OfflineMediaKind.EPUB_REFLOW) {
                downloadReflowEpub(runtime, manifest)
                return
            }
            downloadComicPages(runtime, manifest)
        } catch (pause: PauseRequestedException) {
            val latest = store.readManifest(scopeHash, manifest.bookId) ?: manifest
            if (latest.status != OfflineDownloadStatus.COMPLETED) {
                store.writeManifest(
                    latest.copy(
                        status = OfflineDownloadStatus.PAUSED,
                        pauseReason = pause.reason,
                        bytesOnDisk = store.recomputeBookBytesOnDisk(scopeHash, manifest.bookId),
                        updatedAtMs = wallClockMs(),
                    ),
                )
            }
            emitSnapshot(scopeHash, force = true)
            throw pause
        } catch (ce: CancellationException) {
            throw ce
        } catch (error: Throwable) {
            val latest = store.readManifest(scopeHash, manifest.bookId) ?: manifest
            val message = when (error) {
                is TofuCertificateUntrustedException -> AppStrings.tr("服务器证书尚未受信任，请重新连接后核对证书")
                is NonRetryableHttpException -> error.message ?: AppStrings.trf("下载失败（HTTP %d）", error.statusCode)
                else -> error.message?.takeIf { it.isNotBlank() } ?: AppStrings.tr("请检查网络连接后重试")
            }
            store.writeManifest(
                latest.copy(
                    status = OfflineDownloadStatus.FAILED,
                    pauseReason = OfflinePauseReason.NONE,
                    errorMessage = message,
                    bytesOnDisk = store.recomputeBookBytesOnDisk(scopeHash, manifest.bookId),
                    updatedAtMs = wallClockMs(),
                ),
            )
            // Guarantee terminal frame on failure.
            emitSnapshot(scopeHash, force = true)
        }
    }

    private suspend fun downloadComicPages(runtime: ScopeRuntime, startManifest: OfflineBookManifest) {
        val scopeHash = runtime.scopeKey.scopeHash
        var manifest = startManifest
        val pagesFetch = try {
            fetchPagesListWithRetry(runtime, manifest.bookId)
        } catch (httpErr: NonRetryableHttpException) {
            if (httpErr.statusCode == 422 && httpErr.errorCode.equals("EPUB_REFLOW_UNSUPPORTED", ignoreCase = true)) {
                manifest = manifest.copy(mediaKind = OfflineMediaKind.EPUB_REFLOW, updatedAtMs = wallClockMs())
                store.writeManifest(manifest)
                downloadReflowEpub(runtime, manifest)
                return
            }
            throw httpErr
        }

        val pageSpecs = pagesFetch.first
        val directionHint = pagesFetch.second
        if (pageSpecs.isEmpty()) {
            throw IOException(AppStrings.tr("此卷没有可阅读的页面。"))
        }

        val existingMap = store.scanExistingCompletedPages(scopeHash, manifest.bookId)
        val recordsLock = Any()
        val completedRecords = LinkedHashMap<Int, OfflinePageRecord>(pageSpecs.size)
        for (spec in pageSpecs) {
            val prev = existingMap[spec.number]
            if (prev != null) {
                completedRecords[spec.number] = prev.copy(
                    width = if (prev.width > 0) prev.width else spec.width,
                    height = if (prev.height > 0) prev.height else spec.height,
                )
            }
        }

        val totalPages = pageSpecs.size
        manifest = manifest.copy(
            totalPages = totalPages,
            downloadedPages = completedRecords.size,
            readingDirection = directionHint.ifBlank { manifest.readingDirection },
            bytesOnDisk = store.recomputeBookBytesOnDisk(scopeHash, manifest.bookId),
            updatedAtMs = wallClockMs(),
        )
        store.writeManifest(manifest)
        emitSnapshot(scopeHash, force = true)

        val missingSpecs = pageSpecs.filter { !completedRecords.containsKey(it.number) }
        val completedCounter = AtomicInteger(completedRecords.size)
        val pagesSinceStorageCheck = AtomicInteger(0)
        val totalBytesCounter = AtomicLong(manifest.bytesOnDisk)
        val semaphore = Semaphore(pageConcurrency.coerceIn(1, MAX_PAGE_CONCURRENCY))

        coroutineScope {
            val tasks = missingSpecs.map { spec ->
                async {
                    semaphore.withPermit {
                        coroutineContext.ensureActive()
                        if (pagesSinceStorageCheck.getAndIncrement() % STORAGE_CHECK_INTERVAL_PAGES == 0) {
                            checkEnvironmentPreconditions()?.let { throw PauseRequestedException(it) }
                        }
                        val record = downloadSinglePageWithRetry(
                            runtime = runtime,
                            bookId = manifest.bookId,
                            spec = spec,
                            qualityMode = manifest.qualityMode,
                        )
                        val doneCount = synchronized(recordsLock) {
                            completedRecords[record.number] = record
                            completedRecords.size
                        }
                        completedCounter.set(doneCount)
                        val newBytes = totalBytesCounter.addAndGet(record.sizeBytes)
                        val updated = manifest.copy(
                            downloadedPages = doneCount,
                            bytesOnDisk = newBytes,
                            updatedAtMs = wallClockMs(),
                        )
                        store.writeManifest(updated)
                        emitSnapshot(scopeHash, force = false)
                    }
                }
            }
            tasks.awaitAll()
        }

        val orderedRecords = ArrayList<OfflinePageRecord>(pageSpecs.size)
        for (spec in pageSpecs) {
            val rec = completedRecords[spec.number] ?: throw IOException(AppStrings.tr("下载的文件不完整"))
            orderedRecords.add(rec)
        }
        store.writePagesIndex(
            scopeHash,
            OfflinePagesIndex(
                bookId = manifest.bookId,
                readingDirectionHint = directionHint.ifBlank { manifest.readingDirection },
                pages = orderedRecords,
            ),
        )

        // Fallback cover from page 1 if server thumbnail was unavailable.
        val coverTarget = store.coverFile(scopeHash, manifest.bookId, manifest.coverFile)
        if (!coverTarget.isFile || coverTarget.length() <= 0L) {
            val firstPageFile = runCatching { store.pageFile(scopeHash, manifest.bookId, orderedRecords.first()) }.getOrNull()
            if (firstPageFile != null && firstPageFile.isFile && firstPageFile.length() in 1L..MAX_FALLBACK_COVER_BYTES) {
                runCatching { store.writeCoverBytes(scopeHash, manifest.bookId, firstPageFile.readBytes()) }
            }
        }

        val finalBytes = store.recomputeBookBytesOnDisk(scopeHash, manifest.bookId)
        val latest = store.readManifest(scopeHash, manifest.bookId) ?: manifest
        store.writeManifest(
            latest.copy(
                totalPages = totalPages,
                downloadedPages = totalPages,
                bytesOnDisk = finalBytes,
                status = OfflineDownloadStatus.COMPLETED,
                pauseReason = OfflinePauseReason.NONE,
                errorMessage = "",
                readingDirection = directionHint.ifBlank { latest.readingDirection },
                updatedAtMs = wallClockMs(),
            ),
        )
        // Guarantee terminal frame on completion.
        emitSnapshot(scopeHash, force = true)
    }

    private suspend fun downloadReflowEpub(runtime: ScopeRuntime, startManifest: OfflineBookManifest) {
        val scopeHash = runtime.scopeKey.scopeHash
        val existingEpub = store.epubFile(scopeHash, startManifest.bookId)
        if (!existingEpub.isFile || existingEpub.length() <= 0L) {
            val url = OfflineBatchPlanner.buildBookFileUrl(
                origin = runtime.endpoint.origin,
                bookId = startManifest.bookId,
                explicitDownloadPath = startManifest.epubDownloadPath,
            )
            val partFile = store.createEpubPartFile(scopeHash, startManifest.bookId)
            var resolvedName = ""
            try {
                executeWithRetry {
                    checkEnvironmentPreconditions()?.let { throw PauseRequestedException(it) }
                    val call = httpClientProvider().newCall(
                        buildAuthedGetRequest(runtime, url, accept = "application/epub+zip, application/octet-stream"),
                    )
                    call.executeCancellable { response ->
                        ServerHttp.acceptCookies(runtime.endpoint, url, response.headers.toMultimap())
                        val status = response.code
                        if (status !in 200..299) {
                            throw classifyHttpFailure(status, response.body?.let { readBoundedUtf8(it.byteStream(), 8192) }.orEmpty())
                        }
                        val body = response.body ?: throw IOException(AppStrings.tr("服务端未返回文件内容"))
                        val expectedLength = body.contentLength()
                        if (expectedLength > MAX_EPUB_BYTES) throw IOException(AppStrings.tr("下载文件体积超出限制"))
                        val disposition = response.header("Content-Disposition")
                        resolvedName = DownloadFileNameResolver.resolveEpubFileName(
                            disposition,
                            startManifest.bookTitle.ifBlank { startManifest.bookId },
                        )
                        var written = 0L
                        body.byteStream().use { input ->
                            FileOutputStream(partFile).buffered().use { output ->
                                val buf = ByteArray(STREAM_BUFFER_BYTES)
                                while (true) {
                                    coroutineContext.ensureActive()
                                    val n = input.read(buf)
                                    if (n == -1) break
                                    written += n
                                    if (written > MAX_EPUB_BYTES) throw IOException(AppStrings.tr("下载文件体积超出限制"))
                                    output.write(buf, 0, n)
                                }
                                output.flush()
                            }
                        }
                        if (expectedLength >= 0L && written != expectedLength) {
                            throw IOException(AppStrings.tr("下载的文件不完整"))
                        }
                        if (written <= 0L) {
                            throw IOException(AppStrings.tr("下载的文件为空"))
                        }
                    }
                }
                store.commitEpubPartFile(scopeHash, startManifest.bookId, partFile)
            } catch (t: Throwable) {
                runCatching { partFile.delete() }
                throw t
            }
            val finalBytes = store.recomputeBookBytesOnDisk(scopeHash, startManifest.bookId)
            val latest = store.readManifest(scopeHash, startManifest.bookId) ?: startManifest
            store.writeManifest(
                latest.copy(
                    mediaKind = OfflineMediaKind.EPUB_REFLOW,
                    totalPages = 1,
                    downloadedPages = 1,
                    bytesOnDisk = finalBytes,
                    status = OfflineDownloadStatus.COMPLETED,
                    pauseReason = OfflinePauseReason.NONE,
                    errorMessage = "",
                    epubFileName = resolvedName.ifBlank { "${startManifest.bookId}.epub" },
                    updatedAtMs = wallClockMs(),
                ),
            )
        } else {
            val finalBytes = store.recomputeBookBytesOnDisk(scopeHash, startManifest.bookId)
            val latest = store.readManifest(scopeHash, startManifest.bookId) ?: startManifest
            store.writeManifest(
                latest.copy(
                    mediaKind = OfflineMediaKind.EPUB_REFLOW,
                    totalPages = 1,
                    downloadedPages = 1,
                    bytesOnDisk = finalBytes,
                    status = OfflineDownloadStatus.COMPLETED,
                    pauseReason = OfflinePauseReason.NONE,
                    errorMessage = "",
                    updatedAtMs = wallClockMs(),
                ),
            )
        }
        emitSnapshot(scopeHash, force = true)
    }

    private data class RemotePageSpec(
        val number: Int,
        val width: Int,
        val height: Int,
        val mediaType: String,
    )

    private suspend fun fetchPagesListWithRetry(
        runtime: ScopeRuntime,
        bookId: String,
    ): Pair<List<RemotePageSpec>, String> = executeWithRetry {
        val url = OfflineBatchPlanner.buildBookPagesListUrl(runtime.endpoint.origin, bookId)
        val call = httpClientProvider().newCall(buildAuthedGetRequest(runtime, url, accept = "application/json"))
        call.executeCancellable { response ->
            ServerHttp.acceptCookies(runtime.endpoint, url, response.headers.toMultimap())
            val status = response.code
            val raw = response.body?.let { ServerHttp.readText(it.byteStream(), MAX_JSON_BYTES) }.orEmpty()
            if (status !in 200..299) {
                throw classifyHttpFailure(status, raw)
            }
            val directionHint = response.header("X-FK115-Reading-Direction").orEmpty().trim()
            val array = JSONArray(raw)
            val list = ArrayList<RemotePageSpec>(array.length())
            for (i in 0 until array.length()) {
                val obj = array.optJSONObject(i) ?: continue
                val num = obj.optInt("number", i + 1)
                if (num < 1) continue
                list.add(
                    RemotePageSpec(
                        number = num,
                        width = obj.optInt("width", 0).coerceAtLeast(0),
                        height = obj.optInt("height", 0).coerceAtLeast(0),
                        mediaType = obj.optString("mediaType").trim(),
                    ),
                )
            }
            list.sortBy { it.number }
            list to directionHint
        }
    }

    private suspend fun downloadSinglePageWithRetry(
        runtime: ScopeRuntime,
        bookId: String,
        spec: RemotePageSpec,
        qualityMode: OfflineQualityMode,
    ): OfflinePageRecord = executeWithRetry {
        val url = OfflineBatchPlanner.buildPageImageUrl(runtime.endpoint.origin, bookId, spec.number, qualityMode)
        val scopeHash = runtime.scopeKey.scopeHash
        val partFile = store.createPagePartFile(scopeHash, bookId, spec.number)
        try {
            val (ext, mime, writtenBytes) = httpClientProvider()
                .newCall(buildAuthedGetRequest(runtime, url, accept = "image/*, application/octet-stream"))
                .executeCancellable { response ->
                    ServerHttp.acceptCookies(runtime.endpoint, url, response.headers.toMultimap())
                    val status = response.code
                    if (status !in 200..299) {
                        val errSnippet = response.body?.let { readBoundedUtf8(it.byteStream(), 8192) }.orEmpty()
                        throw classifyHttpFailure(status, errSnippet)
                    }
                    val body = response.body ?: throw IOException(AppStrings.tr("服务端未返回文件内容"))
                    val expectedLen = body.contentLength()
                    if (expectedLen > MAX_PAGE_BYTES) throw IOException(AppStrings.tr("下载文件体积超出限制"))
                    val contentType = response.header("Content-Type")
                    val header = ByteArray(16)
                    var headerRead = 0
                    var totalWritten = 0L

                    body.byteStream().use { input ->
                        FileOutputStream(partFile).buffered().use { output ->
                            val buf = ByteArray(STREAM_BUFFER_BYTES)
                            while (true) {
                                coroutineContext.ensureActive()
                                val count = input.read(buf)
                                if (count == -1) break
                                if (headerRead < header.size) {
                                    val copyLen = minOf(count, header.size - headerRead)
                                    System.arraycopy(buf, 0, header, headerRead, copyLen)
                                    headerRead += copyLen
                                }
                                totalWritten += count
                                if (totalWritten > MAX_PAGE_BYTES) throw IOException(AppStrings.tr("下载文件体积超出限制"))
                                output.write(buf, 0, count)
                            }
                            output.flush()
                        }
                    }
                    if (expectedLen >= 0L && totalWritten != expectedLen) {
                        throw IOException(AppStrings.tr("下载的文件不完整"))
                    }
                    if (totalWritten <= 0L) {
                        throw IOException(AppStrings.tr("下载的文件为空"))
                    }
                    val (resolvedExt, resolvedMime) = OfflineBatchPlanner.inferImageExtensionAndMime(
                        contentTypeHeader = contentType ?: spec.mediaType,
                        headerBytes = header,
                        headerLength = headerRead,
                    )
                    Triple(resolvedExt, resolvedMime, totalWritten)
                }
            val finalFile = store.commitPagePartFile(scopeHash, bookId, spec.number, ext, partFile)
            OfflinePageRecord(
                number = spec.number,
                fileName = finalFile.name,
                mediaType = mime,
                width = spec.width,
                height = spec.height,
                sizeBytes = writtenBytes,
            )
        } catch (t: Throwable) {
            runCatching { partFile.delete() }
            throw t
        }
    }

    private suspend fun fetchCoverBestEffort(runtime: ScopeRuntime, manifest: OfflineBookManifest) {
        val scopeHash = runtime.scopeKey.scopeHash
        val existing = store.coverFile(scopeHash, manifest.bookId, manifest.coverFile)
        if (existing.isFile && existing.length() > 0L) return
        val urls = listOf(
            OfflineBatchPlanner.buildBookThumbnailUrl(runtime.endpoint.origin, manifest.bookId, runtime.scopeKey.userId),
            OfflineBatchPlanner.buildSeriesThumbnailUrl(runtime.endpoint.origin, manifest.seriesId, runtime.scopeKey.userId),
        )
        for (url in urls) {
            val bytes = runCatching {
                httpClientProvider().newCall(buildAuthedGetRequest(runtime, url, accept = "image/*")).executeCancellable { resp ->
                    if (resp.code != 200) return@executeCancellable null
                    val body = resp.body ?: return@executeCancellable null
                    readBoundedBytes(body.byteStream(), MAX_FALLBACK_COVER_BYTES)
                }
            }.getOrNull()
            if (bytes != null && bytes.isNotEmpty()) {
                runCatching { store.writeCoverBytes(scopeHash, manifest.bookId, bytes) }
                return
            }
        }
    }

    private suspend fun <T> executeWithRetry(block: suspend () -> T): T {
        var attempt = 0
        while (true) {
            coroutineContext.ensureActive()
            try {
                return block()
            } catch (ce: CancellationException) {
                throw ce
            } catch (nonRetry: NonRetryableHttpException) {
                throw nonRetry
            } catch (tofu: TofuCertificateUntrustedException) {
                throw tofu
            } catch (error: Throwable) {
                TofuCertificateUntrustedException.findInCauseChain(error)?.let { throw it }
                if (attempt >= RETRY_DELAYS_MS.size) throw error
                checkEnvironmentPreconditions()?.let { throw PauseRequestedException(it) }
                sleepFn(RETRY_DELAYS_MS[attempt])
                attempt++
            }
        }
    }

    private fun buildAuthedGetRequest(runtime: ScopeRuntime, url: String, accept: String): Request {
        if (!runtime.endpoint.origin.contains(url)) {
            throw IOException(AppStrings.tr("下载地址与当前服务器不一致"))
        }
        val builder = Request.Builder()
            .url(url)
            .cacheControl(CacheControl.FORCE_NETWORK)
            .header("Accept", accept)
            .header("X-FK115-UI", "1")
        val cookie = ServerHttp.cookies(runtime.endpoint, url)
        if (cookie.isNotEmpty()) {
            builder.header("Cookie", cookie)
        }
        val cleanDevice = runtime.deviceId.trim()
        if (cleanDevice.isNotEmpty()) {
            builder.header(ServerHttp.DEVICE_ID_HEADER, cleanDevice)
        }
        val cleanUser = runtime.scopeKey.userId.trim()
        if (cleanUser.isNotEmpty()) {
            builder.header("X-FK115-User-Id", cleanUser)
        }
        return builder.get().build()
    }

    private fun classifyHttpFailure(status: Int, rawBody: String): IOException {
        var code = ""
        var serverMsg = ""
        val trimmed = rawBody.trim()
        if (trimmed.startsWith("{")) {
            runCatching {
                val obj = JSONObject(trimmed)
                code = obj.optString("code").trim().ifEmpty { obj.optString("error").trim() }
                serverMsg = obj.optString("message").trim()
            }
        }
        val msg = serverMsg.ifBlank {
            when (status) {
                401 -> AppStrings.tr("未登录或会话已失效，请返回书架登录后重试")
                403 -> AppStrings.tr("当前账号没有操作权限。")
                404 -> AppStrings.tr("要下载的文件不存在")
                409 -> AppStrings.tr("登录账号已变更，请返回书架刷新后重试")
                423 -> AppStrings.tr("此卷需要解压密码。")
                else -> AppStrings.trf("下载失败（HTTP %d）", status)
            }
        }
        return if (status in 400..499 && status != 408 && status != 429) {
            NonRetryableHttpException(status, code, msg)
        } else {
            IOException(msg)
        }
    }

    private fun emitSnapshot(scopeHash: String, force: Boolean) {
        if (!OfflinePathSafety.isValidScopeHash(scopeHash)) return
        val nowNs = clockNanos()
        val shouldEmit = synchronized(stateLock) {
            if (force || lastEmitNs == 0L || (nowNs - lastEmitNs) >= MIN_PROGRESS_EMIT_INTERVAL_NS) {
                lastEmitNs = nowNs
                true
            } else {
                false
            }
        }
        if (!shouldEmit) return
        val books = store.listManifests(scopeHash)
        val (activeId, running) = synchronized(stateLock) {
            val act = if (activeScopeHash == scopeHash) activeBookId else null
            val run = workerJob?.isActive == true
            act to run
        }
        val snapshot = OfflineQueueSnapshot.fromBooks(
            scopeHash = scopeHash,
            books = books,
            activeBookId = activeId,
            isRunning = running,
            updatedAtMs = wallClockMs(),
        )
        _queueState.value = snapshot
        onFrameEmitted?.invoke(snapshot)
    }

    private fun readBoundedUtf8(input: java.io.InputStream, maxBytes: Int): String {
        val bytes = readBoundedBytes(input, maxBytes) ?: return ""
        return String(bytes, Charsets.UTF_8)
    }

    private fun readBoundedBytes(input: java.io.InputStream, maxBytes: Int): ByteArray? = input.use { src ->
        val out = ByteArrayOutputStream()
        val buf = ByteArray(4096)
        while (true) {
            val n = src.read(buf)
            if (n == -1) break
            if (out.size() + n > maxBytes) return null
            out.write(buf, 0, n)
        }
        out.toByteArray()
    }

    companion object {
        const val DEFAULT_PAGE_CONCURRENCY = 2
        const val MAX_PAGE_CONCURRENCY = 2
        const val STORAGE_CHECK_INTERVAL_PAGES = 4
        const val MIN_PROGRESS_EMIT_INTERVAL_MS = 100L
        const val MIN_PROGRESS_EMIT_INTERVAL_NS = MIN_PROGRESS_EMIT_INTERVAL_MS * 1_000_000L
        private const val STREAM_BUFFER_BYTES = 32 * 1024
        private const val MAX_JSON_BYTES = 8 * 1024 * 1024
        private const val MAX_PAGE_BYTES = 96L * 1024L * 1024L
        private const val MAX_EPUB_BYTES = 1024L * 1024L * 1024L
        private const val MAX_FALLBACK_COVER_BYTES = 8 * 1024 * 1024
        internal val RETRY_DELAYS_MS = longArrayOf(500L, 1500L, 3000L)

        private val defaultDownloadClient: OkHttpClient by lazy {
            ServerHttp.client().newBuilder()
                .connectTimeout(15, TimeUnit.SECONDS)
                .readTimeout(90, TimeUnit.SECONDS)
                .callTimeout(5, TimeUnit.MINUTES)
                .followRedirects(false)
                .followSslRedirects(false)
                .build()
        }

        @Volatile
        private var sharedInstance: OfflineDownloadManager? = null

        @JvmStatic
        fun getInstance(context: Context): OfflineDownloadManager {
            val existing = sharedInstance
            if (existing != null) return existing
            val appCtx = context.applicationContext ?: context
            return synchronized(this) {
                sharedInstance ?: OfflineDownloadManager(
                    store = OfflineComicStore(appCtx),
                    prefs = OfflinePrefs(appCtx),
                    networkStateProvider = { queryNetworkState(appCtx) },
                    startForegroundServiceFn = { OfflineDownloadService.startIfNeeded(appCtx) },
                ).also { sharedInstance = it }
            }
        }

        @JvmStatic
        fun queryNetworkState(context: Context): OfflineNetworkState {
            val appCtx = context.applicationContext ?: context
            val cm = appCtx.getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager
                ?: return OfflineNetworkState.UNMETERED_WIFI
            val network = cm.activeNetwork ?: return OfflineNetworkState.DISCONNECTED
            val caps = cm.getNetworkCapabilities(network) ?: return OfflineNetworkState.DISCONNECTED
            val hasInternet = caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
            if (!hasInternet) return OfflineNetworkState.DISCONNECTED
            val isMetered = CellularNetworkGuard.isMetered(appCtx)
            return if (isMetered) OfflineNetworkState.METERED else OfflineNetworkState.UNMETERED_WIFI
        }

        internal fun resetInstanceForTest() {
            synchronized(this) {
                sharedInstance = null
            }
        }
    }
}
