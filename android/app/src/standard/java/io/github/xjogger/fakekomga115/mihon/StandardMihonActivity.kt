// INVARIANT(§6.12, §6.16, §6.17)
// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.net.ConnectivityManager
import android.net.Network
import android.os.Build
import android.os.Bundle
import android.widget.Toast
import androidx.activity.OnBackPressedCallback
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AppCompatActivity
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.NavigationBar
import androidx.compose.material3.NavigationBarItem
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.EinkBookshelfActivity
import io.github.xjogger.fakekomga115.ReaderService
import io.github.xjogger.fakekomga115.eink.EinkDownloadedEpub
import io.github.xjogger.fakekomga115.eink.EinkEpubExporter
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.offline.OfflineBookManifest
import io.github.xjogger.fakekomga115.offline.OfflineDownloadManager
import io.github.xjogger.fakekomga115.offline.OfflineDownloadStatus
import io.github.xjogger.fakekomga115.offline.OfflineLastScopeRecord
import io.github.xjogger.fakekomga115.offline.OfflineMediaKind
import io.github.xjogger.fakekomga115.offline.OfflinePageDataSource
import io.github.xjogger.fakekomga115.offline.OfflineQueueSnapshot
import io.github.xjogger.fakekomga115.offline.OfflineScopeKey
import io.github.xjogger.fakekomga115.offline.OfflineSeriesSummary
import io.github.xjogger.fakekomga115.offline.OfflineStorageStats
import io.github.xjogger.fakekomga115.reader.data.ReaderProgressReplayer
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs
import io.github.xjogger.fakekomga115.shell.DiagnosticsLog
import io.github.xjogger.fakekomga115.shell.EmbeddedServerBinding
import io.github.xjogger.fakekomga115.shell.EndpointSession
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerHttp
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import io.github.xjogger.fakekomga115.shell.TofuCertStore
import io.github.xjogger.fakekomga115.shell.TofuCertificateUntrustedException
import io.github.xjogger.fakekomga115.updater.AutoUpdateChecker
import io.github.xjogger.fakekomga115.updater.GitHubApkUpdater
import io.github.xjogger.fakekomga115.updater.UpdateInstaller
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import mobile.Instance

/**
 * Default Android Standard native Mihon 4-Tab Compose host shell (`MA-P04`).
 *
 * Delegates domain data loading & offline batching to [StandardMihonDataController] and keeps
 * Activity responsibilities focused on session/auth lifecycle, embedded Go server binding,
 * reader/admin intent routing, updates, and 4-Tab navigation chrome.
 */
class StandardMihonActivity : AppCompatActivity() {
    private val uiScope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)

    private lateinit var bootstrap: AppBootstrapPrefs
    private lateinit var mihonPrefs: StandardMihonPrefs
    private lateinit var offlineManager: OfflineDownloadManager
    private lateinit var coverLoader: StandardMihonCoverLoader
    private lateinit var data: StandardMihonDataController

    private var localBinding: EmbeddedServerBinding? = null
    private var localGuardToken: String? = null
    private var networkCallback: ConnectivityManager.NetworkCallback? = null

    private var activeOrigin by mutableStateOf<ServerOrigin?>(null)
    private var isLocalMode by mutableStateOf(false)
    private var authStatus by mutableStateOf<MihonAuthStatus?>(null)
    private var activeScopeKey by mutableStateOf<OfflineScopeKey?>(null)
    private var stage by mutableStateOf<MihonAppStage>(MihonAppStage.Checking(""))
    private var authBusy by mutableStateOf(false)

    private var activeTab by mutableStateOf(MihonBottomTab.HOME)
    private var favoritesSubTab by mutableStateOf(MihonFavoritesSubTab.COLLECTIONS)
    private var overlayRoute by mutableStateOf<MihonOverlayRoute>(MihonOverlayRoute.None)

    private var localServerState by mutableStateOf(LocalServerUiState())
    private var updateState by mutableStateOf(UpdateUiState())
    private var cachedRelease: GitHubApkUpdater.Release? = null
    private var homeUpdateBannerVersion by mutableStateOf<String?>(null)

    private var pendingTofuError by mutableStateOf<TofuCertificateUntrustedException?>(null)
    private var pendingTofuRetry: (() -> Unit)? = null
    private var connectJob: Job? = null

    private val safFolderPicker = registerForActivityResult(ActivityResultContracts.OpenDocumentTree()) { uri ->
        if (uri == null) return@registerForActivityResult
        try {
            contentResolver.takePersistableUriPermission(uri, Intent.FLAG_GRANT_READ_URI_PERMISSION)
            mihonPrefs.addSafFolder(uri.toString())
            Toast.makeText(this, MihonStrings.tr(MihonText.SAF_AUTHORIZED), Toast.LENGTH_LONG).show()
        } catch (_: SecurityException) {
            DiagnosticsLog.append(this, "error", "android_saf", "mihon_pick_folder", "SECURITY_EXCEPTION", "")
            Toast.makeText(this, MihonStrings.tr(MihonText.SAF_PERM_FAILED), Toast.LENGTH_LONG).show()
        }
    }

    private val localServerListener = object : EmbeddedServerBinding.Listener {
        override fun onStateChanged(instance: Instance?, message: String?) {
            runOnUiThread { handleLocalServerUpdate(instance, message) }
        }

        override fun onDisconnected() {
            runOnUiThread { handleLocalServerUpdate(null, MihonStrings.tr(MihonText.LOCAL_STOPPED)) }
        }

        override fun onBindError(error: RuntimeException) {
            runOnUiThread { handleLocalServerUpdate(null, MihonStrings.tr(MihonText.LOCAL_START_FAILED)) }
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        ServerHttp.init(this)
        super.onCreate(savedInstanceState)
        bootstrap = AppBootstrapPrefs(this)
        mihonPrefs = StandardMihonPrefs(this)
        AppStrings.init(this)
        offlineManager = OfflineDownloadManager.getInstance(this)
        coverLoader = StandardMihonCoverLoader(
            context = this,
            deviceId = bootstrap.deviceId(),
            isLocalProvider = { isLocalMode },
            apiKeyProvider = { activeOrigin?.let { mihonPrefs.apiKeyForOrigin(it.url) }.orEmpty() },
        )
        data = StandardMihonDataController(
            context = this,
            uiScope = uiScope,
            mihonPrefs = mihonPrefs,
            offlineManager = offlineManager,
            apiProvider = ::currentApi,
            originProvider = { activeOrigin },
            isLocalProvider = { isLocalMode },
            deviceIdProvider = { bootstrap.deviceId() },
            scopeKeyProvider = { activeScopeKey },
            canViewNsfwProvider = { authStatus?.canViewNsfw == true || (data.accountProfile?.allowNsfw == true && data.accountProfile?.showNsfw == true) },
            onSessionExpired = ::handleSessionExpired,
        )

        if (redirectToEinkIfEnabled()) return

        registerBackHandler()
        registerNetworkCallback()
        uiScope.launch(Dispatchers.IO) { UpdateInstaller.cleanupStaleApks(applicationContext, null) }

        setContent { RootContent() }
        bootstrapSession()
    }

    override fun onResume() {
        super.onResume()
        if (redirectToEinkIfEnabled()) return
        AppStrings.init(this)
        activeOrigin?.let { PlatformCookieStore.reconcileWithCookieManager(it.url) }
        replayPendingProgress()
        if (stage == MihonAppStage.MainShell) {
            if (!isLocalMode) refreshAutoUpdateBanner()
            refreshLocalServerUiSnapshot()
        }
    }

    override fun onDestroy() {
        unregisterNetworkCallback()
        localBinding?.close()
        localBinding = null
        coverLoader.evictMemoryForReader()
        uiScope.cancel()
        super.onDestroy()
    }

    @Deprecated("Deprecated in Java")
    override fun onActivityResult(requestCode: Int, resultCode: Int, dataIntent: Intent?) {
        @Suppress("DEPRECATION")
        super.onActivityResult(requestCode, resultCode, dataIntent)
        if (requestCode == StandardMihonLaunchHelpers.REQUEST_NATIVE_READER) {
            replayPendingProgress()
            activeScopeKey?.let { offlineManager.refreshSnapshot(it.scopeHash) }
            if (stage == MihonAppStage.MainShell) {
                when (val route = overlayRoute) {
                    is MihonOverlayRoute.SeriesDetail -> data.loadSeriesDetail(route.seriesId)
                    MihonOverlayRoute.History -> data.loadHistory(reset = true)
                    MihonOverlayRoute.None -> if (activeTab == MihonBottomTab.HOME) data.loadHome()
                }
            }
        }
    }

    private fun redirectToEinkIfEnabled(): Boolean {
        if (!bootstrap.isEinkMode()) return false
        val mode = bootstrap.mode()
        if (mode != AppBootstrapPrefs.Mode.REMOTE && mode != AppBootstrapPrefs.Mode.LOCAL) return false
        if (mode == AppBootstrapPrefs.Mode.LOCAL) {
            runCatching { startForegroundService(Intent(this, ReaderService::class.java)) }
        }
        startActivity(
            Intent(this, EinkBookshelfActivity::class.java)
                .addFlags(Intent.FLAG_ACTIVITY_CLEAR_TOP or Intent.FLAG_ACTIVITY_SINGLE_TOP),
        )
        finish()
        return true
    }

    private fun registerBackHandler() {
        onBackPressedDispatcher.addCallback(
            this,
            object : OnBackPressedCallback(true) {
                override fun handleOnBackPressed() {
                    when {
                        data.showBatchDownloadSheet -> data.dismissBatchDownloadSheet()
                        data.singleBookActionTarget != null -> data.singleBookActionTarget = null
                        data.detailState.activePackBook != null -> data.closeVirtualPackDrawer()
                        overlayRoute != MihonOverlayRoute.None -> overlayRoute = MihonOverlayRoute.None
                        data.favoritesState.activeCollection != null && activeTab == MihonBottomTab.FAVORITES -> data.closeCollection()
                        data.favoritesState.activeReadList != null && activeTab == MihonBottomTab.FAVORITES -> data.closeReadList()
                        stage == MihonAppStage.MainShell && activeTab != MihonBottomTab.HOME -> activeTab = MihonBottomTab.HOME
                        else -> {
                            isEnabled = false
                            onBackPressedDispatcher.onBackPressed()
                        }
                    }
                }
            },
        )
    }

    @Composable
    private fun RootContent() {
        val mihonSettings by mihonPrefs.settingsFlow.collectAsState()
        val offlineSettings by offlineManager.settingsFlow.collectAsState()
        val offlineQueue by offlineManager.queueState.collectAsState()
        val scopeHash = activeScopeKey?.scopeHash.orEmpty()
        val scopedQueue = remember(offlineQueue, scopeHash) {
            if (offlineQueue.scopeHash == scopeHash && scopeHash.isNotEmpty()) offlineQueue
            else OfflineQueueSnapshot(scopeHash = scopeHash)
        }
        val statusMap = remember(scopedQueue.books) { scopedQueue.statusMap() }
        val offlineSeriesIds = remember(scopedQueue.books) {
            scopedQueue.books.asSequence().filter { it.status == OfflineDownloadStatus.COMPLETED }.map { it.seriesId }.toHashSet()
        }
        val offlineSummaries = remember(scopedQueue.books, scopeHash) {
            OfflineSeriesSummary.fromManifests(scopedQueue.books, completedOnly = false) { item ->
                if (scopeHash.isNotEmpty()) offlineManager.store.coverFileHintNoIo(scopeHash, item.bookId, item.coverFile) else null
            }
        }
        var availableDiskBytes by remember(scopeHash) { mutableLongStateOf(0L) }
        LaunchedEffect(scopeHash, scopedQueue.books.size, scopedQueue.completedCount) {
            availableDiskBytes = withContext(Dispatchers.IO) { offlineManager.store.availableFreeStorageBytes() }
        }
        val offlineStats = remember(scopedQueue.books, scopeHash, availableDiskBytes) {
            OfflineStorageStats.fromManifests(scopeHash, scopedQueue.books, availableDiskBytes)
        }
        val hasColdOffline = remember(stage) { findColdOfflineScope() != null }

        MangaAlphaMihonTheme(themeMode = mihonSettings.themeMode, amoledPureBlack = mihonSettings.amoledPureBlack) {
            when (val cur = stage) {
                is MihonAppStage.Checking -> StandardMihonCheckingScreen(
                    message = cur.message.ifBlank { mtr(MihonText.CONNECTING_SERVER) },
                    hasOfflineFallback = hasColdOffline,
                    onOpenOfflineShelf = ::enterOfflineShelfFromColdStart,
                    onSwitchServer = ::switchToSetupStage,
                )
                is MihonAppStage.Setup -> StandardMihonSetupScreen(
                    initialUrl = cur.initialUrl,
                    errorMessage = cur.errorMessage,
                    unclaimedOriginUrl = cur.unclaimedOriginUrl,
                    busy = authBusy,
                    hasOfflineFallback = hasColdOffline,
                    onConnectRemote = ::connectRemoteServer,
                    onStartLocalEmbedded = ::enableLocalEmbeddedMode,
                    onOpenLocalSetupAdmin = { url -> openAdminWebPath(AdminWebViewActivity.PATH_SETUP, url) },
                    onOpenOfflineShelf = ::enterOfflineShelfFromColdStart,
                    onSwitchToEink = { StandardMihonLaunchHelpers.launchEinkModeAndFinish(this) },
                )
                is MihonAppStage.Login -> StandardMihonLoginScreen(
                    originUrl = cur.originUrl,
                    isLocal = cur.isLocal,
                    reason = cur.reason,
                    busy = authBusy,
                    hasOfflineFallback = hasColdOffline,
                    onLoginPassword = ::performPasswordLogin,
                    onLoginApiKey = ::performApiKeyLogin,
                    onSwitchServer = ::switchToSetupStage,
                    onOpenOfflineShelf = ::enterOfflineShelfFromColdStart,
                )
                MihonAppStage.MainShell -> MainShellContent(
                    mihonSettings = mihonSettings,
                    offlineSettings = offlineSettings,
                    scopedQueue = scopedQueue,
                    statusMap = statusMap,
                    offlineSeriesIds = offlineSeriesIds,
                    offlineSummaries = offlineSummaries,
                    offlineStats = offlineStats,
                    scopeHash = scopeHash,
                )
            }

            RenderGlobalModals(offlineSettings.qualityMode, statusMap)
        }
    }

    @Composable
    private fun RenderGlobalModals(
        qualityMode: io.github.xjogger.fakekomga115.offline.OfflineQualityMode,
        statusMap: Map<String, OfflineBookManifest>,
    ) {
        pendingTofuError?.let { tofuErr ->
            TofuTrustDialog(
                error = tofuErr,
                onTrust = {
                    TofuCertStore.pin(tofuErr.originUrl, tofuErr.sha256Hex)
                    val retry = pendingTofuRetry
                    pendingTofuError = null
                    pendingTofuRetry = null
                    retry?.invoke()
                },
                onDismiss = {
                    pendingTofuError = null
                    pendingTofuRetry = null
                },
            )
        }

        if (data.showBatchDownloadSheet) {
            StandardMihonDownloadSheet(
                seriesTitle = data.batchSheetSeriesTitle,
                candidates = data.batchSheetCandidates,
                existingStatuses = statusMap.mapValues { it.value.status },
                loadingCandidates = data.batchSheetLoading,
                qualityMode = qualityMode,
                onEnqueuePreset = data::enqueueBatchOfflinePreset,
                onDismiss = data::dismissBatchDownloadSheet,
            )
        }

        data.singleBookActionTarget?.let { (book, manifest) ->
            SingleBookOfflineActionDialog(
                book = book,
                manifest = manifest,
                onDownload = {
                    data.singleBookActionTarget = null
                    data.enqueueSingleBookOffline(book)
                },
                onPause = {
                    data.singleBookActionTarget = null
                    activeScopeKey?.let { offlineManager.pauseBook(it.scopeHash, book.id) }
                },
                onResume = {
                    data.singleBookActionTarget = null
                    val scope = activeScopeKey
                    val orig = activeOrigin
                    if (scope != null && orig != null) {
                        offlineManager.resumeBook(scope, EndpointSession(orig, isLocalMode), book.id, bootstrap.deviceId())
                    }
                },
                onOpenOffline = {
                    data.singleBookActionTarget = null
                    if (manifest != null) openOfflineBook(manifest)
                },
                onDelete = {
                    data.singleBookActionTarget = null
                    activeScopeKey?.let { offlineManager.cancelAndDeleteBook(it.scopeHash, book.id) }
                },
                onDismiss = { data.singleBookActionTarget = null },
            )
        }
    }

    @Composable
    private fun MainShellContent(
        mihonSettings: StandardMihonSettings,
        offlineSettings: io.github.xjogger.fakekomga115.offline.OfflineSettings,
        scopedQueue: OfflineQueueSnapshot,
        statusMap: Map<String, OfflineBookManifest>,
        offlineSeriesIds: Set<String>,
        offlineSummaries: List<OfflineSeriesSummary>,
        offlineStats: OfflineStorageStats,
        scopeHash: String,
    ) {
        val currentUserId = authStatus?.userId ?: activeScopeKey?.userId.orEmpty()
        val canViewNsfw = authStatus?.canViewNsfw == true || (data.accountProfile?.allowNsfw == true && data.accountProfile?.showNsfw == true)

        when (val overlay = overlayRoute) {
            is MihonOverlayRoute.SeriesDetail -> {
                StandardMihonSeriesDetailScreen(
                    origin = activeOrigin,
                    userId = currentUserId,
                    coverLoader = coverLoader,
                    uiState = data.detailState,
                    offlineStatusMap = statusMap,
                    collections = data.favoritesState.collections,
                    onBack = { overlayRoute = MihonOverlayRoute.None },
                    onRefresh = { data.loadSeriesDetail(overlay.seriesId) },
                    onAuthorClick = ::jumpToLibraryWithAuthor,
                    onGenreClick = ::jumpToLibraryWithGenre,
                    onTagClick = ::jumpToLibraryWithTag,
                    onOpenBook = ::openOnlineBook,
                    onOpenVirtualPackDrawer = data::openVirtualPackDrawer,
                    onCloseVirtualPackDrawer = data::closeVirtualPackDrawer,
                    onParseBookVirtualChapters = data::parseBookVirtualChapters,
                    onBookDownloadAction = data::handleSingleBookDownloadIcon,
                    onOpenBatchDownload = data::openBatchDownloadForDetail,
                    onToggleSeriesRead = { markRead -> data.toggleSeriesReadState(overlay.seriesId, markRead) },
                    onUpdateCollections = { sel, newName -> data.updateSeriesCollections(overlay.seriesId, sel, newName) },
                )
                return
            }
            MihonOverlayRoute.History -> {
                StandardMihonHistoryScreen(
                    origin = activeOrigin,
                    userId = currentUserId,
                    coverLoader = coverLoader,
                    uiState = data.historyState,
                    onBack = { overlayRoute = MihonOverlayRoute.None },
                    onRefresh = { data.loadHistory(reset = true) },
                    onLoadMore = { data.loadHistory(reset = false) },
                    onResumeBook = { book -> openOnlineBook(book, book.resumePage) },
                    onOpenSeries = ::openSeriesDetail,
                    onDeleteProgress = data::deleteHistoryBookProgress,
                )
                return
            }
            MihonOverlayRoute.None -> Unit
        }

        Scaffold(
            bottomBar = {
                NavigationBar {
                    MihonBottomTab.entries.forEach { tab ->
                        val icon = when (tab) {
                            MihonBottomTab.HOME -> StandardMihonIcons.Home
                            MihonBottomTab.LIBRARY -> StandardMihonIcons.Library
                            MihonBottomTab.FAVORITES -> StandardMihonIcons.Favorites
                            MihonBottomTab.SETTINGS -> StandardMihonIcons.Settings
                        }
                        NavigationBarItem(
                            selected = activeTab == tab,
                            onClick = { selectBottomTab(tab) },
                            icon = { Icon(icon, contentDescription = mtr(tab.labelKey)) },
                            label = { Text(mtr(tab.labelKey), maxLines = 1, overflow = TextOverflow.Ellipsis) },
                        )
                    }
                }
            },
        ) { innerPadding ->
            Box(modifier = Modifier.fillMaxSize().padding(innerPadding)) {
                when (activeTab) {
                    MihonBottomTab.HOME -> StandardMihonHomeScreen(
                        serverTitle = if (isLocalMode) mtr(MihonText.EMBEDDED_LOCAL_LABEL) else activeOrigin?.url.orEmpty(),
                        origin = activeOrigin,
                        userId = currentUserId,
                        coverLoader = coverLoader,
                        uiState = data.homeState,
                        offlineSeriesIds = offlineSeriesIds,
                        availableUpdateVersion = homeUpdateBannerVersion,
                        onOpenHistory = ::openHistoryScreen,
                        onRefresh = data::loadHome,
                        onOpenOfflineShelf = ::jumpToOfflineDownloadsTab,
                        onOpenUpdateSettings = { activeTab = MihonBottomTab.SETTINGS },
                        onDismissUpdateBanner = {
                            homeUpdateBannerVersion?.let { AutoUpdateChecker.dismissVersion(this@StandardMihonActivity, it) }
                            homeUpdateBannerVersion = null
                        },
                        onResumeBook = { book -> openOnlineBook(book, book.resumePage) },
                        onOpenSeries = ::openSeriesDetail,
                    )
                    MihonBottomTab.LIBRARY -> StandardMihonLibraryScreen(
                        origin = activeOrigin,
                        userId = currentUserId,
                        coverLoader = coverLoader,
                        libraries = data.libraries,
                        filterState = data.libraryFilter,
                        canViewNsfw = canViewNsfw,
                        gridDensity = mihonSettings.gridDensity,
                        uiState = data.libraryState,
                        offlineSeriesIds = offlineSeriesIds,
                        genres = data.genres,
                        tags = data.tags,
                        onFilterChange = data::applyLibraryFilter,
                        onLoadMore = { data.loadLibrarySeries(reset = false) },
                        onRefresh = {
                            data.loadLibrarySeries(reset = true)
                            data.loadTaxonomy()
                        },
                        onOpenSeries = ::openSeriesDetail,
                    )
                    MihonBottomTab.FAVORITES -> StandardMihonFavoritesScreen(
                        selectedSubTab = favoritesSubTab,
                        onSelectSubTab = ::selectFavoritesSubTab,
                        origin = activeOrigin,
                        userId = currentUserId,
                        coverLoader = coverLoader,
                        uiState = data.favoritesState,
                        offlineSeriesSummaries = offlineSummaries,
                        offlineQueue = scopedQueue,
                        offlineStats = offlineStats,
                        offlineSeriesIds = offlineSeriesIds,
                        coverFileResolver = { bid, cname ->
                            if (scopeHash.isNotEmpty()) offlineManager.store.coverFileHintNoIo(scopeHash, bid, cname) else null
                        },
                        savingPageFavImage = data.savingPageFav,
                        onRefresh = { data.loadFavoritesTab(favoritesSubTab, reset = true) },
                        onOpenCollection = data::openCollection,
                        onCloseCollection = data::closeCollection,
                        onOpenReadList = data::openReadList,
                        onCloseReadList = data::closeReadList,
                        onOpenSeries = ::openSeriesDetail,
                        onOpenOnlineBook = { book -> openOnlineBook(book, book.resumePage) },
                        onLoadMorePageFavorites = { data.loadPageFavorites(reset = false) },
                        onJumpPageFavorite = { fav ->
                            val synthetic = MihonBook(
                                id = fav.bookId,
                                seriesId = fav.seriesId,
                                seriesTitle = fav.seriesTitle,
                                name = fav.bookTitle,
                                title = fav.bookTitle,
                                readPage = fav.pageNumber,
                            )
                            openOnlineBook(synthetic, fav.pageNumber)
                        },
                        onSavePageFavoriteOriginal = data::savePageFavoriteImage,
                        onDeletePageFavorite = data::deletePageFavorite,
                        onOpenOfflineBook = ::openOfflineBook,
                        onPauseOfflineBook = { m -> activeScopeKey?.let { offlineManager.pauseBook(it.scopeHash, m.bookId) } },
                        onResumeOfflineBook = { m ->
                            val scope = activeScopeKey
                            val orig = activeOrigin
                            if (scope != null && orig != null) {
                                offlineManager.resumeBook(scope, EndpointSession(orig, isLocalMode), m.bookId, bootstrap.deviceId())
                            }
                        },
                        onDeleteOfflineBook = { m -> activeScopeKey?.let { offlineManager.cancelAndDeleteBook(it.scopeHash, m.bookId) } },
                        onDeleteOfflineSeries = { s -> activeScopeKey?.let { offlineManager.deleteSeries(it.scopeHash, s.seriesId) } },
                        onPauseAllOffline = { activeScopeKey?.let { offlineManager.pauseAll(it.scopeHash) } },
                        onResumeAllOffline = data::resumeAllOfflineDownloads,
                        onClearReadOffline = data::clearReadOfflineCache,
                    )
                    MihonBottomTab.SETTINGS -> StandardMihonSettingsScreen(
                        serverUrl = activeOrigin?.url ?: bootstrap.remoteUrl(),
                        authStatus = authStatus,
                        accountProfile = data.accountProfile,
                        mihonSettings = mihonSettings,
                        offlineSettings = offlineSettings,
                        offlineStats = offlineStats,
                        offlineQueue = scopedQueue,
                        localServer = localServerState,
                        updateState = updateState,
                        onSwitchServer = ::switchToSetupStage,
                        onLogout = ::performLogout,
                        onStartLocalServer = ::enableLocalEmbeddedMode,
                        onStopLocalServer = ::stopLocalEmbeddedServer,
                        onPickSafFolder = { runCatching { safFolderPicker.launch(null) } },
                        onToggleLan = ::applyLanSettings,
                        onCopyLanUrl = ::copyTextToClipboard,
                        onOpenAdminWeb = { path -> openAdminWebPath(path) },
                        onThemeModeChange = { mode -> mihonPrefs.update { it.copy(themeMode = mode) } },
                        onAmoledChange = { enabled -> mihonPrefs.update { it.copy(amoledPureBlack = enabled) } },
                        onLanguageChange = { code ->
                            AppStrings.setLanguage(this@StandardMihonActivity, code)
                            localBinding?.binder?.refreshNotificationLanguage()
                        },
                        onGridDensityChange = { density -> mihonPrefs.update { it.copy(gridDensity = density) } },
                        onLowBandwidthChange = { enabled -> data.updateServerPreferences(lowBandwidthMode = enabled) },
                        onShowNsfwChange = { enabled ->
                            data.updateServerPreferences(showNsfw = enabled) { next ->
                                authStatus = authStatus?.copy(showNsfw = next)
                            }
                        },
                        onHiddenLibrariesSave = { ids -> data.updateServerPreferences(hiddenLibraryIds = ids) },
                        onOpenHistory = ::openHistoryScreen,
                        onOfflineQualityChange = { offlineManager.setQualityMode(it) },
                        onOfflineWifiOnlyChange = { offlineManager.setWifiOnly(it) },
                        onOfflineAutoDeleteChange = { offlineManager.setAutoDeleteCompleted(it) },
                        onOfflineStorageFloorChange = { offlineManager.setMinFreeStorageMb(it) },
                        onClearReadOffline = data::clearReadOfflineCache,
                        onPauseAllOffline = { activeScopeKey?.let { offlineManager.pauseAll(it.scopeHash) } },
                        onResumeAllOffline = data::resumeAllOfflineDownloads,
                        onOpenOfflineShelf = ::jumpToOfflineDownloadsTab,
                        onSwitchToEink = { StandardMihonLaunchHelpers.launchEinkModeAndFinish(this@StandardMihonActivity) },
                        onCheckUpdate = ::checkAppUpdateManual,
                        onInstallUpdate = ::downloadAndInstallAppUpdate,
                    )
                }
            }
        }
    }

    private fun currentApi(): StandardMihonApi? {
        val origin = activeOrigin ?: return null
        return StandardMihonApi(
            origin = origin,
            isLocal = isLocalMode,
            deviceId = bootstrap.deviceId(),
            userIdProvider = { authStatus?.userId ?: activeScopeKey?.userId.orEmpty() },
            apiKeyProvider = { mihonPrefs.apiKeyForOrigin(origin.url) },
        )
    }

    private fun bootstrapSession() {
        when (bootstrap.mode()) {
            AppBootstrapPrefs.Mode.LOCAL -> {
                isLocalMode = true
                stage = MihonAppStage.Checking(MihonStrings.tr(MihonText.STARTING_LOCAL))
                startAndBindLocalServer()
            }
            AppBootstrapPrefs.Mode.REMOTE -> {
                isLocalMode = false
                val remote = bootstrap.remoteUrl()
                val parsed = runCatching { ServerOrigin.parse(remote) }.getOrNull()
                if (parsed == null) stage = MihonAppStage.Setup(initialUrl = remote)
                else probeServerAndEnter(parsed, local = false)
            }
            AppBootstrapPrefs.Mode.UNSET -> {
                isLocalMode = false
                stage = MihonAppStage.Setup(initialUrl = bootstrap.remoteUrl())
            }
        }
    }

    private fun connectRemoteServer(rawUrl: String) {
        val parsed = try {
            ServerOrigin.parse(rawUrl)
        } catch (e: IllegalArgumentException) {
            stage = MihonAppStage.Setup(initialUrl = rawUrl, errorMessage = e.message?.let(MihonStrings::tr))
            return
        }
        bootstrap.useRemote(parsed.url)
        disconnectLocalServer(stopService = true)
        isLocalMode = false
        probeServerAndEnter(parsed, local = false)
    }

    private fun enableLocalEmbeddedMode() {
        bootstrap.useLocal(false)
        isLocalMode = true
        stage = MihonAppStage.Checking(MihonStrings.tr(MihonText.STARTING_LOCAL))
        startAndBindLocalServer()
    }

    private fun startAndBindLocalServer() {
        val existing = localBinding
        if (existing == null || existing.isClosed) {
            localBinding = EmbeddedServerBinding.startAndBind(this, "mihon_local_start", true, localServerListener)
        } else {
            existing.startServiceAndEnsureRunning()
        }
        refreshLocalServerUiSnapshot()
    }

    private fun stopLocalEmbeddedServer() {
        localBinding?.binder?.stopNow() ?: stopService(Intent(this, ReaderService::class.java))
        refreshLocalServerUiSnapshot()
    }

    private fun disconnectLocalServer(stopService: Boolean) {
        if (stopService) {
            localBinding?.binder?.stopNow() ?: stopService(Intent(this, ReaderService::class.java))
        }
        localBinding?.close()
        localBinding = null
        localGuardToken = null
        refreshLocalServerUiSnapshot()
    }

    private fun handleLocalServerUpdate(instance: Instance?, message: String?) {
        refreshLocalServerUiSnapshot()
        if (!isLocalMode) return
        if (instance == null) {
            if (stage is MihonAppStage.Checking) {
                stage = MihonAppStage.Checking(message ?: MihonStrings.tr(MihonText.STARTING_LOCAL))
            }
            return
        }
        val originStr = runCatching { instance.origin() }.getOrNull().orEmpty()
        val token = runCatching { instance.token() }.getOrNull().orEmpty()
        val parsed = runCatching { ServerOrigin.parse(originStr) }.getOrNull() ?: return
        if (token.isNotBlank()) {
            localGuardToken = token
            PlatformCookieStore.setCookie(parsed.url, "${ServerHttp.GUARD}=$token; Path=/; HttpOnly; SameSite=Lax")
        }
        if (activeOrigin?.url != parsed.url || stage !is MihonAppStage.MainShell) {
            probeServerAndEnter(parsed, local = true)
        }
    }

    private fun refreshLocalServerUiSnapshot() {
        val binder = localBinding?.binder
        val lanActive = binder?.isLanActive == true
        val lanPort = binder?.lanActivePort?.takeIf { it > 0 } ?: binder?.lanPortPref ?: ReaderService.DEFAULT_LAN_PORT
        localServerState = LocalServerUiState(
            isLocalMode = isLocalMode,
            running = binder?.isRunning == true,
            statusText = binder?.message.orEmpty(),
            lanEnabled = binder?.isLanEnabledPref == true,
            lanPort = lanPort,
            lanActive = lanActive,
            lanUrls = if (lanActive) StandardMihonLaunchHelpers.discoverLanUrls(lanPort) else emptyList(),
            lanError = binder?.lanError.orEmpty(),
        )
    }

    private fun applyLanSettings(enabled: Boolean, port: Int) {
        val binder = localBinding?.binder
        if (binder == null) {
            Toast.makeText(this, MihonStrings.tr(MihonText.LOCAL_NOT_STARTED), Toast.LENGTH_SHORT).show()
            return
        }
        binder.applyLanConfig(enabled, port) { refreshLocalServerUiSnapshot() }
    }

    private fun probeServerAndEnter(origin: ServerOrigin, local: Boolean) {
        connectJob?.cancel()
        activeOrigin = origin
        isLocalMode = local
        authBusy = true
        stage = MihonAppStage.Checking(MihonStrings.tr(if (local) MihonText.CONNECTING_LOCAL else MihonText.CONNECTING_REMOTE))
        connectJob = uiScope.launch {
            try {
                val status = currentApi()?.authStatus() ?: return@launch
                authBusy = false
                when {
                    !status.claimed -> stage = MihonAppStage.Setup(initialUrl = origin.url, unclaimedOriginUrl = origin.url)
                    !status.authenticated -> stage = MihonAppStage.Login(originUrl = origin.url, isLocal = local)
                    else -> enterAuthenticatedShell(origin, local, status)
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (tofu: TofuCertificateUntrustedException) {
                authBusy = false
                pendingTofuError = tofu
                pendingTofuRetry = { probeServerAndEnter(origin, local) }
                stage = MihonAppStage.Setup(initialUrl = origin.url)
            } catch (err: Throwable) {
                authBusy = false
                val coldOffline = findColdOfflineScope()
                if (coldOffline != null) {
                    enterOfflineModeInShell(coldOffline, err.message ?: MihonStrings.tr(MihonText.SERVER_UNREACHABLE))
                } else {
                    stage = MihonAppStage.Setup(initialUrl = origin.url, errorMessage = err.message ?: MihonStrings.tr(MihonText.SERVER_UNREACHABLE))
                }
            }
        }
    }

    private fun performPasswordLogin(username: String, password: String) {
        val origin = activeOrigin ?: return
        val api = currentApi() ?: return
        authBusy = true
        uiScope.launch {
            try {
                mihonPrefs.clearApiKeyForOrigin(origin.url)
                val status = api.login(username, password)
                authBusy = false
                if (status.authenticated) enterAuthenticatedShell(origin, isLocalMode, status)
                else stage = MihonAppStage.Login(origin.url, isLocalMode, MihonStrings.tr(MihonText.LOGIN_FAILED_RETRY))
            } catch (ce: CancellationException) {
                throw ce
            } catch (tofu: TofuCertificateUntrustedException) {
                authBusy = false
                pendingTofuError = tofu
                pendingTofuRetry = { performPasswordLogin(username, password) }
            } catch (err: Throwable) {
                authBusy = false
                stage = MihonAppStage.Login(origin.url, isLocalMode, err.message ?: MihonStrings.tr(MihonText.LOGIN_FAILED))
            }
        }
    }

    private fun performApiKeyLogin(rawKey: String) {
        val origin = activeOrigin ?: return
        val api = currentApi() ?: return
        val trimmed = rawKey.trim()
        authBusy = true
        uiScope.launch {
            try {
                val status = api.authStatus(explicitApiKey = trimmed)
                authBusy = false
                if (status.authenticated && status.userId.isNotBlank()) {
                    mihonPrefs.setApiKeyForOrigin(origin.url, trimmed)
                    enterAuthenticatedShell(origin, isLocalMode, status)
                } else {
                    stage = MihonAppStage.Login(origin.url, isLocalMode, MihonStrings.tr(MihonText.API_KEY_INVALID))
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (err: Throwable) {
                authBusy = false
                stage = MihonAppStage.Login(origin.url, isLocalMode, err.message ?: MihonStrings.tr(MihonText.API_KEY_FAILED))
            }
        }
    }

    private fun enterAuthenticatedShell(origin: ServerOrigin, local: Boolean, status: MihonAuthStatus) {
        authStatus = status
        stage = MihonAppStage.MainShell
        bindOfflineScope(origin, local, status.userId, status.username)
        uiScope.launch { currentApi()?.registerDevice("${Build.MANUFACTURER} ${Build.MODEL}") }
        replayPendingProgress()
        refreshAutoUpdateBanner()
        data.loadInitialShellData()
    }

    private fun bindOfflineScope(origin: ServerOrigin, local: Boolean, userId: String, username: String) {
        if (userId.isBlank()) return
        val scope = OfflineScopeKey.from(origin, userId, local)
        if (!scope.isValid) return
        val prev = offlineManager.currentScopeHash()
        if (prev.isNotEmpty() && prev != scope.scopeHash) offlineManager.unbindScope(prev)
        activeScopeKey = scope
        offlineManager.prefs.saveLastScope(origin.url, local, userId, username)
        offlineManager.bindScope(scope, EndpointSession(origin, local), bootstrap.deviceId())
    }

    private fun findColdOfflineScope(): OfflineLastScopeRecord? =
        offlineManager.prefs.loadLastScope()?.takeIf { rec ->
            val key = rec.toScopeKey()
            key.isValid && offlineManager.store.hasAnyOfflineBooks(key.scopeHash)
        }

    private fun enterOfflineShelfFromColdStart() {
        val rec = findColdOfflineScope() ?: return
        enterOfflineModeInShell(rec, MihonStrings.tr(MihonText.OFFLINE_MODE_ACTIVE))
    }

    private fun enterOfflineModeInShell(rec: OfflineLastScopeRecord, reason: String) {
        val scope = rec.toScopeKey()
        activeScopeKey = scope
        isLocalMode = rec.isLocal
        activeOrigin = runCatching { ServerOrigin.parse(rec.originUrl) }.getOrNull()
        offlineManager.bindScope(scope, endpoint = null, deviceId = bootstrap.deviceId(), startService = false)
        data.homeState = HomeScreenUiState(offlineError = reason)
        activeTab = MihonBottomTab.FAVORITES
        favoritesSubTab = MihonFavoritesSubTab.DOWNLOADS
        overlayRoute = MihonOverlayRoute.None
        stage = MihonAppStage.MainShell
    }

    private fun switchToSetupStage() {
        activeScopeKey?.scopeHash?.takeIf { it.isNotEmpty() }?.let { offlineManager.unbindScope(it) }
        overlayRoute = MihonOverlayRoute.None
        stage = MihonAppStage.Setup(initialUrl = activeOrigin?.url ?: bootstrap.remoteUrl())
    }

    private fun performLogout(clearOfflineCache: Boolean) {
        val orig = activeOrigin
        val scopeHash = activeScopeKey?.scopeHash.orEmpty()
        val local = isLocalMode
        val guard = localGuardToken
        uiScope.launch {
            runCatching { currentApi()?.logout() }
            if (orig != null) {
                PlatformCookieStore.clearOrigin(orig)
                mihonPrefs.clearApiKeyForOrigin(orig.url)
                if (local && !guard.isNullOrBlank()) {
                    PlatformCookieStore.setCookie(orig.url, "${ServerHttp.GUARD}=$guard; Path=/; HttpOnly; SameSite=Lax")
                }
            }
            if (scopeHash.isNotEmpty()) {
                offlineManager.unbindScope(scopeHash)
                if (clearOfflineCache) offlineManager.clearScope(scopeHash)
            }
            offlineManager.prefs.clearLastScope()
            activeScopeKey = null
            authStatus = null
            data.clearAccountState()
            overlayRoute = MihonOverlayRoute.None
            stage = if (orig != null) MihonAppStage.Login(orig.url, local) else MihonAppStage.Setup()
        }
    }

    private fun selectBottomTab(tab: MihonBottomTab) {
        activeTab = tab
        when (tab) {
            MihonBottomTab.HOME -> if (data.homeState.continueReading.isEmpty() && data.homeState.recentlyUpdated.isEmpty()) data.loadHome()
            MihonBottomTab.LIBRARY -> if (data.libraryState.items.isEmpty()) data.loadLibrarySeries(reset = true)
            MihonBottomTab.FAVORITES -> data.loadFavoritesTab(favoritesSubTab, reset = true)
            MihonBottomTab.SETTINGS -> {
                refreshLocalServerUiSnapshot()
                if (data.accountProfile == null) data.loadAccountAndLibraries()
            }
        }
    }

    private fun selectFavoritesSubTab(subTab: MihonFavoritesSubTab) {
        favoritesSubTab = subTab
        data.loadFavoritesTab(subTab, reset = true)
    }

    private fun jumpToOfflineDownloadsTab() {
        overlayRoute = MihonOverlayRoute.None
        activeTab = MihonBottomTab.FAVORITES
        favoritesSubTab = MihonFavoritesSubTab.DOWNLOADS
        activeScopeKey?.let { offlineManager.refreshSnapshot(it.scopeHash) }
    }

    private fun openSeriesDetail(seriesId: String) {
        overlayRoute = MihonOverlayRoute.SeriesDetail(seriesId)
        data.loadSeriesDetail(seriesId)
        if (data.favoritesState.collections.isEmpty()) data.loadCollections()
    }

    private fun jumpToLibraryWithAuthor(author: String) {
        overlayRoute = MihonOverlayRoute.None
        activeTab = MihonBottomTab.LIBRARY
        data.applyLibraryFilter(data.libraryFilter.copy(authorFilter = author, search = ""))
    }

    private fun jumpToLibraryWithGenre(genre: String) {
        overlayRoute = MihonOverlayRoute.None
        activeTab = MihonBottomTab.LIBRARY
        data.applyLibraryFilter(data.libraryFilter.copy(genreStates = mapOf(genre to MihonTriState.INCLUDE)))
    }

    private fun jumpToLibraryWithTag(tag: String) {
        overlayRoute = MihonOverlayRoute.None
        activeTab = MihonBottomTab.LIBRARY
        data.applyLibraryFilter(data.libraryFilter.copy(tagStates = mapOf(tag to MihonTriState.INCLUDE)))
    }

    private fun openHistoryScreen() {
        overlayRoute = MihonOverlayRoute.History
        data.loadHistory(reset = true)
    }

    private fun openOnlineBook(book: MihonBook, page: Int) {
        val origin = activeOrigin ?: return
        val userId = authStatus?.userId ?: activeScopeKey?.userId.orEmpty()
        coverLoader.evictMemoryForReader()
        val intent = StandardMihonLaunchHelpers.buildOnlineReaderIntent(
            context = this,
            origin = origin,
            isLocal = isLocalMode,
            userId = userId,
            seriesId = book.seriesId.ifBlank { data.detailState.detail?.series?.id.orEmpty() },
            bookId = book.id,
            page = page,
        )
        @Suppress("DEPRECATION")
        startActivityForResult(intent, StandardMihonLaunchHelpers.REQUEST_NATIVE_READER)
    }

    private fun openOfflineBook(manifest: OfflineBookManifest) {
        val scope = activeScopeKey ?: return
        if (manifest.mediaKind == OfflineMediaKind.EPUB_REFLOW) {
            uiScope.launch {
                val prepared = withContext(Dispatchers.IO) {
                    runCatching {
                        OfflinePageDataSource(offlineManager.store, scope)
                            .prepareOfflineEpubForExternalViewer(this@StandardMihonActivity, manifest.bookId)
                    }.getOrNull()
                }
                if (prepared == null) {
                    Toast.makeText(this@StandardMihonActivity, MihonStrings.tr(MihonText.OFFLINE_EPUB_MISSING), Toast.LENGTH_SHORT).show()
                    return@launch
                }
                val (ok, msg) = EinkEpubExporter.openInExternalReader(
                    this@StandardMihonActivity,
                    EinkDownloadedEpub(prepared.first, prepared.second),
                )
                if (!ok) Toast.makeText(this@StandardMihonActivity, msg, Toast.LENGTH_LONG).show()
            }
            return
        }
        coverLoader.evictMemoryForReader()
        val intent = StandardMihonLaunchHelpers.buildOfflineReaderIntent(this, scope, manifest, activeOrigin)
        @Suppress("DEPRECATION")
        startActivityForResult(intent, StandardMihonLaunchHelpers.REQUEST_NATIVE_READER)
    }

    private fun openAdminWebPath(path: String, overrideOriginUrl: String? = null) {
        val target = overrideOriginUrl?.let { runCatching { ServerOrigin.parse(it) }.getOrNull() }
            ?: activeOrigin
            ?: return
        startActivity(
            AdminWebViewActivity.createIntent(
                context = this,
                origin = target,
                isLocal = isLocalMode,
                targetPath = path,
                guardToken = localGuardToken,
            ),
        )
    }

    private fun handleSessionExpired() {
        val orig = activeOrigin
        stage = if (orig != null) {
            MihonAppStage.Login(orig.url, isLocalMode, MihonStrings.tr(MihonText.SESSION_EXPIRED))
        } else {
            MihonAppStage.Setup()
        }
    }

    private fun registerNetworkCallback() {
        runCatching {
            val cm = getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager ?: return
            val cb = object : ConnectivityManager.NetworkCallback() {
                override fun onAvailable(network: Network) {
                    runOnUiThread { replayPendingProgress() }
                }
            }
            cm.registerDefaultNetworkCallback(cb)
            networkCallback = cb
        }
    }

    private fun unregisterNetworkCallback() {
        val cb = networkCallback ?: return
        networkCallback = null
        runCatching {
            val cm = getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager
            cm?.unregisterNetworkCallback(cb)
        }
    }

    private fun replayPendingProgress() {
        val origin = activeOrigin ?: return
        val userId = authStatus?.userId ?: activeScopeKey?.userId ?: return
        if (userId.isBlank()) return
        if (!ReaderProgressReplayer.hasPending(this, origin, isLocalMode, userId)) return
        val session = ReaderPreferences.Session(origin, isLocalMode)
        ReaderProgressReplayer.replayIfPending(this, session, userId, bootstrap.deviceId(), null)
    }

    private fun copyTextToClipboard(text: String) {
        val cm = getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager ?: return
        cm.setPrimaryClip(ClipData.newPlainText("MangaAlpha LAN URL", text))
        Toast.makeText(this, MihonStrings.trf(MihonText.COPIED_TEXT, text), Toast.LENGTH_SHORT).show()
    }

    private fun refreshAutoUpdateBanner() {
        if (isLocalMode) {
            homeUpdateBannerVersion = null
            return
        }
        homeUpdateBannerVersion = AutoUpdateChecker.getCachedAvailableVersion(this)
        AutoUpdateChecker.maybeCheckInBackground(this) { release ->
            if (!isFinishing && !isDestroyed && !isLocalMode && release != null) {
                cachedRelease = release
                homeUpdateBannerVersion = release.version
                updateState = updateState.copy(availableVersion = release.version)
            }
        }
    }

    private fun checkAppUpdateManual() {
        updateState = updateState.copy(checking = true, statusMessage = MihonStrings.tr(MihonText.CHECKING_UPDATES))
        uiScope.launch {
            try {
                val installed = GitHubApkUpdater.currentVersion(this@StandardMihonActivity)
                val release = withContext(Dispatchers.IO) {
                    GitHubApkUpdater.latest(GitHubApkUpdater.defaultAssetName(), installed)
                }
                AutoUpdateChecker.recordManualCheckResult(this@StandardMihonActivity, release)
                if (release != null && GitHubApkUpdater.newer(release.version, installed) && release.apk != null) {
                    cachedRelease = release
                    updateState = UpdateUiState(
                        checking = false,
                        availableVersion = release.version,
                        statusMessage = MihonStrings.trf(MihonText.FOUND_NEW_VERSION, release.version),
                    )
                } else {
                    updateState = UpdateUiState(checking = false, statusMessage = MihonStrings.tr(MihonText.UP_TO_DATE))
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (err: Throwable) {
                updateState = UpdateUiState(checking = false, statusMessage = err.message ?: MihonStrings.tr(MihonText.CHECK_UPDATE_FAILED))
            }
        }
    }

    private fun downloadAndInstallAppUpdate() {
        val release = cachedRelease ?: AutoUpdateChecker.getCachedAvailableRelease(this, true) ?: return
        if (!UpdateInstaller.shouldSkipUnknownSourcesPrecheck(this) && !UpdateInstaller.canInstallPackages(this)) {
            UpdateInstaller.openInstallPermissionSettings(this)
            return
        }
        updateState = updateState.copy(downloading = true, progressPercent = 0)
        uiScope.launch {
            try {
                val apk = withContext(Dispatchers.IO) {
                    GitHubApkUpdater.download(this@StandardMihonActivity, release) { done, total ->
                        if (total > 0L) {
                            val pct = ((done * 100L) / total).toInt().coerceIn(0, 100)
                            runOnUiThread { updateState = updateState.copy(progressPercent = pct) }
                        }
                    }
                }
                updateState = updateState.copy(downloading = false, progressPercent = 100)
                val plan = UpdateInstaller.resolveRoute(this@StandardMihonActivity, apk)
                when (plan.action) {
                    UpdateInstaller.RouteAction.DIRECT_THIRD_PARTY -> {
                        UpdateInstaller.markProtectedApk(this@StandardMihonActivity, apk)
                        UpdateInstaller.launchExplicitInstaller(
                            this@StandardMihonActivity, plan.viewIntent, plan.contentUri, plan.defaultThirdParty.component,
                        )
                    }
                    else -> withContext(Dispatchers.IO) { UpdateInstaller.installApk(this@StandardMihonActivity, apk) }
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (err: Throwable) {
                updateState = updateState.copy(downloading = false, statusMessage = err.message ?: MihonStrings.tr(MihonText.DOWNLOAD_UPDATE_FAILED))
            }
        }
    }
}

@Composable
private fun TofuTrustDialog(
    error: TofuCertificateUntrustedException,
    onTrust: () -> Unit,
    onDismiss: () -> Unit,
) {
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(if (error.fingerprintChanged) mtr(MihonText.TOFU_TITLE_CHANGED) else mtr(MihonText.TOFU_TITLE_NEW)) },
        text = {
            Column {
                Text(error.originUrl, style = MaterialTheme.typography.bodySmall)
                Text("SHA-256: ${error.formattedFingerprint()}", style = MaterialTheme.typography.labelSmall, modifier = Modifier.padding(top = 8.dp))
            }
        },
        confirmButton = { TextButton(onClick = onTrust) { Text(mtr(MihonText.TRUST_CERT)) } },
        dismissButton = { TextButton(onClick = onDismiss) { Text(mtr(MihonText.CANCEL)) } },
    )
}

@Composable
private fun SingleBookOfflineActionDialog(
    book: MihonBook,
    manifest: OfflineBookManifest?,
    onDownload: () -> Unit,
    onPause: () -> Unit,
    onResume: () -> Unit,
    onOpenOffline: () -> Unit,
    onDelete: () -> Unit,
    onDismiss: () -> Unit,
) {
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(book.title, maxLines = 2, overflow = TextOverflow.Ellipsis) },
        text = {
            val statusLine = when (manifest?.status) {
                OfflineDownloadStatus.COMPLETED -> "${mtr(MihonText.DOWNLOADS)} · ${formatMihonBytes(manifest.bytesOnDisk)}"
                OfflineDownloadStatus.DOWNLOADING, OfflineDownloadStatus.QUEUED -> "${manifest.downloadedPages}/${manifest.totalPages}"
                OfflineDownloadStatus.PAUSED -> mtr(MihonText.PAUSED)
                OfflineDownloadStatus.FAILED -> manifest.errorMessage.ifBlank { mtr(MihonText.DOWNLOAD_FAILED) }
                null -> mtr(MihonText.NOT_CACHED_YET)
            }
            Text(statusLine)
        },
        confirmButton = {
            when (manifest?.status) {
                OfflineDownloadStatus.COMPLETED -> TextButton(onClick = onOpenOffline) { Text(mtr(MihonText.READ_OFFLINE)) }
                OfflineDownloadStatus.DOWNLOADING, OfflineDownloadStatus.QUEUED -> TextButton(onClick = onPause) { Text(mtr(MihonText.PAUSE)) }
                OfflineDownloadStatus.PAUSED, OfflineDownloadStatus.FAILED -> TextButton(onClick = onResume) { Text(mtr(MihonText.RESUME)) }
                null -> TextButton(onClick = onDownload) { Text(mtr(MihonText.DOWNLOAD)) }
            }
        },
        dismissButton = {
            if (manifest != null) {
                TextButton(onClick = onDelete) { Text(mtr(MihonText.DELETE), color = MaterialTheme.colorScheme.error) }
            } else {
                TextButton(onClick = onDismiss) { Text(mtr(MihonText.CANCEL)) }
            }
        },
    )
}
