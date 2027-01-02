// INVARIANT(§6.17)

package io.github.xjogger.fakekomga115.offline

import android.content.Context
import io.github.xjogger.fakekomga115.i18n.AppStrings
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
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.Semaphore
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.sync.withPermit
import okhttp3.OkHttpClient
import okhttp3.Request
import org.json.JSONArray
import java.io.FileOutputStream
import java.io.IOException
import java.util.concurrent.atomic.AtomicInteger
import kotlin.coroutines.coroutineContext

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
    private val httpClientProvider: () -> OkHttpClient = { OfflineHttpTransfer.defaultDownloadClient },
    private val networkStateProvider: () -> OfflineNetworkState = { OfflineNetworkState.UNMETERED_WIFI },
    private val startForegroundServiceFn: () -> Unit = {},
    private val clockNanos: () -> Long = System::nanoTime,
    private val wallClockMs: () -> Long = System::currentTimeMillis,
    private val sleepFn: suspend (Long) -> Unit = { delay(it) },
    private val pageConcurrency: Int = DEFAULT_PAGE_CONCURRENCY,
    private val onFrameEmitted: ((OfflineQueueSnapshot) -> Unit)? = null,
    private var networkMonitorHook: OfflineNetworkMonitorHook? = null,
    scope: CoroutineScope = CoroutineScope(SupervisorJob() + Dispatchers.IO),
) {
    private data class ScopeRuntime(
        val scopeKey: OfflineScopeKey,
        val endpoint: EndpointSession,
        val deviceId: String,
    )

    private class PauseRequestedException(
        val reason: OfflinePauseReason,
    ) : CancellationException("Download paused: ${reason.name}")

    private val workerScope = scope
    private val stateLock = Any()
    private val queueLoopMutex = Mutex()
    private val runtimes = LinkedHashMap<String, ScopeRuntime>()
    private var activeScopeHash: String = ""
    private var activeBookId: String? = null
    private var workerJob: Job? = null
    private var lastEmitNs: Long = 0L

    private val _queueState = MutableStateFlow(OfflineQueueSnapshot())
    val queueState: StateFlow<OfflineQueueSnapshot> = _queueState.asStateFlow()

    val settingsFlow: StateFlow<OfflineSettings>
        get() = prefs.settingsFlow

    fun bindScope(
        scope: OfflineScopeKey,
        endpoint: EndpointSession? = null,
        deviceId: String = "",
        startService: Boolean = true,
    ) {
        if (!scope.isValid) return
        val (workerActive, hasRuntime) = synchronized(stateLock) {
            activeScopeHash = scope.scopeHash
            if (endpoint != null) {
                runtimes[scope.scopeHash] = ScopeRuntime(scope, endpoint, deviceId)
            }
            (workerJob?.isActive == true) to (runtimes[scope.scopeHash] != null)
        }
        var shouldStartWorker = false
        if (!workerActive) {
            val manifests = store.listManifests(scope.scopeHash)
            val hasOrphanActive = manifests.any {
                it.status == OfflineDownloadStatus.DOWNLOADING || it.status == OfflineDownloadStatus.QUEUED
            }
            if (hasOrphanActive) {
                val now = wallClockMs()
                val prePause = if (hasRuntime) checkEnvironmentPreconditions() else OfflinePauseReason.USER
                if (prePause != null) {
                    for (item in manifests) {
                        if (item.status == OfflineDownloadStatus.DOWNLOADING || item.status == OfflineDownloadStatus.QUEUED) {
                            store.updateManifestIfExists(scope.scopeHash, item.bookId) { latest ->
                                if (latest.status == OfflineDownloadStatus.DOWNLOADING || latest.status == OfflineDownloadStatus.QUEUED) {
                                    latest.copy(
                                        status = OfflineDownloadStatus.PAUSED,
                                        pauseReason = prePause,
                                        errorMessage = "",
                                        updatedAtMs = now.coerceAtLeast(latest.updatedAtMs),
                                    )
                                } else {
                                    latest
                                }
                            }
                        }
                    }
                } else {
                    for (item in manifests) {
                        if (item.status == OfflineDownloadStatus.DOWNLOADING) {
                            store.updateManifestIfExists(scope.scopeHash, item.bookId) { latest ->
                                if (latest.status == OfflineDownloadStatus.DOWNLOADING) {
                                    latest.copy(
                                        status = OfflineDownloadStatus.QUEUED,
                                        pauseReason = OfflinePauseReason.NONE,
                                        errorMessage = "",
                                        updatedAtMs = now.coerceAtLeast(latest.updatedAtMs),
                                    )
                                } else {
                                    latest
                                }
                            }
                        }
                    }
                    shouldStartWorker = true
                }
            }
        }
        emitSnapshot(scope.scopeHash, force = true)
        syncNetworkMonitorRegistration()
        if (shouldStartWorker) {
            ensureWorkerRunning(startService = startService)
        }
    }

    /**
     * Unbinds [scopeHash] on explicit logout, server switch, or account change: pauses any
     * active/queued books in that scope and removes its runtime credentials so another account
     * can never inherit or trigger `409 USER_CONTEXT_MISMATCH` requests for it.
     */
    fun unbindScope(scopeHash: String) {
        if (!OfflinePathSafety.isValidScopeHash(scopeHash)) return
        val (jobToCancel, clearedActive) = synchronized(stateLock) {
            runtimes.remove(scopeHash)
            if (activeScopeHash == scopeHash) {
                activeScopeHash = ""
                activeBookId = null
                val j = workerJob
                workerJob = null
                j to true
            } else {
                null to false
            }
        }
        jobToCancel?.cancel(PauseRequestedException(OfflinePauseReason.USER))
        val now = wallClockMs()
        for (item in store.listManifests(scopeHash)) {
            if (item.status == OfflineDownloadStatus.DOWNLOADING || item.status == OfflineDownloadStatus.QUEUED) {
                store.updateManifestIfExists(scopeHash, item.bookId) { latest ->
                    if (latest.status == OfflineDownloadStatus.DOWNLOADING || latest.status == OfflineDownloadStatus.QUEUED) {
                        latest.copy(
                            status = OfflineDownloadStatus.PAUSED,
                            pauseReason = OfflinePauseReason.USER,
                            errorMessage = "",
                            updatedAtMs = now.coerceAtLeast(latest.updatedAtMs),
                        )
                    } else {
                        latest
                    }
                }
            }
        }
        if (clearedActive) {
            val emptySnapshot = OfflineQueueSnapshot(updatedAtMs = now)
            _queueState.value = emptySnapshot
            onFrameEmitted?.invoke(emptySnapshot)
        }
        syncNetworkMonitorRegistration()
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
        val pausedByStorage = store.availableFreeStorageBytes() < settings.minFreeStorageBytes
        val pausedByWifi = settings.wifiOnly && net != OfflineNetworkState.UNMETERED_WIFI
        val pausedByNetwork = !settings.wifiOnly && net == OfflineNetworkState.DISCONNECTED

        for (req in requests) {
            if (!OfflinePathSafety.isValidId(req.bookId) || req.seriesId.isBlank()) continue
            val existing = store.readManifest(scope.scopeHash, req.bookId)
            if (existing != null && existing.status == OfflineDownloadStatus.COMPLETED &&
                store.isBookReadyOffline(scope.scopeHash, req.bookId)
            ) {
                continue
            }
            val initialStatus = when {
                pausedByStorage || pausedByWifi || pausedByNetwork -> OfflineDownloadStatus.PAUSED
                else -> OfflineDownloadStatus.QUEUED
            }
            val initialReason = when {
                pausedByStorage -> OfflinePauseReason.LOW_STORAGE
                pausedByWifi -> OfflinePauseReason.WIFI_ONLY
                pausedByNetwork -> OfflinePauseReason.NETWORK_LOST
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
                parentBookId = req.parentBookId.ifBlank { existing?.parentBookId.orEmpty() },
            )
            store.writeManifest(manifest)
            enqueued.add(manifest)
        }

        emitSnapshot(scope.scopeHash, force = true)
        syncNetworkMonitorRegistration()
        if (!pausedByStorage && !pausedByWifi && !pausedByNetwork && enqueued.isNotEmpty()) {
            ensureWorkerRunning(startService = startService)
        }
        return enqueued
    }

    fun pauseBook(scopeHash: String, bookId: String, reason: OfflinePauseReason = OfflinePauseReason.USER) {
        if (!OfflinePathSafety.isValidScopeHash(scopeHash) || !OfflinePathSafety.isValidId(bookId)) return
        val updated = store.updateManifestIfExists(scopeHash, bookId) { existing ->
            if (existing.status == OfflineDownloadStatus.COMPLETED) existing
            else existing.copy(
                status = OfflineDownloadStatus.PAUSED,
                pauseReason = reason,
                errorMessage = "",
                updatedAtMs = wallClockMs().coerceAtLeast(existing.updatedAtMs),
            )
        } ?: return
        if (updated.status == OfflineDownloadStatus.COMPLETED) return
        val shouldCancel = synchronized(stateLock) {
            activeScopeHash == scopeHash && activeBookId == bookId
        }
        syncNetworkMonitorRegistration()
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
                store.updateManifestIfExists(scopeHash, item.bookId) { latest ->
                    if (latest.status == OfflineDownloadStatus.DOWNLOADING || latest.status == OfflineDownloadStatus.QUEUED) {
                        latest.copy(
                            status = OfflineDownloadStatus.PAUSED,
                            pauseReason = reason,
                            errorMessage = "",
                            updatedAtMs = now.coerceAtLeast(latest.updatedAtMs),
                        )
                    } else {
                        latest
                    }
                }
            }
        }
        emitSnapshot(scopeHash, force = true)
        syncNetworkMonitorRegistration()
    }

    /**
     * Cancels active downloads and deletes all non-completed (queued/downloading/paused/failed)
     * entries in [scopeHash], preserving already-completed offline comics.
     */
    fun cancelAllIncomplete(scopeHash: String = currentScopeHash()): OfflineCleanupResult {
        if (!OfflinePathSafety.isValidScopeHash(scopeHash)) return OfflineCleanupResult(0, 0L)
        val jobToCancel = synchronized(stateLock) {
            if (activeScopeHash == scopeHash) {
                val j = workerJob
                workerJob = null
                activeBookId = null
                j
            } else {
                null
            }
        }
        jobToCancel?.cancel()
        val result = store.deleteIncompleteBooks(scopeHash)
        emitSnapshot(scopeHash, force = true)
        syncNetworkMonitorRegistration()
        return result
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
                    store.updateManifestIfExists(scopeHash, item.bookId) { latest ->
                        if (latest.status == OfflineDownloadStatus.DOWNLOADING || latest.status == OfflineDownloadStatus.QUEUED) {
                            latest.copy(
                                status = OfflineDownloadStatus.PAUSED,
                                pauseReason = OfflinePauseReason.FGS_TIMEOUT,
                                errorMessage = "",
                                updatedAtMs = now.coerceAtLeast(latest.updatedAtMs),
                            )
                        } else {
                            latest
                        }
                    }
                }
            }
            emitSnapshot(scopeHash, force = true)
        }
        syncNetworkMonitorRegistration()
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
        val updated = store.updateManifestIfExists(scope.scopeHash, bookId) { existing ->
            if (existing.status == OfflineDownloadStatus.COMPLETED) existing
            else existing.copy(
                status = OfflineDownloadStatus.QUEUED,
                pauseReason = OfflinePauseReason.NONE,
                errorMessage = "",
                updatedAtMs = wallClockMs().coerceAtLeast(existing.updatedAtMs),
            )
        } ?: return
        if (updated.status == OfflineDownloadStatus.COMPLETED) return
        emitSnapshot(scope.scopeHash, force = true)
        syncNetworkMonitorRegistration()
        ensureWorkerRunning(startService = startService)
    }

    fun resumeAll(
        scope: OfflineScopeKey,
        endpoint: EndpointSession,
        deviceId: String = "",
        onlyReason: OfflinePauseReason? = null,
        startService: Boolean = true,
    ): Int {
        val reasons = onlyReason?.let { setOf(it) }
        return resumeByReasons(scope, endpoint, deviceId, reasons, startService)
    }

    private fun resumeByReasons(
        scope: OfflineScopeKey,
        endpoint: EndpointSession,
        deviceId: String = "",
        onlyReasons: Set<OfflinePauseReason>? = null,
        startService: Boolean = true,
    ): Int {
        if (!scope.isValid) return 0
        synchronized(stateLock) {
            activeScopeHash = scope.scopeHash
            runtimes[scope.scopeHash] = ScopeRuntime(scope, endpoint, deviceId)
        }
        var count = 0
        var hasQueued = false
        val now = wallClockMs()
        for (item in store.listManifests(scope.scopeHash)) {
            if (item.status == OfflineDownloadStatus.QUEUED) {
                hasQueued = true
                continue
            }
            val eligible = when {
                onlyReasons != null -> item.status == OfflineDownloadStatus.PAUSED && item.pauseReason in onlyReasons
                else -> item.status == OfflineDownloadStatus.PAUSED || item.status == OfflineDownloadStatus.FAILED
            }
            if (eligible) {
                val res = store.updateManifestIfExists(scope.scopeHash, item.bookId) { latest ->
                    if (latest.status == OfflineDownloadStatus.COMPLETED) latest
                    else latest.copy(
                        status = OfflineDownloadStatus.QUEUED,
                        pauseReason = OfflinePauseReason.NONE,
                        errorMessage = "",
                        updatedAtMs = now.coerceAtLeast(latest.updatedAtMs),
                    )
                }
                if (res != null && res.status == OfflineDownloadStatus.QUEUED) {
                    count++
                    hasQueued = true
                }
            }
        }
        emitSnapshot(scope.scopeHash, force = true)
        syncNetworkMonitorRegistration()
        if (count > 0 || hasQueued) {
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
        syncNetworkMonitorRegistration()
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
        syncNetworkMonitorRegistration()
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
        syncNetworkMonitorRegistration()
        return result
    }

    fun setQualityMode(mode: OfflineQualityMode): OfflineSettings =
        prefs.update { it.copy(qualityMode = mode) }

    fun setWifiOnly(enabled: Boolean, startService: Boolean = true): OfflineSettings {
        val updated = prefs.update { it.copy(wifiOnly = enabled) }
        val net = networkStateProvider()
        val scopeHash = currentScopeHash()
        if (OfflinePathSafety.isValidScopeHash(scopeHash)) {
            if (enabled && net != OfflineNetworkState.UNMETERED_WIFI) {
                pauseAll(scopeHash, OfflinePauseReason.WIFI_ONLY)
            } else if (!enabled) {
                if (net == OfflineNetworkState.UNMETERED_WIFI || net == OfflineNetworkState.METERED) {
                    val runtime = synchronized(stateLock) { runtimes[scopeHash] }
                    if (runtime != null) {
                        resumeByReasons(
                            scope = runtime.scopeKey,
                            endpoint = runtime.endpoint,
                            deviceId = runtime.deviceId,
                            onlyReasons = setOf(OfflinePauseReason.WIFI_ONLY, OfflinePauseReason.NETWORK_LOST),
                            startService = startService,
                        )
                    }
                } else {
                    // Disconnected while turning off wifiOnly: reclassify WIFI_ONLY -> NETWORK_LOST
                    // so returning to either cellular or Wi-Fi will auto-resume.
                    val now = wallClockMs()
                    var changed = false
                    for (item in store.listManifests(scopeHash)) {
                        if (item.status == OfflineDownloadStatus.PAUSED && item.pauseReason == OfflinePauseReason.WIFI_ONLY) {
                            store.updateManifestIfExists(scopeHash, item.bookId) { latest ->
                                if (latest.status == OfflineDownloadStatus.PAUSED && latest.pauseReason == OfflinePauseReason.WIFI_ONLY) {
                                    latest.copy(
                                        pauseReason = OfflinePauseReason.NETWORK_LOST,
                                        updatedAtMs = now.coerceAtLeast(latest.updatedAtMs),
                                    )
                                } else {
                                    latest
                                }
                            }
                            changed = true
                        }
                    }
                    if (changed) emitSnapshot(scopeHash, force = true)
                }
            }
        }
        syncNetworkMonitorRegistration()
        return updated
    }

    fun setMinFreeStorageMb(mb: Int): OfflineSettings =
        prefs.update { it.copy(minFreeStorageMb = mb) }

    fun setAutoDeleteCompleted(enabled: Boolean): OfflineSettings =
        prefs.update { it.copy(autoDeleteCompleted = enabled) }

    /**
     * Called when leaving a volume in `NativeReaderActivity`. If `autoDeleteCompleted` is enabled
     * and the persisted manifest is marked `readCompleted == true`, deletes its offline cache cleanly.
     */
    fun onBookReadingSessionClosed(scopeHash: String, bookId: String, readCompleted: Boolean): Boolean {
        if (!readCompleted || !prefs.load().autoDeleteCompleted) return false
        if (!OfflinePathSafety.isValidScopeHash(scopeHash) || !OfflinePathSafety.isValidId(bookId)) return false
        val existing = store.readManifest(scopeHash, bookId) ?: return false
        if (existing.status != OfflineDownloadStatus.COMPLETED || !existing.readCompleted) return false
        store.deleteBook(scopeHash, bookId)
        emitSnapshot(scopeHash, force = true)
        return true
    }

    /**
     * Mirrors remote book read states from online bookshelf responses into matching local offline
     * manifests so cross-device completed books become eligible for "Clear Read Cache".
     * Skips any book with unsent local offline progress in [skipBookIds].
     */
    fun syncRemoteBookReadStates(
        scopeHash: String,
        states: List<OfflineRemoteBookReadState>,
        skipBookIds: Set<String> = emptySet(),
    ) {
        if (!OfflinePathSafety.isValidScopeHash(scopeHash) || states.isEmpty()) return
        val snapshot = _queueState.value
        val existingMap = if (snapshot.scopeHash == scopeHash) snapshot.statusMap() else null
        val candidates = states.filter { state ->
            if (state.bookId in skipBookIds) return@filter false
            if (existingMap != null) {
                val m = existingMap[state.bookId]
                m != null && (m.readCompleted != state.readCompleted ||
                    (state.lastReadPage > 0 && m.lastReadPage != state.lastReadPage))
            } else {
                true
            }
        }
        if (candidates.isEmpty()) return
        workerScope.launch {
            var changed = false
            for (state in candidates) {
                val existing = store.readManifest(scopeHash, state.bookId) ?: continue
                val targetPage = if (state.lastReadPage > 0) state.lastReadPage else existing.lastReadPage.coerceAtLeast(1)
                if (existing.readCompleted != state.readCompleted || existing.lastReadPage != targetPage) {
                    store.updateReadingProgress(scopeHash, state.bookId, targetPage, state.readCompleted)
                    changed = true
                }
            }
            if (changed && currentScopeHash() == scopeHash) {
                emitSnapshot(scopeHash, force = true)
            }
        }
    }

    /**
     * Invoked by process-wide connectivity callback or tests when network status changes.
     * - Under `wifiOnly`, cellular/disconnected pauses active jobs with `WIFI_ONLY`.
     * - Without `wifiOnly`, disconnected pauses active jobs with `NETWORK_LOST`.
     * - Returning to unmetered Wi-Fi auto-resumes `WIFI_ONLY` and `NETWORK_LOST`.
     * - Returning to metered cellular when `!wifiOnly` auto-resumes `NETWORK_LOST` (and `WIFI_ONLY`).
     */
    fun onNetworkStateChanged(newState: OfflineNetworkState, startService: Boolean = true) {
        val settings = prefs.load()
        val scopeHash = currentScopeHash()
        if (!OfflinePathSafety.isValidScopeHash(scopeHash)) {
            syncNetworkMonitorRegistration()
            return
        }
        when {
            newState == OfflineNetworkState.DISCONNECTED -> {
                val reason = if (settings.wifiOnly) OfflinePauseReason.WIFI_ONLY else OfflinePauseReason.NETWORK_LOST
                pauseAll(scopeHash, reason)
            }
            settings.wifiOnly && newState != OfflineNetworkState.UNMETERED_WIFI -> {
                pauseAll(scopeHash, OfflinePauseReason.WIFI_ONLY)
            }
            newState == OfflineNetworkState.UNMETERED_WIFI -> {
                val runtime = synchronized(stateLock) { runtimes[scopeHash] }
                if (runtime != null) {
                    resumeByReasons(
                        scope = runtime.scopeKey,
                        endpoint = runtime.endpoint,
                        deviceId = runtime.deviceId,
                        onlyReasons = setOf(OfflinePauseReason.WIFI_ONLY, OfflinePauseReason.NETWORK_LOST),
                        startService = startService,
                    )
                }
            }
            newState == OfflineNetworkState.METERED && !settings.wifiOnly -> {
                val runtime = synchronized(stateLock) { runtimes[scopeHash] }
                if (runtime != null) {
                    resumeByReasons(
                        scope = runtime.scopeKey,
                        endpoint = runtime.endpoint,
                        deviceId = runtime.deviceId,
                        onlyReasons = setOf(OfflinePauseReason.NETWORK_LOST, OfflinePauseReason.WIFI_ONLY),
                        startService = startService,
                    )
                }
            }
        }
        syncNetworkMonitorRegistration()
    }

    internal fun releaseNetworkMonitor() {
        runCatching { networkMonitorHook?.setMonitoring(false) }
    }

    private fun syncNetworkMonitorRegistration() {
        val hook = networkMonitorHook ?: return
        val boundHashes = synchronized(stateLock) { runtimes.keys.toList() }
        var needsMonitor = false
        for (hash in boundHashes) {
            val items = store.listManifests(hash)
            if (items.any {
                    it.status == OfflineDownloadStatus.QUEUED ||
                        it.status == OfflineDownloadStatus.DOWNLOADING ||
                        (it.status == OfflineDownloadStatus.PAUSED &&
                            (it.pauseReason == OfflinePauseReason.WIFI_ONLY ||
                                it.pauseReason == OfflinePauseReason.NETWORK_LOST))
                }
            ) {
                needsMonitor = true
                break
            }
        }
        runCatching { hook.setMonitoring(needsMonitor) }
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
        queueLoopMutex.withLock {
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
                    } catch (pause: PauseRequestedException) {
                        pauseRemainingQueue(runtime.scopeKey.scopeHash, pause.reason)
                        break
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
                syncNetworkMonitorRegistration()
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
        if (net == OfflineNetworkState.DISCONNECTED) {
            return if (settings.wifiOnly) OfflinePauseReason.WIFI_ONLY else OfflinePauseReason.NETWORK_LOST
        }
        if (settings.wifiOnly && net != OfflineNetworkState.UNMETERED_WIFI) {
            return OfflinePauseReason.WIFI_ONLY
        }
        return null
    }

    private fun ensureRoomForBytes(expectedLength: Long) {
        if (expectedLength <= 0L) return
        val minFloor = prefs.load().minFreeStorageBytes
        val freeBytes = store.availableFreeStorageBytes()
        if (freeBytes == Long.MAX_VALUE) return
        if (freeBytes < minFloor || (freeBytes - minFloor) < expectedLength) {
            throw PauseRequestedException(OfflinePauseReason.LOW_STORAGE)
        }
    }

    private fun pauseRemainingQueue(scopeHash: String, reason: OfflinePauseReason) {
        val now = wallClockMs()
        for (item in store.listManifests(scopeHash)) {
            if (item.status == OfflineDownloadStatus.DOWNLOADING || item.status == OfflineDownloadStatus.QUEUED) {
                store.updateManifestIfExists(scopeHash, item.bookId) { latest ->
                    if (latest.status == OfflineDownloadStatus.DOWNLOADING || latest.status == OfflineDownloadStatus.QUEUED) {
                        latest.copy(
                            status = OfflineDownloadStatus.PAUSED,
                            pauseReason = reason,
                            errorMessage = "",
                            updatedAtMs = now.coerceAtLeast(latest.updatedAtMs),
                        )
                    } else {
                        latest
                    }
                }
            }
        }
        emitSnapshot(scopeHash, force = true)
    }

    private suspend fun processSingleBook(runtime: ScopeRuntime, initialManifest: OfflineBookManifest) {
        val scopeHash = runtime.scopeKey.scopeHash
        val manifest = store.updateManifestIfExists(scopeHash, initialManifest.bookId) { existing ->
            if (existing.status == OfflineDownloadStatus.COMPLETED || existing.status == OfflineDownloadStatus.PAUSED) {
                existing
            } else {
                existing.copy(
                    status = OfflineDownloadStatus.DOWNLOADING,
                    pauseReason = OfflinePauseReason.NONE,
                    errorMessage = "",
                    updatedAtMs = wallClockMs().coerceAtLeast(existing.updatedAtMs),
                )
            }
        } ?: return
        if (manifest.status != OfflineDownloadStatus.DOWNLOADING) return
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
            store.updateManifestIfExists(scopeHash, manifest.bookId) { latest ->
                if (latest.status == OfflineDownloadStatus.DOWNLOADING || latest.status == OfflineDownloadStatus.QUEUED) {
                    latest.copy(
                        status = OfflineDownloadStatus.PAUSED,
                        pauseReason = pause.reason,
                        bytesOnDisk = store.recomputeBookBytesOnDisk(scopeHash, manifest.bookId),
                        updatedAtMs = wallClockMs().coerceAtLeast(latest.updatedAtMs),
                    )
                } else {
                    latest
                }
            }
            emitSnapshot(scopeHash, force = true)
            throw pause
        } catch (ce: CancellationException) {
            throw ce
        } catch (error: Throwable) {
            val message = when (error) {
                is TofuCertificateUntrustedException -> AppStrings.tr("服务器证书尚未受信任，请重新连接后核对证书")
                is OfflineNonRetryableHttpException -> error.message ?: AppStrings.trf("下载失败（HTTP %d）", error.statusCode)
                else -> error.message?.takeIf { it.isNotBlank() } ?: AppStrings.tr("请检查网络连接后重试")
            }
            store.updateManifestIfExists(scopeHash, manifest.bookId) { latest ->
                if (latest.status == OfflineDownloadStatus.DOWNLOADING) {
                    latest.copy(
                        status = OfflineDownloadStatus.FAILED,
                        pauseReason = OfflinePauseReason.NONE,
                        errorMessage = message,
                        bytesOnDisk = store.recomputeBookBytesOnDisk(scopeHash, manifest.bookId),
                        updatedAtMs = wallClockMs().coerceAtLeast(latest.updatedAtMs),
                    )
                } else {
                    latest
                }
            }
            // Guarantee terminal frame on failure.
            emitSnapshot(scopeHash, force = true)
        }
    }

    private suspend fun downloadComicPages(runtime: ScopeRuntime, startManifest: OfflineBookManifest) {
        val scopeHash = runtime.scopeKey.scopeHash
        var manifest = startManifest
        val pagesFetch = try {
            fetchPagesListWithRetry(runtime, manifest.bookId)
        } catch (httpErr: OfflineNonRetryableHttpException) {
            if (httpErr.statusCode == 422 && httpErr.errorCode.equals("EPUB_REFLOW_UNSUPPORTED", ignoreCase = true)) {
                manifest = store.updateManifestIfDownloading(scopeHash, manifest.bookId) { latest ->
                    latest.copy(
                        mediaKind = OfflineMediaKind.EPUB_REFLOW,
                        updatedAtMs = wallClockMs().coerceAtLeast(latest.updatedAtMs),
                    )
                } ?: throw CancellationException("Book no longer downloading")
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
        val initialBytes = store.recomputeBookBytesOnDisk(scopeHash, manifest.bookId)
        manifest = store.updateManifestIfDownloading(scopeHash, manifest.bookId) { latest ->
            latest.copy(
                totalPages = totalPages,
                downloadedPages = completedRecords.size,
                readingDirection = directionHint.ifBlank { latest.readingDirection },
                bytesOnDisk = initialBytes,
                updatedAtMs = wallClockMs().coerceAtLeast(latest.updatedAtMs),
            )
        } ?: throw CancellationException("Book no longer downloading")
        emitSnapshot(scopeHash, force = true)

        val missingSpecs = pageSpecs.filter { !completedRecords.containsKey(it.number) }
        val pagesSinceStorageCheck = AtomicInteger(0)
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
                        synchronized(recordsLock) {
                            completedRecords[record.number] = record
                        }
                        emitSnapshot(scopeHash, force = false)
                    }
                }
            }
            tasks.awaitAll()
        }

        coroutineContext.ensureActive()
        val orderedRecords = ArrayList<OfflinePageRecord>(pageSpecs.size)
        for (spec in pageSpecs) {
            val rec = completedRecords[spec.number] ?: throw IOException(AppStrings.tr("下载的文件不完整"))
            orderedRecords.add(rec)
        }
        val wroteIndex = store.writePagesIndexIfDownloading(
            scopeHash,
            OfflinePagesIndex(
                bookId = manifest.bookId,
                readingDirectionHint = directionHint.ifBlank { manifest.readingDirection },
                pages = orderedRecords,
            ),
        )
        if (!wroteIndex) throw CancellationException("Book no longer downloading")

        // Fallback cover from page 1 if server thumbnail was unavailable.
        val coverTarget = store.coverFile(scopeHash, manifest.bookId, manifest.coverFile)
        if (!coverTarget.isFile || coverTarget.length() <= 0L) {
            val firstPageFile = runCatching { store.pageFile(scopeHash, manifest.bookId, orderedRecords.first()) }.getOrNull()
            if (firstPageFile != null && firstPageFile.isFile && firstPageFile.length() in 1L..MAX_FALLBACK_COVER_BYTES) {
                runCatching { store.writeCoverBytesIfExists(scopeHash, manifest.bookId, firstPageFile.readBytes()) }
            }
        }

        val finalBytes = store.recomputeBookBytesOnDisk(scopeHash, manifest.bookId)
        store.updateManifestIfDownloading(scopeHash, manifest.bookId) { latest ->
            latest.copy(
                totalPages = totalPages,
                downloadedPages = totalPages,
                bytesOnDisk = finalBytes,
                status = OfflineDownloadStatus.COMPLETED,
                pauseReason = OfflinePauseReason.NONE,
                errorMessage = "",
                readingDirection = directionHint.ifBlank { latest.readingDirection },
                updatedAtMs = wallClockMs().coerceAtLeast(latest.updatedAtMs),
            )
        } ?: throw CancellationException("Book no longer downloading")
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
            val partFile = store.createEpubPartFileIfDownloading(scopeHash, startManifest.bookId)
                ?: throw CancellationException("Book no longer downloading")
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
                            throw OfflineHttpTransfer.classifyHttpFailure(
                                status,
                                response.body?.let { OfflineHttpTransfer.readBoundedUtf8(it.byteStream(), 8192) }.orEmpty(),
                            )
                        }
                        val body = response.body ?: throw IOException(AppStrings.tr("服务端未返回文件内容"))
                        val expectedLength = body.contentLength()
                        if (expectedLength > MAX_EPUB_BYTES) throw IOException(AppStrings.tr("下载文件体积超出限制"))
                        ensureRoomForBytes(expectedLength)
                        val disposition = response.header("Content-Disposition")
                        resolvedName = DownloadFileNameResolver.resolveEpubFileName(
                            disposition,
                            startManifest.bookTitle.ifBlank { startManifest.bookId },
                        )
                        var written = 0L
                        var bytesSinceStorageCheck = 0L
                        body.byteStream().use { input ->
                            FileOutputStream(partFile).buffered().use { output ->
                                val buf = ByteArray(STREAM_BUFFER_BYTES)
                                while (true) {
                                    coroutineContext.ensureActive()
                                    val n = input.read(buf)
                                    if (n == -1) break
                                    written += n
                                    if (written > MAX_EPUB_BYTES) throw IOException(AppStrings.tr("下载文件体积超出限制"))
                                    bytesSinceStorageCheck += n
                                    if (bytesSinceStorageCheck >= STREAM_STORAGE_CHECK_INTERVAL_BYTES) {
                                        bytesSinceStorageCheck = 0L
                                        checkEnvironmentPreconditions()?.let { throw PauseRequestedException(it) }
                                    }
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
                coroutineContext.ensureActive()
                store.commitEpubAndCompleteIfDownloading(
                    scopeHash = scopeHash,
                    bookId = startManifest.bookId,
                    partFile = partFile,
                    epubFileName = resolvedName,
                    nowMs = wallClockMs(),
                ) ?: throw CancellationException("Book no longer downloading")
            } catch (t: Throwable) {
                runCatching { partFile.delete() }
                throw t
            }
        } else {
            val finalBytes = store.recomputeBookBytesOnDisk(scopeHash, startManifest.bookId)
            store.updateManifestIfDownloading(scopeHash, startManifest.bookId) { latest ->
                latest.copy(
                    mediaKind = OfflineMediaKind.EPUB_REFLOW,
                    totalPages = 1,
                    downloadedPages = 1,
                    bytesOnDisk = finalBytes,
                    status = OfflineDownloadStatus.COMPLETED,
                    pauseReason = OfflinePauseReason.NONE,
                    errorMessage = "",
                    updatedAtMs = wallClockMs().coerceAtLeast(latest.updatedAtMs),
                )
            } ?: throw CancellationException("Book no longer downloading")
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
                throw OfflineHttpTransfer.classifyHttpFailure(status, raw)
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
        val partFile = store.createPagePartFileIfDownloading(scopeHash, bookId, spec.number)
            ?: throw CancellationException("Book no longer downloading")
        try {
            val (ext, mime, writtenBytes) = httpClientProvider()
                .newCall(buildAuthedGetRequest(runtime, url, accept = "image/*, application/octet-stream"))
                .executeCancellable { response ->
                    ServerHttp.acceptCookies(runtime.endpoint, url, response.headers.toMultimap())
                    val status = response.code
                    if (status !in 200..299) {
                        val errSnippet = response.body?.let { OfflineHttpTransfer.readBoundedUtf8(it.byteStream(), 8192) }.orEmpty()
                        throw OfflineHttpTransfer.classifyHttpFailure(status, errSnippet)
                    }
                    val body = response.body ?: throw IOException(AppStrings.tr("服务端未返回文件内容"))
                    val expectedLen = body.contentLength()
                    if (expectedLen > MAX_PAGE_BYTES) throw IOException(AppStrings.tr("下载文件体积超出限制"))
                    ensureRoomForBytes(expectedLen)
                    val contentType = response.header("Content-Type")
                    val header = ByteArray(16)
                    var headerRead = 0
                    var totalWritten = 0L
                    var bytesSinceStorageCheck = 0L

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
                                bytesSinceStorageCheck += count
                                if (bytesSinceStorageCheck >= STREAM_STORAGE_CHECK_INTERVAL_BYTES) {
                                    bytesSinceStorageCheck = 0L
                                    checkEnvironmentPreconditions()?.let { throw PauseRequestedException(it) }
                                }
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
            coroutineContext.ensureActive()
            val committed = store.commitPageAndUpdateProgressIfDownloading(
                scopeHash = scopeHash,
                bookId = bookId,
                pageNumber = spec.number,
                extension = ext,
                partFile = partFile,
                mediaType = mime,
                width = spec.width,
                height = spec.height,
                writtenBytes = writtenBytes,
                nowMs = wallClockMs(),
            ) ?: throw CancellationException("Book no longer downloading")
            committed.first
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
                    OfflineHttpTransfer.readBoundedBytes(body.byteStream(), MAX_FALLBACK_COVER_BYTES)
                }
            }.getOrNull()
            if (bytes != null && bytes.isNotEmpty()) {
                runCatching { store.writeCoverBytesIfExists(scopeHash, manifest.bookId, bytes) }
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
            } catch (nonRetry: OfflineNonRetryableHttpException) {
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

    private fun buildAuthedGetRequest(runtime: ScopeRuntime, url: String, accept: String): Request =
        OfflineHttpTransfer.buildAuthedGetRequest(
            endpoint = runtime.endpoint,
            userId = runtime.scopeKey.userId,
            deviceId = runtime.deviceId,
            url = url,
            accept = accept,
        )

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

    companion object {
        const val DEFAULT_PAGE_CONCURRENCY = 2
        const val MAX_PAGE_CONCURRENCY = 2
        const val STORAGE_CHECK_INTERVAL_PAGES = 4
        const val STREAM_STORAGE_CHECK_INTERVAL_BYTES = 8L * 1024L * 1024L
        const val MIN_PROGRESS_EMIT_INTERVAL_MS = 100L
        const val MIN_PROGRESS_EMIT_INTERVAL_NS = MIN_PROGRESS_EMIT_INTERVAL_MS * 1_000_000L
        private const val STREAM_BUFFER_BYTES = 32 * 1024
        private const val MAX_JSON_BYTES = 8 * 1024 * 1024
        private const val MAX_PAGE_BYTES = 96L * 1024L * 1024L
        private const val MAX_EPUB_BYTES = 1024L * 1024L * 1024L
        private const val MAX_FALLBACK_COVER_BYTES = 8 * 1024 * 1024
        internal val RETRY_DELAYS_MS = longArrayOf(500L, 1500L, 3000L)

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
                    networkStateProvider = { OfflineNetworkMonitor.queryState(appCtx) },
                    startForegroundServiceFn = { OfflineDownloadService.startIfNeeded(appCtx) },
                ).also { mgr ->
                    mgr.networkMonitorHook = OfflineNetworkMonitor.createAndroidMonitor(appCtx) { state ->
                        mgr.onNetworkStateChanged(state)
                    }
                    sharedInstance = mgr
                }
            }
        }

        @JvmStatic
        fun queryNetworkState(context: Context): OfflineNetworkState =
            OfflineNetworkMonitor.queryState(context)

        internal fun resetInstanceForTest() {
            synchronized(this) {
                sharedInstance?.releaseNetworkMonitor()
                sharedInstance = null
            }
        }
    }
}
