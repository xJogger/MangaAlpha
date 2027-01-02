// INVARIANT(§6.12, §6.16, §6.17)
// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import android.Manifest
import android.content.ClipData
import android.content.ClipboardManager
import android.content.ComponentCallbacks2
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
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Icon
import androidx.compose.material3.NavigationBar
import androidx.compose.material3.NavigationBarItem
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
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
import io.github.xjogger.fakekomga115.EinkBookshelfActivity
import io.github.xjogger.fakekomga115.MainActivity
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
import io.github.xjogger.fakekomga115.reader.data.SharedPreferencesProgressQueueStore
import io.github.xjogger.fakekomga115.reader.data.progressOriginKey
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs
import io.github.xjogger.fakekomga115.shell.DiagnosticsLog
import io.github.xjogger.fakekomga115.shell.EmbeddedServerBinding
import io.github.xjogger.fakekomga115.shell.EndpointSession
import io.github.xjogger.fakekomga115.shell.OriginWebRequests
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.PublicDownloadStore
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
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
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
    private var accountTransitionInProgress by mutableStateOf(false)
    private var lastAuthenticatedUserId: String = ""
    private var awaitingAdminWebViewReturn: Boolean = false
    private var pendingOpenSettingsTab: Boolean = false
    private var coldStartBootstrapPending: Boolean = false
    private var pendingSavePageFavorite: MihonPageFavorite? = null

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
    private var authTransitionJob: Job? = null
    private var resumeVerifyJob: Job? = null

    private val pageFavoriteStoragePermission =
        registerForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
            val pending = pendingSavePageFavorite ?: return@registerForActivityResult
            pendingSavePageFavorite = null
            if (granted) {
                data.savePageFavoriteImage(pending)
            } else {
                Toast.makeText(this, MihonStrings.tr(MihonText.STORAGE_PERMISSION_DENIED), Toast.LENGTH_LONG).show()
            }
        }

    private val safFolderPicker = registerForActivityResult(ActivityResultContracts.OpenDocumentTree()) { uri ->
        if (uri == null) return@registerForActivityResult
        try {
            contentResolver.takePersistableUriPermission(uri, Intent.FLAG_GRANT_READ_URI_PERMISSION)
            val uriStr = uri.toString()
            mihonPrefs.addSafFolder(uriStr)
            Toast.makeText(this, MihonStrings.tr(MihonText.SAF_AUTHORIZED), Toast.LENGTH_LONG).show()
            if (isLocalMode && authStatus?.isAdmin == true && activeOrigin != null) {
                openAdminWebPath("${AdminWebViewActivity.PATH_ADMIN}?tab=libraries", pendingSafUri = uriStr)
            }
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

        handleOpenSettingsIntent(intent)
        registerBackHandler()
        registerNetworkCallback()
        uiScope.launch(Dispatchers.IO) { UpdateInstaller.cleanupStaleApks(applicationContext, null) }

        setContent { RootContent() }
        bootstrapSession()
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        handleOpenSettingsIntent(intent)
    }

    override fun onResume() {
        super.onResume()
        if (redirectToEinkIfEnabled()) return
        AppStrings.init(this)
        val returnedFromAdmin = awaitingAdminWebViewReturn
        awaitingAdminWebViewReturn = false
        activeOrigin?.let { orig ->
            PlatformCookieStore.reconcileWithCookieManager(orig.url)
            if (!isLocalMode) OriginWebRequests.syncRemoteCacheOwner(this, orig, false)
        }
        if (returnedFromAdmin) {
            verifySessionAfterAdminReturn()
        } else {
            replayPendingProgress()
        }
        if (stage == MihonAppStage.MainShell) {
            if (!isLocalMode) refreshAutoUpdateBanner()
            refreshLocalServerUiSnapshot()
        }
    }

    override fun onTrimMemory(level: Int) {
        super.onTrimMemory(level)
        if (level >= ComponentCallbacks2.TRIM_MEMORY_RUNNING_LOW && ::coverLoader.isInitialized) {
            coverLoader.evictMemoryForReader()
        }
    }

    override fun onDestroy() {
        connectJob?.cancel()
        authTransitionJob?.cancel()
        resumeVerifyJob?.cancel()
        unregisterNetworkCallback()
        localBinding?.close()
        localBinding = null
        coverLoader.evictMemoryForReader()
        uiScope.cancel()
        super.onDestroy()
    }

    private fun handleOpenSettingsIntent(intent: Intent?) {
        if (intent == null || MainActivity.ACTION_OPEN_SETTINGS != intent.action) return
        intent.action = Intent.ACTION_MAIN
        if (stage == MihonAppStage.MainShell) {
            pendingOpenSettingsTab = false
            overlayRoute = MihonOverlayRoute.None
            selectBottomTab(MihonBottomTab.SETTINGS)
        } else {
            pendingOpenSettingsTab = true
        }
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
        val hasColdOffline = remember(stage, accountTransitionInProgress) {
            if (accountTransitionInProgress) false else findColdOfflineScope() != null
        }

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
                    onLoadMoreBooks = data::loadMoreSeriesBooks,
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
                    onResumeBook = { book -> openOnlineBook(book, 0) },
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
                        onResumeBook = { book -> openOnlineBook(book, 0) },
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
                        onOpenOnlineBook = { book -> openOnlineBook(book, 0) },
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
                            openOnlineBook(synthetic, fav.pageNumber.coerceAtLeast(1))
                        },
                        onSavePageFavoriteOriginal = ::requestSavePageFavoriteOriginal,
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
                        onOpenAdminWithSafFolder = { uri ->
                            openAdminWebPath("${AdminWebViewActivity.PATH_ADMIN}?tab=libraries", pendingSafUri = uri)
                        },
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
        )
    }

    private fun bootstrapSession() {
        when (bootstrap.mode()) {
            AppBootstrapPrefs.Mode.LOCAL -> {
                coldStartBootstrapPending = true
                isLocalMode = true
                stage = MihonAppStage.Checking(MihonStrings.tr(MihonText.STARTING_LOCAL))
                startAndBindLocalServer()
            }
            AppBootstrapPrefs.Mode.REMOTE -> {
                coldStartBootstrapPending = false
                isLocalMode = false
                val remote = bootstrap.remoteUrl()
                val parsed = runCatching { ServerOrigin.parse(remote) }.getOrNull()
                if (parsed == null) stage = MihonAppStage.Setup(initialUrl = remote)
                else probeServerAndEnter(parsed, local = false, allowColdOfflineFallback = true)
            }
            AppBootstrapPrefs.Mode.UNSET -> {
                coldStartBootstrapPending = false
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
        coldStartBootstrapPending = false
        val prevOrigin = activeOrigin
        if (prevOrigin != null && prevOrigin.url != parsed.url) {
            unbindAllOfflineScopesAndClearLast()
            OriginWebRequests.syncRemoteCacheOwner(this, prevOrigin, false)
            clearInMemorySessionUiState()
        }
        bootstrap.useRemote(parsed.url)
        disconnectLocalServer(stopService = true)
        isLocalMode = false
        probeServerAndEnter(parsed, local = false, allowColdOfflineFallback = false)
    }

    private fun enableLocalEmbeddedMode() {
        coldStartBootstrapPending = false
        val prevOrigin = activeOrigin
        if (!isLocalMode && prevOrigin != null) {
            unbindAllOfflineScopesAndClearLast()
            OriginWebRequests.syncRemoteCacheOwner(this, prevOrigin, false)
            clearInMemorySessionUiState()
        }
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
            val allowFallback = coldStartBootstrapPending
            coldStartBootstrapPending = false
            probeServerAndEnter(parsed, local = true, allowColdOfflineFallback = allowFallback)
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

    private fun probeServerAndEnter(
        origin: ServerOrigin,
        local: Boolean,
        allowColdOfflineFallback: Boolean = false,
    ) {
        connectJob?.cancel()
        resumeVerifyJob?.cancel()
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
                pendingTofuRetry = { probeServerAndEnter(origin, local, allowColdOfflineFallback) }
                stage = MihonAppStage.Setup(initialUrl = origin.url)
            } catch (err: Throwable) {
                authBusy = false
                val coldOffline = if (allowColdOfflineFallback) {
                    findColdOfflineScope()?.takeIf { it.originUrl == origin.url && it.isLocal == local }
                } else {
                    null
                }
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

    private fun enterAuthenticatedShell(origin: ServerOrigin, local: Boolean, status: MihonAuthStatus) {
        val prevUserId = authStatus?.userId?.ifBlank { null }
            ?: activeScopeKey?.userId?.ifBlank { null }
            ?: lastAuthenticatedUserId
        val prevOriginUrl = activeScopeKey?.serverOrigin.orEmpty()
        val identityChanged = (prevUserId.isNotBlank() && prevUserId != status.userId) ||
            (prevOriginUrl.isNotBlank() && prevOriginUrl != origin.url)
        if (identityChanged) {
            unbindAllOfflineScopesAndClearLast()
            clearInMemorySessionUiState()
        }
        authStatus = status
        lastAuthenticatedUserId = status.userId
        stage = MihonAppStage.MainShell
        val session = ReaderPreferences.Session(origin, local)
        ReaderPreferences.noteIdentity(session, status.userId, status.isAdmin, true)
        if (!local) OriginWebRequests.syncRemoteCacheOwner(this, origin, false)
        bindOfflineScope(origin, local, status.userId, status.username)
        if (pendingOpenSettingsTab) {
            pendingOpenSettingsTab = false
            overlayRoute = MihonOverlayRoute.None
            activeTab = MihonBottomTab.SETTINGS
        }
        uiScope.launch { currentApi()?.registerDevice("${Build.MANUFACTURER} ${Build.MODEL}") }
        replayPendingProgress()
        refreshAutoUpdateBanner()
        data.loadInitialShellData()
    }

    private fun verifySessionAfterAdminReturn() {
        val orig = activeOrigin ?: return
        val local = isLocalMode
        val api = currentApi() ?: return
        resumeVerifyJob?.cancel()
        resumeVerifyJob = uiScope.launch {
            try {
                val status = api.authStatus()
                if (activeOrigin?.url != orig.url || isLocalMode != local) return@launch
                applyAdminReturnAuthStatus(orig, local, status)
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: Throwable) {
                if (stage == MihonAppStage.MainShell && !hasSessionCookie(orig, local)) {
                    resetAccountToLoginAfterWebViewLogout(orig, local)
                }
            }
        }
    }

    private fun applyAdminReturnAuthStatus(orig: ServerOrigin, local: Boolean, status: MihonAuthStatus) {
        if (!status.claimed) {
            unbindAllOfflineScopesAndClearLast()
            clearOriginCookiesAndCacheOwner(orig, local, localGuardToken)
            clearInMemorySessionUiState()
            stage = MihonAppStage.Setup(initialUrl = orig.url, unclaimedOriginUrl = orig.url)
            return
        }
        if (!status.authenticated) {
            resetAccountToLoginAfterWebViewLogout(orig, local)
            return
        }
        val prevUserId = authStatus?.userId?.ifBlank { null }
            ?: activeScopeKey?.userId?.ifBlank { null }
            ?: lastAuthenticatedUserId
        if (stage != MihonAppStage.MainShell || prevUserId != status.userId) {
            enterAuthenticatedShell(orig, local, status)
            return
        }
        authStatus = status
        ReaderPreferences.noteIdentity(ReaderPreferences.Session(orig, local), status.userId, status.isAdmin, true)
        replayPendingProgress()
        data.loadAccountAndLibraries()
    }

    private fun resetAccountToLoginAfterWebViewLogout(orig: ServerOrigin, local: Boolean) {
        unbindAllOfflineScopesAndClearLast()
        clearOriginCookiesAndCacheOwner(orig, local, localGuardToken)
        clearInMemorySessionUiState()
        stage = MihonAppStage.Login(orig.url, local)
    }

    private fun hasSessionCookie(origin: ServerOrigin, local: Boolean): Boolean {
        val header = ServerHttp.cookies(EndpointSession(origin, local), "${origin.url}/")
        return header.contains("fk115_session=") || header.contains("KOMGA-SESSION=")
    }

    private fun unbindAllOfflineScopesAndClearLast() {
        val activeHash = activeScopeKey?.scopeHash.orEmpty()
        val managerHash = offlineManager.currentScopeHash()
        if (activeHash.isNotEmpty()) offlineManager.unbindScope(activeHash)
        if (managerHash.isNotEmpty() && managerHash != activeHash) offlineManager.unbindScope(managerHash)
        offlineManager.prefs.clearLastScope()
        activeScopeKey = null
    }

    private fun clearOriginCookiesAndCacheOwner(origin: ServerOrigin?, local: Boolean, guard: String?) {
        if (origin != null) {
            PlatformCookieStore.clearOrigin(origin)
            OriginWebRequests.syncRemoteCacheOwner(this, origin, false)
            if (local && !guard.isNullOrBlank()) {
                PlatformCookieStore.setCookie(origin.url, "${ServerHttp.GUARD}=$guard; Path=/; HttpOnly; SameSite=Lax")
            }
        } else {
            OriginWebRequests.syncRemoteCacheOwner(this, null, false)
        }
    }

    private fun clearInMemorySessionUiState() {
        coverLoader.evictMemoryForReader()
        data.clearAccountState()
        pendingSavePageFavorite = null
        authStatus = null
        lastAuthenticatedUserId = ""
        overlayRoute = MihonOverlayRoute.None
        activeTab = MihonBottomTab.HOME
    }

    private suspend fun flushProgressBeforeAccountChange(origin: ServerOrigin, local: Boolean, userId: String) {
        if (userId.isBlank()) return
        val session = ReaderPreferences.Session(origin, local)
        if (!session.current()) return
        val store = SharedPreferencesProgressQueueStore.forContext(this)
        val key = progressOriginKey(origin, local)
        if (!store.hasPending(key, userId)) return
        withTimeoutOrNull(PROGRESS_FLUSH_TIMEOUT_MS) {
            val job = ReaderProgressReplayer.replayIfPending(
                store = store,
                session = session,
                userId = userId,
                deviceId = bootstrap.deviceId(),
                callback = null,
            )
            if (job != null) {
                job.join()
            } else {
                while (store.hasPending(key, userId)) delay(100L)
            }
        }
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

    private fun findColdOfflineScope(): OfflineLastScopeRecord? {
        if (accountTransitionInProgress) return null
        return offlineManager.prefs.loadLastScope()?.takeIf { rec ->
            val key = rec.toScopeKey()
            key.isValid && offlineManager.store.hasAnyOfflineBooks(key.scopeHash)
        }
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
        val initialUrl = activeOrigin?.url ?: bootstrap.remoteUrl()
        runAccountExitTransition(
            message = MihonStrings.tr(MihonText.SWITCHING_SERVER),
            clearOfflineCache = false,
            nextStage = { _, _ -> MihonAppStage.Setup(initialUrl = initialUrl) },
        )
    }

    private fun performLogout(clearOfflineCache: Boolean) {
        runAccountExitTransition(
            message = MihonStrings.tr(MihonText.SIGNING_OUT),
            clearOfflineCache = clearOfflineCache,
            nextStage = { orig, local ->
                if (orig != null) MihonAppStage.Login(orig.url, local) else MihonAppStage.Setup()
            },
        )
    }

    private fun runAccountExitTransition(
        message: String,
        clearOfflineCache: Boolean,
        nextStage: (ServerOrigin?, Boolean) -> MihonAppStage,
    ) {
        val orig = activeOrigin
        val scopeHash = activeScopeKey?.scopeHash.orEmpty()
        val local = isLocalMode
        val guard = localGuardToken
        val userId = authStatus?.userId ?: activeScopeKey?.userId.orEmpty()
        connectJob?.cancel()
        resumeVerifyJob?.cancel()
        authTransitionJob?.cancel()
        accountTransitionInProgress = true
        unbindAllOfflineScopesAndClearLast()
        overlayRoute = MihonOverlayRoute.None
        stage = MihonAppStage.Checking(message)
        authTransitionJob = uiScope.launch {
            try {
                if (orig != null) {
                    flushProgressBeforeAccountChange(orig, local, userId)
                    try {
                        withTimeoutOrNull(LOGOUT_TIMEOUT_MS) { currentApi()?.logout() }
                    } catch (ce: CancellationException) {
                        throw ce
                    } catch (_: Throwable) {
                        // Proceed with local cleanup even if server is unreachable.
                    }
                }
                if (clearOfflineCache && scopeHash.isNotEmpty()) {
                    withContext(Dispatchers.IO) { offlineManager.clearScope(scopeHash) }
                }
                clearOriginCookiesAndCacheOwner(orig, local, guard)
                clearInMemorySessionUiState()
                stage = nextStage(orig, local)
            } finally {
                accountTransitionInProgress = false
            }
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
                    try {
                        OfflinePageDataSource(offlineManager.store, scope)
                            .prepareOfflineEpubForExternalViewer(this@StandardMihonActivity, manifest.bookId)
                    } catch (ce: CancellationException) {
                        throw ce
                    } catch (_: Throwable) {
                        null
                    }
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

    private fun requestSavePageFavoriteOriginal(item: MihonPageFavorite) {
        if (PublicDownloadStore.requiresLegacyStoragePermission(this)) {
            pendingSavePageFavorite = item
            pageFavoriteStoragePermission.launch(Manifest.permission.WRITE_EXTERNAL_STORAGE)
            return
        }
        data.savePageFavoriteImage(item)
    }

    private fun openAdminWebPath(
        path: String,
        overrideOriginUrl: String? = null,
        pendingSafUri: String? = null,
    ) {
        val target = overrideOriginUrl?.let { runCatching { ServerOrigin.parse(it) }.getOrNull() }
            ?: activeOrigin
            ?: return
        coverLoader.evictMemoryForReader()
        awaitingAdminWebViewReturn = true
        startActivity(
            AdminWebViewActivity.createIntent(
                context = this,
                origin = target,
                isLocal = isLocalMode,
                targetPath = path,
                guardToken = localGuardToken,
                pendingSafUri = pendingSafUri,
            ),
        )
    }

    private fun handleSessionExpired() {
        val activeHash = activeScopeKey?.scopeHash.orEmpty()
        val managerHash = offlineManager.currentScopeHash()
        if (activeHash.isNotEmpty()) offlineManager.pauseAll(activeHash)
        if (managerHash.isNotEmpty() && managerHash != activeHash) offlineManager.pauseAll(managerHash)
        authStatus?.userId?.takeIf { it.isNotBlank() }?.let { lastAuthenticatedUserId = it }
        pendingSavePageFavorite = null
        authStatus = null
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

    companion object {
        private const val PROGRESS_FLUSH_TIMEOUT_MS = 3500L
        private const val LOGOUT_TIMEOUT_MS = 3000L
    }
}
