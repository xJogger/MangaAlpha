// INVARIANT(§6.12)

package io.github.xjogger.fakekomga115

import android.Manifest
import android.content.Intent
import android.content.pm.PackageManager
import android.content.res.Configuration
import android.os.Build
import android.os.Bundle
import android.view.KeyEvent
import android.widget.EditText
import androidx.activity.OnBackPressedCallback
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AppCompatActivity
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.core.content.ContextCompat
import androidx.core.view.WindowCompat
import androidx.lifecycle.lifecycleScope
import io.github.xjogger.fakekomga115.eink.CheckingConnectionView
import io.github.xjogger.fakekomga115.eink.EinkAppStage
import io.github.xjogger.fakekomga115.eink.EinkBookItem
import io.github.xjogger.fakekomga115.eink.EinkBookshelfApi
import io.github.xjogger.fakekomga115.eink.EinkCollectionItem
import io.github.xjogger.fakekomga115.eink.EinkCoverLoader
import io.github.xjogger.fakekomga115.eink.EinkCoverResource
import io.github.xjogger.fakekomga115.eink.EinkDownloadedEpub
import io.github.xjogger.fakekomga115.eink.EinkEpubActionDialog
import io.github.xjogger.fakekomga115.eink.EinkEpubDialogState
import io.github.xjogger.fakekomga115.eink.EinkEpubExporter
import io.github.xjogger.fakekomga115.eink.EinkHomeView
import io.github.xjogger.fakekomga115.eink.EinkHttpException
import io.github.xjogger.fakekomga115.eink.EinkLibrary
import io.github.xjogger.fakekomga115.eink.EinkLocalServerSnapshot
import io.github.xjogger.fakekomga115.eink.EinkLoginScreen
import io.github.xjogger.fakekomga115.eink.EinkMainTab
import io.github.xjogger.fakekomga115.eink.EinkMonoTheme
import io.github.xjogger.fakekomga115.eink.EinkOfflineAndEpubHelpers
import io.github.xjogger.fakekomga115.eink.EinkOfflineController
import io.github.xjogger.fakekomga115.eink.EinkReadListItem
import io.github.xjogger.fakekomga115.eink.EinkRoute
import io.github.xjogger.fakekomga115.eink.EinkRouteEntry
import io.github.xjogger.fakekomga115.eink.EinkSeriesDetailScreen
import io.github.xjogger.fakekomga115.eink.EinkSeriesItem
import io.github.xjogger.fakekomga115.eink.EinkSeriesSort
import io.github.xjogger.fakekomga115.eink.EinkServerSetupScreen
import io.github.xjogger.fakekomga115.eink.EinkSettingsScreen
import io.github.xjogger.fakekomga115.eink.EinkShelfGridScreen
import io.github.xjogger.fakekomga115.eink.EinkShelfPrefs
import io.github.xjogger.fakekomga115.eink.EinkTileModel
import io.github.xjogger.fakekomga115.eink.EinkUnauthorizedException
import io.github.xjogger.fakekomga115.eink.EinkVersionsResponse
import io.github.xjogger.fakekomga115.eink.FlavorEinkHostBridge
import io.github.xjogger.fakekomga115.offline.OfflineBookManifest
import io.github.xjogger.fakekomga115.offline.OfflineDownloadStatus
import io.github.xjogger.fakekomga115.offline.OfflineMediaKind
import io.github.xjogger.fakekomga115.offline.OfflineScopeKey
import java.io.Closeable
import io.github.xjogger.fakekomga115.eink.currentPage
import io.github.xjogger.fakekomga115.eink.formatBookBadge
import io.github.xjogger.fakekomga115.eink.mainTab
import io.github.xjogger.fakekomga115.eink.normalizeServerOriginInput
import io.github.xjogger.fakekomga115.eink.withPage
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.i18n.LocalAppLanguage
import io.github.xjogger.fakekomga115.i18n.ctr
import io.github.xjogger.fakekomga115.reader.data.ReaderProgressReplayer
import io.github.xjogger.fakekomga115.reader.data.SharedPreferencesProgressQueueStore
import io.github.xjogger.fakekomga115.reader.data.progressOriginKey
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadCapabilities
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadConfig
import io.github.xjogger.fakekomga115.reader.ui.EinkRefreshHelper
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerHttp
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import io.github.xjogger.fakekomga115.shell.TofuCertStore
import io.github.xjogger.fakekomga115.shell.TofuCertificateUntrustedException
import io.github.xjogger.fakekomga115.updater.AutoUpdateChecker
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull

/**
 * Entry Activity for the zero-WebView, pure-monochrome native Jetpack Compose e-ink edition.
 */
class EinkBookshelfActivity : AppCompatActivity() {
    private lateinit var bootstrapPrefs: AppBootstrapPrefs
    private lateinit var coverLoader: EinkCoverLoader
    private lateinit var offlineController: EinkOfflineController
    private var deviceId: String = ""
    private var isLocalMode by mutableStateOf(false)
    private var startedInEinkMode: Boolean = false
    private var localServerObserver: Closeable? = null
    private var localSnapshot: EinkLocalServerSnapshot? = null

    private var currentOrigin by mutableStateOf<ServerOrigin?>(null)
    private var currentApi: EinkBookshelfApi? = null
    private var shelfPrefs by mutableStateOf(EinkShelfPrefs())
    private var stage by mutableStateOf<EinkAppStage>(EinkAppStage.Checking())
    private var nextRouteEntryId: Long = 1L
    private var layoutEpoch by mutableIntStateOf(0)
    private var routeEntries by mutableStateOf<List<EinkRouteEntry>>(
        listOf(EinkRouteEntry(id = nextRouteEntryId++, route = EinkRoute.Home(), pageSize = 0, layoutEpoch = 0)),
    )
    private var pendingMeasureLoadEntryId: Long = 0L
    private var lastConfigSignature: LayoutConfigSignature? = null
    private var coverVersion by mutableStateOf("1")
    private var coversReleasedForBackground by mutableStateOf(false)
    private var coverSessionEpoch by mutableIntStateOf(0)

    private var authBusy by mutableStateOf(false)
    private var accountTransitionInProgress by mutableStateOf(false)
    private var authError by mutableStateOf<String?>(null)
    private var lastAuthenticatedUserId: String = ""
    private var offloadCapabilities by mutableStateOf<EinkOffloadCapabilities?>(null)
    private var pendingTofuError by mutableStateOf<TofuCertificateUntrustedException?>(null)
    private var lastTofuRetryAction: (() -> Unit)? = null

    private var libraries by mutableStateOf<List<EinkLibrary>>(emptyList())
    private var librariesLoaded by mutableStateOf(false)
    private var pageLoading by mutableStateOf(false)
    private var pageError by mutableStateOf<String?>(null)
    private var totalElements by mutableLongStateOf(0L)
    private var totalPages by mutableIntStateOf(1)
    private var shelfHeaderTitle by mutableStateOf("首页")

    private var seriesPageItems by mutableStateOf<List<EinkSeriesItem>>(emptyList())
    private var bookPageItems by mutableStateOf<List<EinkBookItem>>(emptyList())
    private var collectionPageItems by mutableStateOf<List<EinkCollectionItem>>(emptyList())
    private var readListPageItems by mutableStateOf<List<EinkReadListItem>>(emptyList())

    private var detailSeries by mutableStateOf<EinkSeriesItem?>(null)
    private var detailVersions by mutableStateOf<EinkVersionsResponse?>(null)
    private var detailBooks by mutableStateOf<List<EinkBookItem>>(emptyList())
    private var detailLoadedSeriesId: String = ""

    private var showSearchDialog by mutableStateOf(false)
    private var showJumpDialog by mutableStateOf(false)
    private var showLibraryPicker by mutableStateOf(false)
    private var availableUpdateVersion by mutableStateOf<String?>(null)
    private var epubDialogBook by mutableStateOf<EinkBookItem?>(null)
    private var epubDialogState by mutableStateOf<EinkEpubDialogState>(EinkEpubDialogState.Idle)
    private var pendingDownloadedEpub: EinkDownloadedEpub? = null

    private var loadJob: Job? = null
    private var authJob: Job? = null
    private var epubJob: Job? = null
    private var pageTurnRefreshCounter: Int = 0
    private var returnedFromReader: Boolean = false
    private var awaitingReaderResult: Boolean = false

    private val safCreateDocumentLauncher =
        registerForActivityResult(ActivityResultContracts.StartActivityForResult()) { result ->
            val downloaded = pendingDownloadedEpub
            if (result.resultCode == RESULT_OK && result.data?.data != null && downloaded != null) {
                val targetUri = result.data!!.data!!
                epubJob?.cancel()
                epubJob = lifecycleScope.launch {
                    epubDialogState = EinkEpubDialogState.Downloading(1L, 1L, AppStrings.tr("正在写入导出文件…"))
                    try {
                        EinkEpubExporter.copyToContentUri(this@EinkBookshelfActivity, downloaded.file, targetUri)
                        epubDialogState = EinkEpubDialogState.Done(AppStrings.trf("已导出：%s", downloaded.displayName))
                    } catch (ce: CancellationException) {
                        throw ce
                    } catch (error: Throwable) {
                        epubDialogState = EinkEpubDialogState.Error(error.message ?: AppStrings.tr("导出 EPUB 失败"))
                    }
                }
            } else if (epubDialogBook != null && epubDialogState is EinkEpubDialogState.Downloading) {
                epubDialogState = EinkEpubDialogState.Idle
            }
        }

    private val writeStoragePermissionLauncher =
        registerForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
            val downloaded = pendingDownloadedEpub
            if (!granted) {
                if (epubDialogBook != null) {
                    epubDialogState = EinkEpubDialogState.Error(AppStrings.tr("未授予存储写入权限，无法导出到 Download/MangaAlpha/"))
                }
                return@registerForActivityResult
            }
            if (downloaded != null) {
                exportDownloadedToPublicDownloads(downloaded)
            }
        }

    override fun onCreate(savedInstanceState: Bundle?) {
        ServerHttp.init(this)
        AppStrings.init(this)
        super.onCreate(savedInstanceState)
        bootstrapPrefs = AppBootstrapPrefs(this)
        deviceId = bootstrapPrefs.deviceId()
        startedInEinkMode = bootstrapPrefs.isEinkMode()
        isLocalMode = FlavorEinkHostBridge.isLocalEmbeddedMode(this)
        coverLoader = EinkCoverLoader(this, deviceId = deviceId, isLocalProvider = { isLocalMode })
        offlineController = EinkOfflineController(this)
        lastConfigSignature = LayoutConfigSignature.from(resources.configuration)

        val savedUrl = if (isLocalMode) "" else bootstrapPrefs.remoteUrl()
        shelfPrefs = EinkShelfPrefs.load(this, savedUrl)
        applyEinkSystemBars(shelfPrefs.darkMode)
        availableUpdateVersion = AutoUpdateChecker.getCachedAvailableVersion(this)

        onBackPressedDispatcher.addCallback(
            this,
            object : OnBackPressedCallback(true) {
                override fun handleOnBackPressed() {
                    if (!handleBackAction()) {
                        isEnabled = false
                        onBackPressedDispatcher.onBackPressed()
                        isEnabled = true
                    }
                }
            },
        )

        setContent {
            EinkMonoTheme(
                textScale = shelfPrefs.textScale,
                darkMode = shelfPrefs.darkMode,
                highContrastMono = shelfPrefs.highContrastMono,
                bottomBarStyle = shelfPrefs.bottomBarStyle,
            ) { RenderRootContent() }
        }

        if (isLocalMode) {
            stage = EinkAppStage.Checking(message = AppStrings.tr("正在启动本机内嵌书库…"), allowSwitchServer = false)
            localServerObserver = FlavorEinkHostBridge.observeLocalServer(this) { snap ->
                handleLocalServerSnapshot(snap)
            }
        } else if (savedUrl.isBlank()) {
            stage = EinkAppStage.ServerSetup()
        } else {
            val parsed = runCatching { ServerOrigin.parse(savedUrl) }.getOrNull()
            if (parsed == null) {
                stage = EinkAppStage.ServerSetup(initialUrl = savedUrl, errorMessage = AppStrings.tr("已保存的服务器地址无效，请重新配置"))
            } else {
                connectAndCheckOrigin(parsed, persistOrigin = false, returnToSetupOnError = true)
            }
        }
    }

    private fun handleLocalServerSnapshot(snap: EinkLocalServerSnapshot) {
        if (isFinishing || isDestroyed || !isLocalMode) return
        localSnapshot = snap
        if (snap.active && !snap.originUrl.isNullOrBlank()) {
            val parsed = runCatching { ServerOrigin.parse(snap.originUrl) }.getOrNull()
            if (parsed != null) {
                reinjectLocalGuardCookieIfNeeded(parsed)
                val needConnect = currentOrigin?.url != parsed.url ||
                    (stage is EinkAppStage.Checking && authJob?.isActive != true)
                if (needConnect) {
                    connectAndCheckOrigin(parsed, persistOrigin = false, returnToSetupOnError = false)
                }
                return
            }
        }
        if (stage != EinkAppStage.Shelf) {
            val rawStatus = snap.statusMessage.trim()
            stage = EinkAppStage.Checking(
                message = if (rawStatus.isNotEmpty()) AppStrings.tr(rawStatus) else AppStrings.tr("正在启动本机内嵌书库…"),
                allowSwitchServer = false,
            )
        }
    }

    private fun reinjectLocalGuardCookieIfNeeded(origin: ServerOrigin) {
        if (!isLocalMode) return
        val token = localSnapshot?.guardToken?.trim().orEmpty()
        if (token.isNotEmpty()) {
            PlatformCookieStore.setCookie(
                origin.url,
                "${ServerHttp.GUARD}=$token; Path=/; HttpOnly; SameSite=Lax",
            )
        }
    }

    override fun onConfigurationChanged(newConfig: Configuration) {
        super.onConfigurationChanged(newConfig)
        val nextSig = LayoutConfigSignature.from(newConfig)
        val prevSig = lastConfigSignature
        lastConfigSignature = nextSig
        if (prevSig != null && prevSig != nextSig) {
            // Only real screen geometry/orientation/density changes invalidate cached page sizes
            // across stack layers; pure route push/pop never bumps layoutEpoch. Cancel any in-flight
            // load and arm pendingMeasureLoadEntryId so same-pageSize re-measure never deadlocks
            // pageLoading=true.
            layoutEpoch++
            if (loadJob?.isActive == true) {
                loadJob?.cancel()
                val top = currentRouteEntry()
                if (stage == EinkAppStage.Shelf && top.route != EinkRoute.Settings && top.route != EinkRoute.OfflineShelf) {
                    pendingMeasureLoadEntryId = top.id
                }
            }
        }
    }

    override fun onStart() {
        super.onStart()
        if (coversReleasedForBackground) {
            coversReleasedForBackground = false
            coverSessionEpoch++
        }
    }

    override fun onResume() {
        super.onResume()
        if (FlavorEinkHostBridge.SUPPORTS_STANDARD_MODE_SWITCH) {
            if (startedInEinkMode && !bootstrapPrefs.isEinkMode()) {
                FlavorEinkHostBridge.switchBackToStandardColorMode(this)
                return
            }
            if (bootstrapPrefs.isEinkMode()) startedInEinkMode = true
            if (FlavorEinkHostBridge.isLocalEmbeddedMode(this) != isLocalMode) {
                recreate()
                return
            }
            if (!isLocalMode) {
                val configuredRemote = bootstrapPrefs.remoteUrl()
                if (configuredRemote.isNotBlank() && configuredRemote != currentOrigin?.url) {
                    val parsed = runCatching { ServerOrigin.parse(configuredRemote) }.getOrNull()
                    if (parsed != null) connectAndCheckOrigin(parsed, persistOrigin = false, returnToSetupOnError = true)
                }
            }
        }
        val diskOrigin = currentOrigin?.url ?: if (isLocalMode) "" else bootstrapPrefs.remoteUrl()
        applyShelfPrefsUpdate(shelfPrefs.syncFromDiskPreservingIdentity(EinkShelfPrefs.load(this, diskOrigin)))
        if ((returnedFromReader || awaitingReaderResult) && stage == EinkAppStage.Shelf) {
            returnedFromReader = false
            awaitingReaderResult = false
            replayPendingProgressAsync()
            offlineController.manager.refreshSnapshot()
            loadCurrentRoute(silent = true)
        } else if ((returnedFromReader || awaitingReaderResult) && stage is EinkAppStage.OfflineShelf) {
            returnedFromReader = false
            awaitingReaderResult = false
            offlineController.manager.refreshSnapshot()
        }
        refreshAutoUpdateCheck()
    }

    private fun refreshAutoUpdateCheck() {
        // 24h non-metered silent check; indicator sits in existing Settings button so grid height never shifts.
        availableUpdateVersion = AutoUpdateChecker.getCachedAvailableVersion(this)
        AutoUpdateChecker.maybeCheckInBackground(this) { release ->
            if (!isFinishing && !isDestroyed && release != null && !release.version.isNullOrBlank()) {
                availableUpdateVersion = release.version
            }
        }
    }

    override fun onStop() {
        coversReleasedForBackground = true
        coverLoader.evictMemoryForReader()
        super.onStop()
    }

    override fun onDestroy() {
        localServerObserver?.close()
        localServerObserver = null
        loadJob?.cancel()
        authJob?.cancel()
        epubJob?.cancel()
        if (::offlineController.isInitialized) offlineController.cancelJobs()
        super.onDestroy()
    }

    @Suppress("DEPRECATION")
    override fun onActivityResult(requestCode: Int, resultCode: Int, data: Intent?) {
        super.onActivityResult(requestCode, resultCode, data)
        if (requestCode == REQUEST_NATIVE_READER) {
            awaitingReaderResult = false
            returnedFromReader = true
        }
    }

    override fun dispatchKeyEvent(event: KeyEvent): Boolean {
        val code = event.keyCode
        val isVolumeKey = code == KeyEvent.KEYCODE_VOLUME_UP || code == KeyEvent.KEYCODE_VOLUME_DOWN
        val isPageKey = code == KeyEvent.KEYCODE_PAGE_UP || code == KeyEvent.KEYCODE_PAGE_DOWN
        if ((isVolumeKey || isPageKey) && canHandleHardwarePageTurn(isVolumeKey)) {
            if (event.action == KeyEvent.ACTION_DOWN && event.repeatCount == 0) {
                val goNext = when (code) {
                    KeyEvent.KEYCODE_PAGE_UP -> false
                    KeyEvent.KEYCODE_PAGE_DOWN -> true
                    KeyEvent.KEYCODE_VOLUME_UP -> shelfPrefs.invertVolumeKeys
                    KeyEvent.KEYCODE_VOLUME_DOWN -> !shelfPrefs.invertVolumeKeys
                    else -> false
                }
                if (goNext) turnToNextPage() else turnToPreviousPage()
            }
            return true
        }
        return super.dispatchKeyEvent(event)
    }

    @Composable
    private fun RenderRootContent() {
        @Suppress("UNUSED_VARIABLE")
        val activeLang = LocalAppLanguage.current
        val offlineQueue by offlineController.manager.queueState.collectAsState()
        val enterColdOffline = resolveColdStartOfflineAction()
        when (val activeStage = stage) {
            is EinkAppStage.Checking -> {
                CheckingConnectionView(
                    message = activeStage.message,
                    originUrl = currentOrigin?.url ?: if (isLocalMode) "" else bootstrapPrefs.remoteUrl(),
                    allowSwitchServer = activeStage.allowSwitchServer && !isLocalMode,
                    onSwitchServer = {
                        authJob?.cancel()
                        stage = EinkAppStage.ServerSetup(initialUrl = currentOrigin?.url ?: bootstrapPrefs.remoteUrl())
                    },
                    onSwitchToStandardMode = { FlavorEinkHostBridge.switchBackToStandardColorMode(this) },
                    onOpenPhoneSettings = { FlavorEinkHostBridge.openStandardPhoneSettings(this) },
                    onOpenOfflineShelf = enterColdOffline,
                )
            }
            is EinkAppStage.ServerSetup -> {
                EinkServerSetupScreen(
                    initialUrl = activeStage.initialUrl,
                    busy = authBusy,
                    errorMessage = authError ?: activeStage.errorMessage,
                    unclaimedHintUrl = activeStage.unclaimedHintUrl,
                    pendingTofuError = pendingTofuError,
                    canCancel = !isLocalMode && currentOrigin != null && shelfPrefs.pinnedUserId.isNotBlank(),
                    onConnect = { rawUrl -> handleConnectRequest(rawUrl) },
                    onTrustTofu = { certErr -> handleTrustTofuCertificate(certErr) },
                    onDismissTofu = { pendingTofuError = null; lastTofuRetryAction = null },
                    onCancel = { authError = null; stage = EinkAppStage.Shelf },
                    isLocalMode = isLocalMode,
                    onSwitchToStandardMode = standardSwitchAction(),
                    onOpenPhoneSettings = standardSettingsAction(),
                    onOpenOfflineShelf = enterColdOffline,
                )
            }
            is EinkAppStage.Login -> {
                EinkLoginScreen(
                    originUrl = activeStage.originUrl,
                    reason = activeStage.reason,
                    busy = authBusy,
                    errorMessage = authError,
                    pendingTofuError = pendingTofuError,
                    onLogin = { user, pass -> handleLoginRequest(user, pass) },
                    onSwitchServer = { handleSwitchServer() },
                    onTrustTofu = { certErr -> handleTrustTofuCertificate(certErr) },
                    onDismissTofu = { pendingTofuError = null; lastTofuRetryAction = null },
                    isLocalMode = isLocalMode,
                    onSwitchToStandardMode = standardSwitchAction(),
                    onOpenPhoneSettings = standardSettingsAction(),
                    onOpenOfflineShelf = enterColdOffline,
                )
            }
            is EinkAppStage.OfflineShelf -> {
                val scopeKey = OfflineScopeKey.from(activeStage.originUrl, activeStage.userId, activeStage.isLocal)
                val reconnectOrigin = offlineController.resolveReconnectOrigin(activeStage, currentOrigin, localSnapshot?.originUrl)
                offlineController.RenderOfflineShelf(
                    scopeKey = scopeKey,
                    origin = reconnectOrigin,
                    isLocal = activeStage.isLocal,
                    username = activeStage.username,
                    isStandaloneStage = true,
                    darkMode = shelfPrefs.darkMode,
                    deviceId = deviceId,
                    onBack = { stage = activeStage.returnStage },
                    onRetryConnect = {
                        if (reconnectOrigin != null) {
                            connectAndCheckOrigin(reconnectOrigin, persistOrigin = false, returnToSetupOnError = !activeStage.isLocal)
                        } else {
                            stage = activeStage.returnStage
                        }
                    },
                    onOpenBookOffline = { m -> openOfflineManifest(scopeKey, reconnectOrigin, activeStage.isLocal, m) },
                    coversReleased = coversReleasedForBackground,
                )
            }
            EinkAppStage.Shelf -> {
                val origin = currentOrigin
                if (origin == null) {
                    stage = EinkAppStage.ServerSetup()
                    return
                }
                val activeEntry = currentRouteEntry()
                val entryId = activeEntry.id
                val route = activeEntry.route
                val activeMeasureKey = entryId to layoutEpoch
                val shelfScope = offlineController.activeScopeKey(origin, isLocalMode, shelfPrefs.pinnedUserId)
                val scopedStatuses = if (shelfScope != null && offlineQueue.scopeHash == shelfScope.scopeHash) {
                    offlineQueue.statusMap()
                } else {
                    emptyMap()
                }
                key(entryId) {
                    when (route) {
                        EinkRoute.Settings -> {
                            EinkSettingsScreen(
                                originUrl = origin.url,
                                username = shelfPrefs.pinnedUsername,
                                prefs = shelfPrefs,
                                onPrefsChange = { updated -> handlePrefsChange(updated) },
                                onBack = { popRouteOrHome() },
                                onSwitchServer = { handleSwitchServer() },
                                onLogout = { handleLogout() },
                                onTriggerFullRefresh = { triggerFullRefresh() },
                                onClearCoverCache = { handleClearCoverCache() },
                                offloadCapabilities = offloadCapabilities,
                                offloadConfig = shelfPrefs.offloadConfig,
                                onOffloadConfigChange = { updated -> handleOffloadConfigChange(updated) },
                                isLocalMode = isLocalMode,
                                onSwitchToStandardMode = { FlavorEinkHostBridge.switchBackToStandardColorMode(this) },
                                onOpenPhoneSettings = { FlavorEinkHostBridge.openStandardPhoneSettings(this) },
                                onOpenOfflineShelf = shelfScope?.let { { pushRoute(EinkRoute.OfflineShelf) } },
                                onOpenOfflineSettings = shelfScope?.let { { offlineController.openSettingsDialog() } },
                                hasOfflineCache = scopedStatuses.isNotEmpty(),
                                onLogoutWithClearOffline = { performLogout(clearOfflineCache = true) },
                            )
                        }
                        EinkRoute.OfflineShelf -> {
                            if (shelfScope != null) {
                                offlineController.RenderOfflineShelf(
                                    scopeKey = shelfScope,
                                    origin = origin,
                                    isLocal = isLocalMode,
                                    username = shelfPrefs.pinnedUsername,
                                    isStandaloneStage = false,
                                    darkMode = shelfPrefs.darkMode,
                                    deviceId = deviceId,
                                    onBack = { popRouteOrHome() },
                                    onRetryConnect = null,
                                    onOpenBookOffline = { m -> openOfflineManifest(shelfScope, origin, isLocalMode, m) },
                                    coversReleased = coversReleasedForBackground,
                                )
                            } else {
                                popRouteOrHome()
                            }
                        }
                        is EinkRoute.SeriesDetail -> {
                            EinkSeriesDetailScreen(
                                seriesId = route.seriesId,
                                origin = origin,
                                coverLoader = coverLoader,
                                userId = shelfPrefs.pinnedUserId,
                                coverVersion = coverVersion,
                                prefs = shelfPrefs,
                                series = detailSeries,
                                versionsResponse = detailVersions,
                                books = detailBooks,
                                currentPage = route.page,
                                totalElements = totalElements,
                                totalPages = totalPages,
                                loading = pageLoading,
                                errorMessage = pageError,
                                showJumpDialog = showJumpDialog,
                                onPageSizeMeasured = { size -> handlePageSizeMeasured(entryId, size) },
                                onBack = { popRouteOrHome() },
                                onSelectVersion = { targetSeriesId -> switchSeriesVersion(targetSeriesId) },
                                onOpenBook = { sId, bId, page ->
                                    val opened = launchComicReader(origin, sId, bId, page)
                                    if (opened && sId != route.seriesId) {
                                        detailLoadedSeriesId = ""
                                        detailSeries = null
                                        detailBooks = emptyList()
                                        val updated = routeEntries.toMutableList()
                                        if (updated.isNotEmpty() && updated.last().id == entryId) {
                                            updated[updated.lastIndex] = updated.last().copy(
                                                route = EinkRoute.SeriesDetail(seriesId = sId, page = 0),
                                            )
                                            routeEntries = updated
                                        }
                                    }
                                },
                                onOpenEpub = { book -> openEpubDialog(book) },
                                onPreviousPage = { turnToPreviousPage() },
                                onNextPage = { turnToNextPage() },
                                onOpenJumpDialog = { showJumpDialog = true },
                                onDismissJumpDialog = { showJumpDialog = false },
                                onJumpPage = { target -> jumpToPage(target) },
                                onRetry = { replayPendingProgressAsync(); loadCurrentRoute(silent = false) },
                                coversReleased = coversReleasedForBackground,
                                coverSessionEpoch = coverSessionEpoch,
                                measureKey = activeMeasureKey,
                                offlineStatuses = scopedStatuses,
                                onOpenBatchDownload = shelfScope?.let {
                                    {
                                        offlineController.openBatchDialog(
                                            lifecycleScope, ensureApi(origin), route.seriesId,
                                            detailSeries?.title.orEmpty(), detailBooks,
                                        )
                                    }
                                },
                                onBookOfflineAction = shelfScope?.let {
                                    { book -> offlineController.openSingleBookDialog(book, detailSeries?.title.orEmpty()) }
                                },
                            )
                        }
                        else -> {
                            EinkShelfGridScreen(
                                route = route,
                                origin = origin,
                                coverLoader = coverLoader,
                                userId = shelfPrefs.pinnedUserId,
                                coverVersion = coverVersion,
                                prefs = shelfPrefs,
                                libraries = libraries,
                                headerTitle = ctr(shelfHeaderTitle),
                                tiles = buildShelfTiles(route, origin),
                                totalElements = totalElements,
                                totalPages = totalPages,
                                loading = pageLoading,
                                errorMessage = pageError,
                                showSearchDialog = showSearchDialog,
                                showJumpDialog = showJumpDialog,
                                showLibraryPicker = showLibraryPicker,
                                onPageSizeMeasured = { size -> handlePageSizeMeasured(entryId, size) },
                                onSelectHomeView = { view ->
                                    replaceTopRoute(EinkRoute.Home(view = view, search = (route as? EinkRoute.Home)?.search.orEmpty(), page = 0))
                                },
                                onSelectLibrary = { libId ->
                                    if (route is EinkRoute.Libraries) replaceTopRoute(route.copy(libraryId = libId, page = 0))
                                },
                                onSelectSort = { sort ->
                                    if (route is EinkRoute.Libraries) replaceTopRoute(route.copy(sort = sort, page = 0))
                                },
                                onToggleMerge = { enabled ->
                                    handlePrefsChange(shelfPrefs.copy(mergeBangumi = enabled))
                                    if (route is EinkRoute.Libraries) replaceTopRoute(route.copy(mergeBangumi = enabled, page = 0))
                                },
                                onOpenSearchDialog = { showSearchDialog = true },
                                onDismissSearchDialog = { showSearchDialog = false },
                                onApplySearch = { query -> showSearchDialog = false; applySearchToCurrentRoute(query) },
                                onOpenJumpDialog = { showJumpDialog = true },
                                onDismissJumpDialog = { showJumpDialog = false },
                                onJumpPage = { target -> jumpToPage(target) },
                                onOpenLibraryPicker = { showLibraryPicker = true },
                                onDismissLibraryPicker = { showLibraryPicker = false },
                                onPreviousPage = { turnToPreviousPage() },
                                onNextPage = { turnToNextPage() },
                                onRetry = { replayPendingProgressAsync(); loadCurrentRoute(silent = false) },
                                onBackSubPage = { popRouteOrHome() },
                                onOpenSettings = { pushRoute(EinkRoute.Settings) },
                                onSelectTab = { tab -> selectMainTab(tab) },
                                availableUpdateVersion = availableUpdateVersion,
                                coversReleased = coversReleasedForBackground,
                                coverSessionEpoch = coverSessionEpoch,
                                measureKey = activeMeasureKey,
                                onToggleDarkMode = { handlePrefsChange(shelfPrefs.copy(darkMode = !shelfPrefs.darkMode)) },
                                onOpenOfflineShelf = shelfScope?.let { { pushRoute(EinkRoute.OfflineShelf) } },
                                offlineCompletedCount = scopedStatuses.values.count { it.status == OfflineDownloadStatus.COMPLETED },
                            )
                        }
                    }
                }
            }
        }

        val dialogScope = when (val st = stage) {
            is EinkAppStage.OfflineShelf -> OfflineScopeKey.from(st.originUrl, st.userId, st.isLocal)
            EinkAppStage.Shelf -> offlineController.activeScopeKey(currentOrigin, isLocalMode, shelfPrefs.pinnedUserId)
            else -> null
        }
        val dialogOrigin = when (val st = stage) {
            is EinkAppStage.OfflineShelf -> runCatching { ServerOrigin.parse(st.originUrl) }.getOrNull()
            else -> currentOrigin
        }
        val dialogLocal = (stage as? EinkAppStage.OfflineShelf)?.isLocal ?: isLocalMode
        offlineController.RenderDialogs(
            scopeKey = dialogScope,
            origin = dialogOrigin,
            isLocal = dialogLocal,
            deviceId = deviceId,
            onOpenBookOffline = { manifest ->
                if (dialogScope != null) openOfflineManifest(dialogScope, dialogOrigin, dialogLocal, manifest)
            },
            onOpenOfflineShelf = if (stage == EinkAppStage.Shelf && currentRoute() != EinkRoute.OfflineShelf) {
                { pushRoute(EinkRoute.OfflineShelf) }
            } else {
                null
            },
        )

        val activeEpubBook = epubDialogBook
        if (activeEpubBook != null) {
            EinkEpubActionDialog(
                book = activeEpubBook,
                state = epubDialogState,
                onDownloadAndOpen = { startEpubAction(activeEpubBook, exportToFile = false) },
                onDownloadAndExport = { startEpubAction(activeEpubBook, exportToFile = true) },
                onDismiss = { dismissEpubDialog() },
            )
        }
        val shelfTofu = pendingTofuError
        if (stage == EinkAppStage.Shelf && shelfTofu != null) {
            io.github.xjogger.fakekomga115.eink.EinkTofuCertDialog(
                certError = shelfTofu,
                onTrust = { handleTrustTofuCertificate(shelfTofu) },
                onDismiss = {
                    pendingTofuError = null
                    lastTofuRetryAction = null
                },
            )
        }
    }

    private fun canHandleHardwarePageTurn(isVolumeKey: Boolean): Boolean {
        if (stage != EinkAppStage.Shelf) return false
        if (isVolumeKey && !shelfPrefs.volumeKeysPageTurn) return false
        val route = currentRoute()
        if (route == EinkRoute.Settings || route == EinkRoute.OfflineShelf) return false
        if (showSearchDialog || showJumpDialog || showLibraryPicker || epubDialogBook != null ||
            pendingTofuError != null || offlineController.hasAnyModalOpen
        ) {
            return false
        }
        return currentFocus !is EditText
    }

    private fun handleBackAction(): Boolean {
        if (offlineController.dismissAllModals()) return true
        if (pendingTofuError != null) {
            pendingTofuError = null
            lastTofuRetryAction = null
            return true
        }
        if (epubDialogBook != null) { dismissEpubDialog(); return true }
        if (showSearchDialog) { showSearchDialog = false; return true }
        if (showJumpDialog) { showJumpDialog = false; return true }
        if (showLibraryPicker) { showLibraryPicker = false; return true }
        val activeStage = stage
        if (activeStage is EinkAppStage.OfflineShelf) {
            stage = activeStage.returnStage
            return true
        }
        if (activeStage == EinkAppStage.Shelf) {
            if (routeEntries.size > 1) {
                popRouteOrHome()
                return true
            }
            if (currentRoute() != EinkRoute.Home()) {
                resetToRoute(EinkRoute.Home())
                return true
            }
            return false
        }
        val currentStage = stage
        if (currentStage is EinkAppStage.Checking && !currentStage.allowSwitchServer) {
            return true
        }
        if (currentStage is EinkAppStage.Login) {
            if (isLocalMode) {
                return false
            }
            stage = EinkAppStage.ServerSetup(initialUrl = currentStage.originUrl)
            return true
        }
        return false
    }

    private fun newRouteEntry(route: EinkRoute): EinkRouteEntry = EinkRouteEntry(
        id = nextRouteEntryId++,
        route = route,
        pageSize = 0,
        layoutEpoch = layoutEpoch,
    )

    private fun currentRouteEntry(): EinkRouteEntry =
        routeEntries.lastOrNull() ?: EinkRouteEntry(id = 0L, route = EinkRoute.Home(), pageSize = 0, layoutEpoch = layoutEpoch)

    private fun currentRoute(): EinkRoute = currentRouteEntry().route

    private fun ensureApi(origin: ServerOrigin): EinkBookshelfApi {
        val existing = currentApi
        if (existing != null && existing.origin.url == origin.url) return existing
        val created = EinkBookshelfApi(
            origin = origin,
            deviceId = deviceId,
            userIdProvider = { shelfPrefs.pinnedUserId },
            isLocal = isLocalMode,
        )
        currentOrigin = origin
        currentApi = created
        return created
    }

    private fun handleConnectRequest(rawUrl: String) {
        if (isLocalMode) {
            val target = currentOrigin
                ?: localSnapshot?.originUrl?.takeIf { it.isNotBlank() }?.let { runCatching { ServerOrigin.parse(it) }.getOrNull() }
                ?: runCatching { normalizeServerOriginInput(rawUrl) }.getOrNull()
            if (target == null) {
                authError = AppStrings.tr("本机内嵌书库尚未就绪，请稍候重试")
                return
            }
            connectAndCheckOrigin(target, persistOrigin = false, returnToSetupOnError = true)
            return
        }
        val parsed = try {
            normalizeServerOriginInput(rawUrl)
        } catch (e: IllegalArgumentException) {
            authError = e.message ?: AppStrings.tr("服务器地址格式无效")
            return
        }
        connectAndCheckOrigin(parsed, persistOrigin = true, returnToSetupOnError = true)
    }

    private fun connectAndCheckOrigin(
        origin: ServerOrigin,
        persistOrigin: Boolean,
        returnToSetupOnError: Boolean,
    ) {
        authJob?.cancel()
        authBusy = true
        authError = null
        pendingTofuError = null
        val originChanged = currentOrigin != null && currentOrigin?.url != origin.url
        val activeInMemoryUserId = shelfPrefs.pinnedUserId.ifBlank { lastAuthenticatedUserId }
        val loadedPrefs = EinkShelfPrefs.load(this, origin.url)
        val probeApi = if (!originChanged && currentApi != null && currentApi?.origin?.url == origin.url) {
            currentApi!!
        } else {
            EinkBookshelfApi(
                origin = origin,
                deviceId = deviceId,
                userIdProvider = { loadedPrefs.pinnedUserId },
                isLocal = isLocalMode,
            )
        }
        if (!persistOrigin) {
            stage = EinkAppStage.Checking(allowSwitchServer = !isLocalMode)
        }

        authJob = lifecycleScope.launch {
            try {
                val status = probeApi.authStatus()
                if (persistOrigin && !isLocalMode) {
                    bootstrapPrefs.useEinkRemote(origin.url)
                }
                if (originChanged) {
                    loadJob?.cancel()
                    epubJob?.cancel()
                    epubDialogBook = null
                    showSearchDialog = false
                    showJumpDialog = false
                    showLibraryPicker = false
                    clearLoadedDataInMemory()
                    routeEntries = listOf(newRouteEntry(EinkRoute.Home()))
                    pendingMeasureLoadEntryId = 0L
                    coverLoader.evictMemoryForReader()
                    lastAuthenticatedUserId = ""
                }
                shelfPrefs = loadedPrefs
                ensureApi(origin)
                if (!status.claimed) {
                    if (originChanged) {
                        shelfPrefs = shelfPrefs.copy(pinnedUserId = "", pinnedUsername = "")
                    }
                    authBusy = false
                    stage = EinkAppStage.ServerSetup(
                        initialUrl = origin.url,
                        unclaimedHintUrl = origin.url,
                    )
                    return@launch
                }
                if (status.authenticated) {
                    val previousUserId = activeInMemoryUserId.ifBlank { loadedPrefs.pinnedUserId }
                    offloadCapabilities = status.einkOffloadCapabilities
                    EinkShelfPrefs.savePinnedIdentity(this@EinkBookshelfActivity, origin.url, status.userId, status.username)
                    offlineController.syncAuthenticatedScope(origin, isLocalMode, status.userId, status.username, deviceId)
                    lastAuthenticatedUserId = status.userId
                    shelfPrefs = shelfPrefs.copy(
                        pinnedUserId = status.userId,
                        pinnedUsername = status.username,
                    )
                    val session = ReaderPreferences.Session(origin, isLocalMode)
                    ReaderPreferences.noteIdentity(session, status.userId, status.isAdmin, true)
                    lifecycleScope.launch(Dispatchers.IO) {
                        ReaderPreferences.registerDevice(session, deviceId, Build.MODEL ?: "E-Ink", true)
                    }
                    if (!originChanged && previousUserId.isNotBlank() && previousUserId != status.userId) {
                        clearLoadedDataInMemory()
                        routeEntries = listOf(newRouteEntry(EinkRoute.Home()))
                        pendingMeasureLoadEntryId = 0L
                        coverLoader.evictMemoryForReader()
                    }
                    authBusy = false
                    stage = EinkAppStage.Shelf
                    replayPendingProgressAsync()
                    triggerLoadOrDeferForCurrentEntry()
                } else {
                    offloadCapabilities = null
                    if (originChanged) {
                        shelfPrefs = shelfPrefs.copy(pinnedUserId = "", pinnedUsername = "")
                    }
                    authBusy = false
                    stage = EinkAppStage.Login(originUrl = origin.url)
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (tofu: TofuCertificateUntrustedException) {
                authBusy = false
                pendingTofuError = tofu
                lastTofuRetryAction = { connectAndCheckOrigin(origin, persistOrigin, returnToSetupOnError) }
                if (returnToSetupOnError) {
                    stage = EinkAppStage.ServerSetup(initialUrl = origin.url)
                }
            } catch (error: Throwable) {
                authBusy = false
                val msg = error.message?.takeIf { it.isNotBlank() } ?: AppStrings.tr("连接服务器失败，请检查地址与网络")
                authError = msg
                if (returnToSetupOnError) {
                    stage = EinkAppStage.ServerSetup(initialUrl = origin.url, errorMessage = msg)
                } else {
                    stage = EinkAppStage.Checking(message = msg, allowSwitchServer = false)
                }
            }
        }
    }

    private fun handleLoginRequest(username: String, password: String) {
        val origin = currentOrigin ?: return
        val cleanUser = username.trim()
        if (cleanUser.isEmpty() || password.isEmpty()) {
            authError = AppStrings.tr("请输入用户名和密码")
            return
        }
        val api = ensureApi(origin)
        authJob?.cancel()
        authBusy = true
        authError = null
        pendingTofuError = null

        authJob = lifecycleScope.launch {
            try {
                val result = api.login(cleanUser, password)
                val previousUserId = shelfPrefs.pinnedUserId.ifBlank { lastAuthenticatedUserId }
                EinkShelfPrefs.savePinnedIdentity(this@EinkBookshelfActivity, origin.url, result.userId, result.username)
                offlineController.syncAuthenticatedScope(origin, isLocalMode, result.userId, result.username, deviceId)
                lastAuthenticatedUserId = result.userId
                shelfPrefs = shelfPrefs.copy(
                    pinnedUserId = result.userId,
                    pinnedUsername = result.username,
                )
                val session = ReaderPreferences.Session(origin, isLocalMode)
                ReaderPreferences.noteIdentity(session, result.userId, result.isAdmin, true)
                lifecycleScope.launch(Dispatchers.IO) {
                    ReaderPreferences.registerDevice(session, deviceId, Build.MODEL ?: "E-Ink", true)
                }
                if (previousUserId.isNotBlank() && previousUserId != result.userId) {
                    clearLoadedDataInMemory()
                    routeEntries = listOf(newRouteEntry(EinkRoute.Home()))
                    pendingMeasureLoadEntryId = 0L
                    coverLoader.evictMemoryForReader()
                }
                authBusy = false
                stage = EinkAppStage.Shelf
                refreshCapabilitiesAsync(origin, api)
                replayPendingProgressAsync()
                triggerLoadOrDeferForCurrentEntry()
            } catch (ce: CancellationException) {
                throw ce
            } catch (tofu: TofuCertificateUntrustedException) {
                authBusy = false
                pendingTofuError = tofu
                lastTofuRetryAction = { handleLoginRequest(username, password) }
            } catch (httpErr: EinkHttpException) {
                authBusy = false
                authError = httpErr.serverMessage.ifBlank { AppStrings.trf("登录失败（HTTP %d）", httpErr.statusCode) }
            } catch (error: Throwable) {
                authBusy = false
                authError = error.message?.takeIf { it.isNotBlank() } ?: AppStrings.tr("登录失败，请检查网络连接")
            }
        }
    }

    private fun handleTrustTofuCertificate(certError: TofuCertificateUntrustedException) {
        runCatching { TofuCertStore.pin(certError.originUrl, certError.sha256Hex) }
        pendingTofuError = null
        val retry = lastTofuRetryAction
        lastTofuRetryAction = null
        retry?.invoke()
    }

    private fun prepareAccountTransition(origin: ServerOrigin?, userId: String, message: String) {
        accountTransitionInProgress = true
        offlineController.unbindAndClearLastScope(origin, isLocalMode, userId)
        loadJob?.cancel(); epubJob?.cancel(); authJob?.cancel()
        showSearchDialog = false; showJumpDialog = false; showLibraryPicker = false
        epubDialogBook = null; pendingTofuError = null; lastTofuRetryAction = null
        stage = EinkAppStage.Checking(message = message, allowSwitchServer = false)
    }

    private fun finalizeAccountReset() {
        lastAuthenticatedUserId = ""; offloadCapabilities = null
        shelfPrefs = shelfPrefs.copy(pinnedUserId = "", pinnedUsername = "")
        loadJob?.cancel(); epubJob?.cancel()
        clearLoadedDataInMemory(); coverLoader.evictMemoryForReader()
        routeEntries = listOf(newRouteEntry(EinkRoute.Home()))
        pendingMeasureLoadEntryId = 0L; authError = null
    }

    private fun handleLogout() = performLogout(clearOfflineCache = false)

    private fun performLogout(clearOfflineCache: Boolean) {
        val origin = currentOrigin ?: return
        val userId = shelfPrefs.pinnedUserId
        val activeScope = offlineController.activeScopeKey(origin, isLocalMode, userId)
        prepareAccountTransition(origin, userId, AppStrings.tr("正在退出登录…"))
        authJob = lifecycleScope.launch {
            try {
                flushProgressBeforeAccountChange(origin, userId)
                runCatchingCancellable { withTimeoutOrNull(3000L) { ensureApi(origin).logout() } }
                if (clearOfflineCache && activeScope != null) {
                    withContext(Dispatchers.IO) { offlineController.manager.clearScope(activeScope.scopeHash) }
                }
                PlatformCookieStore.clearOrigin(origin)
                reinjectLocalGuardCookieIfNeeded(origin)
                EinkShelfPrefs.clearPinnedIdentity(this@EinkBookshelfActivity, origin.url)
                finalizeAccountReset()
                stage = EinkAppStage.Login(originUrl = origin.url)
            } finally {
                accountTransitionInProgress = false
            }
        }
    }

    private fun handleSwitchServer() {
        val origin = currentOrigin
        val userId = shelfPrefs.pinnedUserId
        prepareAccountTransition(origin, userId, AppStrings.tr("正在切换服务器…"))
        authJob = lifecycleScope.launch {
            try {
                if (origin != null) {
                    flushProgressBeforeAccountChange(origin, userId)
                    runCatchingCancellable { withTimeoutOrNull(3000L) { ensureApi(origin).logout() } }
                    PlatformCookieStore.clearOrigin(origin)
                    reinjectLocalGuardCookieIfNeeded(origin)
                    EinkShelfPrefs.clearPinnedIdentity(this@EinkBookshelfActivity, origin.url)
                }
                finalizeAccountReset()
                stage = if (isLocalMode) {
                    if (origin != null) EinkAppStage.Login(originUrl = origin.url)
                    else EinkAppStage.Checking(message = AppStrings.tr("正在启动本机内嵌书库…"), allowSwitchServer = false)
                } else {
                    EinkAppStage.ServerSetup(initialUrl = origin?.url ?: bootstrapPrefs.remoteUrl())
                }
            } finally {
                accountTransitionInProgress = false
            }
        }
    }

    private suspend fun flushProgressBeforeAccountChange(origin: ServerOrigin, userId: String) {
        if (userId.isBlank()) return
        val session = ReaderPreferences.Session(origin, isLocalMode)
        if (!session.current()) return
        val store = SharedPreferencesProgressQueueStore.forContext(this)
        val key = progressOriginKey(origin, isLocalMode)
        if (!store.hasPending(key, userId)) return
        withTimeoutOrNull(PROGRESS_FLUSH_TIMEOUT_MS) {
            val job = ReaderProgressReplayer.replayIfPending(
                store = store,
                session = session,
                userId = userId,
                deviceId = deviceId,
                callback = null,
            )
            if (job != null) {
                job.join()
            } else {
                while (store.hasPending(key, userId)) {
                    delay(100L)
                }
            }
        }
    }

    private fun replayPendingProgressAsync() {
        val origin = currentOrigin ?: return
        val userId = shelfPrefs.pinnedUserId
        if (userId.isBlank()) return
        val session = ReaderPreferences.Session(origin, isLocalMode)
        if (!session.current()) return
        ReaderProgressReplayer.replayIfPending(
            context = this,
            session = session,
            userId = userId,
            deviceId = deviceId,
            callback = ReaderProgressReplayer.SyncCallback { _, entries ->
                if (entries.isNotEmpty() && stage == EinkAppStage.Shelf) {
                    runOnUiThread {
                        if (!isDestroyed && stage == EinkAppStage.Shelf) {
                            loadCurrentRoute(silent = true)
                        }
                    }
                }
            },
        )
    }

    private fun handleUnauthorized() {
        val origin = currentOrigin ?: return
        offlineController.manager.pauseAll()
        loadJob?.cancel()
        epubJob?.cancel()
        epubDialogBook = null
        clearTransientDialogs()
        pageLoading = false
        pendingMeasureLoadEntryId = 0L
        authError = null
        if (shelfPrefs.pinnedUserId.isNotBlank()) {
            lastAuthenticatedUserId = shelfPrefs.pinnedUserId
        }
        EinkShelfPrefs.clearPinnedIdentity(this, origin.url)
        offloadCapabilities = null
        shelfPrefs = shelfPrefs.copy(pinnedUserId = "", pinnedUsername = "")
        // Preserve offline progress queue and routeEntries so re-login restores exact route!
        stage = EinkAppStage.Login(
            originUrl = origin.url,
            reason = AppStrings.tr("登录会话已失效，请重新登录（重新登录后自动恢复原页面）"),
        )
    }

    private fun handlePrefsChange(updated: EinkShelfPrefs) {
        val next = updated.sanitized()
        EinkShelfPrefs.save(this, next, currentOrigin?.url ?: if (isLocalMode) "" else bootstrapPrefs.remoteUrl())
        applyShelfPrefsUpdate(next)
    }

    private fun applyShelfPrefsUpdate(next: EinkShelfPrefs) {
        val prev = shelfPrefs
        if (prev == next) return
        shelfPrefs = next
        if (prev.darkMode != next.darkMode) applyEinkSystemBars(next.darkMode)
        if (prev.affectsShelfLayoutComparedTo(next)) {
            // Only real geometry-affecting display prefs bump layoutEpoch; push/pop preserves lower layers.
            layoutEpoch++
            if (loadJob?.isActive == true) {
                loadJob?.cancel()
                val top = currentRouteEntry()
                if (stage == EinkAppStage.Shelf && top.route != EinkRoute.Settings && top.route != EinkRoute.OfflineShelf) {
                    pendingMeasureLoadEntryId = top.id
                }
            }
        }
    }

    private fun handleOffloadConfigChange(updated: EinkOffloadConfig) {
        val clean = updated.sanitize()
        handlePrefsChange(shelfPrefs.copy(offloadConfig = clean))
        val origin = currentOrigin ?: return
        val api = ensureApi(origin)
        if (shelfPrefs.pinnedUserId.isBlank()) return
        lifecycleScope.launch {
            runCatchingCancellable {
                api.saveEinkOffloadConfig(clean)
            }
        }
    }

    private fun refreshCapabilitiesAsync(origin: ServerOrigin, api: EinkBookshelfApi) {
        lifecycleScope.launch {
            val caps = runCatchingCancellable { api.authStatus() }.getOrNull()?.einkOffloadCapabilities
            if (currentOrigin?.url == origin.url && stage == EinkAppStage.Shelf) {
                offloadCapabilities = caps
            }
        }
    }

    @Suppress("DEPRECATION")
    private fun applyEinkSystemBars(darkMode: Boolean) {
        val win = window ?: return
        val barColor = if (darkMode) android.graphics.Color.BLACK else android.graphics.Color.WHITE
        win.statusBarColor = barColor
        win.navigationBarColor = barColor
        win.decorView.setBackgroundColor(barColor)
        WindowCompat.getInsetsController(win, win.decorView).apply {
            isAppearanceLightStatusBars = !darkMode
            isAppearanceLightNavigationBars = !darkMode
        }
    }

    private fun handleClearCoverCache() {
        lifecycleScope.launch(Dispatchers.IO) {
            coverLoader.clearAllCaches()
            withContext(Dispatchers.Main) {
                coverVersion = System.currentTimeMillis().toString()
            }
        }
    }

    private fun handlePageSizeMeasured(entryId: Long, newSize: Int) {
        if (newSize <= 0 || stage != EinkAppStage.Shelf) return
        val top = routeEntries.lastOrNull() ?: return
        // Bind measurement callbacks strictly to the owning stack entry ID so a departing route's
        // recomposition frame can never pollute or rescale the active stack top.
        if (top.id != entryId || top.route == EinkRoute.Settings || top.route == EinkRoute.OfflineShelf) return

        val oldSize = top.pageSize
        val epochStale = top.layoutEpoch != layoutEpoch
        val waitingForLoad = pendingMeasureLoadEntryId == top.id
        if (oldSize == newSize && !epochStale && !waitingForLoad) return

        val nextRoute = if (oldSize > 0 && oldSize != newSize) {
            val adjustedPage = ((top.route.currentPage().toLong() * oldSize.toLong()) / newSize.toLong())
                .toInt()
                .coerceAtLeast(0)
            top.route.withPage(adjustedPage)
        } else {
            top.route
        }
        val updated = routeEntries.toMutableList()
        updated[updated.lastIndex] = top.copy(
            route = nextRoute,
            pageSize = newSize,
            layoutEpoch = layoutEpoch,
        )
        routeEntries = updated
        if (waitingForLoad) {
            pendingMeasureLoadEntryId = 0L
        }

        val shouldLoad = oldSize == 0 || oldSize != newSize || waitingForLoad || (epochStale && pageLoading)
        if (shouldLoad) {
            loadCurrentRoute(silent = false)
        }
    }

    private fun triggerLoadOrDeferForCurrentEntry() {
        val top = currentRouteEntry()
        if (top.route == EinkRoute.Settings || top.route == EinkRoute.OfflineShelf) {
            loadJob?.cancel()
            pendingMeasureLoadEntryId = 0L
            pageLoading = false
            pageError = null
            return
        }
        if (stage != EinkAppStage.Shelf) {
            return
        }
        if (top.pageSize > 0 && top.layoutEpoch == layoutEpoch) {
            pendingMeasureLoadEntryId = 0L
            loadCurrentRoute(silent = false)
        } else {
            // Never reuse another route layer's measured pageSize on push/reset or after a
            // layoutEpoch change; cancel in-flight work and wait for this layer's own measure.
            loadJob?.cancel()
            pendingMeasureLoadEntryId = top.id
            pageLoading = true
            pageError = null
        }
    }

    private fun selectMainTab(tab: EinkMainTab) {
        if (tab == EinkMainTab.SETTINGS) {
            if (currentRoute() != EinkRoute.Settings) pushRoute(EinkRoute.Settings)
            return
        }
        val next = when (tab) {
            EinkMainTab.HOME -> EinkRoute.Home()
            EinkMainTab.LIBRARIES -> EinkRoute.Libraries(mergeBangumi = shelfPrefs.mergeBangumi)
            EinkMainTab.COLLECTIONS -> EinkRoute.Collections()
            EinkMainTab.READLISTS -> EinkRoute.ReadLists()
            EinkMainTab.HISTORY -> EinkRoute.History()
            EinkMainTab.SETTINGS -> EinkRoute.Settings
        }
        if (currentRoute() != next) resetToRoute(next)
    }

    private fun clearTransientDialogs() {
        showSearchDialog = false; showJumpDialog = false; showLibraryPicker = false
    }

    private fun resetToRoute(route: EinkRoute) {
        clearTransientDialogs()
        routeEntries = listOf(newRouteEntry(route))
        noteNavigationForAutoRefresh()
        triggerLoadOrDeferForCurrentEntry()
    }

    private fun pushRoute(route: EinkRoute) {
        clearTransientDialogs()
        routeEntries = routeEntries + newRouteEntry(route)
        noteNavigationForAutoRefresh()
        triggerLoadOrDeferForCurrentEntry()
    }

    private fun replaceTopRoute(route: EinkRoute) {
        clearTransientDialogs()
        val updated = routeEntries.toMutableList()
        if (updated.isEmpty()) {
            updated.add(newRouteEntry(route))
        } else {
            val currentTop = updated.last()
            val sameKind = currentTop.route::class == route::class
            updated[updated.lastIndex] = if (sameKind) {
                currentTop.copy(route = route)
            } else {
                newRouteEntry(route)
            }
        }
        routeEntries = updated
        noteNavigationForAutoRefresh()
        triggerLoadOrDeferForCurrentEntry()
    }

    private fun popRouteOrHome() {
        clearTransientDialogs()
        routeEntries = if (routeEntries.size > 1) {
            routeEntries.dropLast(1)
        } else {
            listOf(newRouteEntry(EinkRoute.Home()))
        }
        availableUpdateVersion = AutoUpdateChecker.getCachedAvailableVersion(this)
        noteNavigationForAutoRefresh()
        triggerLoadOrDeferForCurrentEntry()
    }

    private fun switchSeriesVersion(targetSeriesId: String) {
        detailLoadedSeriesId = ""
        detailSeries = null
        detailBooks = emptyList()
        replaceTopRoute(EinkRoute.SeriesDetail(seriesId = targetSeriesId, page = 0))
    }

    private fun applySearchToCurrentRoute(query: String) {
        val updated = when (val route = currentRoute()) {
            is EinkRoute.Home -> route.copy(search = query, page = 0)
            is EinkRoute.Libraries -> route.copy(search = query, page = 0)
            is EinkRoute.Collections -> route.copy(search = query, page = 0)
            is EinkRoute.CollectionDetail -> route.copy(search = query, page = 0)
            is EinkRoute.ReadLists -> route.copy(search = query, page = 0)
            is EinkRoute.ReadListDetail -> route.copy(search = query, page = 0)
            is EinkRoute.History -> route.copy(search = query, page = 0)
            is EinkRoute.SeriesDetail, EinkRoute.Settings, EinkRoute.OfflineShelf -> route
        }
        replaceTopRoute(updated)
    }

    private fun turnToPreviousPage() {
        val route = currentRoute()
        val page = route.currentPage()
        if (pageLoading || page <= 0) return
        replaceTopRoute(route.withPage(page - 1))
    }

    private fun turnToNextPage() {
        val route = currentRoute()
        val page = route.currentPage()
        if (pageLoading || page + 1 >= totalPages) return
        replaceTopRoute(route.withPage(page + 1))
    }

    private fun jumpToPage(targetZeroBased: Int) {
        showJumpDialog = false
        val route = currentRoute()
        val clamped = targetZeroBased.coerceIn(0, (totalPages - 1).coerceAtLeast(0))
        if (clamped == route.currentPage()) return
        replaceTopRoute(route.withPage(clamped))
    }

    private fun noteNavigationForAutoRefresh() {
        val every = shelfPrefs.autoFullRefreshEveryPages
        if (every <= 0) return
        pageTurnRefreshCounter++
        if (pageTurnRefreshCounter >= every) {
            pageTurnRefreshCounter = 0
            triggerFullRefresh()
        }
    }

    private fun triggerFullRefresh() {
        window?.decorView?.let { decor ->
            EinkRefreshHelper.process.refresh(decor)
        }
    }

    private fun clearLoadedDataInMemory() {
        libraries = emptyList()
        librariesLoaded = false
        seriesPageItems = emptyList()
        bookPageItems = emptyList()
        collectionPageItems = emptyList()
        readListPageItems = emptyList()
        detailSeries = null
        detailVersions = null
        detailBooks = emptyList()
        detailLoadedSeriesId = ""
        totalElements = 0L
        totalPages = 1
        pageError = null
        pageLoading = false
    }

    private fun loadCurrentRoute(silent: Boolean) {
        if (stage != EinkAppStage.Shelf) return
        val origin = currentOrigin ?: return
        val api = ensureApi(origin)
        val entry = currentRouteEntry()
        val route = entry.route
        if (route == EinkRoute.Settings || route == EinkRoute.OfflineShelf) return

        // Defer network loads until the active route layer has measured its own pageSize for the
        // current layoutEpoch; never fall back to another layer's size or a synthetic constant.
        if (entry.pageSize <= 0 || entry.layoutEpoch != layoutEpoch) {
            loadJob?.cancel()
            pendingMeasureLoadEntryId = entry.id
            if (!silent) {
                pageLoading = true
                pageError = null
            }
            return
        }

        val requestEntryId = entry.id
        val pageSize = entry.pageSize
        val requestEpoch = entry.layoutEpoch
        pendingMeasureLoadEntryId = 0L

        val hadPageError = pageError != null
        loadJob?.cancel()
        if (!silent) {
            pageLoading = true
            pageError = null
        }

        loadJob = lifecycleScope.launch {
            fun isRequestStillActive(): Boolean {
                if (stage != EinkAppStage.Shelf) return false
                val top = routeEntries.lastOrNull() ?: return false
                return top.id == requestEntryId &&
                    top.route == route &&
                    top.pageSize == pageSize &&
                    top.layoutEpoch == requestEpoch &&
                    layoutEpoch == requestEpoch
            }

            try {
                when (route) {
                    is EinkRoute.Home -> {
                        shelfHeaderTitle = "首页"
                        if (route.view == EinkHomeView.RECENT) {
                            val page = api.recentSeries(route.page, pageSize, route.search)
                            if (!isRequestStillActive()) return@launch
                            if (clampOutOfRangePageIfNeeded(requestEntryId, route, pageSize, requestEpoch, page.effectiveTotalPages)) return@launch
                            seriesPageItems = page.content
                            bookPageItems = emptyList()
                            collectionPageItems = emptyList()
                            readListPageItems = emptyList()
                            totalElements = page.totalElements
                            totalPages = page.effectiveTotalPages
                        } else {
                            val page = api.continueReadingBooks(route.page, pageSize, route.search)
                            if (!isRequestStillActive()) return@launch
                            if (clampOutOfRangePageIfNeeded(requestEntryId, route, pageSize, requestEpoch, page.effectiveTotalPages)) return@launch
                            bookPageItems = page.content
                            seriesPageItems = emptyList()
                            collectionPageItems = emptyList()
                            readListPageItems = emptyList()
                            totalElements = page.totalElements
                            totalPages = page.effectiveTotalPages
                        }
                    }
                    is EinkRoute.Libraries -> {
                        if (!librariesLoaded) {
                            val fetchedLibraries = api.libraries()
                            if (!isRequestStillActive()) return@launch
                            libraries = fetchedLibraries
                            librariesLoaded = true
                        }
                        val selectedLib = libraries.firstOrNull { it.id == route.libraryId }
                        shelfHeaderTitle = selectedLib?.name ?: "全部书库"
                        val page = api.librarySeries(
                            sort = route.sort,
                            page = route.page,
                            size = pageSize,
                            libraryId = route.libraryId,
                            mergeBangumi = route.mergeBangumi,
                            search = route.search,
                        )
                        if (!isRequestStillActive()) return@launch
                        if (clampOutOfRangePageIfNeeded(requestEntryId, route, pageSize, requestEpoch, page.effectiveTotalPages)) return@launch
                        seriesPageItems = page.content
                        bookPageItems = emptyList()
                        collectionPageItems = emptyList()
                        readListPageItems = emptyList()
                        totalElements = page.totalElements
                        totalPages = page.effectiveTotalPages
                    }
                    is EinkRoute.Collections -> {
                        shelfHeaderTitle = "收藏夹"
                        val page = api.collections(route.page, pageSize, route.search)
                        if (!isRequestStillActive()) return@launch
                        if (clampOutOfRangePageIfNeeded(requestEntryId, route, pageSize, requestEpoch, page.effectiveTotalPages)) return@launch
                        collectionPageItems = page.content
                        seriesPageItems = emptyList()
                        bookPageItems = emptyList()
                        readListPageItems = emptyList()
                        totalElements = page.totalElements
                        totalPages = page.effectiveTotalPages
                    }
                    is EinkRoute.CollectionDetail -> {
                        val (page, infoResult) = coroutineScope {
                            val detailDeferred = if (route.collectionName.isBlank()) {
                                async { runCatchingCancellable { api.collection(route.collectionId) } }
                            } else {
                                null
                            }
                            val fetchedPage = api.collectionSeries(route.collectionId, route.page, pageSize, route.search)
                            fetchedPage to detailDeferred?.await()
                        }
                        val infoErr = infoResult?.exceptionOrNull()
                        if (infoErr is EinkUnauthorizedException) throw infoErr
                        if (!isRequestStillActive()) return@launch
                        val info = infoResult?.getOrNull()
                        shelfHeaderTitle = info?.name?.ifBlank { route.collectionName }
                            ?: route.collectionName.ifBlank { "收藏夹" }
                        if (clampOutOfRangePageIfNeeded(requestEntryId, route, pageSize, requestEpoch, page.effectiveTotalPages)) return@launch
                        seriesPageItems = page.content
                        bookPageItems = emptyList()
                        collectionPageItems = emptyList()
                        readListPageItems = emptyList()
                        totalElements = page.totalElements
                        totalPages = page.effectiveTotalPages
                    }
                    is EinkRoute.ReadLists -> {
                        shelfHeaderTitle = "阅读列表"
                        val page = api.readLists(route.page, pageSize, route.search)
                        if (!isRequestStillActive()) return@launch
                        if (clampOutOfRangePageIfNeeded(requestEntryId, route, pageSize, requestEpoch, page.effectiveTotalPages)) return@launch
                        readListPageItems = page.content
                        seriesPageItems = emptyList()
                        bookPageItems = emptyList()
                        collectionPageItems = emptyList()
                        totalElements = page.totalElements
                        totalPages = page.effectiveTotalPages
                    }
                    is EinkRoute.ReadListDetail -> {
                        val (page, infoResult) = coroutineScope {
                            val detailDeferred = if (route.readListName.isBlank()) {
                                async { runCatchingCancellable { api.readList(route.readListId) } }
                            } else {
                                null
                            }
                            val fetchedPage = api.readListBooks(route.readListId, route.page, pageSize, route.search)
                            fetchedPage to detailDeferred?.await()
                        }
                        val infoErr = infoResult?.exceptionOrNull()
                        if (infoErr is EinkUnauthorizedException) throw infoErr
                        if (!isRequestStillActive()) return@launch
                        val info = infoResult?.getOrNull()
                        shelfHeaderTitle = info?.name?.ifBlank { route.readListName }
                            ?: route.readListName.ifBlank { "阅读列表" }
                        if (clampOutOfRangePageIfNeeded(requestEntryId, route, pageSize, requestEpoch, page.effectiveTotalPages)) return@launch
                        bookPageItems = page.content
                        seriesPageItems = emptyList()
                        collectionPageItems = emptyList()
                        readListPageItems = emptyList()
                        totalElements = page.totalElements
                        totalPages = page.effectiveTotalPages
                    }
                    is EinkRoute.History -> {
                        shelfHeaderTitle = "历史"
                        val page = api.historyBooks(route.page, pageSize, route.search)
                        if (!isRequestStillActive()) return@launch
                        if (clampOutOfRangePageIfNeeded(requestEntryId, route, pageSize, requestEpoch, page.effectiveTotalPages)) return@launch
                        bookPageItems = page.content
                        seriesPageItems = emptyList()
                        collectionPageItems = emptyList()
                        readListPageItems = emptyList()
                        totalElements = page.totalElements
                        totalPages = page.effectiveTotalPages
                    }
                    is EinkRoute.SeriesDetail -> {
                        val needMeta = detailLoadedSeriesId != route.seriesId || detailSeries == null || silent
                        val (booksPage, seriesResult, versionsResult) = coroutineScope {
                            val seriesDeferred = if (needMeta) {
                                async { runCatchingCancellable { api.series(route.seriesId) } }
                            } else {
                                null
                            }
                            val versionsDeferred = if (needMeta) {
                                async { runCatchingCancellable { api.seriesVersions(route.seriesId) } }
                            } else {
                                null
                            }
                            val fetchedBooks = api.seriesBooks(route.seriesId, route.page, pageSize)
                            Triple(fetchedBooks, seriesDeferred?.await(), versionsDeferred?.await())
                        }
                        val seriesErr = seriesResult?.exceptionOrNull()
                        if (seriesErr is EinkUnauthorizedException) throw seriesErr
                        val versionsErr = versionsResult?.exceptionOrNull()
                        if (versionsErr is EinkUnauthorizedException) throw versionsErr
                        if (!isRequestStillActive()) return@launch
                        if (seriesResult != null) {
                            detailSeries = seriesResult.getOrThrow()
                            detailLoadedSeriesId = route.seriesId
                        }
                        if (versionsResult != null) {
                            detailVersions = versionsResult.getOrNull()
                        }
                        if (clampOutOfRangePageIfNeeded(requestEntryId, route, pageSize, requestEpoch, booksPage.effectiveTotalPages)) return@launch
                        detailBooks = booksPage.content
                        totalElements = booksPage.totalElements
                        totalPages = booksPage.effectiveTotalPages
                    }
                    EinkRoute.Settings, EinkRoute.OfflineShelf -> Unit
                }
                if (!isRequestStillActive()) return@launch
                if (bookPageItems.isNotEmpty()) {
                    offlineController.syncRemoteBookReadStates(origin, isLocalMode, shelfPrefs.pinnedUserId, bookPageItems)
                }
                if (detailBooks.isNotEmpty() && route is EinkRoute.SeriesDetail) {
                    offlineController.syncRemoteBookReadStates(origin, isLocalMode, shelfPrefs.pinnedUserId, detailBooks)
                }
                pageError = null
                pageLoading = false
                if (hadPageError) replayPendingProgressAsync()
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: EinkUnauthorizedException) {
                if (currentOrigin?.url == origin.url && stage == EinkAppStage.Shelf) {
                    handleUnauthorized()
                }
            } catch (tofu: TofuCertificateUntrustedException) {
                if (!isRequestStillActive()) return@launch
                pageLoading = false
                pendingTofuError = tofu
                lastTofuRetryAction = { loadCurrentRoute(silent = false) }
            } catch (error: Throwable) {
                if (!isRequestStillActive()) return@launch
                pageLoading = false
                if (!silent) {
                    pageError = error.message?.takeIf { it.isNotBlank() } ?: AppStrings.tr("加载失败，请重试")
                }
            }
        }
    }

    private fun clampOutOfRangePageIfNeeded(
        entryId: Long,
        route: EinkRoute,
        pageSize: Int,
        requestEpoch: Int,
        effectiveTotalPages: Int,
    ): Boolean {
        // Verify the stack top still matches the exact route entry, pageSize, and layoutEpoch
        // before clamping so a slow response can never truncate another layer's page.
        val top = routeEntries.lastOrNull() ?: return true
        if (top.id != entryId || top.route != route || top.pageSize != pageSize || top.layoutEpoch != requestEpoch || layoutEpoch != requestEpoch) {
            return true
        }
        val lastValid = (effectiveTotalPages - 1).coerceAtLeast(0)
        if (route.currentPage() > lastValid) {
            val updated = routeEntries.toMutableList()
            updated[updated.lastIndex] = top.copy(route = route.withPage(lastValid))
            routeEntries = updated
            loadCurrentRoute(silent = false)
            return true
        }
        return false
    }

    private fun buildShelfTiles(route: EinkRoute, origin: ServerOrigin): List<EinkTileModel> =
        EinkOfflineAndEpubHelpers.buildShelfTiles(
            route = route,
            seriesItems = seriesPageItems,
            bookItems = bookPageItems,
            collectionItems = collectionPageItems,
            readListItems = readListPageItems,
            onOpenSeries = { series ->
                detailLoadedSeriesId = ""
                detailSeries = series
                detailVersions = null
                detailBooks = emptyList()
                pushRoute(EinkRoute.SeriesDetail(seriesId = series.id, page = 0))
            },
            onOpenBook = { book ->
                if (book.isTextOrDrmEpub) openEpubDialog(book)
                else launchComicReader(origin, book.seriesId, book.id, book.resumePage)
            },
            onOpenCollection = { item ->
                pushRoute(EinkRoute.CollectionDetail(collectionId = item.id, collectionName = item.name))
            },
            onOpenReadList = { item ->
                pushRoute(EinkRoute.ReadListDetail(readListId = item.id, readListName = item.name))
            },
        )

    private fun launchComicReader(
        origin: ServerOrigin,
        seriesId: String,
        bookId: String,
        page: Int,
    ): Boolean {
        awaitingReaderResult = true
        val opened = openNativeReader(
            origin = origin,
            seriesId = seriesId,
            bookId = bookId,
            page = page.coerceAtLeast(1),
            incognito = false,
        )
        if (!opened) {
            awaitingReaderResult = false
        }
        return opened
    }

    private fun openEpubDialog(book: EinkBookItem) {
        epubJob?.cancel()
        pendingDownloadedEpub = null
        epubDialogBook = book
        epubDialogState = EinkEpubDialogState.Idle
    }

    private fun dismissEpubDialog() {
        epubJob?.cancel()
        epubJob = null
        epubDialogBook = null
        epubDialogState = EinkEpubDialogState.Idle
    }

    private fun startEpubAction(book: EinkBookItem, exportToFile: Boolean) {
        val origin = currentOrigin ?: return
        epubJob?.cancel()
        epubJob = lifecycleScope.launch {
            try {
                val existing = pendingDownloadedEpub
                val downloaded = if (existing != null && existing.file.isFile) {
                    existing
                } else {
                    epubDialogState = EinkEpubDialogState.Downloading(0L, -1L, AppStrings.tr("正在连接下载 EPUB…"))
                    EinkEpubExporter.downloadEpub(
                        context = this@EinkBookshelfActivity,
                        origin = origin,
                        book = book,
                        deviceId = deviceId,
                        userId = shelfPrefs.pinnedUserId,
                        onProgress = { loaded, total ->
                            val text = EinkOfflineAndEpubHelpers.formatEpubDownloadProgressLocalized(loaded, total)
                            runOnUiThread {
                                if (epubDialogBook?.id == book.id) {
                                    epubDialogState = EinkEpubDialogState.Downloading(loaded, total, text)
                                }
                            }
                        },
                        isLocal = isLocalMode,
                    ).also { pendingDownloadedEpub = it }
                }

                if (!exportToFile) {
                    val (opened, message) = EinkEpubExporter.openInExternalReader(this@EinkBookshelfActivity, downloaded)
                    epubDialogState = if (opened) {
                        EinkEpubDialogState.Done(message)
                    } else {
                        EinkEpubDialogState.Error(message)
                    }
                } else {
                    if (EinkEpubExporter.hasSafDocumentPicker(this@EinkBookshelfActivity, downloaded.displayName)) {
                        epubDialogState = EinkEpubDialogState.Downloading(1L, 1L, AppStrings.tr("请在系统选择器中选择保存位置…"))
                        safCreateDocumentLauncher.launch(EinkEpubExporter.createSafDocumentIntent(downloaded.displayName))
                    } else if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q &&
                        ContextCompat.checkSelfPermission(
                            this@EinkBookshelfActivity,
                            Manifest.permission.WRITE_EXTERNAL_STORAGE,
                        ) != PackageManager.PERMISSION_GRANTED
                    ) {
                        epubDialogState = EinkEpubDialogState.Downloading(1L, 1L, AppStrings.tr("请授予存储写入权限以导出到 Download/MangaAlpha/…"))
                        writeStoragePermissionLauncher.launch(Manifest.permission.WRITE_EXTERNAL_STORAGE)
                    } else {
                        exportDownloadedToPublicDownloads(downloaded)
                    }
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: EinkUnauthorizedException) {
                handleUnauthorized()
            } catch (tofu: TofuCertificateUntrustedException) {
                epubDialogState = EinkEpubDialogState.Idle
                pendingTofuError = tofu
                lastTofuRetryAction = { startEpubAction(book, exportToFile) }
            } catch (error: Throwable) {
                epubDialogState = EinkEpubDialogState.Error(error.message ?: AppStrings.tr("处理 EPUB 失败"))
            }
        }
    }

    private fun exportDownloadedToPublicDownloads(downloaded: EinkDownloadedEpub) {
        epubJob?.cancel()
        epubJob = lifecycleScope.launch {
            epubDialogState = EinkEpubDialogState.Downloading(1L, 1L, AppStrings.tr("正在导出到 Download/MangaAlpha/…"))
            try {
                val message = EinkEpubExporter.exportToPublicDownloads(this@EinkBookshelfActivity, downloaded)
                epubDialogState = EinkEpubDialogState.Done(message)
            } catch (ce: CancellationException) {
                throw ce
            } catch (error: Throwable) {
                epubDialogState = EinkEpubDialogState.Error(error.message ?: AppStrings.tr("导出 EPUB 失败"))
            }
        }
    }

    internal fun openNativeReader(
        origin: ServerOrigin,
        seriesId: String,
        bookId: String,
        page: Int = 0,
        incognito: Boolean = false,
    ): Boolean {
        val session = ReaderPreferences.Session(origin, isLocalMode)
        if (shelfPrefs.pinnedUserId.isNotBlank() && ReaderPreferences.cachedIdentity(session) == null) {
            ReaderPreferences.noteIdentity(session, shelfPrefs.pinnedUserId, false, false)
        }
        // Evict bookshelf cover LRU before starting NativeReaderActivity to protect 512 MB devices.
        coversReleasedForBackground = true
        coverLoader.evictMemoryForReader()
        val launched = NativeReaderActivity.launch(
            host = this,
            requestCode = REQUEST_NATIVE_READER,
            origin = origin.url,
            local = isLocalMode,
            sessionKey = session.key,
            seriesId = seriesId,
            bookId = bookId,
            page = page,
            incognito = incognito,
            einkMode = true,
            userId = shelfPrefs.pinnedUserId.takeIf { it.isNotBlank() },
        )
        if (!launched) {
            coversReleasedForBackground = false
            coverSessionEpoch++
        }
        return launched
    }

    private suspend inline fun <T> runCatchingCancellable(block: () -> T): Result<T> = try {
        Result.success(block())
    } catch (ce: CancellationException) {
        throw ce
    } catch (error: Throwable) {
        Result.failure(error)
    }

    private data class LayoutConfigSignature(
        val orientation: Int,
        val screenWidthDp: Int,
        val screenHeightDp: Int,
        val smallestScreenWidthDp: Int,
        val densityDpi: Int,
        val screenLayoutSize: Int,
    ) {
        companion object {
            fun from(config: Configuration): LayoutConfigSignature = LayoutConfigSignature(
                orientation = config.orientation,
                screenWidthDp = config.screenWidthDp,
                screenHeightDp = config.screenHeightDp,
                smallestScreenWidthDp = config.smallestScreenWidthDp,
                densityDpi = config.densityDpi,
                screenLayoutSize = config.screenLayout and Configuration.SCREENLAYOUT_SIZE_MASK,
            )
        }
    }

    private fun standardSwitchAction(): (() -> Unit)? =
        if (FlavorEinkHostBridge.SUPPORTS_STANDARD_MODE_SWITCH) {
            { FlavorEinkHostBridge.switchBackToStandardColorMode(this) }
        } else {
            null
        }

    private fun standardSettingsAction(): (() -> Unit)? =
        if (FlavorEinkHostBridge.SUPPORTS_STANDARD_MODE_SWITCH) {
            { FlavorEinkHostBridge.openStandardPhoneSettings(this) }
        } else {
            null
        }

    private fun resolveColdStartOfflineAction(): (() -> Unit)? {
        if (accountTransitionInProgress || stage is EinkAppStage.Shelf || stage is EinkAppStage.OfflineShelf) return null
        val rec = offlineController.findColdStartOfflineScope(
            currentOriginUrl = currentOrigin?.url ?: if (isLocalMode) "" else bootstrapPrefs.remoteUrl(),
            isLocal = isLocalMode,
            pinnedUserId = shelfPrefs.pinnedUserId,
            pinnedUsername = shelfPrefs.pinnedUsername,
        ) ?: return null
        return {
            val returnTo = stage
            offlineController.manager.bindScope(rec.toScopeKey())
            stage = EinkAppStage.OfflineShelf(rec.originUrl, rec.isLocal, rec.userId, rec.username, returnTo)
        }
    }

    private fun openOfflineManifest(
        scopeKey: OfflineScopeKey,
        origin: ServerOrigin?,
        isLocal: Boolean,
        manifest: OfflineBookManifest,
    ) {
        if (manifest.mediaKind == OfflineMediaKind.EPUB_REFLOW) {
            offlineController.openOfflineEpub(this, scopeKey, manifest, lifecycleScope)
            return
        }
        val targetOrigin = origin ?: runCatching { ServerOrigin.parse(ServerHttp.LOOPBACK) }.getOrNull() ?: return
        val session = ReaderPreferences.Session(targetOrigin, isLocal)
        if (scopeKey.userId.isNotBlank() && ReaderPreferences.cachedIdentity(session) == null) {
            ReaderPreferences.noteIdentity(session, scopeKey.userId, false, false)
        }
        // Evict bookshelf cover LRU before starting NativeReaderActivity to protect 512 MB devices.
        coversReleasedForBackground = true
        coverLoader.evictMemoryForReader()
        awaitingReaderResult = true
        val launched = NativeReaderActivity.launchOffline(
            this, REQUEST_NATIVE_READER, targetOrigin.url, isLocal, session.key,
            scopeKey.userId, manifest.seriesId, manifest.bookId, manifest.resumePage, einkMode = true,
        )
        if (!launched) {
            awaitingReaderResult = false
            coversReleasedForBackground = false
            coverSessionEpoch++
        }
    }

    companion object {
        internal const val REQUEST_NATIVE_READER = 4101
        private const val PROGRESS_FLUSH_TIMEOUT_MS = 3500L
    }
}
