// INVARIANT(§6.5, §6.11)

package io.github.xjogger.fakekomga115

import android.Manifest
import android.app.Activity
import android.content.ComponentCallbacks2
import android.content.Intent
import android.content.pm.PackageManager
import android.content.res.Configuration
import android.graphics.Color as AndroidColor
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.view.KeyEvent
import android.view.View
import android.view.WindowManager
import android.widget.FrameLayout
import android.widget.Toast
import androidx.activity.OnBackPressedCallback
import androidx.activity.result.ActivityResultLauncher
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AppCompatActivity
import androidx.compose.animation.core.tween
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.slideInVertically
import androidx.compose.animation.slideOutVertically
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.WindowInsetsSides
import androidx.compose.foundation.layout.displayCutout
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.only
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.systemBars
import androidx.compose.foundation.layout.union
import androidx.compose.foundation.layout.windowInsetsPadding
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.AbsoluteAlignment
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.platform.ComposeView
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.ViewCompositionStrategy
import androidx.compose.ui.unit.dp
import androidx.core.content.ContextCompat
import androidx.core.graphics.ColorUtils
import androidx.core.graphics.Insets
import androidx.core.view.ViewCompat
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.view.WindowInsetsControllerCompat
import io.github.xjogger.fakekomga115.i18n.AppErrorMessages
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.reader.bubble.BubbleBudgetTier
import io.github.xjogger.fakekomga115.reader.bubble.BubbleDetectionCoordinator
import io.github.xjogger.fakekomga115.reader.bubble.BubbleDetectorNative
import io.github.xjogger.fakekomga115.reader.bubble.BubbleTapHit
import io.github.xjogger.fakekomga115.reader.controller.ReaderBookLoader
import io.github.xjogger.fakekomga115.reader.controller.ReaderEpubFallbackController
import io.github.xjogger.fakekomga115.reader.controller.ReaderEpubFallbackHost
import io.github.xjogger.fakekomga115.reader.controller.ReaderMagnifierHost
import io.github.xjogger.fakekomga115.reader.controller.ReaderMagnifierSessionController
import io.github.xjogger.fakekomga115.reader.controller.ReaderPageFavoriteController
import io.github.xjogger.fakekomga115.reader.controller.ReaderPageFavoriteSpreadSheet
import io.github.xjogger.fakekomga115.reader.controller.ReaderProgressConflictController
import io.github.xjogger.fakekomga115.reader.controller.ReaderSettingsAndFilterController
import io.github.xjogger.fakekomga115.reader.controller.ReaderSettingsHost
import io.github.xjogger.fakekomga115.reader.data.EpubUnsupportedCode
import io.github.xjogger.fakekomga115.reader.data.LowBandwidthState
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.data.PrefetchWindowTarget
import io.github.xjogger.fakekomga115.reader.data.ProgressUpdate
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderHttpError
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.data.ReaderPageStore
import io.github.xjogger.fakekomga115.reader.data.ReaderProgress
import io.github.xjogger.fakekomga115.reader.data.RemoteProgressConflictState
import io.github.xjogger.fakekomga115.reader.data.selectSlidingPrefetchPages
import io.github.xjogger.fakekomga115.reader.data.shouldOfferOneShotLowBandwidth
import io.github.xjogger.fakekomga115.reader.model.BubbleDisplayStyle
import io.github.xjogger.fakekomga115.reader.model.BubbleTriggerMode
import io.github.xjogger.fakekomga115.reader.model.EinkDefaultFlashInterval
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadCapabilities
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadConfig
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadRequest
import io.github.xjogger.fakekomga115.reader.model.FlashColor
import io.github.xjogger.fakekomga115.reader.model.MagnifierMode
import io.github.xjogger.fakekomga115.reader.model.NavBarMode
import io.github.xjogger.fakekomga115.reader.model.ReaderBackground
import io.github.xjogger.fakekomga115.reader.model.ReaderBubbleConfig
import io.github.xjogger.fakekomga115.reader.model.ReaderConfigSnapshot
import io.github.xjogger.fakekomga115.reader.model.ReaderMangaFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderWrites
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.model.SeriesReadingDirection
import io.github.xjogger.fakekomga115.reader.model.SpreadCombineMode
import io.github.xjogger.fakekomga115.reader.model.TapAction
import io.github.xjogger.fakekomga115.reader.model.readEinkDarkModePref
import io.github.xjogger.fakekomga115.reader.ui.ChapterNavigator
import io.github.xjogger.fakekomga115.reader.ui.EinkRefreshHelper
import io.github.xjogger.fakekomga115.reader.ui.EinkWaterRipple
import io.github.xjogger.fakekomga115.reader.ui.NaturalBubbleStickerOverlay
import io.github.xjogger.fakekomga115.reader.ui.ReaderBottomBar
import io.github.xjogger.fakekomga115.reader.ui.ReaderBrightnessDimOverlay
import io.github.xjogger.fakekomga115.reader.ui.ReaderBubbleMagnifierOverlay
import io.github.xjogger.fakekomga115.reader.ui.ReaderBubbleOutlinesOverlay
import io.github.xjogger.fakekomga115.reader.ui.ReaderChromeVisibility
import io.github.xjogger.fakekomga115.reader.ui.ReaderColorTab
import io.github.xjogger.fakekomga115.reader.ui.ReaderFlashOverlay
import io.github.xjogger.fakekomga115.reader.ui.ReaderFreeLoupeOverlay
import io.github.xjogger.fakekomga115.reader.ui.ReaderPageAction
import io.github.xjogger.fakekomga115.reader.ui.ReaderPageActionsSheet
import io.github.xjogger.fakekomga115.reader.ui.ReaderPageIndicator
import io.github.xjogger.fakekomga115.reader.ui.ReaderPageJumpOverlay
import io.github.xjogger.fakekomga115.reader.ui.ReaderProgressConflictBanner
import io.github.xjogger.fakekomga115.reader.ui.ReaderQuickSetting
import io.github.xjogger.fakekomga115.reader.ui.ReaderQuickSettingsSheet
import io.github.xjogger.fakekomga115.reader.ui.ReaderRgbaFilterCanvas
import io.github.xjogger.fakekomga115.reader.ui.ReaderSettingControls
import io.github.xjogger.fakekomga115.reader.ui.ReaderSettingsSheet
import io.github.xjogger.fakekomga115.reader.ui.ReaderStatus
import io.github.xjogger.fakekomga115.reader.ui.ReaderStatusOverlay
import io.github.xjogger.fakekomga115.reader.ui.ReaderTapZonesOverlay
import io.github.xjogger.fakekomga115.reader.ui.ReaderTheme
import io.github.xjogger.fakekomga115.reader.ui.ReaderTopBar
import io.github.xjogger.fakekomga115.reader.ui.ReaderUnlockDialog
import io.github.xjogger.fakekomga115.reader.ui.VerticalChapterNavigator
import io.github.xjogger.fakekomga115.reader.ui.applyReaderColorMatrix
import io.github.xjogger.fakekomga115.reader.ui.applyReaderSystemBarAppearance
import io.github.xjogger.fakekomga115.reader.ui.readerComposeColorFilter
import io.github.xjogger.fakekomga115.reader.ui.readerNavigationBarInsets
import io.github.xjogger.fakekomga115.reader.ui.readerStatusBarInsets
import io.github.xjogger.fakekomga115.reader.viewer.ChapterTransitionAppearance
import io.github.xjogger.fakekomga115.reader.viewer.ChapterTransitionInfo
import io.github.xjogger.fakekomga115.reader.viewer.EinkOffloadViewerSpec
import io.github.xjogger.fakekomga115.reader.viewer.LongPressPageTarget
import io.github.xjogger.fakekomga115.reader.viewer.MangaAgslColorEffect
import io.github.xjogger.fakekomga115.reader.viewer.PrecomputedColorLut
import io.github.xjogger.fakekomga115.reader.viewer.ReaderPosition
import io.github.xjogger.fakekomga115.reader.viewer.ReaderViewer
import io.github.xjogger.fakekomga115.reader.viewer.RetainedBitmap
import io.github.xjogger.fakekomga115.reader.viewer.ViewerBubblePageHit
import io.github.xjogger.fakekomga115.reader.viewer.ViewerEvents
import io.github.xjogger.fakekomga115.reader.viewer.ViewerSpec
import io.github.xjogger.fakekomga115.reader.viewer.createReaderViewer
import io.github.xjogger.fakekomga115.reader.viewer.readerKeyDirection
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerHttp
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import org.json.JSONArray
import java.io.IOException
import kotlin.math.max
import kotlin.math.min

internal class NativeReaderActivity : AppCompatActivity(), ViewerEvents {
    private val readerScope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    private lateinit var api: ReaderApi
    private lateinit var store: ReaderPageStore
    private lateinit var bookLoader: ReaderBookLoader
    private lateinit var root: FrameLayout
    private lateinit var viewport: FrameLayout
    private var offlineMode = false
    private var activeOfflineBook = false
    private var progress: ReaderProgress? = null
    private var activeAgslActive by mutableStateOf(false)
    private var activeViewportMatrix by mutableStateOf(false to false)
    private var activeViewportAgslSignature: String? = null
    private var activeColorLut: PrecomputedColorLut? = null
    private var lastSafeInsets: Insets = Insets.NONE
    private var lastGeometryConfig: ReaderGeometryConfigSnapshot? = null
    private var lastViewportPaddingLeft = 0
    private var lastViewportPaddingTop = 0
    private var lastViewportPaddingRight = 0
    private var lastViewportPaddingBottom = 0
    private var seriesId = ""
    private var seriesTitle by mutableStateOf("")
    private var incognito = false
    private var einkMode = false
    private var einkDarkMode by mutableStateOf(false)
    private var appliedEinkSystemBarsHidden: Boolean? = null
    private val pageKeys = mutableSetOf<Int>()
    private var book by mutableStateOf<ReaderBook?>(null)
    private var pages by mutableStateOf(emptyList<ReaderPage>())
    private var page by mutableIntStateOf(1)
    private var pageHalf by mutableStateOf(PageHalf.FULL)
    private var pageFinished = true
    private var ready = false
    private var resumed by mutableStateOf(false)
    private var closing = false
    private var showChrome by mutableStateOf(false)
    private var launchWeb = false
    private var refreshDetail = false
    private var readingDirection by mutableStateOf(SeriesReadingDirection())
    private var bookReadingDirectionHint by mutableStateOf<ReadingMode?>(null)
    private var inferredWebtoon by mutableStateOf(false)
    private var opening: Job? = null
    private var openingBookId: String? = null
    private var openingRequestedPage = 0
    private var openingRequestedHalf = PageHalf.FULL
    private var lowBandwidthState by mutableStateOf<LowBandwidthState?>(null)
    private var savingLowBandwidth by mutableStateOf(false)
    private var sessionLowBandwidth = false
    private var dismissedForBook = false
    private var inspecting: Job? = null
    private var selectedPage: Int? = null
    private val progressConflictController = ReaderProgressConflictController(
        scope = readerScope,
        isIncognito = { incognito },
        isActive = { !closing && !isDestroyed && status == null },
        activeBookId = { book?.id },
        currentPage = { page },
        currentPageFinished = { pageFinished },
        totalPages = { pages.size },
        apiProvider = { api },
        progressProvider = { progress },
    )
    private val pageFavoriteController = ReaderPageFavoriteController(
        readerScope, { api }, { incognito }, { !closing && !isDestroyed && status == null }, ::toast,
    )
    private var inspectedWebtoon = false
    private var neighbors: Job? = null
    private var changingVolume: Job? = null
    private var exportingPage: Job? = null
    private var pendingGallerySave: (() -> Unit)? = null
    private val galleryPermission = registerForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
        val save = pendingGallerySave ?: return@registerForActivityResult
        pendingGallerySave = null
        if (granted) save() else toast(AppStrings.tr("需要存储权限才能保存到相册"))
    }
    private val epubStoragePermission: ActivityResultLauncher<String> =
        registerForActivityResult(ActivityResultContracts.RequestPermission()) { granted: Boolean ->
            epubController.onStoragePermissionResult(granted)
        }
    private var unlockJob: Job? = null
    private var pendingUnlock by mutableStateOf<PendingUnlock?>(null)
    private var unlockError by mutableStateOf<String?>(null)
    private var verifyingUnlock by mutableStateOf(false)
    private var lastPageError: Throwable? = null
    private var previous by mutableStateOf<ReaderBook?>(null)
    private var next by mutableStateOf<ReaderBook?>(null)
    private var previousKnown by mutableStateOf(false)
    private var nextKnown by mutableStateOf(false)
    private var viewer: ReaderViewer? = null
    private var viewerScope: CoroutineScope? = null
    private var viewerSpec by mutableStateOf<ViewerSpec?>(null)
    private var status by mutableStateOf<ReaderStatus?>(null)
    private var detectedBackground: Int? = null
    private var appliedMatrix: Pair<Boolean, Boolean>? = null
    override var transitionAppearance = ChapterTransitionAppearance(AndroidColor.BLACK, invertedColors = false)
        private set
    private var showGuide by mutableStateOf(false)
    private var flashColor by mutableStateOf<Color?>(null)
    private var flashJob: Job? = null
    private var pageTurns = 0
    private var sheet by mutableStateOf<Sheet?>(null)
    private var selectedTab by mutableIntStateOf(0)
    private var pageJumpOpen by mutableStateOf(false)
    private var pageActionsTarget by mutableStateOf<LongPressPageTarget?>(null)

    private val settingsController: ReaderSettingsAndFilterController = ReaderSettingsAndFilterController(
        object : ReaderSettingsHost {
            override val activity: Activity get() = this@NativeReaderActivity
            override val readerScope: CoroutineScope get() = this@NativeReaderActivity.readerScope
            override val api: ReaderApi get() = this@NativeReaderActivity.api
            override val seriesId: String get() = this@NativeReaderActivity.seriesId
            override val isEinkMode: Boolean get() = einkMode
            override val isClosing: Boolean get() = closing
            override val isDestroyed: Boolean get() = this@NativeReaderActivity.isDestroyed
            override val isResumed: Boolean get() = resumed
            override val isReady: Boolean get() = ready
            override val isStatusVisible: Boolean get() = status != null
            override val book: ReaderBook? get() = this@NativeReaderActivity.book
            override val page: Int get() = this@NativeReaderActivity.page
            override val selectedPage: Int? get() = this@NativeReaderActivity.selectedPage
            override val hasPrefetchJob: Boolean get() = ::store.isInitialized && store.hasActivePrefetchWindow
            override val effectiveMode: ReadingMode get() = this@NativeReaderActivity.effectiveMode
            override val readingDirection: SeriesReadingDirection get() = this@NativeReaderActivity.readingDirection
            override val bookReadingDirectionHint: ReadingMode? get() = this@NativeReaderActivity.bookReadingDirectionHint
            override fun onSeriesTitleLoaded(title: String) { seriesTitle = title }
            override fun onReadingDirectionLoaded(direction: SeriesReadingDirection) {
                this@NativeReaderActivity.readingDirection = direction
            }
            override fun onBackgroundSettingChanged() { detectedBackground = null }
            override fun onShowGuideChanged(visible: Boolean) { showGuide = visible }
            override fun onFlashSettingChanged() { stopFlash() }
            override fun onCancelInspecting() {
                inspecting?.cancel()
                inspecting = null
            }
            override fun onConfigRefreshedForMagnifier(updated: ReaderConfigSnapshot) {
                magnifierController.onConfigUpdated(magnifierController.effectiveBubbleConfig(updated.bubbleConfig))
            }
            override fun onApplyBrightness() { applyBrightness() }
            override fun onApplyAppearance() { applyAppearance() }
            override fun onRenderViewer() { renderViewer() }
            override fun onSyncFreeLoupeHost() { magnifierController.syncFreeLoupeHost() }
            override fun onInspectWebtoon() { inspectWebtoon() }
            override fun onPrefetchNext() { prefetchNext() }
            override fun toast(message: String) { this@NativeReaderActivity.toast(message) }
        },
    )

    private val magnifierController: ReaderMagnifierSessionController = ReaderMagnifierSessionController(
        object : ReaderMagnifierHost {
            override val readerScope: CoroutineScope get() = this@NativeReaderActivity.readerScope
            override val store: ReaderPageStore get() = this@NativeReaderActivity.store
            override val rootView: View get() = root
            override val isEinkMode: Boolean get() = einkMode
            override val isClosing: Boolean get() = closing
            override val isDestroyed: Boolean get() = this@NativeReaderActivity.isDestroyed
            override val isSessionCurrent: Boolean get() = offlineMode || api.session.current()
            override val isStatusVisible: Boolean get() = status != null
            override val isHudVisible: Boolean get() = showChrome || colorTabVisible
            override val hasBlockingModal: Boolean get() = this@NativeReaderActivity.hasBlockingModal
            override val config: ReaderConfigSnapshot? get() = settingsController.config
            override val viewer: ReaderViewer? get() = this@NativeReaderActivity.viewer
            override val viewerSpec: ViewerSpec? get() = this@NativeReaderActivity.viewerSpec
            override val book: ReaderBook? get() = this@NativeReaderActivity.book
            override val effectiveMode: ReadingMode get() = this@NativeReaderActivity.effectiveMode
            override val activeColorLut: PrecomputedColorLut? get() = this@NativeReaderActivity.activeColorLut
            override val safeInsets: Insets get() = lastSafeInsets
            override val density: Float
                get() = resources.displayMetrics.density.takeIf { it.isFinite() && it > 0f } ?: 1f
            override val configuration: Configuration get() = resources.configuration
            override val detectedBackground: Int? get() = this@NativeReaderActivity.detectedBackground
            override fun toast(message: String) { this@NativeReaderActivity.toast(message) }
            override fun hasBubbleOverride(): Boolean = settingsController.settings?.hasOverride("bubbleConfig") == true
            override fun isPerSeriesScope(): Boolean = settingsController.perSeries
            override fun updateBubbleConfig(updated: ReaderBubbleConfig, useSeries: Boolean) {
                settingsController.updateBubbleConfig(updated, useSeries)
            }
        },
    )

    private val epubController: ReaderEpubFallbackController = ReaderEpubFallbackController(
        object : ReaderEpubFallbackHost {
            override val activity: Activity get() = this@NativeReaderActivity
            override val readerScope: CoroutineScope get() = this@NativeReaderActivity.readerScope
            override val api: ReaderApi get() = this@NativeReaderActivity.api
            override val isOfflineMode: Boolean get() = offlineMode
            override val isClosing: Boolean get() = closing
            override val openingBookId: String? get() = this@NativeReaderActivity.openingBookId
            override var status: ReaderStatus?
                get() = this@NativeReaderActivity.status
                set(value) { this@NativeReaderActivity.status = value }
            override fun prepareForEpubUnsupported(targetBook: ReaderBook) {
                cancelPageBackground()
                stopFlash()
                neighbors?.cancel()
                sheet = null
                settingsController.clearPreviews()
                magnifierController.dismissFreeLoupe(releaseCache = true)
                magnifierController.dismissBubblePopup(pageChanged = true)
                pageActionsTarget = null
                pageFavoriteController.dismissSpreadChooser()
                pageJumpOpen = false
                if (!offlineMode) progress?.flush()
                book = targetBook
                pages = emptyList()
                previous = null
                next = null
                previousKnown = false
                nextKnown = false
                bookReadingDirectionHint = null
                refreshDetail = true
                viewport.visibility = View.INVISIBLE
            }
            override fun hasOfflineEpub(bookId: String): Boolean = bookLoader.hasOfflineEpub(bookId)
            override suspend fun prepareOfflineEpub(bookId: String) = bookLoader.prepareOfflineEpub(bookId)
            override suspend fun findNextSibling(targetBook: ReaderBook): ReaderBook? =
                bookLoader.findSibling(targetBook, forward = true, activeOfflineBook = offlineMode || activeOfflineBook)
            override fun onApplyAppearance() { applyAppearance() }
            override fun onNextBookResolved(nextVolume: ReaderBook?) {
                next = nextVolume
                nextKnown = true
            }
            override fun openBook(bookId: String, requestedPage: Int) {
                this@NativeReaderActivity.openBook(bookId, requestedPage)
            }
            override fun requestLegacyStoragePermission() {
                epubStoragePermission.launch(Manifest.permission.WRITE_EXTERNAL_STORAGE)
            }
            override fun errorText(error: Throwable): String = this@NativeReaderActivity.errorText(error)
            override fun toast(message: String) { this@NativeReaderActivity.toast(message) }
        },
    )

    private val viewportLayoutOutlineRefreshRunnable = Runnable {
        if (!closing && !isDestroyed) {
            magnifierController.refreshBubbleOutlines()
        }
    }
    private val viewportLayoutChangeListener = View.OnLayoutChangeListener { view, left, top, right, bottom, oldLeft, oldTop, oldRight, oldBottom ->
        val padLeft = view.paddingLeft
        val padTop = view.paddingTop
        val padRight = view.paddingRight
        val padBottom = view.paddingBottom
        val paddingChanged =
            padLeft != lastViewportPaddingLeft ||
                padTop != lastViewportPaddingTop ||
                padRight != lastViewportPaddingRight ||
                padBottom != lastViewportPaddingBottom
        lastViewportPaddingLeft = padLeft
        lastViewportPaddingTop = padTop
        lastViewportPaddingRight = padRight
        lastViewportPaddingBottom = padBottom

        val boundsChanged =
            left != oldLeft || top != oldTop || right != oldRight || bottom != oldBottom
        val hadPreviousLayout = (oldRight - oldLeft) > 0 && (oldBottom - oldTop) > 0
        if (!boundsChanged && !paddingChanged) return@OnLayoutChangeListener
        if (!hadPreviousLayout && !paddingChanged) return@OnLayoutChangeListener

        if (magnifierController.isBubbleOpen) {
            magnifierController.dismissBubblePopup()
        }
        if (magnifierController.freeLoupeState != null) {
            magnifierController.cancelFreeLoupeGestureAndDismiss(releaseCache = false)
        }
        view.removeCallbacks(viewportLayoutOutlineRefreshRunnable)
        view.postOnAnimation(viewportLayoutOutlineRefreshRunnable)
    }

    private enum class Sheet { MODE, ORIENTATION, SETTINGS }
    private data class PendingUnlock(val bookId: String, val retry: () -> Unit)

    // Retained thin getters/delegates keep integration-test reflection contracts intact.
    private val config: ReaderConfigSnapshot?
        get() = settingsController.config

    private val offloadCapabilities: EinkOffloadCapabilities?
        get() = settingsController.offloadCapabilities

    private val fallbackMode: ReadingMode
        get() = readingDirection.resolve(config, inferredWebtoon, includeSeries = false, bookHint = bookReadingDirectionHint)

    private val effectiveMode: ReadingMode
        get() = readingDirection.resolve(config, inferredWebtoon, bookHint = bookReadingDirectionHint)

    private val colorTabVisible: Boolean
        get() = sheet == Sheet.SETTINGS && selectedTab == ReaderColorTab

    private val displayEffects: ReaderConfigSnapshot?
        get() = settingsController.displayEffects(colorTabVisible)

    private val chromeVisible: Boolean
        get() = showChrome && !colorTabVisible && status == null

    private val hasBlockingModal: Boolean
        get() = pendingUnlock != null || sheet != null || pageActionsTarget != null ||
            pageFavoriteController.hasChooserOpen || pageJumpOpen || settingsController.isEinkQuickSheetOpen

    override fun onCreate(savedInstanceState: Bundle?) {
        ServerHttp.init(this)
        AppStrings.init(this)
        super.onCreate(savedInstanceState)
        offlineMode = intent.getBooleanExtra("offlineMode", false)
        val rawOrigin = intent.getStringExtra("origin").orEmpty().trim()
        val local = intent.getBooleanExtra("local", false) ||
            (offlineMode && rawOrigin.equals("local", ignoreCase = true))
        val origin = runCatching {
            if (offlineMode && (local || rawOrigin.isEmpty())) ServerOrigin.parse(ServerHttp.LOOPBACK)
            else ServerOrigin.parse(rawOrigin)
        }.getOrNull()
        seriesId = intent.getStringExtra("seriesId").orEmpty()
        val bookId = savedInstanceState?.getString("bookId") ?: intent.getStringExtra("bookId").orEmpty()
        val session = origin?.let { ReaderPreferences.Session(it, local) }
        val sessionOk = session != null && (offlineMode || (session.key == intent.getStringExtra("sessionKey") && session.current()))
        if (!sessionOk || !validId(seriesId) || !validId(bookId)) {
            super.finish()
            return
        }
        einkMode = BuildConfig.IS_EINK_EDITION || intent.getBooleanExtra("einkMode", false)
        einkDarkMode = if (einkMode) runCatching { readEinkDarkModePref(this) }.getOrDefault(false) else false
        api = ReaderApi(session!!, AppBootstrapPrefs(this).deviceId())
        ReaderPreferences.cachedIdentity(session)?.let { cached ->
            api.seedIdentity(cached.userId, cached.isAdmin, cached.rolesKnown)
        }
        intent.getStringExtra("userId")?.takeIf { it.isNotBlank() }?.let(api::seedUserId)
        intent.getStringExtra("offlineUserId")?.takeIf { it.isNotBlank() }?.let(api::seedUserId)
        savedInstanceState?.getString("userId")?.let(api::seedUserId)
        incognito = intent.getBooleanExtra("incognito", false)
        refreshDetail = savedInstanceState?.getBoolean("refreshDetail", false) ?: false
        bookLoader = ReaderBookLoader(this, api, offlineMode, settingsController) { progress }
        progress = ReaderProgress(this, api, incognito, onLocalRecorded = bookLoader::mirrorProgressToOfflineStore, offlineMode = offlineMode).apply {
            savedInstanceState?.getString("changedProgress")?.let { raw ->
                restoreSaved(parseSavedProgress(raw))
            }
        }
        onBackPressedDispatcher.addCallback(this, object : OnBackPressedCallback(true) {
            override fun handleOnBackPressed() {
                if (magnifierController.isBubbleOpen) {
                    magnifierController.dismissBubblePopup()
                    return
                }
                finish()
            }
        })
        createContent()
        try {
            store = ReaderPageStore(cacheDir, api, offlinePageProvider = bookLoader::resolveOfflinePageFile, offlineMode = offlineMode)
        } catch (_: IOException) {
            showError(AppStrings.tr("无法创建临时图片缓存。"))
            return
        }
        if (einkMode && !offlineMode) {
            settingsController.fetchEinkOffloadCapabilitiesAsync()
        }
        magnifierController.initialize(this)
        val start = savedInstanceState?.getInt("page") ?: intent.getIntExtra("page", 0)
        if (savedInstanceState?.getString("bookId") == bookId) {
            openingBookId = bookId
            sessionLowBandwidth = savedInstanceState.getBoolean("sessionLowBandwidth")
            dismissedForBook = savedInstanceState.getBoolean("dismissedForBook")
            store.lowBandwidth = sessionLowBandwidth
        }
        val startHalf = PageHalf.entries.find { it.name == savedInstanceState?.getString("pageHalf") }
        openBook(bookId, start, startHalf ?: PageHalf.FULL)
    }

    @Suppress("DEPRECATION")
    private fun createContent() {
        WindowCompat.setDecorFitsSystemWindows(window, false)
        window.statusBarColor = AndroidColor.TRANSPARENT
        window.navigationBarColor = AndroidColor.TRANSPARENT
        if (Build.VERSION.SDK_INT >= 29) {
            window.isStatusBarContrastEnforced = false
            window.isNavigationBarContrastEnforced = false
        }
        root = FrameLayout(this)
        viewport = FrameLayout(this)
        lastGeometryConfig = ReaderGeometryConfigSnapshot.from(resources.configuration)
        viewport.addOnLayoutChangeListener(viewportLayoutChangeListener)
        root.addView(viewport, FrameLayout.LayoutParams(-1, -1))
        root.addView(
            ComposeView(this).apply {
                setViewCompositionStrategy(ViewCompositionStrategy.DisposeOnViewTreeLifecycleDestroyed)
                setContent { ReaderTheme(einkMode = einkMode, quickSheetHost = settingsController.einkQuickSheetHost) { ReaderScreenOverlay() } }
            },
            FrameLayout.LayoutParams(-1, -1),
        )
        ViewCompat.setOnApplyWindowInsetsListener(root) { _, insets ->
            val current = config
            val bars = if (current?.fullscreen == true) Insets.NONE else insets.getInsets(WindowInsetsCompat.Type.systemBars())
            val cutout = if (current?.fullscreen == true && current.drawUnderCutout) Insets.NONE
            else insets.getInsets(WindowInsetsCompat.Type.displayCutout())
            val safe = Insets.max(bars, cutout)
            lastSafeInsets = safe
            viewport.setPadding(safe.left, safe.top, safe.right, safe.bottom)
            insets
        }
        setContentView(root)
        applyAppearance()
    }

    @Composable
    private fun ReaderScreenOverlay() {
        val snapshot = config
        val effectConfig = displayEffects
        val systemBars = WindowInsets.systemBars
        val cutout = WindowInsets.displayCutout
        val navigationBars = readerNavigationBarInsets()
        val chromeInsets = if (einkMode) readerStatusBarInsets().union(navigationBars).union(cutout)
        else systemBars.union(cutout)
        val pageInsets = if (snapshot?.fullscreen == true) {
            if (snapshot.drawUnderCutout) WindowInsets(0, 0, 0, 0) else cutout
        } else {
            systemBars.union(cutout)
        }
        val total = pages.size
        val currentBook = book
        val colorTab = colorTabVisible
        val visible = chromeVisible && !pageJumpOpen
        val landscape = LocalConfiguration.current.orientation == Configuration.ORIENTATION_LANDSCAPE
        val nav = snapshot?.navBarMode ?: NavBarMode.BOTTOM
        val verticalNav = when (nav) {
            NavBarMode.BOTTOM -> false
            NavBarMode.VERTICAL_LEFT, NavBarMode.VERTICAL_RIGHT -> true
            NavBarMode.PORTRAIT_VERTICAL -> !landscape
            NavBarMode.LANDSCAPE_VERTICAL -> landscape
        }
        val rightSide = when (nav) {
            NavBarMode.VERTICAL_LEFT -> false
            NavBarMode.VERTICAL_RIGHT -> true
            else -> snapshot?.verticalNavSideRight == true
        }
        val crop = if (effectiveMode.isWebtoonType) snapshot?.cropBordersWebtoon == true
        else snapshot?.cropBordersPager == true
        val activeUnlock = pendingUnlock.takeIf { resumed }
        val guideVisible = showGuide && !hasBlockingModal && status == null
        LaunchedEffect(guideVisible) {
            if (guideVisible) {
                delay(5_000)
                showGuide = false
            }
        }

        val splitEnabled = if (effectiveMode.isWebtoonType) snapshot?.webtoonDualPageSplit == true
        else snapshot?.dualPageSplit == true
        val halfNumber = if (splitEnabled) readerHalfNumber(viewerSpec, pageHalf) else null
        val bubbleUnavailableReason = resolveBubbleUnavailableReason(
            einkMode = einkMode,
            tier = magnifierController.bubbleCoordinator?.budget?.tier,
        )
        val effectiveBubbleCfg = resolveEffectiveBubbleConfig(
            config = snapshot?.bubbleConfig,
            einkMode = einkMode,
            smartBubbleUnavailable = bubbleUnavailableReason != null,
        )
        val freeLoupeActiveForHost = !BuildConfig.IS_EINK_EDITION && !einkMode &&
            effectiveBubbleCfg.isFreeLoupeActive && !showChrome && !colorTab && !hasBlockingModal && status == null
        LaunchedEffect(freeLoupeActiveForHost, viewerSpec, currentBook?.id) {
            magnifierController.syncFreeLoupeHost(freeLoupeActiveForHost)
        }
        val bubblePopupState = magnifierController.bubbleController?.popupState?.collectAsState()?.value
        val outlinesVisible = effectiveBubbleCfg.isSmartBubbleActive && effectiveBubbleCfg.showOutlines &&
            bubblePopupState == null && !showChrome && !colorTab && sheet == null && status == null
        val bubbleImageModifier = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
            activeAgslActive && effectConfig != null
        ) {
            val effectiveFilter = resolveEffectiveMangaFilter(
                effectConfig.mangaFilter,
                einkMode,
                settingsController.compareOriginal,
            )
            val composeEffect = remember(
                effectiveFilter.colorSignature(),
                effectConfig.grayscale,
                effectConfig.invertedColors,
            ) {
                runCatching {
                    MangaAgslColorEffect.createComposeRenderEffect(
                        filter = effectiveFilter,
                        grayscale = effectConfig.grayscale,
                        invertedColors = effectConfig.invertedColors,
                    )
                }.getOrNull()
            }
            if (composeEffect != null) Modifier.graphicsLayer { renderEffect = composeEffect } else Modifier
        } else {
            Modifier
        }
        val bubbleImageColorFilter = remember(activeViewportMatrix) {
            readerComposeColorFilter(
                grayscale = activeViewportMatrix.first,
                inverted = activeViewportMatrix.second,
            )
        }
        val bubbleRgbaOverlay: (@Composable () -> Unit)? = effectConfig?.takeIf { it.colorFilterEnabled }?.let { cfg ->
            { ReaderRgbaFilterCanvas(cfg) }
        }
        val applyMaskedRgbaOnViewportEffect =
            (activeAgslActive || bubbleImageColorFilter != null) && bubbleRgbaOverlay != null
        val bubbleOpenPageMenu: (() -> Unit)? = if (
            bubblePopupState?.triggerMode == BubbleTriggerMode.LONG_PRESS_BUBBLE &&
            magnifierController.lastLongPressTargetForBubble != null
        ) {
            {
                val target = magnifierController.lastLongPressTargetForBubble
                magnifierController.dismissBubblePopup()
                if (target != null && !closing && status == null && pendingUnlock == null && sheet == null &&
                    exportingPage?.isActive != true && pendingGallerySave == null && (offlineMode || api.session.current())
                ) {
                    pageActionsTarget = target
                }
            }
        } else {
            null
        }
        Box(Modifier.fillMaxSize()) {
            // 1. Background page RGBA overlay (strictly beneath bubble magnifier card).
            effectConfig?.let { ReaderRgbaFilterCanvas(it) }
            // 2. Optional non-interactive bubble outlines hint.
            if (outlinesVisible && magnifierController.bubbleOutlinesDp.isNotEmpty()) {
                ReaderBubbleOutlinesOverlay(magnifierController.bubbleOutlinesDp)
            }
            // 3. Speech-bubble magnifier: default in-place die-cut sticker or classic floating card.
            if (bubblePopupState?.displayStyle == BubbleDisplayStyle.CLASSIC_CARD) {
                ReaderBubbleMagnifierOverlay(
                    state = bubblePopupState,
                    onDismiss = { magnifierController.dismissBubblePopup() },
                    onStepPrevious = { magnifierController.stepBubbleAndAlign(-1) },
                    onStepNext = { magnifierController.stepBubbleAndAlign(1) },
                    onToggleZoom = { magnifierController.bubbleController?.toggleZoomMode() },
                    onBackdropTap = { magnifierController.dismissBubblePopup() },
                    imageModifier = bubbleImageModifier,
                    imageColorFilter = bubbleImageColorFilter,
                    rgbaOverlay = bubbleRgbaOverlay,
                    onOpenPageMenu = bubbleOpenPageMenu,
                )
            } else {
                NaturalBubbleStickerOverlay(
                    state = bubblePopupState,
                    onDismiss = { magnifierController.dismissBubblePopup() },
                    onToggleZoom = { magnifierController.bubbleController?.toggleZoomMode() },
                    onBackdropTap = { magnifierController.dismissBubblePopup() },
                    agslImageModifier = bubbleImageModifier,
                    imageColorFilter = bubbleImageColorFilter,
                    rgbaOverlay = bubbleRgbaOverlay,
                    applyMaskedRgbaOnAgsl = applyMaskedRgbaOnViewportEffect,
                    onBackdropLongPress = if (effectiveBubbleCfg.isSmartBubbleActive &&
                        effectiveBubbleCfg.triggerMode == BubbleTriggerMode.LONG_PRESS_BUBBLE
                    ) {
                        { offset -> magnifierController.handleBubbleBackdropLongPress(offset.x, offset.y) }
                    } else {
                        null
                    },
                )
            }
            if (!BuildConfig.IS_EINK_EDITION && !einkMode && magnifierController.freeLoupeState != null) {
                ReaderFreeLoupeOverlay(
                    state = magnifierController.freeLoupeState,
                    imageModifier = bubbleImageModifier,
                    imageColorFilter = bubbleImageColorFilter,
                    rgbaOverlay = bubbleRgbaOverlay,
                )
            }
            // 4. Negative custom-brightness dim overlay ABOVE bubble popup card for eye protection.
            effectConfig?.let { ReaderBrightnessDimOverlay(it) }
            if (!showChrome && !colorTab && status == null && snapshot?.showPageNumber == true && total > 0) {
                val safeBottom = if (snapshot.fullscreen && !einkMode) Modifier else Modifier.windowInsetsPadding(
                    navigationBars.union(cutout).only(WindowInsetsSides.Bottom),
                )
                ReaderPageIndicator(
                    page, total, Modifier.align(Alignment.BottomCenter).then(safeBottom).padding(bottom = 10.dp),
                    halfNumber = halfNumber,
                )
            }
            val favoriteBook = currentBook.takeIf { !incognito && total > 0 }
            ReaderTopBar(
                visible, seriesTitle, currentBook?.let { it.title.ifBlank { it.numberLabel } }.orEmpty(),
                incognito, ::finish, if (currentBook != null && !incognito && !einkMode) ::switchToWeb else null,
                Modifier.align(Alignment.TopCenter),
                onPageActions = if (!BuildConfig.IS_EINK_EDITION && !einkMode && currentBook != null && total > 0) {
                    ::openCurrentPageActions
                } else {
                    null
                },
                pageFavoriteActive = favoriteBook != null && pageFavoriteController.isAnyFavorited(visibleFavoritePages()),
                onTogglePageFavorite = favoriteBook?.let { target ->
                    { pageFavoriteController.onStarClick(target.id, visibleFavoritePages()) }
                },
            )
            val conflictBanner = progressConflictController.state as? RemoteProgressConflictState.ConflictBanner
            if (conflictBanner != null && status == null && activeUnlock == null && sheet == null && !pageJumpOpen &&
                pageActionsTarget == null && !pageFavoriteController.hasChooserOpen && !settingsController.isEinkQuickSheetOpen && !incognito
            ) {
                ReaderProgressConflictBanner(
                    state = conflictBanner,
                    onJump = { book?.let { current -> progressConflictController.acceptConflict(current, ::seek) } },
                    onDismiss = { book?.let(progressConflictController::dismissConflict) },
                    modifier = Modifier.align(Alignment.TopCenter)
                        .windowInsetsPadding(chromeInsets.only(WindowInsetsSides.Top + WindowInsetsSides.Horizontal))
                        .padding(top = if (visible) 68.dp else 12.dp),
                )
            }
            ReaderChromeVisibility(
                visible = visible && total > 0,
                modifier = Modifier.align(Alignment.BottomCenter),
                enter = slideInVertically(tween(200)) { it } + fadeIn(tween(200)),
                exit = slideOutVertically(tween(200)) { it } + fadeOut(tween(200)),
            ) {
                Column(horizontalAlignment = Alignment.CenterHorizontally) {
                    if (!verticalNav && total > 0) {
                        key(currentBook?.id) {
                            ChapterNavigator(
                                page, total, effectiveMode == ReadingMode.RIGHT_TO_LEFT,
                                !previousKnown || previous != null, !nextKnown || next != null,
                                ::seek, ::transition,
                                Modifier.windowInsetsPadding(
                                    chromeInsets.only(WindowInsetsSides.Horizontal),
                                ).padding(bottom = 8.dp),
                                onJump = { pageJumpOpen = true },
                                halfNumber = halfNumber,
                            )
                        }
                    }
                    val quickSheetActions = if (einkMode) {
                        val dbl = viewerSpec?.doublePages == true
                        remember(settingsController.settingsRevision, effectiveMode, dbl, crop) {
                            settingsController.buildEinkQuickSheetActions(
                                dbl, ::refreshAfterPageTurn, { sheet = Sheet.MODE }, { sheet = Sheet.ORIENTATION },
                                { selectedTab = ReaderColorTab; sheet = Sheet.SETTINGS; settingsController.clearPreviews(); applyAppearance() },
                                { selectedTab = 0; sheet = Sheet.SETTINGS },
                            )
                        }
                    } else null
                    ReaderBottomBar(
                        crop, { sheet = Sheet.MODE }, { sheet = Sheet.ORIENTATION }, settingsController::toggleCrop,
                        { selectedTab = 0; sheet = Sheet.SETTINGS },
                        bubbleEnabled = effectiveBubbleCfg.isSmartBubbleActive,
                        onToggleBubble = if (einkMode && bubbleUnavailableReason != null) null else magnifierController::toggleBubbleMagnifier,
                        magnifierMode = if (einkMode) null else effectiveBubbleCfg.magnifierMode,
                        quickSheetActions = quickSheetActions,
                    )
                }
            }
            if (verticalNav && snapshot != null) {
                ReaderChromeVisibility(
                    visible = visible && total > 0,
                    modifier = Modifier.align(if (rightSide) AbsoluteAlignment.CenterRight else AbsoluteAlignment.CenterLeft)
                        .windowInsetsPadding(chromeInsets)
                        .padding(top = if (incognito) 84.dp else 60.dp, bottom = 56.dp),
                    enter = fadeIn(tween(200)),
                    exit = fadeOut(tween(200)),
                ) {
                    if (total > 0) {
                        key(currentBook?.id) {
                            VerticalChapterNavigator(
                                page, total, !previousKnown || previous != null, !nextKnown || next != null,
                                ::seek, ::transition,
                                Modifier.fillMaxHeight(snapshot.verticalNavHeightPercent.coerceIn(65, 100) / 100f)
                                    .padding(horizontal = 8.dp, vertical = 4.dp),
                                onJump = { pageJumpOpen = true },
                                halfNumber = halfNumber,
                            )
                        }
                    }
                }
            }

            if (snapshot != null) {
                val webtoon = effectiveMode.isWebtoonType
                ReaderTapZonesOverlay(
                    guideVisible,
                    if (webtoon) snapshot.webtoonTapLayout else snapshot.pagerTapLayout,
                    if (webtoon) snapshot.webtoonTapInvert else snapshot.pagerTapInvert,
                    { showGuide = false },
                    Modifier.windowInsetsPadding(pageInsets),
                    rtl = effectiveMode == ReadingMode.RIGHT_TO_LEFT,
                )
            }
            status?.takeIf { !it.loading || it.progress != null }?.let {
                val promptBookId = if (it.offerLowBandwidth) openingBookId else null
                ReaderStatusOverlay(
                    it, ::finish, Modifier.align(Alignment.Center),
                    onEnableLowBandwidth = promptBookId?.let { id -> { enableLowBandwidth(id, null) } },
                    onIgnoreLowBandwidth = promptBookId?.let { id -> { dismissLowBandwidth(id) } },
                    onSkipNextVolume = if (it.epubUnsupported != null && epubController.epubNextBook != null) {
                        epubController::skipUnsupportedEpubToNext
                    } else {
                        null
                    },
                    onDownloadOrOpenEpub = if (it.epubUnsupported?.canDownload == true) {
                        epubController::downloadOrOpenUnsupportedEpub
                    } else {
                        null
                    },
                )
            }
            ReaderFlashOverlay(flashColor)

            ReaderMenus(snapshot, activeUnlock)
            if (pageJumpOpen && total > 0) {
                ReaderPageJumpOverlay(page, total, { pageJumpOpen = false }, ::seek)
            }
        }
    }

    @Composable
    private fun ReaderMenus(snapshot: ReaderConfigSnapshot?, activeUnlock: PendingUnlock?) {
        val edited = settingsController.settingsConfig
        val preferences = settingsController.settings
        if (snapshot != null && edited != null && preferences != null && sheet != null) {
            val controls = remember(preferences, settingsController.perSeries, settingsController.settingsRevision) {
                ReaderSettingControls(
                    settingsController.perSeries,
                    settingsController::changeSettingsScope,
                    preferences::hasOverride,
                    preferences.hasAnySeriesOverride(),
                    settingsController::clearSettingOverride,
                    settingsController::clearAllSettingOverrides,
                    ::changeSetting,
                    settingsController::previewSetting,
                )
            }
            when (sheet) {
                Sheet.MODE, Sheet.ORIENTATION -> ReaderQuickSettingsSheet(
                    if (sheet == Sheet.MODE) ReaderQuickSetting.MODE else ReaderQuickSetting.ORIENTATION,
                    edited, effectiveMode, snapshot.orientation, fallbackMode, controls, ::dismissSheet,
                )
                Sheet.SETTINGS -> ReaderSettingsSheet(
                    edited, effectiveMode, fallbackMode, controls, selectedTab, { tab ->
                        selectedTab = tab
                        settingsController.clearPreviews()
                        applyAppearance()
                    }, ::dismissSheet,
                    showLowBandwidth = !api.session.local || lowBandwidthState != null,
                    lowBandwidthState = lowBandwidthState,
                    savingLowBandwidth = savingLowBandwidth,
                    onLowBandwidthChange = ::changeLowBandwidth,
                    onMarkEinkProbeBaseline = if (einkMode) settingsController::markEinkProbeBaseline else null,
                    onReportEinkProbe = if (einkMode) settingsController::reportEinkProbe else null,
                    einkProbeBaselineMarked = settingsController.einkProbeBaselineMarked,
                    einkProbeBusy = settingsController.einkProbeBusy,
                    onMangaFilterChange = settingsController::updateMangaFilter,
                    onMangaFilterPreview = settingsController::previewMangaFilter,
                    onSaveGlobalMangaFilter = settingsController::saveGlobalMangaFilter,
                    onClearSeriesMangaFilter = settingsController::clearSeriesMangaFilter,
                    onImportWebSeriesFilter = if (!einkMode) settingsController::importWebSeriesFilter else null,
                    onCompareOriginalChange = settingsController::updateCompareOriginal,
                    onBubbleConfigChange = { updated ->
                        settingsController.updateBubbleConfig(updated, settingsController.perSeries)
                    },
                    onClearSeriesBubbleConfig = settingsController::clearSeriesBubbleConfig,
                    hasBubbleOverride = preferences.hasOverride("bubbleConfig"),
                    bubbleUnavailableReason = magnifierController.unavailableReason(),
                    einkOffloadCapabilities = if (einkMode) offloadCapabilities else null,
                    onEinkOffloadChange = if (einkMode) { updated ->
                        updateEinkOffload(updated, settingsController.perSeries)
                    } else {
                        null
                    },
                    onClearSeriesEinkOffload = if (einkMode) settingsController::clearSeriesEinkOffload else null,
                    hasEinkOffloadOverride = einkMode && preferences.hasSeriesEinkOffloadOverride(),
                )
                null -> Unit
            }
        }
        pageActionsTarget?.let { target ->
            ReaderPageActionsSheet(
                target, api.isAdmin && !incognito, { pageActionsTarget = null },
                { action, selected -> performPageAction(target, selected, action) },
            )
        }
        ReaderPageFavoriteSpreadSheet(pageFavoriteController)
        if (activeUnlock != null) {
            key(activeUnlock) {
                ReaderUnlockDialog(unlockError, verifyingUnlock, ::unlock, ::dismissUnlock)
            }
        }
    }

    private fun openBook(id: String, requestedPage: Int, requestedHalf: PageHalf = PageHalf.FULL) {
        if (closing) return
        val departingBook = book
        val departingCompleted = !incognito && !launchWeb && pageFinished && pages.isNotEmpty() && page >= pages.size
        dismissUnlock()
        dismissSheet()
        magnifierController.dismissFreeLoupe(releaseCache = true)
        magnifierController.dismissBubblePopup(pageChanged = true)
        magnifierController.clearDetectorCache()
        pageActionsTarget = null
        pageJumpOpen = false
        opening?.cancel()
        progressConflictController.reset()
        pageFavoriteController.reset()
        epubController.reset()
        removeViewer()
        if (departingBook != null && departingBook.id != id && departingCompleted) {
            readerScope.launch(Dispatchers.IO) { bookLoader.handleVolumeClosed(departingBook.id, true) }
        }
        if (openingBookId != id) {
            openingBookId = id
            sessionLowBandwidth = false
            dismissedForBook = false
            store.lowBandwidth = lowBandwidthState?.effective == true
        }
        openingRequestedPage = requestedPage
        openingRequestedHalf = requestedHalf
        neighbors?.cancel()
        stopFlash()
        viewport.visibility = View.INVISIBLE
        status = ReaderStatus(AppStrings.tr("正在打开漫画…"), loading = true)
        applyAppearance()
        val retry = { openBook(id, requestedPage, requestedHalf) }
        opening = readerScope.launch {
            var fetchedBook: ReaderBook? = null
            try {
                val loaded = bookLoader.loadBook(
                    bookId = id,
                    seriesId = seriesId,
                    store = store,
                    sessionLowBandwidth = sessionLowBandwidth,
                    lowBandwidthState = lowBandwidthState,
                    onLowBandwidthState = { updated ->
                        lowBandwidthState = updated
                        if (store.lowBandwidth) status = status?.copy(offerLowBandwidth = false)
                    },
                    onFetchedBook = { fetchedBook = it },
                    onStatusPoll = { result, elapsed ->
                        status = bookLoader.applyLoadingPollStatus(status, result, elapsed, ::offerLowBandwidth)
                    },
                )
                val loadedBook = loaded.book
                val pagesResponse = loaded.pagesResponse
                val loadedPages = pagesResponse.pages
                if (loadedPages.isEmpty()) {
                    showError(AppStrings.tr("此卷没有可阅读的页面。"), retry)
                    return@launch
                }
                if (loadedBook.epubLayout == "unknown") {
                    refreshDetail = true
                }
                val firstVolume = book == null
                if (!offlineMode) progress?.flush()
                activeOfflineBook = loaded.fromOffline
                book = loadedBook
                pages = loadedPages
                bookReadingDirectionHint = pagesResponse.readingDirectionHint ?: loadedBook.readingDirectionHint
                pageHalf = requestedHalf
                pageFinished = requestedHalf == PageHalf.FULL
                page = progressConflictController.prepareForOpen(loadedBook, requestedPage, pageFinished, loadedPages.size)
                if (firstVolume && !incognito && !offlineMode && settingsController.settings?.webDefault() == true) {
                    switchToWeb()
                    return@launch
                }
                previous = null
                next = null
                previousKnown = false
                nextKnown = false
                inferredWebtoon = false
                inspectedWebtoon = false
                detectedBackground = null
                status = null
                viewport.visibility = View.VISIBLE
                renderViewer()
                if (!offlineMode) {
                    progressConflictController.probeOnce(loadedBook, loadedPages.size)
                    pageFavoriteController.loadForBook(loadedBook.id)
                }
                loadNeighbors(loadedBook)
                applyAppearance()
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (error: ReaderHttpError) {
                val epubInfo = error.epubUnsupported
                if (epubInfo != null) {
                    val targetBook = fetchedBook ?: ReaderBook(id, seriesId, "", "", 1)
                    epubController.showEpubUnsupported(targetBook, epubInfo)
                } else if (error.archiveLocked) {
                    val retryUnlock = { requestUnlock(id, error.code == "ARCHIVE_PASSWORD_INVALID", retry) }
                    showError(AppStrings.tr("此卷需要解压密码。"), retryUnlock)
                    retryUnlock()
                } else {
                    showError(errorText(error), if (error.status in SESSION_ERRORS) null else retry)
                }
            } catch (_: Exception) {
                showError(AppStrings.tr("无法打开此卷，请检查连接后重试。"), retry)
            }
        }
    }

    override fun offerLowBandwidth(bytesHint: Long, elapsedMs: Long): Boolean =
        shouldOfferOneShotLowBandwidth(bytesHint, elapsedMs, store.lowBandwidth, dismissedForBook, api.session.local)

    override fun enableLowBandwidth(bookId: String, pageNumber: Int?) {
        if (closing || openingBookId != bookId || dismissedForBook || store.lowBandwidth || api.session.local) return
        sessionLowBandwidth = true
        store.lowBandwidth = true
        status = status?.copy(offerLowBandwidth = false)
        if (pageNumber != null) refreshPageRequests(pageNumber)
    }

    override fun dismissLowBandwidth(bookId: String) {
        if (openingBookId != bookId) return
        dismissedForBook = true
        status = status?.copy(offerLowBandwidth = false)
    }

    private fun changeLowBandwidth(enabled: Boolean) {
        val state = lowBandwidthState ?: return
        if (savingLowBandwidth || state.policy == "force_on" || closing) return
        savingLowBandwidth = true
        readerScope.launch {
            try {
                val updated = api.updateLowBandwidthMode(enabled) ?: throw IOException("Missing bandwidth preference")
                lowBandwidthState = updated
                sessionLowBandwidth = false
                store.lowBandwidth = updated.effective
                refreshPageRequests(selectedPage ?: page)
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (_: Exception) {
                toast(AppStrings.tr("无法保存省流设置，请重试。"))
            } finally {
                savingLowBandwidth = false
            }
        }
    }

    private fun refreshPageRequests(startPage: Int) {
        // Closing the viewer cancels its stalled downloads, decodes, and prefetch.
        val startHalf = if (viewerSpec?.dualPageSplit == true) {
            viewer?.position?.takeIf { it.page == startPage }?.half
                ?: if (page == startPage) pageHalf else PageHalf.FULL
        } else {
            PageHalf.FULL
        }
        removeViewer()
        pages = pages.map { ReaderPage(it.number, it.initialSize, it.sizeBytes) }
        page = startPage
        pageHalf = startHalf
        renderViewer()
    }

    private fun inspectWebtoon() {
        val current = book ?: return
        if (!resumed || !ready || selectedPage != page || inspectedWebtoon ||
            !readingDirection.detectWebtoon(config, bookReadingDirectionHint) || inspecting?.isActive == true
        ) return
        if (settingsController.isOffloadCapabilitiesPending) return
        val activeViewer = viewer
        val offloadRequestForPage: ((ReaderPage) -> EinkOffloadRequest?)? =
            if (einkMode && viewerSpec?.einkOffload != null) {
                { target -> activeViewer?.offloadRequestsForPrefetch(target)?.firstOrNull() }
            } else {
                null
            }
        inspecting = readerScope.launch {
            val webtoon = store.detectWebtoon(current, pages, offloadRequestForPage = offloadRequestForPage)
            if (book == current && readingDirection.detectWebtoon(config, bookReadingDirectionHint)) {
                inspectedWebtoon = true
                if (webtoon) {
                    inferredWebtoon = true
                    renderViewer()
                }
            }
        }
    }

    private fun loadNeighbors(current: ReaderBook) {
        neighbors?.cancel()
        neighbors = readerScope.launch {
            coroutineScope {
                for (forward in listOf(false, true)) launch {
                    try {
                        val sibling = bookLoader.findSibling(current, forward, activeOfflineBook)
                        if (book == current) setNeighbor(forward, sibling)
                    } catch (cancel: CancellationException) {
                        throw cancel
                    } catch (_: Exception) {
                        // An explicit transition retries a failed lookup.
                    }
                }
            }
        }
    }

    private fun setNeighbor(forward: Boolean, sibling: ReaderBook?) {
        if (forward) {
            next = sibling
            nextKnown = true
        } else {
            previous = sibling
            previousKnown = true
        }
        viewer?.refreshTransitions()
    }

    override fun transitionInfo(forward: Boolean): ChapterTransitionInfo {
        val adjacentTitle = if (forward) {
            if (nextKnown) next?.title else AppStrings.tr("下一卷")
        } else {
            if (previousKnown) previous?.title else AppStrings.tr("上一卷")
        }
        return ChapterTransitionInfo(book?.title.orEmpty(), adjacentTitle, forward)
    }

    override fun transition(forward: Boolean) {
        val current = book ?: return
        if (closing || opening?.isActive == true || changingVolume?.isActive == true || status != null) return
        cancelPageBackground()
        changingVolume = readerScope.launch {
            try {
                val known = if (forward) nextKnown else previousKnown
                val sibling = if (known) (if (forward) next else previous)
                else bookLoader.findSibling(current, forward, activeOfflineBook)
                setNeighbor(forward, sibling)
                if (sibling == null) {
                    toast(if (forward) AppStrings.tr("已到最后一卷") else AppStrings.tr("已到第一卷"))
                    return@launch
                }
                openBook(sibling.id, if (forward) 1 else Int.MAX_VALUE)
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (error: Exception) {
                showError(errorText(error)) {
                    status = null
                    viewport.visibility = View.VISIBLE
                    applyAppearance()
                    transition(forward)
                }
            }
        }
    }

    private fun renderViewer(force: Boolean = false, layout: Configuration = resources.configuration) {
        val current = book ?: return
        val snapshot = config ?: return
        if (status != null || closing) return
        val mode = effectiveMode
        val webtoon = mode.isWebtoonType
        val wideScreen = layout.orientation == Configuration.ORIENTATION_LANDSCAPE || layout.smallestScreenWidthDp >= 600
        val split = if (webtoon) snapshot.webtoonDualPageSplit else snapshot.dualPageSplit
        val doublePages = (mode == ReadingMode.LEFT_TO_RIGHT || mode == ReadingMode.RIGHT_TO_LEFT) && !split &&
            (snapshot.spreadCombine == SpreadCombineMode.ALWAYS || snapshot.spreadCombine == SpreadCombineMode.AUTO && wideScreen)
        val effects = displayEffects ?: snapshot
        val effectiveFilter = resolveEffectiveMangaFilter(
            effects.mangaFilter,
            einkMode,
            settingsController.compareOriginal,
        )
        val activeSpatial = effectiveFilter.spatialSpec()
        val activeOffload = EinkOffloadViewerSpec.fromReaderConfig(
            einkMode = einkMode,
            config = effects,
            capabilities = if (activeOfflineBook || offlineMode) null else offloadCapabilities,
            compareOriginal = settingsController.compareOriginal,
        )
        val spec = ViewerSpec(
            effectiveMode = mode,
            downsampleFilter = snapshot.downsampleFilter,
            spatialFilter = activeSpatial,
            colorLut = activeColorLut,
            scaleType = snapshot.scaleType,
            zoomStart = snapshot.zoomStart,
            landscapeZoom = snapshot.landscapeZoom,
            navigateToPan = snapshot.navigateToPan,
            cropBorders = if (webtoon) snapshot.cropBordersWebtoon else snapshot.cropBordersPager,
            dualPageSplit = split,
            dualPageInvert = if (webtoon) snapshot.webtoonDualPageInvert else snapshot.dualPageInvert,
            dualPageRotateToFit = !split && (if (webtoon) snapshot.webtoonDualPageRotate else snapshot.dualPageRotateToFit),
            dualPageRotateToFitInvert = if (webtoon) snapshot.webtoonDualPageRotateInvert else snapshot.dualPageRotateToFitInvert,
            doublePages = doublePages,
            shiftDoublePages = snapshot.shiftDoublePages,
            webtoonSidePadding = snapshot.webtoonSidePadding,
            webtoonDoubleTapZoom = snapshot.webtoonDoubleTapZoom,
            webtoonDisableZoomOut = snapshot.webtoonDisableZoomOut,
            pageTransitions = snapshot.pageTransitions,
            waterRippleMode = snapshot.waterRippleMode,
            einkMode = einkMode,
            alwaysShowChapterTransition = snapshot.alwaysShowChapterTransition,
            autoBackground = !einkMode && snapshot.background == ReaderBackground.AUTO,
            einkOffload = activeOffload,
        )
        val previousSpec = viewerSpec
        val sameStructuralSpec = previousSpec != null && previousSpec.copy(
            downsampleFilter = spec.downsampleFilter,
            spatialFilter = spec.spatialFilter,
            colorLut = spec.colorLut,
            einkOffload = spec.einkOffload,
        ) == spec
        if (!force && sameStructuralSpec) {
            val spatialChanged = previousSpec.effectiveSpatialFilter() != spec.effectiveSpatialFilter()
            val colorChanged = previousSpec.colorLut?.signature != spec.colorLut?.signature
            val offloadChanged = previousSpec.einkOffload != spec.einkOffload
            if (spatialChanged || colorChanged) {
                viewer?.updateFilterPipeline(spec.effectiveSpatialFilter(), spec.colorLut)
            }
            if (offloadChanged) {
                inspecting?.cancel()
                inspecting = null
                viewer?.updateEinkOffload(spec.einkOffload)
            }
            viewerSpec = spec
            if (offloadChanged && resumed && ready && selectedPage == page) {
                inspectWebtoon()
                prefetchNext()
            }
            return
        }
        if (force || previousSpec != spec) {
            val start = viewer?.position ?: ReaderPosition(page, pageHalf)
            val startHalf = if (spec.dualPageSplit) start.half else PageHalf.FULL
            if (!spec.dualPageSplit) pageHalf = PageHalf.FULL
            removeViewer()
            viewerSpec = spec
            val scope = CoroutineScope(SupervisorJob(readerScope.coroutineContext[Job]) + Dispatchers.Main.immediate)
            viewerScope = scope
            val created = createReaderViewer(this, scope, store, current, pages, spec, this, start.page, startHalf)
            if (status == null) {
                viewer = created
                viewport.addView(created.view, FrameLayout.LayoutParams(-1, -1))
                magnifierController.syncFreeLoupeHost()
            } else {
                scope.cancel()
                created.recycle()
            }
        }
    }

    private fun removeViewer() {
        magnifierController.dismissFreeLoupe(releaseCache = true)
        magnifierController.dismissBubblePopup(pageChanged = true)
        cancelPageBackground()
        selectedPage = null
        viewerScope?.cancel()
        viewerScope = null
        viewer?.recycle()
        viewer = null
        viewerSpec = null
        lastPageError = null
        ready = false
        viewport.removeAllViews()
    }

    override fun selected(page: Int?) {
        if (selectedPage == page) return
        selectedPage = page
        inspecting?.cancel()
        inspecting = null
    }

    private fun cancelPageBackground() {
        if (::store.isInitialized) store.cancelPrefetchWindow()
        inspecting?.cancel()
        inspecting = null
    }

    override fun viewed(page: Int, pageFinished: Boolean, half: PageHalf) {
        val current = book ?: return
        if (closing || status != null || page !in 1..pages.size) return
        selected(page)
        if (ready && this.page == page && this.pageFinished == pageFinished && pageHalf == half) {
            if (resumed && !store.hasActivePrefetchWindow) {
                inspectWebtoon()
                prefetchNext()
            }
            return
        }
        val shouldPrefetch = !ready || this.page != page || !store.hasActivePrefetchWindow
        val turned = ready && this.page != page
        this.page = page
        pageHalf = half
        this.pageFinished = pageFinished
        ready = true
        if (turned) {
            progressConflictController.onUserTurnedPage()
            pageFavoriteController.dismissSpreadChooser()
            magnifierController.dismissFreeLoupe(releaseCache = true)
            magnifierController.dismissBubblePopup(pageChanged = true)
        }
        magnifierController.refreshBubbleOutlines()
        if (resumed) {
            val instantPager = !effectiveMode.isWebtoonType &&
                viewerSpec?.instantPageTurns(EinkWaterRipple.process.isSupported) == true
            if (turned && !einkMode && !instantPager && shouldRefreshOnPageTurn()) refreshAfterPageTurn()
            if (!progressConflictController.shouldDeferInitialOverwrite(current, page, pages.size, turned)) {
                progress?.viewed(current, page, pages.size, pageFinished)
            }
            if (shouldPrefetch) {
                inspectWebtoon()
                prefetchNext()
            }
        }
    }

    private fun prefetchNext() {
        val current = book ?: return
        val activeViewer = viewer
        if (settingsController.isOffloadCapabilitiesPending) {
            store.cancelPrefetchWindow(current.id)
            return
        }
        val skipPages = activeViewer?.adjacentPreloadedPages.orEmpty() + page
        val upcoming = selectSlidingPrefetchPages(pages, page, skipPages)
        val activeWindow = buildSet {
            add(page)
            addAll(skipPages)
            for (entry in upcoming) add(entry.number)
        }
        val targets = upcoming.map { entry ->
            val offloadReqs = if (einkMode) {
                activeViewer?.offloadRequestsForPrefetch(entry).orEmpty()
            } else {
                emptyList()
            }
            PrefetchWindowTarget(entry, offloadReqs)
        }
        store.updatePrefetchWindow(current, targets, activeWindowPages = activeWindow)
    }

    private fun seek(target: Int) {
        if (!closing && status == null && target in 1..pages.size) {
            magnifierController.dismissFreeLoupe(releaseCache = true)
            magnifierController.dismissBubblePopup(pageChanged = true)
            inspecting?.cancel()
            inspecting = null
            viewer?.seek(target)
        }
    }

    override fun tap(x: Float, y: Float) {
        val snapshot = config ?: return
        val current = viewer ?: return
        if (closing || status != null || pendingUnlock != null) return
        val handled = magnifierController.handleSingleTap(snapshot, current, x, y) {
            dispatchNormalTap(snapshot, current, x, y)
        }
        if (!handled) {
            dispatchNormalTap(snapshot, current, x, y)
        }
    }

    private fun dispatchNormalTap(snapshot: ReaderConfigSnapshot, current: ReaderViewer, x: Float, y: Float) {
        if (closing || status != null || pendingUnlock != null || viewer !== current) return
        val webtoon = effectiveMode.isWebtoonType
        val layout = if (webtoon) snapshot.webtoonTapLayout else snapshot.pagerTapLayout
        val invert = if (webtoon) snapshot.webtoonTapInvert else snapshot.pagerTapInvert
        when (layout.action(x, y, invert, rtl = effectiveMode == ReadingMode.RIGHT_TO_LEFT)) {
            TapAction.MENU -> toggleControls()
            TapAction.PREVIOUS -> current.move(false)
            TapAction.NEXT -> current.move(true)
            TapAction.LEFT -> current.moveSide(false)
            TapAction.RIGHT -> current.moveSide(true)
        }
    }

    override fun toggleControls() {
        if (closing || status != null) return
        showChrome = !showChrome
        if (showChrome) {
            magnifierController.dismissFreeLoupe(releaseCache = false)
            magnifierController.dismissBubblePopup()
        }
        magnifierController.syncFreeLoupeHost()
        applyAppearance()
    }

    private fun visibleFavoritePages(): List<Int> {
        val currentPage = page
        return viewer?.takeIf { viewerSpec != null }?.currentVisiblePages?.takeIf { it.isNotEmpty() }
            ?: listOf(currentPage)
    }

    private fun openCurrentPageActions() {
        if (closing || status != null || pendingUnlock != null || sheet != null ||
            exportingPage?.isActive == true || pendingGallerySave != null || !api.session.current()
        ) return
        if (pages.isEmpty()) return
        magnifierController.dismissFreeLoupe(releaseCache = false)
        magnifierController.dismissBubblePopup()
        val currentPosition = viewer?.position ?: ReaderPosition(page, pageHalf)
        val primary = currentPosition.page.coerceIn(1, pages.size)
        val half = if (viewerSpec?.dualPageSplit == true) currentPosition.half else PageHalf.FULL
        val spreadPages = viewer?.adjacentPreloadedPages?.filter { it in 1..pages.size }?.sorted().orEmpty()
        val secondary = spreadPages.firstOrNull { it != primary }
        pageActionsTarget = LongPressPageTarget(
            primaryPage = primary,
            secondaryPage = secondary,
            half = half,
        )
    }

    override fun longPress(target: LongPressPageTarget) {
        if (closing || status != null || pendingUnlock != null || sheet != null ||
            exportingPage?.isActive == true || pendingGallerySave != null || !api.session.current()
        ) return
        val handled = magnifierController.handleLongPress(target, config, viewer) { fallbackTarget ->
            pageActionsTarget = fallbackTarget
        }
        if (!handled) {
            pageActionsTarget = target
        }
    }

    private fun performPageAction(target: LongPressPageTarget, selected: Int, action: ReaderPageAction) {
        val current = book ?: return
        val entry = pages.getOrNull(selected - 1) ?: return
        val crop = viewerSpec?.cropBorders == true
        if (exportingPage?.isActive == true || pendingGallerySave != null || closing || !api.session.current() ||
            action == ReaderPageAction.COVER && (incognito || !api.isAdmin)
        ) return
        pageActionsTarget = null
        val half = if (target.secondaryPage == null) target.half else PageHalf.FULL
        if (action == ReaderPageAction.SAVE && Build.VERSION.SDK_INT <= Build.VERSION_CODES.P &&
            ContextCompat.checkSelfPermission(this, Manifest.permission.WRITE_EXTERNAL_STORAGE) !=
                PackageManager.PERMISSION_GRANTED
        ) {
            pendingGallerySave = { exportPageAction(current, entry, half, crop, action) }
            galleryPermission.launch(Manifest.permission.WRITE_EXTERNAL_STORAGE)
        } else {
            exportPageAction(current, entry, half, crop, action)
        }
    }

    private fun exportPageAction(
        current: ReaderBook,
        entry: ReaderPage,
        half: PageHalf,
        crop: Boolean,
        action: ReaderPageAction,
    ) {
        if (closing || !api.session.current()) return
        exportingPage = readerScope.launch {
            try {
                bookLoader.executePageAction(
                    activity = this@NativeReaderActivity,
                    store = store,
                    current = current,
                    entry = entry,
                    half = half,
                    crop = crop,
                    action = action,
                    isClosing = { closing },
                    onStartActivity = ::startActivity,
                    onToast = ::toast,
                )
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (error: Exception) {
                toast(if (error is ReaderHttpError) errorText(error) else AppStrings.trf("%s失败，请重试。", AppStrings.tr(action.label)))
            }
        }
    }

    override fun pageBackgroundDetected(color: Int) {
        if (config?.background == ReaderBackground.AUTO && detectedBackground != color) {
            detectedBackground = color
            applyAppearance()
        }
    }

    override fun pageError(error: Throwable) {
        if (closing || status != null || lastPageError === error) return
        val current = book ?: return
        lastPageError = error
        if (error is ReaderHttpError && error.epubUnsupported != null) {
            removeViewer()
            epubController.showEpubUnsupported(current, error.epubUnsupported!!)
        } else if (error is ReaderHttpError && error.archiveLocked) {
            val retryUnlock = {
                requestUnlock(current.id, error.code == "ARCHIVE_PASSWORD_INVALID") { recoverViewer() }
            }
            showError(AppStrings.tr("此卷需要解压密码。"), retryUnlock)
            retryUnlock()
        } else if (error is ReaderHttpError && error.status in SESSION_ERRORS) {
            removeViewer()
            showError(errorText(error))
        }
    }

    private fun recoverViewer() {
        status = null
        viewport.visibility = View.VISIBLE
        renderViewer(force = true)
        loadNeighbors(book ?: return)
        applyAppearance()
    }

    private fun showError(message: String, retry: (() -> Unit)? = null) {
        cancelPageBackground()
        stopFlash()
        sheet = null
        settingsController.clearPreviews()
        magnifierController.dismissFreeLoupe(releaseCache = true)
        magnifierController.dismissBubblePopup(pageChanged = true)
        pageActionsTarget = null
        pageFavoriteController.dismissSpreadChooser()
        pageJumpOpen = false
        viewport.visibility = View.INVISIBLE
        status = ReaderStatus(message, retry = retry)
        applyAppearance()
    }

    private fun requestUnlock(id: String, invalid: Boolean, retry: () -> Unit) {
        if (pendingUnlock != null || closing) return
        pendingUnlock = PendingUnlock(id, retry)
        unlockError = if (invalid) AppStrings.tr("密码不正确，请重试") else null
    }

    private fun unlock(password: String) {
        val request = pendingUnlock ?: return
        if (verifyingUnlock || closing) return
        verifyingUnlock = true
        unlockError = null
        unlockJob = readerScope.launch {
            try {
                api.unlock(request.bookId, password)
                unlockJob = null
                pendingUnlock = null
                request.retry()
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (error: Exception) {
                unlockError = if (error is ReaderHttpError && error.archiveLocked) AppStrings.tr("密码不正确，请重试") else errorText(error)
            } finally {
                verifyingUnlock = false
            }
        }
    }

    private fun dismissUnlock() {
        unlockJob?.cancel()
        unlockJob = null
        pendingUnlock = null
        unlockError = null
        verifyingUnlock = false
    }

    private fun errorText(error: Throwable): String {
        val httpError = error as? ReaderHttpError
        httpError?.epubUnsupported?.let { info ->
            return when (info.code) {
                EpubUnsupportedCode.REFLOW -> AppStrings.tr("该文件为文字排版型 EPUB，不支持按漫画页面阅读。")
                EpubUnsupportedCode.DRM -> AppStrings.tr("该 EPUB 文件受 DRM 加密保护，暂不支持解析阅读。")
                EpubUnsupportedCode.INVALID -> AppStrings.tr("无法解析该 EPUB 文件。")
            }
        }
        return when (httpError?.status) {
            401, 409 -> AppStrings.tr("登录账号已更改或会话已过期，请返回书架重新打开。")
            403 -> AppStrings.tr("当前账号没有操作权限。")
            404 -> AppStrings.tr("此卷不存在或当前账号无法访问。")
            else -> AppStrings.tr("请求失败，请检查连接后重试。")
        }
    }

    // Thin delegates preserved for reflection-based reader integration tests.
    private fun changeSetting(field: String, value: Any, useSeries: Boolean) {
        settingsController.changeSetting(field, value, useSeries)
    }

    private fun updateEinkOffload(updated: EinkOffloadConfig, useSeries: Boolean) {
        settingsController.updateEinkOffload(updated, useSeries)
    }

    private suspend fun decodeCachedWorkingBitmap(
        targetBook: ReaderBook,
        pageHit: ViewerBubblePageHit,
        maxSide: Int,
    ): RetainedBitmap? = magnifierController.decodeCachedWorkingBitmap(targetBook, pageHit, maxSide)

    private fun dismissSheet() {
        sheet = null
        settingsController.clearPreviews()
        applyAppearance()
    }

    private fun stopFlash() {
        flashJob?.cancel()
        flashJob = null
        flashColor = null
        pageTurns = 0
    }

    override fun shouldRefreshOnPageTurn(): Boolean {
        val snapshot = config ?: return false
        if (!resumed || closing || status != null || (!einkMode && !snapshot.flashOnPageChange)) return false
        val interval = if (snapshot.flashOnPageChange) snapshot.flashEveryPages.coerceIn(1, 10) else EinkDefaultFlashInterval
        return ++pageTurns >= interval
    }

    override fun refreshAfterPageTurn() {
        val snapshot = config ?: return
        stopFlash()
        if (einkMode) {
            val refresh = EinkRefreshHelper.process
            if (refresh.refresh(root) == EinkRefreshHelper.Strategy.SOFTWARE_DOUBLE_FLASH) {
                flashJob = readerScope.launch { refresh.doubleFlash { flashColor = it } }
            }
            return
        }
        val duration = snapshot.flashDurationMillis.coerceIn(100, 1500).toLong()
        flashJob = readerScope.launch {
            when (snapshot.flashColor) {
                FlashColor.BLACK -> {
                    flashColor = Color.Black
                    delay(duration)
                }
                FlashColor.WHITE -> {
                    flashColor = Color.White
                    delay(duration)
                }
                FlashColor.WHITE_BLACK -> {
                    flashColor = Color.White
                    delay(duration / 2)
                    flashColor = Color.Black
                    delay(duration - duration / 2)
                }
            }
            flashColor = null
        }
    }

    private fun applyBrightness() {
        val snapshot = displayEffects
        val value = if (snapshot?.customBrightness == true) snapshot.customBrightnessValue.coerceIn(-75, 100) else 0
        val level = if (value > 0) value / 100f else WindowManager.LayoutParams.BRIGHTNESS_OVERRIDE_NONE
        val attributes = window.attributes
        if (attributes.screenBrightness != level) {
            attributes.screenBrightness = level
            window.attributes = attributes
        }
    }

    private fun applyAppearance(configuration: Configuration = resources.configuration) {
        if (!::root.isInitialized || closing) return
        val snapshot = config
        val isEinkDark = einkMode && runCatching { readEinkDarkModePref(this) }.getOrDefault(false)
        einkDarkMode = isEinkDark
        val background = if (einkMode) {
            if (isEinkDark) AndroidColor.BLACK else AndroidColor.WHITE
        } else {
            snapshot?.background?.let {
                if (it == ReaderBackground.AUTO) detectedBackground ?: it.fallbackColor(configuration)
                else it.fallbackColor(configuration)
            } ?: AndroidColor.BLACK
        }
        root.setBackgroundColor(background)
        if (einkMode) {
            @Suppress("DEPRECATION")
            window.statusBarColor = background
            @Suppress("DEPRECATION")
            window.navigationBarColor = background
            window.decorView.setBackgroundColor(background)
        }

        val effects = displayEffects
        val effectiveFilter = resolveEffectiveMangaFilter(
            effects?.mangaFilter,
            einkMode,
            settingsController.compareOriginal,
        )
        val grayscale = effects?.grayscale == true
        val inverted = effects?.invertedColors == true
        val hasColorEffect = effectiveFilter.hasActiveColorFilter() || grayscale || inverted
        val colorSig = PrecomputedColorLut.colorSignature(effectiveFilter, grayscale, inverted)
        val offloadActive = EinkOffloadViewerSpec.fromReaderConfig(
            einkMode = einkMode,
            config = effects ?: snapshot,
            capabilities = if (activeOfflineBook || offlineMode) null else offloadCapabilities,
            compareOriginal = settingsController.compareOriginal,
        ) != null

        var agslApplied = false
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            if (!hasColorEffect || offloadActive) {
                if (activeAgslActive || activeViewportAgslSignature != null) {
                    runCatching {
                        MangaAgslColorEffect.applyToViewport(viewport, ReaderMangaFilter.DEFAULT, false, false)
                    }
                    activeViewportAgslSignature = null
                }
            } else if (activeAgslActive && activeViewportAgslSignature == colorSig) {
                agslApplied = true
            } else {
                agslApplied = runCatching {
                    MangaAgslColorEffect.applyToViewport(viewport, effectiveFilter, grayscale, inverted)
                }.getOrDefault(false)
                activeViewportAgslSignature = if (agslApplied) colorSig else null
            }
        }

        val nextLut: PrecomputedColorLut? = if (hasColorEffect && !agslApplied) {
            if (activeColorLut?.signature == colorSig) {
                activeColorLut
            } else {
                PrecomputedColorLut.buildOrNull(effectiveFilter, grayscale, inverted)
            }
        } else {
            null
        }

        val pipelineMode = resolveColorPipelineMode(
            sdkInt = Build.VERSION.SDK_INT,
            hasColorEffect = hasColorEffect,
            agslApplied = agslApplied,
            lutAvailable = nextLut != null,
        )
        activeAgslActive = pipelineMode == ColorPipelineMode.VIEWPORT_AGSL
        activeColorLut = if (pipelineMode == ColorPipelineMode.BITMAP_LUT) nextLut else null

        val appearance = resolveTransitionAppearance(background, inverted, pipelineMode)
        if (transitionAppearance != appearance) {
            transitionAppearance = appearance
            viewer?.updateTransitionAppearance()
        }

        val targetMatrix = if (pipelineMode == ColorPipelineMode.VIEWPORT_MATRIX) {
            grayscale to inverted
        } else {
            false to false
        }
        val viewportMatrixActive = targetMatrix.first || targetMatrix.second
        activeViewportMatrix = targetMatrix
        if (targetMatrix != appliedMatrix) {
            applyReaderColorMatrix(viewport, targetMatrix.first, targetMatrix.second)
            appliedMatrix = targetMatrix
        }

        val activeSpatial = effectiveFilter.spatialSpec()
        val viewerLut = activeColorLut
        viewer?.updateFilterPipeline(activeSpatial, viewerLut)
        viewerSpec?.let { spec ->
            if (spec.spatialFilter != activeSpatial || spec.colorLut?.signature != viewerLut?.signature) {
                viewerSpec = spec.copy(spatialFilter = activeSpatial, colorLut = viewerLut)
            }
        }
        val rgbaTintSource =
            if (!einkMode && !activeAgslActive && !viewportMatrixActive && effects?.colorFilterEnabled == true) {
                effects
            } else {
                null
            }
        magnifierController.updateColorBindings(viewerLut, rgbaTintSource)
        if (snapshot != null && requestedOrientation != snapshot.orientation.activityFlag) {
            requestedOrientation = snapshot.orientation.activityFlag
        }
        if (snapshot?.keepScreenOn == true) window.addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)
        else window.clearFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)

        if (Build.VERSION.SDK_INT >= 28) {
            val mode = when {
                Build.VERSION.SDK_INT >= 30 -> WindowManager.LayoutParams.LAYOUT_IN_DISPLAY_CUTOUT_MODE_ALWAYS
                snapshot?.fullscreen == true && snapshot.drawUnderCutout -> WindowManager.LayoutParams.LAYOUT_IN_DISPLAY_CUTOUT_MODE_SHORT_EDGES
                else -> WindowManager.LayoutParams.LAYOUT_IN_DISPLAY_CUTOUT_MODE_NEVER
            }
            val attributes = window.attributes
            if (attributes.layoutInDisplayCutoutMode != mode) {
                attributes.layoutInDisplayCutoutMode = mode
                window.attributes = attributes
            }
        }
        applyBrightness()

        val insets = WindowCompat.getInsetsController(window, root)
        insets.systemBarsBehavior = WindowInsetsControllerCompat.BEHAVIOR_SHOW_TRANSIENT_BARS_BY_SWIPE
        val darkIcons = if (einkMode) {
            !isEinkDark
        } else if (chromeVisible) {
            (configuration.uiMode and Configuration.UI_MODE_NIGHT_MASK) != Configuration.UI_MODE_NIGHT_YES
        } else {
            ColorUtils.calculateLuminance(background) > 0.5
        }
        applyReaderSystemBarAppearance(window, root, darkIcons)
        val hideBars = readerHidesSystemBars(einkMode, snapshot?.fullscreen == true, chromeVisible, status != null)
        if (!einkMode || appliedEinkSystemBarsHidden != hideBars) {
            if (hideBars) insets.hide(WindowInsetsCompat.Type.systemBars())
            else insets.show(WindowInsetsCompat.Type.systemBars())
            if (einkMode) appliedEinkSystemBarsHidden = hideBars
        }
        ViewCompat.requestApplyInsets(root)
    }

    override fun dispatchKeyEvent(event: KeyEvent): Boolean {
        if (event.action == KeyEvent.ACTION_UP && pageKeys.remove(event.keyCode)) return true
        val snapshot = config
        val current = viewer
        if (event.action == KeyEvent.ACTION_DOWN && current != null && snapshot != null && status == null && !hasBlockingModal && !closing) {
            val bubbleOpen = magnifierController.isBubbleOpen
            val activeMode = viewerSpec?.effectiveMode ?: effectiveMode
            val forward = readerKeyDirection(
                event.keyCode,
                activeMode,
                einkMode,
                snapshot.volumeKeys || bubbleOpen,
                snapshot.invertVolumeKeys,
            )
            if (forward != null) {
                if (event.repeatCount == 0) {
                    pageKeys.add(event.keyCode)
                    if (bubbleOpen) {
                        magnifierController.stepBubbleAndAlign(if (forward) 1 else -1)
                    } else {
                        current.move(forward)
                    }
                }
                return true
            }
        }
        return super.dispatchKeyEvent(event)
    }

    // NativeReaderActivity keeps uiMode|smallestScreenSize in AndroidManifest configChanges so
    // theme/split-screen changes re-layout in place without tearing down the page stream.
    override fun onConfigurationChanged(newConfig: Configuration) {
        super.onConfigurationChanged(newConfig)
        val nextGeometry = ReaderGeometryConfigSnapshot.from(newConfig)
        val geometryChanged = lastGeometryConfig != null && lastGeometryConfig != nextGeometry
        lastGeometryConfig = nextGeometry
        if (geometryChanged && magnifierController.isBubbleOpen) {
            magnifierController.dismissBubblePopup()
        }
        if (geometryChanged) {
            magnifierController.cancelFreeLoupeGestureAndDismiss(releaseCache = false)
        }
        renderViewer(layout = newConfig)
        applyAppearance(newConfig)
        if (geometryChanged && ::viewport.isInitialized) {
            viewport.removeCallbacks(viewportLayoutOutlineRefreshRunnable)
            viewport.postOnAnimation(viewportLayoutOutlineRefreshRunnable)
        }
    }

    override fun onWindowFocusChanged(hasFocus: Boolean) {
        super.onWindowFocusChanged(hasFocus)
        if (hasFocus) applyAppearance()
    }

    override fun onResume() {
        super.onResume()
        resumed = true
        settingsController.syncEinkProbeBaselineStatus()
        if (::api.isInitialized && !offlineMode && !api.session.current()) {
            finish()
            return
        }
        if (::api.isInitialized && api.userId != null) {
            progress?.replayPersisted()
        }
        val current = book
        if (ready && current != null && status == null && selectedPage == page) {
            if (!progressConflictController.shouldDeferInitialOverwrite(current, page, pages.size, turned = false)) {
                progress?.viewed(current, page, pages.size, pageFinished)
            }
            inspectWebtoon()
            prefetchNext()
        }
        applyAppearance()
    }

    override fun onPause() {
        resumed = false
        magnifierController.cancelFreeLoupeGestureAndDismiss(releaseCache = true)
        cancelPageBackground()
        stopFlash()
        progress?.flush()
        super.onPause()
    }

    override fun onSaveInstanceState(outState: Bundle) {
        openingBookId?.let { id ->
            outState.putString("bookId", id)
            val anchor = if (book?.id == id) viewer?.position ?: ReaderPosition(page, pageHalf)
                else ReaderPosition(openingRequestedPage, openingRequestedHalf)
            outState.putInt("page", anchor.page)
            outState.putString("pageHalf", anchor.half.name)
            outState.putBoolean("sessionLowBandwidth", sessionLowBandwidth)
            outState.putBoolean("dismissedForBook", dismissedForBook)
        }
        if (::api.isInitialized) {
            api.userId?.let { outState.putString("userId", it) }
        }
        outState.putBoolean("refreshDetail", refreshDetail)
        val changed = progress?.changed.orEmpty()
        if (changed.isNotEmpty() && !incognito) {
            outState.putString("changedProgress", serializeSavedProgress(changed))
        }
        super.onSaveInstanceState(outState)
    }

    private fun switchToWeb() {
        if (einkMode || incognito || !api.session.current()) return
        launchWeb = true
        finish()
    }

    override fun finish() {
        if (closing) return
        if (!::api.isInitialized) {
            super.finish()
            return
        }
        closing = true
        if (!offlineMode && !api.session.current()) {
            viewport.visibility = View.INVISIBLE
            finishActivity()
            return
        }
        dismissUnlock()
        magnifierController.dismissFreeLoupe(releaseCache = true)
        magnifierController.dismissBubblePopup(pageChanged = true)
        sheet = null
        pageActionsTarget = null
        pageJumpOpen = false
        opening?.cancel()
        progressConflictController.cancel()
        pageFavoriteController.cancel()
        settingsController.cancelJobs()
        cancelPageBackground()
        neighbors?.cancel()
        changingVolume?.cancel()
        exportingPage?.cancel()
        epubController.cancel()
        stopFlash()
        val closingBookId = book?.id
        val closingCompleted = !incognito && !launchWeb && pageFinished && pages.isNotEmpty() && page >= pages.size
        // Tear down active tile decoders before deleting any completed offline files on disk.
        removeViewer()
        readerScope.launch {
            if (!offlineMode) {
                withTimeoutOrNull(6_500) { progress?.flush()?.join() }
            }
            if (closingCompleted) {
                withContext(Dispatchers.IO) { bookLoader.handleVolumeClosed(closingBookId, true) }
            }
            if (offlineMode || api.session.current()) {
                if (!offlineMode && progress?.hasPending == true) toast(AppStrings.tr("阅读进度暂未同步"), duringExit = true)
                deliverResult()
            }
            finishActivity()
        }
    }

    private fun deliverResult() {
        val changed = progress?.changed.orEmpty()
        val hasPending = progress?.hasPending == true && !incognito
        if (!launchWeb && changed.isEmpty() && !refreshDetail && !hasPending) return
        val result = Intent()
        val currentBookId = book?.id ?: openingBookId
        if (currentBookId != null) {
            result.putExtra("bookId", currentBookId).putExtra("page", page)
            if (launchWeb && book != null) {
                result.data = Uri.parse(api.origin.url).buildUpon()
                    .appendPath("reader").appendPath("series").appendPath(seriesId)
                    .appendPath("book").appendPath(currentBookId).appendQueryParameter("page", page.toString())
                    .build()
            }
        }
        if (changed.isNotEmpty() && !incognito) {
            result.putExtra("progress", serializeSavedProgress(changed))
        }
        if (refreshDetail) {
            result.putExtra("refresh", true)
        }
        if (hasPending) {
            result.putExtra("syncPending", true)
        }
        if ((changed.isNotEmpty() && !incognito) || refreshDetail || hasPending) {
            result.putExtra("userId", api.userId)
        }
        setResult(RESULT_OK, result)
    }

    private fun toast(message: String, duringExit: Boolean = false) {
        if ((!closing || duringExit) && !isDestroyed) {
            Toast.makeText(this, AppErrorMessages.localizeProbeUploadMessage(0, message), Toast.LENGTH_SHORT).show()
        }
    }

    private fun finishActivity() {
        super.finish()
    }

    @Suppress("DEPRECATION")
    override fun onTrimMemory(level: Int) {
        super.onTrimMemory(level)
        if (level >= ComponentCallbacks2.TRIM_MEMORY_RUNNING_MODERATE && ::store.isInitialized) {
            store.trimMemory(aggressive = einkMode || level >= ComponentCallbacks2.TRIM_MEMORY_RUNNING_CRITICAL)
        }
        if (level >= ComponentCallbacks2.TRIM_MEMORY_RUNNING_LOW) {
            magnifierController.releaseFreeLoupeHdBitmap()
            BubbleDetectorNative.releaseMicroUNetArena()
        }
    }

    // Release retained fallback bubble bitmaps and the MicroUNet native arena on teardown.
    override fun onDestroy() {
        pendingGallerySave = null
        progressConflictController.cancel()
        pageFavoriteController.cancel()
        epubController.cancel()
        settingsController.cancelJobs()
        magnifierController.destroy()
        BubbleDetectorNative.releaseMicroUNetArena()
        if (::viewport.isInitialized) {
            viewport.removeOnLayoutChangeListener(viewportLayoutChangeListener)
            viewport.removeCallbacks(viewportLayoutOutlineRefreshRunnable)
            removeViewer()
        }
        readerScope.cancel()
        if (::store.isInitialized) ReaderWrites.scope.launch(Dispatchers.IO) { store.close() }
        super.onDestroy()
    }

    companion object {
        private val SESSION_ERRORS = setOf(401, 403, 409)
        private fun validId(id: String) = id.matches(Regex("[A-Za-z0-9_-]+"))

        @JvmStatic
        @JvmOverloads
        fun launch(
            host: Activity, requestCode: Int, origin: String, local: Boolean, sessionKey: String,
            seriesId: String, bookId: String, page: Int, incognito: Boolean, einkMode: Boolean,
            userId: String? = null,
        ): Boolean {
            val intent = Intent(host, NativeReaderActivity::class.java)
                .putExtra("origin", origin).putExtra("local", local).putExtra("sessionKey", sessionKey)
                .putExtra("seriesId", seriesId).putExtra("bookId", bookId).putExtra("page", page)
                .putExtra("incognito", incognito).putExtra("einkMode", einkMode)
            if (!userId.isNullOrBlank()) intent.putExtra("userId", userId)
            host.startActivityForResult(intent, requestCode)
            return true
        }

        @JvmStatic
        fun launchOffline(
            host: Activity, requestCode: Int, origin: String, local: Boolean, sessionKey: String,
            userId: String, seriesId: String, bookId: String, page: Int, einkMode: Boolean,
        ): Boolean {
            val intent = Intent(host, NativeReaderActivity::class.java)
                .putExtra("origin", origin).putExtra("local", local).putExtra("sessionKey", sessionKey)
                .putExtra("offlineUserId", userId).putExtra("offlineMode", true)
                .putExtra("seriesId", seriesId).putExtra("bookId", bookId).putExtra("page", page)
                .putExtra("incognito", false).putExtra("einkMode", einkMode)
            host.startActivityForResult(intent, requestCode)
            return true
        }
    }
}

internal data class ReaderGeometryConfigSnapshot(
    val orientation: Int,
    val screenWidthDp: Int,
    val screenHeightDp: Int,
    val smallestScreenWidthDp: Int,
    val screenLayout: Int,
    val densityDpi: Int,
) {
    companion object {
        fun from(config: Configuration) = ReaderGeometryConfigSnapshot(
            orientation = config.orientation,
            screenWidthDp = config.screenWidthDp,
            screenHeightDp = config.screenHeightDp,
            smallestScreenWidthDp = config.smallestScreenWidthDp,
            screenLayout = config.screenLayout,
            densityDpi = config.densityDpi,
        )
    }
}

internal enum class ColorPipelineMode {
    NONE,
    VIEWPORT_AGSL,
    BITMAP_LUT,
    VIEWPORT_MATRIX,
}

internal fun resolveEffectiveMangaFilter(
    filter: ReaderMangaFilter?,
    einkMode: Boolean,
    compareOriginal: Boolean,
): ReaderMangaFilter {
    if (compareOriginal || filter == null) return ReaderMangaFilter.DEFAULT
    val sanitized = filter.sanitize()
    if (!einkMode) return sanitized
    return ReaderMangaFilter(
        antiMoire = sanitized.antiMoire.copy(
            descreen = 0,
            sharpenEnabled = false,
        ),
        level = sanitized.level,
    )
}

internal fun resolveColorPipelineMode(
    sdkInt: Int,
    hasColorEffect: Boolean,
    agslApplied: Boolean,
    lutAvailable: Boolean,
): ColorPipelineMode {
    if (!hasColorEffect) return ColorPipelineMode.NONE
    if (sdkInt >= Build.VERSION_CODES.TIRAMISU && agslApplied) {
        return ColorPipelineMode.VIEWPORT_AGSL
    }
    if (lutAvailable) {
        return ColorPipelineMode.BITMAP_LUT
    }
    return ColorPipelineMode.VIEWPORT_MATRIX
}

internal fun resolveTransitionAppearance(
    background: Int,
    invertedColors: Boolean,
    pipelineMode: ColorPipelineMode,
): ChapterTransitionAppearance {
    val viewportInverted = invertedColors && (
        pipelineMode == ColorPipelineMode.VIEWPORT_AGSL ||
            pipelineMode == ColorPipelineMode.VIEWPORT_MATRIX
    )
    return ChapterTransitionAppearance(background, invertedColors = viewportInverted)
}

internal fun readerHidesSystemBars(
    einkMode: Boolean,
    fullscreen: Boolean,
    chromeVisible: Boolean,
    statusVisible: Boolean,
): Boolean = fullscreen && (einkMode || (!chromeVisible && !statusVisible))

internal fun readerHalfNumber(spec: ViewerSpec?, half: PageHalf): Int? = when {
    spec == null || !spec.dualPageSplit || half == PageHalf.FULL -> null
    half == spec.pageHalves().first() -> 1
    else -> 2
}

internal fun selectPrefetchPages(
    pages: List<ReaderPage>,
    currentPage: Int,
    skipPages: Set<Int>,
    maxCount: Int = 4,
): List<ReaderPage> {
    if (pages.isEmpty() || maxCount <= 0) return emptyList()
    val startIndex = currentPage.coerceIn(0, pages.size)
    return pages.asSequence()
        .drop(startIndex)
        .filter { it.number !in skipPages }
        .take(maxCount)
        .toList()
}

internal fun serializeSavedProgress(entries: Collection<ProgressUpdate>): String {
    val updates = JSONArray()
    entries.toList().takeLast(64).forEach { updates.put(it.toJson()) }
    return updates.toString()
}

internal fun bubbleWorkingMaxPixels(maxSide: Int): Long {
    val limit = maxSide.coerceIn(256, 960)
    return if (limit <= 256) 524_288L else 4_194_304L
}

internal fun isBubbleWorkingWithinBudget(width: Int, height: Int, sample: Int, maxSide: Int): Boolean {
    if (width <= 0 || height <= 0 || sample <= 0) return false
    val scaledW = max(1, width / sample).toLong()
    val scaledH = max(1, height / sample).toLong()
    return scaledW * scaledH <= bubbleWorkingMaxPixels(maxSide)
}

internal fun computeBubbleWorkingSampleSize(width: Int, height: Int, maxSide: Int): Int {
    if (width <= 0 || height <= 0) return 1
    val limit = maxSide.coerceIn(256, 960)
    val isTallStrip = height.toLong() > width.toLong() * 2L
    val refSide = if (isTallStrip) min(width, height) else max(width, height)
    val maxPixels = bubbleWorkingMaxPixels(maxSide)
    var sample = 1
    while (
        sample < (1 shl 30) &&
        width / (sample * 2) > 0 &&
        height / (sample * 2) > 0 &&
        (
            refSide.toLong() / (sample.toLong() * 2L) >= limit.toLong() ||
                max(1, width / sample).toLong() * max(1, height / sample).toLong() > maxPixels
            )
    ) {
        sample *= 2
    }
    return sample
}

internal fun resolveBubbleUnavailableReason(
    einkMode: Boolean,
    tier: BubbleBudgetTier?,
): String? = if (!einkMode && tier == BubbleBudgetTier.DISABLED_INSUFFICIENT_RAM) {
    BubbleDetectionCoordinator.MSG_INSUFFICIENT_RAM_STANDARD
} else {
    null
}

internal fun resolveEffectiveBubbleConfig(
    config: ReaderBubbleConfig?,
    einkMode: Boolean,
    smartBubbleUnavailable: Boolean = false,
): ReaderBubbleConfig {
    val clean = (config ?: ReaderBubbleConfig.DEFAULT).sanitize()
    if (einkMode && clean.isFreeLoupeActive) {
        return clean.withMagnifierMode(MagnifierMode.OFF)
    }
    if (!einkMode && smartBubbleUnavailable && clean.isSmartBubbleActive) {
        return clean.withMagnifierMode(MagnifierMode.OFF)
    }
    return clean
}

internal fun nextToolbarMagnifierMode(
    current: MagnifierMode,
    einkMode: Boolean,
    smartBubbleAvailable: Boolean,
): MagnifierMode = when {
    einkMode -> if (current == MagnifierMode.SMART_BUBBLE) MagnifierMode.OFF else MagnifierMode.SMART_BUBBLE
    !smartBubbleAvailable -> if (current == MagnifierMode.FREE_LOUPE) MagnifierMode.OFF else MagnifierMode.FREE_LOUPE
    else -> when (current) {
        MagnifierMode.OFF -> MagnifierMode.SMART_BUBBLE
        MagnifierMode.SMART_BUBBLE -> MagnifierMode.FREE_LOUPE
        MagnifierMode.FREE_LOUPE -> MagnifierMode.OFF
    }
}

internal enum class PageLongPressRoute {
    IGNORED_FREE_LOUPE,
    SMART_BUBBLE_LONG_PRESS,
    PAGE_ACTIONS_SHEET,
}

internal fun resolvePageLongPressRoute(
    bubbleConfig: ReaderBubbleConfig?,
    einkMode: Boolean,
    smartBubbleUnavailable: Boolean = false,
): PageLongPressRoute {
    val effective = resolveEffectiveBubbleConfig(bubbleConfig, einkMode, smartBubbleUnavailable)
    return when {
        !einkMode && effective.isFreeLoupeActive -> PageLongPressRoute.IGNORED_FREE_LOUPE
        effective.isSmartBubbleActive && effective.triggerMode == BubbleTriggerMode.LONG_PRESS_BUBBLE ->
            PageLongPressRoute.SMART_BUBBLE_LONG_PRESS
        else -> PageLongPressRoute.PAGE_ACTIONS_SHEET
    }
}

internal enum class BackdropLongPressAction {
    SWITCHED,
    DISMISSED,
}

internal suspend fun dispatchBubbleBackdropLongPress(
    hasPageHit: Boolean,
    buildTapHit: suspend () -> BubbleTapHit?,
    onLongPress: suspend (BubbleTapHit) -> Boolean,
    isStillOpen: () -> Boolean,
    onSwitched: () -> Unit,
    onDismiss: () -> Unit,
): BackdropLongPressAction {
    if (!hasPageHit) {
        onDismiss()
        return BackdropLongPressAction.DISMISSED
    }
    val tapHit = buildTapHit()
    if (tapHit == null) {
        onDismiss()
        return BackdropLongPressAction.DISMISSED
    }
    val consumed = onLongPress(tapHit)
    return if (consumed && isStillOpen()) {
        onSwitched()
        BackdropLongPressAction.SWITCHED
    } else {
        onDismiss()
        BackdropLongPressAction.DISMISSED
    }
}

internal fun parseSavedProgress(raw: String): List<ProgressUpdate> {
    val array = runCatching { JSONArray(raw) }.getOrNull() ?: return emptyList()
    return buildList {
        for (index in 0 until array.length()) {
            array.optJSONObject(index)?.let(ProgressUpdate::fromJson)?.let(::add)
        }
    }
}
