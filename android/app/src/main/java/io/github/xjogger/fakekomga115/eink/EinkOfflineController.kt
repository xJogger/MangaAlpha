// INVARIANT(§6.17)

package io.github.xjogger.fakekomga115.eink

import android.app.Activity
import android.content.Context
import android.widget.Toast
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.offline.OfflineBookManifest
import io.github.xjogger.fakekomga115.offline.OfflineComicStore
import io.github.xjogger.fakekomga115.offline.OfflineDownloadManager
import io.github.xjogger.fakekomga115.offline.OfflineDownloadRequest
import io.github.xjogger.fakekomga115.offline.OfflineLastScopeRecord
import io.github.xjogger.fakekomga115.offline.OfflinePageDataSource
import io.github.xjogger.fakekomga115.offline.OfflinePrefs
import io.github.xjogger.fakekomga115.offline.OfflineQueueSnapshot
import io.github.xjogger.fakekomga115.offline.OfflineRemoteBookReadState
import io.github.xjogger.fakekomga115.offline.OfflineScopeKey
import io.github.xjogger.fakekomga115.offline.OfflineSeriesSummary
import io.github.xjogger.fakekomga115.offline.OfflineStorageStats
import io.github.xjogger.fakekomga115.reader.data.SharedPreferencesProgressQueueStore
import io.github.xjogger.fakekomga115.reader.data.progressOriginKey
import io.github.xjogger.fakekomga115.shell.EndpointSession
import io.github.xjogger.fakekomga115.shell.ServerHttp
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

/**
 * Coordinates offline download dialogs, offline bookshelf state, and offline EPUB launch for
 * [io.github.xjogger.fakekomga115.EinkBookshelfActivity] without inflating activity size.
 */
internal class EinkOfflineController(
    private val context: Context,
) {
    val manager: OfflineDownloadManager = OfflineDownloadManager.getInstance(context)
    val store: OfflineComicStore = manager.store
    val prefs: OfflinePrefs = manager.prefs

    var showBatchDialog by mutableStateOf(false)
        private set
    var batchSeriesTitle by mutableStateOf("")
        private set
    var batchCandidates by mutableStateOf<List<OfflineDownloadRequest>>(emptyList())
        private set
    var batchLoading by mutableStateOf(false)
        private set

    var actionDialogBook by mutableStateOf<EinkBookItem?>(null)
        private set
    var actionDialogSeriesTitle by mutableStateOf("")
        private set

    var showOfflineSettingsDialog by mutableStateOf(false)
        private set
    var settingsFeedback by mutableStateOf<String?>(null)
        private set

    private var batchLoadJob: Job? = null

    val hasAnyModalOpen: Boolean
        get() = showBatchDialog || actionDialogBook != null || showOfflineSettingsDialog

    fun dismissAllModals(): Boolean {
        if (actionDialogBook != null) {
            actionDialogBook = null
            return true
        }
        if (showBatchDialog) {
            batchLoadJob?.cancel()
            showBatchDialog = false
            return true
        }
        if (showOfflineSettingsDialog) {
            showOfflineSettingsDialog = false
            settingsFeedback = null
            return true
        }
        return false
    }

    fun cancelJobs() {
        batchLoadJob?.cancel()
        batchLoadJob = null
    }

    fun syncAuthenticatedScope(
        origin: ServerOrigin,
        isLocal: Boolean,
        userId: String,
        username: String,
        deviceId: String,
    ) {
        if (userId.isBlank()) return
        val scope = OfflineScopeKey.from(origin, userId, isLocal)
        if (!scope.isValid) return
        val previousScopeHash = manager.currentScopeHash()
        if (previousScopeHash.isNotEmpty() && previousScopeHash != scope.scopeHash) {
            manager.unbindScope(previousScopeHash)
        }
        prefs.saveLastScope(origin.url, isLocal, userId, username)
        manager.bindScope(scope, EndpointSession(origin, isLocal), deviceId)
    }

    /**
     * Unbinds active offline downloads and clears `lastScope` on explicit sign-out or server
     * switch so unauthenticated screens can never bypass login into the prior account's cache.
     */
    fun unbindAndClearLastScope(origin: ServerOrigin?, isLocal: Boolean, userId: String) {
        val activeHash = activeScopeKey(origin, isLocal, userId)?.scopeHash.orEmpty()
        val managerHash = manager.currentScopeHash()
        if (activeHash.isNotEmpty()) {
            manager.unbindScope(activeHash)
        }
        if (managerHash.isNotEmpty() && managerHash != activeHash) {
            manager.unbindScope(managerHash)
        }
        prefs.clearLastScope()
    }

    /**
     * Mirrors online bookshelf read progress back into local offline manifests while skipping
     * books that still have unsent local offline progress awaiting replay.
     */
    fun syncRemoteBookReadStates(
        origin: ServerOrigin,
        isLocal: Boolean,
        userId: String,
        books: List<EinkBookItem>,
    ) {
        if (books.isEmpty()) return
        val scope = activeScopeKey(origin, isLocal, userId) ?: return
        val updates = ArrayList<OfflineRemoteBookReadState>(books.size)
        for (book in books) {
            val rp = book.readProgress ?: continue
            updates.add(
                OfflineRemoteBookReadState(
                    bookId = book.id,
                    lastReadPage = rp.page,
                    readCompleted = rp.completed,
                ),
            )
        }
        if (updates.isEmpty()) return
        val pendingIds = runCatching {
            val qStore = SharedPreferencesProgressQueueStore.forContext(context)
            val originKey = progressOriginKey(origin, isLocal)
            qStore.load(originKey, userId).mapTo(HashSet()) { it.bookId }
        }.getOrDefault(emptySet())
        manager.syncRemoteBookReadStates(scope.scopeHash, updates, skipBookIds = pendingIds)
    }

    fun resolveReconnectOrigin(
        activeStage: EinkAppStage.OfflineShelf,
        currentOrigin: ServerOrigin?,
        localSnapshotOriginUrl: String?,
    ): ServerOrigin? = runCatching { ServerOrigin.parse(activeStage.originUrl) }.getOrNull()
        ?: if (activeStage.isLocal) {
            currentOrigin ?: localSnapshotOriginUrl?.takeIf { it.isNotBlank() }?.let {
                runCatching { ServerOrigin.parse(it) }.getOrNull()
            }
        } else {
            null
        }

    fun activeScopeKey(origin: ServerOrigin?, isLocal: Boolean, userId: String): OfflineScopeKey? {
        if (userId.isBlank()) return null
        val originStr = origin?.url ?: if (isLocal) ServerHttp.LOOPBACK else return null
        val scope = OfflineScopeKey.from(originStr, userId, isLocal)
        return scope.takeIf { it.isValid }
    }

    /**
     * Resolves an offline scope with at least one completed offline book for airplane-mode entry
     * from Checking / ServerSetup / Login stages.
     */
    fun findColdStartOfflineScope(
        currentOriginUrl: String,
        isLocal: Boolean,
        pinnedUserId: String,
        pinnedUsername: String,
    ): OfflineLastScopeRecord? {
        if (pinnedUserId.isNotBlank() && (currentOriginUrl.isNotBlank() || isLocal)) {
            val originStr = currentOriginUrl.ifBlank { ServerHttp.LOOPBACK }
            val candidate = OfflineScopeKey.from(originStr, pinnedUserId, isLocal)
            if (candidate.isValid && store.hasAnyOfflineBooks(candidate.scopeHash)) {
                return OfflineLastScopeRecord(originStr, isLocal, pinnedUserId, pinnedUsername)
            }
        }
        val saved = prefs.loadLastScope() ?: return null
        val scope = saved.toScopeKey()
        return if (scope.isValid && store.hasAnyOfflineBooks(scope.scopeHash)) saved else null
    }

    fun openBatchDialog(
        coroutineScope: CoroutineScope,
        api: EinkBookshelfApi,
        seriesId: String,
        seriesTitle: String,
        fallbackBooks: List<EinkBookItem>,
    ) {
        batchLoadJob?.cancel()
        batchSeriesTitle = seriesTitle
        batchCandidates = fallbackBooks.mapIndexed { idx, book ->
            EinkOfflineAndEpubHelpers.toOfflineRequest(book, seriesTitle, idx)
        }
        showBatchDialog = true
        batchLoading = true
        batchLoadJob = coroutineScope.launch {
            try {
                val all = ArrayList<EinkBookItem>()
                var page = 0
                while (page < 20) {
                    val fetched = api.seriesBooks(seriesId, page, 200)
                    all.addAll(fetched.content)
                    if (fetched.content.isEmpty() || page + 1 >= fetched.effectiveTotalPages) break
                    page++
                }
                if (all.isNotEmpty()) {
                    batchCandidates = all.mapIndexed { idx, book ->
                        EinkOfflineAndEpubHelpers.toOfflineRequest(book, seriesTitle, idx)
                    }
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: Exception) {
                // Keep already loaded page candidates as fallback.
            } finally {
                batchLoading = false
            }
        }
    }

    fun openSingleBookDialog(book: EinkBookItem, seriesTitle: String) {
        actionDialogSeriesTitle = seriesTitle
        actionDialogBook = book
    }

    fun openSettingsDialog() {
        settingsFeedback = null
        showOfflineSettingsDialog = true
    }

    fun loadSeriesSummaries(scopeHash: String): List<OfflineSeriesSummary> =
        store.listSeriesSummaries(scopeHash, completedOnly = false)

    fun loadStorageStats(scopeHash: String): OfflineStorageStats =
        store.getStorageStats(scopeHash)

    fun openOfflineEpub(
        activity: Activity,
        scopeKey: OfflineScopeKey,
        manifest: OfflineBookManifest,
        coroutineScope: CoroutineScope,
    ) {
        coroutineScope.launch {
            val result = withContext(Dispatchers.IO) {
                runCatching {
                    val source = OfflinePageDataSource(store, scopeKey)
                    source.prepareOfflineEpubForExternalViewer(activity, manifest.bookId)
                }.getOrNull()
            }
            if (result == null) {
                Toast.makeText(activity, AppStrings.tr("未找到离线 EPUB 文件"), Toast.LENGTH_SHORT).show()
                return@launch
            }
            val (opened, message) = EinkEpubExporter.openInExternalReader(
                activity,
                EinkDownloadedEpub(file = result.first, displayName = result.second),
            )
            if (!opened) {
                Toast.makeText(activity, message, Toast.LENGTH_LONG).show()
            }
        }
    }

    @Composable
    fun RenderOfflineShelf(
        scopeKey: OfflineScopeKey,
        origin: ServerOrigin?,
        isLocal: Boolean,
        username: String,
        isStandaloneStage: Boolean,
        darkMode: Boolean,
        deviceId: String,
        onBack: () -> Unit,
        onRetryConnect: (() -> Unit)?,
        onOpenBookOffline: (OfflineBookManifest) -> Unit,
        coversReleased: Boolean = false,
    ) {
        val offlineQueue by manager.queueState.collectAsState()
        val scopedQueue = if (offlineQueue.scopeHash == scopeKey.scopeHash) {
            offlineQueue
        } else {
            OfflineQueueSnapshot(scopeHash = scopeKey.scopeHash)
        }
        var availableDiskBytes by remember(scopeKey.scopeHash) { mutableLongStateOf(0L) }
        LaunchedEffect(scopeKey.scopeHash, offlineQueue.scopeHash) {
            if (offlineQueue.scopeHash != scopeKey.scopeHash) {
                withContext(Dispatchers.IO) { manager.refreshSnapshot(scopeKey.scopeHash) }
            }
        }
        LaunchedEffect(scopeKey.scopeHash, scopedQueue.books.size, scopedQueue.completedCount) {
            availableDiskBytes = withContext(Dispatchers.IO) { store.availableFreeStorageBytes() }
        }
        // Pure in-memory derivation keeps 10 Hz download recompositions free of main-thread disk I/O.
        val summaries = remember(scopedQueue.books, scopeKey.scopeHash) {
            OfflineSeriesSummary.fromManifests(scopedQueue.books, completedOnly = false) { item ->
                store.coverFileHintNoIo(scopeKey.scopeHash, item.bookId, item.coverFile)
            }
        }
        val stats = remember(scopedQueue.books, scopeKey.scopeHash, availableDiskBytes) {
            OfflineStorageStats.fromManifests(scopeKey.scopeHash, scopedQueue.books, availableDiskBytes)
        }
        EinkOfflineShelfScreen(
            username = username,
            isStandaloneOfflineStage = isStandaloneStage,
            seriesSummaries = summaries,
            queueSnapshot = scopedQueue,
            stats = stats,
            darkMode = darkMode,
            coverFileResolver = { bId, coverName -> store.coverFileHintNoIo(scopeKey.scopeHash, bId, coverName) },
            onBack = onBack,
            onRetryConnect = onRetryConnect,
            onOpenOfflineSettings = { openSettingsDialog() },
            onOpenBookOffline = onOpenBookOffline,
            onDeleteBook = { manifest -> manager.cancelAndDeleteBook(scopeKey.scopeHash, manifest.bookId) },
            onDeleteSeries = { series -> manager.deleteSeries(scopeKey.scopeHash, series.seriesId) },
            onPauseBook = { manifest -> manager.pauseBook(scopeKey.scopeHash, manifest.bookId) },
            onResumeBook = { manifest ->
                if (origin != null) {
                    manager.resumeBook(scopeKey, EndpointSession(origin, isLocal), manifest.bookId, deviceId)
                }
            },
            onDeleteCompleted = { manager.deleteCompletedBooks(scopeKey.scopeHash) },
            coversReleased = coversReleased,
        )
    }

    @Composable
    fun RenderDialogs(
        scopeKey: OfflineScopeKey?,
        origin: ServerOrigin?,
        isLocal: Boolean,
        deviceId: String,
        onOpenBookOffline: (OfflineBookManifest) -> Unit,
        onOpenOfflineShelf: (() -> Unit)?,
    ) {
        val queueSnapshot by manager.queueState.collectAsState()
        val settings by manager.settingsFlow.collectAsState()
        val activeHash = scopeKey?.scopeHash.orEmpty()
        val statusMap = queueSnapshot.takeIf { it.scopeHash == activeHash }?.statusMap().orEmpty()

        if (showBatchDialog && scopeKey != null && origin != null) {
            val existingStatuses = LinkedHashMap<String, io.github.xjogger.fakekomga115.offline.OfflineDownloadStatus>()
            for ((id, manifest) in statusMap) {
                existingStatuses[id] = manifest.status
            }
            EinkOfflineBatchDownloadDialog(
                seriesTitle = batchSeriesTitle,
                candidates = batchCandidates,
                existingStatuses = existingStatuses,
                loadingCandidates = batchLoading,
                qualityMode = settings.qualityMode,
                onEnqueuePreset = { preset ->
                    val added = manager.enqueueBatch(
                        scope = scopeKey,
                        endpoint = EndpointSession(origin, isLocal),
                        candidates = batchCandidates,
                        preset = preset,
                        deviceId = deviceId,
                    )
                    showBatchDialog = false
                    if (added.isNotEmpty()) {
                        Toast.makeText(
                            context,
                            AppStrings.trf("已加入离线下载队列（%d 卷）", added.size),
                            Toast.LENGTH_SHORT,
                        ).show()
                    }
                },
                onDismiss = {
                    batchLoadJob?.cancel()
                    showBatchDialog = false
                },
            )
        }

        val singleBook = actionDialogBook
        if (singleBook != null && scopeKey != null) {
            LaunchedEffect(singleBook.id, scopeKey.scopeHash, queueSnapshot.scopeHash) {
                if (queueSnapshot.scopeHash != scopeKey.scopeHash) {
                    withContext(Dispatchers.IO) { manager.refreshSnapshot(scopeKey.scopeHash) }
                }
            }
            val existingManifest = statusMap[singleBook.id]
            EinkOfflineBookActionDialog(
                bookTitle = singleBook.title,
                manifest = existingManifest,
                onStartDownload = {
                    if (origin != null) {
                        val req = EinkOfflineAndEpubHelpers.toOfflineRequest(singleBook, actionDialogSeriesTitle, 0)
                        manager.enqueueBooks(scopeKey, EndpointSession(origin, isLocal), listOf(req), deviceId)
                    }
                    actionDialogBook = null
                },
                onPause = {
                    manager.pauseBook(scopeKey.scopeHash, singleBook.id)
                    actionDialogBook = null
                },
                onResume = {
                    if (origin != null) {
                        manager.resumeBook(scopeKey, EndpointSession(origin, isLocal), singleBook.id, deviceId)
                    }
                    actionDialogBook = null
                },
                onOpenOffline = {
                    actionDialogBook = null
                    existingManifest?.let(onOpenBookOffline)
                },
                onDelete = {
                    manager.cancelAndDeleteBook(scopeKey.scopeHash, singleBook.id)
                    actionDialogBook = null
                },
                onDismiss = { actionDialogBook = null },
            )
        }

        if (showOfflineSettingsDialog && scopeKey != null) {
            val scopedQueue = queueSnapshot.takeIf { it.scopeHash == scopeKey.scopeHash }
                ?: OfflineQueueSnapshot(scopeHash = scopeKey.scopeHash)
            var dialogAvailableBytes by remember(scopeKey.scopeHash) { mutableLongStateOf(0L) }
            LaunchedEffect(showOfflineSettingsDialog, scopeKey.scopeHash, scopedQueue.books.size, scopedQueue.completedCount) {
                if (queueSnapshot.scopeHash != scopeKey.scopeHash) {
                    withContext(Dispatchers.IO) { manager.refreshSnapshot(scopeKey.scopeHash) }
                }
                dialogAvailableBytes = withContext(Dispatchers.IO) { store.availableFreeStorageBytes() }
            }
            val stats = remember(scopedQueue.books, scopeKey.scopeHash, dialogAvailableBytes) {
                OfflineStorageStats.fromManifests(scopeKey.scopeHash, scopedQueue.books, dialogAvailableBytes)
            }
            EinkOfflineSettingsDialog(
                settings = settings,
                stats = stats,
                queueSnapshot = scopedQueue,
                feedbackMessage = settingsFeedback,
                onQualityChange = { manager.setQualityMode(it) },
                onWifiOnlyChange = { manager.setWifiOnly(it) },
                onAutoDeleteChange = { manager.setAutoDeleteCompleted(it) },
                onMinFreeStorageChange = { manager.setMinFreeStorageMb(it) },
                onPauseAll = { manager.pauseAll(scopeKey.scopeHash) },
                onResumeAll = {
                    if (origin != null) {
                        manager.resumeAll(scopeKey, EndpointSession(origin, isLocal), deviceId)
                    }
                },
                onDeleteCompleted = {
                    val res = manager.deleteCompletedBooks(scopeKey.scopeHash)
                    settingsFeedback = if (res.deletedBooks > 0) {
                        AppStrings.trf("已清理 %1\$d 卷已读离线漫画，释放 %2\$s", res.deletedBooks, formatByteSize(res.freedBytes))
                    } else {
                        AppStrings.tr("暂无可清理的已读离线漫画")
                    }
                },
                onClearScope = {
                    val res = manager.clearScope(scopeKey.scopeHash)
                    settingsFeedback = AppStrings.trf("已清空 %1\$d 卷缓存，释放 %2\$s", res.deletedBooks, formatByteSize(res.freedBytes))
                },
                onOpenOfflineShelf = onOpenOfflineShelf?.let { action ->
                    {
                        showOfflineSettingsDialog = false
                        action()
                    }
                },
                onDismiss = {
                    showOfflineSettingsDialog = false
                    settingsFeedback = null
                },
            )
        }
    }
}
