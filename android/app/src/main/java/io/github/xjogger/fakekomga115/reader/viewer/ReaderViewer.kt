// SPDX-License-Identifier: Apache-2.0
// Chapter transition layout adapted from Mihon v0.21.3 (Mihon contributors).
package io.github.xjogger.fakekomga115.reader.viewer

import android.content.Context
import android.content.res.ColorStateList
import android.graphics.Color
import android.graphics.PointF
import android.graphics.Rect
import android.graphics.RectF
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.RippleDrawable
import android.view.KeyEvent
import android.view.Gravity
import android.view.View
import android.widget.Button
import android.widget.LinearLayout
import android.widget.TextView
import androidx.core.graphics.ColorUtils
import androidx.core.view.children
import androidx.recyclerview.widget.RecyclerView
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.data.PageSize
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.data.ReaderPageStore
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadAppliedOps
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadCapabilities
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadConfig
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadFit
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadPart
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadRequest
import io.github.xjogger.fakekomga115.reader.model.ReaderConfigSnapshot
import io.github.xjogger.fakekomga115.reader.model.ReaderLevelFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderMangaFilter
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.model.ResizeInterpolationMode
import io.github.xjogger.fakekomga115.reader.model.ScaleType
import io.github.xjogger.fakekomga115.reader.model.SpatialFilterSpec
import io.github.xjogger.fakekomga115.reader.model.ZoomStart
import io.github.xjogger.fakekomga115.reader.model.migrateLegacyDownsampleFilter
import io.github.xjogger.fakekomga115.reader.ui.EinkWaterRipple
import io.github.xjogger.fakekomga115.reader.ui.WaterRippleMode
import kotlinx.coroutines.CoroutineScope
import kotlin.math.abs

internal data class LongPressPageTarget(
    val primaryPage: Int,
    val secondaryPage: Int? = null,
    val half: PageHalf = PageHalf.FULL,
    val viewportX: Float = Float.NaN,
    val viewportY: Float = Float.NaN,
)

internal data class ReaderPosition(val page: Int, val half: PageHalf = PageHalf.FULL)

internal data class ChapterTransitionInfo(val currentTitle: String, val adjacentTitle: String?, val forward: Boolean)

internal data class ChapterTransitionAppearance(val background: Int, val invertedColors: Boolean)

internal data class ViewerBubbleRect(
    val x: Float,
    val y: Float,
    val width: Float,
    val height: Float,
)

/**
 * Descriptor of a single resident vertical strip tile inside `WebtoonViewer` so speech-bubble
 * ROI / tight-crop extraction can simultaneously lease adjacent tiles across a strip boundary
 * and stitch them without cutting tall speech bubbles in half.
 */
internal data class ViewerStripTileSlice(
    /** Effective-page Y range represented by the tile's visible band `[effectiveTop, effectiveBottom)`. */
    val effectiveTop: Float,
    val effectiveBottom: Float,
    /** Full effective-page Y span covered by [retained]'s bitmap pixels (including top/bottom halo). */
    val bitmapEffectiveTop: Float,
    val bitmapEffectiveBottom: Float,
    val retained: RetainedBitmap,
    /** `true` when API 26-32 color LUT was already baked into this tile (must NOT feed uncolored guide/UNet). INVARIANT(§6.11) */
    val isColored: Boolean = false,
)

internal data class ViewerBubblePageHit(
    val page: ReaderPage,
    val half: PageHalf,
    val rotation: Int,
    val sourceRegion: Rect?,
    val effectiveSize: PageSize,
    val orientedPoint: PointF,
    val contentScale: Float,
    val isManuallyZoomed: Boolean,
    val spatialBase: RetainedBitmap?,
    val orientedToViewport: (ViewerBubbleRect) -> RectF?,
    val stripTiles: List<ViewerStripTileSlice> = emptyList(),
)

internal data class ViewerBubbleVisiblePage(
    val page: ReaderPage,
    val half: PageHalf,
    val rotation: Int,
    val sourceRegion: Rect?,
    val effectiveSize: PageSize,
    val spatialBase: RetainedBitmap?,
    val orientedToViewport: (ViewerBubbleRect) -> RectF?,
)

/**
 * Effective e-ink server offload session passed into [PagerViewer] / [WebtoonViewer].
 * Always `null` outside e-ink mode or when user opt-in / server capability is inactive.
 */
internal data class EinkOffloadViewerSpec(
    val config: EinkOffloadConfig,
    val capabilities: EinkOffloadCapabilities,
    val levelFilter: ReaderLevelFilter = ReaderLevelFilter.DEFAULT,
    val invertedColors: Boolean = false,
) {
    val isActive: Boolean
        get() = config.enabled && capabilities.isSupportedAndEnabled

    fun buildRequest(
        viewportWidth: Int,
        viewportHeight: Int,
        cropBorders: Boolean,
        part: EinkOffloadPart = EinkOffloadPart.FULL,
        rotate: Int = 0,
        fit: EinkOffloadFit = EinkOffloadFit.CONTAIN,
    ): EinkOffloadRequest? {
        if (!isActive) return null
        return EinkOffloadRequest.fromReaderConfig(
            config = ReaderConfigSnapshot(
                mangaFilter = ReaderMangaFilter(level = levelFilter),
                invertedColors = invertedColors,
                einkOffload = config,
            ),
            capabilities = capabilities,
            viewportWidth = viewportWidth,
            viewportHeight = viewportHeight,
            cropBorders = cropBorders,
            part = part,
            rotate = rotate,
            fit = fit,
        )
    }

    companion object {
        fun fromReaderConfig(
            einkMode: Boolean,
            config: ReaderConfigSnapshot?,
            capabilities: EinkOffloadCapabilities?,
            compareOriginal: Boolean = false,
        ): EinkOffloadViewerSpec? {
            if (!einkMode || config == null || capabilities?.isSupportedAndEnabled != true) return null
            val rawOffload = config.einkOffload.sanitize()
            if (!rawOffload.enabled) return null
            val effectiveOffload = if (!compareOriginal && config.grayscale) {
                rawOffload.copy(gray = true, antiRainbow = false)
            } else {
                rawOffload
            }
            val rawLevel = if (compareOriginal) ReaderLevelFilter.DEFAULT else config.mangaFilter.level.sanitize()
            val effectiveLevel = if (
                rawLevel.enabled && (rawLevel.black != 0 || rawLevel.white != 100 || rawLevel.center != 50)
            ) {
                rawLevel
            } else {
                ReaderLevelFilter.DEFAULT
            }
            val effectiveInvert = !compareOriginal && config.invertedColors
            return EinkOffloadViewerSpec(
                config = effectiveOffload,
                capabilities = capabilities,
                levelFilter = effectiveLevel,
                invertedColors = effectiveInvert,
            )
        }
    }
}

/**
 * Local pipeline actions remaining after applying server-confirmed `X-MA-Applied-Ops`
 * (Frozen Contract v1.2 §3.5 & §5.2).
 */
internal data class EffectiveLocalPipelineOps(
    val cropBorders: Boolean,
    val splitHalf: PageHalf,
    val rotationDegrees: Int,
    val spatialFilter: SpatialFilterSpec,
    val colorLut: PrecomputedColorLut?,
    val filterBitmapDraw: Boolean,
)

internal fun resolveLocalPipelineAfterOffload(
    requestedCropBorders: Boolean,
    requestedHalf: PageHalf,
    requestedRotationDegrees: Int,
    requestedSpatialFilter: SpatialFilterSpec,
    requestedColorLut: PrecomputedColorLut?,
    appliedOps: EinkOffloadAppliedOps,
): EffectiveLocalPipelineOps {
    val skipCrop = appliedOps.skipLocalCropAndSlice
    val skipRotate = appliedOps.skipLocalRotate
    val skipColorAndAntiMoire = appliedOps.skipLocalColorAndAntiMoire
    val skipScaleAndDither = appliedOps.skipLocalScaleAndDither
    return EffectiveLocalPipelineOps(
        cropBorders = requestedCropBorders && !skipCrop,
        splitHalf = if (skipCrop) PageHalf.FULL else requestedHalf,
        rotationDegrees = if (skipRotate) 0 else requestedRotationDegrees,
        spatialFilter = if (skipColorAndAntiMoire || skipScaleAndDither) {
            SpatialFilterSpec.DISABLED
        } else {
            requestedSpatialFilter
        },
        colorLut = if (skipColorAndAntiMoire) null else requestedColorLut?.takeUnless { it.isIdentity },
        filterBitmapDraw = !appliedOps.dithered,
    )
}

internal fun scaleTypeToOffloadFit(scaleType: ScaleType): EinkOffloadFit = when (scaleType) {
    ScaleType.FIT_WIDTH -> EinkOffloadFit.WIDTH
    ScaleType.FIT_HEIGHT -> EinkOffloadFit.HEIGHT
    ScaleType.ORIGINAL_SIZE -> EinkOffloadFit.ORIGINAL
    ScaleType.FIT_SCREEN, ScaleType.STRETCH, ScaleType.SMART_FIT -> EinkOffloadFit.CONTAIN
}

internal data class ViewerSpec(
    val effectiveMode: ReadingMode,
    val scaleType: ScaleType,
    val zoomStart: ZoomStart,
    val landscapeZoom: Boolean,
    val navigateToPan: Boolean,
    val cropBorders: Boolean,
    val dualPageSplit: Boolean,
    val dualPageInvert: Boolean,
    val dualPageRotateToFit: Boolean,
    val dualPageRotateToFitInvert: Boolean,
    val doublePages: Boolean,
    val shiftDoublePages: Boolean,
    val webtoonSidePadding: Int,
    val webtoonDoubleTapZoom: Boolean,
    val webtoonDisableZoomOut: Boolean,
    val pageTransitions: Boolean,
    val alwaysShowChapterTransition: Boolean,
    val autoBackground: Boolean,
    val downsampleFilter: DownsampleFilter = DownsampleFilter.MITCHELL,
    val einkMode: Boolean = false,
    val waterRippleMode: WaterRippleMode = WaterRippleMode.OFF,
    val spatialFilter: SpatialFilterSpec? = null,
    val colorLut: PrecomputedColorLut? = null,
    val einkOffload: EinkOffloadViewerSpec? = null,
) {
    fun effectiveSpatialFilter(): SpatialFilterSpec =
        spatialFilter ?: SpatialFilterSpec.from(migrateLegacyDownsampleFilter(downsampleFilter))

    fun usesWaterRipple(supported: Boolean): Boolean =
        supported && effectiveMode.isHorizontalPaged && waterRippleMode != WaterRippleMode.OFF

    fun instantPageTurns(waterRippleSupported: Boolean): Boolean =
        einkMode || !pageTransitions || usesWaterRipple(waterRippleSupported)

    fun pageHalves(): List<PageHalf> =
        if ((effectiveMode == ReadingMode.RIGHT_TO_LEFT) != dualPageInvert) {
            listOf(PageHalf.RIGHT, PageHalf.LEFT)
        } else {
            listOf(PageHalf.LEFT, PageHalf.RIGHT)
        }

    fun finishesPage(half: PageHalf): Boolean = half == PageHalf.FULL || half != pageHalves().first()
}

internal fun readerKeyDirection(
    keyCode: Int,
    mode: ReadingMode,
    einkMode: Boolean,
    volumeKeys: Boolean,
    invertVolumeKeys: Boolean,
): Boolean? = when (keyCode) {
    KeyEvent.KEYCODE_PAGE_DOWN, KeyEvent.KEYCODE_DPAD_DOWN -> true
    KeyEvent.KEYCODE_PAGE_UP, KeyEvent.KEYCODE_DPAD_UP -> false
    KeyEvent.KEYCODE_DPAD_RIGHT -> mode != ReadingMode.RIGHT_TO_LEFT
    KeyEvent.KEYCODE_DPAD_LEFT -> mode == ReadingMode.RIGHT_TO_LEFT
    KeyEvent.KEYCODE_VOLUME_DOWN -> if (einkMode || volumeKeys) !invertVolumeKeys else null
    KeyEvent.KEYCODE_VOLUME_UP -> if (einkMode || volumeKeys) invertVolumeKeys else null
    else -> null
}

internal fun spatialSpecToLegacyDownsample(spatial: SpatialFilterSpec): DownsampleFilter {
    if (!spatial.enabled) return DownsampleFilter.OFF
    return when (spatial.interpolation) {
        ResizeInterpolationMode.MITCHELL -> DownsampleFilter.MITCHELL
        ResizeInterpolationMode.AREA -> DownsampleFilter.AREA
        ResizeInterpolationMode.BICUBIC -> DownsampleFilter.CATMULL_ROM
        ResizeInterpolationMode.LANCZOS3,
        ResizeInterpolationMode.SPLINE36,
        ResizeInterpolationMode.BILINEAR,
        -> DownsampleFilter.LANCZOS3
    }
}

internal interface ReaderViewer {
    val view: View
    val position: ReaderPosition? get() = null
    val currentVisiblePages: List<Int> get() = position?.page?.let(::listOf).orEmpty()
    val adjacentPreloadedPages: Set<Int> get() = emptySet()
    fun move(forward: Boolean)
    fun moveSide(right: Boolean)
    fun seek(page: Int)
    fun refreshTransitions()
    fun updateDownsampleFilter(filter: DownsampleFilter)
    fun updateFilterPipeline(spatial: SpatialFilterSpec, colorLut: PrecomputedColorLut?) {
        updateDownsampleFilter(spatialSpecToLegacyDownsample(spatial))
    }
    fun updateEinkOffload(offload: EinkOffloadViewerSpec?) {}
    fun offloadRequestsForPrefetch(page: ReaderPage): List<EinkOffloadRequest> = emptyList()
    fun hitTestBubblePage(viewportX: Float, viewportY: Float): ViewerBubblePageHit? = null
    fun visibleBubblePages(): List<ViewerBubbleVisiblePage> = emptyList()
    fun alignViewportToBubble(pageNumber: Int, half: PageHalf, viewportRect: RectF) {}
    fun updateTransitionAppearance()
    fun recycle()
}

internal interface ViewerEvents {
    val transitionAppearance: ChapterTransitionAppearance
    fun selected(page: Int?) = Unit
    fun shouldRefreshOnPageTurn(): Boolean = false
    fun refreshAfterPageTurn() = Unit
    fun turned() {
        if (shouldRefreshOnPageTurn()) refreshAfterPageTurn()
    }
    fun viewed(page: Int, pageFinished: Boolean = true, half: PageHalf = PageHalf.FULL)
    fun tap(x: Float, y: Float)
    fun longPress(target: LongPressPageTarget)
    fun toggleControls()
    fun pageError(error: Throwable)
    fun transition(forward: Boolean)
    fun transitionInfo(forward: Boolean): ChapterTransitionInfo
    fun offerLowBandwidth(bytesHint: Long, elapsedMs: Long): Boolean = false
    fun enableLowBandwidth(bookId: String, pageNumber: Int?) = Unit
    fun dismissLowBandwidth(bookId: String) = Unit
    fun pageBackgroundDetected(color: Int)
}

internal fun createReaderViewer(
    context: Context,
    scope: CoroutineScope,
    store: ReaderPageStore,
    book: ReaderBook,
    pages: List<ReaderPage>,
    spec: ViewerSpec,
    events: ViewerEvents,
    startPage: Int,
    startHalf: PageHalf = PageHalf.FULL,
    waterRipple: EinkWaterRipple = EinkWaterRipple.process,
): ReaderViewer =
    if (spec.effectiveMode.isWebtoonType) WebtoonViewer(context, scope, store, book, pages, spec, events, startPage, startHalf)
    else PagerViewer(context, scope, store, book, pages, spec, events, startPage, startHalf, waterRipple)

internal fun Context.dp(value: Int): Int = (resources.displayMetrics.density * value + .5f).toInt()

internal fun View.containsTouch(parent: View, x: Float, y: Float): Boolean {
    if (!isShown || width == 0 || height == 0) return false
    val parentLocation = IntArray(2)
    val location = IntArray(2)
    parent.getLocationInWindow(parentLocation)
    getLocationInWindow(location)
    val localX = parentLocation[0] + x - location[0]
    val localY = parentLocation[1] + y - location[1]
    return localX >= 0 && localX < width && localY >= 0 && localY < height
}

/**
 * Maps a point from [child]'s local unscaled coordinate space into [ancestor]'s coordinate
 * space, accounting for layout bounds, `translationX/Y`, `scaleX/Y`, `pivotX/Y`, and parent
 * `scrollX/Y` along the entire ancestor chain.
 */
internal fun childToAncestorPoint(child: View, ancestor: View, x: Float, y: Float): PointF? {
    var cx = x
    var cy = y
    var cur: View = child
    while (cur !== ancestor) {
        val parent = cur.parent as? View ?: return null
        cx = cur.left + cur.translationX + cur.pivotX + (cx - cur.pivotX) * cur.scaleX - parent.scrollX
        cy = cur.top + cur.translationY + cur.pivotY + (cy - cur.pivotY) * cur.scaleY - parent.scrollY
        cur = parent
    }
    return if (cx.isFinite() && cy.isFinite()) PointF(cx, cy) else null
}

/**
 * Exact algebraic inverse of [childToAncestorPoint]: maps a point from [ancestor]'s
 * coordinate space into [child]'s local unscaled coordinate space.
 */
internal fun ancestorToChildPoint(child: View, ancestor: View, x: Float, y: Float): PointF? {
    val chain = ArrayList<View>(8)
    var cur: View = child
    while (cur !== ancestor) {
        chain.add(cur)
        cur = cur.parent as? View ?: return null
    }
    var cx = x
    var cy = y
    for (i in chain.lastIndex downTo 0) {
        val node = chain[i]
        val parent = node.parent as? View ?: return null
        val sx = node.scaleX
        val sy = node.scaleY
        if (!sx.isFinite() || !sy.isFinite() || abs(sx) < 1e-6f || abs(sy) < 1e-6f) return null
        cx = node.pivotX + (cx + parent.scrollX - node.left - node.translationX - node.pivotX) / sx
        cy = node.pivotY + (cy + parent.scrollY - node.top - node.translationY - node.pivotY) / sy
    }
    return if (cx.isFinite() && cy.isFinite()) PointF(cx, cy) else null
}

internal fun RecyclerView.updateTransitionAppearance() {
    children.filterIsInstance<ReaderTransitionView>().forEach { it.updateAppearance() }
}

internal class ReaderTransitionView(context: Context, private val events: ViewerEvents) : LinearLayout(context) {
    private val currentHeading = label(15, bold = true)
    private val currentTitle = label(20)
    private val adjacentHeading = label(15, bold = true)
    private val adjacentTitle = label(20)
    private val labels = listOf(currentHeading, currentTitle, adjacentHeading, adjacentTitle)
    private var forward = true
    private val action = Button(context).apply {
        isAllCaps = false
        minimumHeight = context.dp(48)
        setPadding(context.dp(16), 0, context.dp(16), 0)
        setOnClickListener { events.transition(forward) }
    }
    private var appearance: ChapterTransitionAppearance? = null

    init {
        orientation = VERTICAL
        gravity = Gravity.CENTER
        setPadding(context.dp(24), context.dp(16), context.dp(24), context.dp(16))
        addView(currentHeading)
        addView(currentTitle)
        addView(adjacentHeading, LayoutParams(-1, -2).apply { topMargin = context.dp(16) })
        addView(adjacentTitle)
        addView(action, LayoutParams(-2, -2).apply { topMargin = context.dp(20) })
        updateAppearance()
    }

    override fun onAttachedToWindow() {
        super.onAttachedToWindow()
        updateAppearance()
    }

    fun bind(forward: Boolean, alwaysShow: Boolean = true) {
        this.forward = forward
        val info = events.transitionInfo(forward)
        val show = alwaysShow || info.adjacentTitle == null
        currentHeading.text = AppStrings.tr("已完成：")
        currentTitle.text = info.currentTitle
        adjacentHeading.text = when {
            info.adjacentTitle == null -> if (info.forward) AppStrings.tr("ℹ 已是最后一卷") else AppStrings.tr("ℹ 已是第一卷")
            info.forward -> AppStrings.tr("下一卷：")
            else -> AppStrings.tr("上一卷：")
        }
        adjacentTitle.text = info.adjacentTitle
        currentHeading.visibility = if (show) VISIBLE else INVISIBLE
        currentTitle.visibility = if (show) VISIBLE else INVISIBLE
        adjacentHeading.visibility = if (show) VISIBLE else INVISIBLE
        adjacentTitle.visibility = if (info.adjacentTitle == null) GONE else currentTitle.visibility
        action.text = if (forward) AppStrings.tr("阅读下一卷") else AppStrings.tr("阅读上一卷")
        action.visibility = if (show && info.adjacentTitle != null) VISIBLE else GONE
    }

    fun hitsAction(parent: View, x: Float, y: Float) = action.containsTouch(parent, x, y)

    fun updateAppearance() {
        val current = events.transitionAppearance
        if (current == appearance) return
        appearance = current

        val luminance = ColorUtils.calculateLuminance(current.background)
        // Auto-detected midtones can fail white text contrast before they reach the light-background threshold.
        val darkText = luminance > 0.45 || 1.05 / (luminance + 0.05) < 4.5
        // Only the viewport is filtered. Neutral colors also survive its grayscale matrix unchanged.
        val foreground = if (darkText != current.invertedColors) Color.BLACK else Color.WHITE
        val shadow = if (current.invertedColors) Color.WHITE else Color.BLACK
        val inverse = if (foreground == Color.WHITE) Color.BLACK else Color.WHITE
        action.setTextColor(inverse)
        action.background = RippleDrawable(ColorStateList.valueOf(ColorUtils.setAlphaComponent(inverse, 64)),
            GradientDrawable().apply {
                cornerRadius = context.dp(8).toFloat()
                setColor(foreground)
            }, null)
        labels.forEach {
            it.setTextColor(foreground)
            it.setShadowLayer(if (darkText) 0f else context.dp(2).toFloat(), 0f, 1f, shadow)
        }
    }

    private fun label(size: Int, bold: Boolean = false) = TextView(context).apply {
        gravity = Gravity.CENTER
        textSize = size.toFloat()
        if (bold) setTypeface(typeface, Typeface.BOLD)
    }
}
