package io.github.xjogger.fakekomga115.reader.ui

import android.content.ComponentName
import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Color as AndroidColor
import android.graphics.PointF
import android.graphics.Rect
import android.graphics.RectF
import android.os.Looper
import android.os.SystemClock
import android.view.MotionEvent
import android.view.View
import android.view.ViewGroup
import androidx.activity.ComponentActivity
import androidx.recyclerview.widget.RecyclerView
import androidx.viewpager2.widget.ViewPager2
import com.davemorrissey.labs.subscaleview.ImageSource
import com.davemorrissey.labs.subscaleview.SubsamplingScaleImageView
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
import io.github.xjogger.fakekomga115.PageLongPressRoute
import io.github.xjogger.fakekomga115.nextToolbarMagnifierMode
import io.github.xjogger.fakekomga115.reader.bubble.BubbleBudgetTier
import io.github.xjogger.fakekomga115.reader.bubble.BubbleDetectionCoordinator
import io.github.xjogger.fakekomga115.reader.bubble.BubblePageSlotKey
import io.github.xjogger.fakekomga115.reader.bubble.BubbleReadingDirection
import io.github.xjogger.fakekomga115.reader.bubble.BubbleRuntimeBudget
import io.github.xjogger.fakekomga115.reader.bubble.BubbleSessionController
import io.github.xjogger.fakekomga115.reader.bubble.BubbleTapHit
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.data.PageSize
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.data.ReaderPageStore
import io.github.xjogger.fakekomga115.reader.model.BubbleDisplayStyle
import io.github.xjogger.fakekomga115.reader.model.BubbleTriggerMode
import io.github.xjogger.fakekomga115.reader.model.MagnifierMode
import io.github.xjogger.fakekomga115.reader.model.ReaderBubbleConfig
import io.github.xjogger.fakekomga115.reader.model.ReaderConfigSnapshot
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.model.ScaleType
import io.github.xjogger.fakekomga115.reader.model.ZoomStart
import io.github.xjogger.fakekomga115.reader.viewer.ChapterTransitionAppearance
import io.github.xjogger.fakekomga115.reader.viewer.ChapterTransitionInfo
import io.github.xjogger.fakekomga115.reader.viewer.FreeLoupeGestureHost
import io.github.xjogger.fakekomga115.reader.viewer.FreeLoupeGestureListener
import io.github.xjogger.fakekomga115.reader.viewer.LongPressPageTarget
import io.github.xjogger.fakekomga115.reader.viewer.PagerViewer
import io.github.xjogger.fakekomga115.reader.viewer.RetainedBitmap
import io.github.xjogger.fakekomga115.reader.viewer.ViewerEvents
import io.github.xjogger.fakekomga115.reader.viewer.ViewerFreeLoupeSample
import io.github.xjogger.fakekomga115.reader.viewer.ViewerSpec
import io.github.xjogger.fakekomga115.reader.viewer.ViewerStripTileSlice
import io.github.xjogger.fakekomga115.reader.viewer.WebtoonViewer
import io.github.xjogger.fakekomga115.resolveEffectiveBubbleConfig
import io.github.xjogger.fakekomga115.resolvePageLongPressRoute
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.cancel
import kotlinx.coroutines.runBlocking
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.ExternalResource
import org.junit.rules.TemporaryFolder
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.io.ByteArrayOutputStream
import java.io.File
import java.time.Duration
import java.util.concurrent.atomic.AtomicInteger

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], qualifiers = "zh-rCN-w393dp-h820dp-notnight-mdpi")
class ReaderFreeLoupeTest {

    @get:Rule(order = 0)
    val registerActivity = object : ExternalResource() {
        override fun before() {
            val app = RuntimeEnvironment.getApplication()
            Shadows.shadowOf(app.packageManager)
                .addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
        }
    }

    @get:Rule(order = 1)
    val compose = createComposeRule()

    @get:Rule(order = 2)
    val temporary = TemporaryFolder()

    // -------------------------------------------------------------------------
    // 1. ReaderBubbleConfig three-mode model & 100% legacy JSON compatibility
    // -------------------------------------------------------------------------

    @Test
    fun bubbleConfigThreeModesLegacyCompatibilityAndZoomClamping() {
        // Default is strictly OFF with 2.2x loupe default zoom.
        val def = ReaderBubbleConfig.DEFAULT
        assertEquals(MagnifierMode.OFF, def.magnifierMode)
        assertFalse(def.enabled)
        assertFalse(def.isSmartBubbleActive)
        assertFalse(def.isFreeLoupeActive)
        assertEquals(2.2f, def.freeLoupeZoom, 0.0001f)
        assertEquals(2.2f, def.effectiveFreeLoupeZoom, 0.0001f)

        // Legacy JSON without magnifierMode: enabled=true -> SMART_BUBBLE, enabled=false -> OFF.
        val legacyOn = ReaderBubbleConfig.fromJson(JSONObject().put("enabled", true))
        assertEquals(MagnifierMode.SMART_BUBBLE, legacyOn.magnifierMode)
        assertTrue(legacyOn.enabled)
        assertTrue(legacyOn.isSmartBubbleActive)
        assertFalse(legacyOn.isFreeLoupeActive)

        val legacyOff = ReaderBubbleConfig.fromJson(JSONObject().put("enabled", false))
        assertEquals(MagnifierMode.OFF, legacyOff.magnifierMode)
        assertFalse(legacyOff.enabled)
        assertFalse(legacyOff.isSmartBubbleActive)
        assertFalse(legacyOff.isFreeLoupeActive)

        // New FREE_LOUPE JSON keeps enabled=false so legacy BubbleDetectionCoordinator never runs.
        val loupeJson = JSONObject()
            .put("enabled", true) // even if conflicting legacy flag is set, magnifierMode wins!
            .put("magnifierMode", "loupe")
            .put("freeLoupeZoom", 2.75)
        val parsedLoupe = ReaderBubbleConfig.fromJson(loupeJson)
        assertEquals(MagnifierMode.FREE_LOUPE, parsedLoupe.magnifierMode)
        assertFalse("FREE_LOUPE must force enabled=false", parsedLoupe.enabled)
        assertFalse(parsedLoupe.isSmartBubbleActive)
        assertTrue(parsedLoupe.isFreeLoupeActive)
        assertEquals(2.75f, parsedLoupe.freeLoupeZoom, 0.0001f)

        // Round-trip serialization preserves magnifierMode, enabled, and freeLoupeZoom.
        val serialized = parsedLoupe.toJson()
        assertEquals("loupe", serialized.getString("magnifierMode"))
        assertFalse(serialized.getBoolean("enabled"))
        assertEquals(2.75, serialized.getDouble("freeLoupeZoom"), 0.0001)
        assertEquals(parsedLoupe, ReaderBubbleConfig.fromJson(serialized))

        // Clamp bounds & invalid float sanitization.
        assertEquals(1.5f, ReaderBubbleConfig.sanitizeFreeLoupeZoom(0.2f), 0.0001f)
        assertEquals(4.0f, ReaderBubbleConfig.sanitizeFreeLoupeZoom(9.5f), 0.0001f)
        assertEquals(2.2f, ReaderBubbleConfig.sanitizeFreeLoupeZoom(Float.NaN), 0.0001f)
        assertEquals(2.2f, ReaderBubbleConfig.sanitizeFreeLoupeZoom(Float.POSITIVE_INFINITY), 0.0001f)
        assertEquals(2.85f, ReaderBubbleConfig.sanitizeFreeLoupeZoom(2.854f), 0.0001f)

        // Signature distinguishes modes and freeLoupeZoom.
        val loupeA = ReaderBubbleConfig.DEFAULT.withMagnifierMode(MagnifierMode.FREE_LOUPE).copy(freeLoupeZoom = 2.0f)
        val loupeB = ReaderBubbleConfig.DEFAULT.withMagnifierMode(MagnifierMode.FREE_LOUPE).copy(freeLoupeZoom = 3.2f)
        val smart = ReaderBubbleConfig.DEFAULT.withMagnifierMode(MagnifierMode.SMART_BUBBLE)
        assertNotEquals(def.signature(), loupeA.signature())
        assertNotEquals(loupeA.signature(), loupeB.signature())
        assertNotEquals(loupeA.signature(), smart.signature())

        // Enum lookup supports wireValue & enum name case-insensitively.
        assertEquals(MagnifierMode.FREE_LOUPE, MagnifierMode.fromStored("loupe"))
        assertEquals(MagnifierMode.FREE_LOUPE, MagnifierMode.fromStored("FREE_LOUPE"))
        assertEquals(MagnifierMode.SMART_BUBBLE, MagnifierMode.fromStored("bubble"))
        assertEquals(MagnifierMode.OFF, MagnifierMode.fromStored("unknown", MagnifierMode.OFF))
    }

    @Test
    fun freeLoupeConfigNeverInitializesOrTriggersSmartBubbleEngine() {
        val loaderCalls = AtomicInteger(0)
        val openCachedCalls = AtomicInteger(0)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val bitmap = Bitmap.createBitmap(120, 160, Bitmap.Config.ARGB_8888)
        val retained = RetainedBitmap(bitmap)
        try {
            val budget = BubbleRuntimeBudget.STANDARD
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ ->
                    openCachedCalls.incrementAndGet()
                    null
                },
                budget = budget,
                einkMode = false,
                loadMicroUNetModel = {
                    loaderCalls.incrementAndGet()
                    true
                },
            )
            val controller = BubbleSessionController(coordinator, scope)
            val freeLoupeCfg = ReaderBubbleConfig(magnifierMode = MagnifierMode.FREE_LOUPE)
            assertFalse(freeLoupeCfg.enabled)

            val book = ReaderBook("b1", "s1", "Vol 1", "1", 1)
            val page = ReaderPage(1, PageSize(120, 160))
            val hit = BubbleTapHit(
                book = book,
                page = page,
                slotKey = BubblePageSlotKey("b1", 1, PageHalf.FULL, false, 0, 120, 160),
                effectiveX = 60f,
                effectiveY = 80f,
                contentRectPx = RectF(0f, 0f, 360f, 480f),
                viewportWidthPx = 393,
                viewportHeightPx = 820,
                density = 1f,
                safeInsetsPx = Rect(),
                currentZoomRatio = 1f,
                sourceRegion = null,
                readingDirection = BubbleReadingDirection.RTL,
                displayBitmap = retained,
            )

            runBlocking {
                assertFalse(controller.onSingleTap(hit, freeLoupeCfg, hudVisible = false))
                assertFalse(controller.onLongPress(hit, freeLoupeCfg))
            }
            controller.onConfigChanged(freeLoupeCfg)
            assertFalse(controller.isOpen)
            assertEquals("MicroUNet loader must never run in FREE_LOUPE mode", 0, loaderCalls.get())
            assertEquals("Coordinator cache open must never run in FREE_LOUPE mode", 0, openCachedCalls.get())
        } finally {
            retained.releaseOwner()
            scope.cancel()
        }
    }

    // -------------------------------------------------------------------------
    // 2. Pure geometry: placement above finger, top-edge flip, horizontal clamp, srcRect bounds
    // -------------------------------------------------------------------------

    @Test
    fun loupePlacementOffsetsAboveFingerFlipsAtTopEdgeAndClampsHorizontally() {
        // Mid-screen touch on 393x820 portrait: placed above finger with ~110dp clearance.
        val mid = FreeLoupeGeometry.computePlacement(
            touchXDp = 200f,
            touchYDp = 500f,
            viewportWidthDp = 393f,
            viewportHeightDp = 820f,
            safeTopDp = 24f,
            safeBottomDp = 20f,
        )
        assertFalse(mid.placedBelow)
        assertTrue("widthDp should be 62%~70% capped at 300dp: ${mid.widthDp}", mid.widthDp in 240f..300f)
        assertTrue("heightDp should be 180~210dp: ${mid.heightDp}", mid.heightDp in 180f..210f)
        val bottomEdge = mid.topDp + mid.heightDp
        assertEquals(500f - FreeLoupeGeometry.DEFAULT_FINGER_OFFSET_DP, bottomEdge, 0.5f)
        assertEquals(200f - mid.widthDp * 0.5f, mid.leftDp, 0.5f)

        // Near top edge: flips smoothly below the finger and never clips past top safe inset.
        val nearTop = FreeLoupeGeometry.computePlacement(
            touchXDp = 200f,
            touchYDp = 70f,
            viewportWidthDp = 393f,
            viewportHeightDp = 820f,
            safeTopDp = 32f,
            safeBottomDp = 20f,
        )
        assertTrue("Must flip below finger near top edge", nearTop.placedBelow)
        assertTrue("Must clear finger below touchY", nearTop.topDp >= 70f + FreeLoupeGeometry.MIN_FINGER_OFFSET_DP)
        assertTrue("Must not clip top inset", nearTop.topDp >= 32f + FreeLoupeGeometry.MARGIN_DP)
        assertTrue("Must not clip bottom inset", nearTop.topDp + nearTop.heightDp <= 820f - 20f - FreeLoupeGeometry.MARGIN_DP + 0.5f)

        // Hysteresis prevents flicker when hovering right around the flip line.
        val flipThresholdTouchY = 32f + FreeLoupeGeometry.MARGIN_DP + mid.heightDp + FreeLoupeGeometry.DEFAULT_FINGER_OFFSET_DP
        val stillBelow = FreeLoupeGeometry.computePlacement(
            touchXDp = 200f,
            touchYDp = flipThresholdTouchY + 5f,
            viewportWidthDp = 393f,
            viewportHeightDp = 820f,
            safeTopDp = 32f,
            safeBottomDp = 20f,
            wasFlippedBelow = true,
        )
        assertTrue("Hysteresis should keep loupe below until 20dp clear", stillBelow.placedBelow)
        val backAbove = FreeLoupeGeometry.computePlacement(
            touchXDp = 200f,
            touchYDp = flipThresholdTouchY + FreeLoupeGeometry.FLIP_HYSTERESIS_DP + 5f,
            viewportWidthDp = 393f,
            viewportHeightDp = 820f,
            safeTopDp = 32f,
            safeBottomDp = 20f,
            wasFlippedBelow = true,
        )
        assertFalse("Should return above once hysteresis band is cleared", backAbove.placedBelow)

        // Left & right horizontal clamping inside screen margins.
        val farLeft = FreeLoupeGeometry.computePlacement(
            touchXDp = 4f,
            touchYDp = 500f,
            viewportWidthDp = 393f,
            viewportHeightDp = 820f,
            safeLeftDp = 8f,
            safeRightDp = 8f,
        )
        assertEquals(8f + FreeLoupeGeometry.MARGIN_DP, farLeft.leftDp, 0.01f)

        val farRight = FreeLoupeGeometry.computePlacement(
            touchXDp = 390f,
            touchYDp = 500f,
            viewportWidthDp = 393f,
            viewportHeightDp = 820f,
            safeLeftDp = 8f,
            safeRightDp = 8f,
        )
        assertEquals(393f - 8f - FreeLoupeGeometry.MARGIN_DP - farRight.widthDp, farRight.leftDp, 0.01f)

        // Wide tablet width caps cleanly at 300dp.
        val tablet = FreeLoupeGeometry.computePlacement(
            touchXDp = 500f,
            touchYDp = 500f,
            viewportWidthDp = 900f,
            viewportHeightDp = 1200f,
        )
        assertEquals(FreeLoupeGeometry.MAX_WIDTH_DP, tablet.widthDp, 0.01f)
    }

    @Test
    fun sourceCropRespectsZoomRatioAndNeverExceedsImageBounds() {
        // Center crop on 1600x2400 page displayed at 0.5x contentScale with 2.0x loupe zoom.
        val center = FreeLoupeGeometry.computeSourceCrop(
            normX = 0.5f,
            normY = 0.5f,
            effectiveWidth = 1600,
            effectiveHeight = 2400,
            contentScale = 0.5f,
            zoom = 2.0f,
            loupeWidthPx = 600f,
            loupeHeightPx = 400f,
        )
        // desiredW = 600 / (0.5 * 2.0) = 600, desiredH = 400 / (0.5 * 2.0) = 400
        assertEquals(500f, center.srcLeft, 0.5f)
        assertEquals(1100f, center.srcRight, 0.5f)
        assertEquals(1000f, center.srcTop, 0.5f)
        assertEquals(1400f, center.srcBottom, 0.5f)
        assertEquals(0f, center.dstLeft, 0.01f)
        assertEquals(600f, center.dstRight, 0.01f)
        assertEquals(0f, center.dstTop, 0.01f)
        assertEquals(400f, center.dstBottom, 0.01f)

        // Corner clamping keeps exact aspect ratio without exceeding [0, W] x [0, H].
        for ((nx, ny) in listOf(0f to 0f, 1f to 0f, 0f to 1f, 1f to 1f, -0.5f to 1.8f)) {
            val crop = FreeLoupeGeometry.computeSourceCrop(
                normX = nx,
                normY = ny,
                effectiveWidth = 1600,
                effectiveHeight = 2400,
                contentScale = 0.5f,
                zoom = 2.5f,
                loupeWidthPx = 600f,
                loupeHeightPx = 400f,
            )
            assertTrue("srcLeft >= 0: $crop", crop.srcLeft >= 0f)
            assertTrue("srcTop >= 0: $crop", crop.srcTop >= 0f)
            assertTrue("srcRight <= 1600: $crop", crop.srcRight <= 1600f)
            assertTrue("srcBottom <= 2400: $crop", crop.srcBottom <= 2400f)
            assertEquals("Aspect ratio must match loupe window", 600f / 400f, crop.srcWidth / crop.srcHeight, 0.02f)
        }

        // Tiny source image preserves aspect ratio via centered letterbox instead of stretching.
        val tiny = FreeLoupeGeometry.computeSourceCrop(
            normX = 0.5f,
            normY = 0.5f,
            effectiveWidth = 200,
            effectiveHeight = 100,
            contentScale = 0.5f,
            zoom = 1.5f,
            loupeWidthPx = 600f,
            loupeHeightPx = 600f,
        )
        assertEquals(200f, tiny.srcWidth, 0.5f)
        assertEquals(100f, tiny.srcHeight, 0.5f)
        assertEquals(2f, tiny.dstWidth / tiny.dstHeight, 0.02f)
    }

    // -------------------------------------------------------------------------
    // 3. Touch state machine: 350ms activation, drag, early move/tap pass-through, 2-finger cancel
    // -------------------------------------------------------------------------

    @Test
    fun touchStateMachineHandlesHoldDragEarlySwipeTapAndMultitouchCancel() {
        var scheduled: (() -> Unit)? = null
        var scheduledDelay = -1L
        var activations = 0
        val moves = mutableListOf<Pair<Float, Float>>()
        var ends = 0
        var canActivate = true

        val sm = FreeLoupeTouchStateMachine(
            touchSlopPx = 16f,
            scheduleTimer = { delayMs, action ->
                scheduledDelay = delayMs
                scheduled = action
            },
            cancelTimer = { scheduled = null },
            canActivateAt = { _, _ -> canActivate },
            onActivate = { x, y ->
                activations++
                moves.add(x to y)
            },
            onMove = { x, y -> moves.add(x to y) },
            onEnd = { ends++ },
        )
        sm.enabled = true

        // A. Quick tap (< 350ms): passes through untouched.
        assertEquals(FreeLoupeTouchOutcome.PASS_THROUGH, sm.onActionDown(0, 100f, 200f))
        assertEquals(FREE_LOUPE_LONG_PRESS_TIMEOUT_MS, scheduledDelay)
        assertEquals(FreeLoupeGestureState.PENDING, sm.state)
        assertEquals(FreeLoupeTouchOutcome.PASS_THROUGH, sm.onActionUpOrCancel())
        assertEquals(FreeLoupeGestureState.IDLE, sm.state)
        assertEquals(0, activations)
        assertEquals(0, ends)

        // B. Early swipe (> touchSlop before 350ms): cancels timer and passes through to pager/scroll.
        assertEquals(FreeLoupeTouchOutcome.PASS_THROUGH, sm.onActionDown(0, 100f, 200f))
        val staleTimer = scheduled
        assertEquals(FreeLoupeTouchOutcome.PASS_THROUGH, sm.onActionMove(1) { 140f to 200f })
        assertEquals(FreeLoupeGestureState.CANCELLED, sm.state)
        staleTimer?.invoke() // firing stale timer must be ignored
        assertEquals(0, activations)
        assertEquals(FreeLoupeTouchOutcome.PASS_THROUGH, sm.onActionUpOrCancel())

        // C. Hold still >= 350ms -> ACTIVE -> drag -> release.
        assertEquals(FreeLoupeTouchOutcome.PASS_THROUGH, sm.onActionDown(1, 150f, 250f))
        // Minor jitter within touchSlop keeps pending.
        assertEquals(FreeLoupeTouchOutcome.PASS_THROUGH, sm.onActionMove(1) { 155f to 254f })
        assertEquals(FreeLoupeGestureState.PENDING, sm.state)
        scheduled?.invoke()
        assertEquals(FreeLoupeGestureState.ACTIVE, sm.state)
        assertEquals(1, activations)
        assertEquals(FreeLoupeTouchOutcome.CONSUME_LOUPE, sm.onActionMove(1) { 210f to 310f })
        assertEquals(210f to 310f, moves.last())
        assertEquals(FreeLoupeTouchOutcome.CONSUME_LOUPE, sm.onActionUpOrCancel())
        assertEquals(FreeLoupeGestureState.IDLE, sm.state)
        assertEquals(1, ends)

        // D. Second finger down while ACTIVE immediately cancels loupe for pinch-zoom.
        assertEquals(FreeLoupeTouchOutcome.PASS_THROUGH, sm.onActionDown(0, 200f, 300f))
        scheduled?.invoke()
        assertEquals(FreeLoupeGestureState.ACTIVE, sm.state)
        assertEquals(FreeLoupeTouchOutcome.CANCELLED_FOR_MULTITOUCH, sm.onActionPointerDown())
        assertEquals(FreeLoupeGestureState.CANCELLED, sm.state)
        assertEquals(2, ends)
        assertEquals(FreeLoupeTouchOutcome.PASS_THROUGH, sm.onActionMove(2) { 220f to 320f })
        assertEquals(FreeLoupeTouchOutcome.PASS_THROUGH, sm.onActionUpOrCancel())

        // E. Off-page / transition hold (canActivate = false) never activates.
        canActivate = false
        assertEquals(FreeLoupeTouchOutcome.PASS_THROUGH, sm.onActionDown(0, 10f, 10f))
        scheduled?.invoke()
        assertEquals(FreeLoupeGestureState.CANCELLED, sm.state)
        assertEquals(2, activations)
    }

    // -------------------------------------------------------------------------
    // 4. Long-press routing & bottom-bar mode cycling & e-ink isolation
    // -------------------------------------------------------------------------

    @Test
    fun longPressRoutingAndToolbarCycleRespectModeAndEinkIsolation() {
        // Standard edition routing.
        assertEquals(
            PageLongPressRoute.PAGE_ACTIONS_SHEET,
            resolvePageLongPressRoute(ReaderBubbleConfig.DEFAULT, einkMode = false),
        )
        assertEquals(
            PageLongPressRoute.PAGE_ACTIONS_SHEET,
            resolvePageLongPressRoute(
                ReaderBubbleConfig(enabled = true, triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED),
                einkMode = false,
            ),
        )
        assertEquals(
            PageLongPressRoute.SMART_BUBBLE_LONG_PRESS,
            resolvePageLongPressRoute(
                ReaderBubbleConfig(enabled = true, triggerMode = BubbleTriggerMode.LONG_PRESS_BUBBLE),
                einkMode = false,
            ),
        )
        assertEquals(
            PageLongPressRoute.IGNORED_FREE_LOUPE,
            resolvePageLongPressRoute(
                ReaderBubbleConfig(magnifierMode = MagnifierMode.FREE_LOUPE),
                einkMode = false,
            ),
        )

        // E-ink strictly downgrades FREE_LOUPE to OFF and keeps original page actions sheet on long press.
        val einkResolved = resolveEffectiveBubbleConfig(
            ReaderBubbleConfig(magnifierMode = MagnifierMode.FREE_LOUPE),
            einkMode = true,
        )
        assertEquals(MagnifierMode.OFF, einkResolved.magnifierMode)
        assertEquals(
            PageLongPressRoute.PAGE_ACTIONS_SHEET,
            resolvePageLongPressRoute(
                ReaderBubbleConfig(magnifierMode = MagnifierMode.FREE_LOUPE),
                einkMode = true,
            ),
        )

        // Low-RAM standard device disables SMART_BUBBLE but keeps FREE_LOUPE fully available.
        assertEquals(
            MagnifierMode.FREE_LOUPE,
            resolveEffectiveBubbleConfig(
                ReaderBubbleConfig(magnifierMode = MagnifierMode.FREE_LOUPE),
                einkMode = false,
                smartBubbleUnavailable = true,
            ).magnifierMode,
        )
        assertEquals(
            MagnifierMode.OFF,
            resolveEffectiveBubbleConfig(
                ReaderBubbleConfig(magnifierMode = MagnifierMode.SMART_BUBBLE),
                einkMode = false,
                smartBubbleUnavailable = true,
            ).magnifierMode,
        )

        // Toolbar cycle: standard (>=4GB) cycles OFF -> SMART_BUBBLE -> FREE_LOUPE -> OFF.
        assertEquals(
            MagnifierMode.SMART_BUBBLE,
            nextToolbarMagnifierMode(MagnifierMode.OFF, einkMode = false, smartBubbleAvailable = true),
        )
        assertEquals(
            MagnifierMode.FREE_LOUPE,
            nextToolbarMagnifierMode(MagnifierMode.SMART_BUBBLE, einkMode = false, smartBubbleAvailable = true),
        )
        assertEquals(
            MagnifierMode.OFF,
            nextToolbarMagnifierMode(MagnifierMode.FREE_LOUPE, einkMode = false, smartBubbleAvailable = true),
        )

        // Standard (<4GB / circuit broken) toggles OFF <-> FREE_LOUPE.
        assertEquals(
            MagnifierMode.FREE_LOUPE,
            nextToolbarMagnifierMode(MagnifierMode.OFF, einkMode = false, smartBubbleAvailable = false),
        )
        assertEquals(
            MagnifierMode.OFF,
            nextToolbarMagnifierMode(MagnifierMode.FREE_LOUPE, einkMode = false, smartBubbleAvailable = false),
        )

        // E-ink toggles only OFF <-> SMART_BUBBLE, never entering FREE_LOUPE.
        assertEquals(
            MagnifierMode.SMART_BUBBLE,
            nextToolbarMagnifierMode(MagnifierMode.OFF, einkMode = true, smartBubbleAvailable = true),
        )
        assertEquals(
            MagnifierMode.OFF,
            nextToolbarMagnifierMode(MagnifierMode.SMART_BUBBLE, einkMode = true, smartBubbleAvailable = true),
        )
    }

    // -------------------------------------------------------------------------
    // 5. UI tests: top bar fixed page actions entry, settings 3-mode radio, overlay rendering
    // -------------------------------------------------------------------------

    @Test
    fun topBarExposesFixedPageActionsInStandardEditionAndHidesOnEink() {
        var pageActionsClicks = 0
        var eink by mutableStateOf(false)

        compose.setContent {
            ReaderTheme(einkMode = eink) {
                ReaderTopBar(
                    visible = true,
                    seriesTitle = "测试漫画",
                    bookTitle = "第 1 卷",
                    incognito = false,
                    onBack = {},
                    onWeb = {},
                    onPageActions = { pageActionsClicks++ },
                )
            }
        }

        compose.onNodeWithTag("reader_top_bar_page_actions").assertIsDisplayed()
        compose.onNodeWithContentDescription("页面操作").assertIsDisplayed().performClick()
        compose.runOnIdle { assertEquals(1, pageActionsClicks) }

        // E-ink hides the standard top-bar page actions button.
        compose.runOnIdle { eink = true }
        compose.onAllNodesWithTag("reader_top_bar_page_actions").assertCountEquals(0)
    }

    @Test
    fun settingsSheetSupportsThreeModesAndAllowsFreeLoupeWhenSmartBubbleUnavailable() {
        var edited by mutableStateOf(ReaderConfigSnapshot())
        val controls = ReaderSettingControls(
            perSeries = true,
            onScope = {},
            hasOverride = { false },
            hasAnyOverride = false,
            onClear = {},
            onReset = {},
            onChange = { _, _, _ -> },
            onPreview = { _, _ -> },
        )

        compose.setContent {
            ReaderTheme(einkMode = false) {
                ReaderSettingsSheet(
                    config = edited,
                    effectiveMode = ReadingMode.RIGHT_TO_LEFT,
                    fallbackMode = ReadingMode.RIGHT_TO_LEFT,
                    controls = controls,
                    selectedTab = 1,
                    onTabChange = {},
                    onDismiss = {},
                    onBubbleConfigChange = { edited = edited.copy(bubbleConfig = it) },
                    bubbleUnavailableReason = BubbleDetectionCoordinator.MSG_INSUFFICIENT_RAM_STANDARD,
                )
            }
        }

        // Smart bubble chip is disabled when device RAM < 4GB, but FREE_LOUPE and OFF remain interactive.
        compose.onNodeWithTag("magnifier_mode_bubble").performScrollTo().assertIsNotEnabled()
        compose.onNodeWithTag("magnifier_mode_loupe").performScrollTo().assertIsDisplayed().performClick()
        compose.runOnIdle {
            assertEquals(MagnifierMode.FREE_LOUPE, edited.bubbleConfig.magnifierMode)
            assertFalse(edited.bubbleConfig.enabled)
            assertTrue(edited.bubbleConfig.isFreeLoupeActive)
        }

        compose.onNodeWithTag("free_loupe_zoom_value").performScrollTo().assertIsDisplayed()
        compose.onNodeWithTag("free_loupe_hint").performScrollTo().assertIsDisplayed()
        compose.onNodeWithTag("free_loupe_zoom_preset_3.0x").performScrollTo().performClick()
        compose.runOnIdle {
            assertEquals(3.0f, edited.bubbleConfig.freeLoupeZoom, 0.01f)
        }

        compose.onNodeWithTag("magnifier_mode_off").performScrollTo().performClick()
        compose.runOnIdle {
            assertEquals(MagnifierMode.OFF, edited.bubbleConfig.magnifierMode)
        }
    }

    @Test
    fun settingsSheetOnEinkNeverShowsFreeLoupeOption() {
        val edited = ReaderConfigSnapshot()
        val controls = ReaderSettingControls(
            perSeries = true,
            onScope = {},
            hasOverride = { false },
            hasAnyOverride = false,
            onClear = {},
            onReset = {},
            onChange = { _, _, _ -> },
            onPreview = { _, _ -> },
        )
        compose.setContent {
            ReaderTheme(einkMode = true) {
                ReaderSettingsSheet(
                    config = edited,
                    effectiveMode = ReadingMode.RIGHT_TO_LEFT,
                    fallbackMode = ReadingMode.RIGHT_TO_LEFT,
                    controls = controls,
                    selectedTab = 1,
                    onTabChange = {},
                    onDismiss = {},
                    onBubbleConfigChange = {},
                )
            }
        }
        compose.onAllNodesWithText("普通局部放大镜").assertCountEquals(0)
        compose.onAllNodesWithTag("magnifier_mode_loupe").assertCountEquals(0)
    }

    @Test
    fun freeLoupeOverlayRendersBitmapAndStripTilesInStandardOnly() {
        val pageBmp = Bitmap.createBitmap(400, 600, Bitmap.Config.ARGB_8888).apply {
            eraseColor(AndroidColor.WHITE)
        }
        val tileBmp = Bitmap.createBitmap(400, 300, Bitmap.Config.ARGB_8888).apply {
            eraseColor(AndroidColor.LTGRAY)
        }
        val retainedPage = RetainedBitmap(pageBmp)
        val retainedTile = RetainedBitmap(tileBmp)
        var eink by mutableStateOf(false)
        var state by mutableStateOf<FreeLoupeState?>(
            FreeLoupeState(
                sessionId = 1L,
                touchXPx = 200f,
                touchYPx = 500f,
                normX = 0.5f,
                normY = 0.5f,
                effectiveWidth = 400,
                effectiveHeight = 600,
                contentScale = 0.9f,
                zoom = 2.4f,
                viewportWidthPx = 393,
                viewportHeightPx = 820,
                bitmap = retainedPage,
            ),
        )

        try {
            compose.setContent {
                ReaderTheme(einkMode = eink) {
                    Box(Modifier.fillMaxSize()) {
                        ReaderFreeLoupeOverlay(state = state)
                    }
                }
            }

            compose.onNodeWithTag("free_loupe_window").assertIsDisplayed()
            compose.onNodeWithText("2.4x").assertIsDisplayed()

            // Switch to Webtoon strip-tile zero-copy rendering mode.
            compose.runOnIdle {
                state = state!!.copy(
                    bitmap = null,
                    zoom = 3.1f,
                    stripTiles = listOf(
                        ViewerStripTileSlice(
                            effectiveTop = 0f,
                            effectiveBottom = 600f,
                            bitmapEffectiveTop = 0f,
                            bitmapEffectiveBottom = 600f,
                            retained = retainedTile,
                        ),
                    ),
                )
            }
            compose.onNodeWithTag("free_loupe_window").assertIsDisplayed()
            compose.onNodeWithText("3.1x").assertIsDisplayed()

            // E-ink mode never renders the free loupe overlay.
            compose.runOnIdle { eink = true }
            compose.onAllNodesWithTag("free_loupe_window").assertCountEquals(0)
        } finally {
            retainedPage.releaseOwner()
            retainedTile.releaseOwner()
        }
    }

    // -------------------------------------------------------------------------
    // 6. Viewer touch integration (PagerViewer & WebtoonViewer)
    // -------------------------------------------------------------------------

    @Test
    fun webtoonViewerFreeLoupeActivatesOnHoldCancelsOnMultitouchAndSuppressesLongPress() {
        val activityController = org.robolectric.Robolectric.buildActivity(ComponentActivity::class.java).setup()
        val activity = activityController.get()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        val cacheDir = temporary.newFolder("webtoon-loupe")
        val store = ReaderPageStore(cacheDir, { true }) { _, _, _ -> awaitCancellation() }
        val book = ReaderBook("b1", "s1", "Vol 1", "1", 1)
        val pages = listOf(ReaderPage(1, PageSize(400, 1200)))

        val longPresses = mutableListOf<LongPressPageTarget>()
        val taps = mutableListOf<Pair<Float, Float>>()
        val events = object : ViewerEvents {
            override val transitionAppearance = ChapterTransitionAppearance(AndroidColor.BLACK, false)
            override fun viewed(page: Int, pageFinished: Boolean, half: PageHalf) = Unit
            override fun tap(x: Float, y: Float) { taps.add(x to y) }
            override fun longPress(target: LongPressPageTarget) { longPresses.add(target) }
            override fun toggleControls() = Unit
            override fun pageError(error: Throwable) = Unit
            override fun transition(forward: Boolean) = Unit
            override fun transitionInfo(forward: Boolean) = ChapterTransitionInfo("Vol 1", null, forward)
            override fun pageBackgroundDetected(color: Int) = Unit
        }
        val spec = ViewerSpec(
            effectiveMode = ReadingMode.WEBTOON,
            scaleType = ScaleType.FIT_SCREEN,
            zoomStart = ZoomStart.AUTOMATIC,
            landscapeZoom = false,
            navigateToPan = true,
            cropBorders = false,
            dualPageSplit = false,
            dualPageInvert = false,
            dualPageRotateToFit = false,
            dualPageRotateToFitInvert = false,
            doublePages = false,
            shiftDoublePages = false,
            webtoonSidePadding = 0,
            webtoonDoubleTapZoom = true,
            webtoonDisableZoomOut = false,
            pageTransitions = true,
            alwaysShowChapterTransition = false,
            autoBackground = false,
            einkMode = false,
        )
        val viewer = WebtoonViewer(activity, scope, store, book, pages, spec, events, start = 1)
        val samples = mutableListOf<ViewerFreeLoupeSample>()
        var ended = 0
        try {
            activity.setContentView(viewer.view)
            viewer.view.measure(
                View.MeasureSpec.makeMeasureSpec(393, View.MeasureSpec.EXACTLY),
                View.MeasureSpec.makeMeasureSpec(820, View.MeasureSpec.EXACTLY),
            )
            viewer.view.layout(0, 0, 393, 820)
            shadowOf(Looper.getMainLooper()).idle()

            (viewer as FreeLoupeGestureHost).setFreeLoupeGesture(
                enabled = true,
                listener = object : FreeLoupeGestureListener {
                    override fun onFreeLoupeSample(sample: ViewerFreeLoupeSample) {
                        samples.add(sample)
                    }

                    override fun onFreeLoupeEnd() {
                        ended++
                    }
                },
            )

            // Hold still for > 350ms to activate loupe (touch away from centered loading spinner).
            val t0 = SystemClock.uptimeMillis()
            val down = MotionEvent.obtain(t0, t0, MotionEvent.ACTION_DOWN, 100f, 180f, 0)
            viewer.view.dispatchTouchEvent(down)
            down.recycle()

            shadowOf(Looper.getMainLooper()).idleFor(Duration.ofMillis(400))
            assertTrue("Expected loupe activation sample on hold", samples.isNotEmpty())
            assertTrue("System long-press menu must stay suppressed", longPresses.isEmpty())

            // Drag updates normalized coordinates smoothly.
            val move = MotionEvent.obtain(t0, t0 + 420, MotionEvent.ACTION_MOVE, 140f, 240f, 0)
            viewer.view.dispatchTouchEvent(move)
            move.recycle()
            assertTrue("Drag should emit updated sample", samples.size >= 2)
            assertTrue(samples.last().normX in 0f..1f)
            assertTrue(samples.last().normY in 0f..1f)

            // Release ends loupe cleanly without triggering tap or longPress.
            val up = MotionEvent.obtain(t0, t0 + 450, MotionEvent.ACTION_UP, 140f, 240f, 0)
            viewer.view.dispatchTouchEvent(up)
            up.recycle()
            shadowOf(Looper.getMainLooper()).idleFor(Duration.ofMillis(350))
            assertEquals(1, ended)
            assertTrue(longPresses.isEmpty())
            assertTrue(taps.isEmpty())

            // Quick single tap (< 350ms) passes through cleanly to tap handler.
            val t1 = SystemClock.uptimeMillis()
            val quickDown = MotionEvent.obtain(t1, t1, MotionEvent.ACTION_DOWN, 100f, 180f, 0)
            val quickUp = MotionEvent.obtain(t1, t1 + 40, MotionEvent.ACTION_UP, 100f, 180f, 0)
            viewer.view.dispatchTouchEvent(quickDown)
            viewer.view.dispatchTouchEvent(quickUp)
            quickDown.recycle()
            quickUp.recycle()
            shadowOf(Looper.getMainLooper()).idleFor(Duration.ofMillis(400))
            assertEquals("Quick tap must pass through unobstructed", 1, taps.size)
        } finally {
            viewer.recycle()
            scope.cancel()
            store.close()
            activityController.destroy()
        }
    }

    @Test
    fun pagerViewerStandardFreeLoupeHoldDragAndMultitouchCancel() {
        val activityController = org.robolectric.Robolectric.buildActivity(ComponentActivity::class.java).setup()
        val activity = activityController.get()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        val cacheDir = temporary.newFolder("pager-std-loupe")
        val pageBmp = Bitmap.createBitmap(400, 600, Bitmap.Config.ARGB_8888).apply { eraseColor(AndroidColor.WHITE) }
        val pngBytes = ByteArrayOutputStream().apply {
            pageBmp.compress(Bitmap.CompressFormat.PNG, 100, this)
        }.toByteArray()
        val store = ReaderPageStore(cacheDir, { true }) { _, _, transfer ->
            transfer(pngBytes.inputStream(), pngBytes.size.toLong())
        }
        val book = ReaderBook("b1", "s1", "Vol 1", "1", 2)
        val pages = listOf(ReaderPage(1, PageSize(400, 600)), ReaderPage(2, PageSize(400, 600)))
        val longPresses = mutableListOf<LongPressPageTarget>()
        val taps = mutableListOf<Pair<Float, Float>>()
        val events = object : ViewerEvents {
            override val transitionAppearance = ChapterTransitionAppearance(AndroidColor.BLACK, false)
            override fun viewed(page: Int, pageFinished: Boolean, half: PageHalf) = Unit
            override fun tap(x: Float, y: Float) { taps.add(x to y) }
            override fun longPress(target: LongPressPageTarget) { longPresses.add(target) }
            override fun toggleControls() = Unit
            override fun pageError(error: Throwable) = Unit
            override fun transition(forward: Boolean) = Unit
            override fun transitionInfo(forward: Boolean) = ChapterTransitionInfo("Vol 1", null, forward)
            override fun pageBackgroundDetected(color: Int) = Unit
        }
        val spec = ViewerSpec(
            effectiveMode = ReadingMode.RIGHT_TO_LEFT,
            scaleType = ScaleType.FIT_SCREEN,
            zoomStart = ZoomStart.AUTOMATIC,
            landscapeZoom = false,
            navigateToPan = true,
            cropBorders = false,
            dualPageSplit = false,
            dualPageInvert = false,
            dualPageRotateToFit = false,
            dualPageRotateToFitInvert = false,
            doublePages = false,
            shiftDoublePages = false,
            webtoonSidePadding = 0,
            webtoonDoubleTapZoom = true,
            webtoonDisableZoomOut = false,
            pageTransitions = true,
            alwaysShowChapterTransition = false,
            autoBackground = false,
            einkMode = false,
        )
        val viewer = PagerViewer(activity, scope, store, book, pages, spec, events, start = 1)
        val drawFrame = Bitmap.createBitmap(393, 820, Bitmap.Config.ARGB_8888)
        val samples = mutableListOf<ViewerFreeLoupeSample>()
        var ended = 0
        try {
            activity.setContentView(viewer.view)
            viewer.view.measure(
                View.MeasureSpec.makeMeasureSpec(393, View.MeasureSpec.EXACTLY),
                View.MeasureSpec.makeMeasureSpec(820, View.MeasureSpec.EXACTLY),
            )
            viewer.view.layout(0, 0, 393, 820)
            shadowOf(Looper.getMainLooper()).idle()

            // Attach cached bitmap directly into SSIV so page is ready without native decoder dependency.
            val pager = (viewer.view as ViewGroup).getChildAt(0) as ViewPager2
            val recycler = pager.getChildAt(0) as RecyclerView
            val deadline = System.nanoTime() + Duration.ofSeconds(5).toNanos()
            var ssiv: SubsamplingScaleImageView? = null
            while (ssiv == null && System.nanoTime() < deadline) {
                shadowOf(Looper.getMainLooper()).idle()
                val holderView = recycler.findViewHolderForAdapterPosition(1)?.itemView
                ssiv = holderView?.let(::findFirstSsiv)
                if (ssiv == null) Thread.sleep(5)
            }
            checkNotNull(ssiv) { "Expected TiledPage SSIV to attach after cached page open" }
            ssiv.setImage(ImageSource.cachedBitmap(pageBmp))
            ssiv.setScaleAndCenter(1f, PointF(200f, 300f))
            ssiv.draw(Canvas(drawFrame))
            shadowOf(Looper.getMainLooper()).idle()

            (viewer as FreeLoupeGestureHost).setFreeLoupeGesture(
                enabled = true,
                listener = object : FreeLoupeGestureListener {
                    override fun onFreeLoupeSample(sample: ViewerFreeLoupeSample) {
                        samples.add(sample)
                    }

                    override fun onFreeLoupeEnd() {
                        ended++
                    }
                },
            )

            // Hold >= 350ms activates loupe, drag updates sample, and second finger immediately cancels.
            val t0 = SystemClock.uptimeMillis()
            val down = MotionEvent.obtain(t0, t0, MotionEvent.ACTION_DOWN, 100f, 200f, 0)
            viewer.view.dispatchTouchEvent(down)
            down.recycle()
            shadowOf(Looper.getMainLooper()).idleFor(Duration.ofMillis(400))
            assertTrue("PagerViewer hold must activate loupe", samples.isNotEmpty())
            assertTrue("System long-press menu must stay suppressed", longPresses.isEmpty())

            val move = MotionEvent.obtain(t0, t0 + 420, MotionEvent.ACTION_MOVE, 160f, 260f, 0)
            viewer.view.dispatchTouchEvent(move)
            move.recycle()
            assertTrue("PagerViewer drag must stream new samples", samples.size >= 2)
            assertEquals("Loupe drag must not flip page", 1, pager.currentItem)

            // Second finger down immediately cancels loupe for pinch-zoom.
            val props = arrayOf(
                MotionEvent.PointerProperties().apply { id = 0; toolType = MotionEvent.TOOL_TYPE_FINGER },
                MotionEvent.PointerProperties().apply { id = 1; toolType = MotionEvent.TOOL_TYPE_FINGER },
            )
            val coords = arrayOf(
                MotionEvent.PointerCoords().apply { x = 160f; y = 260f; pressure = 1f; size = 1f },
                MotionEvent.PointerCoords().apply { x = 260f; y = 360f; pressure = 1f; size = 1f },
            )
            val pointerDown = MotionEvent.obtain(
                t0,
                t0 + 440,
                MotionEvent.ACTION_POINTER_DOWN or (1 shl MotionEvent.ACTION_POINTER_INDEX_SHIFT),
                2,
                props,
                coords,
                0,
                0,
                1f,
                1f,
                0,
                0,
                0,
                0,
            )
            viewer.view.dispatchTouchEvent(pointerDown)
            pointerDown.recycle()
            assertEquals("Second finger must immediately end active loupe", 1, ended)

            val cancel = MotionEvent.obtain(t0, t0 + 460, MotionEvent.ACTION_CANCEL, 160f, 260f, 0)
            viewer.view.dispatchTouchEvent(cancel)
            cancel.recycle()
            assertTrue(longPresses.isEmpty())
            assertTrue(taps.isEmpty())
        } finally {
            viewer.recycle()
            scope.cancel()
            store.close()
            drawFrame.recycle()
            pageBmp.recycle()
            activityController.destroy()
        }
    }

    private fun findFirstSsiv(root: View): SubsamplingScaleImageView? {
        if (root is SubsamplingScaleImageView) return root
        if (root is ViewGroup) {
            for (i in 0 until root.childCount) {
                findFirstSsiv(root.getChildAt(i))?.let { return it }
            }
        }
        return null
    }

    @Test
    fun pagerViewerEinkRefusesFreeLoupeActivation() {
        val context = RuntimeEnvironment.getApplication()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        val cacheDir = temporary.newFolder("pager-eink-loupe")
        val origin = ServerOrigin.parse("https://loupe.example.test")
        val api = ReaderApi(ReaderPreferences.Session(origin, false))
        val store = ReaderPageStore(cacheDir, api)
        val book = ReaderBook("b1", "s1", "Vol 1", "1", 1)
        val pages = listOf(ReaderPage(1, PageSize(400, 600)))
        val events = object : ViewerEvents {
            override val transitionAppearance = ChapterTransitionAppearance(AndroidColor.WHITE, false)
            override fun viewed(page: Int, pageFinished: Boolean, half: PageHalf) = Unit
            override fun tap(x: Float, y: Float) = Unit
            override fun longPress(target: LongPressPageTarget) = Unit
            override fun toggleControls() = Unit
            override fun pageError(error: Throwable) = Unit
            override fun transition(forward: Boolean) = Unit
            override fun transitionInfo(forward: Boolean) = ChapterTransitionInfo("Vol 1", null, forward)
            override fun pageBackgroundDetected(color: Int) = Unit
        }
        val spec = ViewerSpec(
            effectiveMode = ReadingMode.RIGHT_TO_LEFT,
            scaleType = ScaleType.FIT_SCREEN,
            zoomStart = ZoomStart.AUTOMATIC,
            landscapeZoom = false,
            navigateToPan = true,
            cropBorders = false,
            dualPageSplit = false,
            dualPageInvert = false,
            dualPageRotateToFit = false,
            dualPageRotateToFitInvert = false,
            doublePages = false,
            shiftDoublePages = false,
            webtoonSidePadding = 0,
            webtoonDoubleTapZoom = true,
            webtoonDisableZoomOut = false,
            pageTransitions = false,
            alwaysShowChapterTransition = false,
            autoBackground = false,
            einkMode = true,
        )
        val viewer = PagerViewer(context, scope, store, book, pages, spec, events, start = 1)
        var activated = 0
        try {
            (viewer as FreeLoupeGestureHost).setFreeLoupeGesture(
                enabled = true,
                listener = object : FreeLoupeGestureListener {
                    override fun onFreeLoupeSample(sample: ViewerFreeLoupeSample) { activated++ }
                    override fun onFreeLoupeEnd() = Unit
                },
            )
            val t0 = SystemClock.uptimeMillis()
            val down = MotionEvent.obtain(t0, t0, MotionEvent.ACTION_DOWN, 180f, 300f, 0)
            viewer.view.dispatchTouchEvent(down)
            down.recycle()
            shadowOf(Looper.getMainLooper()).idleFor(Duration.ofMillis(450))
            assertEquals("E-ink PagerViewer must never activate FREE_LOUPE", 0, activated)
        } finally {
            viewer.recycle()
            scope.cancel()
            store.close()
        }
    }
}
