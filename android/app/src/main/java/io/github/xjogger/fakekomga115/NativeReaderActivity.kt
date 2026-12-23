// INVARIANT(§6.5, §6.11)

package io.github.xjogger.fakekomga115

import android.Manifest
import android.app.Activity
import android.content.ComponentCallbacks2
import android.content.Intent
import android.content.pm.PackageManager
import android.content.res.Configuration
import android.graphics.Bitmap
import android.graphics.BlendMode as AndroidBlendMode
import android.graphics.Canvas as AndroidCanvas
import android.graphics.Color as AndroidColor
import android.graphics.Matrix
import android.graphics.Paint as AndroidPaint
import android.graphics.PorterDuff
import android.graphics.PorterDuffXfermode
import android.graphics.Rect
import android.graphics.RectF
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.SystemClock
import android.view.KeyEvent
import android.view.View
import android.view.WindowManager
import android.widget.FrameLayout
import android.widget.Toast
import androidx.activity.OnBackPressedCallback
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
import io.github.xjogger.fakekomga115.reader.bubble.BubbleBudgetTier
import io.github.xjogger.fakekomga115.reader.bubble.BubbleDetectionCoordinator
import io.github.xjogger.fakekomga115.reader.bubble.BubbleDetectorNative
import io.github.xjogger.fakekomga115.reader.bubble.BubblePageSlotKey
import io.github.xjogger.fakekomga115.reader.bubble.BubbleReadingDirection
import io.github.xjogger.fakekomga115.reader.bubble.BubbleRuntimeBudget
import io.github.xjogger.fakekomga115.reader.bubble.BubbleSessionController
import io.github.xjogger.fakekomga115.reader.bubble.BubbleTapHit
import io.github.xjogger.fakekomga115.reader.data.EpubUnsupportedCode
import io.github.xjogger.fakekomga115.reader.data.EpubUnsupportedInfo
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.data.ProgressUpdate
import io.github.xjogger.fakekomga115.reader.data.LowBandwidthState
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderHttpError
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.data.ReaderPageStore
import io.github.xjogger.fakekomga115.reader.data.ReaderProgress
import io.github.xjogger.fakekomga115.reader.data.ReaderSeries
import io.github.xjogger.fakekomga115.reader.data.loadProgressDisplay
import io.github.xjogger.fakekomga115.reader.data.pollLoadStatus
import io.github.xjogger.fakekomga115.reader.data.shouldOfferOneShotLowBandwidth
import io.github.xjogger.fakekomga115.reader.model.BubbleDisplayStyle
import io.github.xjogger.fakekomga115.reader.model.BubbleTriggerMode
import io.github.xjogger.fakekomga115.reader.model.ColorFilterBlendMode
import io.github.xjogger.fakekomga115.reader.model.DownloadedEpub
import io.github.xjogger.fakekomga115.reader.model.EinkDefaultFlashInterval
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadCapabilities
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadConfig
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadRequest
import io.github.xjogger.fakekomga115.reader.model.EpubExportHelper
import io.github.xjogger.fakekomga115.reader.model.FlashColor
import io.github.xjogger.fakekomga115.reader.model.MagnifierMode
import io.github.xjogger.fakekomga115.reader.model.NativeReaderSettings
import io.github.xjogger.fakekomga115.reader.model.NavBarMode
import io.github.xjogger.fakekomga115.reader.model.PageActionsHelper
import io.github.xjogger.fakekomga115.reader.model.ReaderBackground
import io.github.xjogger.fakekomga115.reader.model.ReaderBubbleConfig
import io.github.xjogger.fakekomga115.reader.model.ReaderConfigSnapshot
import io.github.xjogger.fakekomga115.reader.model.ReaderMangaFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderWrites
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.model.SeriesReadingDirection
import io.github.xjogger.fakekomga115.reader.model.SpreadCombineMode
import io.github.xjogger.fakekomga115.reader.model.TapAction
import io.github.xjogger.fakekomga115.reader.model.TapLayout
import io.github.xjogger.fakekomga115.reader.model.migrateLegacyDownsampleFilter
import io.github.xjogger.fakekomga115.reader.model.readEinkDarkModePref
import io.github.xjogger.fakekomga115.reader.model.readEinkOffloadConfigPref
import io.github.xjogger.fakekomga115.reader.model.writeEinkOffloadConfigPref
import io.github.xjogger.fakekomga115.reader.ui.ChapterNavigator
import io.github.xjogger.fakekomga115.reader.ui.EinkRefreshHelper
import io.github.xjogger.fakekomga115.reader.ui.EpubUnsupportedUiState
import io.github.xjogger.fakekomga115.reader.ui.FreeLoupeState
import io.github.xjogger.fakekomga115.reader.ui.NaturalBubbleStickerOverlay
import io.github.xjogger.fakekomga115.reader.ui.ReaderBrightnessDimOverlay
import io.github.xjogger.fakekomga115.reader.ui.ReaderBubbleMagnifierOverlay
import io.github.xjogger.fakekomga115.reader.ui.ReaderBubbleOutlinesOverlay
import io.github.xjogger.fakekomga115.reader.ui.ReaderChromeVisibility
import io.github.xjogger.fakekomga115.reader.ui.ReaderBottomBar
import io.github.xjogger.fakekomga115.reader.ui.ReaderColorTab
import io.github.xjogger.fakekomga115.reader.ui.ReaderFlashOverlay
import io.github.xjogger.fakekomga115.reader.ui.ReaderFreeLoupeOverlay
import io.github.xjogger.fakekomga115.reader.ui.ReaderPageAction
import io.github.xjogger.fakekomga115.reader.ui.ReaderPageActionsSheet
import io.github.xjogger.fakekomga115.reader.ui.ReaderPageIndicator
import io.github.xjogger.fakekomga115.reader.ui.ReaderPageJumpOverlay
import io.github.xjogger.fakekomga115.reader.ui.ReaderQuickSetting
import io.github.xjogger.fakekomga115.reader.ui.ReaderQuickSettingsSheet
import io.github.xjogger.fakekomga115.reader.ui.ReaderRgbaFilterCanvas
import io.github.xjogger.fakekomga115.reader.ui.ReaderSettingControls
import io.github.xjogger.fakekomga115.reader.ui.ReaderSettingsSheet
import io.github.xjogger.fakekomga115.reader.ui.EinkWaterRipple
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
import io.github.xjogger.fakekomga115.reader.viewer.DownsampleFilter
import io.github.xjogger.fakekomga115.reader.viewer.EinkOffloadViewerSpec
import io.github.xjogger.fakekomga115.reader.viewer.FreeLoupeGestureHost
import io.github.xjogger.fakekomga115.reader.viewer.FreeLoupeGestureListener
import io.github.xjogger.fakekomga115.reader.viewer.LongPressPageTarget
import io.github.xjogger.fakekomga115.reader.viewer.MangaAgslColorEffect
import io.github.xjogger.fakekomga115.reader.viewer.PrecomputedColorLut
import io.github.xjogger.fakekomga115.reader.viewer.ReaderPosition
import io.github.xjogger.fakekomga115.reader.viewer.ReaderViewer
import io.github.xjogger.fakekomga115.reader.viewer.RetainedBitmap
import io.github.xjogger.fakekomga115.reader.viewer.ViewerBubblePageHit
import io.github.xjogger.fakekomga115.reader.viewer.ViewerBubbleRect
import io.github.xjogger.fakekomga115.reader.viewer.ViewerEvents
import io.github.xjogger.fakekomga115.reader.viewer.ViewerFreeLoupeSample
import io.github.xjogger.fakekomga115.reader.viewer.ViewerSpec
import io.github.xjogger.fakekomga115.reader.viewer.ancestorToChildPoint
import io.github.xjogger.fakekomga115.reader.viewer.childToAncestorPoint
import io.github.xjogger.fakekomga115.reader.viewer.createReaderViewer
import io.github.xjogger.fakekomga115.reader.viewer.readerKeyDirection
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs
import io.github.xjogger.fakekomga115.shell.EinkDeviceProbe
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerHttp
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.cancel
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import org.json.JSONArray
import org.json.JSONObject
import tachiyomi.decoder.ImageDecoder
import java.io.IOException
import kotlin.math.max
import kotlin.math.min
import kotlin.math.roundToInt

internal class NativeReaderActivity : AppCompatActivity(), ViewerEvents {
    private val readerScope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    private lateinit var api: ReaderApi
    private lateinit var store: ReaderPageStore
    private lateinit var root: FrameLayout
    private lateinit var viewport: FrameLayout
    private var progress: ReaderProgress? = null
    private var settings: NativeReaderSettings? = null
    private var config by mutableStateOf<ReaderConfigSnapshot?>(null)
    private var settingsConfig by mutableStateOf<ReaderConfigSnapshot?>(null)
    private var colorPreview by mutableStateOf<Pair<String, Int>?>(null)
    private var mangaFilterPreview by mutableStateOf<ReaderMangaFilter?>(null)
    private var compareOriginal by mutableStateOf(false)
    private var activeAgslActive by mutableStateOf(false)
    private var activeViewportMatrix by mutableStateOf(false to false)
    private var activeViewportAgslSignature: String? = null
    private var activeColorLut: PrecomputedColorLut? = null
    private var bubbleCoordinator: BubbleDetectionCoordinator? = null
    private var bubbleController: BubbleSessionController? = null
    private var bubbleGestureJob: Job? = null
    private var bubbleOutlinesJob: Job? = null
    private var bubbleOutlinesDp by mutableStateOf<List<RectF>>(emptyList())
    private var lastLongPressTargetForBubble: LongPressPageTarget? = null
    private var activeFallbackBubbleBitmap: RetainedBitmap? = null
    private var activeFallbackBubbleSlot: BubblePageSlotKey? = null
    private var freeLoupeSessionCounter = 0L
    private var activeFreeLoupeSessionId = 0L
    private var freeLoupeState by mutableStateOf<FreeLoupeState?>(null)
    private var freeLoupeHdBitmap: RetainedBitmap? = null
    private var freeLoupeHdSlot: FreeLoupeHdSlot? = null
    private var freeLoupeDecodeJob: Job? = null
    private var freeLoupeDecodingSlot: FreeLoupeHdSlot? = null
    private val freeLoupeListener = object : FreeLoupeGestureListener {
        override fun onFreeLoupeSample(sample: ViewerFreeLoupeSample) = handleFreeLoupeSample(sample)
        override fun onFreeLoupeEnd() = dismissFreeLoupe(releaseCache = false)
    }
    private var lastSafeInsets: Insets = Insets.NONE
    private var lastGeometryConfig: ReaderGeometryConfigSnapshot? = null
    private var lastViewportPaddingLeft = 0
    private var lastViewportPaddingTop = 0
    private var lastViewportPaddingRight = 0
    private var lastViewportPaddingBottom = 0
    private val viewportLayoutOutlineRefreshRunnable = Runnable {
        if (!closing && !isDestroyed) {
            refreshBubbleOutlines()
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

        if (bubbleController?.isOpen == true) {
            dismissBubblePopup()
        }
        if (freeLoupeState != null) {
            (viewer as? FreeLoupeGestureHost)?.cancelFreeLoupeGesture()
            dismissFreeLoupe(releaseCache = false)
        }
        view.removeCallbacks(viewportLayoutOutlineRefreshRunnable)
        view.postOnAnimation(viewportLayoutOutlineRefreshRunnable)
    }
    private var seriesId = ""
    private var seriesTitle by mutableStateOf("")
    private var incognito = false
    private var einkMode = false
    private var einkDarkMode by mutableStateOf(false)
    private var offloadCapabilities by mutableStateOf<EinkOffloadCapabilities?>(null)
    private var offloadCapabilitiesJob: Job? = null
    private var offloadCapabilitiesResolved = false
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
    private var prefetch: Job? = null
    private var selectedPage: Int? = null
    private var inspectedWebtoon = false
    private var neighbors: Job? = null
    private var changingVolume: Job? = null
    private var exportingPage: Job? = null
    private var downloadingEpub: Job? = null
    private var epubErrorContext: EpubErrorContext? = null
    private var epubNextBook by mutableStateOf<ReaderBook?>(null)
    private var pendingGallerySave: (() -> Unit)? = null
    private val galleryPermission = registerForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
        val save = pendingGallerySave ?: return@registerForActivityResult
        pendingGallerySave = null
        if (granted) save() else toast("需要存储权限才能保存到相册")
    }
    private var pendingEpubDownloadsSave: (() -> Unit)? = null
    private val epubStoragePermission = registerForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
        val save = pendingEpubDownloadsSave ?: return@registerForActivityResult
        pendingEpubDownloadsSave = null
        if (granted) save() else toast("未检测到可打开 EPUB 的外部阅读器，需要存储权限才能保存到下载目录")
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
    private var perSeries by mutableStateOf(true)
    private var settingsRevision by mutableIntStateOf(0)
    private var pageJumpOpen by mutableStateOf(false)
    private var pageActionsTarget by mutableStateOf<LongPressPageTarget?>(null)
    private var einkProbeBaselineMarked by mutableStateOf(EinkDeviceProbe.hasBaseline())
    private var einkProbeBusy by mutableStateOf(false)
    private var einkProbeJob: Job? = null

    private enum class Sheet { MODE, ORIENTATION, SETTINGS }
    private data class FreeLoupeHdSlot(
        val bookId: String,
        val pageNumber: Int,
        val half: PageHalf,
        val cropBorders: Boolean,
        val rotation: Int,
        val sourceRegion: Rect?,
        val lutSignature: String?,
    )
    private data class PendingUnlock(val bookId: String, val retry: () -> Unit)
    private data class EpubErrorContext(
        val book: ReaderBook,
        val info: EpubUnsupportedInfo,
        val downloadPath: String?,
        val cachedDownload: DownloadedEpub? = null,
    )

    private val fallbackMode: ReadingMode
        get() = readingDirection.resolve(config, inferredWebtoon, includeSeries = false, bookHint = bookReadingDirectionHint)

    private val effectiveMode: ReadingMode
        get() = readingDirection.resolve(config, inferredWebtoon, bookHint = bookReadingDirectionHint)

    private val colorTabVisible: Boolean
        get() = sheet == Sheet.SETTINGS && selectedTab == ReaderColorTab

    private val displayEffects: ReaderConfigSnapshot?
        get() = (if (colorTabVisible) settingsConfig ?: config else config)?.let(::previewConfig)

    private val chromeVisible: Boolean
        get() = showChrome && !colorTabVisible && status == null

    override fun onCreate(savedInstanceState: Bundle?) {
        ServerHttp.init(this)
        super.onCreate(savedInstanceState)
        val origin = runCatching { ServerOrigin.parse(intent.getStringExtra("origin").orEmpty()) }.getOrNull()
        val local = intent.getBooleanExtra("local", false)
        seriesId = intent.getStringExtra("seriesId").orEmpty()
        val bookId = savedInstanceState?.getString("bookId") ?: intent.getStringExtra("bookId").orEmpty()
        val session = origin?.let { ReaderPreferences.Session(it, local) }
        if (session == null || session.key != intent.getStringExtra("sessionKey") ||
            !session.current() || !validId(seriesId) || !validId(bookId)
        ) {
            super.finish()
            return
        }
        einkMode = BuildConfig.IS_EINK_EDITION || intent.getBooleanExtra("einkMode", false)
        einkDarkMode = if (einkMode) runCatching { readEinkDarkModePref(this) }.getOrDefault(false) else false
        api = ReaderApi(session, AppBootstrapPrefs(this).deviceId())
        ReaderPreferences.cachedIdentity(session)?.let { cached ->
            api.seedIdentity(cached.userId, cached.isAdmin, cached.rolesKnown)
        }
        savedInstanceState?.getString("userId")?.let(api::seedUserId)
        incognito = intent.getBooleanExtra("incognito", false)
        refreshDetail = savedInstanceState?.getBoolean("refreshDetail", false) ?: false
        progress = ReaderProgress(this, api, incognito).apply {
            savedInstanceState?.getString("changedProgress")?.let { raw ->
                restoreSaved(parseSavedProgress(raw))
            }
        }
        onBackPressedDispatcher.addCallback(this, object : OnBackPressedCallback(true) {
            override fun handleOnBackPressed() {
                if (bubbleController?.isOpen == true) {
                    dismissBubblePopup()
                    return
                }
                finish()
            }
        })
        createContent()
        try {
            store = ReaderPageStore(cacheDir, api)
        } catch (_: IOException) {
            showError("无法创建临时图片缓存。")
            return
        }
        if (einkMode) {
            fetchEinkOffloadCapabilitiesAsync()
        }
        val bubbleBudget = BubbleRuntimeBudget.fromContext(this, einkMode)
        val appContext = applicationContext
        val coordinator = BubbleDetectionCoordinator(
            openCachedOnly = { targetBook, targetPage -> store.openCachedOnly(targetBook, targetPage) },
            budget = bubbleBudget,
            einkMode = einkMode,
            loadMicroUNetModel = if (!BuildConfig.IS_EINK_EDITION &&
                !einkMode &&
                bubbleBudget.tier == BubbleBudgetTier.STANDARD
            ) {
                { BubbleDetectorNative.ensureMicroUNetLoadedFromAssets(appContext) }
            } else {
                null
            },
            onCircuitBreakerTripped = { message ->
                readerScope.launch { toast(message) }
            },
        )
        bubbleCoordinator = coordinator
        bubbleController = BubbleSessionController(coordinator, readerScope)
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
                setContent { ReaderTheme(einkMode = einkMode) { ReaderScreenOverlay() } }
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
        val guideVisible = showGuide && sheet == null && pageActionsTarget == null &&
            !pageJumpOpen && activeUnlock == null && status == null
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
            tier = bubbleCoordinator?.budget?.tier,
        )
        val effectiveBubbleCfg = resolveEffectiveBubbleConfig(
            config = snapshot?.bubbleConfig,
            einkMode = einkMode,
            smartBubbleUnavailable = bubbleUnavailableReason != null,
        )
        val freeLoupeActiveForHost = !BuildConfig.IS_EINK_EDITION &&
            !einkMode &&
            effectiveBubbleCfg.isFreeLoupeActive &&
            !showChrome &&
            !colorTab &&
            sheet == null &&
            pageActionsTarget == null &&
            !pageJumpOpen &&
            activeUnlock == null &&
            status == null
        LaunchedEffect(freeLoupeActiveForHost, viewerSpec, currentBook?.id) {
            syncFreeLoupeHost(freeLoupeActiveForHost)
        }
        val bubblePopupState = bubbleController?.popupState?.collectAsState()?.value
        val outlinesVisible = effectiveBubbleCfg.isSmartBubbleActive && effectiveBubbleCfg.showOutlines &&
            bubblePopupState == null && !showChrome && !colorTab && sheet == null && status == null
        val bubbleImageModifier = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
            activeAgslActive && effectConfig != null
        ) {
            val effectiveFilter = resolveEffectiveMangaFilter(effectConfig.mangaFilter, einkMode, compareOriginal)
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
            lastLongPressTargetForBubble != null
        ) {
            {
                val target = lastLongPressTargetForBubble
                dismissBubblePopup()
                if (target != null && !closing && status == null && pendingUnlock == null && sheet == null &&
                    exportingPage?.isActive != true && pendingGallerySave == null && api.session.current()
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
            if (outlinesVisible && bubbleOutlinesDp.isNotEmpty()) {
                ReaderBubbleOutlinesOverlay(bubbleOutlinesDp)
            }
            // 3. Speech-bubble magnifier: default in-place die-cut sticker or classic floating card.
            if (bubblePopupState?.displayStyle == BubbleDisplayStyle.CLASSIC_CARD) {
                ReaderBubbleMagnifierOverlay(
                    state = bubblePopupState,
                    onDismiss = { dismissBubblePopup() },
                    onStepPrevious = { stepBubbleAndAlign(-1) },
                    onStepNext = { stepBubbleAndAlign(1) },
                    onToggleZoom = { bubbleController?.toggleZoomMode() },
                    onBackdropTap = { dismissBubblePopup() },
                    imageModifier = bubbleImageModifier,
                    imageColorFilter = bubbleImageColorFilter,
                    rgbaOverlay = bubbleRgbaOverlay,
                    onOpenPageMenu = bubbleOpenPageMenu,
                )
            } else {
                NaturalBubbleStickerOverlay(
                    state = bubblePopupState,
                    onDismiss = { dismissBubblePopup() },
                    onToggleZoom = { bubbleController?.toggleZoomMode() },
                    onBackdropTap = { dismissBubblePopup() },
                    agslImageModifier = bubbleImageModifier,
                    imageColorFilter = bubbleImageColorFilter,
                    rgbaOverlay = bubbleRgbaOverlay,
                    applyMaskedRgbaOnAgsl = applyMaskedRgbaOnViewportEffect,
                    onBackdropLongPress = if (effectiveBubbleCfg.isSmartBubbleActive &&
                        effectiveBubbleCfg.triggerMode == BubbleTriggerMode.LONG_PRESS_BUBBLE
                    ) {
                        { offset -> handleBubbleBackdropLongPress(offset.x, offset.y) }
                    } else {
                        null
                    },
                )
            }
            if (!BuildConfig.IS_EINK_EDITION && !einkMode && freeLoupeState != null) {
                ReaderFreeLoupeOverlay(
                    state = freeLoupeState,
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
            ReaderTopBar(
                visible, seriesTitle, currentBook?.let { it.title.ifBlank { it.numberLabel } }.orEmpty(),
                incognito, ::finish, if (currentBook != null && !incognito && !einkMode) ::switchToWeb else null,
                Modifier.align(Alignment.TopCenter),
                onPageActions = if (!BuildConfig.IS_EINK_EDITION && !einkMode && currentBook != null && total > 0) {
                    ::openCurrentPageActions
                } else {
                    null
                },
            )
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
                    ReaderBottomBar(
                        crop, { sheet = Sheet.MODE }, { sheet = Sheet.ORIENTATION },
                        ::toggleCrop, {
                            selectedTab = 0
                            sheet = Sheet.SETTINGS
                        },
                        bubbleEnabled = effectiveBubbleCfg.isSmartBubbleActive,
                        onToggleBubble = if (einkMode && bubbleUnavailableReason != null) null else ::toggleBubbleMagnifier,
                        magnifierMode = if (einkMode) null else effectiveBubbleCfg.magnifierMode,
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
                    onSkipNextVolume = if (it.epubUnsupported != null && epubNextBook != null) ::skipUnsupportedEpubToNext else null,
                    onDownloadOrOpenEpub = if (it.epubUnsupported?.canDownload == true) ::downloadOrOpenUnsupportedEpub else null,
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
        val edited = settingsConfig
        val preferences = settings
        if (snapshot != null && edited != null && preferences != null && sheet != null) {
            val controls = remember(preferences, perSeries, settingsRevision) {
                ReaderSettingControls(
                    perSeries, ::changeSettingsScope, preferences::hasOverride, preferences.hasAnySeriesOverride(),
                    ::clearSettingOverride, ::clearAllSettingOverrides, ::changeSetting, ::previewSetting,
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
                        colorPreview = null
                        mangaFilterPreview = null
                        compareOriginal = false
                        applyAppearance()
                    }, ::dismissSheet,
                    showLowBandwidth = !api.session.local || lowBandwidthState != null,
                    lowBandwidthState = lowBandwidthState,
                    savingLowBandwidth = savingLowBandwidth,
                    onLowBandwidthChange = ::changeLowBandwidth,
                    onMarkEinkProbeBaseline = if (einkMode) ::markEinkProbeBaseline else null,
                    onReportEinkProbe = if (einkMode) ::reportEinkProbe else null,
                    einkProbeBaselineMarked = einkProbeBaselineMarked,
                    einkProbeBusy = einkProbeBusy,
                    onMangaFilterChange = ::updateMangaFilter,
                    onMangaFilterPreview = ::previewMangaFilter,
                    onSaveGlobalMangaFilter = ::saveGlobalMangaFilter,
                    onClearSeriesMangaFilter = ::clearSeriesMangaFilter,
                    onImportWebSeriesFilter = if (!einkMode) ::importWebSeriesFilter else null,
                    onCompareOriginalChange = ::updateCompareOriginal,
                    onBubbleConfigChange = { updated -> updateBubbleConfig(updated, perSeries) },
                    onClearSeriesBubbleConfig = ::clearSeriesBubbleConfig,
                    hasBubbleOverride = preferences.hasOverride("bubbleConfig"),
                    bubbleUnavailableReason = resolveBubbleUnavailableReason(
                        einkMode = einkMode,
                        tier = bubbleCoordinator?.budget?.tier,
                    ),
                    einkOffloadCapabilities = if (einkMode) offloadCapabilities else null,
                    onEinkOffloadChange = if (einkMode) { updated -> updateEinkOffload(updated, perSeries) } else null,
                    onClearSeriesEinkOffload = if (einkMode) ::clearSeriesEinkOffload else null,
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
        if (activeUnlock != null) {
            key(activeUnlock) {
                ReaderUnlockDialog(unlockError, verifyingUnlock, ::unlock, ::dismissUnlock)
            }
        }
    }

    private fun openBook(id: String, requestedPage: Int, requestedHalf: PageHalf = PageHalf.FULL) {
        if (closing) return
        dismissUnlock()
        dismissSheet()
        dismissFreeLoupe(releaseCache = true)
        dismissBubblePopup(pageChanged = true)
        bubbleCoordinator?.clearCache()
        pageActionsTarget = null
        pageJumpOpen = false
        opening?.cancel()
        downloadingEpub?.cancel()
        downloadingEpub = null
        pendingEpubDownloadsSave = null
        epubErrorContext = null
        epubNextBook = null
        removeViewer()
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
        status = ReaderStatus("正在打开漫画…", loading = true)
        applyAppearance()
        val retry = { openBook(id, requestedPage, requestedHalf) }
        opening = readerScope.launch {
            var fetchedBook: ReaderBook? = null
            try {
                val (loadedBook, pagesResponse) = coroutineScope {
                    val started = SystemClock.elapsedRealtime()
                    val polling = launch {
                        pollLoadStatus({ if (api.userId != null || api.identified) api.loadStatus(id) else null }) { result ->
                            val loading = status?.takeIf { it.loading } ?: return@pollLoadStatus
                            val elapsed = SystemClock.elapsedRealtime() - started
                            val active = result?.takeIf { it.active }
                            status = loading.copy(
                                progress = loadProgressDisplay(loading.message, result, elapsed),
                                offerLowBandwidth = offerLowBandwidth(
                                    maxOf(active?.bytesTotal ?: 0, active?.bytesLoaded ?: 0),
                                    maxOf(elapsed, active?.elapsedMs ?: 0),
                                ),
                            )
                        }
                    }
                    try {
                        val identifyDeferred = async {
                            if (!api.identified) api.identify()
                        }
                        val seriesDeferred = async {
                            if (settings == null) api.series(seriesId) else null
                        }
                        val rawSettingsDeferred = async {
                            if (settings == null) fetchRawSettings() else null
                        }
                        val accountDeferred = async {
                            if (lowBandwidthState == null) {
                                try {
                                    lowBandwidthState = withTimeoutOrNull(2_500) { api.fetchLowBandwidthState() }
                                    store.lowBandwidth = sessionLowBandwidth || lowBandwidthState?.effective == true
                                    if (store.lowBandwidth) status = status?.copy(offerLowBandwidth = false)
                                } catch (cancel: CancellationException) {
                                    throw cancel
                                } catch (_: Exception) {
                                    // Older or temporarily unavailable account endpoints leave the reader usable.
                                }
                            }
                        }
                        val bookDeferred = async { api.book(id) }
                        val pagesDeferred = async {
                            try {
                                Result.success(api.pages(id))
                            } catch (cancel: CancellationException) {
                                throw cancel
                            } catch (error: Throwable) {
                                Result.failure(error)
                            }
                        }

                        identifyDeferred.await()
                        progress?.replayPersisted()
                        val current = bookDeferred.await()
                        if (current.seriesId != seriesId) throw IOException("Volume does not belong to series")
                        fetchedBook = current
                        val availablePages = pagesDeferred.await().getOrThrow()
                        if (settings == null) {
                            applyConfiguration(checkNotNull(seriesDeferred.await()), rawSettingsDeferred.await())
                        } else {
                            seriesDeferred.await()
                            rawSettingsDeferred.await()
                        }
                        accountDeferred.await()
                        current to availablePages
                    } finally {
                        polling.cancel()
                    }
                }
                val loadedPages = pagesResponse.pages
                if (loadedPages.isEmpty()) {
                    showError("此卷没有可阅读的页面。", retry)
                    return@launch
                }
                if (loadedBook.epubLayout == "unknown") {
                    refreshDetail = true
                }
                val firstVolume = book == null
                progress?.flush()
                book = loadedBook
                pages = loadedPages
                bookReadingDirectionHint = pagesResponse.readingDirectionHint ?: loadedBook.readingDirectionHint
                page = (if (requestedPage <= 0) loadedBook.resumePage else requestedPage).coerceIn(1, loadedPages.size)
                pageHalf = requestedHalf
                pageFinished = requestedHalf == PageHalf.FULL
                if (firstVolume && !incognito && settings?.webDefault() == true) {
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
                loadNeighbors(loadedBook)
                applyAppearance()
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (error: ReaderHttpError) {
                val epubInfo = error.epubUnsupported
                if (epubInfo != null) {
                    val targetBook = fetchedBook ?: ReaderBook(id, seriesId, "", "", 1)
                    showEpubUnsupported(targetBook, epubInfo)
                } else if (error.archiveLocked) {
                    val retryUnlock = { requestUnlock(id, error.code == "ARCHIVE_PASSWORD_INVALID", retry) }
                    showError("此卷需要解压密码。", retryUnlock)
                    retryUnlock()
                } else {
                    showError(errorText(error), if (error.status in SESSION_ERRORS) null else retry)
                }
            } catch (_: Exception) {
                showError("无法打开此卷，请检查连接后重试。", retry)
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
                toast("无法保存省流设置，请重试。")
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

    private suspend fun fetchRawSettings(): JSONObject? = try {
        api.settings()
    } catch (cancel: CancellationException) {
        throw cancel
    } catch (error: ReaderHttpError) {
        when {
            error.status == 400 -> JSONObject()
            error.status in SESSION_ERRORS -> throw error
            else -> null
        }
    } catch (_: Exception) {
        null
    }

    private suspend fun applyConfiguration(series: ReaderSeries, rawSettings: JSONObject?) {
        val metadata = series.data.optJSONObject("metadata") ?: JSONObject()
        seriesTitle = metadata.optString("title").ifBlank { series.data.optString("name") }
        readingDirection = SeriesReadingDirection.fromMetadata(
            metadata = metadata,
            explicitDirectionSupported = series.explicitDirectionSupported,
            readingDirectionLock = series.readingDirectionLock,
        )

        val preferences = NativeReaderSettings(
            api = api,
            seriesId = seriesId,
            einkMode = einkMode,
            localEinkOffloadFallback = if (einkMode) readEinkOffloadConfigPref(this) else null,
        )
        if (rawSettings != null) {
            preferences.loadFrom(rawSettings)
            if (einkMode) {
                writeEinkOffloadConfigPref(this, preferences.snapshot(perSeriesView = false).einkOffload)
            }
        }
        settings = preferences
        refreshSettings()
    }

    private fun fetchEinkOffloadCapabilitiesAsync() {
        if (!einkMode || closing || offloadCapabilitiesJob?.isActive == true) return
        offloadCapabilitiesResolved = false
        offloadCapabilitiesJob = readerScope.launch {
            val caps = try {
                api.fetchEinkOffloadCapabilities()
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (_: Exception) {
                null
            }
            if (closing || isDestroyed || !api.session.current()) return@launch
            offloadCapabilitiesResolved = true
            val changed = offloadCapabilities != caps
            if (changed) {
                offloadCapabilities = caps
                if (status == null && book != null) {
                    applyAppearance()
                    renderViewer()
                }
            }
            if (status == null && book != null && resumed && ready && selectedPage == page) {
                inspectWebtoon()
                if (changed || prefetch == null) {
                    prefetchNext()
                }
            }
        }
    }

    private fun inspectWebtoon() {
        val current = book ?: return
        if (!resumed || !ready || selectedPage != page || inspectedWebtoon ||
            !readingDirection.detectWebtoon(config, bookReadingDirectionHint) || inspecting?.isActive == true
        ) return
        if (einkMode &&
            config?.einkOffload?.enabled == true &&
            offloadCapabilities == null &&
            !offloadCapabilitiesResolved &&
            offloadCapabilitiesJob?.isActive == true
        ) return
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
                        val sibling = api.sibling(current, forward)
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
            if (nextKnown) next?.title else "下一卷"
        } else {
            if (previousKnown) previous?.title else "上一卷"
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
                val sibling = if (known) (if (forward) next else previous) else api.sibling(current, forward)
                setNeighbor(forward, sibling)
                if (sibling == null) {
                    toast(if (forward) "已到最后一卷" else "已到第一卷")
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
        val effectiveFilter = resolveEffectiveMangaFilter(effects.mangaFilter, einkMode, compareOriginal)
        val activeSpatial = effectiveFilter.spatialSpec()
        val activeOffload = EinkOffloadViewerSpec.fromReaderConfig(
            einkMode = einkMode,
            config = effects,
            capabilities = offloadCapabilities,
            compareOriginal = compareOriginal,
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
                syncFreeLoupeHost()
            } else {
                scope.cancel()
                created.recycle()
            }
        }
    }

    private fun removeViewer() {
        dismissFreeLoupe(releaseCache = true)
        dismissBubblePopup(pageChanged = true)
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
        cancelPageBackground()
    }

    private fun cancelPageBackground() {
        prefetch?.cancel()
        prefetch = null
        inspecting?.cancel()
        inspecting = null
    }

    override fun viewed(page: Int, pageFinished: Boolean, half: PageHalf) {
        val current = book ?: return
        if (closing || status != null || page !in 1..pages.size) return
        selected(page)
        if (ready && this.page == page && this.pageFinished == pageFinished && pageHalf == half) {
            if (resumed && prefetch == null) {
                inspectWebtoon()
                prefetchNext()
            }
            return
        }
        val shouldPrefetch = !ready || this.page != page || prefetch == null
        val turned = ready && this.page != page
        this.page = page
        pageHalf = half
        this.pageFinished = pageFinished
        ready = true
        if (turned) {
            dismissFreeLoupe(releaseCache = true)
            dismissBubblePopup(pageChanged = true)
        }
        refreshBubbleOutlines()
        if (resumed) {
            val instantPager = !effectiveMode.isWebtoonType &&
                viewerSpec?.instantPageTurns(EinkWaterRipple.process.isSupported) == true
            if (turned && !einkMode && !instantPager && shouldRefreshOnPageTurn()) refreshAfterPageTurn()
            progress?.viewed(current, page, pages.size, pageFinished)
            if (shouldPrefetch) {
                inspectWebtoon()
                prefetchNext()
            }
        }
    }

    private fun prefetchNext() {
        val current = book ?: return
        val activeViewer = viewer
        prefetch?.cancel()
        if (einkMode &&
            config?.einkOffload?.enabled == true &&
            offloadCapabilities == null &&
            !offloadCapabilitiesResolved &&
            offloadCapabilitiesJob?.isActive == true
        ) {
            prefetch = null
            return
        }
        val upcoming = selectPrefetchPages(pages, page, activeViewer?.adjacentPreloadedPages.orEmpty())
        if (upcoming.isEmpty()) {
            prefetch = null
            return
        }
        prefetch = readerScope.launch {
            for (entry in upcoming) {
                try {
                    val offloadReqs = if (einkMode) {
                        activeViewer?.offloadRequestsForPrefetch(entry).orEmpty()
                    } else {
                        emptyList()
                    }
                    if (offloadReqs.isNotEmpty()) {
                        for (req in offloadReqs) {
                            store.prefetchWithOffload(current, entry, req)
                        }
                    } else {
                        store.prefetch(current, entry)
                    }
                } catch (cancel: CancellationException) {
                    throw cancel
                } catch (_: Exception) {
                    break
                }
            }
        }
    }

    private fun seek(target: Int) {
        if (!closing && status == null && target in 1..pages.size) {
            dismissFreeLoupe(releaseCache = true)
            dismissBubblePopup(pageChanged = true)
            cancelPageBackground()
            viewer?.seek(target)
        }
    }

    override fun tap(x: Float, y: Float) {
        val snapshot = config ?: return
        val current = viewer ?: return
        if (closing || status != null || pendingUnlock != null) return

        val bubbleCtrl = bubbleController
        val bubbleUnavailable = resolveBubbleUnavailableReason(einkMode, bubbleCoordinator?.budget?.tier) != null
        val bubbleCfg = resolveEffectiveBubbleConfig(snapshot.bubbleConfig, einkMode, bubbleUnavailable)
        if (bubbleCtrl != null && bubbleCtrl.isOpen) {
            dismissBubblePopup()
            return
        }
        if (bubbleCtrl != null &&
            bubbleCfg.isSmartBubbleActive &&
            bubbleCfg.triggerMode == BubbleTriggerMode.TAP_WHEN_ENABLED &&
            !showChrome &&
            !colorTabVisible &&
            sheet == null &&
            pageActionsTarget == null &&
            !pageJumpOpen
        ) {
            if (bubbleCtrl.isCircuitBroken) {
                bubbleCoordinator?.notifyCircuitBrokenIfNeeded()
            } else {
                val vx = x * current.view.width
                val vy = y * current.view.height
                val pageHit = current.hitTestBubblePage(vx, vy)
                val currentBook = book
                if (pageHit != null && !pageHit.isManuallyZoomed && currentBook != null) {
                    bubbleGestureJob?.cancel()
                    bubbleGestureJob = readerScope.launch {
                        val tapHit = buildBubbleTapHit(current, currentBook, pageHit)
                        if (tapHit == null) {
                            dispatchNormalTap(snapshot, current, x, y)
                            return@launch
                        }
                        val consumed = bubbleCtrl.onSingleTap(
                            hit = tapHit,
                            config = bubbleCfg,
                            hudVisible = showChrome || colorTabVisible,
                        )
                        if (consumed) {
                            lastLongPressTargetForBubble = null
                            alignActiveBubbleToViewport(current)
                        } else {
                            if (!bubbleCtrl.isOpen) releaseFallbackBubbleBitmap()
                            dispatchNormalTap(snapshot, current, x, y)
                        }
                    }
                    return
                }
            }
        }
        dispatchNormalTap(snapshot, current, x, y)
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
            dismissFreeLoupe(releaseCache = false)
            dismissBubblePopup()
        }
        syncFreeLoupeHost()
        applyAppearance()
    }

    private fun openCurrentPageActions() {
        if (closing || status != null || pendingUnlock != null || sheet != null ||
            exportingPage?.isActive == true || pendingGallerySave != null || !api.session.current()
        ) return
        if (pages.isEmpty()) return
        dismissFreeLoupe(releaseCache = false)
        dismissBubblePopup()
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
        val snapshot = config
        val current = viewer
        val currentBook = book
        val bubbleCtrl = bubbleController
        val bubbleUnavailable = resolveBubbleUnavailableReason(einkMode, bubbleCoordinator?.budget?.tier) != null
        val route = resolvePageLongPressRoute(snapshot?.bubbleConfig, einkMode, bubbleUnavailable)
        if (route == PageLongPressRoute.IGNORED_FREE_LOUPE) {
            return
        }
        val bubbleCfg = resolveEffectiveBubbleConfig(snapshot?.bubbleConfig, einkMode, bubbleUnavailable)
        if (route == PageLongPressRoute.SMART_BUBBLE_LONG_PRESS &&
            bubbleCtrl != null &&
            current != null &&
            currentBook != null &&
            target.viewportX.isFinite() &&
            target.viewportY.isFinite()
        ) {
            if (bubbleCtrl.isCircuitBroken) {
                bubbleCoordinator?.notifyCircuitBrokenIfNeeded()
            } else {
                val pageHit = current.hitTestBubblePage(target.viewportX, target.viewportY)
                if (pageHit != null) {
                    bubbleGestureJob?.cancel()
                    bubbleGestureJob = readerScope.launch {
                        val tapHit = buildBubbleTapHit(current, currentBook, pageHit)
                        if (tapHit == null) {
                            pageActionsTarget = target
                            return@launch
                        }
                        val consumed = bubbleCtrl.onLongPress(tapHit, bubbleCfg)
                        if (consumed) {
                            lastLongPressTargetForBubble = target
                            alignActiveBubbleToViewport(current)
                        } else {
                            if (!bubbleCtrl.isOpen) releaseFallbackBubbleBitmap()
                            pageActionsTarget = target
                        }
                    }
                    return
                }
            }
        }
        pageActionsTarget = target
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
                if (action == ReaderPageAction.COVER) {
                    PageActionsHelper.setAsBookCover(api, store, current, entry, half, crop)
                    toast("已设为本卷封面")
                    return@launch
                }
                val exported = store.exportImage(current, entry, half, crop)
                if (!api.session.current() || closing) return@launch
                val name = "${current.title} - ${entry.number}"
                when (action) {
                    ReaderPageAction.SAVE -> {
                        PageActionsHelper.saveToGallery(this@NativeReaderActivity, exported, name)
                        toast("已保存到系统相册")
                    }
                    ReaderPageAction.SHARE -> {
                        startActivity(PageActionsHelper.shareImage(this@NativeReaderActivity, exported, name))
                    }
                    ReaderPageAction.COPY -> {
                        PageActionsHelper.copyToClipboard(this@NativeReaderActivity, exported, name)
                        toast("已复制图片到剪贴板")
                    }
                    ReaderPageAction.COVER -> Unit // Handled by the cover-specific export above.
                }
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (error: Exception) {
                toast(if (error is ReaderHttpError) errorText(error) else "${action.label}失败，请重试。")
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
            showEpubUnsupported(current, error.epubUnsupported!!)
        } else if (error is ReaderHttpError && error.archiveLocked) {
            val retryUnlock = {
                requestUnlock(current.id, error.code == "ARCHIVE_PASSWORD_INVALID") { recoverViewer() }
            }
            showError("此卷需要解压密码。", retryUnlock)
            retryUnlock()
        } else if (error is ReaderHttpError && error.status in SESSION_ERRORS) {
            removeViewer()
            showError(errorText(error))
        }
    }

    private fun showEpubUnsupported(targetBook: ReaderBook, info: EpubUnsupportedInfo) {
        cancelPageBackground()
        stopFlash()
        neighbors?.cancel()
        downloadingEpub?.cancel()
        downloadingEpub = null
        pendingEpubDownloadsSave = null
        sheet = null
        colorPreview = null
        mangaFilterPreview = null
        compareOriginal = false
        dismissFreeLoupe(releaseCache = true)
        dismissBubblePopup(pageChanged = true)
        pageActionsTarget = null
        pageJumpOpen = false
        progress?.flush()
        book = targetBook
        pages = emptyList()
        previous = null
        next = null
        previousKnown = false
        nextKnown = false
        bookReadingDirectionHint = null
        refreshDetail = true
        viewport.visibility = View.INVISIBLE

        val downloadPath = info.fileDownloadPath ?: targetBook.fileDownloadPath
        val displayTitle = targetBook.title.ifBlank { targetBook.fileName }
        epubErrorContext = EpubErrorContext(targetBook, info, downloadPath)
        epubNextBook = null
        status = ReaderStatus(
            message = info.code.wireCode,
            loading = false,
            retry = null,
            epubUnsupported = EpubUnsupportedUiState(
                code = info.code,
                bookTitle = displayTitle,
                canDownload = downloadPath != null,
            ),
        )
        applyAppearance()

        neighbors = readerScope.launch {
            val nextVolume = try {
                api.sibling(targetBook, next = true)
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (_: Exception) {
                null
            }
            if (!closing && openingBookId == targetBook.id && epubErrorContext?.book?.id == targetBook.id) {
                next = nextVolume
                nextKnown = true
                epubNextBook = nextVolume
                updateEpubUnsupportedUi(targetBook.id) { currentUi ->
                    currentUi.copy(nextBookTitle = nextVolume?.title?.ifBlank { nextVolume.fileName })
                }
            }
        }
    }

    private fun updateEpubUnsupportedUi(
        bookId: String,
        transform: (EpubUnsupportedUiState) -> EpubUnsupportedUiState,
    ) {
        if (closing || epubErrorContext?.book?.id != bookId) return
        val current = status ?: return
        val ui = current.epubUnsupported ?: return
        status = current.copy(epubUnsupported = transform(ui))
    }

    private fun skipUnsupportedEpubToNext() {
        val nextVolume = epubNextBook ?: return
        if (closing || downloadingEpub?.isActive == true) return
        openBook(nextVolume.id, 1)
    }

    private fun downloadOrOpenUnsupportedEpub() {
        val ctx = epubErrorContext ?: return
        val downloadPath = ctx.downloadPath ?: return
        if (closing || downloadingEpub?.isActive == true || !api.session.current()) return
        val cached = ctx.cachedDownload
        if (cached != null && cached.file.isFile && cached.file.length() > 0) {
            downloadingEpub = readerScope.launch {
                openOrSaveDownloadedEpub(ctx.book.id, cached)
            }
            return
        }
        updateEpubUnsupportedUi(ctx.book.id) {
            it.copy(downloading = true, downloadProgress = "正在下载 EPUB…")
        }
        downloadingEpub = readerScope.launch {
            try {
                val fallbackName = ctx.book.fileName.ifBlank { ctx.book.title.ifBlank { ctx.book.id } }
                val downloaded = EpubExportHelper.downloadToShareCache(
                    this@NativeReaderActivity,
                    api,
                    downloadPath,
                    fallbackName,
                ) { loaded, total ->
                    val label = EpubExportHelper.formatDownloadProgress(loaded, total)
                    readerScope.launch {
                        updateEpubUnsupportedUi(ctx.book.id) { currentUi ->
                            if (currentUi.downloading) currentUi.copy(downloadProgress = label) else currentUi
                        }
                    }
                }
                if (closing || !api.session.current() || epubErrorContext?.book?.id != ctx.book.id) {
                    if (!api.session.current()) downloaded.file.delete()
                    return@launch
                }
                epubErrorContext = ctx.copy(cachedDownload = downloaded)
                updateEpubUnsupportedUi(ctx.book.id) { it.copy(downloading = false, downloadProgress = null) }
                openOrSaveDownloadedEpub(ctx.book.id, downloaded)
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (error: Exception) {
                toast(if (error is ReaderHttpError) errorText(error) else "下载 EPUB 失败，请重试。")
            } finally {
                updateEpubUnsupportedUi(ctx.book.id) { it.copy(downloading = false, downloadProgress = null) }
            }
        }
    }

    private suspend fun openOrSaveDownloadedEpub(bookId: String, downloaded: DownloadedEpub) {
        if (closing || !api.session.current() || epubErrorContext?.book?.id != bookId) return
        if (EpubExportHelper.launchExternalViewer(this, downloaded)) return
        if (Build.VERSION.SDK_INT <= Build.VERSION_CODES.P &&
            ContextCompat.checkSelfPermission(this, Manifest.permission.WRITE_EXTERNAL_STORAGE) !=
                PackageManager.PERMISSION_GRANTED
        ) {
            pendingEpubDownloadsSave = {
                downloadingEpub = readerScope.launch {
                    saveDownloadedEpubToDownloads(bookId, downloaded)
                }
            }
            epubStoragePermission.launch(Manifest.permission.WRITE_EXTERNAL_STORAGE)
        } else {
            saveDownloadedEpubToDownloads(bookId, downloaded)
        }
    }

    private suspend fun saveDownloadedEpubToDownloads(bookId: String, downloaded: DownloadedEpub) {
        if (closing || !api.session.current() || epubErrorContext?.book?.id != bookId) return
        try {
            EpubExportHelper.saveToDownloads(this@NativeReaderActivity, downloaded)
            toast("未检测到电子书阅读器，已保存到「下载/MangaAlpha」")
        } catch (cancel: CancellationException) {
            throw cancel
        } catch (_: Exception) {
            toast("未检测到可打开 EPUB 的外部阅读器，请安装电子书阅读器或通过 Kobo 无线同步阅读")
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
        colorPreview = null
        mangaFilterPreview = null
        compareOriginal = false
        dismissFreeLoupe(releaseCache = true)
        dismissBubblePopup(pageChanged = true)
        pageActionsTarget = null
        pageJumpOpen = false
        viewport.visibility = View.INVISIBLE
        status = ReaderStatus(message, retry = retry)
        applyAppearance()
    }

    private fun requestUnlock(id: String, invalid: Boolean, retry: () -> Unit) {
        if (pendingUnlock != null || closing) return
        pendingUnlock = PendingUnlock(id, retry)
        unlockError = if (invalid) "密码不正确，请重试" else null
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
                unlockError = if (error is ReaderHttpError && error.archiveLocked) "密码不正确，请重试" else errorText(error)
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
                EpubUnsupportedCode.REFLOW -> "该文件为文字排版型 EPUB，不支持按漫画页面阅读。"
                EpubUnsupportedCode.DRM -> "该 EPUB 文件受 DRM 加密保护，暂不支持解析阅读。"
                EpubUnsupportedCode.INVALID -> "无法解析该 EPUB 文件。"
            }
        }
        return when (httpError?.status) {
            401, 409 -> "登录账号已更改或会话已过期，请返回书架重新打开。"
            403 -> "当前账号没有操作权限。"
            404 -> "此卷不存在或当前账号无法访问。"
            else -> "请求失败，请检查连接后重试。"
        }
    }

    private fun refreshSettings() {
        val preferences = settings ?: return
        val old = config
        val updated = preferences.snapshot()
        val previousMode = effectiveMode
        if (old?.background != updated.background) detectedBackground = null
        config = updated
        settingsConfig = preferences.snapshot(perSeriesView = perSeries)
        settingsRevision++
        val webtoon = effectiveMode.isWebtoonType
        val tapSettingsChanged = old?.let {
            previousMode != effectiveMode ||
                (if (webtoon) it.webtoonTapLayout != updated.webtoonTapLayout || it.webtoonTapInvert != updated.webtoonTapInvert
                else it.pagerTapLayout != updated.pagerTapLayout || it.pagerTapInvert != updated.pagerTapInvert)
        } ?: true
        val tapLayout = if (webtoon) updated.webtoonTapLayout else updated.pagerTapLayout
        if (updated.showTapZonesOverlay && tapLayout != TapLayout.DISABLED) {
            if (old?.showTapZonesOverlay != true || tapSettingsChanged) showGuide = true
        } else {
            showGuide = false
        }
        if (old == null || old.flashOnPageChange != updated.flashOnPageChange ||
            old.flashEveryPages != updated.flashEveryPages || old.flashColor != updated.flashColor ||
            old.flashDurationMillis != updated.flashDurationMillis
        ) stopFlash()
        if (!readingDirection.detectWebtoon(updated, bookReadingDirectionHint)) {
            inspecting?.cancel()
            inspecting = null
        }
        val bubbleUnavailable = resolveBubbleUnavailableReason(einkMode, bubbleCoordinator?.budget?.tier) != null
        val effectiveBubbleCfg = resolveEffectiveBubbleConfig(updated.bubbleConfig, einkMode, bubbleUnavailable)
        bubbleController?.onConfigChanged(effectiveBubbleCfg)
        if (!effectiveBubbleCfg.isFreeLoupeActive || einkMode) {
            dismissFreeLoupe(releaseCache = true)
        }
        if (effectiveBubbleCfg.isSmartBubbleActive &&
            effectiveBubbleCfg.displayStyle == BubbleDisplayStyle.NATURAL_STICKER &&
            bubbleCoordinator?.shouldUseMicroUNet() == true
        ) {
            readerScope.launch { bubbleCoordinator?.ensureMicroUNetLoadedIfEligible() }
        }
        refreshBubbleOutlines()
        applyAppearance()
        renderViewer()
        syncFreeLoupeHost()
        inspectWebtoon()
    }

    private fun changeSettingsScope(useSeries: Boolean) {
        perSeries = useSeries
        colorPreview = null
        mangaFilterPreview = null
        compareOriginal = false
        settingsConfig = settings?.snapshot(perSeriesView = perSeries)
        applyAppearance()
    }

    private fun changeSetting(field: String, value: Any, useSeries: Boolean) {
        colorPreview = null
        if (closing || !api.session.current()) return
        settings?.update(field, value, useSeries, ::settingsSyncError)
        if (field == "downsampleFilter") {
            val legacy = (value as? String)?.let { name -> DownsampleFilter.entries.find { it.name == name } }
            if (legacy != null) {
                val base = settings?.snapshot(perSeriesView = useSeries)?.mangaFilter ?: ReaderMangaFilter.DEFAULT
                val synced = base.copy(antiMoire = migrateLegacyDownsampleFilter(legacy))
                if (useSeries) settings?.updateSeriesMangaFilter(synced, ::settingsSyncError)
                else settings?.saveGlobalMangaFilter(synced, ::settingsSyncError)
            }
        }
        refreshSettings()
    }

    private fun clearSettingOverride(field: String) {
        if (closing || !api.session.current()) return
        colorPreview = null
        mangaFilterPreview = null
        settings?.clearSeriesOverride(field, ::settingsSyncError)
        refreshSettings()
    }

    private fun clearAllSettingOverrides() {
        if (closing || !api.session.current()) return
        colorPreview = null
        mangaFilterPreview = null
        compareOriginal = false
        settings?.clearAllSeriesOverrides(::settingsSyncError)
        refreshSettings()
    }

    private fun updateMangaFilter(filter: ReaderMangaFilter) {
        if (closing || !api.session.current()) return
        mangaFilterPreview = null
        val sanitized = resolveEffectiveMangaFilter(filter, einkMode, compareOriginal = false)
        if (perSeries) settings?.updateSeriesMangaFilter(sanitized, ::settingsSyncError)
        else settings?.saveGlobalMangaFilter(sanitized, ::settingsSyncError)
        refreshSettings()
    }

    private fun previewMangaFilter(filter: ReaderMangaFilter?) {
        if (closing) return
        mangaFilterPreview = filter?.let { resolveEffectiveMangaFilter(it, einkMode, compareOriginal = false) }
        applyAppearance()
    }

    private fun saveGlobalMangaFilter(filter: ReaderMangaFilter) {
        if (closing || !api.session.current()) return
        mangaFilterPreview = null
        val sanitized = resolveEffectiveMangaFilter(filter, einkMode, compareOriginal = false)
        settings?.saveGlobalMangaFilter(sanitized, ::settingsSyncError)
        refreshSettings()
        toast("已设为全局默认滤镜")
    }

    private fun clearSeriesMangaFilter() {
        if (closing || !api.session.current()) return
        mangaFilterPreview = null
        settings?.clearSeriesMangaFilter(::settingsSyncError)
        refreshSettings()
        toast("已清除本系列滤镜覆盖")
    }

    private fun importWebSeriesFilter() {
        if (einkMode || closing || !api.session.current()) return
        val imported = settings?.importWebSeriesMangaFilter(::settingsSyncError) ?: return
        mangaFilterPreview = null
        refreshSettings()
        if (imported.hasActiveFilter()) toast("已复制网页端本系列滤镜")
        else toast("已复制网页端本系列滤镜（原图）")
    }

    private fun updateCompareOriginal(active: Boolean) {
        if (compareOriginal == active) return
        compareOriginal = active
        applyAppearance()
    }

    private fun toggleBubbleMagnifier() {
        val snapshot = config ?: return
        if (closing || !api.session.current()) return
        val unavailableReason = resolveBubbleUnavailableReason(
            einkMode = einkMode,
            tier = bubbleCoordinator?.budget?.tier,
        )
        if (einkMode && unavailableReason != null) {
            toast(unavailableReason)
            return
        }
        val smartBubbleAvailable = unavailableReason == null && bubbleCoordinator?.isCircuitBroken != true
        val currentMode = resolveEffectiveBubbleConfig(
            config = snapshot.bubbleConfig,
            einkMode = einkMode,
            smartBubbleUnavailable = unavailableReason != null,
        ).magnifierMode
        val nextMode = nextToolbarMagnifierMode(
            current = currentMode,
            einkMode = einkMode,
            smartBubbleAvailable = smartBubbleAvailable,
        )
        if (einkMode && nextMode == MagnifierMode.SMART_BUBBLE && bubbleCoordinator?.isCircuitBroken == true) {
            bubbleCoordinator?.notifyCircuitBrokenIfNeeded()
            return
        }
        val updated = snapshot.bubbleConfig.withMagnifierMode(nextMode)
        updateBubbleConfig(updated, useSeries = perSeries || settings?.hasOverride("bubbleConfig") == true)
        toast(
            when (nextMode) {
                MagnifierMode.OFF -> if (einkMode) "已关闭气泡放大" else "已关闭局部放大"
                MagnifierMode.SMART_BUBBLE -> if (einkMode) "已开启气泡放大" else "已切换：智能气泡放大"
                MagnifierMode.FREE_LOUPE -> "已切换：普通局部放大镜（长按拖动放大）"
            },
        )
    }

    private fun syncFreeLoupeHost(explicitAllow: Boolean? = null) {
        val currentViewer = viewer as? FreeLoupeGestureHost ?: return
        val allow = explicitAllow ?: (
            !BuildConfig.IS_EINK_EDITION &&
                !einkMode &&
                !closing &&
                status == null &&
                pendingUnlock == null &&
                sheet == null &&
                pageActionsTarget == null &&
                !pageJumpOpen &&
                !showChrome &&
                !colorTabVisible &&
                config?.bubbleConfig?.isFreeLoupeActive == true
            )
        if (!allow) {
            currentViewer.setFreeLoupeGesture(false, null)
            dismissFreeLoupe(releaseCache = false)
        } else {
            currentViewer.setFreeLoupeGesture(true, freeLoupeListener)
        }
    }

    private fun handleFreeLoupeSample(sample: ViewerFreeLoupeSample) {
        if (BuildConfig.IS_EINK_EDITION || einkMode || closing || status != null) {
            dismissFreeLoupe(releaseCache = true)
            return
        }
        val snapshot = config ?: return
        if (!snapshot.bubbleConfig.isFreeLoupeActive) {
            dismissFreeLoupe(releaseCache = true)
            return
        }
        val current = viewer ?: return
        val currentBook = book ?: return
        val offset = childToAncestorPoint(current.view, root, 0f, 0f) ?: android.graphics.PointF(0f, 0f)
        val touchXPx = sample.viewportX + offset.x
        val touchYPx = sample.viewportY + offset.y
        if (freeLoupeState == null) {
            activeFreeLoupeSessionId = ++freeLoupeSessionCounter
        }
        val sessionId = activeFreeLoupeSessionId
        val slot = FreeLoupeHdSlot(
            bookId = currentBook.id,
            pageNumber = sample.page.number,
            half = sample.half,
            cropBorders = viewerSpec?.cropBorders == true,
            rotation = sample.rotation,
            sourceRegion = sample.sourceRegion?.let(::Rect),
            lutSignature = activeColorLut?.signature,
        )
        val cachedHd = if (freeLoupeHdSlot == slot) {
            freeLoupeHdBitmap?.takeUnless { it.isOwnerReleased }
        } else {
            null
        }
        val resolvedBitmap = cachedHd ?: sample.displayBitmap
        val resolvedIsColored = when {
            cachedHd != null -> activeColorLut != null
            sample.displayBitmap != null -> sample.displayBitmapIsColored
            else -> sample.displayBitmapIsColored
        }
        val background = snapshot.background.let {
            if (it == ReaderBackground.AUTO) detectedBackground ?: it.fallbackColor(resources.configuration)
            else it.fallbackColor(resources.configuration)
        }
        freeLoupeState = FreeLoupeState(
            sessionId = sessionId,
            touchXPx = touchXPx,
            touchYPx = touchYPx,
            normX = sample.normX,
            normY = sample.normY,
            effectiveWidth = sample.effectiveSize.width,
            effectiveHeight = sample.effectiveSize.height,
            contentScale = sample.contentScale,
            zoom = snapshot.bubbleConfig.effectiveFreeLoupeZoom,
            viewportWidthPx = root.width.coerceAtLeast(1),
            viewportHeightPx = root.height.coerceAtLeast(1),
            safeLeftPx = lastSafeInsets.left,
            safeTopPx = lastSafeInsets.top,
            safeRightPx = lastSafeInsets.right,
            safeBottomPx = lastSafeInsets.bottom,
            bitmap = resolvedBitmap,
            bitmapIsColored = resolvedIsColored,
            stripTiles = if (resolvedBitmap == null) sample.stripTiles else emptyList(),
            pageBackgroundColor = background,
        )

        // When no strip tiles are present (Paged mode) and either spatialBase is absent
        // or the source image is substantially sharper than the display base, decode a single
        // cached local bitmap via openCachedOnly (strictly zero network requests) for crisp 60fps panning.
        val needsCachedHd = sample.stripTiles.isEmpty() && cachedHd == null && (
            sample.displayBitmap == null ||
                sample.effectiveSize.width > (sample.displayBitmap.width * 1.25f)
            )
        if (needsCachedHd && freeLoupeDecodingSlot != slot) {
            scheduleFreeLoupeCachedDecode(currentBook, sample, slot, sessionId)
        }
    }

    private fun scheduleFreeLoupeCachedDecode(
        targetBook: ReaderBook,
        sample: ViewerFreeLoupeSample,
        slot: FreeLoupeHdSlot,
        sessionId: Long,
    ) {
        freeLoupeDecodeJob?.cancel()
        freeLoupeDecodingSlot = slot
        val lutSnapshot = activeColorLut
        freeLoupeDecodeJob = readerScope.launch {
            try {
                val decoded = decodeCachedFreeLoupeBitmap(
                    targetBook = targetBook,
                    page = sample.page,
                    sourceRegion = slot.sourceRegion,
                    cropBorders = slot.cropBorders,
                    rotation = slot.rotation,
                    colorLut = lutSnapshot,
                )
                if (closing || isDestroyed) {
                    decoded?.releaseOwner()
                    return@launch
                }
                if (decoded != null) {
                    releaseFreeLoupeHdBitmap()
                    freeLoupeHdBitmap = decoded
                    freeLoupeHdSlot = slot
                    val currentState = freeLoupeState
                    if (currentState != null && currentState.sessionId == sessionId) {
                        freeLoupeState = currentState.copy(
                            bitmap = decoded,
                            bitmapIsColored = lutSnapshot != null,
                            stripTiles = emptyList(),
                        )
                    }
                }
            } catch (cancel: CancellationException) {
                throw cancel
            } finally {
                if (freeLoupeDecodingSlot == slot) {
                    freeLoupeDecodingSlot = null
                }
            }
        }
    }

    private suspend fun decodeCachedFreeLoupeBitmap(
        targetBook: ReaderBook,
        page: ReaderPage,
        sourceRegion: Rect?,
        cropBorders: Boolean,
        rotation: Int,
        colorLut: PrecomputedColorLut?,
    ): RetainedBitmap? = withContext(Dispatchers.IO) {
        val stream = store.openCachedOnly(targetBook, page) ?: return@withContext null
        try {
            stream.use { input ->
                val decoder = ImageDecoder.newInstance(input, cropBorders && sourceRegion == null)
                    ?: return@withContext null
                try {
                    if (decoder.width <= 0 || decoder.height <= 0) return@withContext null
                    val bounds = sourceRegion?.let { r ->
                        Rect(
                            r.left.coerceIn(0, decoder.width - 1),
                            r.top.coerceIn(0, decoder.height - 1),
                            r.right.coerceIn(1, decoder.width),
                            r.bottom.coerceIn(1, decoder.height),
                        )
                    } ?: Rect(0, 0, decoder.width, decoder.height)
                    if (bounds.isEmpty) return@withContext null
                    var sampleSize = 1
                    val maxPixels = FREE_LOUPE_HD_MAX_PIXELS
                    while (
                        sampleSize < (1 shl 20) &&
                        bounds.width() / (sampleSize * 2) > 0 &&
                        bounds.height() / (sampleSize * 2) > 0 &&
                        (
                            max(bounds.width() / sampleSize, bounds.height() / sampleSize) > FREE_LOUPE_HD_MAX_SIDE ||
                                (bounds.width() / sampleSize).toLong() * (bounds.height() / sampleSize).toLong() > maxPixels
                            )
                    ) {
                        sampleSize *= 2
                    }
                    val raw = decoder.decode(bounds, sampleSize) ?: return@withContext null
                    val rot = ((rotation % 360) + 360) % 360
                    val oriented = if (rot == 0) {
                        raw
                    } else {
                        val matrix = Matrix().apply { setRotate(rot.toFloat()) }
                        try {
                            Bitmap.createBitmap(raw, 0, 0, raw.width, raw.height, matrix, false)
                        } finally {
                            if (!raw.isRecycled) raw.recycle()
                        }
                    }
                    val finalBitmap = if (colorLut != null && !colorLut.isIdentity) {
                        if (oriented.isMutable && oriented.config == Bitmap.Config.ARGB_8888) {
                            colorLut.applyInPlace(oriented)
                            oriented
                        } else {
                            val copy = colorLut.createColoredCopy(oriented)
                            if (!oriented.isRecycled) oriented.recycle()
                            copy ?: return@withContext null
                        }
                    } else {
                        oriented
                    }
                    RetainedBitmap(finalBitmap)
                } finally {
                    decoder.recycle()
                }
            }
        } catch (cancel: CancellationException) {
            throw cancel
        } catch (_: Throwable) {
            null
        }
    }

    private fun releaseFreeLoupeHdBitmap() {
        freeLoupeHdBitmap?.releaseOwner()
        freeLoupeHdBitmap = null
        freeLoupeHdSlot = null
    }

    private fun dismissFreeLoupe(releaseCache: Boolean = false) {
        freeLoupeState = null
        freeLoupeDecodeJob?.cancel()
        freeLoupeDecodeJob = null
        freeLoupeDecodingSlot = null
        if (releaseCache) {
            releaseFreeLoupeHdBitmap()
        }
    }

    private fun updateBubbleConfig(updated: ReaderBubbleConfig, useSeries: Boolean) {
        if (closing || !api.session.current()) return
        val clean = updated.sanitize()
        if (useSeries) settings?.updateSeriesBubbleConfig(clean, ::settingsSyncError)
        else settings?.updateGlobalBubbleConfig(clean, ::settingsSyncError)
        refreshSettings()
    }

    private fun clearSeriesBubbleConfig() {
        if (closing || !api.session.current()) return
        settings?.clearSeriesBubbleConfig(::settingsSyncError)
        refreshSettings()
    }

    private fun updateEinkOffload(updated: EinkOffloadConfig, useSeries: Boolean) {
        if (!einkMode || closing || !api.session.current()) return
        val clean = updated.sanitize()
        if (useSeries) {
            settings?.updateSeriesEinkOffload(clean, ::settingsSyncError)
        } else {
            settings?.updateGlobalEinkOffload(clean, ::settingsSyncError)
            writeEinkOffloadConfigPref(this, clean)
        }
        refreshSettings()
    }

    private fun clearSeriesEinkOffload() {
        if (!einkMode || closing || !api.session.current()) return
        settings?.clearSeriesEinkOffload(::settingsSyncError)
        refreshSettings()
    }

    private fun handleBubbleBackdropLongPress(x: Float, y: Float) {
        val bubbleCtrl = bubbleController ?: return
        if (!bubbleCtrl.isOpen) return
        val snapshot = config
        val bubbleUnavailable = resolveBubbleUnavailableReason(einkMode, bubbleCoordinator?.budget?.tier) != null
        val effectiveBubbleCfg = resolveEffectiveBubbleConfig(snapshot?.bubbleConfig, einkMode, bubbleUnavailable)
        if (snapshot == null ||
            !effectiveBubbleCfg.isSmartBubbleActive ||
            effectiveBubbleCfg.triggerMode != BubbleTriggerMode.LONG_PRESS_BUBBLE
        ) {
            dismissBubblePopup()
            return
        }
        val current = viewer
        val currentBook = book
        if (current == null || currentBook == null) {
            dismissBubblePopup()
            return
        }
        val viewerPt = ancestorToChildPoint(current.view, root, x, y)
        val pageHit = viewerPt?.let { current.hitTestBubblePage(it.x, it.y) }
        if (pageHit == null) {
            // Rev441-P1-4: Long-pressing off-page black margin closes the active bubble popup cleanly
            // without disrupting unrelated reading state.
            dismissBubblePopup()
            return
        }
        bubbleGestureJob?.cancel()
        bubbleGestureJob = readerScope.launch {
            dispatchBubbleBackdropLongPress(
                hasPageHit = true,
                buildTapHit = { buildBubbleTapHit(current, currentBook, pageHit) },
                onLongPress = { tapHit -> bubbleCtrl.onLongPress(tapHit, effectiveBubbleCfg) },
                isStillOpen = { bubbleCtrl.isOpen },
                onSwitched = { alignActiveBubbleToViewport(current) },
                onDismiss = { dismissBubblePopup() },
            )
        }
    }

    private suspend fun buildBubbleTapHit(
        current: ReaderViewer,
        currentBook: ReaderBook,
        pageHit: ViewerBubblePageHit,
    ): BubbleTapHit? {
        val fullRectInViewer = pageHit.orientedToViewport(
            ViewerBubbleRect(
                x = 0f,
                y = 0f,
                width = pageHit.effectiveSize.width.toFloat(),
                height = pageHit.effectiveSize.height.toFloat(),
            ),
        ) ?: return null
        val offset = childToAncestorPoint(current.view, root, 0f, 0f) ?: android.graphics.PointF(0f, 0f)
        val contentRectInRoot = RectF(
            fullRectInViewer.left + offset.x,
            fullRectInViewer.top + offset.y,
            fullRectInViewer.right + offset.x,
            fullRectInViewer.bottom + offset.y,
        )
        val slotKey = BubblePageSlotKey(
            bookId = currentBook.id,
            pageNumber = pageHit.page.number,
            half = pageHit.half,
            cropBorders = viewerSpec?.cropBorders == true,
            rotation = pageHit.rotation,
            effectiveW = pageHit.effectiveSize.width,
            effectiveH = pageHit.effectiveSize.height,
        )
        val workingBitmap = pageHit.spatialBase ?: obtainFallbackBubbleBitmap(currentBook, pageHit, slotKey) ?: return null
        val density = resources.displayMetrics.density.takeIf { it.isFinite() && it > 0f } ?: 1f
        return BubbleTapHit(
            book = currentBook,
            page = pageHit.page,
            slotKey = slotKey,
            effectiveX = pageHit.orientedPoint.x,
            effectiveY = pageHit.orientedPoint.y,
            contentRectPx = contentRectInRoot,
            viewportWidthPx = root.width.coerceAtLeast(1),
            viewportHeightPx = root.height.coerceAtLeast(1),
            density = density,
            safeInsetsPx = Rect(lastSafeInsets.left, lastSafeInsets.top, lastSafeInsets.right, lastSafeInsets.bottom),
            currentZoomRatio = if (pageHit.isManuallyZoomed) BubbleSessionController.MANUAL_ZOOM_BYPASS_THRESHOLD else 1f,
            sourceRegion = pageHit.sourceRegion?.let(::Rect),
            readingDirection = BubbleReadingDirection.fromReadingMode(effectiveMode),
            invertLuma = false,
            displayBitmap = workingBitmap,
            stripTiles = pageHit.stripTiles,
        )
    }

    private suspend fun obtainFallbackBubbleBitmap(
        targetBook: ReaderBook,
        pageHit: ViewerBubblePageHit,
        slotKey: BubblePageSlotKey,
    ): RetainedBitmap? {
        if (activeFallbackBubbleSlot == slotKey) {
            val cached = activeFallbackBubbleBitmap
            if (cached != null && !cached.isOwnerReleased) return cached
        }
        val maxSide = bubbleCoordinator?.budget?.maxWorkingSide?.takeIf { it > 0 } ?: return null
        val decoded = decodeCachedWorkingBitmap(targetBook, pageHit, maxSide) ?: return null
        releaseFallbackBubbleBitmap()
        activeFallbackBubbleBitmap = decoded
        activeFallbackBubbleSlot = slotKey
        return decoded
    }

    private suspend fun decodeCachedWorkingBitmap(
        targetBook: ReaderBook,
        pageHit: ViewerBubblePageHit,
        maxSide: Int,
    ): RetainedBitmap? = withContext(Dispatchers.IO) {
        val stream = store.openCachedOnly(targetBook, pageHit.page) ?: return@withContext null
        try {
            stream.use { input ->
                val cropBorders = viewerSpec?.cropBorders == true && pageHit.sourceRegion == null
                val decoder = ImageDecoder.newInstance(input, cropBorders) ?: return@withContext null
                try {
                    if (decoder.width <= 0 || decoder.height <= 0) return@withContext null
                    val bounds = pageHit.sourceRegion?.let { r ->
                        Rect(
                            r.left.coerceIn(0, decoder.width - 1),
                            r.top.coerceIn(0, decoder.height - 1),
                            r.right.coerceIn(1, decoder.width),
                            r.bottom.coerceIn(1, decoder.height),
                        )
                    } ?: Rect(0, 0, decoder.width, decoder.height)
                    if (bounds.isEmpty) return@withContext null
                    val sample = computeBubbleWorkingSampleSize(bounds.width(), bounds.height(), maxSide)
                    if (!isBubbleWorkingWithinBudget(bounds.width(), bounds.height(), sample, maxSide)) {
                        return@withContext null
                    }
                    val raw = decoder.decode(bounds, sample) ?: return@withContext null
                    val rot = ((pageHit.rotation % 360) + 360) % 360
                    if (rot == 0) {
                        RetainedBitmap(raw)
                    } else {
                        val matrix = Matrix().apply { setRotate(rot.toFloat()) }
                        val oriented = try {
                            Bitmap.createBitmap(raw, 0, 0, raw.width, raw.height, matrix, false)
                        } finally {
                            if (!raw.isRecycled) raw.recycle()
                        }
                        RetainedBitmap(oriented)
                    }
                } finally {
                    decoder.recycle()
                }
            }
        } catch (cancel: CancellationException) {
            throw cancel
        } catch (_: Throwable) {
            null
        }
    }

    private fun releaseFallbackBubbleBitmap() {
        activeFallbackBubbleBitmap?.releaseOwner()
        activeFallbackBubbleBitmap = null
        activeFallbackBubbleSlot = null
    }

    private fun dismissBubblePopup(pageChanged: Boolean = false) {
        bubbleGestureJob?.cancel()
        bubbleGestureJob = null
        lastLongPressTargetForBubble = null
        if (pageChanged) {
            bubbleOutlinesJob?.cancel()
            bubbleOutlinesJob = null
            bubbleOutlinesDp = emptyList()
            bubbleController?.onPageChanged()
        } else {
            bubbleController?.dismiss()
            refreshBubbleOutlines()
        }
        releaseFallbackBubbleBitmap()
    }

    private fun stepBubbleAndAlign(delta: Int) {
        val bubbleCtrl = bubbleController ?: return
        if (bubbleCtrl.stepBubble(delta)) {
            viewer?.let(::alignActiveBubbleToViewport)
        }
    }

    private fun alignActiveBubbleToViewport(current: ReaderViewer) {
        val state = bubbleController?.popupState?.value ?: return
        val bubble = state.currentBubble
        val visible = current.visibleBubblePages().firstOrNull {
            it.page.number == state.slotKey.pageNumber && it.half == state.slotKey.half
        } ?: return
        val rectInViewer = visible.orientedToViewport(
            ViewerBubbleRect(bubble.x, bubble.y, bubble.width, bubble.height),
        ) ?: return
        current.alignViewportToBubble(state.slotKey.pageNumber, state.slotKey.half, rectInViewer)
    }

    private fun refreshBubbleOutlines() {
        bubbleOutlinesJob?.cancel()
        bubbleOutlinesJob = null
        val snapshot = config
        val current = viewer
        val currentBook = book
        val coord = bubbleCoordinator
        val bubbleUnavailable = resolveBubbleUnavailableReason(einkMode, coord?.budget?.tier) != null
        val effectiveBubbleCfg = resolveEffectiveBubbleConfig(snapshot?.bubbleConfig, einkMode, bubbleUnavailable)
        if (closing || snapshot == null || current == null || currentBook == null || coord == null ||
            !effectiveBubbleCfg.isSmartBubbleActive || !effectiveBubbleCfg.showOutlines || coord.isCircuitBroken
        ) {
            bubbleOutlinesDp = emptyList()
            return
        }
        val visiblePages = current.visibleBubblePages()
        if (visiblePages.isEmpty()) {
            bubbleOutlinesDp = emptyList()
            return
        }
        val density = resources.displayMetrics.density.takeIf { it.isFinite() && it > 0f } ?: 1f
        val offset = childToAncestorPoint(current.view, root, 0f, 0f) ?: android.graphics.PointF(0f, 0f)
        val rects = mutableListOf<RectF>()
        for (vis in visiblePages) {
            val slotKey = BubblePageSlotKey(
                bookId = currentBook.id,
                pageNumber = vis.page.number,
                half = vis.half,
                cropBorders = viewerSpec?.cropBorders == true,
                rotation = vis.rotation,
                effectiveW = vis.effectiveSize.width,
                effectiveH = vis.effectiveSize.height,
            )
            val cached = coord.getCachedBubbles(slotKey) ?: continue
            for (b in cached) {
                val vp = vis.orientedToViewport(ViewerBubbleRect(b.x, b.y, b.width, b.height)) ?: continue
                rects.add(
                    RectF(
                        (vp.left + offset.x) / density,
                        (vp.top + offset.y) / density,
                        (vp.right + offset.x) / density,
                        (vp.bottom + offset.y) / density,
                    ),
                )
            }
        }
        bubbleOutlinesDp = rects
    }

    private fun toggleCrop() {
        val snapshot = config ?: return
        val webtoon = effectiveMode.isWebtoonType
        val field = if (webtoon) "cropBordersWebtoon" else "cropBordersPager"
        val enabled = !(if (webtoon) snapshot.cropBordersWebtoon else snapshot.cropBordersPager)
        changeSetting(field, enabled, perSeries || settings?.hasOverride(field) == true)
        toast(if (enabled) "已开启自动裁白边" else "已关闭自动裁白边")
    }

    private fun settingsSyncError(unsupportedEinkSettings: Boolean) {
        toast(if (unsupportedEinkSettings) "当前服务端版本不支持保存电纸书独立阅读设置" else "阅读设置暂未同步")
    }

    private fun previewSetting(field: String, value: Int) {
        colorPreview = field to value
        if (field == "customBrightnessValue") applyBrightness()
    }

    private fun previewConfig(snapshot: ReaderConfigSnapshot): ReaderConfigSnapshot {
        var result = snapshot
        colorPreview?.let { (field, value) ->
            result = when (field) {
                "customBrightnessValue" -> result.copy(customBrightnessValue = value)
                "colorFilterR" -> result.copy(colorFilterR = value)
                "colorFilterG" -> result.copy(colorFilterG = value)
                "colorFilterB" -> result.copy(colorFilterB = value)
                "colorFilterA" -> result.copy(colorFilterA = value)
                else -> result
            }
        }
        mangaFilterPreview?.let { preview ->
            result = result.copy(mangaFilter = preview)
        }
        if (compareOriginal) {
            result = result.copy(
                mangaFilter = ReaderMangaFilter.DEFAULT,
                colorFilterEnabled = false,
                grayscale = false,
                invertedColors = false,
            )
        }
        return result
    }

    private fun markEinkProbeBaseline() {
        if (!einkMode || closing || einkProbeBusy) return
        einkProbeBusy = true
        val appContext = applicationContext
        einkProbeJob = readerScope.launch {
            try {
                withContext(Dispatchers.IO) { EinkDeviceProbe.markBaseline(appContext) }
                einkProbeBaselineMarked = EinkDeviceProbe.hasBaseline()
                toast("已记录硬件基线，请切到系统阅读器翻页后切回上报")
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (_: Exception) {
                toast("记录基线失败，请重试")
            } finally {
                einkProbeBusy = false
            }
        }
    }

    private fun reportEinkProbe() {
        if (!einkMode || closing || einkProbeBusy) return
        einkProbeBusy = true
        val appContext = applicationContext
        val session = api.session
        val knownUid = api.userId
        val appDeviceId = AppBootstrapPrefs(this).deviceId()
        einkProbeJob = readerScope.launch {
            try {
                val result = withContext(Dispatchers.IO) {
                    EinkDeviceProbe.probeAndUpload(appContext, session, knownUid, appDeviceId)
                }
                if (!closing && !isDestroyed) {
                    Toast.makeText(
                        this@NativeReaderActivity,
                        result.message,
                        if (result.ok) Toast.LENGTH_SHORT else Toast.LENGTH_LONG,
                    ).show()
                }
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (_: Exception) {
                toast("硬件探测上报失败，请重试")
            } finally {
                einkProbeBusy = false
            }
        }
    }

    private fun dismissSheet() {
        sheet = null
        colorPreview = null
        mangaFilterPreview = null
        compareOriginal = false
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
        val effectiveFilter = resolveEffectiveMangaFilter(effects?.mangaFilter, einkMode, compareOriginal)
        val grayscale = effects?.grayscale == true
        val inverted = effects?.invertedColors == true
        val hasColorEffect = effectiveFilter.hasActiveColorFilter() || grayscale || inverted
        val colorSig = PrecomputedColorLut.colorSignature(effectiveFilter, grayscale, inverted)
        val offloadActive = EinkOffloadViewerSpec.fromReaderConfig(
            einkMode = einkMode,
            config = effects ?: snapshot,
            capabilities = offloadCapabilities,
            compareOriginal = compareOriginal,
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
        if (freeLoupeHdSlot != null && freeLoupeHdSlot?.lutSignature != viewerLut?.signature) {
            releaseFreeLoupeHdBitmap()
        }
        viewer?.updateFilterPipeline(activeSpatial, viewerLut)
        viewerSpec?.let { spec ->
            if (spec.spatialFilter != activeSpatial || spec.colorLut?.signature != viewerLut?.signature) {
                viewerSpec = spec.copy(spatialFilter = activeSpatial, colorLut = viewerLut)
            }
        }
        bubbleController?.colorizeCropBitmap = viewerLut?.let { lut ->
            { bmp: Bitmap -> lut.applyInPlace(bmp) }
        }
        bubbleController?.applyStickerRgbaTint =
            if (!einkMode && !activeAgslActive && !viewportMatrixActive && effects?.colorFilterEnabled == true) {
                val rgbaSnapshot = effects
                { bmp: Bitmap -> applyRgbaPaperTintToBitmap(bmp, rgbaSnapshot) }
            } else {
                null
            }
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
        if (event.action == KeyEvent.ACTION_DOWN && current != null && snapshot != null && status == null &&
            pendingUnlock == null && sheet == null && pageActionsTarget == null && !pageJumpOpen && !closing
        ) {
            val bubbleOpen = bubbleController?.isOpen == true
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
                        stepBubbleAndAlign(if (forward) 1 else -1)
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
        if (geometryChanged && bubbleController?.isOpen == true) {
            dismissBubblePopup()
        }
        if (geometryChanged) {
            (viewer as? FreeLoupeGestureHost)?.cancelFreeLoupeGesture()
            dismissFreeLoupe(releaseCache = false)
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
        einkProbeBaselineMarked = EinkDeviceProbe.hasBaseline()
        if (::api.isInitialized && !api.session.current()) {
            finish()
            return
        }
        if (::api.isInitialized && api.userId != null) {
            progress?.replayPersisted()
        }
        val current = book
        if (ready && current != null && status == null && selectedPage == page) {
            progress?.viewed(current, page, pages.size, pageFinished)
            inspectWebtoon()
            prefetchNext()
        }
        applyAppearance()
    }

    override fun onPause() {
        resumed = false
        (viewer as? FreeLoupeGestureHost)?.cancelFreeLoupeGesture()
        dismissFreeLoupe(releaseCache = true)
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
        if (!api.session.current()) {
            viewport.visibility = View.INVISIBLE
            finishActivity()
            return
        }
        dismissUnlock()
        dismissFreeLoupe(releaseCache = true)
        dismissBubblePopup(pageChanged = true)
        sheet = null
        pageActionsTarget = null
        pageJumpOpen = false
        opening?.cancel()
        offloadCapabilitiesJob?.cancel()
        cancelPageBackground()
        neighbors?.cancel()
        changingVolume?.cancel()
        exportingPage?.cancel()
        downloadingEpub?.cancel()
        einkProbeJob?.cancel()
        pendingEpubDownloadsSave = null
        stopFlash()
        readerScope.launch {
            withTimeoutOrNull(6_500) { progress?.flush()?.join() }
            if (api.session.current()) {
                if (progress?.hasPending == true) toast("阅读进度暂未同步", duringExit = true)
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
        if ((!closing || duringExit) && !isDestroyed) Toast.makeText(this, message, Toast.LENGTH_SHORT).show()
    }

    private fun finishActivity() {
        super.finish()
    }

    @Suppress("DEPRECATION")
    override fun onTrimMemory(level: Int) {
        super.onTrimMemory(level)
        if (level >= ComponentCallbacks2.TRIM_MEMORY_RUNNING_LOW) {
            releaseFreeLoupeHdBitmap()
            BubbleDetectorNative.releaseMicroUNetArena()
        }
    }

    // Release retained fallback bubble bitmaps and the MicroUNet native arena on teardown.
    override fun onDestroy() {
        pendingGallerySave = null
        pendingEpubDownloadsSave = null
        bubbleGestureJob?.cancel()
        bubbleGestureJob = null
        bubbleOutlinesJob?.cancel()
        bubbleOutlinesJob = null
        offloadCapabilitiesJob?.cancel()
        offloadCapabilitiesJob = null
        bubbleController?.close()
        bubbleController = null
        bubbleCoordinator = null
        dismissFreeLoupe(releaseCache = true)
        releaseFallbackBubbleBitmap()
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
        private const val FREE_LOUPE_HD_MAX_SIDE = 2048
        private const val FREE_LOUPE_HD_MAX_PIXELS = 4_194_304L
        private fun validId(id: String) = id.matches(Regex("[A-Za-z0-9_-]+"))

        @JvmStatic
        fun launch(
            host: Activity, requestCode: Int, origin: String, local: Boolean, sessionKey: String,
            seriesId: String, bookId: String, page: Int, incognito: Boolean, einkMode: Boolean,
        ): Boolean {
            val intent = Intent(host, NativeReaderActivity::class.java)
                .putExtra("origin", origin).putExtra("local", local).putExtra("sessionKey", sessionKey)
                .putExtra("seriesId", seriesId).putExtra("bookId", bookId).putExtra("page", page)
                .putExtra("incognito", incognito).putExtra("einkMode", einkMode)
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

internal fun applyRgbaPaperTintToBitmap(bitmap: Bitmap, config: ReaderConfigSnapshot) {
    if (!config.colorFilterEnabled || bitmap.isRecycled || !bitmap.isMutable) return
    val alpha = config.colorFilterA.coerceIn(0, 255)
    val legacyMultiply = Build.VERSION.SDK_INT < Build.VERSION_CODES.Q &&
        config.colorFilterBlendMode == ColorFilterBlendMode.MULTIPLY
    fun component(value: Int): Int {
        val channel = value.coerceIn(0, 255)
        return if (legacyMultiply) 255 - ((255 - channel) * alpha / 255f).roundToInt() else channel
    }
    val paint = AndroidPaint().apply {
        color = AndroidColor.argb(
            if (legacyMultiply) 255 else alpha,
            component(config.colorFilterR),
            component(config.colorFilterG),
            component(config.colorFilterB),
        )
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            blendMode = when (config.colorFilterBlendMode) {
                ColorFilterBlendMode.DEFAULT -> AndroidBlendMode.SRC_OVER
                ColorFilterBlendMode.MULTIPLY -> AndroidBlendMode.MULTIPLY
                ColorFilterBlendMode.SCREEN -> AndroidBlendMode.SCREEN
                ColorFilterBlendMode.OVERLAY -> AndroidBlendMode.OVERLAY
                ColorFilterBlendMode.LIGHTEN -> AndroidBlendMode.LIGHTEN
                ColorFilterBlendMode.DARKEN -> AndroidBlendMode.DARKEN
            }
        } else {
            val mode = when (config.colorFilterBlendMode) {
                ColorFilterBlendMode.DEFAULT -> PorterDuff.Mode.SRC_OVER
                ColorFilterBlendMode.MULTIPLY -> PorterDuff.Mode.MULTIPLY
                ColorFilterBlendMode.SCREEN -> PorterDuff.Mode.SCREEN
                ColorFilterBlendMode.OVERLAY -> PorterDuff.Mode.OVERLAY
                ColorFilterBlendMode.LIGHTEN -> PorterDuff.Mode.LIGHTEN
                ColorFilterBlendMode.DARKEN -> PorterDuff.Mode.DARKEN
            }
            xfermode = PorterDuffXfermode(mode)
        }
    }
    AndroidCanvas(bitmap).drawRect(0f, 0f, bitmap.width.toFloat(), bitmap.height.toFloat(), paint)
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
