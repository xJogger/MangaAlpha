// SPDX-License-Identifier: Apache-2.0
// Recycler layout, zoom and strip rendering adapted from Mihon v0.21.3.
package io.github.xjogger.fakekomga115.reader.viewer

import android.content.Context
import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Matrix
import android.graphics.Paint
import android.graphics.PointF
import android.graphics.Rect
import android.graphics.RectF
import android.os.SystemClock
import android.view.GestureDetector
import android.view.Gravity
import android.view.HapticFeedbackConstants
import android.view.MotionEvent
import android.view.ScaleGestureDetector
import android.view.View
import android.view.ViewConfiguration
import android.view.ViewGroup
import android.widget.FrameLayout
import android.widget.TextView
import androidx.recyclerview.widget.LinearLayoutManager
import androidx.recyclerview.widget.RecyclerView
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.data.PageSize
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.data.ReaderPageStore
import io.github.xjogger.fakekomga115.reader.data.pageImageRegion
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadAppliedOps
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadCapabilities
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadFit
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadPart
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadRequest
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.model.SpatialFilterSpec
import io.github.xjogger.fakekomga115.reader.model.migrateLegacyDownsampleFilter
import io.github.xjogger.fakekomga115.reader.ui.FreeLoupeTouchOutcome
import io.github.xjogger.fakekomga115.reader.ui.FreeLoupeTouchStateMachine
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import tachiyomi.decoder.ImageDecoder
import java.io.IOException
import java.nio.ByteBuffer
import kotlin.math.abs
import kotlin.math.ceil
import kotlin.math.floor
import kotlin.math.roundToInt

private data class StripPage(val page: ReaderPage, val half: PageHalf = PageHalf.FULL)

internal data class StripTile(
    val bitmap: Bitmap,
    val extraTop: Float = 0f,
    val extraBottom: Float = 0f,
    val retained: RetainedBitmap = RetainedBitmap(bitmap),
    val isColored: Boolean = false,
) {
    fun releaseOwner() = retained.releaseOwner()
}

internal data class StripRegion(val bounds: Rect, val rotation: Int) {
    val size = if (rotation == 0) PageSize(bounds.width(), bounds.height())
    else PageSize(bounds.height(), bounds.width())

    fun decode(
        plan: StripImageView.Plan, index: Int, filter: DownsampleFilter, decodeRegion: (Rect, Int) -> Bitmap?,
    ): StripTile = decode(
        plan = plan,
        index = index,
        spatialSpec = SpatialFilterSpec.from(migrateLegacyDownsampleFilter(filter)),
        colorLut = null,
        cancelBuf = null,
        jobEpoch = 0,
        maxTargetPixels = PageResampler.MAX_TARGET_PIXELS_MODERN,
        einkMode = false,
        decodeRegion = decodeRegion,
    )

    fun decode(
        plan: StripImageView.Plan,
        index: Int,
        spatialSpec: SpatialFilterSpec,
        colorLut: PrecomputedColorLut? = null,
        cancelBuf: ByteBuffer? = null,
        jobEpoch: Int = 0,
        maxTargetPixels: Long = PageResampler.MAX_TARGET_PIXELS_MODERN,
        einkMode: Boolean = false,
        decodeRegion: (Rect, Int) -> Bitmap?,
    ): StripTile {
        val start = index * plan.stride
        val end = plan.endOf(index)
        val step = size.height.toDouble() / plan.height
        val top = start * step
        val bottom = if (end == plan.height) size.height.toDouble() else end * step
        val systemScaling = !spatialSpec.enabled
        var sample = plan.sample
        var firstRow: Int
        var endRow: Int
        fun rectForRows(rowStart: Int, rowEnd: Int): Rect = when (rotation) {
            90 -> Rect(bounds.left + rowStart, bounds.top, bounds.left + rowEnd, bounds.bottom)
            270 -> Rect(bounds.right - rowEnd, bounds.top, bounds.right - rowStart, bounds.bottom)
            else -> Rect(bounds.left, bounds.top + rowStart, bounds.right, bounds.top + rowEnd)
        }
        if (systemScaling) {
            // The decoded bitmap itself becomes the display texture.
            while (size.width.toLong() > 4096L * sample) sample *= 2
            var rowStart: Int
            var rowEnd: Int
            while (true) {
                rowStart = (floor(top / sample).toInt() * sample).coerceAtLeast(0)
                rowEnd = (ceil(bottom / sample).toInt() * sample).coerceAtMost(size.height)
                if ((rowEnd - rowStart).toLong() <= 4096L * sample) break
                sample *= 2
            }
            firstRow = rowStart
            endRow = rowEnd
        } else {
            // Filtered tiles share their sampling grid and expand both source-space descreen
            // halo, resampling kernel support, and target-space USM halo to eliminate strip seams.
            val fullHalo = PageResampler.computeSourceHaloRows(spatialSpec, step, sample)
            firstRow = (floor((top - fullHalo) / sample).toInt() * sample).coerceAtLeast(0)
            endRow = (ceil((bottom + fullHalo) / sample).toInt() * sample).coerceAtMost(size.height)
            val probe = rectForRows(firstRow, endRow)
            if (PageResampler.decodeSample(probe.width(), probe.height()) > sample) {
                val minimalHalo = 3.0 * maxOf(step, sample.toDouble()) + sample
                firstRow = (floor((top - minimalHalo) / sample).toInt() * sample).coerceAtLeast(0)
                endRow = (ceil((bottom + minimalHalo) / sample).toInt() * sample).coerceAtMost(size.height)
            }
        }
        val region = rectForRows(firstRow, endRow)
        if (PageResampler.decodeSample(region.width(), region.height()) > sample) {
            throw IOException("Strip exceeds decode budget")
        }
        val decoded = decodeRegion(region, sample) ?: throw IOException("Unable to decode strip")
        val activeLut = colorLut?.takeUnless { it.isIdentity }
        if (systemScaling) {
            var bitmap = decoded
            if (rotation != 0) {
                var rotated: Bitmap? = null
                try {
                    val matrix = Matrix().apply { setRotate(rotation.toFloat()) }
                    rotated = Bitmap.createBitmap(decoded, 0, 0, decoded.width, decoded.height, matrix, false)
                    bitmap = rotated
                } finally {
                    if (rotated !== decoded) decoded.recycle()
                }
            }
            if (activeLut != null) {
                if (PageResampler.isCancelled(cancelBuf, jobEpoch)) {
                    bitmap.recycle()
                    throw CancellationException("Webtoon strip color filter cancelled")
                }
                bitmap = ColorFilteredRegionDecoder.applyLutToDecodedBitmap(bitmap, activeLut)
            }
            return StripTile(
                bitmap = bitmap,
                extraTop = ((top - firstRow) / step).toFloat(),
                extraBottom = ((endRow - bottom) / step).toFloat(),
                isColored = activeLut != null,
            )
        }
        val decodedWidth = if (rotation == 0) decoded.width else decoded.height
        val decodedHeight = if (rotation == 0) decoded.height else decoded.width
        val decodedScale = decodedHeight.toDouble() / (endRow - firstRow)
        val layoutWidth = plan.width.coerceAtMost(PageResampler.MAX_TARGET_EDGE)
        val layoutHeight = ((end - start).toDouble() * layoutWidth / plan.width).roundToInt().coerceAtLeast(1)
        // Lock all strip tiles (including shorter trailing strips) to the full-page horizontal
        // downscale ratio so scale-adaptive descreen/USM stays seamless across strip boundaries. INVARIANT(§6.10)
        val fullPageScaleRatio = if (decodedWidth > 0) layoutWidth.toDouble() / decodedWidth.toDouble() else 0.0
        val filtered = PageResampler.renderSpatialDecoded(
            decoded = decoded,
            targetW = layoutWidth,
            targetH = layoutHeight,
            spatialSpec = spatialSpec,
            rotation = rotation,
            top = (top - firstRow) * decodedScale,
            bottom = ((bottom - firstRow) * decodedScale).coerceAtMost(decodedHeight.toDouble()),
            cancelBuf = cancelBuf,
            jobEpoch = jobEpoch,
            maxTargetPixels = maxTargetPixels,
            einkMode = einkMode,
            overrideScaleRatio = fullPageScaleRatio,
        )
        if (activeLut != null) {
            val colored = try {
                if (filtered.isMutable && filtered.config == Bitmap.Config.ARGB_8888) {
                    if (!activeLut.applyInPlace(filtered, cancelBuf, jobEpoch)) {
                        filtered.recycle()
                        throw CancellationException("Webtoon strip color LUT cancelled")
                    }
                    filtered
                } else {
                    val copy = activeLut.createColoredCopy(filtered, cancelBuf, jobEpoch)
                    filtered.recycle()
                    copy ?: throw CancellationException("Webtoon strip color LUT cancelled")
                }
            } catch (t: Throwable) {
                if (!filtered.isRecycled) filtered.recycle()
                throw t
            }
            return StripTile(colored, isColored = true)
        }
        return StripTile(filtered, isColored = false)
    }
}

internal fun webtoonStepDelta(viewportHeight: Int, forward: Boolean, remainingPixels: Int? = null): Int {
    val step = (viewportHeight.coerceAtLeast(0) * .85f).roundToInt()
    val distance = remainingPixels?.let { step.coerceAtMost(it.coerceAtLeast(0)) } ?: step
    return if (forward) distance else -distance
}

internal class WebtoonViewer(
    context: Context,
    private val scope: CoroutineScope,
    private val store: ReaderPageStore,
    private val book: ReaderBook,
    private val pages: List<ReaderPage>,
    private val spec: ViewerSpec,
    private val events: ViewerEvents,
    start: Int,
    startHalf: PageHalf = PageHalf.FULL,
) : ReaderViewer, FreeLoupeGestureHost {
    private val maxTargetPixels = PageResampler.recommendedMaxTargetPixels(
        einkMode = spec.einkMode,
        lowRam = PageResampler.isLowRamDevice(context),
    )
    private var spatialSpec: SpatialFilterSpec = spec.effectiveSpatialFilter()
    private var colorLut: PrecomputedColorLut? = spec.colorLut?.takeUnless { it.isIdentity }
    private var einkOffload: EinkOffloadViewerSpec? = if (spec.einkMode) spec.einkOffload?.takeIf { it.isActive } else null
    private var filterRevision = 0
    private val cancelBuf: ByteBuffer = PageResampler.createCancelBuffer(0)
    private var filterEpoch = 0
    private var progressHolder: StripHolder? = null
    private val layout = WebtoonLayoutManager(context)
    private var strips = buildStrips()
    private var focus = start.coerceIn(1, pages.size.coerceAtLeast(1))
    private var focusHalf = startHalf.takeIf { spec.dualPageSplit } ?: PageHalf.FULL
    override val position: ReaderPosition
        get() = ReaderPosition(focus, focusHalf)
    private val sizes = mutableMapOf<StripPage, PageSize>()
    private val pinnedPages = linkedSetOf<Int>()
    private val adapter = Pages()
    private var closed = false
    private var repageScheduled = false
    private var skipScheduled = false
    private var skippedTransition: Boolean? = null
    private var lastColor: Int? = null
    private var tappedTransition: Boolean? = null
    private val recycler = WebtoonRecyclerView(
        context, layout, spec, events, ::updateViewport, ::hitsActionAt, ::longPressTarget, ::swipePastEdge, ::tap, ::stepPage,
        ::hitTestFreeLoupe,
    )
    override val view: View get() = recycler

    init {
        recycler.list.adapter = adapter
        if (spec.effectiveMode == ReadingMode.CONTINUOUS_VERTICAL) {
            recycler.list.addItemDecoration(object : RecyclerView.ItemDecoration() {
                override fun getItemOffsets(outRect: Rect, view: View, parent: RecyclerView, state: RecyclerView.State) {
                    val position = parent.getChildAdapterPosition(view)
                    if (position in 1 until strips.size) outRect.bottom = context.dp(16)
                }
            })
        }
        scrollToFocus()
    }

    private fun buildStrips(): List<StripPage> = buildList {
        val halves = spec.pageHalves()
        for (page in pages) {
            if (spec.dualPageSplit && page.size?.wide == true) {
                for (half in halves) add(StripPage(page, half))
            } else {
                add(StripPage(page))
            }
        }
    }

    private fun requestRepage() {
        if (repageScheduled) return
        repageScheduled = true
        recycler.post {
            repageScheduled = false
            if (closed) return@post
            val next = buildStrips()
            if (next == strips) return@post
            val first = layout.findFirstVisibleItemPosition()
            val anchor = strips.getOrNull(first - 1)
            // A newly split page must begin on its first half when it is the viewport anchor.
            val top = layout.findViewByPosition(first)?.top ?: 0
            val exact = next.indexOf(anchor)
            val position = when {
                first == strips.size + 1 -> next.size + 1
                exact >= 0 -> exact + 1
                anchor != null -> {
                    val restored = if (anchor.page.number == focus && focusHalf != PageHalf.FULL) {
                        next.indexOfFirst { it.page == anchor.page && it.half == focusHalf }
                    } else {
                        -1
                    }
                    (if (restored >= 0) restored else next.indexOfFirst { it.page == anchor.page }) + 1
                }
                else -> 0
            }
            strips = next
            adapter.notifyDataSetChanged()
            layout.scrollToPositionWithOffset(position, if (anchor != null && exact < 0) maxOf(0, top) else top)
        }
    }

    override fun move(forward: Boolean) = stepPage(forward)

    private fun stepPage(forward: Boolean) {
        val direction = if (forward) 1 else -1
        val list = recycler.list
        if (tappedTransition == forward || !list.canScrollVertically(direction) ||
            (skipsTransition(forward) && seesTransition(forward))
        ) {
            events.transition(forward)
            return
        }
        val edge = if (spec.einkMode) transitionView(forward) else null
        val remaining = edge?.let {
            if (forward) layout.getDecoratedBottom(it) - (list.height - list.paddingBottom)
            else list.paddingTop - layout.getDecoratedTop(it)
        }
        val distance = webtoonStepDelta(list.height - list.paddingTop - list.paddingBottom, forward, remaining)
        if (distance == 0) return
        if (spec.pageTransitions && !spec.einkMode) {
            list.smoothScrollBy(0, distance)
        } else {
            list.scrollBy(0, distance)
            if (spec.einkMode) events.turned()
        }
    }

    override fun moveSide(right: Boolean) = move(right)

    override fun seek(page: Int) {
        if (pages.isEmpty()) return
        focus = page.coerceIn(1, pages.size)
        focusHalf = PageHalf.FULL
        scrollToFocus()
    }

    private fun scrollToFocus() {
        if (pages.isEmpty()) return
        val position = strips.indexOfFirst { it.page.number == focus && it.half == focusHalf }
            .takeIf { it >= 0 } ?: strips.indexOfFirst { it.page.number == focus }
        if (position >= 0) {
            val strip = strips[position]
            val pendingHalf = strip.half == PageHalf.FULL && spec.dualPageSplit && strip.page.size == null
            if (!pendingHalf) focusHalf = strip.half
            layout.scrollToPositionWithOffset(position + 1, 0)
        }
    }

    override fun recycle() {
        closed = true
        syncPinnedPages(emptySet())
        recycler.setFreeLoupeGesture(false, null)
        recycler.list.adapter = null
    }

    private fun syncPinnedPages(visible: Set<Int>) {
        if (pinnedPages == visible) return
        for (pageNumber in visible) {
            if (pageNumber !in pinnedPages) store.pinPage(book.id, pageNumber)
        }
        val iter = pinnedPages.iterator()
        while (iter.hasNext()) {
            val oldPage = iter.next()
            if (oldPage !in visible) {
                store.unpinPage(book.id, oldPage)
                iter.remove()
            }
        }
        pinnedPages.addAll(visible)
    }

    override fun setFreeLoupeGesture(enabled: Boolean, listener: FreeLoupeGestureListener?) {
        recycler.setFreeLoupeGesture(enabled && !spec.einkMode && !closed, listener)
    }

    override fun cancelFreeLoupeGesture() {
        recycler.cancelFreeLoupeGesture()
    }

    private fun hitTestFreeLoupe(viewportX: Float, viewportY: Float, clampToPage: Boolean): ViewerFreeLoupeSample? {
        if (closed) return null
        val list = recycler.list
        for (i in 0 until list.childCount) {
            val holder = list.getChildViewHolder(list.getChildAt(i)) as? StripHolder ?: continue
            holder.hitTestFreeLoupe(viewportX, viewportY, clampToPage = false)?.let { return it }
        }
        if (!clampToPage) return null
        var bestHolder: StripHolder? = null
        var bestDist = Float.MAX_VALUE
        for (i in 0 until list.childCount) {
            val child = list.getChildAt(i)
            val holder = list.getChildViewHolder(child) as? StripHolder ?: continue
            val pt = ancestorToChildPoint(holder.image, recycler, viewportX, viewportY) ?: continue
            val dx = when {
                pt.x < 0f -> -pt.x
                pt.x > holder.image.width -> pt.x - holder.image.width
                else -> 0f
            }
            val dy = when {
                pt.y < 0f -> -pt.y
                pt.y > holder.image.height -> pt.y - holder.image.height
                else -> 0f
            }
            val dist = dx * dx + dy * dy
            if (dist < bestDist) {
                bestDist = dist
                bestHolder = holder
            }
        }
        return bestHolder?.hitTestFreeLoupe(viewportX, viewportY, clampToPage = true)
    }

    override fun refreshTransitions() {
        adapter.notifyItemChanged(0)
        adapter.notifyItemChanged(adapter.itemCount - 1)
        scheduleChapterJump()
    }

    override fun updateDownsampleFilter(filter: DownsampleFilter) {
        updateFilterPipeline(SpatialFilterSpec.from(migrateLegacyDownsampleFilter(filter)), colorLut)
    }

    override fun updateFilterPipeline(spatial: SpatialFilterSpec, colorLut: PrecomputedColorLut?) {
        val nextSpatial = if (spatial.enabled) {
            SpatialFilterSpec.from(spatial.toAntiMoireFilter())
        } else {
            SpatialFilterSpec.DISABLED
        }
        val nextColorLut = colorLut?.takeUnless { it.isIdentity }
        if (spatialSpec == nextSpatial && this.colorLut?.signature == nextColorLut?.signature) return
        spatialSpec = nextSpatial
        this.colorLut = nextColorLut
        filterRevision++
        filterEpoch++
        PageResampler.cancelEpoch(cancelBuf, filterEpoch)
        for (index in 0 until recycler.list.childCount) {
            val child = recycler.list.getChildAt(index)
            (recycler.list.getChildViewHolder(child) as? StripHolder)?.image?.setFilterRevision(filterRevision)
        }
        updateViewport()
    }

    override fun updateEinkOffload(offload: EinkOffloadViewerSpec?) {
        val nextOffload = if (spec.einkMode) offload?.takeIf { it.isActive } else null
        if (einkOffload == nextOffload) return
        einkOffload = nextOffload
        sizes.clear()
        for (index in 0 until recycler.list.childCount) {
            val child = recycler.list.getChildAt(index)
            (recycler.list.getChildViewHolder(child) as? StripHolder)?.reloadForOffloadChange()
        }
        updateViewport()
    }

    override fun offloadRequestsForPrefetch(page: ReaderPage): List<EinkOffloadRequest> {
        if (!spec.einkMode || einkOffload == null) return emptyList()
        val matchingStrips = strips.filter { it.page.number == page.number }
        val rotation = requestedRotationFor(page.size)
        if (matchingStrips.isEmpty()) {
            return listOfNotNull(buildOffloadRequest(PageHalf.FULL, rotation))
        }
        return matchingStrips.mapNotNull { strip ->
            buildOffloadRequest(strip.half, rotation)
        }
    }

    private fun requestedRotationFor(size: PageSize?): Int = when {
        !spec.dualPageRotateToFit || spec.dualPageSplit || size?.wide != true -> 0
        spec.dualPageRotateToFitInvert -> 270
        else -> 90
    }

    private fun offloadStripWidth(): Int {
        val dm = recycler.resources.displayMetrics
        val baseW = if (recycler.width > 0) recycler.width else dm.widthPixels.coerceAtLeast(EinkOffloadCapabilities.MIN_EDGE)
        val pad = (baseW * (spec.webtoonSidePadding.coerceIn(0, 25) / 100f)).roundToInt()
        return (baseW - pad * 2).coerceAtLeast(EinkOffloadCapabilities.MIN_EDGE)
    }

    private fun buildOffloadRequest(half: PageHalf, rotate: Int): EinkOffloadRequest? {
        if (!spec.einkMode) return null
        val activeOffload = einkOffload ?: return null
        return activeOffload.buildRequest(
            viewportWidth = offloadStripWidth(),
            viewportHeight = 0,
            cropBorders = spec.cropBorders,
            part = EinkOffloadPart.fromPageHalf(half),
            rotate = rotate,
            fit = EinkOffloadFit.WIDTH,
        )
    }

    override fun hitTestBubblePage(viewportX: Float, viewportY: Float): ViewerBubblePageHit? {
        if (closed) return null
        val list = recycler.list
        for (i in 0 until list.childCount) {
            val holder = list.getChildViewHolder(list.getChildAt(i)) as? StripHolder ?: continue
            holder.hitTestBubblePage(viewportX, viewportY)?.let { return it }
        }
        return null
    }

    override fun visibleBubblePages(): List<ViewerBubbleVisiblePage> {
        if (closed) return emptyList()
        val list = recycler.list
        val visible = Rect()
        val results = mutableListOf<ViewerBubbleVisiblePage>()
        for (i in 0 until list.childCount) {
            val child = list.getChildAt(i)
            val holder = list.getChildViewHolder(child) as? StripHolder ?: continue
            if (child.getLocalVisibleRect(visible)) {
                holder.toVisibleBubblePage()?.let(results::add)
            }
        }
        return results
    }

    override fun alignViewportToBubble(pageNumber: Int, half: PageHalf, viewportRect: RectF) {
        if (closed) return
        val viewportHeight = recycler.height
        if (viewportHeight <= 0 || viewportRect.isEmpty) return
        val bandTop = viewportHeight * 0.15f
        val bandBottom = viewportHeight * 0.85f
        if (viewportRect.top >= bandTop && viewportRect.bottom <= bandBottom) return
        val dy = if (viewportRect.height() >= bandBottom - bandTop) {
            (viewportRect.centerY() - viewportHeight * 0.5f).roundToInt()
        } else if (viewportRect.top < bandTop) {
            (viewportRect.top - bandTop).roundToInt()
        } else {
            (viewportRect.bottom - bandBottom).roundToInt()
        }
        if (dy == 0) return
        val list = recycler.list
        if (!list.canScrollVertically(if (dy > 0) 1 else -1)) return
        if (spec.einkMode || !spec.pageTransitions) {
            list.scrollBy(0, dy)
        } else {
            list.smoothScrollBy(0, dy)
        }
    }

    override fun updateTransitionAppearance() = recycler.list.updateTransitionAppearance()

    private fun skipsTransition(forward: Boolean): Boolean =
        !spec.alwaysShowChapterTransition && events.transitionInfo(forward).adjacentTitle != null

    private fun transitionView(forward: Boolean): View? =
        layout.findViewByPosition(if (forward) strips.size + 1 else 0)

    private fun seesTransition(forward: Boolean): Boolean {
        val row = transitionView(forward) ?: return false
        return row.bottom > 0 && row.top < recycler.height
    }

    private fun swipePastEdge(forward: Boolean) {
        if (!seesTransition(forward)) return
        skippedTransition = forward
        events.transition(forward)
    }

    private fun scheduleChapterJump() {
        if (spec.alwaysShowChapterTransition || skipScheduled) return
        skipScheduled = true
        recycler.post {
            skipScheduled = false
            if (closed || recycler.list.scrollState != RecyclerView.SCROLL_STATE_IDLE) return@post
            val forward = when {
                !recycler.list.canScrollVertically(1) && seesTransition(true) -> true
                !recycler.list.canScrollVertically(-1) && seesTransition(false) -> false
                else -> {
                    skippedTransition = null
                    return@post
                }
            }
            if (skippedTransition != forward && skipsTransition(forward)) {
                skippedTransition = forward
                events.transition(forward)
            }
        }
    }

    private fun updateViewport() {
        if (closed) return
        val visible = Rect()
        val visiblePages = linkedSetOf<Int>()
        var primary: StripHolder? = null
        var primaryHeight = 0
        val list = recycler.list
        for (i in 0 until list.childCount) {
            val child = list.getChildAt(i)
            val holder = list.getChildViewHolder(child) as? StripHolder
            if (child is ReaderTransitionView && recycler.height > 0 && child.minimumHeight != recycler.height) {
                child.minimumHeight = recycler.height
            }
            val onScreen = child.getLocalVisibleRect(visible)
            holder?.showRegion(if (onScreen) visible else null)
            if (onScreen) {
                holder?.strip?.page?.number?.let(visiblePages::add)
            }
            if (onScreen && visible.height() >= primaryHeight) {
                primaryHeight = visible.height()
                primary = holder
            }
        }
        syncPinnedPages(visiblePages)
        if (progressHolder !== primary) progressHolder?.observeLoading(false)
        progressHolder = primary
        primary?.observeLoading(true)
        primary?.strip?.let { strip ->
            val pendingHalf = focus == strip.page.number && strip.half == PageHalf.FULL &&
                spec.dualPageSplit && strip.page.size == null
            focus = strip.page.number
            if (!pendingHalf) focusHalf = strip.half
        }
        events.selected(primary?.strip?.page?.number)
        primary?.let {
            it.failure?.let(events::pageError)
            if (it.ready) {
                it.edgeColor?.takeIf { color -> color != lastColor }?.let { color ->
                    lastColor = color
                    events.pageBackgroundDetected(color)
                }
                it.strip?.let { strip ->
                    events.viewed(strip.page.number, pageFinished = spec.finishesPage(strip.half), half = strip.half)
                }
            }
        }
        scheduleChapterJump()
    }

    private fun longPressTarget(x: Float, y: Float): LongPressPageTarget? {
        val holder = holderAt(x, y) ?: return null
        return holder.strip?.let {
            LongPressPageTarget(it.page.number, half = it.half, viewportX = x, viewportY = y)
        }
    }

    private fun holderAt(x: Float, y: Float): StripHolder? {
        val list = recycler.list
        val child = list.findChildViewUnder(x - list.translationX, y) ?: return null
        return list.getChildViewHolder(child) as? StripHolder
    }

    private fun hitsActionAt(x: Float, y: Float): Boolean {
        val list = recycler.list
        return when (val child = list.findChildViewUnder(x - list.translationX, y)) {
            is ReaderTransitionView -> child.hitsAction(recycler, x, y)
            else -> (child?.let(list::getChildViewHolder) as? StripHolder)?.hitsAction(recycler, x, y) == true
        }
    }

    private fun tap(x: Float, y: Float) {
        val list = recycler.list
        val child = list.findChildViewUnder(x * recycler.width - list.translationX, y * recycler.height)
        tappedTransition = if (child is ReaderTransitionView) child === transitionView(true) else null
        try {
            events.tap(x, y)
        } finally {
            tappedTransition = null
        }
    }

    private inner class Pages : RecyclerView.Adapter<RecyclerView.ViewHolder>() {
        override fun getItemCount() = strips.size + 2

        override fun getItemViewType(position: Int) = if (position == 0 || position == itemCount - 1) 1 else 0

        override fun onCreateViewHolder(parent: ViewGroup, viewType: Int): RecyclerView.ViewHolder {
            if (viewType == 0) return StripHolder(parent.context)
            return object : RecyclerView.ViewHolder(ReaderTransitionView(parent.context, events).apply {
                minimumHeight = recycler.height.coerceAtLeast(context.dp(200))
                layoutParams = RecyclerView.LayoutParams(-1, -2)
            }) {}
        }

        override fun onBindViewHolder(holder: RecyclerView.ViewHolder, position: Int) {
            if (holder is StripHolder) holder.bind(strips[position - 1])
            else (holder.itemView as ReaderTransitionView).apply {
                minimumHeight = recycler.height.coerceAtLeast(context.dp(200))
                bind(position != 0, spec.alwaysShowChapterTransition)
            }
        }

        override fun onViewAttachedToWindow(holder: RecyclerView.ViewHolder) {
            (holder as? StripHolder)?.load()
            recycler.post { updateViewport() }
        }

        override fun onViewDetachedFromWindow(holder: RecyclerView.ViewHolder) {
            (holder as? StripHolder)?.release()
            recycler.post { updateViewport() }
        }

        override fun onViewRecycled(holder: RecyclerView.ViewHolder) {
            (holder as? StripHolder)?.release()
        }
    }

    private sealed class StripLoadState {
        data object Idle : StripLoadState()
        data object Loading : StripLoadState()
        data class Failed(val error: Throwable) : StripLoadState()
    }

    private inner class StripHolder(context: Context) : RecyclerView.ViewHolder(FrameLayout(context)) {
        private val frame = itemView as FrameLayout
        val image = StripImageView(context)
        private val loading = PageLoadingView(context, scope, store, book, pages.size, events)
        private val error = TextView(context).apply {
            gravity = Gravity.CENTER
            text = AppStrings.tr("无法加载此页，点击重试")
            setTextColor(Color.WHITE)
            setBackgroundColor(0xDD202020.toInt())
            setPadding(context.dp(16), context.dp(16), context.dp(16), context.dp(16))
            setOnClickListener {
                release()
                load(retry = true)
            }
        }
        var strip: StripPage? = null
            private set
        var edgeColor: Int? = null
            private set
        var sourceRegion: Rect? = null
            private set
        var rotation: Int = 0
            private set
        var appliedOps: EinkOffloadAppliedOps = EinkOffloadAppliedOps.NONE
            private set
        private var loadState: StripLoadState = StripLoadState.Idle
        val ready: Boolean get() = loadState !is StripLoadState.Failed && image.visibleTilesReady()
        val failure: Throwable? get() = (loadState as? StripLoadState.Failed)?.error
        private var job: Job? = null
        private var requests: Channel<Unit>? = null

        init {
            frame.layoutParams = RecyclerView.LayoutParams(-1, -2)
            frame.addView(image, FrameLayout.LayoutParams(-1, -2))
            frame.addView(loading, FrameLayout.LayoutParams(-2, -2, Gravity.TOP or Gravity.LEFT))
            frame.addView(error, FrameLayout.LayoutParams(-2, -2, Gravity.TOP or Gravity.LEFT))
            error.visibility = View.INVISIBLE
            image.onViewportLayout = { if (frame.isAttachedToWindow) updateViewport() }
            loading.addOnLayoutChangeListener { _, _, _, _, _, _, _, _, _ -> updateViewport() }
        }

        fun bind(value: StripPage) {
            release()
            strip = value
            image.setFilterRevision(filterRevision)
            val original = value.page.size
            val estimated = original?.let {
                val bounds = value.half.region(it.width, it.height)
                val rotate = spec.dualPageRotateToFit && !spec.dualPageSplit && it.wide
                if (rotate) PageSize(bounds.height(), bounds.width()) else PageSize(bounds.width(), bounds.height())
            }
            image.setSize(sizes[value] ?: estimated)
            if (frame.isAttachedToWindow) load()
        }

        fun load(retry: Boolean = false) {
            val current = strip ?: return
            val page = current.page
            if (job != null || (!retry && loadState is StripLoadState.Failed) || closed) return
            loadState = StripLoadState.Loading
            image.setFilterRevision(filterRevision)
            error.visibility = View.INVISIBLE
            loading.visibility = View.VISIBLE
            val demand = Channel<Unit>(Channel.CONFLATED)
            requests = demand
            image.onRegionChanged = { demand.trySend(Unit) }
            job = scope.launch {
                var decoder: ImageDecoder? = null
                try {
                    if (retry) {
                        sizes.keys.removeAll { it.page == page }
                        store.evict(book, page)
                    }
                    var requestedRotation: Int
                    var loadedAppliedOps = EinkOffloadAppliedOps.NONE
                    val activeOffload = einkOffload
                    if (activeOffload != null) {
                        val knownSize = page.size
                        if (knownSize != null &&
                            spec.dualPageSplit &&
                            (current.half != PageHalf.FULL) != knownSize.wide &&
                            buildStrips() != strips
                        ) {
                            requestRepage()
                            return@launch
                        }
                        val initialRotation = requestedRotationFor(knownSize)
                        requestedRotation = initialRotation
                        val initialRequest = checkNotNull(buildOffloadRequest(current.half, initialRotation))
                        var needsRepage = false
                        var refetchRotation: Int? = null
                        store.readWithOffload(book, page, initialRequest) { stream, meta ->
                            val resolved = store.resolvePageSizeFromStream(page, stream, meta)
                            if (spec.dualPageSplit && (current.half != PageHalf.FULL) != (resolved?.wide == true)) {
                                needsRepage = true
                                return@readWithOffload
                            }
                            val neededRotation = requestedRotationFor(resolved)
                            if (neededRotation != initialRotation && !meta.fallback) {
                                refetchRotation = neededRotation
                                return@readWithOffload
                            }
                            requestedRotation = neededRotation
                            loadedAppliedOps = meta.appliedOps
                            val localCrop = spec.cropBorders && !loadedAppliedOps.skipLocalCropAndSlice && current.half == PageHalf.FULL
                            decoder = ImageDecoder.newInstance(stream, localCrop)
                        }
                        if (needsRepage && buildStrips() != strips) {
                            requestRepage()
                            return@launch
                        }
                        val nextRot = refetchRotation
                        if (nextRot != null) {
                            requestedRotation = nextRot
                            val rotatedRequest = buildOffloadRequest(current.half, nextRot)
                            if (rotatedRequest != null) {
                                store.readWithOffload(book, page, rotatedRequest) { stream, meta ->
                                    loadedAppliedOps = meta.appliedOps
                                    val localCrop = spec.cropBorders && !loadedAppliedOps.skipLocalCropAndSlice && current.half == PageHalf.FULL
                                    decoder = ImageDecoder.newInstance(stream, localCrop)
                                }
                            }
                        } else if (decoder == null) {
                            store.readWithOffload(book, page, initialRequest) { stream, meta ->
                                loadedAppliedOps = meta.appliedOps
                                val localCrop = spec.cropBorders && !loadedAppliedOps.skipLocalCropAndSlice && current.half == PageHalf.FULL
                                decoder = ImageDecoder.newInstance(stream, localCrop)
                            }
                        }
                    } else {
                        val original = if (spec.dualPageSplit || spec.dualPageRotateToFit) store.size(book, page) else page.size
                        if (spec.dualPageSplit && (current.half != PageHalf.FULL) != (original?.wide == true) &&
                            buildStrips() != strips
                        ) {
                            requestRepage()
                            return@launch
                        }
                        requestedRotation = requestedRotationFor(original)
                        store.read(book, page) { stream ->
                            decoder = ImageDecoder.newInstance(stream, spec.cropBorders && current.half == PageHalf.FULL)
                        }
                    }
                    val source = decoder ?: throw IOException("Unsupported image format")
                    val localOps = resolveLocalPipelineAfterOffload(
                        requestedCropBorders = spec.cropBorders,
                        requestedHalf = current.half,
                        requestedRotationDegrees = requestedRotation,
                        requestedSpatialFilter = spatialSpec,
                        requestedColorLut = colorLut,
                        appliedOps = loadedAppliedOps,
                    )
                    val regionBounds = pageImageRegion(source, localOps.splitHalf, localOps.cropBorders)
                    val region = StripRegion(regionBounds, localOps.rotationDegrees)
                    this@StripHolder.appliedOps = loadedAppliedOps
                    this@StripHolder.rotation = localOps.rotationDegrees
                    this@StripHolder.sourceRegion = if (localOps.splitHalf != PageHalf.FULL) {
                        Rect(regionBounds)
                    } else {
                        null
                    }
                    image.setFilterBitmap(localOps.filterBitmapDraw)
                    val size = region.size
                    if (size.width <= 0 || size.height <= 0) throw IOException("Invalid image dimensions")
                    sizes[current] = size
                    image.setSize(size)
                    // Until the new size is laid out, plan() rejects the placeholder geometry.
                    updateViewport()
                    demand.trySend(Unit)
                    var sampledBackground = false
                    for (change in demand) {
                        val plan = image.plan() ?: continue
                        for (index in plan.indices) {
                            if (image.has(index, plan)) continue
                            var tile: StripTile? = null
                            val tileOps = resolveLocalPipelineAfterOffload(
                                requestedCropBorders = spec.cropBorders,
                                requestedHalf = current.half,
                                requestedRotationDegrees = requestedRotation,
                                requestedSpatialFilter = spatialSpec,
                                requestedColorLut = colorLut,
                                appliedOps = loadedAppliedOps,
                            )
                            val activeSpatial = tileOps.spatialFilter
                            val activeLut = tileOps.colorLut
                            val activeEpoch = filterEpoch
                            try {
                                withContext(decodes) {
                                    tile = region.decode(
                                        plan = plan,
                                        index = index,
                                        spatialSpec = activeSpatial,
                                        colorLut = activeLut,
                                        cancelBuf = cancelBuf,
                                        jobEpoch = activeEpoch,
                                        maxTargetPixels = maxTargetPixels,
                                        einkMode = spec.einkMode,
                                        decodeRegion = source::decode,
                                    )
                                }
                                if (!image.accepts(index, plan)) break
                                image.put(index, plan, checkNotNull(tile))
                                tile = null
                                updateViewport()
                                if (ready && spec.autoBackground && !sampledBackground) {
                                    sampledBackground = true
                                    launch {
                                        edgeColor = try {
                                            store.edgeColor(book, page, current.half, spec.cropBorders)
                                        } catch (cancel: CancellationException) {
                                            throw cancel
                                        } catch (_: Exception) {
                                            null
                                        } catch (_: LinkageError) {
                                            null
                                        } catch (_: OutOfMemoryError) {
                                            null
                                        }
                                        updateViewport()
                                    }
                                }
                            } catch (cancel: CancellationException) {
                                if (filterEpoch != activeEpoch && !closed) {
                                    // Filter updated mid-decode; break inner loop and re-check latest plan.
                                    break
                                }
                                throw cancel
                            } finally {
                                tile?.releaseOwner()
                            }
                        }
                    }
                } catch (cancel: CancellationException) {
                    throw cancel
                } catch (problem: Exception) {
                    fail(problem)
                } catch (problem: LinkageError) {
                    fail(problem)
                } catch (problem: OutOfMemoryError) {
                    fail(problem)
                } finally {
                    decoder?.recycle()
                }
            }
            if (frame.isAttachedToWindow) recycler.post { updateViewport() }
        }

        fun showRegion(visible: Rect?) {
            image.showRegion(visible)
            loading.visibility = if (visible != null && failure == null && !ready) View.VISIBLE else View.INVISIBLE
            if (visible != null && failure != null) {
                error.text = AppStrings.tr("无法加载此页，点击重试")
                error.visibility = View.VISIBLE
            } else {
                error.visibility = View.INVISIBLE
            }
            if (visible != null) {
                val overlay = if (failure == null) loading else error
                overlay.translationX = viewportOverlayOffset(visible.left, visible.right, overlay.width, frame.width)
                overlay.translationY = viewportOverlayOffset(visible.top, visible.bottom, overlay.height, frame.height)
            }
        }

        fun observeLoading(active: Boolean) {
            loading.observe(strip?.page?.takeIf { active && failure == null && !ready })
        }

        fun hitsAction(parent: View, x: Float, y: Float) =
            error.containsTouch(parent, x, y) || loading.hitsAction(parent, x, y)

        private fun effectiveSize(): PageSize? {
            val current = strip ?: return null
            return sizes[current] ?: image.currentImageSize()
        }

        private fun mapOrientedToViewport(rect: ViewerBubbleRect, size: PageSize): RectF? {
            if (image.width <= 0 || image.height <= 0 || size.width <= 0 || size.height <= 0) return null
            val sx = image.width.toFloat() / size.width.toFloat()
            val sy = image.height.toFloat() / size.height.toFloat()
            val tl = childToAncestorPoint(image, recycler, rect.x * sx, rect.y * sy) ?: return null
            val br = childToAncestorPoint(image, recycler, (rect.x + rect.width) * sx, (rect.y + rect.height) * sy) ?: return null
            return RectF(
                minOf(tl.x, br.x),
                minOf(tl.y, br.y),
                maxOf(tl.x, br.x),
                maxOf(tl.y, br.y),
            )
        }

        fun hitTestBubblePage(viewportX: Float, viewportY: Float): ViewerBubblePageHit? {
            val current = strip ?: return null
            val size = effectiveSize() ?: return null
            if (image.width <= 0 || image.height <= 0 || size.width <= 0 || size.height <= 0) return null
            val imgPoint = ancestorToChildPoint(image, recycler, viewportX, viewportY) ?: return null
            if (imgPoint.x < 0f || imgPoint.x > image.width || imgPoint.y < 0f || imgPoint.y > image.height) {
                return null
            }
            val oriented = PointF(
                imgPoint.x * size.width.toFloat() / image.width.toFloat(),
                imgPoint.y * size.height.toFloat() / image.height.toFloat(),
            )
            val contentScale = image.width.toFloat() / size.width.toFloat()
            return ViewerBubblePageHit(
                page = current.page,
                half = current.half,
                rotation = rotation,
                sourceRegion = sourceRegion?.let(::Rect),
                effectiveSize = size,
                orientedPoint = oriented,
                contentScale = contentScale,
                isManuallyZoomed = recycler.currentScale > 1.03f,
                spatialBase = null,
                orientedToViewport = { rect -> mapOrientedToViewport(rect, size) },
                stripTiles = image.residentBubbleSlices(size.height),
            )
        }

        fun hitTestFreeLoupe(viewportX: Float, viewportY: Float, clampToPage: Boolean): ViewerFreeLoupeSample? {
            val current = strip ?: return null
            val size = effectiveSize() ?: return null
            if (image.width <= 0 || image.height <= 0 || size.width <= 0 || size.height <= 0) return null
            val imgPoint = ancestorToChildPoint(image, recycler, viewportX, viewportY) ?: return null
            if (!clampToPage && (imgPoint.x < 0f || imgPoint.x > image.width || imgPoint.y < 0f || imgPoint.y > image.height)) {
                return null
            }
            val clampedX = imgPoint.x.coerceIn(0f, image.width.toFloat())
            val clampedY = imgPoint.y.coerceIn(0f, image.height.toFloat())
            val contentScale = image.width.toFloat() / size.width.toFloat()
            val tiles = image.residentBubbleSlices(size.height)
            return ViewerFreeLoupeSample(
                viewportX = viewportX,
                viewportY = viewportY,
                page = current.page,
                half = current.half,
                rotation = rotation,
                sourceRegion = sourceRegion?.let(::Rect),
                effectiveSize = size,
                normX = (clampedX / image.width.toFloat()).coerceIn(0f, 1f),
                normY = (clampedY / image.height.toFloat()).coerceIn(0f, 1f),
                contentScale = contentScale,
                displayBitmap = null,
                displayBitmapIsColored = tiles.any { it.isColored },
                stripTiles = tiles,
            )
        }

        fun toVisibleBubblePage(): ViewerBubbleVisiblePage? {
            val current = strip ?: return null
            val size = effectiveSize() ?: return null
            if (image.width <= 0 || image.height <= 0 || size.width <= 0 || size.height <= 0) return null
            return ViewerBubbleVisiblePage(
                page = current.page,
                half = current.half,
                rotation = rotation,
                sourceRegion = sourceRegion?.let(::Rect),
                effectiveSize = size,
                spatialBase = null,
                orientedToViewport = { rect -> mapOrientedToViewport(rect, size) },
            )
        }

        private fun fail(problem: Throwable) {
            if (loadState is StripLoadState.Failed) return
            loadState = StripLoadState.Failed(problem)
            strip?.page?.let { failedPage ->
                store.markPageFailed(book.id, failedPage.number, problem, failedPage.cacheRevision)
            }
            updateViewport()
        }

        fun reloadForOffloadChange() {
            if (strip == null || closed) return
            release()
            if (frame.isAttachedToWindow) load()
        }

        fun release() {
            job?.cancel()
            job = null
            loading.observe(null)
            requests?.close()
            requests = null
            image.onRegionChanged = null
            image.setFilterBitmap(true)
            image.clear()
            sourceRegion = null
            rotation = 0
            appliedOps = EinkOffloadAppliedOps.NONE
            edgeColor = null
            loadState = StripLoadState.Idle
            loading.visibility = View.VISIBLE
            error.visibility = View.INVISIBLE
        }
    }

    companion object {
        private val decodes = Dispatchers.IO.limitedParallelism(2)
    }
}

private class WebtoonLayoutManager(context: Context) : LinearLayoutManager(context) {
    init {
        isItemPrefetchEnabled = false
    }

    override fun calculateExtraLayoutSpace(state: RecyclerView.State, extraLayoutSpace: IntArray) {
        extraLayoutSpace[0] = 0
        extraLayoutSpace[1] = 0
    }

    override fun supportsPredictiveItemAnimations() = false
}

private class WebtoonRecyclerView(
    context: Context,
    private val layout: WebtoonLayoutManager,
    private val spec: ViewerSpec,
    private val events: ViewerEvents,
    private val changed: () -> Unit,
    private val hitsActionAt: (Float, Float) -> Boolean,
    private val longPressTarget: (Float, Float) -> LongPressPageTarget?,
    private val swipePastEdge: (Boolean) -> Unit,
    private val tap: (Float, Float) -> Unit,
    private val stepPage: (Boolean) -> Unit,
    private val hitTestFreeLoupe: (Float, Float, Boolean) -> ViewerFreeLoupeSample?,
) : FrameLayout(context) {
    val list: RecyclerView = object : RecyclerView(context) {
        override fun onInterceptTouchEvent(event: MotionEvent): Boolean =
            !spec.einkMode && super.onInterceptTouchEvent(event)

        override fun onTouchEvent(event: MotionEvent): Boolean =
            !spec.einkMode && super.onTouchEvent(event)
    }.apply {
        layoutManager = layout
        setItemViewCacheSize(0)
        itemAnimator = null
        overScrollMode = OVER_SCROLL_NEVER
        addOnScrollListener(object : RecyclerView.OnScrollListener() {
            override fun onScrolled(recyclerView: RecyclerView, dx: Int, dy: Int) = changed()
            override fun onScrollStateChanged(recyclerView: RecyclerView, newState: Int) = changed()
        })
    }
    private var scale = 1f
    val currentScale: Float get() = scale
    private var offset = 0f
    private var downX = 0f
    private var downY = 0f
    private var lastX = 0f
    private var panning = false
    private var scaling = false
    private var atStart = false
    private var atEnd = false
    private var suppressTap = false
    private val slop = ViewConfiguration.get(context).scaledTouchSlop
    private var freeLoupeListener: FreeLoupeGestureListener? = null
    private var freeLoupeTimerRunnable: Runnable? = null
    private val freeLoupeTracker: FreeLoupeTouchStateMachine = FreeLoupeTouchStateMachine(
        touchSlopPx = slop.toFloat(),
        scheduleTimer = { delayMs, action ->
            freeLoupeTimerRunnable?.let(this::removeCallbacks)
            val runnable = Runnable {
                freeLoupeTimerRunnable = null
                action()
            }
            freeLoupeTimerRunnable = runnable
            postDelayed(runnable, delayMs)
        },
        cancelTimer = {
            freeLoupeTimerRunnable?.let(this::removeCallbacks)
            freeLoupeTimerRunnable = null
        },
        canActivateAt = { x, y ->
            !spec.einkMode &&
                isAttachedToWindow &&
                list.scrollState == RecyclerView.SCROLL_STATE_IDLE &&
                !scaling &&
                !panning &&
                !hitsActionAt(x, y) &&
                hitTestFreeLoupe(x, y, false) != null
        },
        onActivate = { x, y ->
            suppressTap = true
            panning = false
            scaling = false
            list.stopScroll()
            parent?.requestDisallowInterceptTouchEvent(true)
            val now = SystemClock.uptimeMillis()
            val cancel = MotionEvent.obtain(now, now, MotionEvent.ACTION_CANCEL, x, y, 0)
            try {
                taps.onTouchEvent(cancel)
                super.dispatchTouchEvent(cancel)
            } finally {
                cancel.recycle()
            }
            performHapticFeedback(HapticFeedbackConstants.LONG_PRESS)
            hitTestFreeLoupe(x, y, true)?.let { freeLoupeListener?.onFreeLoupeSample(it) }
        },
        onMove = { x, y ->
            hitTestFreeLoupe(x, y, true)?.let { freeLoupeListener?.onFreeLoupeSample(it) }
        },
        onEnd = {
            parent?.requestDisallowInterceptTouchEvent(false)
            freeLoupeListener?.onFreeLoupeEnd()
        },
    )

    fun setFreeLoupeGesture(enabled: Boolean, listener: FreeLoupeGestureListener?) {
        val allow = enabled && !spec.einkMode
        freeLoupeListener = if (allow) listener else null
        freeLoupeTracker.enabled = allow
    }

    fun cancelFreeLoupeGesture() {
        freeLoupeTracker.reset()
    }
    private val fingers = ScaleGestureDetector(context, object : ScaleGestureDetector.SimpleOnScaleGestureListener() {
        override fun onScaleBegin(detector: ScaleGestureDetector): Boolean {
            scaling = true
            list.stopScroll()
            return true
        }

        override fun onScale(detector: ScaleGestureDetector): Boolean {
            zoom(scale * detector.scaleFactor, detector.focusX, detector.focusY)
            return true
        }
    }).apply { isQuickScaleEnabled = false }

    private val taps = GestureDetector(context, object : GestureDetector.SimpleOnGestureListener() {
        override fun onDown(e: MotionEvent) = true

        override fun onLongPress(e: MotionEvent) {
            if (!isAttachedToWindow || suppressTap || freeLoupeTracker.enabled || hitsActionAt(e.x, e.y)) return
            val target = longPressTarget(e.x, e.y) ?: return
            suppressTap = true
            events.longPress(target)
        }

        override fun onSingleTapConfirmed(e: MotionEvent): Boolean {
            if (isAttachedToWindow && !suppressTap &&
                !hitsActionAt(e.x, e.y) && width > 0 && height > 0
            ) {
                tap(e.x / width, e.y / height)
            }
            return true
        }

        override fun onDoubleTap(e: MotionEvent): Boolean {
            if (!spec.webtoonDoubleTapZoom || suppressTap) return false
            zoom(if (scale == 1f) 2f else 1f, e.x, e.y)
            return true
        }
    })

    init {
        addView(list, LayoutParams(-1, -1))
    }

    override fun onLayout(changedBounds: Boolean, left: Int, top: Int, right: Int, bottom: Int) {
        super.onLayout(changedBounds, left, top, right, bottom)
        changed()
    }

    override fun onSizeChanged(w: Int, h: Int, oldw: Int, oldh: Int) {
        super.onSizeChanged(w, h, oldw, oldh)
        if (oldw != w) resizeList()
    }

    override fun dispatchTouchEvent(event: MotionEvent): Boolean {
        if (freeLoupeTracker.enabled) {
            val outcome = when (event.actionMasked) {
                MotionEvent.ACTION_DOWN -> freeLoupeTracker.onActionDown(
                    pointerId = event.getPointerId(0),
                    x = event.x,
                    y = event.y,
                    hitsAction = hitsActionAt(event.x, event.y),
                )
                MotionEvent.ACTION_POINTER_DOWN -> freeLoupeTracker.onActionPointerDown()
                MotionEvent.ACTION_MOVE -> freeLoupeTracker.onActionMove(event.pointerCount) { pid ->
                    val idx = event.findPointerIndex(pid)
                    if (idx >= 0) event.getX(idx) to event.getY(idx) else null
                }
                MotionEvent.ACTION_POINTER_UP -> freeLoupeTracker.onActionPointerUp(
                    event.getPointerId(event.actionIndex),
                )
                MotionEvent.ACTION_UP, MotionEvent.ACTION_CANCEL -> freeLoupeTracker.onActionUpOrCancel()
                else -> if (freeLoupeTracker.isActive) {
                    FreeLoupeTouchOutcome.CONSUME_LOUPE
                } else {
                    FreeLoupeTouchOutcome.PASS_THROUGH
                }
            }
            when (outcome) {
                FreeLoupeTouchOutcome.CONSUME_LOUPE -> {
                    suppressTap = true
                    return true
                }
                FreeLoupeTouchOutcome.CANCELLED_FOR_MULTITOUCH -> {
                    suppressTap = true
                    scaling = true
                    parent?.requestDisallowInterceptTouchEvent(false)
                    val syntheticDown = MotionEvent.obtain(
                        event.downTime,
                        event.eventTime,
                        MotionEvent.ACTION_DOWN,
                        event.getX(0),
                        event.getY(0),
                        event.metaState,
                    )
                    try {
                        fingers.onTouchEvent(syntheticDown)
                    } finally {
                        syntheticDown.recycle()
                    }
                    fingers.onTouchEvent(event)
                    return true
                }
                FreeLoupeTouchOutcome.PASS_THROUGH -> Unit
            }
        }
        val wasGesturing = scaling || panning
        fingers.onTouchEvent(event)
        when (event.actionMasked) {
            MotionEvent.ACTION_DOWN -> {
                scaling = false
                panning = false
                suppressTap = hitsActionAt(event.x, event.y)
                downX = event.x
                downY = event.y
                lastX = downX
                atStart = atChapterEdge(forward = false)
                atEnd = atChapterEdge(forward = true)
            }
            MotionEvent.ACTION_POINTER_DOWN -> scaling = true
            MotionEvent.ACTION_MOVE -> if (!scaling && scale > 1f) {
                val dx = event.x - downX
                val dy = event.y - downY
                if (panning || (abs(dx) > slop && abs(dx) > abs(dy))) {
                    panning = true
                    panTo(offset + event.x - lastX)
                    lastX = event.x
                }
            }
            MotionEvent.ACTION_UP -> {
                if (hitsActionAt(event.x, event.y)) suppressTap = true
                if (!wasGesturing && !suppressTap) {
                    val dy = event.y - downY
                    if (abs(dy) > abs(event.x - downX) && abs(dy) > slop * 4) {
                        val forward = dy < 0
                        if (spec.einkMode) {
                            suppressTap = true
                            stepPage(forward)
                        } else if (if (forward) atEnd || atChapterEdge(true) else atStart || atChapterEdge(false)) {
                            suppressTap = true
                            swipePastEdge(forward)
                        }
                    }
                }
            }
        }
        if (scaling || panning) {
            if (!wasGesturing) {
                val cancel = MotionEvent.obtain(event).apply { action = MotionEvent.ACTION_CANCEL }
                super.dispatchTouchEvent(cancel)
                taps.onTouchEvent(cancel)
                cancel.recycle()
            }
            return true
        }
        taps.onTouchEvent(event)
        super.dispatchTouchEvent(event)
        return true
    }

    private fun atChapterEdge(forward: Boolean): Boolean {
        val position = if (forward) (list.adapter?.itemCount ?: 0) - 1 else 0
        val row = layout.findViewByPosition(position) ?: return false
        if (row.bottom <= 0 || row.top >= height) return false
        val visibleHeight = minOf(row.bottom, height) - maxOf(row.top, 0)
        return !list.canScrollVertically(if (forward) 1 else -1) ||
            visibleHeight >= minOf(row.height, height) * 3 / 4 ||
            (!spec.alwaysShowChapterTransition && events.transitionInfo(forward).adjacentTitle != null)
    }

    private fun zoom(target: Float, x: Float, y: Float) {
        val minimum = if (spec.webtoonDisableZoomOut) 1f else .5f
        val next = target.coerceIn(minimum, 3f)
        if (next == scale || width == 0) return
        val factor = next / scale
        val row = list.findChildViewUnder((x - offset).coerceIn(0f, list.width.toFloat()), y)
        val position = row?.let(list::getChildAdapterPosition) ?: RecyclerView.NO_POSITION
        val top = row?.let { (y - (y - it.top) * factor).roundToInt() } ?: 0
        scale = next
        resizeList()
        panTo(x - (x - offset) * factor)
        if (position != RecyclerView.NO_POSITION) layout.scrollToPositionWithOffset(position, top)
    }

    private fun resizeList() {
        val listWidth = (width * scale).roundToInt()
        list.layoutParams = LayoutParams(if (scale == 1f) -1 else listWidth, -1)
        val padding = (listWidth * (spec.webtoonSidePadding.coerceIn(0, 25) / 100f)).roundToInt()
        list.setPadding(padding, 0, padding, 0)
        panTo(offset)
    }

    private fun panTo(value: Float) {
        offset = if (scale < 1f) width * (1f - scale) / 2f else value.coerceIn(width * (1f - scale), 0f)
        list.translationX = offset
        changed()
    }
}

/** Decodes only the strips that intersect the viewport and keeps their GPU textures small. */
internal fun viewportOverlayOffset(start: Int, end: Int, overlaySize: Int, itemSize: Int): Float =
    ((start + end - overlaySize) / 2f).coerceIn(0f, (itemSize - overlaySize).coerceAtLeast(0).toFloat())

internal class StripImageView(context: Context) : View(context) {
    data class Plan(
        val width: Int, val height: Int, val sample: Int, val stride: Int, val filterRevision: Int, val indices: IntRange,
    ) {
        fun endOf(index: Int) = minOf(height, (index + 1) * stride)

        fun sameGeometry(other: Plan): Boolean =
            width == other.width && height == other.height && sample == other.sample && stride == other.stride
    }

    private data class Tile(val strip: StripTile, val filterRevision: Int)

    var onRegionChanged: (() -> Unit)? = null
    var onViewportLayout: (() -> Unit)? = null
    private var imageSize: PageSize? = null
    private var top = 0
    private var bottom = 0
    private var lastPlan: Plan? = null
    private var filterRevision = 0
    private val bitmaps = linkedMapOf<Int, Tile>()
    private val destination = RectF()
    private val paint = Paint(Paint.FILTER_BITMAP_FLAG)

    fun currentImageSize(): PageSize? = imageSize

    /**
     * Snapshots currently resident [StripTile]s mapped into effective page Y coordinates
     * so bubble ROI / crop extraction can lease adjacent tiles simultaneously across seams.
     */
    fun residentBubbleSlices(effectiveHeight: Int): List<ViewerStripTileSlice> {
        val plan = lastPlan ?: return emptyList()
        if (plan.height <= 0 || effectiveHeight <= 0 || bitmaps.isEmpty()) return emptyList()
        val scaleY = effectiveHeight.toFloat() / plan.height.toFloat()
        val slices = ArrayList<ViewerStripTileSlice>(bitmaps.size)
        for ((index, tile) in bitmaps) {
            val strip = tile.strip
            if (strip.retained.isOwnerReleased) continue
            val start = index * plan.stride
            val end = plan.endOf(index)
            slices.add(
                ViewerStripTileSlice(
                    effectiveTop = start * scaleY,
                    effectiveBottom = end * scaleY,
                    bitmapEffectiveTop = (start - strip.extraTop) * scaleY,
                    bitmapEffectiveBottom = (end + strip.extraBottom) * scaleY,
                    retained = strip.retained,
                    isColored = strip.isColored,
                ),
            )
        }
        slices.sortBy { it.effectiveTop }
        return slices
    }

    fun setSize(size: PageSize?) {
        if (imageSize != size) {
            imageSize = size
            clearTiles()
            requestLayout()
        }
    }

    override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
        val width = MeasureSpec.getSize(widthMeasureSpec)
        val height = (width * (imageSize?.ratio ?: 1.4f)).roundToInt().coerceIn(1, 1_000_000)
        setMeasuredDimension(width, height)
    }

    override fun onLayout(changed: Boolean, left: Int, top: Int, right: Int, bottom: Int) {
        super.onLayout(changed, left, top, right, bottom)
        post { onViewportLayout?.invoke() }
    }

    fun setFilterRevision(revision: Int) {
        filterRevision = revision
    }

    fun setFilterBitmap(filter: Boolean) {
        paint.isFilterBitmap = filter
    }

    fun showRegion(rect: Rect?) {
        top = rect?.top ?: 0
        bottom = rect?.bottom ?: 0
        val latest = plan()
        if (latest == null) {
            clearTiles()
        } else if (latest != lastPlan) {
            retain(latest)
            onRegionChanged?.invoke()
        }
    }

    fun plan(): Plan? {
        val size = imageSize ?: return null
        if (isLayoutRequested || bottom <= top || width == 0 || height == 0 || size.width <= 0 || size.height <= 0) return null
        val step = size.height.toDouble() / height
        val rowsForOnePixel = ceil(step + 6 * maxOf(step, 1.0) + 4).toLong()
        val sample = if (size.width >= 2L * width &&
            size.width * rowsForOnePixel > PageResampler.MAX_SOURCE_PIXELS
        ) 2 else 1
        // Bound both the decoded region and the uploaded display texture.
        val stride = minOf(512, 768_000 / width, (768_000 / size.width / step).toInt()).coerceAtLeast(1)
        val lastStrip = (height - 1) / stride
        val first = (top / stride).coerceIn(0, lastStrip)
        val last = ((bottom - 1) / stride).coerceIn(first, lastStrip)
        return Plan(width, height, sample, stride, filterRevision, first..last)
    }

    fun retain(plan: Plan) {
        if (lastPlan?.sameGeometry(plan) != true) clearTiles()
        val iterator = bitmaps.iterator()
        while (iterator.hasNext()) {
            val entry = iterator.next()
            if (entry.key !in plan.indices) {
                entry.value.strip.releaseOwner()
                iterator.remove()
            }
        }
        lastPlan = plan
        invalidate()
    }

    fun accepts(index: Int, plan: Plan): Boolean {
        val now = lastPlan ?: return false
        return now.sameGeometry(plan) && now.filterRevision == plan.filterRevision && index in now.indices
    }

    fun visibleTilesReady(): Boolean = lastPlan?.let { plan -> plan.indices.all(bitmaps::containsKey) } == true

    fun has(index: Int, plan: Plan) = accepts(index, plan) && bitmaps[index]?.filterRevision == plan.filterRevision

    fun put(index: Int, plan: Plan, strip: StripTile) {
        if (accepts(index, plan)) {
            bitmaps.put(index, Tile(strip, plan.filterRevision))?.strip?.releaseOwner()
            invalidate()
        } else {
            strip.releaseOwner()
        }
    }

    override fun onDraw(canvas: Canvas) {
        val plan = lastPlan ?: return
        bitmaps.forEach { (index, tile) ->
            val start = index * plan.stride
            val end = plan.endOf(index)
            val strip = tile.strip
            destination.set(0f, start - strip.extraTop, plan.width.toFloat(), end + strip.extraBottom)
            strip.retained.withBitmap { bmp ->
                val state = canvas.save()
                canvas.clipRect(0, start, plan.width, end)
                canvas.drawBitmap(bmp, null, destination, paint)
                canvas.restoreToCount(state)
            }
        }
    }

    fun clear() {
        top = 0
        bottom = 0
        clearTiles()
    }

    private fun clearTiles() {
        bitmaps.values.forEach { it.strip.releaseOwner() }
        bitmaps.clear()
        lastPlan = null
        invalidate()
    }
}
