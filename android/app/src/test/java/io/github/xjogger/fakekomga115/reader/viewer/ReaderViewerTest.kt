package io.github.xjogger.fakekomga115.reader.viewer

import android.app.Activity
import android.content.Context
import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.PointF
import android.graphics.Rect
import android.os.Looper
import android.os.SystemClock
import android.view.KeyEvent
import android.view.MotionEvent
import android.view.InputDevice
import android.view.View
import android.view.ViewGroup
import android.widget.Button
import android.widget.FrameLayout
import android.widget.TextView
import androidx.recyclerview.widget.LinearLayoutManager
import androidx.recyclerview.widget.RecyclerView
import androidx.viewpager2.widget.ViewPager2
import com.davemorrissey.labs.subscaleview.ImageSource
import com.davemorrissey.labs.subscaleview.SubsamplingScaleImageView
import io.github.xjogger.fakekomga115.readerHalfNumber
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.data.PageSize
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.data.ReaderPageStore
import io.github.xjogger.fakekomga115.reader.model.ReaderConfigSnapshot
import io.github.xjogger.fakekomga115.reader.model.ReaderAntiMoireFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderMangaFilter
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.model.ResizeInterpolationMode
import io.github.xjogger.fakekomga115.reader.model.ScaleType
import io.github.xjogger.fakekomga115.reader.model.SpatialFilterSpec
import io.github.xjogger.fakekomga115.reader.model.TapAction
import io.github.xjogger.fakekomga115.reader.model.TapInvert
import io.github.xjogger.fakekomga115.reader.model.TapLayout
import io.github.xjogger.fakekomga115.reader.model.ZoomStart
import io.github.xjogger.fakekomga115.reader.ui.EinkWaterRipple
import io.github.xjogger.fakekomga115.reader.ui.SmartOsWaterRipple
import io.github.xjogger.fakekomga115.reader.ui.WaterRippleMode
import java.io.ByteArrayOutputStream
import java.io.IOException
import java.io.InputStream
import java.time.Duration
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import kotlin.math.roundToInt
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.cancel
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], qualifiers = "w393dp-h820dp-mdpi")
class ReaderViewerTest {
    @get:Rule val temporary = TemporaryFolder()

    @Test
    fun webtoonMovesBy85PercentAndClampsAtBothChapterEdges() {
        assertEquals(850, webtoonStepDelta(1000, forward = true))
        assertEquals(-850, webtoonStepDelta(1000, forward = false))
        assertEquals(851, webtoonStepDelta(1001, forward = true))
        assertEquals(37, webtoonStepDelta(1000, forward = true, remainingPixels = 37))
        assertEquals(-42, webtoonStepDelta(1000, forward = false, remainingPixels = 42))
        assertEquals(0, webtoonStepDelta(1000, forward = true, remainingPixels = 0))
        assertEquals(0, webtoonStepDelta(1000, forward = false, remainingPixels = -2))
        assertEquals(0, webtoonStepDelta(0, forward = true))
    }

    @Test
    fun einkWebtoonStepsImmediatelyAndTurnsChapterAfterTheClampedStep() {
        withViewer(ReadingMode.WEBTOON, page = ReaderPage(1, PageSize(100, 3500)), einkMode = true) { viewer, events, _ ->
            val list = (viewer.view as ViewGroup).getChildAt(0) as RecyclerView
            val strip = checkNotNull(row(viewer, 1))
            val start = strip.top
            val step = (list.height * .85f).roundToInt()
            viewer.move(true)
            assertEquals(start - step, strip.top)
            assertEquals(RecyclerView.SCROLL_STATE_IDLE, list.scrollState)
            assertEquals(1, events.turns)
            viewer.move(false)
            assertEquals(start, strip.top)

            showTransition(viewer, forward = true)
            val transition = checkNotNull(row(viewer, 2))
            list.scrollBy(0, transition.bottom - list.height - 40)
            assertEquals(40, transition.bottom - list.height)
            viewer.move(true)
            assertEquals(list.height, transition.bottom)
            assertTrue(events.advances.isEmpty())
            viewer.move(true)
            assertEquals(listOf(true), events.advances)
        }
    }

    @Test
    fun hardwareKeyMappingRespectsReadingDirectionAndVolumePreference() {
        val ltr = ReadingMode.LEFT_TO_RIGHT
        val rtl = ReadingMode.RIGHT_TO_LEFT
        val webtoon = ReadingMode.WEBTOON
        fun direction(key: Int, mode: ReadingMode, eink: Boolean = true, volume: Boolean = false, invert: Boolean = false) =
            readerKeyDirection(key, mode, eink, volume, invert)

        for (mode in listOf(ltr, rtl, webtoon)) {
            for (key in listOf(KeyEvent.KEYCODE_PAGE_DOWN, KeyEvent.KEYCODE_DPAD_DOWN, KeyEvent.KEYCODE_VOLUME_DOWN)) {
                assertEquals(true, direction(key, mode))
            }
            for (key in listOf(KeyEvent.KEYCODE_PAGE_UP, KeyEvent.KEYCODE_DPAD_UP, KeyEvent.KEYCODE_VOLUME_UP)) {
                assertEquals(false, direction(key, mode))
            }
            assertEquals(mode != rtl, direction(KeyEvent.KEYCODE_DPAD_RIGHT, mode, eink = false))
            assertEquals(mode == rtl, direction(KeyEvent.KEYCODE_DPAD_LEFT, mode, eink = false))
        }
        assertNull(direction(KeyEvent.KEYCODE_VOLUME_DOWN, ltr, eink = false))
        assertEquals(false, direction(KeyEvent.KEYCODE_VOLUME_UP, ltr, eink = false, volume = true))
        assertEquals(true, direction(KeyEvent.KEYCODE_VOLUME_UP, rtl, invert = true))
        assertEquals(true, direction(KeyEvent.KEYCODE_PAGE_DOWN, rtl, eink = false))
        assertEquals(false, direction(KeyEvent.KEYCODE_PAGE_UP, rtl, eink = false))
    }

    @Test
    fun hardwarePageKeysTurnPagesLogicallyAcrossLtrRtlAndVertical() {
        val pages = (1..4).map { ReaderPage(it, null) }
        for (mode in listOf(ReadingMode.LEFT_TO_RIGHT, ReadingMode.RIGHT_TO_LEFT, ReadingMode.VERTICAL)) {
            for (pageTransitions in listOf(true, false)) {
                withViewer(mode, pages = pages, pageTransitions = pageTransitions) { viewer, events, _ ->
                    val pager = pager(viewer)
                    val recycler = pager.getChildAt(0) as RecyclerView
                    val lm = recycler.layoutManager as LinearLayoutManager
                    assertEquals("mode=$mode trans=$pageTransitions initial item", 1, pager.currentItem)
                    assertEquals("mode=$mode trans=$pageTransitions initial page", 1, events.selectedPage)

                    val pageDown = checkNotNull(readerKeyDirection(KeyEvent.KEYCODE_PAGE_DOWN, mode, false, false, false))
                    assertEquals("KEYCODE_PAGE_DOWN must be logically forward in $mode", true, pageDown)
                    viewer.move(pageDown)
                    if (pageTransitions) shadowOf(Looper.getMainLooper()).idleFor(Duration.ofSeconds(1))
                    layout(viewer.view)
                    assertEquals("mode=$mode trans=$pageTransitions after PAGE_DOWN currentItem", 2, pager.currentItem)
                    assertEquals("mode=$mode trans=$pageTransitions after PAGE_DOWN selectedPage", 2, events.selectedPage)
                    val visibleAfterDown = lm.findFirstCompletelyVisibleItemPosition()
                    assertEquals("mode=$mode trans=$pageTransitions after PAGE_DOWN visible pos", 2, visibleAfterDown)
                    assertFalse(
                        "mode=$mode trans=$pageTransitions PAGE_DOWN from page 1 must never land on prev-volume transition card",
                        lm.findViewByPosition(pager.currentItem) is ReaderTransitionView,
                    )

                    val pageUp = checkNotNull(readerKeyDirection(KeyEvent.KEYCODE_PAGE_UP, mode, false, false, false))
                    assertEquals("KEYCODE_PAGE_UP must be logically backward in $mode", false, pageUp)
                    viewer.move(pageUp)
                    if (pageTransitions) shadowOf(Looper.getMainLooper()).idleFor(Duration.ofSeconds(1))
                    layout(viewer.view)
                    assertEquals("mode=$mode trans=$pageTransitions after PAGE_UP currentItem", 1, pager.currentItem)
                    assertEquals("mode=$mode trans=$pageTransitions after PAGE_UP selectedPage", 1, events.selectedPage)
                    assertEquals("mode=$mode trans=$pageTransitions after PAGE_UP visible pos", 1, lm.findFirstCompletelyVisibleItemPosition())

                    // Verify DPAD horizontal keys also respect RTL vs LTR without breaking logical order.
                    if (mode == ReadingMode.RIGHT_TO_LEFT || mode == ReadingMode.LEFT_TO_RIGHT) {
                        val nextDpadKey = if (mode == ReadingMode.RIGHT_TO_LEFT) KeyEvent.KEYCODE_DPAD_LEFT else KeyEvent.KEYCODE_DPAD_RIGHT
                        val prevDpadKey = if (mode == ReadingMode.RIGHT_TO_LEFT) KeyEvent.KEYCODE_DPAD_RIGHT else KeyEvent.KEYCODE_DPAD_LEFT
                        val dpadNext = checkNotNull(readerKeyDirection(nextDpadKey, mode, false, false, false))
                        assertEquals("mode=$mode next DPAD key must be forward", true, dpadNext)
                        viewer.move(dpadNext)
                        if (pageTransitions) shadowOf(Looper.getMainLooper()).idleFor(Duration.ofSeconds(1))
                        layout(viewer.view)
                        assertEquals("mode=$mode trans=$pageTransitions after next DPAD currentItem", 2, pager.currentItem)
                        val dpadPrev = checkNotNull(readerKeyDirection(prevDpadKey, mode, false, false, false))
                        assertEquals("mode=$mode prev DPAD key must be backward", false, dpadPrev)
                        viewer.move(dpadPrev)
                        if (pageTransitions) shadowOf(Looper.getMainLooper()).idleFor(Duration.ofSeconds(1))
                        layout(viewer.view)
                        assertEquals("mode=$mode trans=$pageTransitions after prev DPAD currentItem", 1, pager.currentItem)
                    }
                }
            }
        }
    }

    @Test
    fun horizontalSwipesAndDefaultTapsFollowReadingDirection() {
        val pages = (1..2).map { ReaderPage(it, null) }
        for (rtl in listOf(false, true)) {
            val mode = if (rtl) ReadingMode.RIGHT_TO_LEFT else ReadingMode.LEFT_TO_RIGHT
            for (eink in listOf(false, true)) {
                withViewer(mode, einkMode = eink, pages = pages) { viewer, events, _ ->
                    val pager = (viewer.view as ViewGroup).getChildAt(0) as ViewPager2
                    assertEquals(View.LAYOUT_DIRECTION_LTR, viewer.view.layoutDirection)
                    assertEquals(if (rtl) View.LAYOUT_DIRECTION_RTL else View.LAYOUT_DIRECTION_LTR, pager.layoutDirection)
                    swipe(viewer.view, right = rtl, settle = !eink)
                    assertEquals(2, events.selectedPage)
                    assertEquals(ViewPager2.SCROLL_STATE_IDLE, pager.scrollState)
                    swipe(viewer.view, right = !rtl, settle = !eink)
                    assertEquals(1, events.selectedPage)
                    assertEquals(ViewPager2.SCROLL_STATE_IDLE, pager.scrollState)

                    tap(viewer.view, if (rtl) .1f else .9f, .15f)
                    assertEquals(2, events.selectedPage)
                    tap(viewer.view, if (rtl) .9f else .1f, .15f)
                    assertEquals(1, events.selectedPage)
                }
            }
        }
    }

    @Test
    fun standardModeWithoutTransitionsSnapsForHorizontalAndVerticalInput() {
        val pages = (1..3).map { ReaderPage(it, null) }
        for (mode in listOf(ReadingMode.LEFT_TO_RIGHT, ReadingMode.RIGHT_TO_LEFT, ReadingMode.VERTICAL)) {
            withViewer(mode, pages = pages, pageTransitions = false) { viewer, events, _ ->
                val pager = pager(viewer)
                assertFalse(pager.isUserInputEnabled)
                swipe(viewer.view, right = mode == ReadingMode.RIGHT_TO_LEFT, settle = false, vertical = mode == ReadingMode.VERTICAL)
                assertEquals(2, events.selectedPage)
                assertEquals(ViewPager2.SCROLL_STATE_IDLE, pager.scrollState)
                tap(viewer.view, if (mode == ReadingMode.RIGHT_TO_LEFT) .9f else .1f, .15f)
                assertEquals(1, events.selectedPage)
                val forward = readerKeyDirection(KeyEvent.KEYCODE_VOLUME_DOWN, mode, false, true, false)
                viewer.move(checkNotNull(forward))
                assertEquals(2, events.selectedPage)
                assertEquals(ViewPager2.SCROLL_STATE_IDLE, pager.scrollState)
            }
        }
    }

    @Test
    fun allHorizontalTapLayoutsAndVolumeKeysPanImmediatelyBeforeTurningThePage() {
        val pages = (1..2).map { ReaderPage(it, PageSize(1600, 600)) }
        for (eink in listOf(false, true)) {
            withViewer(
                ReadingMode.LEFT_TO_RIGHT, pages = pages, pageTransitions = false, einkMode = eink,
                configure = { it.copy(navigateToPan = true) },
            ) { viewer, events, _ ->
                val image = tiledImage(viewer, 1)
                val bitmap = Bitmap.createBitmap(1600, 600, Bitmap.Config.ARGB_8888)
                val frame = Bitmap.createBitmap(image.width, image.height, Bitmap.Config.ARGB_8888)
                val canvas = Canvas(frame)
                try {
                    image.setImage(ImageSource.cachedBitmap(bitmap))
                    for (layout in listOf(TapLayout.DEFAULT, TapLayout.KINDLISH, TapLayout.L_SHAPED, TapLayout.EDGE)) {
                        events.tapLayout = layout
                        image.setScaleAndCenter(1f, PointF(300f, 300f))
                        image.draw(canvas)
                        tap(viewer.view, .9f, .8f)
                        image.draw(canvas)
                        assertEquals(1, events.selectedPage)
                        assertEquals("$layout in eink=$eink", 300f + image.width, checkNotNull(image.center).x, 1f)
                        assertEquals(ViewPager2.SCROLL_STATE_IDLE, pager(viewer).scrollState)
                    }
                    val forward = checkNotNull(readerKeyDirection(KeyEvent.KEYCODE_VOLUME_DOWN, ReadingMode.LEFT_TO_RIGHT, eink, true, false))
                    viewer.move(forward)
                    image.draw(canvas)
                    assertEquals(300f + 2 * image.width, checkNotNull(image.center).x, 1f)
                    assertEquals(1, events.selectedPage)
                    image.setScaleAndCenter(1f, PointF(1600f, 300f))
                    image.draw(canvas)
                    viewer.move(forward)
                    assertEquals(2, events.selectedPage)
                    assertEquals(ViewPager2.SCROLL_STATE_IDLE, pager(viewer).scrollState)
                } finally {
                    image.recycle()
                    frame.recycle()
                    bitmap.recycle()
                }
            }
        }
    }

    @Test
    fun instantSwipeLeavesPinchAndZoomedDragWithTheImage() {
        val pages = (1..2).map { ReaderPage(it, PageSize(1600, 600)) }
        withViewer(ReadingMode.LEFT_TO_RIGHT, pages = pages, pageTransitions = false) { viewer, events, _ ->
            val image = tiledImage(viewer, 1)
            val bitmap = Bitmap.createBitmap(1600, 600, Bitmap.Config.ARGB_8888)
            val frame = Bitmap.createBitmap(image.width, image.height, Bitmap.Config.ARGB_8888)
            val canvas = Canvas(frame)
            try {
                image.setImage(ImageSource.cachedBitmap(bitmap))
                image.setScaleAndCenter(.6f, PointF(800f, 300f))
                image.draw(canvas)
                val before = image.scale
                pinch(viewer.view)
                image.draw(canvas)
                assertTrue(image.scale > before)
                assertEquals(1, events.selectedPage)
                val center = checkNotNull(image.center).x
                swipe(viewer.view, right = false, distance = .35f, settle = false)
                assertTrue(checkNotNull(image.center).x > center)
                assertEquals(1, events.selectedPage)
                assertEquals(ViewPager2.SCROLL_STATE_IDLE, pager(viewer).scrollState)
            } finally {
                image.recycle()
                frame.recycle()
                bitmap.recycle()
            }
        }
    }

    @Test
    fun rippleIsSentBeforeValidTurnsAndFullRefreshTakesItsPlaceAtTheInterval() {
        val effects = mutableListOf<String>()
        lateinit var pager: ViewPager2
        val ripple = SmartOsWaterRipple { effects += "$it at ${pager.currentItem}" }
        val pages = listOf(ReaderPage(1, PageSize(1200, 900)), ReaderPage(2, PageSize(600, 900)))
        withViewer(
            ReadingMode.LEFT_TO_RIGHT, pages = pages, pageTransitions = true, ripple = ripple,
            configure = { it.copy(waterRippleMode = WaterRippleMode.STANDARD, dualPageSplit = true) },
        ) { viewer, events, _ ->
            pager = pager(viewer)
            events.refreshEvery = 2
            events.onRefresh = { effects += "refresh at ${pager.currentItem}" }
            assertTrue(effects.isEmpty())
            assertFalse(pager.isUserInputEnabled)

            swipe(viewer.view, right = false, settle = false)
            assertEquals(ReaderPosition(1, PageHalf.RIGHT), viewer.position)
            assertEquals(
                listOf("next-effect-type 65 at 1", "${SmartOsWaterRipple.FORCE_POST_MODE_COMMAND} at 1"),
                effects,
            )
            viewer.move(true)
            assertEquals(ReaderPosition(2), viewer.position)
            assertEquals(
                listOf(
                    "next-effect-type 65 at 1",
                    "${SmartOsWaterRipple.FORCE_POST_MODE_COMMAND} at 1",
                    "refresh at 3",
                ),
                effects,
            )
            viewer.move(true)
            viewer.move(false)
            viewer.seek(1)
            assertEquals(2, events.validTurns)
            assertEquals(3, effects.size)
            assertEquals(ViewPager2.SCROLL_STATE_IDLE, pager.scrollState)
        }
    }

    @Test
    fun neighborSplitKeepsTheCurrentHolderAndZoomCenter() {
        val gate = CompletableDeferred<Unit>()
        val wide = png(1200, 600)
        val pages = listOf(ReaderPage(1, PageSize(400, 800)), ReaderPage(2, null), ReaderPage(3, PageSize(400, 800)))
        withViewer(
            ReadingMode.LEFT_TO_RIGHT, pages = pages,
            configure = { it.copy(dualPageSplit = true) },
            fetchImage = { number ->
                if (number != 2) awaitCancellation()
                gate.await()
                wide
            },
        ) { viewer, _, _ ->
            val pager = pager(viewer)
            val holder = row(viewer, 1)
            val image = tiledImage(viewer, 1)
            val bitmap = Bitmap.createBitmap(400, 800, Bitmap.Config.ARGB_8888)
            val frame = Bitmap.createBitmap(image.width, image.height, Bitmap.Config.ARGB_8888)
            try {
                image.setImage(ImageSource.cachedBitmap(bitmap))
                image.setScaleAndCenter(2f, PointF(180f, 425f))
                image.draw(Canvas(frame))
                val center = checkNotNull(image.center)
                val scale = image.scale
                gate.complete(Unit)
                eventually {
                    layout(viewer.view)
                    pager.adapter?.itemCount == 6
                }
                assertSame(holder, row(viewer, 1))
                assertSame(image, tiledImage(viewer, 1))
                assertEquals(scale, image.scale)
                assertEquals(center, image.center)
                assertEquals(1, pager.currentItem)
            } finally {
                image.recycle()
                frame.recycle()
                bitmap.recycle()
            }
        }
    }

    @Test
    fun rebuiltPagerRestoresTheExactHalfAndBackwardTurnStartsOnTheSecondHalf() {
        val pages = listOf(ReaderPage(1, PageSize(1200, 900)), ReaderPage(2, PageSize(600, 900)), ReaderPage(3, null))
        for (mode in listOf(ReadingMode.LEFT_TO_RIGHT, ReadingMode.RIGHT_TO_LEFT)) {
            val configure: (ViewerSpec) -> ViewerSpec = { it.copy(dualPageSplit = true) }
            val first = if (mode == ReadingMode.RIGHT_TO_LEFT) PageHalf.RIGHT else PageHalf.LEFT
            val second = if (first == PageHalf.LEFT) PageHalf.RIGHT else PageHalf.LEFT
            lateinit var saved: ReaderPosition
            withViewer(mode, pages = pages, pageTransitions = false, configure = configure) { viewer, _, _ ->
                assertEquals(ReaderPosition(1, first), viewer.position)
                viewer.move(true)
                assertEquals(ReaderPosition(1, second), viewer.position)
                viewer.move(true)
                assertEquals(ReaderPosition(2), viewer.position)
                viewer.move(false)
                saved = checkNotNull(viewer.position)
                assertEquals(ReaderPosition(1, second), saved)
            }
            withViewer(mode, pages = pages, start = saved, configure = configure) { viewer, _, _ ->
                assertEquals(saved, viewer.position)
                assertEquals(2, pager(viewer).currentItem)
            }
        }
    }

    @Test
    fun restoredHalfWaitsForDimensionsWithoutEmittingAPageTurnEffect() {
        val gate = CompletableDeferred<Unit>()
        val wide = png(1200, 600)
        val pages = listOf(ReaderPage(1, null), ReaderPage(2, PageSize(400, 800)))
        val effects = mutableListOf<String>()
        val saved = ReaderPosition(1, PageHalf.RIGHT)
        withViewer(
            ReadingMode.LEFT_TO_RIGHT, pages = pages, start = saved, ripple = SmartOsWaterRipple { effects += it },
            configure = { it.copy(dualPageSplit = true, waterRippleMode = WaterRippleMode.FAST) },
            fetchImage = { number ->
                if (number != 1) awaitCancellation()
                gate.await()
                wide
            },
        ) { viewer, events, _ ->
            val pager = pager(viewer)
            assertEquals(saved, viewer.position)
            assertEquals(1, pager.currentItem)
            gate.complete(Unit)
            eventually {
                layout(viewer.view)
                pager.currentItem == 2
            }
            assertEquals(saved, viewer.position)
            assertEquals(0, events.validTurns)
            assertTrue(effects.isEmpty())
        }
    }

    @Test
    fun doublePagesRepageKeepsFocusOnSpreadStart() {
        val gate = CompletableDeferred<Unit>()
        val regular = png(400, 800)
        val wide = png(1200, 600)
        val pages = listOf(ReaderPage(1, PageSize(400, 800)), ReaderPage(2, null), ReaderPage(3, PageSize(400, 800)))
        withViewer(
            ReadingMode.LEFT_TO_RIGHT, pages = pages,
            configure = { it.copy(doublePages = true) },
            fetchImage = { number ->
                when (number) {
                    1 -> regular
                    2 -> {
                        gate.await()
                        wide
                    }
                    else -> awaitCancellation()
                }
            },
        ) { viewer, _, _ ->
            val pager = pager(viewer)
            assertEquals(1, pager.currentItem)
            assertEquals(ReaderPosition(1), viewer.position)
            gate.complete(Unit)
            eventually {
                layout(viewer.view)
                pager.adapter?.itemCount == 5
            }
            assertEquals(ReaderPosition(1), viewer.position)
            assertEquals(1, pager.currentItem)
        }
    }

    @Test
    fun einkLiveFilterSwitchingAppliesAndClearsResampledBaseWithoutStallingDeferredLoad() {
        val pageBytes = png(800, 1200)
        val rendered = mutableListOf<DownsampleFilter>()
        val renderBase: (InputStream, Rect?, Boolean, Int, Int, DownsampleFilter, Int) -> Bitmap? =
            { _, _, _, width, height, filter, _ ->
                synchronized(rendered) { rendered += filter }
                Bitmap.createBitmap(width.coerceAtLeast(1), height.coerceAtLeast(1), Bitmap.Config.ARGB_8888)
            }
        fun tiledPage(viewer: ReaderViewer): ViewGroup {
            val holder = checkNotNull(row(viewer, 1)) as ViewGroup
            val spread = holder.getChildAt(0) as ViewGroup
            return spread.getChildAt(0) as ViewGroup
        }
        fun field(target: Any, name: String): Any? =
            target.javaClass.getDeclaredField(name).apply { isAccessible = true }.get(target)
        fun setReadyImage(image: SubsamplingScaleImageView, bitmap: Bitmap) {
            val frame = Bitmap.createBitmap(image.width.coerceAtLeast(1), image.height.coerceAtLeast(1), Bitmap.Config.ARGB_8888)
            try {
                image.setImage(ImageSource.cachedBitmap(bitmap))
                image.draw(Canvas(frame))
            } finally {
                frame.recycle()
            }
        }

        // Case 1: Start in e-ink mode with OFF -> live switch to MITCHELL -> back to OFF -> to AREA.
        withViewer(
            ReadingMode.LEFT_TO_RIGHT, einkMode = true, pages = listOf(ReaderPage(1, PageSize(800, 1200))),
            configure = { it.copy(downsampleFilter = DownsampleFilter.OFF) },
            fetchImage = { pageBytes },
            renderBase = renderBase,
        ) { viewer, events, _ ->
            eventually {
                val p1 = (row(viewer, 1) as? ViewGroup)?.getChildAt(0) as? ViewGroup
                p1 != null && p1.childCount > 0 && field(p1.getChildAt(0), "stream") != null
            }
            val tile = tiledPage(viewer)
            val image = tile.getChildAt(0) as SubsamplingScaleImageView
            val loading = (checkNotNull(row(viewer, 1)) as ViewGroup).getChildAt(1)
            val bitmap = Bitmap.createBitmap(800, 1200, Bitmap.Config.ARGB_8888)
            try {
                setReadyImage(image, bitmap)
                shadowOf(Looper.getMainLooper()).idle()
                assertEquals(View.GONE, loading.visibility)
                assertEquals(listOf(1), events.viewedPages)
                assertNull(field(tile, "base"))

                viewer.updateDownsampleFilter(DownsampleFilter.MITCHELL)
                eventually { field(tile, "base") != null }
                assertEquals(listOf(DownsampleFilter.MITCHELL), synchronized(rendered) { rendered.toList() })

                viewer.updateDownsampleFilter(DownsampleFilter.OFF)
                shadowOf(Looper.getMainLooper()).idle()
                assertNull(field(tile, "base"))
                assertNull(field(tile, "baseRequest"))

                viewer.updateDownsampleFilter(DownsampleFilter.AREA)
                eventually { field(tile, "base") != null }
                assertEquals(listOf(DownsampleFilter.MITCHELL, DownsampleFilter.AREA), synchronized(rendered) { rendered.toList() })
            } finally {
                image.recycle()
                bitmap.recycle()
            }
        }

        // Case 2: Start in e-ink mode with MITCHELL, switch to OFF after onImageLoaded deferred callback
        // before baseRequest has been issued; loading must complete rather than stall.
        withViewer(
            ReadingMode.LEFT_TO_RIGHT, einkMode = true, pages = listOf(ReaderPage(1, PageSize(800, 1200))),
            configure = { it.copy(downsampleFilter = DownsampleFilter.MITCHELL) },
            fetchImage = { pageBytes },
            renderBase = renderBase,
        ) { viewer, events, _ ->
            eventually {
                val p1 = (row(viewer, 1) as? ViewGroup)?.getChildAt(0) as? ViewGroup
                p1 != null && p1.childCount == 1 && field(p1.getChildAt(0), "stream") != null
            }
            val tile = tiledPage(viewer)
            val image = tile.getChildAt(0) as SubsamplingScaleImageView
            val loading = (checkNotNull(row(viewer, 1)) as ViewGroup).getChildAt(1)
            val bitmap = Bitmap.createBitmap(800, 1200, Bitmap.Config.ARGB_8888)
            try {
                setReadyImage(image, bitmap)
                assertNull(field(tile, "baseRequest"))
                assertNotNull(field(tile, "deferredLoaded"))
                assertEquals(View.VISIBLE, loading.visibility)

                viewer.updateDownsampleFilter(DownsampleFilter.OFF)
                assertEquals(View.GONE, loading.visibility)
                assertNull(field(tile, "deferredLoaded"))
                shadowOf(Looper.getMainLooper()).idle()
                assertEquals(listOf(1), events.viewedPages)
            } finally {
                image.recycle()
                bitmap.recycle()
            }
        }

        // Case 3: Zoom fallback during onDraw must not synchronously finishPresentation;
        // posted showNative clears deferredLoaded, discards late first-frame resample,
        // and a subsequent filter change still succeeds.
        val startedLatch = CountDownLatch(1)
        val releaseLatch = CountDownLatch(1)
        val gateCalls = AtomicInteger(0)
        withViewer(
            ReadingMode.LEFT_TO_RIGHT, einkMode = true, pages = listOf(ReaderPage(1, PageSize(800, 1200))),
            configure = { it.copy(downsampleFilter = DownsampleFilter.MITCHELL) },
            fetchImage = { pageBytes },
            renderBase = { _, _, _, width, height, _, _ ->
                if (gateCalls.incrementAndGet() == 1) {
                    startedLatch.countDown()
                    releaseLatch.await(5, TimeUnit.SECONDS)
                }
                Bitmap.createBitmap(width.coerceAtLeast(1), height.coerceAtLeast(1), Bitmap.Config.ARGB_8888)
            },
        ) { viewer, _, _ ->
            eventually {
                val p1 = (row(viewer, 1) as? ViewGroup)?.getChildAt(0) as? ViewGroup
                p1 != null && p1.childCount == 1 && field(p1.getChildAt(0), "stream") != null
            }
            val tile = tiledPage(viewer)
            val image = tile.getChildAt(0) as SubsamplingScaleImageView
            val loading = (checkNotNull(row(viewer, 1)) as ViewGroup).getChildAt(1)
            val bitmap = Bitmap.createBitmap(800, 1200, Bitmap.Config.ARGB_8888)
            val frame = Bitmap.createBitmap(image.width.coerceAtLeast(1), image.height.coerceAtLeast(1), Bitmap.Config.ARGB_8888)
            try {
                setReadyImage(image, bitmap)
                eventually { startedLatch.count == 0L }
                assertEquals(View.VISIBLE, loading.visibility)
                assertNotNull(field(tile, "deferredLoaded"))

                image.setScaleAndCenter(image.minScale * 2f, PointF(400f, 600f))
                image.draw(Canvas(frame))
                val presentation = checkNotNull(field(tile, "presentation")) as EinkPagePresentation
                assertFalse(presentation.waiting)
                // Must still be deferred until after onDraw finishes.
                assertEquals(View.VISIBLE, loading.visibility)
                assertNotNull(field(tile, "deferredLoaded"))

                shadowOf(Looper.getMainLooper()).idle()
                assertEquals(View.GONE, loading.visibility)
                assertNull(field(tile, "deferredLoaded"))

                releaseLatch.countDown()
                shadowOf(Looper.getMainLooper()).idle()
                assertNull(field(tile, "base"))

                viewer.updateDownsampleFilter(DownsampleFilter.LANCZOS3)
                eventually { field(tile, "base") != null }
                assertEquals(2, gateCalls.get())
            } finally {
                releaseLatch.countDown()
                image.recycle()
                frame.recycle()
                bitmap.recycle()
            }
        }
    }

    @Test
    fun rebuiltWebtoonRestoresTheExactSplitHalf() {
        val pages = listOf(ReaderPage(1, PageSize(1200, 900)), ReaderPage(2, PageSize(600, 900)))
        for (invert in listOf(false, true)) {
            val configure: (ViewerSpec) -> ViewerSpec = { it.copy(dualPageSplit = true, dualPageInvert = invert) }
            val first = if (invert) PageHalf.RIGHT else PageHalf.LEFT
            val second = if (invert) PageHalf.LEFT else PageHalf.RIGHT
            lateinit var saved: ReaderPosition
            withViewer(ReadingMode.WEBTOON, pages = pages, configure = configure) { viewer, _, _ ->
                assertEquals(ReaderPosition(1, first), viewer.position)
                val list = (viewer.view as ViewGroup).getChildAt(0) as RecyclerView
                (list.layoutManager as LinearLayoutManager).scrollToPositionWithOffset(2, 0)
                layout(viewer.view)
                saved = checkNotNull(viewer.position)
                assertEquals(ReaderPosition(1, second), saved)
            }
            withViewer(ReadingMode.WEBTOON, pages = pages, start = saved, configure = configure) { viewer, _, _ ->
                assertEquals(saved, viewer.position)
                val list = (viewer.view as ViewGroup).getChildAt(0) as RecyclerView
                val manager = list.layoutManager as LinearLayoutManager
                assertEquals(2, manager.findFirstVisibleItemPosition())
            }
        }
    }

    @Test
    fun readerHalfNumberRequiresDualPageSplit() {
        val base = ViewerSpec(
            ReadingMode.LEFT_TO_RIGHT, ScaleType.FIT_SCREEN, ZoomStart.AUTOMATIC, false, false, false,
            dualPageSplit = false, dualPageInvert = false, dualPageRotateToFit = false, dualPageRotateToFitInvert = false,
            doublePages = false, shiftDoublePages = false, webtoonSidePadding = 0, webtoonDoubleTapZoom = false,
            webtoonDisableZoomOut = false, pageTransitions = true, alwaysShowChapterTransition = true, autoBackground = false,
        )
        assertNull(readerHalfNumber(null, PageHalf.LEFT))
        assertNull(readerHalfNumber(base, PageHalf.LEFT))
        assertNull(readerHalfNumber(base.copy(dualPageSplit = true), PageHalf.FULL))
        assertEquals(1, readerHalfNumber(base.copy(dualPageSplit = true), PageHalf.LEFT))
        assertEquals(2, readerHalfNumber(base.copy(dualPageSplit = true), PageHalf.RIGHT))
        assertEquals(1, readerHalfNumber(base.copy(effectiveMode = ReadingMode.RIGHT_TO_LEFT, dualPageSplit = true), PageHalf.RIGHT))
        assertEquals(2, readerHalfNumber(base.copy(effectiveMode = ReadingMode.RIGHT_TO_LEFT, dualPageSplit = true), PageHalf.LEFT))
        assertEquals(1, readerHalfNumber(base.copy(effectiveMode = ReadingMode.WEBTOON, dualPageSplit = true), PageHalf.LEFT))
        assertNull(readerHalfNumber(base.copy(effectiveMode = ReadingMode.WEBTOON, dualPageSplit = false), PageHalf.RIGHT))
    }

    @Test
    fun zoomedWidePagePansAndHandsOffTheSameSwipeAtEitherPhysicalEdge() {
        for (rtl in listOf(false, true)) {
            val mode = if (rtl) ReadingMode.RIGHT_TO_LEFT else ReadingMode.LEFT_TO_RIGHT
            withViewer(mode, pages = (1..3).map { ReaderPage(it, PageSize(1600, 600)) }) { viewer, events, _ ->
                for (forward in listOf(true, false)) {
                    viewer.seek(2)
                    layout(viewer.view)
                    val holder = checkNotNull(row(viewer, 2)) as ViewGroup
                    val spread = holder.getChildAt(0) as ViewGroup
                    val tile = spread.getChildAt(0) as ViewGroup
                    val image = tile.getChildAt(0) as SubsamplingScaleImageView
                    val bitmap = Bitmap.createBitmap(1600, 600, Bitmap.Config.ARGB_8888)
                    val frame = Bitmap.createBitmap(image.width, image.height, Bitmap.Config.ARGB_8888)
                    val canvas = Canvas(frame)
                    val right = forward == rtl
                    try {
                        image.setImage(ImageSource.cachedBitmap(bitmap))
                        image.setScaleAndCenter(1f, PointF(800f, 300f))
                        image.draw(canvas)
                        assertTrue(image.isReady)
                        assertTrue(image.scale > image.minScale)
                        val centerBefore = checkNotNull(image.center).x
                        swipe(viewer.view, right, distance = .35f)
                        val centerAfter = checkNotNull(image.center).x
                        assertTrue(if (right) centerAfter < centerBefore else centerAfter > centerBefore)
                        assertEquals(2, events.selectedPage)

                        val nearLeft = image.width / 2f + 48f
                        image.setScaleAndCenter(1f, PointF(if (right) nearLeft else bitmap.width - nearLeft, 300f))
                        image.draw(canvas)
                        swipe(viewer.view, right)
                        assertEquals(if (forward) 3 else 1, events.selectedPage)
                    } finally {
                        image.recycle()
                        frame.recycle()
                        bitmap.recycle()
                    }
                }
            }
        }
    }

    @Test
    fun horizontalSwipesEnterBothChapterTransitionsBeforeChangingChapter() {
        for (rtl in listOf(false, true)) {
            val mode = if (rtl) ReadingMode.RIGHT_TO_LEFT else ReadingMode.LEFT_TO_RIGHT
            for (eink in listOf(false, true)) {
                withViewer(mode, einkMode = eink) { viewer, events, _ ->
                    val pager = (viewer.view as ViewGroup).getChildAt(0) as ViewPager2
                    for (forward in listOf(true, false)) {
                        val right = forward == rtl
                        val position = if (forward) 2 else 0
                        swipe(viewer.view, right, settle = !eink)
                        assertEquals(position, pager.currentItem)
                        assertEquals(ViewPager2.SCROLL_STATE_IDLE, pager.scrollState)
                        assertTrue(row(viewer, position) is ReaderTransitionView)
                        assertTrue(events.advances.isEmpty())

                        swipe(viewer.view, right, settle = !eink)
                        assertEquals(listOf(forward), events.advances)
                        events.advances.clear()
                        swipe(viewer.view, !right, settle = !eink)
                        assertEquals(1, events.selectedPage)
                        assertEquals(ViewPager2.SCROLL_STATE_IDLE, pager.scrollState)
                    }
                    assertEquals(0, events.validTurns)
                }
            }
        }
    }

    @Test
    fun detectsWebtoonAfterTwoRegularCoversUsingOnlyBackgroundFetches() = runBlocking {
        val book = ReaderBook("book", "series", "Volume", "1", 1)
        val regular = png(100, 150)
        val tall = png(100, 300)
        val fetched = mutableListOf<Pair<Int, Boolean>>()
        val store = ReaderPageStore(temporary.root, { true }) { key, background, transfer ->
            val page = key.number
            fetched += page to background
            val bytes = if (page < 3) regular else tall
            transfer(bytes.inputStream(), bytes.size.toLong())
        }
        try {
            assertTrue(store.detectWebtoon(book, (1..7).map { ReaderPage(it, null) }))
            assertEquals((1..4).map { it to true }, fetched)
        } finally {
            store.close()
        }
    }

    private fun png(width: Int, height: Int): ByteArray {
        val bitmap = Bitmap.createBitmap(width, height, Bitmap.Config.ARGB_8888)
        return try {
            val output = ByteArrayOutputStream()
            check(bitmap.compress(Bitmap.CompressFormat.PNG, 100, output))
            output.toByteArray()
        } finally {
            bitmap.recycle()
        }
    }

    @Test
    fun pagerAndWebtoonTransitionTapsNavigateAndButtonDoesNotToggleControls() {
        assertTrue(ReaderConfigSnapshot().alwaysShowChapterTransition)
        for (mode in listOf(ReadingMode.LEFT_TO_RIGHT, ReadingMode.RIGHT_TO_LEFT, ReadingMode.VERTICAL, ReadingMode.WEBTOON)) {
            withViewer(mode) { viewer, events, _ ->
                for (forward in listOf(true, false)) {
                    showTransition(viewer, forward)
                    val outward = if (forward == (mode != ReadingMode.RIGHT_TO_LEFT)) .9f else .1f
                    tap(viewer.view, outward, .25f)
                    assertEquals(listOf(forward), events.advances)
                    events.advances.clear()

                    tap(viewer.view, .5f, .25f)
                    assertEquals(1, events.menuTaps)
                    events.menuTaps = 0

                    val transition = checkNotNull(row(viewer, if (forward) 2 else 0)) as ReaderTransitionView
                    val action = (0 until transition.childCount).map(transition::getChildAt).filterIsInstance<Button>().single()
                    assertEquals(if (forward) "阅读下一卷" else "阅读上一卷", action.text.toString())
                    val button = IntArray(2).also(action::getLocationInWindow)
                    val viewport = IntArray(2).also(viewer.view::getLocationInWindow)
                    tap(viewer.view,
                        (button[0] - viewport[0] + action.width / 2f) / viewer.view.width,
                        (button[1] - viewport[1] + action.height / 2f) / viewer.view.height)
                    assertEquals(listOf(forward), events.advances)
                    assertEquals(0, events.menuTaps)
                    events.advances.clear()

                    tap(viewer.view, 1f - outward, .25f)
                    assertTrue(events.advances.isEmpty())
                    assertEquals(1, events.selectedPage)
                }
            }
        }
    }

    @Test
    fun upwardSwipeCanAdvanceFromAPartiallyVisibleWebtoonTransition() {
        withViewer(ReadingMode.WEBTOON) { viewer, events, _ ->
            val list = (viewer.view as ViewGroup).getChildAt(0) as RecyclerView
            val manager = list.layoutManager as LinearLayoutManager
            manager.scrollToPositionWithOffset(2, 260)
            layout(viewer.view)
            assertTrue(list.canScrollVertically(1))
            assertTrue(checkNotNull(row(viewer, 2)).top > 180)

            val time = SystemClock.uptimeMillis()
            val x = viewer.view.width * .9f
            for ((index, event) in listOf(
                MotionEvent.ACTION_DOWN to 570f,
                MotionEvent.ACTION_MOVE to 510f,
                MotionEvent.ACTION_MOVE to 350f,
                MotionEvent.ACTION_MOVE to 270f,
                MotionEvent.ACTION_UP to 260f,
            ).withIndex()) {
                MotionEvent.obtain(time, time + index * 16, event.first, x, event.second, 0).also {
                    viewer.view.dispatchTouchEvent(it)
                    it.recycle()
                }
            }
            assertEquals(listOf(true), events.advances)
        }
    }

    @Test
    fun unchangedPagerRepageRestartsAReleasedAttachedHolder() {
        val downloads = AtomicInteger()
        withViewer(ReadingMode.LEFT_TO_RIGHT, fetch = { downloads.incrementAndGet(); awaitCancellation() }) { viewer, _, _ ->
            eventually { downloads.get() == 1 }
            val pager = (viewer.view as ViewGroup).getChildAt(0) as ViewPager2
            val list = pager.getChildAt(0) as RecyclerView
            val holder = checkNotNull(list.findViewHolderForAdapterPosition(1))
            holder.javaClass.getDeclaredMethod("release").invoke(holder)
            PagerViewer::class.java.getDeclaredMethod("requestRepage").apply { isAccessible = true }.invoke(viewer)
            eventually { downloads.get() == 2 }
            val overlay = (holder.itemView as ViewGroup).getChildAt(1)
            assertTrue(overlay is PageLoadingView && overlay.visibility == View.VISIBLE)
        }
    }

    @Test
    fun stretchLayoutLeavesFiniteTransformsWhenMeasurementsAreZero() {
        withViewer(ReadingMode.LEFT_TO_RIGHT, scale = ScaleType.STRETCH) { viewer, _, context ->
            val type = PagerViewer::class.java.declaredClasses.single { it.simpleName == "TiledPage" }
            val page = type.getDeclaredConstructor(PagerViewer::class.java, Context::class.java, ReaderPage::class.java)
                .apply { isAccessible = true }.newInstance(viewer, context, ReaderPage(1, null)) as ViewGroup
            type.getDeclaredField("stretchSize").apply { isAccessible = true }.set(page, PageSize(100, 200))
            page.measure(exact(0), exact(0))
            page.layout(0, 0, 100, 100)
            val image = page.getChildAt(0)
            assertTrue(image.scaleX.isFinite())
            assertTrue(image.scaleY.isFinite())
        }
    }

    @Test
    fun webtoonOverlaysFollowTheVisiblePortionOfATallPage() {
        val fail = CompletableDeferred<Unit>()
        withViewer(ReadingMode.WEBTOON, page = ReaderPage(1, PageSize(100, 3500)), fetch = {
            fail.await()
            throw IOException("fixture download failed")
        }) { viewer, _, _ ->
            val list = (viewer.view as ViewGroup).getChildAt(0) as RecyclerView
            (list.layoutManager as LinearLayoutManager).scrollToPositionWithOffset(1, -4_000)
            layout(viewer.view)
            val strip = checkNotNull(row(viewer, 1)) as ViewGroup
            assertTrue(strip.height > 10_000)

            fun assertFloating(overlay: View) {
                val visible = Rect()
                assertTrue(strip.getLocalVisibleRect(visible))
                assertTrue(visible.top >= 4_000)
                assertEquals(View.VISIBLE, overlay.visibility)
                assertEquals(visible.exactCenterY(), overlay.y + overlay.height / 2f, 1f)
            }
            assertFloating(strip.getChildAt(1))
            fail.complete(Unit)
            val error = strip.getChildAt(2) as TextView
            eventually { error.visibility == View.VISIBLE }
            assertFloating(error)
            assertEquals(View.INVISIBLE, strip.getChildAt(1).visibility)
        }
    }

    @Test
    fun webtoonWaitsForLayoutAndEveryVisibleStripAfterScrollingAndZoom() {
        val activity = Robolectric.buildActivity(Activity::class.java).setup()
        try {
            val image = StripImageView(activity.get())
            image.measure(exact(200), exact(0))
            image.layout(0, 0, 200, image.measuredHeight)
            image.setSize(PageSize(800, 7000))
            image.showRegion(Rect(0, 0, 200, 750))
            assertNull(image.plan())

            fun reflow(width: Int, top: Int) {
                image.measure(exact(width), exact(0))
                image.layout(0, 0, width, image.measuredHeight)
                image.showRegion(Rect(0, top, width, top + 750))
            }
            fun add(plan: StripImageView.Plan, index: Int) {
                image.put(index, plan, StripTile(Bitmap.createBitmap(1, 1, Bitmap.Config.ARGB_8888)))
            }

            reflow(200, 0)
            val initial = checkNotNull(image.plan())
            assertTrue(initial.indices.count() > 1)
            add(initial, initial.indices.first)
            assertFalse(image.visibleTilesReady())
            initial.indices.drop(1).forEach { add(initial, it) }
            assertTrue(image.visibleTilesReady())

            reflow(200, 850)
            assertFalse(image.visibleTilesReady())
            val scrolled = checkNotNull(image.plan())
            scrolled.indices.forEach { add(scrolled, it) }
            assertTrue(image.visibleTilesReady())

            reflow(350, 850)
            assertNotNull(image.plan())
            assertFalse(image.visibleTilesReady())
            image.clear()
        } finally {
            activity.destroy()
        }
    }

    @Test
    fun pagerAdjacentPreloadedPagesTracksNextSpreadAcrossModes() {
        val singlePages = (1..4).map { ReaderPage(it, PageSize(400, 800)) }
        withViewer(ReadingMode.LEFT_TO_RIGHT, pages = singlePages, pageTransitions = false) { viewer, _, _ ->
            assertEquals(setOf(2), viewer.adjacentPreloadedPages)
            viewer.move(true)
            assertEquals(setOf(3), viewer.adjacentPreloadedPages)
            viewer.seek(4)
            assertEquals(emptySet<Int>(), viewer.adjacentPreloadedPages)
        }

        val doublePages = (1..6).map { ReaderPage(it, PageSize(400, 800)) }
        withViewer(
            ReadingMode.LEFT_TO_RIGHT,
            pages = doublePages,
            pageTransitions = false,
            configure = { it.copy(doublePages = true) },
        ) { viewer, _, _ ->
            assertEquals(setOf(3, 4), viewer.adjacentPreloadedPages)
            viewer.move(true)
            assertEquals(setOf(5, 6), viewer.adjacentPreloadedPages)
        }

        val splitPages = listOf(ReaderPage(1, PageSize(1200, 800)), ReaderPage(2, PageSize(400, 800)))
        withViewer(
            ReadingMode.LEFT_TO_RIGHT,
            pages = splitPages,
            pageTransitions = false,
            configure = { it.copy(dualPageSplit = true) },
        ) { viewer, _, _ ->
            // On first half of page 1, offscreenPageLimit mounts second half of page 1 (not page 2 yet).
            assertEquals(setOf(1), viewer.adjacentPreloadedPages)
            viewer.move(true)
            // On second half of page 1, offscreenPageLimit mounts page 2.
            assertEquals(setOf(2), viewer.adjacentPreloadedPages)
        }
    }

    @Test
    fun pagerRecyclesOffscreenDownsampledBaseBitmapsWhenSettled() {
        val pageBytes = png(800, 1200)
        val createdBitmaps = mutableListOf<Bitmap>()
        val renderBase: (InputStream, Rect?, Boolean, Int, Int, DownsampleFilter, Int) -> Bitmap? =
            { _, _, _, width, height, _, _ ->
                Bitmap.createBitmap(width.coerceAtLeast(1), height.coerceAtLeast(1), Bitmap.Config.ARGB_8888).also {
                    synchronized(createdBitmaps) { createdBitmaps += it }
                }
            }
        fun tiledPageAt(viewer: ReaderViewer, position: Int): ViewGroup {
            val holder = checkNotNull(row(viewer, position)) as ViewGroup
            val spread = holder.getChildAt(0) as ViewGroup
            return spread.getChildAt(0) as ViewGroup
        }
        fun field(target: Any, name: String): Any? =
            target.javaClass.getDeclaredField(name).apply { isAccessible = true }.get(target)
        fun setReadyImage(image: SubsamplingScaleImageView, bitmap: Bitmap) {
            val frame = Bitmap.createBitmap(image.width.coerceAtLeast(1), image.height.coerceAtLeast(1), Bitmap.Config.ARGB_8888)
            try {
                image.setImage(ImageSource.cachedBitmap(bitmap))
                image.draw(Canvas(frame))
            } finally {
                frame.recycle()
            }
        }

        val pages = (1..3).map { ReaderPage(it, PageSize(800, 1200)) }
        withViewer(
            ReadingMode.LEFT_TO_RIGHT,
            pages = pages,
            pageTransitions = false,
            configure = { it.copy(downsampleFilter = DownsampleFilter.MITCHELL) },
            fetchImage = { pageBytes },
            renderBase = renderBase,
        ) { viewer, _, _ ->
            eventually {
                val p1 = (row(viewer, 1) as? ViewGroup)?.getChildAt(0) as? ViewGroup
                val p2 = (row(viewer, 2) as? ViewGroup)?.getChildAt(0) as? ViewGroup
                p1 != null && p1.childCount == 1 && field(p1.getChildAt(0), "stream") != null &&
                    p2 != null && p2.childCount == 1 && field(p2.getChildAt(0), "stream") != null
            }
            val tile1 = tiledPageAt(viewer, 1)
            val tile2 = tiledPageAt(viewer, 2)
            val image1 = tile1.getChildAt(0) as SubsamplingScaleImageView
            val image2 = tile2.getChildAt(0) as SubsamplingScaleImageView
            val source1 = Bitmap.createBitmap(800, 1200, Bitmap.Config.ARGB_8888)
            val source2 = Bitmap.createBitmap(800, 1200, Bitmap.Config.ARGB_8888)
            try {
                setReadyImage(image1, source1)
                setReadyImage(image2, source2)
                eventually { field(tile1, "base") != null }
                val base1 = checkNotNull(field(tile1, "base") as? Bitmap)
                assertFalse(base1.isRecycled)
                // Offscreen page 2 must not keep a redundant base bitmap while page 1 is active.
                assertNull(field(tile2, "base"))

                viewer.move(true)
                layout(viewer.view)
                eventually { field(tile2, "base") != null && field(tile1, "base") == null }
                assertTrue(base1.isRecycled)
                val base2 = checkNotNull(field(tile2, "base") as? Bitmap)
                assertFalse(base2.isRecycled)
            } finally {
                image1.recycle()
                image2.recycle()
                source1.recycle()
                source2.recycle()
            }
        }
    }

    @Test
    fun longPressPageTargetCarriesViewportCoordinatesInPagerAndWebtoon() {
        val defaultTarget = LongPressPageTarget(1)
        assertTrue(defaultTarget.viewportX.isNaN())
        assertTrue(defaultTarget.viewportY.isNaN())

        // PagerViewer long-press forwards exact viewport pixel coordinates.
        withViewer(
            ReadingMode.LEFT_TO_RIGHT,
            pages = listOf(ReaderPage(1, PageSize(400, 800))),
            fetchImage = { png(400, 800) },
        ) { viewer, events, _ ->
            eventually {
                val p1 = (row(viewer, 1) as? ViewGroup)?.getChildAt(0) as? ViewGroup
                p1 != null && p1.childCount == 1
            }
            layout(viewer.view)
            val touchX = 142f
            val touchY = 278f
            val downTime = SystemClock.uptimeMillis()
            MotionEvent.obtain(downTime, downTime, MotionEvent.ACTION_DOWN, touchX, touchY, 0).also {
                viewer.view.dispatchTouchEvent(it)
                it.recycle()
            }
            shadowOf(Looper.getMainLooper()).idleFor(Duration.ofMillis(700))
            MotionEvent.obtain(downTime, SystemClock.uptimeMillis(), MotionEvent.ACTION_UP, touchX, touchY, 0).also {
                viewer.view.dispatchTouchEvent(it)
                it.recycle()
            }
            shadowOf(Looper.getMainLooper()).idle()
            val target = checkNotNull(events.lastLongPress)
            assertEquals(1, target.primaryPage)
            assertEquals(touchX, target.viewportX, 1f)
            assertEquals(touchY, target.viewportY, 1f)
        }

        // WebtoonViewer long-press forwards exact viewport pixel coordinates.
        withViewer(
            ReadingMode.WEBTOON,
            pages = listOf(ReaderPage(1, PageSize(400, 1600))),
            fetchImage = { png(400, 1600) },
        ) { viewer, events, _ ->
            layout(viewer.view)
            val touchX = 186f
            val touchY = 310f
            val downTime = SystemClock.uptimeMillis()
            MotionEvent.obtain(downTime, downTime, MotionEvent.ACTION_DOWN, touchX, touchY, 0).also {
                viewer.view.dispatchTouchEvent(it)
                it.recycle()
            }
            shadowOf(Looper.getMainLooper()).idleFor(Duration.ofMillis(700))
            MotionEvent.obtain(downTime, SystemClock.uptimeMillis(), MotionEvent.ACTION_UP, touchX, touchY, 0).also {
                viewer.view.dispatchTouchEvent(it)
                it.recycle()
            }
            shadowOf(Looper.getMainLooper()).idle()
            val target = checkNotNull(events.lastLongPress)
            assertEquals(1, target.primaryPage)
            assertEquals(touchX, target.viewportX, 1f)
            assertEquals(touchY, target.viewportY, 1f)
        }
    }

    @Test
    fun updateFilterPipelineHotUpdatesColorWithoutSpatialRebakeAndHitTestsBubble() {
        val pageBytes = png(800, 1200)
        val spatialCalls = AtomicInteger(0)
        val renderBase: (InputStream, Rect?, Boolean, Int, Int, DownsampleFilter, Int) -> Bitmap? =
            { _, _, _, width, height, _, _ ->
                spatialCalls.incrementAndGet()
                Bitmap.createBitmap(width.coerceAtLeast(1), height.coerceAtLeast(1), Bitmap.Config.ARGB_8888).apply {
                    eraseColor(Color.WHITE)
                }
            }
        fun tiledPage(viewer: ReaderViewer): ViewGroup {
            val holder = checkNotNull(row(viewer, 1)) as ViewGroup
            val spread = holder.getChildAt(0) as ViewGroup
            return spread.getChildAt(0) as ViewGroup
        }
        fun field(target: Any, name: String): Any? =
            target.javaClass.getDeclaredField(name).apply { isAccessible = true }.get(target)

        withViewer(
            ReadingMode.LEFT_TO_RIGHT,
            pages = listOf(ReaderPage(1, PageSize(800, 1200))),
            configure = { it.copy(downsampleFilter = DownsampleFilter.MITCHELL) },
            fetchImage = { pageBytes },
            renderBase = renderBase,
        ) { viewer, _, _ ->
            eventually {
                val p1 = (row(viewer, 1) as? ViewGroup)?.getChildAt(0) as? ViewGroup
                p1 != null && p1.childCount == 1 && field(p1.getChildAt(0), "stream") != null
            }
            val tile = tiledPage(viewer)
            val image = tile.getChildAt(0) as SubsamplingScaleImageView
            val bmp = Bitmap.createBitmap(800, 1200, Bitmap.Config.ARGB_8888).apply { eraseColor(Color.WHITE) }
            val frame = Bitmap.createBitmap(image.width.coerceAtLeast(1), image.height.coerceAtLeast(1), Bitmap.Config.ARGB_8888)
            try {
                image.setImage(ImageSource.cachedBitmap(bmp))
                image.draw(Canvas(frame))
                eventually { field(tile, "spatialBase") != null }
                assertEquals(1, spatialCalls.get())

                val sameSpatial = SpatialFilterSpec.from(
                    ReaderAntiMoireFilter(
                        enabled = true,
                        interpolation = ResizeInterpolationMode.MITCHELL,
                        descreen = 0,
                        sharpenEnabled = false,
                    ),
                )
                val lut = PrecomputedColorLut.build(ReaderMangaFilter.DEFAULT, invertedColors = true)
                viewer.updateFilterPipeline(sameSpatial, lut)
                eventually { field(tile, "coloredBase") != null }
                assertEquals("Hot color LUT update must not re-run spatial filter", 1, spatialCalls.get())
                assertSame("Hot update must keep same TiledPage view instance", tile, tiledPage(viewer))

                val visible = viewer.visibleBubblePages().single()
                val vpRect = checkNotNull(visible.orientedToViewport(ViewerBubbleRect(120f, 180f, 160f, 200f)))
                val hit = checkNotNull(viewer.hitTestBubblePage(vpRect.centerX(), vpRect.centerY()))
                assertEquals(1, hit.page.number)
                assertEquals(200f, hit.orientedPoint.x, 3f)
                assertEquals(280f, hit.orientedPoint.y, 3f)
            } finally {
                image.recycle()
                frame.recycle()
                bmp.recycle()
            }
        }
    }

    @Test
    fun pagerViewerPinsVisibleDoubleSpreadPagesAndUnpinsSymmetricallyOnTurnAndRecycle() {
        val controller = Robolectric.buildActivity(Activity::class.java).setup()
        val activity = controller.get()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        val pages = (1..4).map { ReaderPage(it, PageSize(400, 800)) }
        val store = ReaderPageStore(temporary.newFolder(), { true }) { _, _, _ -> awaitCancellation() }
        val spec = ViewerSpec(
            ReadingMode.LEFT_TO_RIGHT, ScaleType.FIT_SCREEN, ZoomStart.AUTOMATIC, false, false, false,
            dualPageSplit = false, dualPageInvert = false, dualPageRotateToFit = false, dualPageRotateToFitInvert = false,
            doublePages = true, shiftDoublePages = false, webtoonSidePadding = 0, webtoonDoubleTapZoom = false,
            webtoonDisableZoomOut = false, pageTransitions = false, alwaysShowChapterTransition = true, autoBackground = false,
        )
        val events = TestEvents(ReadingMode.LEFT_TO_RIGHT)
        val book = ReaderBook("book-pin", "series", "Volume", "1", 1)
        val viewer = PagerViewer(activity, scope, store, book, pages, spec, events, 1)
        events.viewer = viewer
        try {
            activity.setContentView(FrameLayout(activity).apply {
                addView(viewer.view, FrameLayout.LayoutParams(800, 600))
            })
            layout(viewer.view)
            assertEquals(1, store.pinnedRefCount(book.id, 1))
            assertEquals(1, store.pinnedRefCount(book.id, 2))
            assertEquals(0, store.pinnedRefCount(book.id, 3))
            assertEquals(0, store.pinnedRefCount(book.id, 4))

            viewer.move(true)
            layout(viewer.view)
            assertEquals(0, store.pinnedRefCount(book.id, 1))
            assertEquals(0, store.pinnedRefCount(book.id, 2))
            assertEquals(1, store.pinnedRefCount(book.id, 3))
            assertEquals(1, store.pinnedRefCount(book.id, 4))

            viewer.recycle()
            assertEquals(0, store.pinnedRefCount(book.id, 3))
            assertEquals(0, store.pinnedRefCount(book.id, 4))
        } finally {
            scope.cancel()
            store.close()
            controller.destroy()
        }
    }

    private fun withViewer(
        mode: ReadingMode,
        scale: ScaleType = ScaleType.FIT_SCREEN,
        page: ReaderPage = ReaderPage(1, null),
        fetch: suspend () -> Unit = { awaitCancellation() },
        einkMode: Boolean = false,
        pages: List<ReaderPage> = listOf(page),
        pageTransitions: Boolean = !einkMode,
        configure: (ViewerSpec) -> ViewerSpec = { it },
        ripple: EinkWaterRipple = EinkWaterRipple.process,
        fetchImage: (suspend (Int) -> ByteArray)? = null,
        start: ReaderPosition = ReaderPosition(1),
        renderBase: ((InputStream, Rect?, Boolean, Int, Int, DownsampleFilter, Int) -> Bitmap?)? = null,
        exercise: (ReaderViewer, TestEvents, Context) -> Unit,
    ) {
        val controller = Robolectric.buildActivity(Activity::class.java).setup()
        val activity = controller.get()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        val store = ReaderPageStore(temporary.newFolder(), { true }) { key, _, transfer ->
            if (fetchImage == null) fetch() else {
                val bytes = fetchImage(key.number)
                transfer(bytes.inputStream(), bytes.size.toLong())
            }
        }
        val spec = configure(ViewerSpec(
            mode, scale, ZoomStart.AUTOMATIC, false, false, false,
            false, false, false, false, false, false, 0, false, false, pageTransitions, true, false,
            einkMode = einkMode,
        ))
        val events = TestEvents(mode)
        val book = ReaderBook("book", "series", "Volume", "1", pages.size)
        val viewer = if (mode.isWebtoonType) {
            createReaderViewer(activity, scope, store, book, pages, spec, events, start.page, start.half)
        } else if (renderBase != null) {
            PagerViewer(activity, scope, store, book, pages, spec, events, start.page, start.half, ripple, renderBase)
        } else {
            PagerViewer(activity, scope, store, book, pages, spec, events, start.page, start.half, ripple)
        }
        events.viewer = viewer
        try {
            activity.setContentView(FrameLayout(activity).apply {
                addView(viewer.view, FrameLayout.LayoutParams(393, 720))
            })
            layout(viewer.view)
            exercise(viewer, events, activity)
        } finally {
            scope.cancel()
            viewer.recycle()
            store.close()
            controller.destroy()
        }
    }

    private fun showTransition(viewer: ReaderViewer, forward: Boolean) {
        val position = if (forward) 2 else 0
        when (val child = (viewer.view as ViewGroup).getChildAt(0)) {
            is ViewPager2 -> child.setCurrentItem(position, false)
            is RecyclerView -> (child.layoutManager as LinearLayoutManager).scrollToPositionWithOffset(position, 0)
        }
        layout(viewer.view)
    }

    private fun pager(viewer: ReaderViewer) = (viewer.view as ViewGroup).getChildAt(0) as ViewPager2

    private fun tiledImage(viewer: ReaderViewer, position: Int): SubsamplingScaleImageView {
        val row = checkNotNull(row(viewer, position)) as ViewGroup
        val spread = row.getChildAt(0) as ViewGroup
        val tile = spread.getChildAt(0) as ViewGroup
        return tile.getChildAt(0) as SubsamplingScaleImageView
    }

    private fun row(viewer: ReaderViewer, position: Int): View? {
        val child = (viewer.view as ViewGroup).getChildAt(0)
        val list = if (child is ViewPager2) child.getChildAt(0) as RecyclerView else child as RecyclerView
        return list.layoutManager?.findViewByPosition(position)
    }

    private fun layout(view: View) {
        view.measure(exact(393), exact(720))
        view.layout(0, 0, 393, 720)
        shadowOf(Looper.getMainLooper()).idle()
    }

    private fun tap(view: View, fractionalX: Float, fractionalY: Float) {
        val now = SystemClock.uptimeMillis()
        for (action in listOf(MotionEvent.ACTION_DOWN, MotionEvent.ACTION_UP)) {
            MotionEvent.obtain(now, now, action, fractionalX * view.width, fractionalY * view.height, 0).also {
                val handled = view.dispatchTouchEvent(it)
                it.recycle()
                if (action == MotionEvent.ACTION_DOWN) assertTrue(handled)
            }
        }
        shadowOf(Looper.getMainLooper()).idleFor(Duration.ofMillis(350))
        layout(view)
    }

    private fun swipe(view: View, right: Boolean, distance: Float = .8f, settle: Boolean = true, vertical: Boolean = false) {
        val looper = shadowOf(Looper.getMainLooper())
        val start = SystemClock.uptimeMillis()
        val span = (if (vertical) view.height else view.width) * distance * if (right) 1 else -1
        val steps = 12
        for (step in 0..steps) {
            if (step > 0) looper.idleFor(Duration.ofMillis(30))
            val action = when (step) {
                0 -> MotionEvent.ACTION_DOWN
                steps -> MotionEvent.ACTION_UP
                else -> MotionEvent.ACTION_MOVE
            }
            val offset = span * (step.toFloat() / steps - .5f)
            val x = view.width / 2f + if (vertical) 0f else offset
            val y = if (vertical) view.height / 2f + offset else view.height * .15f
            val event = MotionEvent.obtain(start, SystemClock.uptimeMillis(), action, x, y, 0)
            try {
                view.dispatchTouchEvent(event)
            } finally {
                event.recycle()
            }
        }
        if (settle) looper.idleFor(Duration.ofSeconds(1))
        layout(view)
    }

    private fun pinch(view: View) {
        val start = SystemClock.uptimeMillis()
        fun dispatch(action: Int, vararg horizontal: Float) {
            val pointers = Array(horizontal.size) { index ->
                MotionEvent.PointerProperties().apply {
                    id = index
                    toolType = MotionEvent.TOOL_TYPE_FINGER
                }
            }
            val coordinates = Array(horizontal.size) { index ->
                MotionEvent.PointerCoords().apply {
                    x = horizontal[index] * view.width
                    y = .5f * view.height
                    pressure = 1f
                    size = .1f
                }
            }
            val event = MotionEvent.obtain(
                start, SystemClock.uptimeMillis(), action, pointers.size, pointers, coordinates,
                0, 0, 1f, 1f, 0, 0, InputDevice.SOURCE_TOUCHSCREEN, 0,
            )
            try {
                view.dispatchTouchEvent(event)
            } finally {
                event.recycle()
            }
        }
        dispatch(MotionEvent.ACTION_DOWN, .4f)
        dispatch(MotionEvent.ACTION_POINTER_DOWN or (1 shl MotionEvent.ACTION_POINTER_INDEX_SHIFT), .4f, .6f)
        for (step in 1..6) dispatch(MotionEvent.ACTION_MOVE, .4f - step * .04f, .6f + step * .04f)
        dispatch(MotionEvent.ACTION_POINTER_UP or (1 shl MotionEvent.ACTION_POINTER_INDEX_SHIFT), .16f, .84f)
        dispatch(MotionEvent.ACTION_UP, .16f)
    }

    private fun eventually(condition: () -> Boolean) {
        val deadline = System.nanoTime() + Duration.ofSeconds(5).toNanos()
        while (!condition() && System.nanoTime() < deadline) {
            shadowOf(Looper.getMainLooper()).idle()
            Thread.sleep(5)
        }
        assertTrue(condition())
    }

    private fun exact(size: Int) = View.MeasureSpec.makeMeasureSpec(size, View.MeasureSpec.EXACTLY)

    private class TestEvents(private val mode: ReadingMode) : ViewerEvents {
        lateinit var viewer: ReaderViewer
        val advances = mutableListOf<Boolean>()
        var menuTaps = 0
        var turns = 0
        var validTurns = 0
        var refreshEvery = Int.MAX_VALUE
        var onRefresh: () -> Unit = {}
        var tapLayout = TapLayout.DEFAULT
        override fun shouldRefreshOnPageTurn() = ++validTurns % refreshEvery == 0
        override fun refreshAfterPageTurn() = onRefresh()
        override fun turned() { turns++ }
        var selectedPage: Int? = null
        val viewedPages = mutableListOf<Int>()
        override val transitionAppearance = ChapterTransitionAppearance(Color.BLACK, false)
        override fun selected(page: Int?) { selectedPage = page }
        override fun viewed(page: Int, pageFinished: Boolean, half: PageHalf) { viewedPages += page }
        override fun tap(x: Float, y: Float) {
            when (tapLayout.action(x, y, TapInvert.NONE, rtl = mode == ReadingMode.RIGHT_TO_LEFT)) {
                TapAction.LEFT -> viewer.moveSide(false)
                TapAction.RIGHT -> viewer.moveSide(true)
                TapAction.MENU -> toggleControls()
                TapAction.PREVIOUS -> viewer.move(false)
                TapAction.NEXT -> viewer.move(true)
            }
        }
        var lastLongPress: LongPressPageTarget? = null
        override fun longPress(target: LongPressPageTarget) { lastLongPress = target }
        override fun toggleControls() { menuTaps++ }
        override fun pageError(error: Throwable) = Unit
        override fun transition(forward: Boolean) { advances += forward }
        override fun transitionInfo(forward: Boolean) = ChapterTransitionInfo("Volume", "Adjacent volume", forward)
        override fun pageBackgroundDetected(color: Int) = Unit
    }
}
