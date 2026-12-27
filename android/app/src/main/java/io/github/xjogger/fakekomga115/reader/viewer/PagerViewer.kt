// SPDX-License-Identifier: Apache-2.0
// Tiled image setup and pager navigation adapted from Mihon v0.21.3.

// INVARIANT(§6.10)

package io.github.xjogger.fakekomga115.reader.viewer

import android.content.Context
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.graphics.PorterDuff
import android.graphics.PointF
import android.graphics.Rect
import android.graphics.RectF
import android.os.SystemClock
import android.view.GestureDetector
import android.view.Gravity
import android.view.HapticFeedbackConstants
import android.view.MotionEvent
import android.view.Surface
import android.view.View
import android.view.ViewConfiguration
import android.view.ViewGroup
import android.widget.FrameLayout
import android.widget.LinearLayout
import android.widget.TextView
import androidx.recyclerview.widget.DiffUtil
import androidx.recyclerview.widget.LinearLayoutManager
import androidx.recyclerview.widget.RecyclerView
import androidx.viewpager2.widget.ViewPager2
import com.davemorrissey.labs.subscaleview.ImageRotation
import com.davemorrissey.labs.subscaleview.ImageSource
import com.davemorrissey.labs.subscaleview.SubsamplingScaleImageView
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.reader.data.OpenedPageStream
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.data.PageSize
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.data.ReaderPageStore
import io.github.xjogger.fakekomga115.reader.data.pageImageRegion
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadAppliedOps
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadCapabilities
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadPart
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadRequest
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.model.ScaleType
import io.github.xjogger.fakekomga115.reader.model.SpatialFilterSpec
import io.github.xjogger.fakekomga115.reader.model.ZoomStart
import io.github.xjogger.fakekomga115.reader.model.migrateLegacyDownsampleFilter
import io.github.xjogger.fakekomga115.reader.ui.EinkWaterRipple
import io.github.xjogger.fakekomga115.reader.ui.FreeLoupeTouchOutcome
import io.github.xjogger.fakekomga115.reader.ui.FreeLoupeTouchStateMachine
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.asExecutor
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import tachiyomi.decoder.ImageDecoder
import java.io.Closeable
import java.io.FileInputStream
import java.io.FilterInputStream
import java.io.IOException
import java.io.InputStream
import java.nio.ByteBuffer
import java.util.concurrent.atomic.AtomicReferenceArray
import kotlin.math.abs
import kotlin.math.roundToInt

internal data class ViewerFreeLoupeSample(
    val viewportX: Float,
    val viewportY: Float,
    val page: ReaderPage,
    val half: PageHalf,
    val rotation: Int,
    val sourceRegion: Rect?,
    val effectiveSize: PageSize,
    val normX: Float,
    val normY: Float,
    val contentScale: Float,
    val displayBitmap: RetainedBitmap?,
    val displayBitmapIsColored: Boolean,
    val stripTiles: List<ViewerStripTileSlice> = emptyList(),
)

internal interface FreeLoupeGestureListener {
    fun onFreeLoupeSample(sample: ViewerFreeLoupeSample)
    fun onFreeLoupeEnd()
}

internal interface FreeLoupeGestureHost {
    fun setFreeLoupeGesture(enabled: Boolean, listener: FreeLoupeGestureListener?)
    fun cancelFreeLoupeGesture()
}

/** Once pixels are shown on e-ink, late resampling can no longer replace the first frame. */
internal class EinkPagePresentation {
    var waiting = true
        private set

    fun showNative() {
        waiting = false
    }

    fun acceptResampled(): Boolean {
        if (!waiting) return false
        waiting = false
        return true
    }
}

private data class ReaderSpread(val start: Int, val end: Int = start, val half: PageHalf = PageHalf.FULL)

private fun readerSpreads(pages: List<ReaderPage>, spec: ViewerSpec): List<ReaderSpread> = buildList {
    val halves = spec.pageHalves()
    var index = 0
    while (index < pages.size) {
        val first = pages[index]
        val second = pages.getOrNull(index + 1)
        when {
            spec.dualPageSplit && first.size?.wide == true -> {
                for (half in halves) add(ReaderSpread(first.number, half = half))
            }
            !spec.dualPageSplit && spec.doublePages && !(spec.shiftDoublePages && index == 0) &&
                first.size?.wide != true && second != null && second.size?.wide != true -> {
                add(ReaderSpread(first.number, second.number))
                index++
            }
            else -> add(ReaderSpread(first.number))
        }
        index++
    }
}

internal class PagerViewer(
    context: Context,
    private val scope: CoroutineScope,
    private val store: ReaderPageStore,
    private val book: ReaderBook,
    private val pages: List<ReaderPage>,
    private val spec: ViewerSpec,
    private val events: ViewerEvents,
    start: Int,
    startHalf: PageHalf = PageHalf.FULL,
    private val waterRipple: EinkWaterRipple = EinkWaterRipple.process,
    private val renderBase: (InputStream, Rect?, Boolean, Int, Int, DownsampleFilter, Int) -> Bitmap? = DEFAULT_RENDER_BASE,
    private val renderSpatialBase: ((
        InputStream,
        Rect?,
        Boolean,
        Int,
        Int,
        SpatialFilterSpec,
        Int,
        ByteBuffer,
        Int,
        Long,
        Boolean,
    ) -> Bitmap?)? = null,
) : ReaderViewer, FreeLoupeGestureHost {
    private val mode = spec.effectiveMode
    private val instantTurns = spec.instantPageTurns(waterRipple.isSupported)
    private val rippleEnabled = spec.usesWaterRipple(waterRipple.isSupported)
    private val firstHalf = spec.pageHalves().first()
    private val maxTargetPixels = PageResampler.recommendedMaxTargetPixels(
        einkMode = spec.einkMode,
        lowRam = PageResampler.isLowRamDevice(context),
    )
    private var spatialSpec: SpatialFilterSpec = spec.effectiveSpatialFilter()
    private var colorLut: PrecomputedColorLut? = spec.colorLut?.takeUnless { it.isIdentity }
    private var einkOffload: EinkOffloadViewerSpec? = if (spec.einkMode) spec.einkOffload?.takeIf { it.isActive } else null
    private val pager = ViewPager2(context)
    private val recycler = pager.getChildAt(0) as RecyclerView
    private var spreads = readerSpreads(pages, spec)
    private var focus = start.coerceIn(1, pages.size.coerceAtLeast(1))
    private var focusHalf = startHalf.takeIf { spec.dualPageSplit } ?: PageHalf.FULL
    override val position: ReaderPosition
        get() = ReaderPosition(focus, focusHalf)
    override val currentVisiblePages: List<Int>
        get() {
            val currentSpread = spreads.getOrNull(pager.currentItem - 1) ?: return listOf(focus)
            val ordered = (currentSpread.start..currentSpread.end).toList()
            return if (mode == ReadingMode.RIGHT_TO_LEFT) ordered.asReversed() else ordered
        }
    override val adjacentPreloadedPages: Set<Int>
        get() {
            val nextSpread = spreads.getOrNull(pager.currentItem) ?: return emptySet()
            return (nextSpread.start..nextSpread.end).toSet()
        }
    private var neighborProbe: Job? = null
    private var probedPage: Int? = null
    private var skippedTransition: Int? = null
    private var lastColor: Int? = null
    private var regroup = false
    private var repageScheduled = false
    private var repaging = false
    private var closed = false
    private var suppressTap = false
    private val pinnedPages = linkedSetOf<Int>()
    private val adapter = Pages()
    private val touchSlop = ViewConfiguration.get(context).scaledTouchSlop
    private var freeLoupeListener: FreeLoupeGestureListener? = null
    private var freeLoupeTimerRunnable: Runnable? = null

    private val tapDetector = GestureDetector(context, object : GestureDetector.SimpleOnGestureListener() {
        override fun onDown(e: MotionEvent) = true

        override fun onLongPress(e: MotionEvent) {
            if (closed || suppressTap || freeLoupeTracker.enabled || hitsActionAt(e.x, e.y)) return
            val holder = currentPageHolder() ?: return
            suppressTap = true
            holder.longPressTarget(e.x, e.y)?.let(events::longPress)
        }

        override fun onSingleTapConfirmed(e: MotionEvent): Boolean {
            if (!closed && pager.width > 0 && pager.height > 0 &&
                !suppressTap && !hitsActionAt(e.x, e.y)
            ) {
                events.tap(e.x / pager.width, e.y / pager.height)
            }
            return true
        }
    })

    private val freeLoupeTracker: FreeLoupeTouchStateMachine = FreeLoupeTouchStateMachine(
        touchSlopPx = touchSlop.toFloat(),
        scheduleTimer = { delayMs, action ->
            freeLoupeTimerRunnable?.let(view::removeCallbacks)
            val runnable = Runnable {
                freeLoupeTimerRunnable = null
                action()
            }
            freeLoupeTimerRunnable = runnable
            view.postDelayed(runnable, delayMs)
        },
        cancelTimer = {
            freeLoupeTimerRunnable?.let(view::removeCallbacks)
            freeLoupeTimerRunnable = null
        },
        canActivateAt = { x, y ->
            !closed &&
                !spec.einkMode &&
                view.isAttachedToWindow &&
                pager.scrollState == ViewPager2.SCROLL_STATE_IDLE &&
                !hitsActionAt(x, y) &&
                hitTestFreeLoupe(x, y, clampToPage = false) != null
        },
        onActivate = { x, y ->
            suppressTap = true
            view.parent?.requestDisallowInterceptTouchEvent(true)
            cancelChildrenTouchForLoupe(x, y)
            view.performHapticFeedback(HapticFeedbackConstants.LONG_PRESS)
            hitTestFreeLoupe(x, y, clampToPage = true)?.let { freeLoupeListener?.onFreeLoupeSample(it) }
        },
        onMove = { x, y ->
            hitTestFreeLoupe(x, y, clampToPage = true)?.let { freeLoupeListener?.onFreeLoupeSample(it) }
        },
        onEnd = {
            view.parent?.requestDisallowInterceptTouchEvent(false)
            freeLoupeListener?.onFreeLoupeEnd()
        },
    )

    private var cancelChildrenAction: ((Float, Float) -> Unit)? = null

    private fun cancelChildrenTouchForLoupe(x: Float, y: Float) {
        cancelChildrenAction?.invoke(x, y)
    }

    override val view = object : FrameLayout(context) {
        private var transition = -1
        private var down = 0f
        private var downAcross = 0f

        init {
            cancelChildrenAction = { cx, cy ->
                transition = -1
                suppressTap = true
                val now = SystemClock.uptimeMillis()
                val cancel = MotionEvent.obtain(now, now, MotionEvent.ACTION_CANCEL, cx, cy, 0)
                try {
                    tapDetector.onTouchEvent(cancel)
                    super.dispatchTouchEvent(cancel)
                } finally {
                    cancel.recycle()
                }
            }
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
                        transition = -1
                        suppressTap = true
                        return true
                    }
                    FreeLoupeTouchOutcome.CANCELLED_FOR_MULTITOUCH -> {
                        transition = -1
                        suppressTap = true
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
                            super.dispatchTouchEvent(syntheticDown)
                        } finally {
                            syntheticDown.recycle()
                        }
                        return super.dispatchTouchEvent(event)
                    }
                    FreeLoupeTouchOutcome.PASS_THROUGH -> Unit
                }
            }
            val coordinate = if (mode == ReadingMode.VERTICAL) event.y else event.x
            val across = if (mode == ReadingMode.VERTICAL) event.x else event.y
            when (event.actionMasked) {
                MotionEvent.ACTION_DOWN -> {
                    suppressTap = hitsActionAt(event.x, event.y)
                    transition = pager.currentItem
                    down = coordinate
                    downAcross = across
                }
                MotionEvent.ACTION_POINTER_DOWN, MotionEvent.ACTION_CANCEL -> {
                    transition = -1
                    suppressTap = true
                }
                MotionEvent.ACTION_UP -> {
                    if (hitsActionAt(event.x, event.y)) suppressTap = true
                    val delta = (coordinate - down) * if (mode == ReadingMode.RIGHT_TO_LEFT) 1 else -1
                    if (!suppressTap && transition == pager.currentItem && abs(delta) > touchSlop * 4 &&
                        abs(delta) > abs(across - downAcross) &&
                        (instantTurns || (transition == 0 && delta < 0) || (transition == spreads.size + 1 && delta > 0))
                    ) {
                        if (instantTurns) {
                            val holder = currentPageHolder()
                            if (holder?.canPan(mode == ReadingMode.VERTICAL, coordinate < down) != true) {
                                suppressTap = true
                                turnPage(delta > 0)
                            }
                        } else {
                            events.transition(delta > 0)
                        }
                    }
                }
            }
            val detected = tapDetector.onTouchEvent(event)
            return super.dispatchTouchEvent(event) || detected
        }
    }

    private val callback = object : ViewPager2.OnPageChangeCallback() {
        override fun onPageSelected(position: Int) {
            freeLoupeTracker.reset()
            if (!closed && !repaging) updateSelection(position)
            refreshLoading()
            refreshActivePages()
            pager.post {
                refreshLoading()
                refreshActivePages()
                publishPosition()
            }
        }

        override fun onPageScrollStateChanged(state: Int) {
            if (state != ViewPager2.SCROLL_STATE_IDLE) {
                freeLoupeTracker.reset()
            }
            if (state == ViewPager2.SCROLL_STATE_IDLE) {
                refreshActivePages()
                if (regroup) requestRepage() else publishPosition()
            }
        }
    }

    init {
        pager.orientation = if (mode == ReadingMode.VERTICAL) ViewPager2.ORIENTATION_VERTICAL else ViewPager2.ORIENTATION_HORIZONTAL
        val layoutDir = if (mode == ReadingMode.RIGHT_TO_LEFT) View.LAYOUT_DIRECTION_RTL else View.LAYOUT_DIRECTION_LTR
        pager.layoutDirection = layoutDir
        recycler.layoutDirection = layoutDir
        pager.isUserInputEnabled = !instantTurns
        pager.offscreenPageLimit = 1
        (recycler.layoutManager as? LinearLayoutManager)?.isItemPrefetchEnabled = false
        recycler.itemAnimator = null
        pager.adapter = adapter
        pager.registerOnPageChangeCallback(callback)
        view.addView(pager, FrameLayout.LayoutParams(-1, -1))
        showFocus()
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

    private fun updateSelection(position: Int) {
        val spread = spreads.getOrNull(position - 1)
        if (spread != null) {
            val pendingHalf = focus == spread.start && spread.half == PageHalf.FULL &&
                spec.dualPageSplit && pages[spread.start - 1].size == null
            if (focus !in spread.start..spread.end) focus = spread.start
            if (!pendingHalf) focusHalf = spread.half
            skippedTransition = null
            syncPinnedPages((spread.start..spread.end).toSet())
        } else {
            syncPinnedPages(emptySet())
        }
        events.selected(spread?.end)
    }

    private fun publishPosition() {
        if (closed || repaging || regroup || pager.scrollState != ViewPager2.SCROLL_STATE_IDLE) return
        val position = pager.currentItem
        val spread = spreads.getOrNull(position - 1)
        if (spread == null) {
            val forward = position != 0
            if (skippedTransition != position && skipsTransition(forward)) {
                skippedTransition = position
                events.transition(forward)
            }
            return
        }
        val holder = currentPageHolder() ?: return
        if (holder.spread != spread) return
        val error = holder.failure
        if (error != null) events.pageError(error)
        if (holder.ready) {
            holder.edgeColor?.takeIf { it != lastColor }?.let {
                lastColor = it
                events.pageBackgroundDetected(it)
            }
            events.viewed(spread.end, pageFinished = spec.finishesPage(spread.half), half = spread.half)
            probeNeighbors(spread.end)
        }
    }

    private fun probeNeighbors(page: Int) {
        if (!spec.dualPageSplit || probedPage == page) return
        probedPage = page
        neighborProbe?.cancel()
        neighborProbe = scope.launch {
            for (neighbor in listOfNotNull(pages.getOrNull(page), pages.getOrNull(page - 2))) {
                if (neighbor.size != null) continue
                val offloadRequest = buildOffloadRequest(
                    half = PageHalf.FULL,
                    rotate = 0,
                    spreadPageCount = 1,
                )
                val size = try {
                    store.size(book, neighbor, background = true, offloadRequest = offloadRequest)
                } catch (cancel: CancellationException) {
                    throw cancel
                } catch (_: Exception) {
                    continue
                } catch (_: LinkageError) {
                    continue
                } catch (_: OutOfMemoryError) {
                    continue
                }
                if (size.wide) requestRepage()
            }
        }
    }

    private fun refreshLoading() {
        for (index in 0 until recycler.childCount) {
            (recycler.getChildViewHolder(recycler.getChildAt(index)) as? PageHolder)?.updateLoading()
        }
    }

    private fun refreshActivePages() {
        val idle = pager.scrollState == ViewPager2.SCROLL_STATE_IDLE
        for (index in 0 until recycler.childCount) {
            val holder = recycler.getChildViewHolder(recycler.getChildAt(index)) as? PageHolder ?: continue
            val active = !closed && holder.bindingAdapterPosition == pager.currentItem
            if (active || idle) {
                holder.setActiveForBase(active)
            }
        }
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
        val spatialChanged = spatialSpec != nextSpatial
        val colorChanged = this.colorLut?.signature != nextColorLut?.signature
        spatialSpec = nextSpatial
        this.colorLut = nextColorLut
        if (!spatialChanged && !colorChanged) return
        for (index in 0 until recycler.childCount) {
            val holder = recycler.getChildViewHolder(recycler.getChildAt(index)) as? PageHolder ?: continue
            if (spatialChanged) holder.refreshResampling()
            if (colorChanged) holder.refreshColor()
        }
    }

    override fun updateEinkOffload(offload: EinkOffloadViewerSpec?) {
        val nextOffload = if (spec.einkMode) offload?.takeIf { it.isActive } else null
        if (einkOffload == nextOffload) return
        einkOffload = nextOffload
        for (index in 0 until recycler.childCount) {
            val holder = recycler.getChildViewHolder(recycler.getChildAt(index)) as? PageHolder ?: continue
            holder.reloadForOffloadChange()
        }
    }

    override fun offloadRequestsForPrefetch(page: ReaderPage): List<EinkOffloadRequest> {
        if (!spec.einkMode || einkOffload == null) return emptyList()
        val matchingSpreads = spreads.filter { page.number in it.start..it.end }
        if (matchingSpreads.isEmpty()) {
            val req = buildOffloadRequest(
                half = PageHalf.FULL,
                rotate = requestedRotationFor(page.size),
                spreadPageCount = 1,
            )
            return listOfNotNull(req)
        }
        return matchingSpreads.mapNotNull { spread ->
            val half = if (spread.start == spread.end) spread.half else PageHalf.FULL
            val spreadCount = (spread.end - spread.start + 1).coerceAtLeast(1)
            buildOffloadRequest(
                half = half,
                rotate = requestedRotationFor(page.size),
                spreadPageCount = spreadCount,
            )
        }
    }

    private fun requestedRotationFor(size: PageSize?): Int {
        val rotate = spec.dualPageRotateToFit && !spec.dualPageSplit && size?.wide == true
        return when {
            !rotate -> 0
            spec.dualPageRotateToFitInvert -> 270
            else -> 90
        }
    }

    private fun offloadViewportSize(spreadPageCount: Int): Pair<Int, Int> {
        val dm = view.resources.displayMetrics
        val rawW = if (pager.width > 0) pager.width else dm.widthPixels.coerceAtLeast(EinkOffloadCapabilities.MIN_EDGE)
        val rawH = if (pager.height > 0) pager.height else dm.heightPixels.coerceAtLeast(EinkOffloadCapabilities.MIN_EDGE)
        val effW = if (spreadPageCount >= 2) {
            (rawW / spreadPageCount).coerceAtLeast(EinkOffloadCapabilities.MIN_EDGE)
        } else {
            rawW
        }
        return effW to rawH
    }

    private fun buildOffloadRequest(
        half: PageHalf,
        rotate: Int,
        spreadPageCount: Int,
    ): EinkOffloadRequest? {
        if (!spec.einkMode) return null
        val activeOffload = einkOffload ?: return null
        val (vpW, vpH) = offloadViewportSize(spreadPageCount)
        return activeOffload.buildRequest(
            viewportWidth = vpW,
            viewportHeight = vpH,
            cropBorders = spec.cropBorders,
            part = EinkOffloadPart.fromPageHalf(half),
            rotate = rotate,
            fit = scaleTypeToOffloadFit(spec.scaleType),
        )
    }

    override fun setFreeLoupeGesture(enabled: Boolean, listener: FreeLoupeGestureListener?) {
        val allow = enabled && !spec.einkMode && !closed
        freeLoupeListener = if (allow) listener else null
        freeLoupeTracker.enabled = allow
    }

    override fun cancelFreeLoupeGesture() {
        freeLoupeTracker.reset()
    }

    private fun hitTestFreeLoupe(viewportX: Float, viewportY: Float, clampToPage: Boolean): ViewerFreeLoupeSample? {
        if (closed) return null
        return currentPageHolder()?.hitTestFreeLoupe(viewportX, viewportY, clampToPage)
    }

    override fun hitTestBubblePage(viewportX: Float, viewportY: Float): ViewerBubblePageHit? {
        if (closed) return null
        return currentPageHolder()?.hitTestBubblePage(viewportX, viewportY)
    }

    override fun visibleBubblePages(): List<ViewerBubbleVisiblePage> {
        if (closed) return emptyList()
        return currentPageHolder()?.visibleBubblePages().orEmpty()
    }

    private fun currentPageHolder(): PageHolder? =
        recycler.findViewHolderForAdapterPosition(pager.currentItem) as? PageHolder

    private fun hitsActionAt(x: Float, y: Float): Boolean {
        val holder = recycler.findViewHolderForAdapterPosition(pager.currentItem)
        return when (holder) {
            is PageHolder -> holder.hitsAction(view, x, y)
            else -> (holder?.itemView as? ReaderTransitionView)?.hitsAction(view, x, y) == true
        }
    }

    private fun skipsTransition(forward: Boolean): Boolean =
        !spec.alwaysShowChapterTransition && events.transitionInfo(forward).adjacentTitle != null

    private fun requestRepage() {
        regroup = true
        if (repageScheduled) return
        repageScheduled = true
        pager.post {
            repageScheduled = false
            if (closed || !regroup || pager.scrollState != ViewPager2.SCROLL_STATE_IDLE) return@post
            if (recycler.isComputingLayout) {
                requestRepage()
                return@post
            }
            repage()
        }
    }

    private fun repage() {
        regroup = false
        val next = readerSpreads(pages, spec)
        if (next == spreads) {
            for (index in 0 until recycler.childCount) {
                (recycler.getChildViewHolder(recycler.getChildAt(index)) as? PageHolder)?.load()
            }
            refreshActivePages()
            recycler.post(::publishPosition)
            return
        }
        val before = pager.currentItem == 0
        val after = pager.currentItem == spreads.size + 1
        val previous = spreads
        val diff = DiffUtil.calculateDiff(object : DiffUtil.Callback() {
            override fun getOldListSize() = previous.size + 2
            override fun getNewListSize() = next.size + 2
            override fun areItemsTheSame(oldItemPosition: Int, newItemPosition: Int): Boolean =
                itemId(previous, oldItemPosition) == itemId(next, newItemPosition)
            override fun areContentsTheSame(oldItemPosition: Int, newItemPosition: Int): Boolean =
                previous.getOrNull(oldItemPosition - 1) == next.getOrNull(newItemPosition - 1)
        }, false)
        repaging = true
        spreads = next
        diff.dispatchUpdatesTo(adapter)
        when {
            before -> pager.setCurrentItem(0, false)
            after -> pager.setCurrentItem(spreads.size + 1, false)
            else -> showFocus()
        }
        repaging = false
        updateSelection(pager.currentItem)
        refreshActivePages()
        recycler.post(::publishPosition)
    }

    override fun move(forward: Boolean) {
        if (mode.isHorizontalPaged) moveSide(forward != (mode == ReadingMode.RIGHT_TO_LEFT))
        else turnPage(forward)
    }

    private fun turnPage(forward: Boolean) {
        val current = pager.currentItem
        val target = current + if (forward) 1 else -1
        val enteringTransition = target == 0 || target == spreads.size + 1
        if (target !in 0 until adapter.itemCount || (enteringTransition && skipsTransition(forward))) {
            events.transition(forward)
            return
        }
        val pageTurn = current in 1..spreads.size && target in 1..spreads.size
        val refresh = instantTurns && pageTurn && events.shouldRefreshOnPageTurn()
        if (rippleEnabled && pageTurn && !refresh) {
            waterRipple.prepare(
                forward, mode == ReadingMode.RIGHT_TO_LEFT, pager.display?.rotation ?: Surface.ROTATION_0,
                spec.waterRippleMode,
            )
        }
        pager.setCurrentItem(target, !instantTurns)
        if (refresh) events.refreshAfterPageTurn()
    }

    override fun moveSide(right: Boolean) {
        if (spec.navigateToPan && currentPageHolder()?.panSide(right) == true) return
        turnPage(right != (mode == ReadingMode.RIGHT_TO_LEFT))
    }

    override fun seek(page: Int) {
        if (pages.isEmpty()) return
        focus = page.coerceIn(1, pages.size)
        focusHalf = PageHalf.FULL
        showFocus()
    }

    private fun showFocus() {
        val position = spreads.indexOfFirst { focus in it.start..it.end && it.half == focusHalf }
            .takeIf { it >= 0 } ?: spreads.indexOfFirst { focus in it.start..it.end }
        if (position < 0) return
        val target = position + 1
        if (pager.currentItem != target) pager.setCurrentItem(target, false)
        else if (!repaging) updateSelection(target)
    }

    override fun recycle() {
        closed = true
        syncPinnedPages(emptySet())
        freeLoupeTracker.enabled = false
        freeLoupeListener = null
        neighborProbe?.cancel()
        pager.unregisterOnPageChangeCallback(callback)
        pager.adapter = null
    }

    override fun refreshTransitions() {
        adapter.notifyItemChanged(0)
        adapter.notifyItemChanged(adapter.itemCount - 1)
        pager.post(::publishPosition)
    }

    override fun updateTransitionAppearance() = recycler.updateTransitionAppearance()

    private fun itemId(items: List<ReaderSpread>, position: Int): Long = when (position) {
        0 -> Long.MIN_VALUE
        items.size + 1 -> Long.MAX_VALUE
        else -> {
            val spread = items[position - 1]
            // The first half keeps the original item ID when a placeholder splits.
            spread.start.toLong() * 2 + if (spread.half == PageHalf.FULL || spread.half == firstHalf) 0 else 1
        }
    }

    private inner class Pages : RecyclerView.Adapter<RecyclerView.ViewHolder>() {
        init {
            setHasStableIds(true)
        }

        override fun getItemId(position: Int) = itemId(spreads, position)
        override fun getItemCount() = spreads.size + 2

        override fun getItemViewType(position: Int) = if (position == 0 || position == itemCount - 1) 1 else 0

        override fun onCreateViewHolder(parent: ViewGroup, viewType: Int): RecyclerView.ViewHolder {
            if (viewType == 0) return PageHolder(parent.context)
            return object : RecyclerView.ViewHolder(ReaderTransitionView(parent.context, events).apply {
                layoutParams = RecyclerView.LayoutParams(-1, -1)
            }) {}
        }

        override fun onBindViewHolder(holder: RecyclerView.ViewHolder, position: Int) {
            if (holder is PageHolder) holder.bind(spreads[position - 1])
            else (holder.itemView as ReaderTransitionView).bind(position != 0, spec.alwaysShowChapterTransition)
        }

        override fun onViewAttachedToWindow(holder: RecyclerView.ViewHolder) {
            (holder as? PageHolder)?.load()
        }

        override fun onViewDetachedFromWindow(holder: RecyclerView.ViewHolder) {
            (holder as? PageHolder)?.release()
        }

        override fun onViewRecycled(holder: RecyclerView.ViewHolder) {
            (holder as? PageHolder)?.release()
        }
    }

    private sealed class HolderLoadState {
        data object Idle : HolderLoadState()
        data object Loading : HolderLoadState()
        data object Ready : HolderLoadState()
        data class Failed(val error: Throwable, val failedPage: ReaderPage? = null) : HolderLoadState()
    }

    private inner class PageHolder(context: Context) : RecyclerView.ViewHolder(FrameLayout(context)) {
        private val container = itemView as FrameLayout
        private val row = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            layoutDirection = View.LAYOUT_DIRECTION_LTR
            gravity = Gravity.CENTER
        }
        private val loading = PageLoadingView(context, scope, store, book, pages.size, events)
        private val error = TextView(context).apply {
            gravity = Gravity.CENTER
            setPadding(context.dp(16), context.dp(16), context.dp(16), context.dp(16))
            text = AppStrings.tr("无法加载此页，点击重试")
            setTextColor(Color.WHITE)
            setBackgroundColor(0xDD202020.toInt())
            setOnClickListener {
                val failed = (loadState as? HolderLoadState.Failed)?.failedPage
                release()
                load(retry = true, failed = failed)
            }
        }
        private val images = mutableListOf<TiledPage>()
        private val pendingPages = linkedSetOf<ReaderPage>()
        private val aspectRatios = mutableListOf<Float>()
        private var loadJob: Job? = null
        private var readyCount = 0
        private var loadState: HolderLoadState = HolderLoadState.Idle
        var edgeColor: Int? = null
            private set
        var spread: ReaderSpread? = null
            private set
        val ready: Boolean get() = loadState is HolderLoadState.Ready
        val failure: Throwable? get() = (loadState as? HolderLoadState.Failed)?.error

        init {
            container.layoutParams = RecyclerView.LayoutParams(-1, -1)
            container.addView(row, FrameLayout.LayoutParams(-1, -1))
            container.addView(loading, FrameLayout.LayoutParams(-2, -2, Gravity.CENTER))
            // The error remains tappable even with all page pixels unloaded.
            container.addView(error, FrameLayout.LayoutParams(-2, -2, Gravity.CENTER))
            row.addOnLayoutChangeListener { _, _, _, _, _, _, _, _, _ -> sizeSpread() }
            release()
        }

        fun bind(value: ReaderSpread) {
            if (spread == value) return
            release()
            spread = value
            if (container.isAttachedToWindow) load()
        }

        fun load(retry: Boolean = false, failed: ReaderPage? = null) {
            val value = spread ?: return
            if (loadJob != null || images.isNotEmpty() || loadState is HolderLoadState.Failed || closed) return
            loadState = HolderLoadState.Loading
            val physicalPages = (value.start..value.end).map { pages[it - 1] }
                .let { if (mode == ReadingMode.RIGHT_TO_LEFT) it.asReversed() else it }
            error.visibility = View.GONE
            loading.visibility = View.VISIBLE
            pendingPages.addAll(physicalPages)
            updateLoading()
            loadJob = scope.launch(start = CoroutineStart.LAZY) {
                val preopened = AtomicReferenceArray<OpenedPageStream?>(physicalPages.size)
                val preopenedRotations = IntArray(physicalPages.size)
                try {
                    if (retry) {
                        for (page in failed?.let(::listOf) ?: physicalPages) store.evict(book, page)
                    }
                    val activeOffload = einkOffload
                    val sizes: List<PageSize?> = if (activeOffload != null) {
                        val knownSingleSplitMismatch = physicalPages.size == 1 &&
                            spec.dualPageSplit &&
                            physicalPages[0].size != null &&
                            (physicalPages[0].size?.wide == true) != (value.half != PageHalf.FULL)
                        val knownDoubleHasWide = physicalPages.size == 2 &&
                            physicalPages.any { it.size?.wide == true }
                        if (knownSingleSplitMismatch || knownDoubleHasWide) {
                            physicalPages.map { it.size }
                        } else {
                            val initialHalf = if (value.start == value.end) value.half else PageHalf.FULL
                            coroutineScope {
                                physicalPages.mapIndexed { index, page ->
                                    async {
                                        val initRot = requestedRotationFor(page.size)
                                        preopenedRotations[index] = initRot
                                        val req = buildOffloadRequest(
                                            half = initialHalf,
                                            rotate = initRot,
                                            spreadPageCount = physicalPages.size,
                                        ) ?: return@async page.size
                                        val opened = store.openWithOffload(book, page, req)
                                        try {
                                            val resolved = page.size
                                                ?: opened.offloadMeta.origSize?.also { page.size = it }
                                                ?: withContext(tileDecodes) {
                                                    store.resolvePageSizeFromStream(page, opened.stream, opened.offloadMeta)
                                                }
                                            if (!preopened.compareAndSet(index, null, opened)) {
                                                runCatching { opened.close() }
                                            }
                                            resolved
                                        } catch (err: Throwable) {
                                            runCatching { opened.close() }
                                            throw err
                                        }
                                    }
                                }.map { it.await() }
                            }
                        }
                    } else if (spec.dualPageSplit || spec.dualPageRotateToFit || physicalPages.size == 2) {
                        coroutineScope {
                            physicalPages.map { page -> async { store.size(book, page) } }.map { it.await() }
                        }
                    } else {
                        physicalPages.map { it.size }
                    }
                    val shouldSplit = spec.dualPageSplit && sizes.first()?.wide == true
                    val needsRepage = (spec.dualPageSplit && shouldSplit != (value.half != PageHalf.FULL)) ||
                        (physicalPages.size == 2 && sizes.any { it?.wide == true })
                    if (needsRepage && readerSpreads(pages, spec) != spreads) {
                        requestRepage()
                        return@launch
                    }
                    if (physicalPages.size == 2) {
                        aspectRatios.addAll(
                            sizes.map { s -> if (s != null && s.width > 0 && s.height > 0) 1f / s.ratio else 1f / 1.4f },
                        )
                    }

                    physicalPages.forEachIndexed { index, page ->
                        val image = TiledPage(container.context, page)
                        val half = if (value.start == value.end) value.half else PageHalf.FULL
                        image.pageHalf = half
                        image.setActiveForBase(!closed && bindingAdapterPosition == pager.currentItem)
                        images.add(image)
                        row.addView(image, LinearLayout.LayoutParams(0, -1, 1f))
                        sizeSpread()
                        val requestedRotation = requestedRotationFor(sizes[index])
                        val takenPreopened = preopened.getAndSet(index, null)
                        val opened: OpenedPageStream? = if (takenPreopened != null) {
                            val needsRotateRefetch = requestedRotation != preopenedRotations[index] &&
                                !takenPreopened.offloadMeta.fallback
                            if (needsRotateRefetch) {
                                runCatching { takenPreopened.close() }
                                val rotatedReq = buildOffloadRequest(
                                    half = half,
                                    rotate = requestedRotation,
                                    spreadPageCount = physicalPages.size,
                                )
                                if (rotatedReq != null) store.openWithOffload(book, page, rotatedReq) else null
                            } else {
                                takenPreopened
                            }
                        } else {
                            val offloadRequest = buildOffloadRequest(
                                half = half,
                                rotate = requestedRotation,
                                spreadPageCount = physicalPages.size,
                            )
                            if (offloadRequest != null) {
                                store.openWithOffload(book, page, offloadRequest)
                            } else {
                                null
                            }
                        }
                        var pageStream: InputStream? = opened?.stream
                        var pageCloseable: Closeable? = opened
                        var streamOwnedByImage = false
                        try {
                            val appliedOps = opened?.offloadMeta?.appliedOps ?: EinkOffloadAppliedOps.NONE
                            val localOps = resolveLocalPipelineAfterOffload(
                                requestedCropBorders = spec.cropBorders,
                                requestedHalf = half,
                                requestedRotationDegrees = requestedRotation,
                                requestedSpatialFilter = spatialSpec,
                                requestedColorLut = colorLut,
                                appliedOps = appliedOps,
                            )
                            val region = when {
                                localOps.splitHalf == PageHalf.FULL -> null
                                opened != null -> withContext(tileDecodes) {
                                    computeSplitRegionFromFileStream(opened.stream, localOps.splitHalf, localOps.cropBorders)
                                }
                                else -> store.splitRegion(book, page, localOps.splitHalf, localOps.cropBorders)
                            }
                            if (pageStream == null) {
                                val regular = store.open(book, page)
                                pageStream = regular
                                pageCloseable = regular
                            }
                            val input = checkNotNull(pageStream)
                            val closeable = checkNotNull(pageCloseable)
                            streamOwnedByImage = true
                            image.show(
                                input = input,
                                closeable = closeable,
                                openedStream = opened,
                                region = region,
                                rotationDegrees = localOps.rotationDegrees,
                                cropBorders = localOps.cropBorders,
                                appliedOps = appliedOps,
                                onSize = { size ->
                                    if (aspectRatios.size == 2) {
                                        aspectRatios[index] = 1f / size.ratio
                                        sizeSpread()
                                    }
                                },
                                onLoaded = {
                                    pendingPages.remove(page)
                                    updateLoading()
                                    readyCount++
                                    if (readyCount == physicalPages.size && loadState !is HolderLoadState.Failed) {
                                        loading.visibility = View.GONE
                                        loadState = HolderLoadState.Ready
                                        publishPosition()
                                    }
                                },
                                onError = { fail(it, page) },
                            )
                        } catch (error: Throwable) {
                            if (!streamOwnedByImage) {
                                runCatching { pageCloseable?.close() }
                            }
                            throw error
                        }
                    }
                    if (spec.autoBackground) {
                        edgeColor = try {
                            store.edgeColor(book, pages[value.start - 1], value.half, spec.cropBorders)
                        } catch (cancel: CancellationException) {
                            throw cancel
                        } catch (_: Exception) {
                            null
                        } catch (_: LinkageError) {
                            null
                        } catch (_: OutOfMemoryError) {
                            null
                        }
                        publishPosition()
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
                    for (i in 0 until preopened.length()) {
                        preopened.getAndSet(i, null)?.let { stream -> runCatching { stream.close() } }
                    }
                    if (loadJob === coroutineContext[Job]) loadJob = null
                }
            }
            loadJob?.start()
        }

        fun updateLoading() {
            val active = !closed && failure == null && bindingAdapterPosition == pager.currentItem
            loading.observe(if (active) pendingPages.firstOrNull() else null)
        }

        fun setActiveForBase(active: Boolean) = images.forEach { it.setActiveForBase(active) }

        fun refreshResampling() = images.forEach { it.scheduleBase(resetFallback = true) }

        fun refreshColor() = images.forEach { it.refreshColor() }

        fun reloadForOffloadChange() {
            if (spread == null || closed) return
            release()
            if (container.isAttachedToWindow) load()
        }

        fun hitTestBubblePage(viewportX: Float, viewportY: Float): ViewerBubblePageHit? {
            for (tile in images) {
                tile.hitTestBubblePage(viewportX, viewportY)?.let { return it }
            }
            return null
        }

        fun hitTestFreeLoupe(viewportX: Float, viewportY: Float, clampToPage: Boolean): ViewerFreeLoupeSample? {
            for (tile in images) {
                tile.hitTestFreeLoupe(viewportX, viewportY, clampToPage = false)?.let { return it }
            }
            if (!clampToPage || images.isEmpty()) return null
            var bestTile: TiledPage? = null
            var bestDist = Float.MAX_VALUE
            for (tile in images) {
                val pt = ancestorToChildPoint(tile, view, viewportX, viewportY) ?: continue
                val dx = when {
                    pt.x < 0f -> -pt.x
                    pt.x > tile.width -> pt.x - tile.width
                    else -> 0f
                }
                val dy = when {
                    pt.y < 0f -> -pt.y
                    pt.y > tile.height -> pt.y - tile.height
                    else -> 0f
                }
                val dist = dx * dx + dy * dy
                if (dist < bestDist) {
                    bestDist = dist
                    bestTile = tile
                }
            }
            return bestTile?.hitTestFreeLoupe(viewportX, viewportY, clampToPage = true)
        }

        fun visibleBubblePages(): List<ViewerBubbleVisiblePage> =
            images.mapNotNull { it.toVisibleBubblePage() }

        private fun fail(problem: Throwable, page: ReaderPage? = null) {
            if (loadState is HolderLoadState.Failed) return
            loadState = HolderLoadState.Failed(problem, page)
            val failedPages = page?.let(::listOf)
                ?: spread?.let { (it.start..it.end).map { num -> pages[num - 1] } }.orEmpty()
            for (failedItem in failedPages) {
                store.markPageFailed(book.id, failedItem.number, problem, failedItem.cacheRevision)
            }
            loading.observe(null)
            loading.visibility = View.GONE
            error.text = AppStrings.tr("无法加载此页，点击重试")
            error.visibility = View.VISIBLE
            publishPosition()
        }

        private fun sizeSpread() {
            if (aspectRatios.size != 2 || row.width == 0 || row.height == 0) return
            val height = minOf(row.height.toFloat(), row.width / aspectRatios.sum())
            images.forEachIndexed { index, image ->
                val width = (height * aspectRatios[index]).roundToInt().coerceAtLeast(1)
                val params = image.layoutParams as LinearLayout.LayoutParams
                if (params.width != width || params.weight != 0f) {
                    params.width = width
                    params.weight = 0f
                    image.layoutParams = params
                }
            }
        }

        fun release() {
            loadJob?.cancel()
            loadJob = null
            row.removeAllViews()
            images.forEach { it.release() }
            images.clear()
            pendingPages.clear()
            loading.observe(null)
            aspectRatios.clear()
            readyCount = 0
            edgeColor = null
            loadState = HolderLoadState.Idle
            loading.visibility = View.VISIBLE
            error.visibility = View.GONE
        }

        fun hitsAction(parent: View, x: Float, y: Float) =
            error.containsTouch(parent, x, y) || loading.hitsAction(parent, x, y)

        fun longPressTarget(x: Float, y: Float): LongPressPageTarget? {
            val current = spread ?: return null
            if (images.isEmpty()) return null
            val viewLocation = IntArray(2)
            val imageLocation = IntArray(2)
            view.getLocationInWindow(viewLocation)
            val touchX = viewLocation[0] + x
            val touchY = viewLocation[1] + y
            val index = images.indexOfFirst { image ->
                image.getLocationInWindow(imageLocation)
                touchX >= imageLocation[0] && touchX < imageLocation[0] + image.width &&
                    touchY >= imageLocation[1] && touchY < imageLocation[1] + image.height
            }
            if (index < 0) return null
            if (current.start == current.end) {
                return LongPressPageTarget(current.start, half = current.half, viewportX = x, viewportY = y)
            }
            return if ((index == 0) == (mode != ReadingMode.RIGHT_TO_LEFT)) {
                LongPressPageTarget(current.start, current.end, viewportX = x, viewportY = y)
            } else {
                LongPressPageTarget(current.end, current.start, viewportX = x, viewportY = y)
            }
        }

        fun panSide(right: Boolean): Boolean = images.any { it.panSide(right) }

        fun canPan(vertical: Boolean, towardRightOrBottom: Boolean): Boolean =
            images.any { it.canPan(vertical, towardRightOrBottom) }
    }

    /**
     * Pure spatial cache key for `TiledPage` base bitmaps.
     * Deliberately excludes all color-stage parameters so color tweaks never re-run
     * spatial anti-moire resampling.
     */
    internal data class SpatialBaseRequest(
        val width: Int,
        val height: Int,
        val spatialSpec: SpatialFilterSpec,
    )

    private inner class TiledPage(context: Context, private val page: ReaderPage) : FrameLayout(context) {
        var pageHalf: PageHalf = PageHalf.FULL
        private var baseJob: Job? = null
        private var colorJob: Job? = null
        private var baseRequest: SpatialBaseRequest? = null
        private var abandonedRequest: SpatialBaseRequest? = null
        private var spatialBase: RetainedBitmap? = null
        private var coloredBase: RetainedBitmap? = null
        private var coloredBaseSignature: String? = null
        private var rawSpatialBitmap: Bitmap? = null
        private var rawColoredBitmap: Bitmap? = null
        private var base: Bitmap? = null
        private var activeForBase = true
        private val presentation = if (spec.einkMode) EinkPagePresentation() else null
        private val baseTimeout = Runnable { showNative() }
        private val showNativeAction = Runnable { showNative() }
        private var pendingNativeFallback = false
        private var deferredLoaded: (() -> Unit)? = null
        private var sourceSize: PageSize? = null
        private var sourceRegion: Rect? = null
        private var rotation = 0
        private var localCropBorders = spec.cropBorders
        private var appliedOps: EinkOffloadAppliedOps = EinkOffloadAppliedOps.NONE
        private val baseRect = RectF()
        private val origin = PointF()
        private val basePaint = Paint()
        private val cancelBuf: ByteBuffer = PageResampler.createCancelBuffer(0)
        private var spatialEpoch = 0
        private val colorCancelBuf: ByteBuffer = PageResampler.createCancelBuffer(0)
        private var colorEpoch = 0
        private var decoderInstalled = false

        private fun effectiveColorLut(): PrecomputedColorLut? =
            if (appliedOps.skipLocalColorAndAntiMoire) null else colorLut

        private fun effectiveSpatialSpec(): SpatialFilterSpec =
            if (appliedOps.skipLocalColorAndAntiMoire || appliedOps.skipLocalScaleAndDither) {
                SpatialFilterSpec.DISABLED
            } else {
                spatialSpec
            }

        private val image = object : SubsamplingScaleImageView(context) {
            override fun onDraw(canvas: Canvas) {
                val activeLut = effectiveColorLut()
                if (activeLut != null && !decoderInstalled) {
                    if (ColorFilteredRegionDecoder.installOn(this) { effectiveColorLut() }) {
                        decoderInstalled = true
                    }
                }
                val activeSpatial = effectiveSpatialSpec()
                if (presentation?.waiting == true) {
                    if (!activeSpatial.enabled || (isReady && scale > minScale * 1.03f)) {
                        if (isReady) fallbackNativeFromDraw()
                    } else {
                        // SSIV initializes tiles and dispatches onReady from onDraw.
                        // Let it advance without presenting the native pixels while the base is pending.
                        val state = canvas.save()
                        try {
                            canvas.clipRect(0, 0, 0, 0)
                            super.onDraw(canvas)
                        } finally {
                            canvas.restoreToCount(state)
                        }
                        if (isReady && scale > minScale * 1.03f) fallbackNativeFromDraw()
                        return
                    }
                }
                val displayRetained = if (activeLut != null) coloredBase else spatialBase
                if (displayRetained == null || !isReady || scale > minScale * 1.03f) {
                    super.onDraw(canvas)
                    if (displayRetained != null && isReady && scale <= minScale * 1.03f) invalidate()
                    return
                }
                // SSIV advances its gestures/animations in onDraw. Replace its tiles in
                // this layer so transparent pixels are composited against the reader once.
                val drawn = displayRetained.withBitmap { bitmap ->
                    val layer = canvas.saveLayer(0f, 0f, width.toFloat(), height.toFloat(), null)
                    try {
                        super.onDraw(canvas)
                        val activeDisplay = if (effectiveColorLut() != null) coloredBase else spatialBase
                        if (activeDisplay !== displayRetained || scale > minScale * 1.03f) return@withBitmap true
                        sourceToViewCoord(0f, 0f, origin) ?: return@withBitmap true
                        val x = left + translationX + (1f - scaleX) * pivotX
                        val y = top + translationY + (1f - scaleY) * pivotY
                        val drawLeft = ((x + origin.x * scaleX).roundToInt() - x) / scaleX
                        val drawTop = ((y + origin.y * scaleY).roundToInt() - y) / scaleY
                        val size = sourceSize ?: return@withBitmap true
                        val displayWidth = if (stretchSize == null) (size.width * minScale).roundToInt() else width
                        val displayHeight = if (stretchSize == null) (size.height * minScale).roundToInt() else height
                        baseRect.set(drawLeft, drawTop, drawLeft + displayWidth, drawTop + displayHeight)
                        canvas.drawColor(Color.TRANSPARENT, PorterDuff.Mode.CLEAR)
                        canvas.drawBitmap(bitmap, null, baseRect, basePaint)
                        true
                    } finally {
                        canvas.restoreToCount(layer)
                    }
                }
                if (drawn != true) {
                    super.onDraw(canvas)
                }
            }
        }
        private val remaining = RectF()
        private var stream: InputStream? = null
        private var closeableStream: Closeable? = null
        private var openedStream: OpenedPageStream? = null
        private var downX = 0f
        private var downY = 0f
        private var multitouch = false
        private var stretchSize: PageSize? = null

        init {
            addView(image, LayoutParams(-1, -1))
        }

        fun show(
            input: InputStream,
            closeable: Closeable,
            openedStream: OpenedPageStream? = null,
            region: Rect?,
            rotationDegrees: Int,
            cropBorders: Boolean,
            appliedOps: EinkOffloadAppliedOps,
            onSize: (PageSize) -> Unit,
            onLoaded: () -> Unit,
            onError: (Throwable) -> Unit,
        ) {
            stream = input
            closeableStream = closeable
            this.openedStream = openedStream
            sourceRegion = region
            this.appliedOps = appliedOps
            localCropBorders = cropBorders
            decoderInstalled = false
            rotation = when (((rotationDegrees % 360) + 360) % 360) {
                90 -> 90
                270 -> 270
                else -> 0
            }
            val rotated = rotation == 90 || rotation == 270
            // The tile task handles OOM itself, but decoder initialization in SSIV can escape AsyncTask.
            image.setExecutor { task ->
                tileExecutor.execute {
                    try {
                        task.run()
                    } catch (oom: OutOfMemoryError) {
                        post { if (stream === input) onError(oom) }
                    } catch (_: LinkageError) {
                        // Allow host-side viewer tests without the native decoder.
                    } catch (error: RuntimeException) {
                        when (val cause = error.cause) {
                            is OutOfMemoryError -> post { if (stream === input) onError(cause) }
                            is LinkageError -> Unit
                            else -> throw error
                        }
                    }
                }
            }
            image.setMinimumDpi(1)
            image.setMinimumTileDpi(180)
            image.setMaxTileSize(2048)
            image.setHardwareConfig(false)
            image.setCropBorders(cropBorders && region == null)
            image.setPanLimit(SubsamplingScaleImageView.PAN_LIMIT_INSIDE)
            image.setMinimumScaleType(when (spec.scaleType) {
                ScaleType.FIT_SCREEN, ScaleType.STRETCH -> SubsamplingScaleImageView.SCALE_TYPE_CENTER_INSIDE
                ScaleType.FIT_WIDTH -> SubsamplingScaleImageView.SCALE_TYPE_FIT_WIDTH
                ScaleType.FIT_HEIGHT -> SubsamplingScaleImageView.SCALE_TYPE_FIT_HEIGHT
                ScaleType.ORIGINAL_SIZE -> SubsamplingScaleImageView.SCALE_TYPE_ORIGINAL_SIZE
                ScaleType.SMART_FIT -> SubsamplingScaleImageView.SCALE_TYPE_SMART_FIT
            })
            image.imageRotation = when (rotation) {
                90 -> ImageRotation.ROTATION_90
                270 -> ImageRotation.ROTATION_270
                else -> ImageRotation.ROTATION_0
            }
            image.setDoubleTapZoomStyle(SubsamplingScaleImageView.ZOOM_FOCUS_CENTER)
            image.setOnImageEventListener(object : SubsamplingScaleImageView.DefaultOnImageEventListener() {
                override fun onReady() {
                    val size = if (rotated) PageSize(image.sHeight, image.sWidth) else PageSize(image.sWidth, image.sHeight)
                    if (size.width <= 0 || size.height <= 0 || image.width <= 0 || image.height <= 0) return
                    sourceSize = size
                    onSize(size)
                    if (spec.scaleType == ScaleType.STRETCH) {
                        stretchSize = size
                        requestLayout()
                    }
                    val scale = if (spec.landscapeZoom && size.wide && spec.scaleType != ScaleType.STRETCH) {
                        maxOf(image.minScale, image.width.toFloat() / size.width, image.height.toFloat() / size.height)
                    } else {
                        image.minScale
                    }
                    image.maxScale = scale * 5f
                    image.setDoubleTapZoomScale(scale * 2f)
                    image.setScaleAndCenter(scale, zoomCenter(size))
                    post(::scheduleBase)
                }

                override fun onImageLoaded() {
                    val activeSpatial = effectiveSpatialSpec()
                    if (presentation?.waiting == true && activeSpatial.enabled) {
                        deferredLoaded = onLoaded
                    } else {
                        if (!activeSpatial.enabled) presentation?.showNative()
                        onLoaded()
                    }
                }
                override fun onImageLoadError(e: Exception) = onError(e)
                override fun onTileLoadError(e: Exception) = onError(e)
            })
            val source = ImageSource.inputStream(input)
            if (region?.isEmpty == true) throw IOException("Invalid split page dimensions")
            if (region != null) source.region(region)
            image.setImage(source)
        }

        private fun zoomCenter(size: PageSize): PointF = when (spec.zoomStart) {
            ZoomStart.LEFT -> PointF(0f, 0f)
            ZoomStart.RIGHT -> PointF(size.width.toFloat(), 0f)
            ZoomStart.CENTER -> PointF(size.width / 2f, size.height / 2f)
            ZoomStart.AUTOMATIC -> when (mode) {
                ReadingMode.RIGHT_TO_LEFT -> PointF(size.width.toFloat(), 0f)
                ReadingMode.VERTICAL -> PointF(size.width / 2f, 0f)
                else -> PointF(0f, 0f)
            }
        }

        override fun onMeasure(widthMeasureSpec: Int, heightMeasureSpec: Int) {
            super.onMeasure(widthMeasureSpec, heightMeasureSpec)
            val size = stretchSize ?: return
            if (measuredWidth <= 0 || measuredHeight <= 0 || size.width <= 0 || size.height <= 0) return
            val fit = minOf(measuredWidth.toFloat() / size.width, measuredHeight.toFloat() / size.height)
            image.measure(
                MeasureSpec.makeMeasureSpec((size.width * fit).roundToInt().coerceAtLeast(1), MeasureSpec.EXACTLY),
                MeasureSpec.makeMeasureSpec((size.height * fit).roundToInt().coerceAtLeast(1), MeasureSpec.EXACTLY),
            )
        }

        override fun onLayout(changed: Boolean, left: Int, top: Int, right: Int, bottom: Int) {
            val fittedWidth = image.measuredWidth
            val fittedHeight = image.measuredHeight
            if (stretchSize == null || width <= 0 || height <= 0 || fittedWidth <= 0 || fittedHeight <= 0) {
                super.onLayout(changed, left, top, right, bottom)
                scheduleBase()
                return
            }
            val x = (width - fittedWidth) / 2
            val y = (height - fittedHeight) / 2
            image.pivotX = fittedWidth / 2f
            image.pivotY = fittedHeight / 2f
            image.scaleX = width.toFloat() / fittedWidth
            image.scaleY = height.toFloat() / fittedHeight
            image.translationX = (width - fittedWidth) / 2f - x
            image.translationY = (height - fittedHeight) / 2f - y
            image.layout(x, y, x + fittedWidth, y + fittedHeight)
            scheduleBase()
        }

        private fun fallbackNativeFromDraw() {
            presentation?.showNative()
            pendingNativeFallback = true
            post(showNativeAction)
        }

        private fun finishPresentation() {
            removeCallbacks(baseTimeout)
            removeCallbacks(showNativeAction)
            image.invalidate()
            val loaded = deferredLoaded
            deferredLoaded = null
            loaded?.invoke()
        }

        private fun showNative() {
            pendingNativeFallback = false
            if (effectiveSpatialSpec().enabled) {
                (baseRequest ?: currentTarget())?.let { abandonedRequest = it }
            } else {
                abandonedRequest = null
            }
            presentation?.showNative()
            clearBase()
            finishPresentation()
        }

        private fun currentTarget(): SpatialBaseRequest? {
            val activeSpatial = effectiveSpatialSpec()
            if (!activeSpatial.enabled) return null
            val dimensions = sourceSize ?: return null
            if (!image.isReady || image.width == 0 || image.height == 0 || stream == null) return null
            val rawWidth: Int
            val rawHeight: Int
            if (spec.scaleType == ScaleType.STRETCH) {
                rawWidth = width
                rawHeight = height
            } else {
                val scale = image.minScale
                rawWidth = (dimensions.width * scale).roundToInt()
                rawHeight = (dimensions.height * scale).roundToInt()
            }
            if (rawWidth <= 0 || rawHeight <= 0) return null
            val (clampedW, clampedH) = PageResampler.clampTargetSize(rawWidth, rawHeight, maxTargetPixels)
            return SpatialBaseRequest(clampedW, clampedH, activeSpatial)
        }

        private fun syncLegacyBaseField() {
            base = if (effectiveColorLut() != null) rawColoredBitmap else rawSpatialBitmap
        }

        private fun clearColoredBase() {
            colorEpoch++
            PageResampler.cancelEpoch(colorCancelBuf, colorEpoch)
            colorJob?.cancel()
            colorJob = null
            coloredBase?.releaseOwner()
            coloredBase = null
            coloredBaseSignature = null
            rawColoredBitmap = null
            syncLegacyBaseField()
        }

        private fun clearBase() {
            spatialEpoch++
            PageResampler.cancelEpoch(cancelBuf, spatialEpoch)
            baseJob?.cancel()
            baseJob = null
            baseRequest = null
            clearColoredBase()
            spatialBase?.releaseOwner()
            spatialBase = null
            rawSpatialBitmap = null
            base = null
        }

        fun setActiveForBase(active: Boolean) {
            if (activeForBase == active) return
            activeForBase = active
            val activeLut = effectiveColorLut()
            if (active) {
                scheduleBase()
                if (activeLut != null && spatialBase != null && coloredBaseSignature != activeLut.signature) {
                    scheduleColorDerive()
                }
            } else if (presentation == null || !presentation.waiting) {
                clearBase()
                image.invalidate()
            }
        }

        fun refreshColor() {
            val activeLut = effectiveColorLut()
            if (activeLut != null && !decoderInstalled) {
                if (ColorFilteredRegionDecoder.installOn(image) { effectiveColorLut() }) {
                    decoderInstalled = true
                }
            }
            ColorFilteredRegionDecoder.invalidateTiles(image)

            if (activeLut == null) {
                clearColoredBase()
                image.invalidate()
                return
            }
            if (spatialBase != null && (activeForBase || presentation?.waiting == true)) {
                scheduleColorDerive()
            } else {
                clearColoredBase()
                image.invalidate()
            }
        }

        private fun scheduleColorDerive() {
            val activeLut = effectiveColorLut() ?: return
            val sourceSpatial = spatialBase ?: return
            if (coloredBaseSignature == activeLut.signature && coloredBase != null) return
            colorEpoch++
            val myColorEpoch = colorEpoch
            PageResampler.cancelEpoch(colorCancelBuf, myColorEpoch)
            colorJob?.cancel()
            colorJob = scope.launch {
                var derived: Bitmap? = null
                try {
                    withContext(tileDecodes) {
                        derived = sourceSpatial.withBitmap { leased ->
                            activeLut.createColoredCopy(leased, colorCancelBuf, myColorEpoch)
                        }
                    }
                    if (colorEpoch == myColorEpoch &&
                        spatialBase === sourceSpatial &&
                        effectiveColorLut()?.signature == activeLut.signature &&
                        derived != null
                    ) {
                        val nextColored = checkNotNull(derived)
                        coloredBase?.releaseOwner()
                        coloredBase = RetainedBitmap(nextColored)
                        rawColoredBitmap = nextColored
                        coloredBaseSignature = activeLut.signature
                        derived = null
                        syncLegacyBaseField()
                        image.invalidate()
                    }
                } catch (cancel: CancellationException) {
                    throw cancel
                } catch (_: Exception) {
                    // Keep SSIV color-filtered tiles on failure.
                } catch (_: LinkageError) {
                    // Host test fallback.
                } catch (_: OutOfMemoryError) {
                    // Keep existing rendering under memory pressure.
                } finally {
                    derived?.recycle()
                }
            }
        }

        fun scheduleBase(resetFallback: Boolean = false) {
            if (resetFallback) {
                abandonedRequest = null
                pendingNativeFallback = false
            }
            if (!effectiveSpatialSpec().enabled) {
                abandonedRequest = null
                pendingNativeFallback = false
                if (spatialBase != null || baseRequest != null || presentation?.waiting == true || deferredLoaded != null) showNative()
                return
            }
            if (pendingNativeFallback) {
                showNative()
                return
            }
            if (!activeForBase && presentation == null) {
                if (spatialBase != null || baseJob != null || baseRequest != null) {
                    clearBase()
                    image.invalidate()
                }
                return
            }
            val target = currentTarget() ?: return
            if (target == abandonedRequest || baseRequest == target) return
            abandonedRequest = null
            removeCallbacks(showNativeAction)
            val initialFrame = presentation?.waiting == true
            if (!initialFrame && deferredLoaded != null) finishPresentation()
            spatialEpoch++
            val mySpatialEpoch = spatialEpoch
            PageResampler.cancelEpoch(cancelBuf, mySpatialEpoch)
            baseJob?.cancel()
            if (initialFrame && baseRequest == null) postDelayed(baseTimeout, 1_200L)
            baseRequest = target
            if (spatialBase?.let { it.width != target.width || it.height != target.height } == true) {
                clearColoredBase()
                spatialBase?.releaseOwner()
                spatialBase = null
                rawSpatialBitmap = null
                base = null
                image.invalidate()
            }
            val region = sourceRegion
            val angle = rotation
            val cropForBase = localCropBorders && region == null
            val snapshotColorLut = effectiveColorLut()
            colorEpoch++
            val myColorEpoch = colorEpoch
            PageResampler.cancelEpoch(colorCancelBuf, myColorEpoch)
            colorJob?.cancel()
            colorJob = null
            val sourceOpened = openedStream
            baseJob = scope.launch {
                var spatialResult: Bitmap? = null
                var coloredResult: Bitmap? = null
                try {
                    val decodeHandle: Closeable = if (sourceOpened != null) {
                        sourceOpened.duplicate() ?: return@launch
                    } else {
                        store.open(book, page)
                    }
                    decodeHandle.use { handle ->
                        val input = if (handle is OpenedPageStream) handle.stream else handle as InputStream
                        withContext(tileDecodes) {
                            val rendered = when {
                                renderSpatialBase != null -> renderSpatialBase.invoke(
                                    input,
                                    region,
                                    cropForBase,
                                    target.width,
                                    target.height,
                                    target.spatialSpec,
                                    angle,
                                    cancelBuf,
                                    mySpatialEpoch,
                                    maxTargetPixels,
                                    spec.einkMode,
                                )
                                renderBase !== DEFAULT_RENDER_BASE -> renderBase(
                                    input,
                                    region,
                                    cropForBase,
                                    target.width,
                                    target.height,
                                    spatialSpecToLegacyDownsample(target.spatialSpec),
                                    angle,
                                )
                                else -> decodeSpatialBase(
                                    input,
                                    region,
                                    cropForBase,
                                    target.width,
                                    target.height,
                                    target.spatialSpec,
                                    angle,
                                    cancelBuf,
                                    mySpatialEpoch,
                                    maxTargetPixels,
                                    spec.einkMode,
                                )
                            }
                            spatialResult = rendered
                            if (rendered != null && snapshotColorLut != null && !snapshotColorLut.isIdentity) {
                                coloredResult = snapshotColorLut.createColoredCopy(
                                    rendered,
                                    colorCancelBuf,
                                    myColorEpoch,
                                )
                            }
                        }
                    }
                    if (baseRequest === target && spatialResult != null && (!initialFrame || presentation?.acceptResampled() != false)) {
                        val nextSpatial = checkNotNull(spatialResult)
                        clearColoredBase()
                        spatialBase?.releaseOwner()
                        spatialBase = RetainedBitmap(nextSpatial)
                        rawSpatialBitmap = nextSpatial
                        spatialResult = null
                        val currentLut = effectiveColorLut()
                        if (currentLut == null) {
                            syncLegacyBaseField()
                        } else if (coloredResult != null && snapshotColorLut?.signature == currentLut.signature) {
                            val nextColored = checkNotNull(coloredResult)
                            coloredBase = RetainedBitmap(nextColored)
                            rawColoredBitmap = nextColored
                            coloredBaseSignature = currentLut.signature
                            coloredResult = null
                            syncLegacyBaseField()
                        } else {
                            syncLegacyBaseField()
                            scheduleColorDerive()
                        }
                        finishPresentation()
                    }
                } catch (cancel: CancellationException) {
                    throw cancel
                } catch (_: Exception) {
                    // SSIV remains available if a display bitmap cannot be produced.
                } catch (_: LinkageError) {
                    // Also allow host-side viewer tests without the native decoder.
                } catch (_: OutOfMemoryError) {
                    // Keep the existing tiled rendering on memory pressure.
                } finally {
                    coloredResult?.recycle()
                    spatialResult?.recycle()
                    if (baseRequest === target && presentation?.waiting == true) showNative()
                }
            }
        }

        private fun effectivePageSize(): PageSize? {
            sourceSize?.let { return it }
            if (!image.isReady || image.sWidth <= 0 || image.sHeight <= 0) return null
            return if (rotation == 90 || rotation == 270) {
                PageSize(image.sHeight, image.sWidth)
            } else {
                PageSize(image.sWidth, image.sHeight)
            }
        }

        private fun mapOrientedToViewport(rect: ViewerBubbleRect): RectF? {
            if (!image.isReady || image.width <= 0 || image.height <= 0) return null
            val tl = image.sourceToViewCoord(rect.x, rect.y) ?: return null
            val br = image.sourceToViewCoord(rect.x + rect.width, rect.y + rect.height) ?: return null
            val vTl = childToAncestorPoint(image, view, tl.x, tl.y) ?: return null
            val vBr = childToAncestorPoint(image, view, br.x, br.y) ?: return null
            return RectF(
                minOf(vTl.x, vBr.x),
                minOf(vTl.y, vBr.y),
                maxOf(vTl.x, vBr.x),
                maxOf(vTl.y, vBr.y),
            )
        }

        fun hitTestBubblePage(viewportX: Float, viewportY: Float): ViewerBubblePageHit? {
            val size = effectivePageSize() ?: return null
            if (!image.isReady || image.width <= 0 || image.height <= 0 || width <= 0 || height <= 0) return null
            val tilePoint = ancestorToChildPoint(this, view, viewportX, viewportY) ?: return null
            if (tilePoint.x < 0f || tilePoint.x > width || tilePoint.y < 0f || tilePoint.y > height) return null
            val imgPoint = ancestorToChildPoint(image, view, viewportX, viewportY) ?: return null
            val oriented = image.viewToSourceCoord(imgPoint.x, imgPoint.y) ?: return null
            if (oriented.x < 0f || oriented.x > size.width || oriented.y < 0f || oriented.y > size.height) {
                return null
            }
            val viewScale = minOf(abs(image.scaleX), abs(image.scaleY))
            val contentScale = image.scale * viewScale
            val isManuallyZoomed = image.minScale > 0f && image.scale > image.minScale * 1.03f
            return ViewerBubblePageHit(
                page = page,
                half = pageHalf,
                rotation = rotation,
                sourceRegion = sourceRegion?.let(::Rect),
                effectiveSize = size,
                orientedPoint = oriented,
                contentScale = contentScale,
                isManuallyZoomed = isManuallyZoomed,
                spatialBase = spatialBase,
                orientedToViewport = ::mapOrientedToViewport,
            )
        }

        fun hitTestFreeLoupe(viewportX: Float, viewportY: Float, clampToPage: Boolean): ViewerFreeLoupeSample? {
            val size = effectivePageSize() ?: return null
            if (!image.isReady || image.width <= 0 || image.height <= 0 || width <= 0 || height <= 0) return null
            if (!clampToPage) {
                val tilePoint = ancestorToChildPoint(this, view, viewportX, viewportY) ?: return null
                if (tilePoint.x < 0f || tilePoint.x > width || tilePoint.y < 0f || tilePoint.y > height) return null
            }
            val imgPoint = ancestorToChildPoint(image, view, viewportX, viewportY) ?: return null
            val oriented = image.viewToSourceCoord(imgPoint.x, imgPoint.y) ?: return null
            if (!clampToPage && (oriented.x < 0f || oriented.x > size.width || oriented.y < 0f || oriented.y > size.height)) {
                return null
            }
            val clampedX = oriented.x.coerceIn(0f, size.width.toFloat())
            val clampedY = oriented.y.coerceIn(0f, size.height.toFloat())
            val viewScale = minOf(abs(image.scaleX), abs(image.scaleY))
            val contentScale = image.scale * viewScale
            val activeLut = effectiveColorLut()
            val activeDisplay = if (activeLut != null) coloredBase ?: spatialBase else spatialBase
            val activeColored = activeLut != null && coloredBase != null
            return ViewerFreeLoupeSample(
                viewportX = viewportX,
                viewportY = viewportY,
                page = page,
                half = pageHalf,
                rotation = rotation,
                sourceRegion = sourceRegion?.let(::Rect),
                effectiveSize = size,
                normX = (clampedX / size.width.toFloat()).coerceIn(0f, 1f),
                normY = (clampedY / size.height.toFloat()).coerceIn(0f, 1f),
                contentScale = contentScale,
                displayBitmap = activeDisplay,
                displayBitmapIsColored = activeColored,
            )
        }

        fun toVisibleBubblePage(): ViewerBubbleVisiblePage? {
            val size = effectivePageSize() ?: return null
            if (!image.isReady || image.width <= 0 || image.height <= 0) return null
            return ViewerBubbleVisiblePage(
                page = page,
                half = pageHalf,
                rotation = rotation,
                sourceRegion = sourceRegion?.let(::Rect),
                effectiveSize = size,
                spatialBase = spatialBase,
                orientedToViewport = ::mapOrientedToViewport,
            )
        }

        override fun dispatchTouchEvent(event: MotionEvent): Boolean {
            when (event.actionMasked) {
                MotionEvent.ACTION_DOWN -> {
                    downX = event.x
                    downY = event.y
                    multitouch = false
                    parent?.requestDisallowInterceptTouchEvent(true)
                }
                MotionEvent.ACTION_POINTER_DOWN -> {
                    multitouch = true
                    parent?.requestDisallowInterceptTouchEvent(true)
                }
            }
            val handled = super.dispatchTouchEvent(event)
            if (event.actionMasked == MotionEvent.ACTION_MOVE && !multitouch) {
                val vertical = mode == ReadingMode.VERTICAL
                val delta = if (vertical) event.y - downY else event.x - downX
                val other = if (vertical) event.x - downX else event.y - downY
                if (abs(delta) > touchSlop && abs(delta) > abs(other)) {
                    // A left/up drag exposes the physical right/bottom edge in either reading direction.
                    parent?.requestDisallowInterceptTouchEvent(canPan(vertical, delta < 0))
                }
            }
            return handled
        }

        fun panSide(right: Boolean): Boolean {
            if (!canPan(false, right)) return false
            val center = image.center ?: return false
            val distance = image.width / image.scale * if (right) 1 else -1
            val target = PointF(center.x + distance, center.y)
            if (instantTurns) image.setScaleAndCenter(image.scale, target)
            else image.animateCenter(target)?.withDuration(180)?.start()
            return true
        }

        fun canPan(vertical: Boolean, towardRightOrBottom: Boolean): Boolean {
            if (!image.isReady) return false
            image.getPanRemaining(remaining)
            return (if (vertical) {
                if (towardRightOrBottom) remaining.bottom else remaining.top
            } else if (towardRightOrBottom) remaining.right else remaining.left) > 2f
        }

        fun release() {
            removeCallbacks(baseTimeout)
            removeCallbacks(showNativeAction)
            pendingNativeFallback = false
            abandonedRequest = null
            deferredLoaded = null
            decoderInstalled = false
            appliedOps = EinkOffloadAppliedOps.NONE
            localCropBorders = spec.cropBorders
            clearBase()
            sourceSize = null
            sourceRegion = null
            image.setOnImageEventListener(null)
            image.recycle()
            runCatching { closeableStream?.close() ?: stream?.close() }
            closeableStream = null
            openedStream = null
            stream = null
        }
    }

    private companion object {
        val tileDecodes = Dispatchers.IO.limitedParallelism(2)
        val tileExecutor = tileDecodes.asExecutor()
        val DEFAULT_RENDER_BASE: (InputStream, Rect?, Boolean, Int, Int, DownsampleFilter, Int) -> Bitmap? =
            ::decodeResampledBase

        fun computeSplitRegionFromFileStream(
            stream: FileInputStream,
            half: PageHalf,
            cropBorders: Boolean,
        ): Rect {
            val startPos = stream.channel.position()
            val nonClosing = object : FilterInputStream(stream) {
                override fun close() {}
            }
            try {
                if (!cropBorders) {
                    val opts = BitmapFactory.Options().apply { inJustDecodeBounds = true }
                    BitmapFactory.decodeStream(nonClosing, null, opts)
                    if (opts.outWidth > 0 && opts.outHeight > 0) {
                        return half.region(opts.outWidth, opts.outHeight)
                    }
                    stream.channel.position(startPos)
                }
                val decoder = ImageDecoder.newInstance(nonClosing, false) ?: throw IOException("Unsupported image")
                try {
                    return pageImageRegion(decoder, half, cropBorders)
                } finally {
                    decoder.recycle()
                }
            } finally {
                stream.channel.position(startPos)
            }
        }

        fun decodeResampledBase(
            input: InputStream,
            region: Rect?,
            cropBorders: Boolean,
            width: Int,
            height: Int,
            filter: DownsampleFilter,
            angle: Int,
        ): Bitmap? {
            val decoder = ImageDecoder.newInstance(input, cropBorders) ?: return null
            return try {
                val bounds = region ?: Rect(0, 0, decoder.width, decoder.height)
                val sample = PageResampler.decodeSample(bounds.width(), bounds.height())
                val decoded = decoder.decode(bounds, sample) ?: return null
                PageResampler.resizeDecoded(decoded, width, height, filter, angle)
            } finally {
                decoder.recycle()
            }
        }

        fun decodeSpatialBase(
            input: InputStream,
            region: Rect?,
            cropBorders: Boolean,
            width: Int,
            height: Int,
            spatialSpec: SpatialFilterSpec,
            angle: Int,
            cancelBuf: ByteBuffer,
            jobEpoch: Int,
            maxTargetPixels: Long,
            einkMode: Boolean,
        ): Bitmap? {
            val decoder = ImageDecoder.newInstance(input, cropBorders) ?: return null
            return try {
                val bounds = region ?: Rect(0, 0, decoder.width, decoder.height)
                val sample = PageResampler.decodeSample(bounds.width(), bounds.height())
                val decoded = decoder.decode(bounds, sample) ?: return null
                PageResampler.renderSpatialDecoded(
                    decoded = decoded,
                    targetW = width,
                    targetH = height,
                    spatialSpec = spatialSpec,
                    rotation = angle,
                    top = 0.0,
                    bottom = null,
                    cancelBuf = cancelBuf,
                    jobEpoch = jobEpoch,
                    maxTargetPixels = maxTargetPixels,
                    einkMode = einkMode,
                )
            } finally {
                decoder.recycle()
            }
        }
    }
}
