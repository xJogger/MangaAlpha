// INVARIANT(§6.5, §6.11, §6.12)

package io.github.xjogger.fakekomga115.reader.controller

import android.content.Context
import android.content.res.Configuration
import android.graphics.Bitmap
import android.graphics.BlendMode as AndroidBlendMode
import android.graphics.Canvas as AndroidCanvas
import android.graphics.Color as AndroidColor
import android.graphics.Matrix
import android.graphics.Paint as AndroidPaint
import android.graphics.PointF
import android.graphics.PorterDuff
import android.graphics.PorterDuffXfermode
import android.graphics.Rect
import android.graphics.RectF
import android.os.Build
import android.view.View
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.core.graphics.Insets
import io.github.xjogger.fakekomga115.BuildConfig
import io.github.xjogger.fakekomga115.PageLongPressRoute
import io.github.xjogger.fakekomga115.computeBubbleWorkingSampleSize
import io.github.xjogger.fakekomga115.dispatchBubbleBackdropLongPress
import io.github.xjogger.fakekomga115.isBubbleWorkingWithinBudget
import io.github.xjogger.fakekomga115.nextToolbarMagnifierMode
import io.github.xjogger.fakekomga115.reader.bubble.BubbleBudgetTier
import io.github.xjogger.fakekomga115.reader.bubble.BubbleDetectionCoordinator
import io.github.xjogger.fakekomga115.reader.bubble.BubbleDetectorNative
import io.github.xjogger.fakekomga115.reader.bubble.BubblePageSlotKey
import io.github.xjogger.fakekomga115.reader.bubble.BubbleReadingDirection
import io.github.xjogger.fakekomga115.reader.bubble.BubbleRuntimeBudget
import io.github.xjogger.fakekomga115.reader.bubble.BubbleSessionController
import io.github.xjogger.fakekomga115.reader.bubble.BubbleTapHit
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.data.ReaderPageStore
import io.github.xjogger.fakekomga115.reader.model.BubbleDisplayStyle
import io.github.xjogger.fakekomga115.reader.model.BubbleTriggerMode
import io.github.xjogger.fakekomga115.reader.model.ColorFilterBlendMode
import io.github.xjogger.fakekomga115.reader.model.MagnifierMode
import io.github.xjogger.fakekomga115.reader.model.ReaderBackground
import io.github.xjogger.fakekomga115.reader.model.ReaderBubbleConfig
import io.github.xjogger.fakekomga115.reader.model.ReaderConfigSnapshot
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.ui.FreeLoupeState
import io.github.xjogger.fakekomga115.reader.viewer.FreeLoupeGestureHost
import io.github.xjogger.fakekomga115.reader.viewer.FreeLoupeGestureListener
import io.github.xjogger.fakekomga115.reader.viewer.LongPressPageTarget
import io.github.xjogger.fakekomga115.reader.viewer.PrecomputedColorLut
import io.github.xjogger.fakekomga115.reader.viewer.ReaderViewer
import io.github.xjogger.fakekomga115.reader.viewer.RetainedBitmap
import io.github.xjogger.fakekomga115.reader.viewer.ViewerBubblePageHit
import io.github.xjogger.fakekomga115.reader.viewer.ViewerBubbleRect
import io.github.xjogger.fakekomga115.reader.viewer.ViewerFreeLoupeSample
import io.github.xjogger.fakekomga115.reader.viewer.ViewerSpec
import io.github.xjogger.fakekomga115.reader.viewer.ancestorToChildPoint
import io.github.xjogger.fakekomga115.reader.viewer.childToAncestorPoint
import io.github.xjogger.fakekomga115.resolveBubbleUnavailableReason
import io.github.xjogger.fakekomga115.resolveEffectiveBubbleConfig
import io.github.xjogger.fakekomga115.resolvePageLongPressRoute
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import tachiyomi.decoder.ImageDecoder
import java.util.concurrent.atomic.AtomicReference
import kotlin.math.max
import kotlin.math.roundToInt

internal interface ReaderMagnifierHost {
    val readerScope: CoroutineScope
    val store: ReaderPageStore
    val rootView: View
    val isEinkMode: Boolean
    val isClosing: Boolean
    val isDestroyed: Boolean
    val isSessionCurrent: Boolean
    val isStatusVisible: Boolean
    val isHudVisible: Boolean
    val hasBlockingModal: Boolean
    val config: ReaderConfigSnapshot?
    val viewer: ReaderViewer?
    val viewerSpec: ViewerSpec?
    val book: ReaderBook?
    val effectiveMode: ReadingMode
    val activeColorLut: PrecomputedColorLut?
    val safeInsets: Insets
    val density: Float
    val configuration: Configuration
    val detectedBackground: Int?
    fun toast(message: String)
    fun hasBubbleOverride(): Boolean
    fun isPerSeriesScope(): Boolean
    fun updateBubbleConfig(updated: ReaderBubbleConfig, useSeries: Boolean)
}

/**
 * Coordinates smart speech-bubble tap/long-press magnification, fallback working-bitmap caching,
 * free-loupe gesture sampling/HD decode, and all [RetainedBitmap] owner-lease lifecycles for
 * [io.github.xjogger.fakekomga115.NativeReaderActivity].
 */
internal class ReaderMagnifierSessionController(
    private val host: ReaderMagnifierHost,
) {
    internal data class FreeLoupeHdSlot(
        val bookId: String,
        val pageNumber: Int,
        val half: PageHalf,
        val cropBorders: Boolean,
        val rotation: Int,
        val sourceRegion: Rect?,
        val lutSignature: String?,
    )

    var bubbleCoordinator: BubbleDetectionCoordinator? = null
        private set
    var bubbleController: BubbleSessionController? = null
        private set
    internal var bubbleGestureJob: Job? = null
    private var bubbleOutlinesJob: Job? = null
    var bubbleOutlinesDp by mutableStateOf<List<RectF>>(emptyList())
        private set
    var lastLongPressTargetForBubble: LongPressPageTarget? = null
        private set
    internal var activeFallbackBubbleBitmap: RetainedBitmap? = null
    private var activeFallbackBubbleSlot: BubblePageSlotKey? = null
    private var freeLoupeSessionCounter = 0L
    private var activeFreeLoupeSessionId = 0L
    var freeLoupeState by mutableStateOf<FreeLoupeState?>(null)
        private set
    internal var freeLoupeHdBitmap: RetainedBitmap? = null
    private var freeLoupeHdSlot: FreeLoupeHdSlot? = null
    internal var freeLoupeDecodeJob: Job? = null
    private var freeLoupeDecodingSlot: FreeLoupeHdSlot? = null
    internal var retainedBitmapObserverForTest: ((RetainedBitmap, Bitmap) -> Unit)? = null

    private fun wrapRetainedBitmap(bitmap: Bitmap): RetainedBitmap {
        val retained = RetainedBitmap(bitmap)
        retainedBitmapObserverForTest?.invoke(retained, bitmap)
        return retained
    }

    private val freeLoupeListener = object : FreeLoupeGestureListener {
        override fun onFreeLoupeSample(sample: ViewerFreeLoupeSample) = handleFreeLoupeSample(sample)
        override fun onFreeLoupeEnd() = dismissFreeLoupe(releaseCache = false)
    }

    val isBubbleOpen: Boolean
        get() = bubbleController?.isOpen == true

    fun initialize(context: Context) {
        val bubbleBudget = BubbleRuntimeBudget.fromContext(context, host.isEinkMode)
        val appContext = context.applicationContext ?: context
        val coordinator = BubbleDetectionCoordinator(
            openCachedOnly = { targetBook, targetPage -> host.store.openCachedOnly(targetBook, targetPage) },
            budget = bubbleBudget,
            einkMode = host.isEinkMode,
            loadMicroUNetModel = if (!BuildConfig.IS_EINK_EDITION &&
                !host.isEinkMode &&
                bubbleBudget.tier == BubbleBudgetTier.STANDARD
            ) {
                { BubbleDetectorNative.ensureMicroUNetLoadedFromAssets(appContext) }
            } else {
                null
            },
            onCircuitBreakerTripped = { message ->
                host.readerScope.launch { host.toast(message) }
            },
        )
        bubbleCoordinator = coordinator
        bubbleController = BubbleSessionController(coordinator, host.readerScope)
    }

    fun unavailableReason(): String? = resolveBubbleUnavailableReason(
        einkMode = host.isEinkMode,
        tier = bubbleCoordinator?.budget?.tier,
    )

    fun effectiveBubbleConfig(config: ReaderBubbleConfig? = host.config?.bubbleConfig): ReaderBubbleConfig =
        resolveEffectiveBubbleConfig(
            config = config,
            einkMode = host.isEinkMode,
            smartBubbleUnavailable = unavailableReason() != null,
        )

    fun clearDetectorCache() {
        bubbleCoordinator?.clearCache()
    }

    fun onConfigUpdated(effectiveBubbleCfg: ReaderBubbleConfig) {
        bubbleController?.onConfigChanged(effectiveBubbleCfg)
        if (!effectiveBubbleCfg.isFreeLoupeActive || host.isEinkMode) {
            dismissFreeLoupe(releaseCache = true)
        }
        if (effectiveBubbleCfg.isSmartBubbleActive &&
            effectiveBubbleCfg.displayStyle == BubbleDisplayStyle.NATURAL_STICKER &&
            bubbleCoordinator?.shouldUseMicroUNet() == true
        ) {
            host.readerScope.launch { bubbleCoordinator?.ensureMicroUNetLoadedIfEligible() }
        }
        refreshBubbleOutlines()
    }

    fun updateColorBindings(
        viewerLut: PrecomputedColorLut?,
        rgbaTintSource: ReaderConfigSnapshot?,
    ) {
        if (freeLoupeHdSlot != null && freeLoupeHdSlot?.lutSignature != viewerLut?.signature) {
            releaseFreeLoupeHdBitmap()
        }
        bubbleController?.colorizeCropBitmap = viewerLut?.let { lut ->
            { bmp: Bitmap -> lut.applyInPlace(bmp) }
        }
        bubbleController?.applyStickerRgbaTint = rgbaTintSource?.let { snapshot ->
            { bmp: Bitmap -> applyRgbaPaperTintToBitmap(bmp, snapshot) }
        }
    }

    fun handleSingleTap(
        snapshot: ReaderConfigSnapshot,
        current: ReaderViewer,
        x: Float,
        y: Float,
        onFallthrough: () -> Unit,
    ): Boolean {
        val bubbleCtrl = bubbleController ?: return false
        val bubbleCfg = effectiveBubbleConfig(snapshot.bubbleConfig)
        if (bubbleCtrl.isOpen) {
            dismissBubblePopup()
            return true
        }
        if (!bubbleCfg.isSmartBubbleActive ||
            bubbleCfg.triggerMode != BubbleTriggerMode.TAP_WHEN_ENABLED ||
            host.isHudVisible ||
            host.hasBlockingModal
        ) {
            return false
        }
        if (bubbleCtrl.isCircuitBroken) {
            bubbleCoordinator?.notifyCircuitBrokenIfNeeded()
            return false
        }
        val vx = x * current.view.width
        val vy = y * current.view.height
        val pageHit = current.hitTestBubblePage(vx, vy)
        val currentBook = host.book
        if (pageHit == null || pageHit.isManuallyZoomed || currentBook == null) {
            return false
        }
        bubbleGestureJob?.cancel()
        bubbleGestureJob = host.readerScope.launch {
            val tapHit = buildBubbleTapHit(current, currentBook, pageHit)
            if (tapHit == null) {
                onFallthrough()
                return@launch
            }
            val consumed = bubbleCtrl.onSingleTap(
                hit = tapHit,
                config = bubbleCfg,
                hudVisible = host.isHudVisible,
            )
            if (consumed) {
                lastLongPressTargetForBubble = null
                alignActiveBubbleToViewport(current)
            } else {
                if (!bubbleCtrl.isOpen) releaseFallbackBubbleBitmap()
                onFallthrough()
            }
        }
        return true
    }

    fun handleLongPress(
        target: LongPressPageTarget,
        snapshot: ReaderConfigSnapshot?,
        current: ReaderViewer?,
        onOpenPageActions: (LongPressPageTarget) -> Unit,
    ): Boolean {
        val currentBook = host.book
        val bubbleCtrl = bubbleController
        val bubbleUnavailable = unavailableReason() != null
        val route = resolvePageLongPressRoute(snapshot?.bubbleConfig, host.isEinkMode, bubbleUnavailable)
        if (route == PageLongPressRoute.IGNORED_FREE_LOUPE) {
            return true
        }
        val bubbleCfg = resolveEffectiveBubbleConfig(snapshot?.bubbleConfig, host.isEinkMode, bubbleUnavailable)
        if (route != PageLongPressRoute.SMART_BUBBLE_LONG_PRESS ||
            bubbleCtrl == null ||
            current == null ||
            currentBook == null ||
            !target.viewportX.isFinite() ||
            !target.viewportY.isFinite()
        ) {
            return false
        }
        if (bubbleCtrl.isCircuitBroken) {
            bubbleCoordinator?.notifyCircuitBrokenIfNeeded()
            return false
        }
        val pageHit = current.hitTestBubblePage(target.viewportX, target.viewportY) ?: return false
        bubbleGestureJob?.cancel()
        bubbleGestureJob = host.readerScope.launch {
            val tapHit = buildBubbleTapHit(current, currentBook, pageHit)
            if (tapHit == null) {
                onOpenPageActions(target)
                return@launch
            }
            val consumed = bubbleCtrl.onLongPress(tapHit, bubbleCfg)
            if (consumed) {
                lastLongPressTargetForBubble = target
                alignActiveBubbleToViewport(current)
            } else {
                if (!bubbleCtrl.isOpen) releaseFallbackBubbleBitmap()
                onOpenPageActions(target)
            }
        }
        return true
    }

    fun toggleBubbleMagnifier() {
        val snapshot = host.config ?: return
        if (host.isClosing || !host.isSessionCurrent) return
        val unavailableReason = unavailableReason()
        if (host.isEinkMode && unavailableReason != null) {
            host.toast(unavailableReason)
            return
        }
        val smartBubbleAvailable = unavailableReason == null && bubbleCoordinator?.isCircuitBroken != true
        val currentMode = effectiveBubbleConfig(snapshot.bubbleConfig).magnifierMode
        val nextMode = nextToolbarMagnifierMode(
            current = currentMode,
            einkMode = host.isEinkMode,
            smartBubbleAvailable = smartBubbleAvailable,
        )
        if (host.isEinkMode && nextMode == MagnifierMode.SMART_BUBBLE && bubbleCoordinator?.isCircuitBroken == true) {
            bubbleCoordinator?.notifyCircuitBrokenIfNeeded()
            return
        }
        val updated = snapshot.bubbleConfig.withMagnifierMode(nextMode)
        host.updateBubbleConfig(updated, host.isPerSeriesScope() || host.hasBubbleOverride())
        host.toast(
            when (nextMode) {
                MagnifierMode.OFF -> if (host.isEinkMode) "已关闭气泡放大" else "已关闭局部放大"
                MagnifierMode.SMART_BUBBLE -> if (host.isEinkMode) "已开启气泡放大" else "已切换：智能气泡放大"
                MagnifierMode.FREE_LOUPE -> "已切换：普通局部放大镜（长按拖动放大）"
            },
        )
    }

    fun syncFreeLoupeHost(explicitAllow: Boolean? = null) {
        val currentViewer = host.viewer as? FreeLoupeGestureHost ?: return
        val allow = explicitAllow ?: (
            !BuildConfig.IS_EINK_EDITION &&
                !host.isEinkMode &&
                !host.isClosing &&
                !host.isStatusVisible &&
                !host.hasBlockingModal &&
                !host.isHudVisible &&
                host.config?.bubbleConfig?.isFreeLoupeActive == true
            )
        if (!allow) {
            currentViewer.setFreeLoupeGesture(false, null)
            dismissFreeLoupe(releaseCache = false)
        } else {
            currentViewer.setFreeLoupeGesture(true, freeLoupeListener)
        }
    }

    fun cancelFreeLoupeGestureAndDismiss(releaseCache: Boolean = false) {
        (host.viewer as? FreeLoupeGestureHost)?.cancelFreeLoupeGesture()
        dismissFreeLoupe(releaseCache = releaseCache)
    }

    fun handleFreeLoupeSample(sample: ViewerFreeLoupeSample) {
        if (BuildConfig.IS_EINK_EDITION || host.isEinkMode || host.isClosing || host.isStatusVisible) {
            dismissFreeLoupe(releaseCache = true)
            return
        }
        val snapshot = host.config ?: return
        if (!snapshot.bubbleConfig.isFreeLoupeActive) {
            dismissFreeLoupe(releaseCache = true)
            return
        }
        val current = host.viewer ?: return
        val currentBook = host.book ?: return
        val root = host.rootView
        val offset = childToAncestorPoint(current.view, root, 0f, 0f) ?: PointF(0f, 0f)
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
            cropBorders = host.viewerSpec?.cropBorders == true,
            rotation = sample.rotation,
            sourceRegion = sample.sourceRegion?.let(::Rect),
            lutSignature = host.activeColorLut?.signature,
        )
        val cachedHd = if (freeLoupeHdSlot == slot) {
            freeLoupeHdBitmap?.takeUnless { it.isOwnerReleased }
        } else {
            null
        }
        val resolvedBitmap = cachedHd ?: sample.displayBitmap
        val resolvedIsColored = when {
            cachedHd != null -> host.activeColorLut != null
            sample.displayBitmap != null -> sample.displayBitmapIsColored
            else -> sample.displayBitmapIsColored
        }
        val background = snapshot.background.let {
            if (it == ReaderBackground.AUTO) host.detectedBackground ?: it.fallbackColor(host.configuration)
            else it.fallbackColor(host.configuration)
        }
        val safeInsets = host.safeInsets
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
            safeLeftPx = safeInsets.left,
            safeTopPx = safeInsets.top,
            safeRightPx = safeInsets.right,
            safeBottomPx = safeInsets.bottom,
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

    internal fun scheduleFreeLoupeCachedDecode(
        targetBook: ReaderBook,
        sample: ViewerFreeLoupeSample,
        slot: FreeLoupeHdSlot,
        sessionId: Long,
    ) {
        freeLoupeDecodeJob?.cancel()
        freeLoupeDecodingSlot = slot
        val lutSnapshot = host.activeColorLut
        freeLoupeDecodeJob = host.readerScope.launch {
            val pending = AtomicReference<RetainedBitmap?>(null)
            try {
                decodeCachedFreeLoupeBitmapInto(
                    targetBook = targetBook,
                    page = sample.page,
                    sourceRegion = slot.sourceRegion,
                    cropBorders = slot.cropBorders,
                    rotation = slot.rotation,
                    colorLut = lutSnapshot,
                    outPending = pending,
                )
                if (host.isClosing || host.isDestroyed) {
                    return@launch
                }
                if (pending.get() != null) {
                    releaseFreeLoupeHdBitmap()
                    val decoded = pending.getAndSet(null) ?: return@launch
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
                pending.getAndSet(null)?.releaseOwner()
                if (freeLoupeDecodingSlot == slot) {
                    freeLoupeDecodingSlot = null
                }
            }
        }
    }

    private suspend fun decodeCachedFreeLoupeBitmapInto(
        targetBook: ReaderBook,
        page: ReaderPage,
        sourceRegion: Rect?,
        cropBorders: Boolean,
        rotation: Int,
        colorLut: PrecomputedColorLut?,
        outPending: AtomicReference<RetainedBitmap?>,
    ) = withContext(Dispatchers.IO) {
        val stream = host.store.openCachedOnly(targetBook, page) ?: return@withContext
        try {
            stream.use { input ->
                val decoder = ImageDecoder.newInstance(input, cropBorders && sourceRegion == null)
                    ?: return@withContext
                try {
                    if (decoder.width <= 0 || decoder.height <= 0) return@withContext
                    val bounds = sourceRegion?.let { r ->
                        Rect(
                            r.left.coerceIn(0, decoder.width - 1),
                            r.top.coerceIn(0, decoder.height - 1),
                            r.right.coerceIn(1, decoder.width),
                            r.bottom.coerceIn(1, decoder.height),
                        )
                    } ?: Rect(0, 0, decoder.width, decoder.height)
                    if (bounds.isEmpty) return@withContext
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
                    val raw = decoder.decode(bounds, sampleSize) ?: return@withContext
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
                            try {
                                colorLut.applyInPlace(oriented)
                                oriented
                            } catch (t: Throwable) {
                                if (!oriented.isRecycled) oriented.recycle()
                                throw t
                            }
                        } else {
                            val copy = try {
                                colorLut.createColoredCopy(oriented)
                            } finally {
                                if (!oriented.isRecycled) oriented.recycle()
                            }
                            copy ?: return@withContext
                        }
                    } else {
                        oriented
                    }
                    // Publish into caller-owned AtomicReference before leaving IO so cancel-before-resume
                    // releases the RetainedBitmap in the caller's finally block.
                    val retained = wrapRetainedBitmap(finalBitmap)
                    outPending.getAndSet(retained)?.releaseOwner()
                } finally {
                    decoder.recycle()
                }
            }
        } catch (cancel: CancellationException) {
            throw cancel
        } catch (_: Throwable) {
            // Fall back to the viewer's existing display bitmap on non-cancellation decode errors.
        }
    }

    fun releaseFreeLoupeHdBitmap() {
        freeLoupeHdBitmap?.releaseOwner()
        freeLoupeHdBitmap = null
        freeLoupeHdSlot = null
    }

    fun dismissFreeLoupe(releaseCache: Boolean = false) {
        freeLoupeState = null
        freeLoupeDecodeJob?.cancel()
        freeLoupeDecodeJob = null
        freeLoupeDecodingSlot = null
        if (releaseCache) {
            releaseFreeLoupeHdBitmap()
        }
    }

    fun handleBubbleBackdropLongPress(x: Float, y: Float) {
        val bubbleCtrl = bubbleController ?: return
        if (!bubbleCtrl.isOpen) return
        val snapshot = host.config
        val effectiveBubbleCfg = effectiveBubbleConfig(snapshot?.bubbleConfig)
        if (snapshot == null ||
            !effectiveBubbleCfg.isSmartBubbleActive ||
            effectiveBubbleCfg.triggerMode != BubbleTriggerMode.LONG_PRESS_BUBBLE
        ) {
            dismissBubblePopup()
            return
        }
        val current = host.viewer
        val currentBook = host.book
        if (current == null || currentBook == null) {
            dismissBubblePopup()
            return
        }
        val viewerPt = ancestorToChildPoint(current.view, host.rootView, x, y)
        val pageHit = viewerPt?.let { current.hitTestBubblePage(it.x, it.y) }
        if (pageHit == null) {
            dismissBubblePopup()
            return
        }
        bubbleGestureJob?.cancel()
        bubbleGestureJob = host.readerScope.launch {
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
        val root = host.rootView
        val offset = childToAncestorPoint(current.view, root, 0f, 0f) ?: PointF(0f, 0f)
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
            cropBorders = host.viewerSpec?.cropBorders == true,
            rotation = pageHit.rotation,
            effectiveW = pageHit.effectiveSize.width,
            effectiveH = pageHit.effectiveSize.height,
        )
        val workingBitmap = pageHit.spatialBase ?: obtainFallbackBubbleBitmap(currentBook, pageHit, slotKey) ?: return null
        val safeInsets = host.safeInsets
        return BubbleTapHit(
            book = currentBook,
            page = pageHit.page,
            slotKey = slotKey,
            effectiveX = pageHit.orientedPoint.x,
            effectiveY = pageHit.orientedPoint.y,
            contentRectPx = contentRectInRoot,
            viewportWidthPx = root.width.coerceAtLeast(1),
            viewportHeightPx = root.height.coerceAtLeast(1),
            density = host.density,
            safeInsetsPx = Rect(safeInsets.left, safeInsets.top, safeInsets.right, safeInsets.bottom),
            currentZoomRatio = if (pageHit.isManuallyZoomed) BubbleSessionController.MANUAL_ZOOM_BYPASS_THRESHOLD else 1f,
            sourceRegion = pageHit.sourceRegion?.let(::Rect),
            readingDirection = BubbleReadingDirection.fromReadingMode(host.effectiveMode),
            invertLuma = false,
            displayBitmap = workingBitmap,
            stripTiles = pageHit.stripTiles,
        )
    }

    internal suspend fun obtainFallbackBubbleBitmap(
        targetBook: ReaderBook,
        pageHit: ViewerBubblePageHit,
        slotKey: BubblePageSlotKey,
    ): RetainedBitmap? {
        if (activeFallbackBubbleSlot == slotKey) {
            val cached = activeFallbackBubbleBitmap
            if (cached != null && !cached.isOwnerReleased) return cached
        }
        val maxSide = bubbleCoordinator?.budget?.maxWorkingSide?.takeIf { it > 0 } ?: return null
        val pending = AtomicReference<RetainedBitmap?>(null)
        return try {
            decodeCachedWorkingBitmapInto(targetBook, pageHit, maxSide, pending)
            if (host.isClosing || host.isDestroyed || pending.get() == null) return null
            releaseFallbackBubbleBitmap()
            val decoded = pending.getAndSet(null) ?: return null
            activeFallbackBubbleBitmap = decoded
            activeFallbackBubbleSlot = slotKey
            decoded
        } finally {
            pending.getAndSet(null)?.releaseOwner()
        }
    }

    suspend fun decodeCachedWorkingBitmap(
        targetBook: ReaderBook,
        pageHit: ViewerBubblePageHit,
        maxSide: Int,
    ): RetainedBitmap? {
        val pending = AtomicReference<RetainedBitmap?>(null)
        return try {
            decodeCachedWorkingBitmapInto(targetBook, pageHit, maxSide, pending)
            pending.getAndSet(null)
        } finally {
            pending.getAndSet(null)?.releaseOwner()
        }
    }

    private suspend fun decodeCachedWorkingBitmapInto(
        targetBook: ReaderBook,
        pageHit: ViewerBubblePageHit,
        maxSide: Int,
        outPending: AtomicReference<RetainedBitmap?>,
    ) = withContext(Dispatchers.IO) {
        val stream = host.store.openCachedOnly(targetBook, pageHit.page) ?: return@withContext
        try {
            stream.use { input ->
                val cropBorders = host.viewerSpec?.cropBorders == true && pageHit.sourceRegion == null
                val decoder = ImageDecoder.newInstance(input, cropBorders) ?: return@withContext
                try {
                    if (decoder.width <= 0 || decoder.height <= 0) return@withContext
                    val bounds = pageHit.sourceRegion?.let { r ->
                        Rect(
                            r.left.coerceIn(0, decoder.width - 1),
                            r.top.coerceIn(0, decoder.height - 1),
                            r.right.coerceIn(1, decoder.width),
                            r.bottom.coerceIn(1, decoder.height),
                        )
                    } ?: Rect(0, 0, decoder.width, decoder.height)
                    if (bounds.isEmpty) return@withContext
                    val sample = computeBubbleWorkingSampleSize(bounds.width(), bounds.height(), maxSide)
                    if (!isBubbleWorkingWithinBudget(bounds.width(), bounds.height(), sample, maxSide)) {
                        return@withContext
                    }
                    val raw = decoder.decode(bounds, sample) ?: return@withContext
                    val rot = ((pageHit.rotation % 360) + 360) % 360
                    val finalBitmap = if (rot == 0) {
                        raw
                    } else {
                        val matrix = Matrix().apply { setRotate(rot.toFloat()) }
                        try {
                            Bitmap.createBitmap(raw, 0, 0, raw.width, raw.height, matrix, false)
                        } finally {
                            if (!raw.isRecycled) raw.recycle()
                        }
                    }
                    // Publish into caller-owned AtomicReference before leaving IO so cancel-before-resume
                    // releases the RetainedBitmap in the caller's finally block.
                    val retained = wrapRetainedBitmap(finalBitmap)
                    outPending.getAndSet(retained)?.releaseOwner()
                } finally {
                    decoder.recycle()
                }
            }
        } catch (cancel: CancellationException) {
            throw cancel
        } catch (_: Throwable) {
            // Fall back cleanly when cached working-bitmap decoding fails.
        }
    }

    fun releaseFallbackBubbleBitmap() {
        activeFallbackBubbleBitmap?.releaseOwner()
        activeFallbackBubbleBitmap = null
        activeFallbackBubbleSlot = null
    }

    fun dismissBubblePopup(pageChanged: Boolean = false) {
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

    fun stepBubbleAndAlign(delta: Int) {
        val bubbleCtrl = bubbleController ?: return
        if (bubbleCtrl.stepBubble(delta)) {
            host.viewer?.let(::alignActiveBubbleToViewport)
        }
    }

    fun alignActiveBubbleToViewport(current: ReaderViewer) {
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

    fun refreshBubbleOutlines() {
        bubbleOutlinesJob?.cancel()
        bubbleOutlinesJob = null
        val snapshot = host.config
        val current = host.viewer
        val currentBook = host.book
        val coord = bubbleCoordinator
        val effectiveBubbleCfg = effectiveBubbleConfig(snapshot?.bubbleConfig)
        if (host.isClosing || snapshot == null || current == null || currentBook == null || coord == null ||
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
        val density = host.density
        val offset = childToAncestorPoint(current.view, host.rootView, 0f, 0f) ?: PointF(0f, 0f)
        val rects = mutableListOf<RectF>()
        for (vis in visiblePages) {
            val slotKey = BubblePageSlotKey(
                bookId = currentBook.id,
                pageNumber = vis.page.number,
                half = vis.half,
                cropBorders = host.viewerSpec?.cropBorders == true,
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

    fun releaseAllBitmaps() {
        bubbleGestureJob?.cancel()
        bubbleGestureJob = null
        bubbleOutlinesJob?.cancel()
        bubbleOutlinesJob = null
        lastLongPressTargetForBubble = null
        bubbleOutlinesDp = emptyList()
        dismissFreeLoupe(releaseCache = true)
        releaseFallbackBubbleBitmap()
    }

    fun destroy() {
        releaseAllBitmaps()
        bubbleController?.close()
        bubbleController = null
        bubbleCoordinator = null
    }

    companion object {
        private const val FREE_LOUPE_HD_MAX_SIDE = 2048
        private const val FREE_LOUPE_HD_MAX_PIXELS = 4_194_304L
    }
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
