/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */
package io.github.xjogger.fakekomga115.reader.bubble

import android.graphics.Bitmap
import android.graphics.Color
import android.graphics.Rect
import android.graphics.RectF
import io.github.xjogger.fakekomga115.BackdropLongPressAction
import io.github.xjogger.fakekomga115.bubbleWorkingMaxPixels
import io.github.xjogger.fakekomga115.computeBubbleWorkingSampleSize
import io.github.xjogger.fakekomga115.dispatchBubbleBackdropLongPress
import io.github.xjogger.fakekomga115.isBubbleWorkingWithinBudget
import io.github.xjogger.fakekomga115.resolveBubbleUnavailableReason
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.data.PageSize
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.model.BubbleDisplayStyle
import io.github.xjogger.fakekomga115.reader.model.BubbleTriggerMode
import io.github.xjogger.fakekomga115.reader.model.ReaderBubbleConfig
import io.github.xjogger.fakekomga115.reader.viewer.RetainedBitmap
import io.github.xjogger.fakekomga115.reader.viewer.ViewerStripTileSlice
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import java.io.ByteArrayInputStream
import java.io.InputStream
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class BubbleDetectionCoordinatorTest {

    private val testBook = ReaderBook(
        id = "book-1",
        seriesId = "series-1",
        title = "Test Volume",
        numberLabel = "1",
        resumePage = 1,
    )

    private val testPage = ReaderPage(
        number = 1,
        initialSize = PageSize(1000, 1500),
    )

    private val bubbleA = BubbleCandidate(100f, 100f, 200f, 160f, 0.92f, BubbleKind.NORMAL_LIGHT)
    private val bubbleB = BubbleCandidate(600f, 120f, 220f, 180f, 0.88f, BubbleKind.NORMAL_LIGHT)
    private val bubbleC = BubbleCandidate(300f, 800f, 260f, 200f, 0.85f, BubbleKind.INVERTED_DARK)

    @After
    fun tearDown() {
        BubbleDetectorRegistry.resetToBuiltin()
        BubbleDetectorNative.resetTestOverrides()
    }

    private fun makeDisplayBitmap(color: Int = Color.WHITE): RetainedBitmap {
        val bmp = Bitmap.createBitmap(200, 300, Bitmap.Config.ARGB_8888).apply {
            eraseColor(color)
        }
        return RetainedBitmap(bmp)
    }

    private fun makeHit(
        effectiveX: Float,
        effectiveY: Float,
        displayBitmap: RetainedBitmap?,
        zoomRatio: Float = 1f,
        pageNumber: Int = 1,
    ): BubbleTapHit = BubbleTapHit(
        book = testBook,
        page = if (pageNumber == 1) testPage else ReaderPage(pageNumber, PageSize(1000, 1500)),
        slotKey = BubblePageSlotKey(
            bookId = testBook.id,
            pageNumber = pageNumber,
            half = PageHalf.FULL,
            cropBorders = false,
            rotation = 0,
            effectiveW = 1000,
            effectiveH = 1500,
        ),
        effectiveX = effectiveX,
        effectiveY = effectiveY,
        // 1:1 rendered scale at density=2 => 6dp border tolerance = 12 effective px.
        contentRectPx = RectF(0f, 0f, 1000f, 1500f),
        viewportWidthPx = 1080,
        viewportHeightPx = 1920,
        density = 2f,
        safeInsetsPx = Rect(0, 64, 0, 48),
        currentZoomRatio = zoomRatio,
        displayBitmap = displayBitmap,
    )

    private class FakeProvider(
        override val id: String = "fake-cv",
        override val version: String = "1",
        val onDetectPage: (
            roi: Rect?,
            maxWorkingSide: Int,
        ) -> List<BubbleCandidate>? = { _, _ -> emptyList() },
        val onDetectLocal: (
            tapX: Float,
            tapY: Float,
            maxWorkingSide: Int,
        ) -> BubbleCandidate? = { _, _, _ -> null },
    ) : BubbleDetectorProvider {
        val pageCalls = AtomicInteger(0)
        val localCalls = AtomicInteger(0)
        @Volatile var lastMaxWorkingSide: Int = -1

        override fun detectPage(
            bitmap: Bitmap,
            logicalWidth: Float,
            logicalHeight: Float,
            roi: Rect?,
            maxWorkingSide: Int,
            readingDirection: BubbleReadingDirection,
            invertLuma: Boolean,
            jobEpoch: Int,
        ): List<BubbleCandidate>? {
            pageCalls.incrementAndGet()
            lastMaxWorkingSide = maxWorkingSide
            return onDetectPage(roi, maxWorkingSide)
        }

        override fun detectLocal(
            bitmap: Bitmap,
            logicalWidth: Float,
            logicalHeight: Float,
            tapX: Float,
            tapY: Float,
            maxWorkingSide: Int,
            invertLuma: Boolean,
            jobEpoch: Int,
        ): BubbleCandidate? {
            localCalls.incrementAndGet()
            lastMaxWorkingSide = maxWorkingSide
            return onDetectLocal(tapX, tapY, maxWorkingSide)
        }
    }

    @Test
    fun disabledStateHudAndManualZoomPassThrough100PercentWithZeroDetection() = runBlocking {
        val provider = FakeProvider(onDetectPage = { _, _ -> listOf(bubbleA) })
        val display = makeDisplayBitmap()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                detectorProvider = { provider },
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )
            val controller = BubbleSessionController(coordinator, scope)

            val hitOnBubble = makeHit(200f, 180f, display)
            // 1. Disabled config: 100% pass-through.
            assertFalse(controller.onSingleTap(hitOnBubble, ReaderBubbleConfig(enabled = false), hudVisible = false))
            assertFalse(controller.onLongPress(hitOnBubble, ReaderBubbleConfig(enabled = false, triggerMode = BubbleTriggerMode.LONG_PRESS_BUBBLE)))
            assertEquals(0, provider.pageCalls.get())
            assertNull(controller.popupState.value)

            // 2. HUD visible: 100% pass-through.
            val enabledTap = ReaderBubbleConfig(enabled = true, triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED)
            assertFalse(controller.onSingleTap(hitOnBubble, enabledTap, hudVisible = true))
            assertEquals(0, provider.pageCalls.get())

            // 3. Already zoomed >= 1.65x: 100% pass-through.
            assertFalse(controller.onSingleTap(makeHit(200f, 180f, display, zoomRatio = 1.65f), enabledTap, hudVisible = false))
            assertEquals(0, provider.pageCalls.get())
        } finally {
            scope.cancel()
            display.releaseOwner()
        }
    }

    @Test
    fun enabledTapModeInterceptsBubbleWithin6DpAppliesColorizeHookAndPassesThroughMiss() = runBlocking {
        val provider = FakeProvider(
            onDetectPage = { roi, _ ->
                if (roi != null) listOf(bubbleA) else listOf(bubbleB, bubbleA, bubbleC)
            },
        )
        val display = makeDisplayBitmap(Color.WHITE)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val colorizedCount = AtomicInteger(0)
        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                detectorProvider = { provider },
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
                colorizeCropBitmap = { bmp ->
                    colorizedCount.incrementAndGet()
                    // Tint top-left pixel to prove hook executed BEFORE state emission.
                    bmp.setPixel(0, 0, Color.CYAN)
                },
            )
            val controller = BubbleSessionController(coordinator, scope)
            val config = ReaderBubbleConfig(
                enabled = true,
                triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED,
                displayStyle = BubbleDisplayStyle.CLASSIC_CARD,
            )

            // Blank area tap misses -> passes through (false).
            assertFalse(controller.onSingleTap(makeHit(50f, 1400f, display), config, hudVisible = false))
            assertNull(controller.popupState.value)

            // 10px outside right edge of bubbleA (x=300..310); tolerance = 6dp * density 2 = 12px -> HITS!
            assertTrue(controller.onSingleTap(makeHit(310f, 180f, display), config, hudVisible = false))
            controller.awaitPendingJobsForTest()

            val state = controller.popupState.value
            assertNotNull(state)
            assertEquals(3, state!!.bubbles.size)
            assertEquals(bubbleA, state.currentBubble)
            assertEquals(1, state.currentIndex)
            assertFalse(state.localOnly)
            assertNotNull(state.cropBitmap)
            assertEquals(Color.CYAN, state.cropBitmap!!.getPixel(0, 0))
            assertTrue(colorizedCount.get() >= 1)

            // Second tap after closing hits LRU cache with zero extra CV provider calls.
            val callsAfterRefine = provider.pageCalls.get()
            controller.dismiss()
            assertTrue(controller.onSingleTap(makeHit(650f, 200f, display), config, hudVisible = false))
            assertEquals(callsAfterRefine, provider.pageCalls.get())
            assertEquals(bubbleB, controller.popupState.value?.currentBubble)
        } finally {
            scope.cancel()
            display.releaseOwner()
        }
    }

    @Test
    fun openPopupDismissesDeterministicallyOnAnySingleTapInBothStylesAndAllowsLongPressDirectSwitch() = runBlocking {
        val provider = FakeProvider(onDetectPage = { _, _ -> listOf(bubbleA, bubbleB, bubbleC) })
        val display = makeDisplayBitmap()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                detectorProvider = { provider },
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )
            val controller = BubbleSessionController(coordinator, scope)

            // 1. NATURAL_STICKER mode: tapping ANOTHER bubble OR blank space while open unconditionally dismisses and consumes tap!
            val stickerTapConfig = ReaderBubbleConfig(
                enabled = true,
                triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED,
                displayStyle = BubbleDisplayStyle.NATURAL_STICKER,
            )
            assertTrue(controller.onSingleTap(makeHit(150f, 150f, display), stickerTapConfig, hudVisible = false))
            controller.awaitPendingJobsForTest()
            assertEquals(bubbleA, controller.popupState.value?.currentBubble)

            // Single tap directly on bubbleB while open MUST dismiss (1A deterministic dismiss, never switch!).
            assertTrue(controller.onSingleTap(makeHit(700f, 200f, display), stickerTapConfig, hudVisible = false))
            assertNull("1A: single tap on another bubble while sticker is open must dismiss", controller.popupState.value)

            // Re-open and tap blank space -> dismiss & return true (no accidental page turn).
            assertTrue(controller.onSingleTap(makeHit(150f, 150f, display), stickerTapConfig, hudVisible = false))
            assertNotNull(controller.popupState.value)
            assertTrue(controller.onSingleTap(makeHit(20f, 1450f, display), stickerTapConfig, hudVisible = false))
            assertNull(controller.popupState.value)

            // 2. CLASSIC_CARD mode: tapping outside card (even on another bubble) also unconditionally dismisses!
            val classicTapConfig = stickerTapConfig.copy(displayStyle = BubbleDisplayStyle.CLASSIC_CARD)
            assertTrue(controller.onSingleTap(makeHit(150f, 150f, display), classicTapConfig, hudVisible = false))
            controller.awaitPendingJobsForTest()
            assertEquals(bubbleA, controller.popupState.value?.currentBubble)
            assertTrue(controller.onSingleTap(makeHit(700f, 200f, display), classicTapConfig, hudVisible = false))
            assertNull("1A: single tap outside classic card must dismiss unconditionally", controller.popupState.value)

            // 3. LONG_PRESS_BUBBLE mode: long-pressing another genuine bubble while open allows 1-step direct switch!
            val longPressSticker = ReaderBubbleConfig(
                enabled = true,
                triggerMode = BubbleTriggerMode.LONG_PRESS_BUBBLE,
                displayStyle = BubbleDisplayStyle.NATURAL_STICKER,
            )
            assertTrue(controller.onLongPress(makeHit(150f, 150f, display), longPressSticker))
            assertEquals(bubbleA, controller.popupState.value?.currentBubble)
            assertTrue(controller.onLongPress(makeHit(700f, 200f, display), longPressSticker))
            assertEquals(bubbleB, controller.popupState.value?.currentBubble)
            // Single tap still unconditionally dismisses!
            assertTrue(controller.onSingleTap(makeHit(150f, 150f, display), longPressSticker, hudVisible = false))
            assertNull(controller.popupState.value)
        } finally {
            scope.cancel()
            display.releaseOwner()
        }
    }

    @Test
    fun longPressModePassesThroughSingleTapAndBlankLongPressWhileOpeningOnBubble() = runBlocking {
        val syntheticFallback = BubbleCandidate(10f, 1300f, 120f, 100f, 0.20f, BubbleKind.BOX_NARRATION)
        val provider = FakeProvider(
            onDetectPage = { _, _ -> listOf(bubbleA) },
            onDetectLocal = { tapX, tapY, _ ->
                if (tapY > 1200f) syntheticFallback else bubbleA
            },
        )
        val display = makeDisplayBitmap()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                detectorProvider = { provider },
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )
            val controller = BubbleSessionController(coordinator, scope)
            val longPressConfig = ReaderBubbleConfig(enabled = true, triggerMode = BubbleTriggerMode.LONG_PRESS_BUBBLE)

            // Single tap passes through in LONG_PRESS_BUBBLE mode.
            assertFalse(controller.onSingleTap(makeHit(180f, 160f, display), longPressConfig, hudVisible = false))
            assertNull(controller.popupState.value)

            // Long press on blank area (only synthetic 0.20 fallback) passes through to page menu.
            assertFalse(controller.onLongPress(makeHit(40f, 1350f, display), longPressConfig))
            assertNull(controller.popupState.value)

            // Long press on genuine bubble opens magnifier.
            assertTrue(controller.onLongPress(makeHit(180f, 160f, display), longPressConfig))
            controller.awaitPendingJobsForTest()
            assertEquals(BubbleTriggerMode.LONG_PRESS_BUBBLE, controller.popupState.value?.triggerMode)
            assertEquals(bubbleA, controller.popupState.value?.currentBubble)
        } finally {
            scope.cancel()
            display.releaseOwner()
        }
    }

    @Test
    fun stepBubbleAndVolumeKeysClampStrictlyAtFirstAndLastBubbleWithoutPageTurn() = runBlocking {
        val provider = FakeProvider(onDetectPage = { _, _ -> listOf(bubbleA, bubbleB, bubbleC) })
        val display = makeDisplayBitmap()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                detectorProvider = { provider },
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )
            val controller = BubbleSessionController(coordinator, scope)
            val config = ReaderBubbleConfig(enabled = true, triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED)

            // When closed, stepBubble returns false so volume keys continue turning pages normally.
            assertFalse(controller.stepBubble(1))

            assertTrue(controller.onSingleTap(makeHit(700f, 200f, display), config, hudVisible = false))
            controller.awaitPendingJobsForTest()
            assertEquals(1, controller.popupState.value?.currentIndex)

            // Step backward to 0 and clamp at 0 (no wrap-around, consumes key!).
            assertTrue(controller.stepBubble(-1))
            assertEquals(0, controller.popupState.value?.currentIndex)
            assertFalse(controller.popupState.value!!.canStepPrevious)
            assertTrue(controller.stepBubble(-1))
            assertEquals(0, controller.popupState.value?.currentIndex)

            // Step forward to lastIndex (2) and clamp at 2 (no cross-page turn!).
            assertTrue(controller.stepBubble(1))
            assertEquals(1, controller.popupState.value?.currentIndex)
            assertTrue(controller.stepBubble(1))
            assertEquals(2, controller.popupState.value?.currentIndex)
            assertFalse(controller.popupState.value!!.canStepNext)
            assertTrue(controller.stepBubble(1))
            assertEquals(2, controller.popupState.value?.currentIndex)

            // Toggle Auto <-> 2.5x zoom mode.
            assertTrue(controller.popupState.value!!.isAutoZoom)
            controller.toggleZoomMode()
            assertFalse(controller.popupState.value!!.isAutoZoom)
            assertEquals(2.5f, controller.popupState.value!!.activeZoom, 1e-4f)
            controller.toggleZoomMode()
            assertTrue(controller.popupState.value!!.isAutoZoom)
        } finally {
            scope.cancel()
            display.releaseOwner()
        }
    }

    @Test
    fun spiRegistryRegistersUnregistersAndFallsBackToClassicCv() {
        assertEquals(BubbleDetectorRegistry.BUILTIN_ID, BubbleDetectorRegistry.active().id)

        val customA = FakeProvider(id = "custom-a", version = "1.0")
        val customB = FakeProvider(id = "custom-b", version = "2.5")

        val unregisterA = BubbleDetectorRegistry.register(customA)
        assertSame(customA, BubbleDetectorRegistry.active())

        val unregisterB = BubbleDetectorRegistry.register(customB)
        assertSame(customB, BubbleDetectorRegistry.active())

        unregisterB()
        assertSame(customA, BubbleDetectorRegistry.active())

        unregisterA()
        assertEquals(BubbleDetectorRegistry.BUILTIN_ID, BubbleDetectorRegistry.active().id)
        assertSame(BubbleDetectorRegistry.builtin, BubbleDetectorRegistry.active())
    }

    @Test
    fun standard4GiBHardwareGateDisablesSub3686MiBAndLowRamWhilePreservingEink512MiB() = runBlocking {
        // 1. Standard edition (< 3686 MiB) -> DISABLED_INSUFFICIENT_RAM (enabled=false)
        val sub4Gb = BubbleRuntimeBudget.resolve(
            totalMemBytes = 3685L * 1024L * 1024L,
            isLowRamDevice = false,
            einkMode = false,
        )
        assertEquals(BubbleBudgetTier.DISABLED_INSUFFICIENT_RAM, sub4Gb.tier)
        assertFalse(sub4Gb.enabled)
        assertEquals(0, sub4Gb.maxWorkingSide)

        // 2. Standard edition (== 3686 MiB && !isLowRamDevice) -> STANDARD (enabled=true)
        val ok4Gb = BubbleRuntimeBudget.resolve(
            totalMemBytes = 3686L * 1024L * 1024L,
            isLowRamDevice = false,
            einkMode = false,
        )
        assertEquals(BubbleBudgetTier.STANDARD, ok4Gb.tier)
        assertTrue(ok4Gb.enabled)
        assertEquals(960, ok4Gb.maxWorkingSide)

        // 3. Standard edition with isLowRamDevice=true even at 6 GiB -> DISABLED_INSUFFICIENT_RAM
        val lowRamFlagStd = BubbleRuntimeBudget.resolve(
            totalMemBytes = 6L * 1024L * 1024L * 1024L,
            isLowRamDevice = true,
            einkMode = false,
        )
        assertEquals(BubbleBudgetTier.DISABLED_INSUFFICIENT_RAM, lowRamFlagStd.tier)
        assertFalse(lowRamFlagStd.enabled)

        // 4. E-ink edition preserves >= 512 MiB zero-model lightweight bubble magnifier (zero regression!)
        val eink512 = BubbleRuntimeBudget.resolve(
            totalMemBytes = 512L * 1024L * 1024L,
            isLowRamDevice = true,
            einkMode = true,
        )
        assertEquals(BubbleBudgetTier.EINK_ON_DEMAND, eink512.tier)
        assertTrue(eink512.enabled)
        assertEquals(768, eink512.maxWorkingSide)
        assertFalse(eink512.allowBackgroundPrescan)

        val einkBelow512 = BubbleRuntimeBudget.resolve(
            totalMemBytes = 511L * 1024L * 1024L,
            isLowRamDevice = true,
            einkMode = true,
        )
        assertEquals(BubbleBudgetTier.DISABLED_INSUFFICIENT_RAM, einkBelow512.tier)
        assertFalse(einkBelow512.enabled)

        // 5. Sub-4GiB standard coordinator is circuit-broken on init, makes 0 CV/disk calls, and emits 4GB UI reason.
        assertEquals(
            BubbleDetectionCoordinator.MSG_INSUFFICIENT_RAM_STANDARD,
            resolveBubbleUnavailableReason(einkMode = false, tier = sub4Gb.tier),
        )
        assertNull(resolveBubbleUnavailableReason(einkMode = false, tier = ok4Gb.tier))
        assertNull(resolveBubbleUnavailableReason(einkMode = true, tier = eink512.tier))

        val openCachedCalls = AtomicInteger(0)
        val toasts = mutableListOf<String>()
        val provider = FakeProvider(onDetectPage = { _, _ -> listOf(bubbleA) })
        val display = makeDisplayBitmap()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ ->
                    openCachedCalls.incrementAndGet()
                    ByteArrayInputStream(byteArrayOf(1, 2, 3))
                },
                budget = sub4Gb,
                detectorProvider = { provider },
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
                einkMode = false,
                onCircuitBreakerTripped = { toasts.add(it) },
            )
            val controller = BubbleSessionController(coordinator, scope)
            val config = ReaderBubbleConfig(enabled = true, triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED)

            assertTrue(controller.isCircuitBroken)
            assertFalse(controller.onSingleTap(makeHit(180f, 160f, display), config, hudVisible = false))
            assertEquals(0, provider.pageCalls.get())
            assertEquals(0, openCachedCalls.get())
            assertNull(controller.popupState.value)
            assertEquals(listOf(BubbleDetectionCoordinator.MSG_INSUFFICIENT_RAM_STANDARD), toasts)
        } finally {
            scope.cancel()
            display.releaseOwner()
        }
    }

    @Test
    fun insufficientRamAndOomOrLinkageErrorTripSessionCircuitBreakerWithoutCrash() = runBlocking {
        val display = makeDisplayBitmap()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val config = ReaderBubbleConfig(enabled = true, triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED)
        try {
            // Case 1: < 512MB RAM auto-disables and fires toast once on tap attempt.
            val ramToasts = mutableListOf<String>()
            val lowBudget = BubbleRuntimeBudget.resolve(
                totalMemBytes = 384L * 1024L * 1024L,
                isLowRamDevice = true,
                einkMode = false,
            )
            assertFalse(lowBudget.enabled)
            val ramCoord = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = lowBudget,
                onCircuitBreakerTripped = { ramToasts.add(it) },
            )
            val ramCtrl = BubbleSessionController(ramCoord, scope)
            assertTrue(ramCtrl.isCircuitBroken)
            assertFalse(ramCtrl.onSingleTap(makeHit(180f, 160f, display), config, hudVisible = false))
            assertFalse(ramCtrl.onSingleTap(makeHit(180f, 160f, display), config, hudVisible = false))
            assertEquals(1, ramToasts.size)

            // Case 2: Runtime OutOfMemoryError trips circuit breaker cleanly.
            val oomToasts = mutableListOf<String>()
            val oomProvider = FakeProvider(onDetectPage = { _, _ -> throw OutOfMemoryError("simulated OOM") })
            val oomCoord = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                detectorProvider = { oomProvider },
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
                onCircuitBreakerTripped = { oomToasts.add(it) },
            )
            val oomCtrl = BubbleSessionController(oomCoord, scope)
            assertFalse(oomCtrl.onSingleTap(makeHit(180f, 160f, display), config, hudVisible = false))
            assertTrue(oomCtrl.isCircuitBroken)
            assertNull(oomCtrl.popupState.value)
            assertEquals(1, oomToasts.size)
            // Subsequent tap does NOT invoke provider again.
            val callsBefore = oomProvider.pageCalls.get()
            assertFalse(oomCtrl.onSingleTap(makeHit(180f, 160f, display), config, hudVisible = false))
            assertEquals(callsBefore, oomProvider.pageCalls.get())

            // Case 3: Runtime LinkageError during refinement trips circuit breaker, releases UNet arena, and auto-closes open popup.
            val arenaReleases = AtomicInteger(0)
            BubbleDetectorNative.releaseMicroUNetArenaOverrideForTest = { arenaReleases.incrementAndGet() }
            val linkToasts = mutableListOf<String>()
            val linkProvider = FakeProvider(
                onDetectPage = { roi, _ ->
                    if (roi != null) listOf(bubbleA) else throw UnsatisfiedLinkError("missing symbol")
                },
            )
            val linkCoord = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                detectorProvider = { linkProvider },
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
                onCircuitBreakerTripped = { linkToasts.add(it) },
            )
            val linkCtrl = BubbleSessionController(linkCoord, scope)
            val classicConfig = config.copy(displayStyle = BubbleDisplayStyle.CLASSIC_CARD)
            linkCtrl.onSingleTap(makeHit(180f, 160f, display), classicConfig, hudVisible = false)
            linkCtrl.awaitPendingJobsForTest()
            assertTrue(linkCtrl.isCircuitBroken)
            assertNull(linkCtrl.popupState.value)
            assertEquals(1, linkToasts.size)
            assertTrue("tripCircuitBreaker must call BubbleDetectorNative.releaseMicroUNetArena()", arenaReleases.get() >= 1)
        } finally {
            scope.cancel()
            display.releaseOwner()
        }
    }

    @Test
    fun openCachedOnlyUpgradesCropToHighResWithColorizeHookAndHandlesCacheMiss() = runBlocking {
        val provider = FakeProvider(onDetectPage = { _, _ -> listOf(bubbleA) })
        val display = makeDisplayBitmap(Color.LTGRAY)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val openCachedCalls = AtomicInteger(0)
        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ ->
                    openCachedCalls.incrementAndGet()
                    ByteArrayInputStream(byteArrayOf(0x42))
                },
                budget = BubbleRuntimeBudget.STANDARD,
                detectorProvider = { provider },
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
                decodeRegionCrop = { _: InputStream, region: Rect, _, _, targetW: Int, targetH: Int ->
                    assertFalse(region.isEmpty)
                    Bitmap.createBitmap(targetW, targetH, Bitmap.Config.ARGB_8888).apply {
                        eraseColor(Color.YELLOW)
                    }
                },
                colorizeCropBitmap = { bmp ->
                    bmp.setPixel(0, 0, Color.MAGENTA)
                },
            )
            val controller = BubbleSessionController(coordinator, scope)
            val config = ReaderBubbleConfig(enabled = true, triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED)

            assertTrue(controller.onSingleTap(makeHit(180f, 160f, display), config, hudVisible = false))
            controller.awaitPendingJobsForTest()

            val state = controller.popupState.value
            assertNotNull(state)
            assertEquals(1, openCachedCalls.get())
            assertTrue(state!!.isHighResCrop)
            assertNotNull(state.cropBitmap)
            assertEquals(Color.MAGENTA, state.cropBitmap!!.getPixel(0, 0))
            assertEquals(Color.YELLOW, state.cropBitmap!!.getPixel(1, 0))
        } finally {
            scope.cancel()
            display.releaseOwner()
        }
    }

    @Test
    fun nativeBridgeBumpsEpochSafelyUnpacksCandidatesAndDegradesWithoutSo() {
        val bmp = Bitmap.createBitmap(32, 32, Bitmap.Config.ARGB_8888)
        try {
            // Missing .so on pure JVM must degrade safely to null instead of throwing.
            BubbleDetectorNative.nativeAvailableOverrideForTest = false
            assertNull(BubbleDetectorNative.detectPage(bmp, 32f, 32f))
            assertNull(BubbleDetectorNative.detectLocal(bmp, 32f, 32f, 16f, 16f))

            // Advancing activeEpoch cancels prior jobEpoch immediately.
            val oldEpoch = BubbleDetectorNative.activeEpoch
            val newEpoch = BubbleDetectorNative.bumpEpoch()
            assertTrue(newEpoch > oldEpoch)
            assertTrue(BubbleDetectorNative.isEpochCancelled(oldEpoch))
            assertFalse(BubbleDetectorNative.isEpochCancelled(newEpoch))

            var overrideCalled = false
            BubbleDetectorNative.detectPageOverrideForTest = { _, _, _, _, _, _, _, _ ->
                overrideCalled = true
                listOf(bubbleA)
            }
            // Cancelled epoch short-circuits before calling native/override.
            assertNull(BubbleDetectorNative.detectPage(bmp, 32f, 32f, jobEpoch = oldEpoch))
            assertFalse(overrideCalled)
            // Current epoch runs normally.
            assertEquals(listOf(bubbleA), BubbleDetectorNative.detectPage(bmp, 32f, 32f, jobEpoch = newEpoch))
            assertTrue(overrideCalled)

            // Unpacking filters invalid/NaN/zero-sized records and maps all 3 BubbleKinds.
            val unpacked = BubbleDetectorNative.unpackCandidates(
                floatArrayOf(
                    10f, 20f, 100f, 80f, 0.9f, 0f,
                    50f, 60f, 120f, 90f, 0.8f, 1f,
                    70f, 80f, 140f, 100f, 0.7f, 2f,
                    Float.NaN, 0f, 50f, 50f, 0.5f, 0f,
                    0f, 0f, 0f, 50f, 0.5f, 0f,
                ),
            )
            assertEquals(3, unpacked.size)
            assertEquals(BubbleKind.NORMAL_LIGHT, unpacked[0].kind)
            assertEquals(BubbleKind.INVERTED_DARK, unpacked[1].kind)
            assertEquals(BubbleKind.BOX_NARRATION, unpacked[2].kind)
        } finally {
            bmp.recycle()
        }
    }

    @Test
    fun computeBubbleWorkingSampleSizePreservesTallStripShortSideAndCapsTotalPixels() {
        // Tall webtoon strip 800x16000 (standard maxSide=960): short-side + 4M px cap -> sample=2 (400x8000 = 3.2M px).
        val sample800x16k = computeBubbleWorkingSampleSize(800, 16_000, 960)
        assertEquals(2, sample800x16k)
        assertEquals(400, 800 / sample800x16k)
        assertTrue((800L / sample800x16k) * (16_000L / sample800x16k) <= 4_194_304L)

        // Tall webtoon strip 720x25000 (standard maxSide=960): sample=4 (180x6250 = 1.125M px), not crushed to 45px wide.
        val sample720x25kStd = computeBubbleWorkingSampleSize(720, 25_000, 960)
        assertEquals(4, sample720x25kStd)
        assertEquals(180, 720 / sample720x25kStd)
        assertTrue((720L / sample720x25kStd) * (25_000L / sample720x25kStd) <= 4_194_304L)

        // Tall webtoon strip 720x25000 (Low-RAM maxSide=256): 512K px cap -> sample=8 (90x3125 = 281K px), not 11px wide.
        val sample720x25kLowRam = computeBubbleWorkingSampleSize(720, 25_000, 256)
        assertEquals(8, sample720x25kLowRam)
        assertEquals(90, 720 / sample720x25kLowRam)
        assertTrue((720L / sample720x25kLowRam) * (25_000L / sample720x25kLowRam) <= 524_288L)

        // Regular single page 1600x2400 keeps exact original long-side downsampling behavior.
        assertEquals(2, computeBubbleWorkingSampleSize(1600, 2400, 960))
        assertEquals(8, computeBubbleWorkingSampleSize(1600, 2400, 256))

        // Extreme tall strip 800x120000 is bounded by 4M px cap to prevent OOM.
        val sampleExtreme = computeBubbleWorkingSampleSize(800, 120_000, 960)
        assertEquals(8, sampleExtreme)
        assertTrue((800L / sampleExtreme) * (120_000L / sampleExtreme) <= 4_194_304L)
    }

    @Test
    fun computeBubbleWorkingSampleSizeGuardsExtremeNarrowStripsAgainstZeroWidthAndChecksBudget() {
        assertEquals(524_288L, bubbleWorkingMaxPixels(256))
        assertEquals(4_194_304L, bubbleWorkingMaxPixels(960))

        // Extreme narrow tall strip 16x20_000_000 (Low-RAM maxSide=256): must stop at sample=16 (never 32 -> 0 width)
        // and fail the pixel budget check so decodeCachedWorkingBitmap safely skips decoding.
        val sample16x20M = computeBubbleWorkingSampleSize(16, 20_000_000, 256)
        assertTrue(sample16x20M <= minOf(16, 20_000_000))
        assertEquals(16, sample16x20M)
        assertTrue(16 / sample16x20M >= 1)
        assertFalse(isBubbleWorkingWithinBudget(16, 20_000_000, sample16x20M, 256))

        // Extreme narrow tall strip 16x100_000_000 (standard maxSide=960): stops at sample=16, still exceeds 4M px budget.
        val sample16x100M = computeBubbleWorkingSampleSize(16, 100_000_000, 960)
        assertTrue(sample16x100M <= minOf(16, 100_000_000))
        assertEquals(16, sample16x100M)
        assertTrue(16 / sample16x100M >= 1)
        assertFalse(isBubbleWorkingWithinBudget(16, 100_000_000, sample16x100M, 960))

        // Narrow tall strip 16x100_000 (Low-RAM maxSide=256): sample=2 keeps width/sample=8 >= 1 and fits 512K px budget.
        val sample16x100k = computeBubbleWorkingSampleSize(16, 100_000, 256)
        assertTrue(sample16x100k <= minOf(16, 100_000))
        assertEquals(2, sample16x100k)
        assertTrue(16 / sample16x100k >= 1)
        assertTrue(isBubbleWorkingWithinBudget(16, 100_000, sample16x100k, 256))

        // Extreme wide thin strip 20_000_000x16 (Low-RAM maxSide=256): height/sample stays >= 1 and budget rejects it.
        val sample20Mx16 = computeBubbleWorkingSampleSize(20_000_000, 16, 256)
        assertTrue(sample20Mx16 <= minOf(20_000_000, 16))
        assertEquals(16, sample20Mx16)
        assertTrue(16 / sample20Mx16 >= 1)
        assertFalse(isBubbleWorkingWithinBudget(20_000_000, 16, sample20Mx16, 256))

        // Normal tall webtoon strip 800x20_000 stays within budget for both standard and Low-RAM tiers.
        val sampleNormalStd = computeBubbleWorkingSampleSize(800, 20_000, 960)
        assertTrue(sampleNormalStd <= minOf(800, 20_000))
        assertTrue(800 / sampleNormalStd >= 1)
        assertTrue(isBubbleWorkingWithinBudget(800, 20_000, sampleNormalStd, 960))

        val sampleNormalLowRam = computeBubbleWorkingSampleSize(800, 20_000, 256)
        assertTrue(sampleNormalLowRam <= minOf(800, 20_000))
        assertTrue(800 / sampleNormalLowRam >= 1)
        assertTrue(isBubbleWorkingWithinBudget(800, 20_000, sampleNormalLowRam, 256))
    }

    @Test
    fun revP2_4RefineChangedBubbleRefreshesGeometryAndHdCropInsteadOfDropping() = runBlocking {
        // Initial fast ROI returns a smaller unmerged box; full-page refine returns a wider merged box.
        val initialSmall = BubbleCandidate(110f, 110f, 180f, 140f, 0.85f, BubbleKind.NORMAL_LIGHT)
        val refinedMerged = BubbleCandidate(90f, 90f, 240f, 190f, 0.96f, BubbleKind.NORMAL_LIGHT)
        val decodeCount = AtomicInteger(0)
        val refineGate = CountDownLatch(1)
        val provider = FakeProvider(
            onDetectPage = { roi, _ ->
                if (roi != null) {
                    listOf(initialSmall)
                } else {
                    refineGate.await(5, TimeUnit.SECONDS)
                    listOf(refinedMerged, bubbleB)
                }
            },
        )
        val display = makeDisplayBitmap(Color.WHITE)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> ByteArrayInputStream(byteArrayOf(0x42)) },
                budget = BubbleRuntimeBudget.STANDARD,
                detectorProvider = { provider },
                workerDispatcher = Dispatchers.Default,
                ioDispatcher = Dispatchers.Default,
                decodeRegionCrop = { _: InputStream, region: Rect, _, _, targetW: Int, targetH: Int ->
                    val call = decodeCount.incrementAndGet()
                    Bitmap.createBitmap(targetW, targetH, Bitmap.Config.ARGB_8888).apply {
                        eraseColor(if (region.width() >= 220) Color.GREEN else Color.YELLOW)
                    }
                },
            )
            val controller = BubbleSessionController(coordinator, scope)
            val config = ReaderBubbleConfig(
                enabled = true,
                triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED,
                displayStyle = BubbleDisplayStyle.CLASSIC_CARD,
            )

            assertTrue(controller.onSingleTap(makeHit(180f, 160f, display), config, hudVisible = false))
            assertEquals(initialSmall, controller.popupState.value?.currentBubble)

            // Let full-page refinement complete with a changed/merged box.
            refineGate.countDown()
            controller.awaitPendingJobsForTest()

            val finalState = controller.popupState.value
            assertNotNull(finalState)
            assertEquals("Refined bubble box must replace initial small ROI box", refinedMerged, finalState!!.currentBubble)
            assertFalse("isRefining must settle to false", finalState.isRefining)
            assertTrue("HD crop must be refreshed for the refined bubble box (not dropped/recycled)", finalState.isHighResCrop)
            assertNotNull(finalState.cropBitmap)
            assertFalse(finalState.cropBitmap!!.isRecycled)
            assertEquals("Refreshed HD crop must decode the wider refined bubble region", Color.GREEN, finalState.cropBitmap!!.getPixel(0, 0))
            assertTrue("Expected HD decode for refined bubble", decodeCount.get() >= 1)
        } finally {
            refineGate.countDown()
            scope.cancel()
            display.releaseOwner()
        }
    }

    @Test
    fun revP2_4OpenPopupSiblingPageCacheMissCancelsRefineAndBumpsEpochBeforeFastRoi() = runBlocking {
        val refineStarted = CountDownLatch(1)
        val releaseRefine = CountDownLatch(1)
        val refineFinished = CountDownLatch(1)
        val refineEpochRef = AtomicInteger(-1)
        val siblingFastRoiEpochRef = AtomicInteger(-1)
        val refineSawCancel = AtomicBoolean(false)

        val siblingBubble = BubbleCandidate(400f, 300f, 220f, 180f, 0.93f, BubbleKind.NORMAL_LIGHT)
        val epochAwareProvider = object : BubbleDetectorProvider {
            override val id: String = "epoch-probe"
            override val version: String = "1"
            override fun detectPage(
                bitmap: Bitmap,
                logicalWidth: Float,
                logicalHeight: Float,
                roi: Rect?,
                maxWorkingSide: Int,
                readingDirection: BubbleReadingDirection,
                invertLuma: Boolean,
                jobEpoch: Int,
            ): List<BubbleCandidate>? {
                val isPage2 = bitmap.getPixel(0, 0) == Color.LTGRAY
                return if (roi == null && !isPage2) {
                    // Full-page refinement for page 1
                    try {
                        refineEpochRef.set(jobEpoch)
                        refineStarted.countDown()
                        releaseRefine.await(5, TimeUnit.SECONDS)
                        if (BubbleDetectorNative.isEpochCancelled(jobEpoch)) {
                            refineSawCancel.set(true)
                            return null
                        }
                        listOf(bubbleA, bubbleB)
                    } finally {
                        refineFinished.countDown()
                    }
                } else if (roi != null && isPage2) {
                    // Fast ROI for sibling page 2
                    siblingFastRoiEpochRef.set(jobEpoch)
                    listOf(siblingBubble)
                } else if (roi == null) {
                    // Full-page refinement for page 2
                    listOf(siblingBubble)
                } else {
                    // Fast ROI for page 1
                    listOf(bubbleA)
                }
            }

            override fun detectLocal(
                bitmap: Bitmap,
                logicalWidth: Float,
                logicalHeight: Float,
                tapX: Float,
                tapY: Float,
                maxWorkingSide: Int,
                invertLuma: Boolean,
                jobEpoch: Int,
            ): BubbleCandidate? = null
        }

        val display1 = makeDisplayBitmap(Color.WHITE)
        val display2 = makeDisplayBitmap(Color.LTGRAY)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                detectorProvider = { epochAwareProvider },
                workerDispatcher = Dispatchers.Default,
                ioDispatcher = Dispatchers.Default,
            )
            val controller = BubbleSessionController(coordinator, scope)
            val config = ReaderBubbleConfig(
                enabled = true,
                triggerMode = BubbleTriggerMode.LONG_PRESS_BUBBLE,
                displayStyle = BubbleDisplayStyle.CLASSIC_CARD,
            )

            // Open popup on page 1 -> spawns background refineJob.
            assertTrue(controller.onLongPress(makeHit(180f, 160f, display1, pageNumber = 1), config))
            assertTrue("Expected page 1 refineJob to enter detectFullPage", refineStarted.await(5, TimeUnit.SECONDS))
            val page1RefineEpoch = refineEpochRef.get()
            assertTrue(page1RefineEpoch > 0)

            // While page 1 refineJob is still in flight, long-press sibling page 2 (cache miss).
            assertTrue(controller.onLongPress(makeHit(500f, 380f, display2, pageNumber = 2), config))
            val siblingEpoch = siblingFastRoiEpochRef.get()
            assertTrue(
                "Sibling cache-miss fast ROI must bump activeEpoch past page 1 refineEpoch ($page1RefineEpoch -> $siblingEpoch)",
                siblingEpoch > page1RefineEpoch,
            )
            assertTrue(
                "Page 1 refineEpoch must already be cooperatively cancelled before sibling scan finishes",
                BubbleDetectorNative.isEpochCancelled(page1RefineEpoch),
            )
            assertEquals(2, controller.popupState.value?.slotKey?.pageNumber)
            assertEquals(siblingBubble, controller.popupState.value?.currentBubble)

            releaseRefine.countDown()
            assertTrue("Expected page 1 refine scan to exit promptly", refineFinished.await(5, TimeUnit.SECONDS))
            controller.awaitPendingJobsForTest()
            assertTrue("Old refine scan must observe epoch cancellation", refineSawCancel.get())
        } finally {
            releaseRefine.countDown()
            scope.cancel()
            display1.releaseOwner()
            display2.releaseOwner()
        }
    }

    @Test
    fun naturalStickerPipelineColorizesBeforeGuidedCutoutIsolatesEinkAndLowRamAndStitchesWebtoonTiles() = runBlocking {
        val display = makeDisplayBitmap(Color.WHITE)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val modelLoads = AtomicInteger(0)
        val seenAllowModel = AtomicReference<Boolean?>(null)
        val seenShadowNonNull = AtomicBoolean(false)
        val seenGuideUncolored = AtomicBoolean(false)
        val seenForegroundColorizedBeforeCutout = AtomicBoolean(false)

        val fakeMask = FloatArray(BubbleDetectorNative.MASK_SIDE * BubbleDetectorNative.MASK_SIDE)
        for (y in 48 until 208) {
            for (x in 48 until 208) {
                fakeMask[y * BubbleDetectorNative.MASK_SIDE + x] = 1.0f
            }
        }
        BubbleDetectorNative.predictMaskOverrideForTest = { _, _, _, _, allowModel, _ ->
            seenAllowModel.set(allowModel)
            BubbleMaskPrediction(
                mask256 = fakeMask.copyOf(),
                minX = 48,
                minY = 48,
                maxX = 208,
                maxY = 208,
                area = 160 * 160,
                usedMicroUNet = allowModel,
            )
        }
        BubbleDetectorNative.applyGuidedCutoutOverrideForTest = { guide, fg, shadow, _, _, _, _, _, _, _, _, _, _, _, _, _ ->
            // Verify guide stays strictly UNCOLORED (WHITE) while fg already had LUT + RGBA tint applied!
            seenGuideUncolored.set(guide.getPixel(0, 0) == Color.WHITE)
            seenForegroundColorizedBeforeCutout.set(
                fg.getPixel(0, 0) == Color.CYAN && fg.getPixel(1, 0) == Color.MAGENTA,
            )
            seenShadowNonNull.set(shadow != null)
            // Simulate transparent exterior alpha == 0 at corner.
            fg.setPixel(0, 0, Color.TRANSPARENT)
            true
        }

        val provider = FakeProvider(onDetectPage = { _, _ -> listOf(bubbleA) })
        try {
            // 1. Standard color mode: lazy model load + colorize-before-guided-cutout + independent shadow.
            val stdCoord = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> ByteArrayInputStream(byteArrayOf(0x42)) },
                budget = BubbleRuntimeBudget.STANDARD,
                detectorProvider = { provider },
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
                decodeRegionCrop = { _, _, _, _, targetW, targetH ->
                    Bitmap.createBitmap(targetW, targetH, Bitmap.Config.ARGB_8888).apply { eraseColor(Color.WHITE) }
                },
                colorizeCropBitmap = { bmp -> bmp.setPixel(0, 0, Color.CYAN) },
                applyStickerRgbaTint = { bmp -> bmp.setPixel(1, 0, Color.MAGENTA) },
                einkMode = false,
                loadMicroUNetModel = {
                    modelLoads.incrementAndGet()
                    true
                },
            )
            val stdCtrl = BubbleSessionController(stdCoord, scope)
            val stickerConfig = ReaderBubbleConfig(
                enabled = true,
                triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED,
                displayStyle = BubbleDisplayStyle.NATURAL_STICKER,
            )

            assertTrue(stdCtrl.onSingleTap(makeHit(180f, 160f, display), stickerConfig, hudVisible = false))
            stdCtrl.awaitPendingJobsForTest()

            val stdState = stdCtrl.popupState.value
            assertNotNull(stdState)
            assertEquals(1, modelLoads.get())
            assertEquals(true, seenAllowModel.get())
            assertTrue("Guide bitmap must stay uncolored for guided filter", seenGuideUncolored.get())
            assertTrue("Foreground must be color-graded BEFORE guided cutout", seenForegroundColorizedBeforeCutout.get())
            assertTrue("Color mode must allocate independent shadowBitmap", seenShadowNonNull.get())
            assertNotNull(stdState!!.stickerForegroundBitmap)
            assertNotNull(stdState.stickerShadowBitmap)
            assertTrue(stdState.isHighResCrop)
            assertEquals(0, Color.alpha(stdState.stickerForegroundBitmap!!.getPixel(0, 0)))

            // 2. E-ink mode: ZERO model load, allowModel=false, shadowBitmap == null.
            modelLoads.set(0)
            seenAllowModel.set(null)
            seenShadowNonNull.set(true)
            val einkCoord = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.resolve(2L * 1024L * 1024L * 1024L, isLowRamDevice = false, einkMode = true),
                detectorProvider = { provider },
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
                einkMode = true,
                loadMicroUNetModel = {
                    modelLoads.incrementAndGet()
                    true
                },
            )
            val einkCtrl = BubbleSessionController(einkCoord, scope)
            assertTrue(einkCtrl.onSingleTap(makeHit(180f, 160f, display), stickerConfig, hudVisible = false))
            einkCtrl.awaitPendingJobsForTest()
            assertEquals("E-ink must never load .mabm model", 0, modelLoads.get())
            assertEquals(false, seenAllowModel.get())
            assertFalse("E-ink must pass shadowBitmapOrNull == null", seenShadowNonNull.get())
            assertNull(einkCtrl.popupState.value?.stickerShadowBitmap)

            // 3. Sub-4GiB standard phone: DISABLED_INSUFFICIENT_RAM -> ZERO model load & feature disabled.
            modelLoads.set(0)
            seenAllowModel.set(null)
            val lowRamCoord = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.resolve(3L * 1024L * 1024L * 1024L, isLowRamDevice = false, einkMode = false),
                detectorProvider = { provider },
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
                einkMode = false,
                loadMicroUNetModel = {
                    modelLoads.incrementAndGet()
                    true
                },
            )
            val lowRamCtrl = BubbleSessionController(lowRamCoord, scope)
            assertTrue(lowRamCtrl.isCircuitBroken)
            assertFalse(lowRamCtrl.onSingleTap(makeHit(180f, 160f, display), stickerConfig, hudVisible = false))
            lowRamCtrl.awaitPendingJobsForTest()
            assertEquals("Sub-4GiB standard device must never load .mabm model", 0, modelLoads.get())
            assertNull(seenAllowModel.get())

            // 4. Webtoon cross-tile simultaneous read-lease stitching across seam y=600.
            val topTileBmp = Bitmap.createBitmap(200, 120, Bitmap.Config.ARGB_8888).apply { eraseColor(Color.RED) }
            val botTileBmp = Bitmap.createBitmap(200, 120, Bitmap.Config.ARGB_8888).apply { eraseColor(Color.BLUE) }
            val topRetained = RetainedBitmap(topTileBmp)
            val botRetained = RetainedBitmap(botTileBmp)
            try {
                val webtoonHit = makeHit(300f, 600f, display).copy(
                    slotKey = BubblePageSlotKey(testBook.id, 1, PageHalf.FULL, false, 0, 1000, 1200),
                    stripTiles = listOf(
                        ViewerStripTileSlice(
                            effectiveTop = 0f,
                            effectiveBottom = 600f,
                            bitmapEffectiveTop = 0f,
                            bitmapEffectiveBottom = 600f,
                            isColored = false,
                            retained = topRetained,
                        ),
                        ViewerStripTileSlice(
                            effectiveTop = 600f,
                            effectiveBottom = 1200f,
                            bitmapEffectiveTop = 600f,
                            bitmapEffectiveBottom = 1200f,
                            isColored = false,
                            retained = botRetained,
                        ),
                    ),
                )
                val stitched = stdCoord.renderUncoloredEffectiveRegionFromMemory(
                    hit = webtoonHit,
                    effectiveRect = RectF(200f, 500f, 400f, 700f),
                    outW = 100,
                    outH = 100,
                )
                assertNotNull("Expected Webtoon cross-tile stitch bitmap", stitched)
                try {
                    assertEquals("Top half across seam must come from upper tile", Color.RED, stitched!!.getPixel(50, 15))
                    assertEquals("Bottom half across seam must come from lower tile", Color.BLUE, stitched.getPixel(50, 85))
                } finally {
                    stitched?.recycle()
                }
            } finally {
                topRetained.releaseOwner()
                botRetained.releaseOwner()
            }
            assertTrue("Upper tile lease must be released cleanly", topTileBmp.isRecycled)
            assertTrue("Lower tile lease must be released cleanly", botTileBmp.isRecycled)
        } finally {
            scope.cancel()
            display.releaseOwner()
        }
    }

    @Test
    fun coloredWebtoonStripTileIsSkippedInFavorOfUncoloredCache() {
        val coordinator = BubbleDetectionCoordinator(
            openCachedOnly = { _, _ -> null },
            budget = BubbleRuntimeBudget.STANDARD,
            workerDispatcher = Dispatchers.Unconfined,
            ioDispatcher = Dispatchers.Unconfined,
        )

        // 1. Single colored strip tile (API 26-32 baked LUT) must be skipped so callers fall back to uncolored cache.
        val coloredBmp = Bitmap.createBitmap(200, 120, Bitmap.Config.ARGB_8888).apply { eraseColor(Color.YELLOW) }
        val coloredRetained = RetainedBitmap(coloredBmp)
        try {
            val coloredOnlyHit = makeHit(300f, 300f, displayBitmap = null).copy(
                slotKey = BubblePageSlotKey(testBook.id, 1, PageHalf.FULL, false, 0, 1000, 1200),
                stripTiles = listOf(
                    ViewerStripTileSlice(
                        effectiveTop = 0f,
                        effectiveBottom = 600f,
                        bitmapEffectiveTop = 0f,
                        bitmapEffectiveBottom = 600f,
                        isColored = true,
                        retained = coloredRetained,
                    ),
                ),
            )
            val result = coordinator.renderUncoloredEffectiveRegionFromMemory(
                hit = coloredOnlyHit,
                effectiveRect = RectF(200f, 150f, 400f, 450f),
                outW = 100,
                outH = 100,
            )
            assertNull(
                "Colored Webtoon strip tile (isColored=true) must never be fed into uncolored guide/UNet",
                result,
            )
        } finally {
            coloredRetained.releaseOwner()
        }
        assertTrue("Colored tile RetainedBitmap must recycle with zero leaked read leases", coloredBmp.isRecycled)

        // 2. Seam spanning one uncolored tile + one colored tile must also return null (no partial/colored stitch).
        val uncoloredTopBmp = Bitmap.createBitmap(200, 120, Bitmap.Config.ARGB_8888).apply { eraseColor(Color.WHITE) }
        val coloredBotBmp = Bitmap.createBitmap(200, 120, Bitmap.Config.ARGB_8888).apply { eraseColor(Color.MAGENTA) }
        val uncoloredTopRetained = RetainedBitmap(uncoloredTopBmp)
        val coloredBotRetained = RetainedBitmap(coloredBotBmp)
        try {
            val mixedSeamHit = makeHit(300f, 600f, displayBitmap = null).copy(
                slotKey = BubblePageSlotKey(testBook.id, 1, PageHalf.FULL, false, 0, 1000, 1200),
                stripTiles = listOf(
                    ViewerStripTileSlice(
                        effectiveTop = 0f,
                        effectiveBottom = 600f,
                        bitmapEffectiveTop = 0f,
                        bitmapEffectiveBottom = 600f,
                        isColored = false,
                        retained = uncoloredTopRetained,
                    ),
                    ViewerStripTileSlice(
                        effectiveTop = 600f,
                        effectiveBottom = 1200f,
                        bitmapEffectiveTop = 600f,
                        bitmapEffectiveBottom = 1200f,
                        isColored = true,
                        retained = coloredBotRetained,
                    ),
                ),
            )
            val mixedResult = coordinator.renderUncoloredEffectiveRegionFromMemory(
                hit = mixedSeamHit,
                effectiveRect = RectF(200f, 500f, 400f, 700f),
                outW = 100,
                outH = 100,
            )
            assertNull(
                "Cross-tile ROI intersecting a colored strip tile must return null to fall back to uncolored cache",
                mixedResult,
            )
        } finally {
            uncoloredTopRetained.releaseOwner()
            coloredBotRetained.releaseOwner()
        }
        assertTrue("Uncolored top tile must recycle with zero leaked read leases", uncoloredTopBmp.isRecycled)
        assertTrue("Colored bottom tile must recycle with zero leaked read leases", coloredBotBmp.isRecycled)
    }

    @Test
    fun cachedSiblingPageTapAndLocalOnlyOpenPopupBumpActiveEpochToPreemptInFlightNativeWork() = runBlocking {
        val page1RefineStarted = CountDownLatch(1)
        val releasePage1Refine = CountDownLatch(1)
        val page1RefineFinished = CountDownLatch(1)
        val page1RefineEpochRef = AtomicInteger(-1)
        val page1RefineSawCancel = AtomicBoolean(false)

        val siblingBubble = BubbleCandidate(400f, 300f, 220f, 180f, 0.93f, BubbleKind.NORMAL_LIGHT)
        val epochAwareProvider = object : BubbleDetectorProvider {
            override val id: String = "cached-sibling-epoch-probe"
            override val version: String = "1"
            override fun detectPage(
                bitmap: Bitmap,
                logicalWidth: Float,
                logicalHeight: Float,
                roi: Rect?,
                maxWorkingSide: Int,
                readingDirection: BubbleReadingDirection,
                invertLuma: Boolean,
                jobEpoch: Int,
            ): List<BubbleCandidate>? {
                val isPage2 = bitmap.getPixel(0, 0) == Color.LTGRAY
                return if (isPage2) {
                    listOf(siblingBubble)
                } else if (roi == null) {
                    try {
                        page1RefineEpochRef.set(jobEpoch)
                        page1RefineStarted.countDown()
                        releasePage1Refine.await(5, TimeUnit.SECONDS)
                        if (BubbleDetectorNative.isEpochCancelled(jobEpoch)) {
                            page1RefineSawCancel.set(true)
                            return null
                        }
                        listOf(bubbleA, bubbleB)
                    } finally {
                        page1RefineFinished.countDown()
                    }
                } else {
                    listOf(bubbleA)
                }
            }

            override fun detectLocal(
                bitmap: Bitmap,
                logicalWidth: Float,
                logicalHeight: Float,
                tapX: Float,
                tapY: Float,
                maxWorkingSide: Int,
                invertLuma: Boolean,
                jobEpoch: Int,
            ): BubbleCandidate? = null
        }

        val display1 = makeDisplayBitmap(Color.WHITE)
        val display2 = makeDisplayBitmap(Color.LTGRAY)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                detectorProvider = { epochAwareProvider },
                workerDispatcher = Dispatchers.Default,
                ioDispatcher = Dispatchers.Default,
            )
            val controller = BubbleSessionController(coordinator, scope)
            val config = ReaderBubbleConfig(
                enabled = true,
                triggerMode = BubbleTriggerMode.LONG_PRESS_BUBBLE,
                displayStyle = BubbleDisplayStyle.CLASSIC_CARD,
            )

            // Warm page 2 into coordinator's LRU pageCache, then close popup.
            val hitPage2 = makeHit(500f, 380f, display2, pageNumber = 2)
            assertTrue(controller.onLongPress(hitPage2, config))
            controller.awaitPendingJobsForTest()
            assertNotNull("Expected page 2 bubbles cached after full-page refine", coordinator.getCachedBubbles(hitPage2.slotKey))
            controller.dismiss()

            // Open popup on uncached page 1 -> spawns background refineJob blocked inside detectFullPage.
            assertTrue(controller.onLongPress(makeHit(180f, 160f, display1, pageNumber = 1), config))
            assertTrue("Expected page 1 refineJob to enter detectFullPage", page1RefineStarted.await(5, TimeUnit.SECONDS))
            val page1RefineEpoch = page1RefineEpochRef.get()
            assertTrue(page1RefineEpoch > 0)

            // Long-press ALREADY-CACHED sibling page 2 while page 1 refineJob is in flight:
            // openPopup must unconditionally bump activeEpoch so page 1's C++ scan cancels immediately!
            assertTrue(controller.onLongPress(hitPage2, config))
            val epochAfterCachedSibling = BubbleDetectorNative.activeEpoch
            assertTrue(
                "Cached sibling page tap must bump activeEpoch past page 1 refineEpoch ($page1RefineEpoch -> $epochAfterCachedSibling)",
                epochAfterCachedSibling > page1RefineEpoch,
            )
            assertTrue(
                "Page 1 refineEpoch must already be cancelled on cached sibling switch",
                BubbleDetectorNative.isEpochCancelled(page1RefineEpoch),
            )
            assertEquals(2, controller.popupState.value?.slotKey?.pageNumber)
            assertFalse(controller.popupState.value!!.isRefining)

            releasePage1Refine.countDown()
            assertTrue("Expected page 1 refine scan to exit promptly", page1RefineFinished.await(5, TimeUnit.SECONDS))
            controller.awaitPendingJobsForTest()
            assertTrue("Cancelled page 1 refine scan must observe epoch cancellation", page1RefineSawCancel.get())

            // Local-only budget openPopup must also bump activeEpoch on cached hit.
            val localOnlyBudget = BubbleRuntimeBudget(
                tier = BubbleBudgetTier.LOW_RAM_LOCAL_ONLY,
                maxWorkingSide = 256,
                localWorkingSide = 256,
                localOnly = true,
                allowFullPageRefinement = false,
                allowHighResDecodeRegion = false,
                allowBackgroundPrescan = false,
                enabled = true,
            )
            val lowRamCoord = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = localOnlyBudget,
                detectorProvider = { FakeProvider(onDetectPage = { _, _ -> listOf(bubbleA) }) },
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )
            val lowRamCtrl = BubbleSessionController(lowRamCoord, scope)
            val epochBeforeLocalOnly = BubbleDetectorNative.activeEpoch
            assertTrue(lowRamCtrl.onLongPress(makeHit(180f, 160f, display1, pageNumber = 1), config))
            assertTrue(
                "localOnly openPopup must advance activeEpoch ($epochBeforeLocalOnly -> ${BubbleDetectorNative.activeEpoch})",
                BubbleDetectorNative.activeEpoch > epochBeforeLocalOnly,
            )
        } finally {
            releasePage1Refine.countDown()
            scope.cancel()
            display1.releaseOwner()
            display2.releaseOwner()
        }
    }

    @Test
    fun nonRefiningFastSwitchToggleZoomAndConfigChangeBumpEpochWhileRefiningPreservesEpoch() = runBlocking {
        val refineStarted = CountDownLatch(1)
        val releaseRefine = CountDownLatch(1)
        val refineEpochRef = AtomicInteger(-1)
        val refineSawCancel = AtomicBoolean(false)

        val provider = object : BubbleDetectorProvider {
            override val id: String = "fast-switch-epoch-probe"
            override val version: String = "1"
            override fun detectPage(
                bitmap: Bitmap,
                logicalWidth: Float,
                logicalHeight: Float,
                roi: Rect?,
                maxWorkingSide: Int,
                readingDirection: BubbleReadingDirection,
                invertLuma: Boolean,
                jobEpoch: Int,
            ): List<BubbleCandidate>? {
                return if (roi != null) {
                    listOf(bubbleA, bubbleB)
                } else {
                    refineEpochRef.set(jobEpoch)
                    refineStarted.countDown()
                    releaseRefine.await(5, TimeUnit.SECONDS)
                    if (BubbleDetectorNative.isEpochCancelled(jobEpoch)) {
                        refineSawCancel.set(true)
                        return null
                    }
                    listOf(bubbleA, bubbleB, bubbleC)
                }
            }

            override fun detectLocal(
                bitmap: Bitmap,
                logicalWidth: Float,
                logicalHeight: Float,
                tapX: Float,
                tapY: Float,
                maxWorkingSide: Int,
                invertLuma: Boolean,
                jobEpoch: Int,
            ): BubbleCandidate? = null
        }

        val display = makeDisplayBitmap(Color.WHITE)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                detectorProvider = { provider },
                workerDispatcher = Dispatchers.Default,
                ioDispatcher = Dispatchers.Default,
            )
            val controller = BubbleSessionController(coordinator, scope)
            val classicConfig = ReaderBubbleConfig(
                enabled = true,
                triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED,
                displayStyle = BubbleDisplayStyle.CLASSIC_CARD,
            )

            // Open popup while full-page refinement is still in flight (isRefining == true).
            assertTrue(controller.onSingleTap(makeHit(180f, 160f, display), classicConfig, hudVisible = false))
            assertTrue("Expected refineJob to start", refineStarted.await(5, TimeUnit.SECONDS))
            val refiningEpoch = refineEpochRef.get()
            assertTrue(controller.popupState.value!!.isRefining)
            assertEquals(refiningEpoch, BubbleDetectorNative.activeEpoch)

            // While isRefining == true, intra-session bubble switch, zoom toggle, and style change
            // must preserve activeEpoch so they do NOT prematurely cancel our own refineJob.
            assertTrue(controller.stepBubble(1))
            assertEquals("stepBubble during isRefining must preserve activeEpoch", refiningEpoch, BubbleDetectorNative.activeEpoch)
            controller.toggleZoomMode()
            assertEquals("toggleZoomMode during isRefining must preserve activeEpoch", refiningEpoch, BubbleDetectorNative.activeEpoch)
            controller.onConfigChanged(classicConfig.copy(displayStyle = BubbleDisplayStyle.NATURAL_STICKER))
            assertEquals("onConfigChanged during isRefining must preserve activeEpoch", refiningEpoch, BubbleDetectorNative.activeEpoch)
            assertFalse(BubbleDetectorNative.isEpochCancelled(refiningEpoch))

            // Let full-page refinement settle so isRefining becomes false.
            releaseRefine.countDown()
            controller.awaitPendingJobsForTest()
            assertFalse("Refinement must complete without cancellation", refineSawCancel.get())
            assertFalse("isRefining must now be false", controller.popupState.value!!.isRefining)

            // Now with !isRefining, every fast intra-session switch/zoom/style change MUST bump activeEpoch
            // to immediately preempt any superseded C++ sticker/mask job and avoid head-of-line blocking!
            val settledEpoch = BubbleDetectorNative.activeEpoch

            assertTrue(controller.stepBubble(-1))
            val epochAfterBubbleSwitch = BubbleDetectorNative.activeEpoch
            assertTrue(
                "switchBubbleInOpenSession when !isRefining must bump activeEpoch ($settledEpoch -> $epochAfterBubbleSwitch)",
                epochAfterBubbleSwitch > settledEpoch,
            )
            assertTrue(BubbleDetectorNative.isEpochCancelled(settledEpoch))

            controller.toggleZoomMode()
            val epochAfterZoomToggle = BubbleDetectorNative.activeEpoch
            assertTrue(
                "toggleZoomMode when !isRefining must bump activeEpoch ($epochAfterBubbleSwitch -> $epochAfterZoomToggle)",
                epochAfterZoomToggle > epochAfterBubbleSwitch,
            )
            assertTrue(BubbleDetectorNative.isEpochCancelled(epochAfterBubbleSwitch))

            controller.onConfigChanged(classicConfig.copy(displayStyle = BubbleDisplayStyle.CLASSIC_CARD))
            val epochAfterConfigChange = BubbleDetectorNative.activeEpoch
            assertTrue(
                "onConfigChanged when !isRefining must bump activeEpoch ($epochAfterZoomToggle -> $epochAfterConfigChange)",
                epochAfterConfigChange > epochAfterZoomToggle,
            )
            assertTrue(BubbleDetectorNative.isEpochCancelled(epochAfterZoomToggle))
        } finally {
            releaseRefine.countDown()
            scope.cancel()
            display.releaseOwner()
        }
    }

    @Test
    fun naturalStickerDisablesBackgroundFullPageRefineAndLazilyRunsOnceOnStepBubble() = runBlocking {
        val fullPageCalls = AtomicInteger(0)
        val provider = FakeProvider(
            onDetectPage = { roi, _ ->
                if (roi != null) {
                    listOf(bubbleA)
                } else {
                    fullPageCalls.incrementAndGet()
                    listOf(bubbleA, bubbleB, bubbleC)
                }
            },
        )
        val display = makeDisplayBitmap(Color.WHITE)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                detectorProvider = { provider },
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )
            val controller = BubbleSessionController(coordinator, scope)
            val stickerConfig = ReaderBubbleConfig(
                enabled = true,
                triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED,
                displayStyle = BubbleDisplayStyle.NATURAL_STICKER,
            )

            // Opening in NATURAL_STICKER mode must NOT launch background full-page refinement!
            assertTrue(controller.onSingleTap(makeHit(180f, 160f, display), stickerConfig, hudVisible = false))
            controller.awaitPendingJobsForTest()
            assertEquals("NATURAL_STICKER openPopup must not auto-run full-page refine", 0, fullPageCalls.get())
            assertEquals(1, controller.popupState.value!!.bubbles.size)
            assertFalse(controller.popupState.value!!.isRefining)

            // Explicit stepBubble triggers lazy full-page scan ONCE and advances to bubbleB!
            assertTrue(controller.stepBubble(1))
            controller.awaitPendingJobsForTest()
            assertEquals("Explicit stepBubble must lazily run full-page scan once", 1, fullPageCalls.get())
            assertEquals(3, controller.popupState.value!!.bubbles.size)
            assertEquals(bubbleB, controller.popupState.value!!.currentBubble)

            // Subsequent stepBubble reuses full-page list with zero extra scans!
            assertTrue(controller.stepBubble(1))
            controller.awaitPendingJobsForTest()
            assertEquals(1, fullPageCalls.get())
            assertEquals(bubbleC, controller.popupState.value!!.currentBubble)
        } finally {
            scope.cancel()
            display.releaseOwner()
        }
    }

    @Test
    fun naturalStickerNativeNeverEmitsFirstFrameRectFlashAndAbortsSilentlyOnStage3NotFound() = runBlocking {
        val display = makeDisplayBitmap(Color.WHITE)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val openCachedCalls = AtomicInteger(0)
        val maskReturnNull = AtomicBoolean(false)

        val fakeMask = FloatArray(BubbleDetectorNative.MASK_PIXELS) { 1f }
        BubbleDetectorNative.predictMaskOverrideForTest = { _, _, _, _, allowModel, _ ->
            if (maskReturnNull.get()) {
                null
            } else {
                BubbleMaskPrediction(
                    mask256 = fakeMask.copyOf(),
                    minX = 48,
                    minY = 48,
                    maxX = 208,
                    maxY = 208,
                    area = 160 * 160,
                    usedMicroUNet = allowModel,
                )
            }
        }
        BubbleDetectorNative.applyGuidedCutoutOverrideForTest = { _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _ -> true }

        val provider = FakeProvider(onDetectPage = { _, _ -> listOf(bubbleA) })
        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ ->
                    openCachedCalls.incrementAndGet()
                    ByteArrayInputStream(byteArrayOf(0x42))
                },
                budget = BubbleRuntimeBudget.STANDARD,
                detectorProvider = { provider },
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
                decodeRegionCrop = { _, _, _, _, w, h ->
                    Bitmap.createBitmap(w, h, Bitmap.Config.ARGB_8888).apply { eraseColor(Color.WHITE) }
                },
            )
            val controller = BubbleSessionController(coordinator, scope)
            val stickerConfig = ReaderBubbleConfig(
                enabled = true,
                triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED,
                displayStyle = BubbleDisplayStyle.NATURAL_STICKER,
            )

            // Record every single non-null popupState emission!
            val observedStates = mutableListOf<BubblePopupState>()
            val collectorJob = scope.launch {
                controller.popupState.collect { st ->
                    if (st != null) observedStates.add(st)
                }
            }

            // 1. Genuine bubble: FIRST non-null popupState already carries die-cut foreground & shadow (ZERO null-foreground rect flash!).
            assertTrue(controller.onSingleTap(makeHit(180f, 160f, display), stickerConfig, hudVisible = false))
            controller.awaitPendingJobsForTest()
            assertTrue("Expected at least 1 emitted sticker state", observedStates.isNotEmpty())
            for (st in observedStates) {
                assertNotNull(
                    "NATURAL_STICKER with native pipeline must NEVER emit stickerForegroundBitmap == null rectangular flash!",
                    st.stickerForegroundBitmap,
                )
            }
            assertTrue(controller.popupState.value!!.isHighResCrop)
            controller.dismiss()

            // 2. Stage-3 NOT_FOUND (predictMask returns null): silently aborts, NEVER opens popup, NEVER calls upgradeClassicHdCrop!
            observedStates.clear()
            openCachedCalls.set(0)
            maskReturnNull.set(true)
            assertFalse(
                "Stage-3 NOT_FOUND must silently abort without opening popup",
                controller.onSingleTap(makeHit(180f, 160f, display), stickerConfig, hudVisible = false),
            )
            controller.awaitPendingJobsForTest()
            assertNull(controller.popupState.value)
            assertTrue("No popupState may ever be emitted when Stage-3 returns NOT_FOUND", observedStates.isEmpty())
            assertEquals("Stage-3 NOT_FOUND must NEVER fall back to openCachedOnly / upgradeClassicHdCrop", 0, openCachedCalls.get())

            collectorJob.cancel()
        } finally {
            scope.cancel()
            display.releaseOwner()
        }
    }

    @Test
    fun stage2R6WallHitExpandsUpToTwoHopsForSlenderStripStopsAtOneForSquareAndPreservesHop1OnHop2Failure() = runBlocking {
        val display = makeDisplayBitmap(Color.WHITE)
        val predictCalls = AtomicInteger(0)
        val failOnCall3 = AtomicBoolean(false)
        val squareMask = AtomicBoolean(false)
        val fakeMask = FloatArray(BubbleDetectorNative.MASK_PIXELS) { 1f }

        // Elongated strip (215x70, aspect = 3.07 >= 2.2f) may run up to 2 hops (3 calls total);
        // near-square bubble (215x180, aspect = 1.19 < 2.2f) stops strictly after 1 hop (2 calls total).
        BubbleDetectorNative.predictMaskOverrideForTest = { _, _, _, _, allowModel, _ ->
            val call = predictCalls.incrementAndGet()
            if (failOnCall3.get() && call == 3) {
                null
            } else if (squareMask.get()) {
                BubbleMaskPrediction(
                    mask256 = fakeMask.copyOf(),
                    minX = 40,
                    minY = 40,
                    maxX = 255,
                    maxY = 220,
                    area = 215 * 180,
                    usedMicroUNet = allowModel,
                )
            } else {
                BubbleMaskPrediction(
                    mask256 = fakeMask.copyOf(),
                    minX = 40,
                    minY = 95,
                    maxX = 255,
                    maxY = 165,
                    area = 215 * 70,
                    usedMicroUNet = allowModel,
                )
            }
        }
        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )
            val centeredBubble = BubbleCandidate(350f, 500f, 160f, 140f, 0.9f, BubbleKind.NORMAL_LIGHT)
            val hit = makeHit(430f, 570f, display)
            val pass1Roi = BubbleGeometry.computeAdaptiveStickerRoi(centeredBubble, 1000, 1500, tapX = 430f, tapY = 570f)

            // Case A: Slender strip with persistent wall hits executes strictly at most 2 hops (3 calls): 1.42x * 1.42x!
            val mask2Hops = coordinator.predictNaturalStickerMask(hit, centeredBubble, BubbleDetectorNative.activeEpoch)
            assertNotNull(mask2Hops)
            assertEquals("R6 slender strip wall hit must cap at 2 hops (total 3 inference calls)", 3, predictCalls.get())
            assertEquals(
                "Final ROI after 2 single-wall hops must expand 1.42^2 over Pass-1 ROI",
                pass1Roi.width() * 1.42f * 1.42f,
                mask2Hops!!.roiEffective.width(),
                1e-2f,
            )

            // Case B: Hop 2 returns null -> MUST preserve Hop 1's valid prediction (1.42x) instead of dropping popup!
            predictCalls.set(0)
            failOnCall3.set(true)
            val maskHop2Failed = coordinator.predictNaturalStickerMask(hit, centeredBubble, BubbleDetectorNative.activeEpoch)
            assertNotNull("Hop 2 failure must retain Hop 1 valid prediction", maskHop2Failed)
            assertEquals(3, predictCalls.get())
            assertEquals(
                "Preserved Hop 1 ROI must equal 1.42x over Pass-1 ROI",
                pass1Roi.width() * 1.42f,
                maskHop2Failed!!.roiEffective.width(),
                1e-2f,
            )

            // Case C: Near-square bubble (aspect 1.19 < 2.2f) stops after Hop 1 (total 2 calls, 1.42x)!
            predictCalls.set(0)
            failOnCall3.set(false)
            squareMask.set(true)
            val maskSquare = coordinator.predictNaturalStickerMask(hit, centeredBubble, BubbleDetectorNative.activeEpoch)
            assertNotNull(maskSquare)
            assertEquals("Near-square bubble must stop after 1 hop (2 calls total)", 2, predictCalls.get())
            assertEquals(
                "Near-square bubble ROI must remain at 1.42x after Hop 1",
                pass1Roi.width() * 1.42f,
                maskSquare!!.roiEffective.width(),
                1e-2f,
            )
        } finally {
            display.releaseOwner()
        }
    }

    @Test
    fun stepBubbleSkipsStage3RejectedTargetsClearsRefiningAndKeepsValidBubbleOnAllReject() = runBlocking {
        val display = makeDisplayBitmap(Color.WHITE)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val fakeMask = FloatArray(BubbleDetectorNative.MASK_PIXELS) { 1f }
        val rejectBubbleB = AtomicBoolean(true)
        val rejectBubbleC = AtomicBoolean(false)

        // Distinguish bubbles by their distinct centers in ROI rendering via tapX/Y or call order:
        // bubbleA center=(200, 180), bubbleB center=(710, 210), bubbleC center=(430, 900).
        // Encode bubble identity into display pixel color at each bubble's center!
        display.withBitmap { bmp ->
            val sx = bmp.width / 1000f
            val sy = bmp.height / 1500f
            // Paint distinct solid patches around each bubble center in display bitmap:
            // bubbleA -> WHITE, bubbleB -> RED (rejected), bubbleC -> BLUE (conditionally rejected).
            for (y in 0 until bmp.height) {
                for (x in 0 until bmp.width) {
                    val effX = x / sx
                    val effY = y / sy
                    when {
                        bubbleB.contains(effX, effY) -> bmp.setPixel(x, y, Color.RED)
                        bubbleC.contains(effX, effY) -> bmp.setPixel(x, y, Color.BLUE)
                    }
                }
            }
        }

        BubbleDetectorNative.predictMaskOverrideForTest = { roiBmp, tapX, tapY, _, allowModel, _ ->
            val px = roiBmp.getPixel(tapX.toInt().coerceIn(0, 255), tapY.toInt().coerceIn(0, 255))
            when {
                px == Color.RED && rejectBubbleB.get() -> null
                px == Color.BLUE && rejectBubbleC.get() -> null
                else -> BubbleMaskPrediction(
                    mask256 = fakeMask.copyOf(),
                    minX = 48,
                    minY = 48,
                    maxX = 208,
                    maxY = 208,
                    area = 160 * 160,
                    usedMicroUNet = allowModel,
                )
            }
        }
        BubbleDetectorNative.applyGuidedCutoutOverrideForTest = { _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _ -> true }

        val fullPageCalls = AtomicInteger(0)
        val provider = FakeProvider(
            onDetectPage = { roi, _ ->
                if (roi != null) {
                    listOf(bubbleA)
                } else {
                    fullPageCalls.incrementAndGet()
                    listOf(bubbleA, bubbleB, bubbleC)
                }
            },
        )
        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                detectorProvider = { provider },
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )
            val controller = BubbleSessionController(coordinator, scope)
            val stickerConfig = ReaderBubbleConfig(
                enabled = true,
                triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED,
                displayStyle = BubbleDisplayStyle.NATURAL_STICKER,
            )

            // 1. Open on bubbleA (local-only until first step).
            assertTrue(controller.onSingleTap(makeHit(200f, 180f, display), stickerConfig, hudVisible = false))
            controller.awaitPendingJobsForTest()
            assertEquals(bubbleA, controller.popupState.value?.currentBubble)
            assertFalse(controller.popupState.value!!.isRefining)

            // 2. Step +1 triggers lazy full-page scan -> bubbleB is Stage-3 rejected -> must commit fullBubbles,
            //    set isRefining = false, and skip straight to valid bubbleC!
            assertTrue(controller.stepBubble(1))
            controller.awaitPendingJobsForTest()
            val afterSkip = controller.popupState.value
            assertNotNull(afterSkip)
            assertEquals(1, fullPageCalls.get())
            assertFalse("isRefining must settle to false after skipping rejected bubble", afterSkip!!.isRefining)
            assertEquals("fullBubbles must be committed even when intermediate target was rejected", 3, afterSkip.bubbles.size)
            assertEquals("Must skip rejected bubbleB and land on bubbleC", bubbleC, afterSkip.currentBubble)
            assertEquals(2, afterSkip.currentIndex)

            // 3. Stepping backward (-1) on already-loaded full-page list must also skip bubbleB back to bubbleA!
            assertTrue(controller.stepBubble(-1))
            controller.awaitPendingJobsForTest()
            val afterBackSkip = controller.popupState.value!!
            assertFalse(afterBackSkip.isRefining)
            assertEquals(bubbleA, afterBackSkip.currentBubble)
            assertEquals(0, afterBackSkip.currentIndex)

            // 4. All-remaining-rejected case: reopen fresh coordinator where BOTH bubbleB and bubbleC are rejected.
            controller.dismiss()
            coordinator.clearCache()
            rejectBubbleC.set(true)
            assertTrue(controller.onSingleTap(makeHit(200f, 180f, display), stickerConfig, hudVisible = false))
            controller.awaitPendingJobsForTest()
            val originalSticker = controller.popupState.value?.stickerForegroundBitmap
            assertNotNull(originalSticker)

            assertTrue(controller.stepBubble(1))
            controller.awaitPendingJobsForTest()
            val allRejectedState = controller.popupState.value
            assertNotNull(allRejectedState)
            assertFalse("isRefining must NEVER stick at true when all step targets are rejected", allRejectedState!!.isRefining)
            assertEquals("fullBubbles must still be committed", 3, allRejectedState.bubbles.size)
            assertEquals("Must retain original valid bubbleA when no remaining targets pass Stage-3", bubbleA, allRejectedState.currentBubble)
            assertEquals(0, allRejectedState.currentIndex)
            assertSame("Original valid sticker bitmap must remain displayed", originalSticker, allRejectedState.stickerForegroundBitmap)
        } finally {
            scope.cancel()
            display.releaseOwner()
        }
    }

    @Test
    fun onPageChangedReleasesMicroUNetArenaAndDarkBubbleFlagPlumbsToStage4Cutout() = runBlocking {
        val display = makeDisplayBitmap(Color.WHITE)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val arenaReleases = AtomicInteger(0)
        val seenDarkFlag = AtomicReference<Boolean?>(null)
        val fakeMask = FloatArray(BubbleDetectorNative.MASK_PIXELS) { 1f }

        BubbleDetectorNative.releaseMicroUNetArenaOverrideForTest = { arenaReleases.incrementAndGet() }
        BubbleDetectorNative.predictMaskOverrideForTest = { _, _, _, _, allowModel, _ ->
            BubbleMaskPrediction(
                mask256 = fakeMask.copyOf(),
                minX = 48,
                minY = 48,
                maxX = 208,
                maxY = 208,
                area = 160 * 160,
                usedMicroUNet = allowModel,
                isDarkBubble = true,
            )
        }
        BubbleDetectorNative.applyGuidedCutoutOverrideForTest = { _, _, _, _, _, _, _, _, _, _, _, _, _, _, isDark, _ ->
            seenDarkFlag.set(isDark)
            true
        }

        val provider = FakeProvider(onDetectPage = { _, _ -> listOf(bubbleA) })
        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                detectorProvider = { provider },
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )
            val controller = BubbleSessionController(coordinator, scope)
            val stickerConfig = ReaderBubbleConfig(
                enabled = true,
                triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED,
                displayStyle = BubbleDisplayStyle.NATURAL_STICKER,
            )

            assertTrue(controller.onSingleTap(makeHit(180f, 160f, display), stickerConfig, hudVisible = false))
            controller.awaitPendingJobsForTest()
            assertEquals("Stage-3 isDarkBubble=true must be plumbed to Stage-4 cutout", true, seenDarkFlag.get())
            assertNotNull(controller.popupState.value)

            val releasesBefore = arenaReleases.get()
            controller.onPageChanged()
            assertNull("onPageChanged must dismiss active sticker popup", controller.popupState.value)
            assertEquals(
                "onPageChanged must synchronously release 15.3 MB MicroUNet JNI arena",
                releasesBefore + 1,
                arenaReleases.get(),
            )
        } finally {
            scope.cancel()
            display.releaseOwner()
        }
    }

    @Test
    fun bleedBubblePassesPhysicalValidBoundsAcrossPass1WallRetryAndGuidedCutout() = runBlocking {
        val display = makeDisplayBitmap(Color.WHITE)
        val seenMaskValidBounds = mutableListOf<Rect>()
        val seenCutoutValidBounds = mutableListOf<Rect>()
        val fakeMask = FloatArray(BubbleDetectorNative.MASK_PIXELS) { 1f }

        BubbleDetectorNative.predictMaskWithValidBoundsOverrideForTest =
            { _, _, _, _, allowModel, _, vx0, vy0, vx1, vy1 ->
                seenMaskValidBounds.add(Rect(vx0, vy0, vx1, vy1))
                // On Pass-1, hit right inner wall (maxX=255) to exercise Stage-2 1.42x expanded ROI retry!
                val passIndex = seenMaskValidBounds.size
                val maxX = if (passIndex == 1) 255 else 210
                BubbleMaskPrediction(
                    mask256 = fakeMask.copyOf(),
                    minX = vx0,
                    minY = 40,
                    maxX = maxX,
                    maxY = 220,
                    area = (maxX - vx0) * 180,
                    usedMicroUNet = allowModel,
                )
            }
        BubbleDetectorNative.applyGuidedCutoutWithValidBoundsOverrideForTest =
            { _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, vx0, vy0, vx1, vy1, _ ->
                seenCutoutValidBounds.add(Rect(vx0, vy0, vx1, vy1))
                true
            }

        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )

            // 1. Left-bleed bubble flush at x=0 on 1000x1500 page: adaptive ROI extends to left < 0.
            val bleedBubble = BubbleCandidate(0f, 500f, 120f, 160f, 0.92f, BubbleKind.NORMAL_LIGHT)
            val hit = makeHit(50f, 580f, display)
            val pass1ExpectedRoi = BubbleGeometry.computeAdaptiveStickerRoi(
                bubble = bleedBubble,
                effectiveW = 1000,
                effectiveH = 1500,
                tapX = 50f,
                tapY = 580f,
            )
            assertTrue("Expected bleed adaptive ROI to extend past left edge", pass1ExpectedRoi.left < 0f)
            val expectedPass1Valid = BubbleGeometry.computeValidMaskBounds256(pass1ExpectedRoi, 1000, 1500)
            assertTrue("Expected validX0 > 0 for left-bleed Pass-1", expectedPass1Valid.left > 0)

            val maskData = coordinator.predictNaturalStickerMask(hit, bleedBubble, BubbleDetectorNative.activeEpoch)
            assertNotNull(maskData)
            assertEquals("Expected Pass-1 + single wall-hit retry Pass-2", 2, seenMaskValidBounds.size)
            assertEquals("Pass-1 must forward exact clipped validBounds256", expectedPass1Valid, seenMaskValidBounds[0])

            val expectedPass2Roi = BubbleGeometry.computeExpandedRoiOnWallHit(
                roiEffective = pass1ExpectedRoi,
                minX = expectedPass1Valid.left,
                minY = 40,
                maxX = 255,
                maxY = 220,
                effectiveW = 1000,
                effectiveH = 1500,
                bubbleCenterX = bleedBubble.centerX,
                bubbleCenterY = bleedBubble.centerY,
            )
            assertNotNull("Expected right inner-wall expansion on Pass-1", expectedPass2Roi)
            val expectedPass2Valid = BubbleGeometry.computeValidMaskBounds256(expectedPass2Roi!!, 1000, 1500)
            assertEquals("Pass-2 expanded retry must recompute and forward exact validBounds256", expectedPass2Valid, seenMaskValidBounds[1])

            // Compose memory sticker for the left-bleed tight rect (left == 0): expandedEffective extends to left < 0,
            // so applyGuidedStickerCutout must receive validX0 > 0 to clip off-page padding in Guided Filter too!
            val placement = BubbleGeometry.computeInPlaceStickerPlacement(
                tightRectDp = BubbleGeometry.effectiveRectToViewportDp(
                    rect = maskData!!.tightEffective,
                    contentRectPx = hit.contentRectPx,
                    effectiveW = 1000,
                    effectiveH = 1500,
                    density = hit.density,
                ),
                viewportWidthDp = 540f,
                viewportHeightDp = 960f,
                density = hit.density,
                einkMode = false,
            )
            val sticker = coordinator.composeNaturalStickerFromMemory(
                hit = hit,
                maskData = maskData,
                placement = placement,
                jobEpoch = BubbleDetectorNative.activeEpoch,
            )
            assertNotNull(sticker)
            assertEquals(1, seenCutoutValidBounds.size)
            assertTrue(
                "Left-bleed sticker cutout must clip off-page left padding (validX0 > 0), got ${seenCutoutValidBounds[0]}",
                seenCutoutValidBounds[0].left > 0,
            )
            sticker!!.foreground.recycle()
            sticker.shadow?.recycle()

            // 2. Interior bubble completely inside page -> validBounds256 == [0, 0, 256, 256].
            seenMaskValidBounds.clear()
            BubbleDetectorNative.predictMaskWithValidBoundsOverrideForTest =
                { _, _, _, _, allowModel, _, vx0, vy0, vx1, vy1 ->
                    seenMaskValidBounds.add(Rect(vx0, vy0, vx1, vy1))
                    BubbleMaskPrediction(
                        mask256 = fakeMask.copyOf(),
                        minX = 48,
                        minY = 48,
                        maxX = 208,
                        maxY = 208,
                        area = 160 * 160,
                        usedMicroUNet = allowModel,
                    )
                }
            val interiorBubble = BubbleCandidate(400f, 600f, 160f, 140f, 0.9f, BubbleKind.NORMAL_LIGHT)
            val interiorMask = coordinator.predictNaturalStickerMask(
                makeHit(480f, 670f, display),
                interiorBubble,
                BubbleDetectorNative.activeEpoch,
            )
            assertNotNull(interiorMask)
            assertEquals(listOf(Rect(0, 0, 256, 256)), seenMaskValidBounds)
        } finally {
            display.releaseOwner()
        }
    }

    @Test
    fun stage2GiantBubblePreservesRawTapAndDualWall165xRecenterTowardBubbleCenter() = runBlocking {
        val display = makeDisplayBitmap(Color.WHITE)
        val seenTaps256 = mutableListOf<Pair<Float, Float>>()
        val fakeMask = FloatArray(BubbleDetectorNative.MASK_PIXELS) { 1f }
        // Oversized bubble (width=760 > 0.72*1000) keeps raw tap for BOTH seed and ROI recentering
        // (exact 0.45 * center + 0.55 * tap, NEVER double-pulled to 0.615 / 0.385);
        // then Pass-1 hitting BOTH left & right inner walls (minX=3, maxX=252 @ wallMargin=3) verifies 1.52x + 40% recenter!
        val oversizedBubble = BubbleCandidate(120f, 350f, 760f, 300f, 0.92f, BubbleKind.NORMAL_LIGHT)
        val tapX = 220f
        val tapY = 440f
        val expectedSeed = BubbleGeometry.computeStickerSeed(oversizedBubble, tapX, tapY, 1000, 1500)
        assertEquals("Giant bubble must keep raw tapX", tapX, expectedSeed.x, 1e-4f)
        assertEquals("Giant bubble must keep raw tapY", tapY, expectedSeed.y, 1e-4f)
        val expectedPass1Roi = BubbleGeometry.computeAdaptiveStickerRoi(
            bubble = oversizedBubble,
            effectiveW = 1000,
            effectiveH = 1500,
            tapX = tapX,
            tapY = tapY,
        )
        assertEquals(0.45f * oversizedBubble.centerX + 0.55f * tapX, expectedPass1Roi.centerX(), 1e-2f)
        assertEquals(0.45f * oversizedBubble.centerY + 0.55f * tapY, expectedPass1Roi.centerY(), 1e-2f)
        // Wave A2: coordinator clamps bloated Stage-1 box via sanitizeStage1CandidateForTapRoi
        // around (tapX, tapY) before framing Pass-1 ROI and dual-wall R6 expansion.
        val sanity = BubbleDetectionCoordinator.sanitizeStage1CandidateForTapRoi(
            rect = RectF(oversizedBubble.x, oversizedBubble.y, oversizedBubble.x + oversizedBubble.width, oversizedBubble.y + oversizedBubble.height),
            pageWidth = 1000,
            pageHeight = 1500,
            tapX = tapX,
            tapY = tapY,
        )
        assertTrue(sanity.isBloated && sanity.lockSeedToExactTap)
        val sanitizedBubble = oversizedBubble.copy(
            x = sanity.effectiveRect.left,
            y = sanity.effectiveRect.top,
            width = sanity.effectiveRect.width(),
            height = sanity.effectiveRect.height(),
        )
        val expectedSanitizedPass1Roi = BubbleGeometry.computeAdaptiveStickerRoi(
            bubble = sanitizedBubble,
            effectiveW = 1000,
            effectiveH = 1500,
            tapX = tapX,
            tapY = tapY,
        )
        val expectedPass2Roi = BubbleGeometry.computeExpandedRoiOnWallHit(
            roiEffective = expectedSanitizedPass1Roi,
            minX = 3,
            minY = 78,
            maxX = 252,
            maxY = 178,
            effectiveW = 1000,
            effectiveH = 1500,
            bubbleCenterX = sanitizedBubble.centerX,
            bubbleCenterY = sanitizedBubble.centerY,
        )!!

        BubbleDetectorNative.predictMaskOverrideForTest = { _, tx256, ty256, _, allowModel, _ ->
            seenTaps256.add(tx256 to ty256)
            val isPass1 = seenTaps256.size == 1
            BubbleMaskPrediction(
                mask256 = fakeMask.copyOf(),
                minX = if (isPass1) 3 else 30,
                minY = if (isPass1) 78 else 90,
                maxX = if (isPass1) 252 else 226,
                maxY = if (isPass1) 178 else 166,
                area = if (isPass1) 249 * 100 else 196 * 76,
                usedMicroUNet = allowModel,
            )
        }
        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )
            val maskData = coordinator.predictNaturalStickerMask(
                makeHit(tapX, tapY, display),
                oversizedBubble,
                BubbleDetectorNative.activeEpoch,
            )
            assertNotNull(maskData)
            assertEquals("Dual-wall hit must trigger strictly 1 retry (2 calls total)", 2, seenTaps256.size)

            // Pass-1 tapX256/tapY256 must map the raw tap (lockSeedToExactTap) inside the sanitized local ROI.
            val expTap1X = ((tapX - expectedSanitizedPass1Roi.left) * 256f / expectedSanitizedPass1Roi.width()).coerceIn(0f, 255f)
            val expTap1Y = ((tapY - expectedSanitizedPass1Roi.top) * 256f / expectedSanitizedPass1Roi.height()).coerceIn(0f, 255f)
            assertEquals(expTap1X, seenTaps256[0].first, 1e-2f)
            assertEquals(expTap1Y, seenTaps256[0].second, 1e-2f)

            // Final ROI must match exact 1.52x dual-wall expansion + 40% center pull toward sanitizedBubble.centerX!
            assertEquals(expectedPass2Roi.width(), maskData!!.roiEffective.width(), 1e-2f)
            assertEquals(expectedPass2Roi.centerX(), maskData.roiEffective.centerX(), 1e-2f)
            assertEquals(expectedPass2Roi.centerY(), maskData.roiEffective.centerY(), 1e-2f)
        } finally {
            display.releaseOwner()
        }
    }

    @Test
    fun stage2ComputeStickerSeedFourCasesParityInCoordinator() = runBlocking {
        val display = makeDisplayBitmap(Color.WHITE)
        val seenTaps256 = mutableListOf<Pair<Float, Float>>()
        val fakeMask = FloatArray(BubbleDetectorNative.MASK_PIXELS) { 1f }
        BubbleDetectorNative.predictMaskOverrideForTest = { _, tx256, ty256, _, allowModel, _ ->
            seenTaps256.add(tx256 to ty256)
            BubbleMaskPrediction(
                mask256 = fakeMask.copyOf(),
                minX = 40,
                minY = 40,
                maxX = 216,
                maxY = 216,
                area = 176 * 176,
                usedMicroUNet = allowModel,
            )
        }
        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )

            // Case 1: Normal bubble interior tap -> 0.70 * tap + 0.30 * bubbleCenter inward pull.
            val normalBubble = BubbleCandidate(200f, 300f, 200f, 160f, 0.91f, BubbleKind.NORMAL_LIGHT)
            val normalTapX = 220f
            val normalTapY = 340f
            seenTaps256.clear()
            val normalMask = coordinator.predictNaturalStickerMask(
                makeHit(normalTapX, normalTapY, display),
                normalBubble,
                BubbleDetectorNative.activeEpoch,
            )
            assertNotNull(normalMask)
            assertEquals(1, seenTaps256.size)
            assertEquals(normalBubble.centerX, normalMask!!.roiEffective.centerX(), 1e-2f)
            assertEquals(normalBubble.centerY, normalMask.roiEffective.centerY(), 1e-2f)
            val expNormalSeedX = 0.70f * normalTapX + 0.30f * normalBubble.centerX
            val expNormalSeedY = 0.70f * normalTapY + 0.30f * normalBubble.centerY
            assertEquals(
                ((expNormalSeedX - normalMask.roiEffective.left) * 256f / normalMask.roiEffective.width()).coerceIn(0f, 255f),
                seenTaps256[0].first,
                1e-2f,
            )
            assertEquals(
                ((expNormalSeedY - normalMask.roiEffective.top) * 256f / normalMask.roiEffective.height()).coerceIn(0f, 255f),
                seenTaps256[0].second,
                1e-2f,
            )

            // Case 2: Bloated/giant bubble interior tap -> raw tap locked & ROI clamped to tap-local effectiveRect.
            val giantBubble = BubbleCandidate(120f, 350f, 760f, 300f, 0.92f, BubbleKind.NORMAL_LIGHT)
            val giantTapX = 220f
            val giantTapY = 440f
            val giantSanity = BubbleDetectionCoordinator.sanitizeStage1CandidateForTapRoi(
                rect = RectF(120f, 350f, 880f, 650f),
                pageWidth = 1000,
                pageHeight = 1500,
                tapX = giantTapX,
                tapY = giantTapY,
            )
            seenTaps256.clear()
            val giantMask = coordinator.predictNaturalStickerMask(
                makeHit(giantTapX, giantTapY, display),
                giantBubble,
                BubbleDetectorNative.activeEpoch,
            )
            assertNotNull(giantMask)
            assertEquals(1, seenTaps256.size)
            assertEquals(giantSanity.effectiveRect.centerX(), giantMask!!.roiEffective.centerX(), 1e-2f)
            assertEquals(giantSanity.effectiveRect.centerY(), giantMask.roiEffective.centerY(), 1e-2f)
            assertEquals(
                ((giantTapX - giantMask.roiEffective.left) * 256f / giantMask.roiEffective.width()).coerceIn(0f, 255f),
                seenTaps256[0].first,
                1e-2f,
            )
            assertEquals(
                ((giantTapY - giantMask.roiEffective.top) * 256f / giantMask.roiEffective.height()).coerceIn(0f, 255f),
                seenTaps256[0].second,
                1e-2f,
            )

            // Case 3: Tap outside normal bubble within margin (margin = max(16, 160*0.20) = 32px) -> preserves raw tap.
            val nearTapX = 176f // 24px left of normalBubble.x = 200f (<= 32px margin)
            val nearTapY = 380f
            seenTaps256.clear()
            val nearMask = coordinator.predictNaturalStickerMask(
                makeHit(nearTapX, nearTapY, display),
                normalBubble,
                BubbleDetectorNative.activeEpoch,
            )
            assertNotNull(nearMask)
            assertEquals(1, seenTaps256.size)
            assertEquals(
                ((nearTapX - nearMask!!.roiEffective.left) * 256f / nearMask.roiEffective.width()).coerceIn(0f, 255f),
                seenTaps256[0].first,
                1e-2f,
            )
            assertEquals(
                ((nearTapY - nearMask.roiEffective.top) * 256f / nearMask.roiEffective.height()).coerceIn(0f, 255f),
                seenTaps256[0].second,
                1e-2f,
            )

            // Case 4: Tap far outside normal bubble (beyond 32px margin) -> falls back to bubble.center (128, 128).
            seenTaps256.clear()
            val farMask = coordinator.predictNaturalStickerMask(
                makeHit(820f, 1200f, display),
                normalBubble,
                BubbleDetectorNative.activeEpoch,
            )
            assertNotNull(farMask)
            assertEquals(1, seenTaps256.size)
            assertEquals(128f, seenTaps256[0].first, 1e-2f)
            assertEquals(128f, seenTaps256[0].second, 1e-2f)
        } finally {
            display.releaseOwner()
        }
    }

    @Test
    fun sameBubbleHeadAndTailTapsAndAntiBleedPatch1CandidateListPreservation() = runBlocking {
        val display = makeDisplayBitmap(Color.WHITE)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val fakeMask = FloatArray(BubbleDetectorNative.MASK_PIXELS) { 1f }
        BubbleDetectorNative.predictMaskOverrideForTest = { _, _, _, _, allowModel, _ ->
            BubbleMaskPrediction(
                mask256 = fakeMask.copyOf(),
                minX = 36,
                minY = 36,
                maxX = 220,
                maxY = 220,
                area = 184 * 184,
                usedMicroUNet = allowModel,
            )
        }
        BubbleDetectorNative.applyGuidedCutoutOverrideForTest = { _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _ -> true }

        // 1. Same 3-lobe conjoined bubble tapped at head vs tail produces identical non-oversized ROI & tight bounds.
        val triBubble = BubbleCandidate(200f, 300f, 400f, 400f, 0.93f, BubbleKind.NORMAL_LIGHT)
        // 2. Two tightly-touching 45-deg diagonal bubbles (~28% AABB overlap) MUST remain 2 separate candidates (Patch #1).
        val diagTR = BubbleCandidate(360f, 200f, 220f, 220f, 0.91f, BubbleKind.NORMAL_LIGHT)
        val diagBL = BubbleCandidate(240f, 320f, 220f, 220f, 0.90f, BubbleKind.NORMAL_LIGHT)
        val provider = FakeProvider(onDetectPage = { _, _ -> listOf(diagTR, diagBL) })

        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                detectorProvider = { provider },
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )
            val headMask = coordinator.predictNaturalStickerMask(
                makeHit(240f, 340f, display),
                triBubble,
                BubbleDetectorNative.activeEpoch,
            )
            val tailMask = coordinator.predictNaturalStickerMask(
                makeHit(560f, 660f, display),
                triBubble,
                BubbleDetectorNative.activeEpoch,
            )
            assertNotNull(headMask)
            assertNotNull(tailMask)
            assertEquals(headMask!!.roiEffective, tailMask!!.roiEffective)
            assertEquals(headMask.tightEffective, tailMask.tightEffective)

            // Patch #1: opening popup on top-right diagonal bubble preserves both separate candidates without merging.
            val controller = BubbleSessionController(coordinator, scope)
            val stickerConfig = ReaderBubbleConfig(
                enabled = true,
                triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED,
                displayStyle = BubbleDisplayStyle.NATURAL_STICKER,
            )
            assertTrue(controller.onSingleTap(makeHit(490f, 290f, display), stickerConfig, hudVisible = false))
            controller.awaitPendingJobsForTest()
            val state = controller.popupState.value
            assertNotNull(state)
            assertEquals("Patch #1: diagonal touching bubbles must NEVER be merged", 2, state!!.bubbles.size)
            assertEquals(diagTR, state.currentBubble)
            assertEquals(listOf(diagTR, diagBL), state.bubbles)
        } finally {
            scope.cancel()
            display.releaseOwner()
        }
    }

    @Test
    fun r8cSingleTapNeuralGatedTier2RescueAdmits034AndHardRejectsTier3_020() = runBlocking {
        val display = makeDisplayBitmap(Color.WHITE)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val fakeMask = FloatArray(BubbleDetectorNative.MASK_PIXELS) { 1f }
        val predictCalls = AtomicInteger(0)
        val stage3Accept = AtomicBoolean(true)

        val tier2TextCluster = BubbleCandidate(400f, 600f, 160f, 140f, 0.34f, BubbleKind.NORMAL_LIGHT)
        val tier3BlankFallback = BubbleCandidate(400f, 900f, 160f, 140f, 0.20f, BubbleKind.BOX_NARRATION)
        val provider = FakeProvider(
            onDetectPage = { _, _ -> emptyList() },
            onDetectLocal = { _, tapY, _ ->
                if (tapY < 800f) tier2TextCluster else tier3BlankFallback
            },
        )

        BubbleDetectorNative.isMicroUNetLoadedOverrideForTest = true
        BubbleDetectorNative.predictMaskOverrideForTest = { _, _, _, _, allowModel, _ ->
            predictCalls.incrementAndGet()
            if (!stage3Accept.get()) null else BubbleMaskPrediction(
                mask256 = fakeMask.copyOf(),
                minX = 48,
                minY = 48,
                maxX = 208,
                maxY = 208,
                area = 160 * 160,
                usedMicroUNet = allowModel,
            )
        }
        BubbleDetectorNative.applyGuidedCutoutOverrideForTest = { _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _ -> true }

        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                detectorProvider = { provider },
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )
            val controller = BubbleSessionController(coordinator, scope)
            val stickerTapConfig = ReaderBubbleConfig(
                enabled = true,
                triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED,
                displayStyle = BubbleDisplayStyle.NATURAL_STICKER,
            )

            // 1. Tier-3 blank-area fallback (score=0.20 < 0.34) MUST be hard-rejected so single tap flips page!
            assertFalse(controller.onSingleTap(makeHit(480f, 970f, display), stickerTapConfig, hudVisible = false))
            assertNull(controller.popupState.value)
            assertEquals("Tier-3 0.20 fallback must never enter U-Net Stage-2", 0, predictCalls.get())

            // 2. Tier-2 white-paper text block (score=0.34 >= 0.34, tap strictly inside) is rescued and approved by Stage-2/3/4!
            assertTrue(controller.onSingleTap(makeHit(480f, 670f, display), stickerTapConfig, hudVisible = false))
            controller.awaitPendingJobsForTest()
            assertEquals(1, predictCalls.get())
            assertEquals(tier2TextCluster, controller.popupState.value?.currentBubble)
            controller.dismiss()

            // 3. Tier-2 candidate rejected by Stage-3 neural gate silently returns false (passes through to page turn).
            stage3Accept.set(false)
            assertFalse(controller.onSingleTap(makeHit(480f, 670f, display), stickerTapConfig, hudVisible = false))
            assertNull(controller.popupState.value)

            // 4. CLASSIC_CARD mode must NOT invoke Tier-2 single-tap neural rescue.
            stage3Accept.set(true)
            val localCallsBeforeClassic = provider.localCalls.get()
            assertFalse(
                controller.onSingleTap(
                    makeHit(480f, 670f, display),
                    stickerTapConfig.copy(displayStyle = BubbleDisplayStyle.CLASSIC_CARD),
                    hudVisible = false,
                ),
            )
            assertEquals(localCallsBeforeClassic, provider.localCalls.get())
        } finally {
            scope.cancel()
            display.releaseOwner()
        }
    }

    @Test
    fun dualHeadRimMaskAnd320GridPlumbEndToEndFromPredictToStage4Cutout(): Unit = runBlocking {
        val display = makeDisplayBitmap(Color.WHITE)
        val seenBitmapSide = AtomicInteger(-1)
        val seenCutoutGridSize = AtomicInteger(-1)
        val seenCutoutRimMask = AtomicReference<FloatArray?>(null)
        val mask320 = FloatArray(320 * 320) { 0.9f }
        val rim320 = FloatArray(320 * 320) { 0.75f }

        BubbleDetectorNative.isMicroUNetLoadedOverrideForTest = true
        BubbleDetectorNative.microUNetInputSizeOverrideForTest = 320
        BubbleDetectorNative.microUNetOutChannelsOverrideForTest = 2
        BubbleDetectorNative.predictMaskWithValidBoundsOverrideForTest =
            { roiBmp, _, _, _, allowModel, _, _, _, _, _ ->
                seenBitmapSide.set(roiBmp.width)
                BubbleMaskPrediction(
                    mask256 = mask320.copyOf(),
                    minX = 60,
                    minY = 60,
                    maxX = 260,
                    maxY = 260,
                    area = 200 * 200,
                    usedMicroUNet = allowModel,
                    isDarkBubble = false,
                    rimMask = rim320.copyOf(),
                    gridSize = 320,
                )
            }
        BubbleDetectorNative.applyGuidedCutoutDualOverrideForTest =
            { _, _, _, _, rim, gridSize, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _ ->
                seenCutoutGridSize.set(gridSize)
                seenCutoutRimMask.set(rim)
                true
            }

        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )
            val hit = makeHit(200f, 180f, display)
            val maskData = coordinator.predictNaturalStickerMask(hit, bubbleA, BubbleDetectorNative.activeEpoch)
            assertNotNull(maskData)
            assertEquals("320x320 model must render 320px ROI bitmap", 320, seenBitmapSide.get())
            assertEquals(320, maskData!!.gridSize)
            assertNotNull("Dual-head rimMask must be preserved in NaturalStickerMaskData", maskData.rimMask)
            assertEquals(320 * 320, maskData.rimMask!!.size)

            val placement = BubbleGeometry.computeInPlaceStickerPlacement(
                tightRectDp = RectF(50f, 50f, 150f, 130f),
                viewportWidthDp = 540f,
                viewportHeightDp = 960f,
                density = hit.density,
                einkMode = false,
            )
            val sticker = coordinator.composeNaturalStickerFromMemory(
                hit = hit,
                maskData = maskData,
                placement = placement,
                jobEpoch = BubbleDetectorNative.activeEpoch,
            )
            assertNotNull(sticker)
            assertEquals("Stage-4 cutout must receive gridSize=320", 320, seenCutoutGridSize.get())
            assertNotNull("Stage-4 cutout must receive non-null dual-head rimMask", seenCutoutRimMask.get())
            assertEquals(0.75f, seenCutoutRimMask.get()!![0], 1e-5f)
            sticker!!.foreground.recycle()
            sticker.shadow?.recycle()
        } finally {
            display.releaseOwner()
        }
    }

    @Test
    fun rev441P1_4BackdropLongPressDismissesOnOffPageAndMissAndKeepsSwitchOnHit() = runBlocking {
        val display = makeDisplayBitmap(Color.WHITE)
        try {
            val hit = makeHit(200f, 180f, display)

            // 1. Off-page black margin (hasPageHit == false) -> MUST dismiss popup cleanly without building tapHit.
            var dismissed = 0
            var switched = 0
            var built = 0
            val offPageAction = dispatchBubbleBackdropLongPress(
                hasPageHit = false,
                buildTapHit = { built++; hit },
                onLongPress = { true },
                isStillOpen = { true },
                onSwitched = { switched++ },
                onDismiss = { dismissed++ },
            )
            assertEquals(BackdropLongPressAction.DISMISSED, offPageAction)
            assertEquals(1, dismissed)
            assertEquals(0, switched)
            assertEquals(0, built)

            // 2. In-page blank area miss (onLongPress == false) -> MUST dismiss popup.
            dismissed = 0
            switched = 0
            val missAction = dispatchBubbleBackdropLongPress(
                hasPageHit = true,
                buildTapHit = { hit },
                onLongPress = { false },
                isStillOpen = { true },
                onSwitched = { switched++ },
                onDismiss = { dismissed++ },
            )
            assertEquals(BackdropLongPressAction.DISMISSED, missAction)
            assertEquals(1, dismissed)
            assertEquals(0, switched)

            // 3. In-page new bubble hit (onLongPress == true && isStillOpen == true) -> aligns viewport, zero dismiss!
            dismissed = 0
            switched = 0
            val hitAction = dispatchBubbleBackdropLongPress(
                hasPageHit = true,
                buildTapHit = { hit },
                onLongPress = { true },
                isStillOpen = { true },
                onSwitched = { switched++ },
                onDismiss = { dismissed++ },
            )
            assertEquals(BackdropLongPressAction.SWITCHED, hitAction)
            assertEquals(0, dismissed)
            assertEquals(1, switched)
        } finally {
            display.releaseOwner()
        }
    }

    @Test
    fun arch4TriHead384GridPlumbsEndToEndFromPredictToStage4Cutout(): Unit = runBlocking {
        val display = makeDisplayBitmap(Color.WHITE)
        val seenBitmapSide = AtomicInteger(-1)
        val seenCutoutGridSize = AtomicInteger(-1)
        val seenCutoutRimMask = AtomicReference<FloatArray?>(null)
        val mask384 = FloatArray(384 * 384) { 0.92f }
        val rim384 = FloatArray(384 * 384) { 0.80f }

        BubbleDetectorNative.isMicroUNetLoadedOverrideForTest = true
        BubbleDetectorNative.microUNetInputSizeOverrideForTest = 384
        BubbleDetectorNative.microUNetInChannelsOverrideForTest = 5
        BubbleDetectorNative.microUNetOutChannelsOverrideForTest = 3
        BubbleDetectorNative.predictMaskWithValidBoundsOverrideForTest =
            { roiBmp, _, _, _, allowModel, _, _, _, _, _ ->
                seenBitmapSide.set(roiBmp.width)
                assertEquals(384, roiBmp.height)
                BubbleMaskPrediction(
                    mask256 = mask384.copyOf(),
                    minX = 72,
                    minY = 72,
                    maxX = 312,
                    maxY = 312,
                    area = 240 * 240,
                    usedMicroUNet = allowModel,
                    isDarkBubble = false,
                    rimMask = rim384.copyOf(),
                    gridSize = 384,
                )
            }
        BubbleDetectorNative.applyGuidedCutoutDualOverrideForTest =
            { _, _, _, _, rim, gridSize, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _ ->
                seenCutoutGridSize.set(gridSize)
                seenCutoutRimMask.set(rim)
                true
            }

        try {
            assertEquals(5, BubbleDetectorNative.microUNetInChannels)
            assertEquals(3, BubbleDetectorNative.microUNetOutChannels)
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )
            val hit = makeHit(200f, 180f, display)
            val maskData = coordinator.predictNaturalStickerMask(hit, bubbleA, BubbleDetectorNative.activeEpoch)
            assertNotNull(maskData)
            assertEquals("arch=4 384x384 model must render 384px ROI bitmap", 384, seenBitmapSide.get())
            assertEquals(384, maskData!!.gridSize)
            assertNotNull("arch=4 tri-head must preserve rimMask in NaturalStickerMaskData", maskData.rimMask)
            assertEquals(384 * 384, maskData.rimMask!!.size)

            val placement = BubbleGeometry.computeInPlaceStickerPlacement(
                tightRectDp = RectF(50f, 50f, 150f, 130f),
                viewportWidthDp = 540f,
                viewportHeightDp = 960f,
                density = hit.density,
                einkMode = false,
            )
            val sticker = coordinator.composeNaturalStickerFromMemory(
                hit = hit,
                maskData = maskData,
                placement = placement,
                jobEpoch = BubbleDetectorNative.activeEpoch,
            )
            assertNotNull(sticker)
            assertEquals("Stage-4 cutout must receive gridSize=384", 384, seenCutoutGridSize.get())
            assertNotNull("Stage-4 cutout must receive non-null rimMask", seenCutoutRimMask.get())
            assertEquals(0.80f, seenCutoutRimMask.get()!![0], 1e-5f)
            sticker!!.foreground.recycle()
            sticker.shadow?.recycle()
        } finally {
            display.releaseOwner()
        }
    }

    @Test
    fun arch4Grid384FallbackToClassic256UpdatesGridSizeMinAreaAndStage4Cutout(): Unit = runBlocking {
        val display = makeDisplayBitmap(Color.WHITE)
        val seenBitmapSides = mutableListOf<Int>()
        val seenCutoutGridSize = AtomicInteger(-1)
        val mask256 = FloatArray(256 * 256) { 0.85f }

        BubbleDetectorNative.isMicroUNetLoadedOverrideForTest = true
        BubbleDetectorNative.microUNetInputSizeOverrideForTest = 384
        BubbleDetectorNative.microUNetInChannelsOverrideForTest = 5
        BubbleDetectorNative.microUNetOutChannelsOverrideForTest = 3
        BubbleDetectorNative.predictMaskWithValidBoundsOverrideForTest =
            { roiBmp, _, _, _, _, _, _, _, _, _ ->
                seenBitmapSides.add(roiBmp.width)
                val pass = seenBitmapSides.size
                // Simulate JNI 384 -> 256 bilinear classic fallback: returns gridSize=256, usedMicroUNet=false,
                // area=36 (valid for 256 minArea=24, would fail 384 minArea=54!), hitting right wall on pass 1!
                BubbleMaskPrediction(
                    mask256 = mask256.copyOf(),
                    minX = 48,
                    minY = 48,
                    maxX = if (pass == 1) 252 else 208,
                    maxY = 208,
                    area = 36,
                    usedMicroUNet = false,
                    isDarkBubble = false,
                    rimMask = null,
                    gridSize = 256,
                )
            }
        BubbleDetectorNative.applyGuidedCutoutDualOverrideForTest =
            { _, _, _, _, rim, gridSize, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _ ->
                assertNull("Classic fallback must not supply rimMask", rim)
                seenCutoutGridSize.set(gridSize)
                true
            }

        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )
            val hit = makeHit(200f, 180f, display)
            val maskData = coordinator.predictNaturalStickerMask(hit, bubbleA, BubbleDetectorNative.activeEpoch)
            assertNotNull("Classic 256 fallback with area=36 must be accepted", maskData)
            assertEquals("Pass-1 renders 384, R6 hop-1 switches directly to 256 after classic fallback", listOf(384, 256), seenBitmapSides)
            assertEquals(256, maskData!!.gridSize)
            assertFalse(maskData.usedMicroUNet)
            assertNull(maskData.rimMask)

            val placement = BubbleGeometry.computeInPlaceStickerPlacement(
                tightRectDp = RectF(50f, 50f, 150f, 130f),
                viewportWidthDp = 540f,
                viewportHeightDp = 960f,
                density = hit.density,
                einkMode = false,
            )
            val sticker = coordinator.composeNaturalStickerFromMemory(
                hit = hit,
                maskData = maskData,
                placement = placement,
                jobEpoch = BubbleDetectorNative.activeEpoch,
            )
            assertNotNull(sticker)
            assertEquals("Stage-4 cutout must receive fallback gridSize=256", 256, seenCutoutGridSize.get())
            sticker!!.foreground.recycle()
            sticker.shadow?.recycle()
        } finally {
            display.releaseOwner()
        }
    }

    @Test
    fun gateBrokenBubbleNoPanelSwallow(): Unit = runBlocking {
        val display = makeDisplayBitmap(Color.WHITE)
        val fakeMask = FloatArray(BubbleDetectorNative.MASK_PIXELS) { 1f }
        val predictCalls = AtomicInteger(0)

        // Direct helper boundary assertions for R6 breakers.
        assertTrue(BubbleDetectionCoordinator.shouldAcceptR6ExpandedHop(1000f, 2350f, 300f, 300f, 1000, 1500))
        assertFalse(BubbleDetectionCoordinator.shouldAcceptR6ExpandedHop(1000f, 2351f, 300f, 300f, 1000, 1500))
        assertFalse(BubbleDetectionCoordinator.shouldAcceptR6ExpandedHop(1000f, 1500f, 621f, 631f, 1000, 1500))
        // Wide single-axis banner (W > 62%, H <= 42%) with safe area ratio is NOT a half-panel swallow.
        assertTrue(BubbleDetectionCoordinator.shouldAcceptR6ExpandedHop(1000f, 1500f, 700f, 400f, 1000, 1500))
        assertFalse(BubbleDetectionCoordinator.canAttemptSecondR6Hop(219f, 100f))
        assertTrue(BubbleDetectionCoordinator.canAttemptSecondR6Hop(220f, 100f))
        assertFalse(BubbleDetectionCoordinator.canAttemptSecondR6Hop(100f, 219f))
        assertTrue(BubbleDetectionCoordinator.canAttemptSecondR6Hop(100f, 220f))

        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )

            // Scenario 1 (Area blowup breaker): Hop 0 clean single bubble hits right wall; Hop 1 bleeds
            // through broken outline into neighbor (> 2.35x effective area, still below 62%x42% panel cap)
            // -> MUST trip breaker and roll back cleanly to Hop 0 (never null, never Hop 1 giant box)!
            val normalBubble = BubbleCandidate(350f, 500f, 160f, 140f, 0.9f, BubbleKind.NORMAL_LIGHT)
            val normalHit = makeHit(430f, 570f, display)
            val normalPass1Roi = BubbleGeometry.computeAdaptiveStickerRoi(
                normalBubble, 1000, 1500, tapX = 430f, tapY = 570f,
            )
            predictCalls.set(0)
            BubbleDetectorNative.predictMaskOverrideForTest = { _, _, _, _, allowModel, _ ->
                if (predictCalls.incrementAndGet() == 1) {
                    BubbleMaskPrediction(
                        mask256 = fakeMask.copyOf(),
                        minX = 60,
                        minY = 80,
                        maxX = 253,
                        maxY = 180,
                        area = 193 * 100,
                        usedMicroUNet = allowModel,
                    )
                } else {
                    // Expanded 1.42x ROI with grid area 220*190 => effArea ratio = (41800/19300)*1.42^2 ~= 4.37x > 2.35x.
                    BubbleMaskPrediction(
                        mask256 = fakeMask.copyOf(),
                        minX = 20,
                        minY = 30,
                        maxX = 240,
                        maxY = 220,
                        area = 220 * 190,
                        usedMicroUNet = allowModel,
                    )
                }
            }
            val areaBrokenResult = coordinator.predictNaturalStickerMask(
                normalHit, normalBubble, BubbleDetectorNative.activeEpoch,
            )
            assertNotNull("Area blowup breaker must preserve Hop 0 instead of returning null", areaBrokenResult)
            assertEquals(2, predictCalls.get())
            assertEquals(normalPass1Roi.width(), areaBrokenResult!!.roiEffective.width(), 1e-2f)
            assertEquals(normalPass1Roi.left, areaBrokenResult.roiEffective.left, 1e-2f)
            val hop0Scale = normalPass1Roi.width() / 256f
            assertEquals(
                (normalPass1Roi.left + 60f * hop0Scale).coerceIn(0f, 1000f),
                areaBrokenResult.tightEffective.left,
                1e-2f,
            )
            assertEquals(
                (normalPass1Roi.left + 253f * hop0Scale).coerceIn(0f, 1000f),
                areaBrokenResult.tightEffective.right,
                1e-2f,
            )

            // Scenario 2 (Half-panel swallow breaker): Non-bloated large bubble (418x500: w<=0.42W, h<=0.36H,
            // area=0.139<=0.14) expands 1.42x on Hop 1 so tight bounds exceed 62% effW AND 42% effH
            // (739px > 620px && 657px > 630px) while area ratio stays <= 2.35x -> MUST roll back cleanly to Hop 0!
            val largeBubble = BubbleCandidate(190f, 200f, 418f, 500f, 0.9f, BubbleKind.NORMAL_LIGHT)
            val largeHit = makeHit(400f, 450f, display)
            val largePass1Roi = BubbleGeometry.computeAdaptiveStickerRoi(
                largeBubble, 1000, 1500, tapX = 400f, tapY = 450f,
            ) // width = 740f
            predictCalls.set(0)
            BubbleDetectorNative.predictMaskOverrideForTest = { _, _, _, _, allowModel, _ ->
                if (predictCalls.incrementAndGet() == 1) {
                    BubbleMaskPrediction(
                        mask256 = fakeMask.copyOf(),
                        minX = 40,
                        minY = 50,
                        maxX = 253,
                        maxY = 206,
                        area = 213 * 156,
                        usedMicroUNet = allowModel,
                    )
                } else {
                    // Expanded 1.42x ROI (1050.8px): 180x160 grid => 738.8x656.8 eff px (> 620 & > 630),
                    // while effArea ratio = (28800/33228) * 1.42^2 ~= 1.75x <= 2.35x.
                    BubbleMaskPrediction(
                        mask256 = fakeMask.copyOf(),
                        minX = 30,
                        minY = 40,
                        maxX = 210,
                        maxY = 200,
                        area = 180 * 160,
                        usedMicroUNet = allowModel,
                    )
                }
            }
            val panelSwallowResult = coordinator.predictNaturalStickerMask(
                largeHit, largeBubble, BubbleDetectorNative.activeEpoch,
            )
            assertNotNull("Panel-swallow breaker must preserve Hop 0 instead of returning null", panelSwallowResult)
            assertEquals(2, predictCalls.get())
            assertEquals(largePass1Roi.width(), panelSwallowResult!!.roiEffective.width(), 1e-2f)
            assertEquals(largePass1Roi.left, panelSwallowResult.roiEffective.left, 1e-2f)
            val largeHop0Scale = largePass1Roi.width() / 256f
            assertEquals(
                (largePass1Roi.left + 40f * largeHop0Scale).coerceIn(0f, 1000f),
                panelSwallowResult.tightEffective.left,
                1e-2f,
            )
            assertEquals(
                (largePass1Roi.left + 253f * largeHop0Scale).coerceIn(0f, 1000f),
                panelSwallowResult.tightEffective.right,
                1e-2f,
            )

            // Scenario 3 (Hop-2 slender-strip aspect gate):
            // 3a. Square bubble (aspect 1.33 < 2.2f) runs at most 1 hop (2 calls).
            predictCalls.set(0)
            BubbleDetectorNative.predictMaskOverrideForTest = { _, _, _, _, allowModel, _ ->
                predictCalls.incrementAndGet()
                BubbleMaskPrediction(
                    mask256 = fakeMask.copyOf(),
                    minX = 55,
                    minY = 50,
                    maxX = 255,
                    maxY = 200,
                    area = 200 * 150,
                    usedMicroUNet = allowModel,
                )
            }
            val squareRes = coordinator.predictNaturalStickerMask(
                normalHit, normalBubble, BubbleDetectorNative.activeEpoch,
            )
            assertNotNull(squareRes)
            assertEquals("Square bubble (aspect < 2.2f) must run at most 1 hop (2 calls)", 2, predictCalls.get())
            assertEquals(normalPass1Roi.width() * 1.42f, squareRes!!.roiEffective.width(), 1e-2f)

            // 3b. Vertical slender strip (70x224, aspect 3.20 >= 2.2f) is allowed to run Hop 2 (3 calls)!
            predictCalls.set(0)
            BubbleDetectorNative.predictMaskOverrideForTest = { _, _, _, _, allowModel, _ ->
                predictCalls.incrementAndGet()
                BubbleMaskPrediction(
                    mask256 = fakeMask.copyOf(),
                    minX = 95,
                    minY = 30,
                    maxX = 165,
                    maxY = 254,
                    area = 70 * 224,
                    usedMicroUNet = allowModel,
                )
            }
            val slenderRes = coordinator.predictNaturalStickerMask(
                normalHit, normalBubble, BubbleDetectorNative.activeEpoch,
            )
            assertNotNull(slenderRes)
            assertEquals("Slender strip (aspect >= 2.2f) must be permitted to run Hop 2 (3 calls)", 3, predictCalls.get())
            assertEquals(normalPass1Roi.width() * 1.42f * 1.42f, slenderRes!!.roiEffective.width(), 1e-2f)
        } finally {
            display.releaseOwner()
        }
    }

    @Test
    fun gateFramelessNoForeignBarAndInteriorRescue(): Unit = runBlocking {
        val display = makeDisplayBitmap(Color.WHITE)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val fakeMask = FloatArray(BubbleDetectorNative.MASK_PIXELS) { 1f }
        val predictCalls = AtomicInteger(0)

        val candidateRef = AtomicReference<BubbleCandidate?>(null)
        val provider = FakeProvider(
            onDetectPage = { _, _ -> emptyList() },
            onDetectLocal = { _, _, _ -> candidateRef.get() },
        )

        BubbleDetectorNative.isMicroUNetLoadedOverrideForTest = true
        BubbleDetectorNative.predictMaskOverrideForTest = { _, _, _, _, allowModel, _ ->
            predictCalls.incrementAndGet()
            BubbleMaskPrediction(
                mask256 = fakeMask.copyOf(),
                minX = 48,
                minY = 48,
                maxX = 208,
                maxY = 208,
                area = 160 * 160,
                usedMicroUNet = allowModel,
            )
        }
        BubbleDetectorNative.applyGuidedCutoutOverrideForTest = { _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _ -> true }

        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                detectorProvider = { provider },
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )
            val controller = BubbleSessionController(coordinator, scope)
            val stickerTapConfig = ReaderBubbleConfig(
                enabled = true,
                triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED,
                displayStyle = BubbleDisplayStyle.NATURAL_STICKER,
            )

            // 1. score = 0.33f (< 0.34f) with interior tap -> strictly rejected, returns false!
            val subThresholdCand = BubbleCandidate(400f, 600f, 160f, 140f, 0.33f, BubbleKind.NORMAL_LIGHT)
            candidateRef.set(subThresholdCand)
            assertFalse(
                "R8-c must reject score=0.33f (< 0.34f)",
                controller.onSingleTap(makeHit(480f, 670f, display), stickerTapConfig, hudVisible = false),
            )
            assertNull(controller.popupState.value)
            assertEquals("score=0.33f must never enter Stage-2/3/4", 0, predictCalls.get())

            // 2. score = 0.35f (>= 0.34f) but tap is 2px outside candidate (borderDistance == 2f > 0f,
            //    well inside legacy 12px toleranceEffectivePx) -> strictly rejected so margin taps turn page!
            val highScoreCand = BubbleCandidate(400f, 600f, 160f, 140f, 0.35f, BubbleKind.NORMAL_LIGHT)
            candidateRef.set(highScoreCand)
            assertEquals(2f, highScoreCand.borderDistanceTo(398f, 670f), 1e-4f)
            assertFalse(
                "R8-c must strictly reject exterior tap (borderDistance=2px > 0f) even within legacy 12px tolerance",
                controller.onSingleTap(makeHit(398f, 670f, display), stickerTapConfig, hudVisible = false),
            )
            assertNull(controller.popupState.value)
            assertEquals("Exterior margin tap must never enter Stage-2/3/4", 0, predictCalls.get())

            // 3. score = 0.34f and tap strictly on border (borderDistance == 0f) -> admitted into Stage-2/3/4!
            val boundaryCand = BubbleCandidate(400f, 600f, 160f, 140f, 0.34f, BubbleKind.NORMAL_LIGHT)
            candidateRef.set(boundaryCand)
            assertEquals(0f, boundaryCand.borderDistanceTo(400f, 670f), 1e-4f)
            assertTrue(
                "R8-c must admit score=0.34f when tap is strictly on candidate border (borderDistance == 0f)",
                controller.onSingleTap(makeHit(400f, 670f, display), stickerTapConfig, hudVisible = false),
            )
            controller.awaitPendingJobsForTest()
            assertEquals(1, predictCalls.get())
            assertEquals(boundaryCand, controller.popupState.value?.currentBubble)
            controller.dismiss()

            // 4. score = 0.34f and tap strictly inside candidate (borderDistance < 0f) -> admitted into Stage-2/3/4!
            assertTrue(boundaryCand.borderDistanceTo(480f, 670f) < 0f)
            assertTrue(
                "R8-c must admit score=0.34f when tap is strictly inside candidate",
                controller.onSingleTap(makeHit(480f, 670f, display), stickerTapConfig, hudVisible = false),
            )
            controller.awaitPendingJobsForTest()
            assertEquals(2, predictCalls.get())
            assertEquals(boundaryCand, controller.popupState.value?.currentBubble)
            controller.dismiss()

            // 5. P2-1 fail-closed: NaN score or NaN box/tap coordinates must strictly return false!
            val nanScoreCand = BubbleCandidate(400f, 600f, 160f, 140f, Float.NaN, BubbleKind.NORMAL_LIGHT)
            candidateRef.set(nanScoreCand)
            assertFalse(
                "R8-c must fail-closed when custom SPI returns score=Float.NaN",
                controller.onSingleTap(makeHit(480f, 670f, display), stickerTapConfig, hudVisible = false),
            )
            assertNull(controller.popupState.value)
            assertEquals("score=Float.NaN must never enter Stage-2/3/4", 2, predictCalls.get())

            val nanBoxCand = BubbleCandidate(Float.NaN, 600f, 160f, 140f, 0.85f, BubbleKind.NORMAL_LIGHT)
            candidateRef.set(nanBoxCand)
            assertTrue(nanBoxCand.borderDistanceTo(480f, 670f).isNaN())
            assertFalse(
                "R8-c must fail-closed when custom SPI returns candidate rect with Float.NaN",
                controller.onSingleTap(makeHit(480f, 670f, display), stickerTapConfig, hudVisible = false),
            )
            assertNull(controller.popupState.value)
            assertEquals("NaN candidate rect must never enter Stage-2/3/4", 2, predictCalls.get())

            candidateRef.set(highScoreCand)
            assertTrue(highScoreCand.borderDistanceTo(Float.NaN, 670f).isNaN())
            assertFalse(
                "R8-c must fail-closed when tap coordinates contain Float.NaN",
                controller.onSingleTap(makeHit(Float.NaN, 670f, display), stickerTapConfig, hudVisible = false),
            )
            assertNull(controller.popupState.value)
            assertEquals("NaN tap coordinates must never enter Stage-2/3/4", 2, predictCalls.get())
        } finally {
            scope.cancel()
            display.releaseOwner()
        }
    }

    @Test
    fun modeBTapCentered384NeuralFallbackRescuesCvMissAndPassesThroughBlank(): Unit = runBlocking {
        val display = makeDisplayBitmap(Color.WHITE)
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        val mask384 = FloatArray(384 * 384) { 0.90f }
        val rim384 = FloatArray(384 * 384) { 0.75f }
        val seenBitmapSide = AtomicInteger(-1)
        val seenTapX = AtomicReference(-1f)
        val seenTapY = AtomicReference(-1f)
        val predictCalls = AtomicInteger(0)
        val neuralMode = AtomicReference("neural_hit")

        // Both FastROI and detectLocalSeed miss completely (simulating CV miss on a real bubble).
        val provider = FakeProvider(
            onDetectPage = { _, _ -> emptyList() },
            onDetectLocal = { _, _, _ -> null },
        )

        BubbleDetectorNative.isMicroUNetLoadedOverrideForTest = true
        BubbleDetectorNative.microUNetInputSizeOverrideForTest = 384
        BubbleDetectorNative.microUNetInChannelsOverrideForTest = 5
        BubbleDetectorNative.microUNetOutChannelsOverrideForTest = 3
        BubbleDetectorNative.predictMaskWithValidBoundsOverrideForTest =
            { roiBmp, tx, ty, _, _, _, _, _, _, _ ->
                predictCalls.incrementAndGet()
                seenBitmapSide.set(roiBmp.width)
                seenTapX.set(tx)
                seenTapY.set(ty)
                when (neuralMode.get()) {
                    "neural_hit" -> BubbleMaskPrediction(
                        mask256 = mask384.copyOf(),
                        minX = 112,
                        minY = 112,
                        maxX = 272,
                        maxY = 272,
                        area = 160 * 160,
                        usedMicroUNet = true,
                        isDarkBubble = false,
                        rimMask = rim384.copyOf(),
                        gridSize = 384,
                    )
                    "classic_fallback" -> BubbleMaskPrediction(
                        mask256 = FloatArray(256 * 256) { 0.85f },
                        minX = 64,
                        minY = 64,
                        maxX = 192,
                        maxY = 192,
                        area = 128 * 128,
                        usedMicroUNet = false,
                        gridSize = 256,
                    )
                    else -> null
                }
            }
        BubbleDetectorNative.applyGuidedCutoutDualOverrideForTest =
            { _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _ -> true }

        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                detectorProvider = { provider },
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )
            val controller = BubbleSessionController(coordinator, scope)
            val modeBConfig = ReaderBubbleConfig(
                enabled = true,
                triggerMode = BubbleTriggerMode.LONG_PRESS_BUBBLE,
                displayStyle = BubbleDisplayStyle.NATURAL_STICKER,
            )

            // 1. CV misses completely, neural 384px tap-centered fallback finds a real bubble -> opens cleanly!
            val hit = makeHit(500f, 700f, display)
            assertTrue(
                "Mode B must rescue CV miss via 384px tap-centered neural fallback",
                controller.onLongPress(hit, modeBConfig),
            )
            assertEquals(1, predictCalls.get())
            assertEquals(384, seenBitmapSide.get())
            assertEquals(192f, seenTapX.get(), 1.5f)
            assertEquals(192f, seenTapY.get(), 1.5f)
            val opened = controller.popupState.value
            assertNotNull(opened)
            assertEquals(1, opened!!.bubbles.size)
            // Tight neural box replaces synthetic candidate box.
            assertTrue(opened.currentBubble.width in 150f..220f)
            controller.dismiss()

            // 2. Classic 256 fallback (usedMicroUNet=false) MUST be rejected on Mode B CV miss so blank passes through.
            neuralMode.set("classic_fallback")
            assertFalse(
                "Mode B tap-centered fallback must reject non-neural classic fallback",
                controller.onLongPress(hit, modeBConfig),
            )
            assertNull(controller.popupState.value)

            // 3. Stage-3 neural reject (blank artwork) -> returns false so page actions menu opens cleanly!
            neuralMode.set("blank_null")
            assertFalse(
                "Mode B tap-centered fallback must return false on blank negative",
                controller.onLongPress(hit, modeBConfig),
            )
            assertNull(controller.popupState.value)
        } finally {
            scope.cancel()
            display.releaseOwner()
        }
    }

    @Test
    fun oversizedCvBoxStage3RejectOrHalfPanelSwallowRecoversViaTapCentered384NeuralFallback(): Unit = runBlocking {
        val display = makeDisplayBitmap(Color.WHITE)
        val mask384 = FloatArray(384 * 384) { 0.90f }
        val rim384 = FloatArray(384 * 384) { 0.75f }
        val callCount = AtomicInteger(0)
        val seenTapX = mutableListOf<Float>()
        val seenTapY = mutableListOf<Float>()

        BubbleDetectorNative.isMicroUNetLoadedOverrideForTest = true
        BubbleDetectorNative.microUNetInputSizeOverrideForTest = 384
        BubbleDetectorNative.microUNetInChannelsOverrideForTest = 5
        BubbleDetectorNative.microUNetOutChannelsOverrideForTest = 3

        val oversizedPanelBox = BubbleCandidate(40f, 80f, 820f, 900f, 0.75f, BubbleKind.NORMAL_LIGHT)
        val hit = makeHit(500f, 700f, display)
        val expectedTapRoi = BubbleGeometry.computeTapCenteredFallbackRoi(500f, 700f, 1000, 1500)!!
        assertEquals(450f, expectedTapRoi.width(), 1e-2f)

        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )

            // Case 1: Initial oversized CV box ROI fails Stage-3 (returns null) ->
            //         retries ONCE at tap-centered 384px ROI and recovers clean tight bubble!
            callCount.set(0)
            seenTapX.clear()
            seenTapY.clear()
            BubbleDetectorNative.predictMaskWithValidBoundsOverrideForTest =
                { roiBmp, tx, ty, _, _, _, _, _, _, _ ->
                    val n = callCount.incrementAndGet()
                    assertEquals(384, roiBmp.width)
                    seenTapX.add(tx)
                    seenTapY.add(ty)
                    if (n == 1) {
                        null
                    } else {
                        BubbleMaskPrediction(
                            mask256 = mask384.copyOf(),
                            minX = 120,
                            minY = 120,
                            maxX = 264,
                            maxY = 264,
                            area = 144 * 144,
                            usedMicroUNet = true,
                            rimMask = rim384.copyOf(),
                            gridSize = 384,
                        )
                    }
                }
            val rescued1 = coordinator.predictNaturalStickerMask(hit, oversizedPanelBox, BubbleDetectorNative.activeEpoch)
            assertNotNull("Oversized CV box Stage-3 reject must recover via tap-centered 384px neural fallback", rescued1)
            assertEquals(2, callCount.get())
            assertEquals(expectedTapRoi.width(), rescued1!!.roiEffective.width(), 1e-2f)
            assertEquals(192f, seenTapX[1], 1.5f)
            assertEquals(192f, seenTapY[1], 1.5f)

            // Case 2: On compact 500x700 page where sanitized Pass-1 ROI (240*1.48=355.2px) still exceeds
            // 62% W && 42% H, half-panel swallow retries ONCE at tap-centered 384px ROI (225px) and returns tight bubble!
            val compactHit = BubbleTapHit(
                book = testBook,
                page = ReaderPage(1, PageSize(500, 700)),
                slotKey = BubblePageSlotKey(
                    bookId = testBook.id,
                    pageNumber = 1,
                    half = PageHalf.FULL,
                    cropBorders = false,
                    rotation = 0,
                    effectiveW = 500,
                    effectiveH = 700,
                ),
                effectiveX = 250f,
                effectiveY = 350f,
                contentRectPx = RectF(0f, 0f, 500f, 700f),
                viewportWidthPx = 540,
                viewportHeightPx = 960,
                density = 2f,
                safeInsetsPx = Rect(0, 32, 0, 24),
                currentZoomRatio = 1f,
                displayBitmap = display,
            )
            val compactOversized = BubbleCandidate(20f, 40f, 410f, 450f, 0.75f, BubbleKind.NORMAL_LIGHT)
            callCount.set(0)
            BubbleDetectorNative.predictMaskWithValidBoundsOverrideForTest =
                { _, _, _, _, _, _, _, _, _, _ ->
                    val n = callCount.incrementAndGet()
                    if (n == 1) {
                        // On 355.2px Pass-1 ROI: 340/384 * 355.2 = 314.5px > 310px (62%*500) && > 294px (42%*700).
                        BubbleMaskPrediction(
                            mask256 = mask384.copyOf(),
                            minX = 20,
                            minY = 20,
                            maxX = 360,
                            maxY = 360,
                            area = 340 * 340,
                            usedMicroUNet = true,
                            rimMask = rim384.copyOf(),
                            gridSize = 384,
                        )
                    } else {
                        BubbleMaskPrediction(
                            mask256 = mask384.copyOf(),
                            minX = 132,
                            minY = 132,
                            maxX = 252,
                            maxY = 252,
                            area = 120 * 120,
                            usedMicroUNet = true,
                            rimMask = rim384.copyOf(),
                            gridSize = 384,
                        )
                    }
                }
            val rescued2 = coordinator.predictNaturalStickerMask(compactHit, compactOversized, BubbleDetectorNative.activeEpoch)
            assertNotNull("Oversized half-panel swallow must recover via tap-centered 384px neural fallback", rescued2)
            assertEquals(2, callCount.get())
            assertTrue("Recovered tight box must be compact, got w=${rescued2!!.tightEffective.width()}", rescued2.tightEffective.width() < 120f)

            // Case 3: Half-panel swallow whose neural fallback also returns null -> must return null!
            callCount.set(0)
            BubbleDetectorNative.predictMaskWithValidBoundsOverrideForTest =
                { _, _, _, _, _, _, _, _, _, _ ->
                    if (callCount.incrementAndGet() == 1) {
                        BubbleMaskPrediction(
                            mask256 = mask384.copyOf(),
                            minX = 20,
                            minY = 20,
                            maxX = 360,
                            maxY = 360,
                            area = 340 * 340,
                            usedMicroUNet = true,
                            rimMask = rim384.copyOf(),
                            gridSize = 384,
                        )
                    } else {
                        null
                    }
                }
            val rejected3 = coordinator.predictNaturalStickerMask(compactHit, compactOversized, BubbleDetectorNative.activeEpoch)
            assertNull("Must reject completely when both oversized panel swallow and tap-centered neural rescue fail", rejected3)
            assertEquals(2, callCount.get())
        } finally {
            display.releaseOwner()
        }
    }

    @Test
    fun waveA2SanitizeStage1CandidateForTapRoiMatchesWebThresholdsAndUnifiesTapFraming(): Unit = runBlocking {
        // 1. Normal box untouched (lockSeedToExactTap == false).
        val normalRect = RectF(200f, 300f, 400f, 460f)
        val normalRes = BubbleDetectionCoordinator.sanitizeStage1CandidateForTapRoi(
            rect = normalRect,
            pageWidth = 1000,
            pageHeight = 1400,
            tapX = 250f,
            tapY = 350f,
        )
        assertFalse(normalRes.isBloated)
        assertFalse(normalRes.lockSeedToExactTap)
        assertEquals(normalRect, normalRes.effectiveRect)

        // Exact boundary (w = 0.42*1000 = 420, h = 460 <= 504, area = 0.138 <= 0.14) untouched.
        val boundaryRes = BubbleDetectionCoordinator.sanitizeStage1CandidateForTapRoi(
            rect = RectF(200f, 200f, 620f, 660f),
            pageWidth = 1000,
            pageHeight = 1400,
            tapX = 300f,
            tapY = 300f,
        )
        assertFalse(boundaryRes.isBloated)
        assertFalse(boundaryRes.lockSeedToExactTap)

        // 2. Bloated width (> 0.42 * pageWidth) -> localSide = 280 clamped around tap.
        val wideRes = BubbleDetectionCoordinator.sanitizeStage1CandidateForTapRoi(
            rect = RectF(100f, 300f, 530f, 500f),
            pageWidth = 1000,
            pageHeight = 1400,
            tapX = 260f,
            tapY = 400f,
        )
        assertTrue(wideRes.isBloated)
        assertTrue(wideRes.lockSeedToExactTap)
        assertEquals(RectF(120f, 300f, 400f, 500f), wideRes.effectiveRect)

        // 3. Bloated height (> 0.36 * pageHeight).
        val tallRes = BubbleDetectionCoordinator.sanitizeStage1CandidateForTapRoi(
            rect = RectF(200f, 100f, 400f, 620f),
            pageWidth = 1000,
            pageHeight = 1400,
            tapX = 300f,
            tapY = 350f,
        )
        assertTrue(tallRes.isBloated)
        assertTrue(tallRes.lockSeedToExactTap)
        assertEquals(RectF(200f, 210f, 400f, 490f), tallRes.effectiveRect)

        // 4. Bloated area (> 0.14) while w <= 0.42*W && h <= 0.36*H.
        val areaRes = BubbleDetectionCoordinator.sanitizeStage1CandidateForTapRoi(
            rect = RectF(200f, 200f, 610f, 690f),
            pageWidth = 1000,
            pageHeight = 1400,
            tapX = 380f,
            tapY = 420f,
        )
        assertTrue(areaRes.isBloated)
        assertTrue(areaRes.lockSeedToExactTap)
        assertEquals(RectF(240f, 280f, 520f, 560f), areaRes.effectiveRect)

        // 5. Low strokeFillRatio bloated box (areaRatio > 0.055 && strokeFillRatio < 0.14).
        val sparseRect = RectF(200f, 200f, 500f, 500f)
        val sparseBloated = BubbleDetectionCoordinator.sanitizeStage1CandidateForTapRoi(
            rect = sparseRect,
            pageWidth = 1000,
            pageHeight = 1400,
            tapX = 350f,
            tapY = 350f,
            strokeFillRatio = 0.09f,
        )
        assertTrue(sparseBloated.isBloated)
        assertTrue(sparseBloated.lockSeedToExactTap)
        assertEquals(RectF(210f, 210f, 490f, 490f), sparseBloated.effectiveRect)

        val sparseHealthy = BubbleDetectionCoordinator.sanitizeStage1CandidateForTapRoi(
            rect = sparseRect,
            pageWidth = 1000,
            pageHeight = 1400,
            tapX = 350f,
            tapY = 350f,
            strokeFillRatio = 0.14f,
        )
        assertFalse(sparseHealthy.isBloated)

        // 6. Edge clamping near page corner, 64x64 minimum, and localSide 240..520 bounds.
        val cornerRes = BubbleDetectionCoordinator.sanitizeStage1CandidateForTapRoi(
            rect = RectF(0f, 0f, 600f, 700f),
            pageWidth = 1000,
            pageHeight = 1400,
            tapX = 10f,
            tapY = 12f,
        )
        assertTrue(cornerRes.isBloated)
        assertEquals(RectF(0f, 0f, 150f, 152f), cornerRes.effectiveRect)

        val thinStripRes = BubbleDetectionCoordinator.sanitizeStage1CandidateForTapRoi(
            rect = RectF(10f, 100f, 42f, 700f),
            pageWidth = 1000,
            pageHeight = 1400,
            tapX = 22f,
            tapY = 300f,
        )
        assertTrue(thinStripRes.isBloated)
        assertTrue(thinStripRes.effectiveRect.width() >= 64f)
        assertTrue(thinStripRes.effectiveRect.left >= 0f && thinStripRes.effectiveRect.right <= 1000f)

        val bigPageRes = BubbleDetectionCoordinator.sanitizeStage1CandidateForTapRoi(
            rect = RectF(100f, 100f, 1500f, 1500f),
            pageWidth = 2400,
            pageHeight = 3200,
            tapX = 800f,
            tapY = 800f,
        )
        assertEquals(520f, bigPageRes.effectiveRect.width(), 1e-3f)
        assertEquals(520f, bigPageRes.effectiveRect.height(), 1e-3f)

        val smallPageRes = BubbleDetectionCoordinator.sanitizeStage1CandidateForTapRoi(
            rect = RectF(20f, 20f, 420f, 420f),
            pageWidth = 600,
            pageHeight = 800,
            tapX = 220f,
            tapY = 220f,
        )
        assertEquals(240f, smallPageRes.effectiveRect.width(), 1e-3f)
        assertEquals(240f, smallPageRes.effectiveRect.height(), 1e-3f)

        // 6b. Off-center panel-bloated box (area > 0.09, min(w,h) > 520, tapOffset > 0.30) clamps around tap,
        //     while genuine large double-lobe bubbles (area <= 0.09) remain untouched.
        val offCenterPanel = BubbleDetectionCoordinator.sanitizeStage1CandidateForTapRoi(
            rect = RectF(1014f, 986f, 1805f, 1747f),
            pageWidth = 2000,
            pageHeight = 2844,
            tapX = 1710f,
            tapY = 1578f,
        )
        assertTrue(offCenterPanel.isBloated)
        assertTrue(offCenterPanel.lockSeedToExactTap)
        assertTrue(offCenterPanel.effectiveRect.width() <= 520f && offCenterPanel.effectiveRect.height() <= 520f)

        val doubleLobeClean = BubbleDetectionCoordinator.sanitizeStage1CandidateForTapRoi(
            rect = RectF(96f, 206f, 661f, 742f),
            pageWidth = 2000,
            pageHeight = 2872,
            tapX = 240f,
            tapY = 503f,
        )
        assertFalse(doubleLobeClean.isBloated)
        assertFalse(doubleLobeClean.lockSeedToExactTap)

        // 7. Coordinator end-to-end: bloated Stage-1 box locks seed to exact tap (0.30 center pull disabled),
        //    and stale tap outside bubble+margin preserves bubble center (Rev441-P1-3).
        val display = makeDisplayBitmap(Color.WHITE)
        val fakeMask = FloatArray(BubbleDetectorNative.MASK_PIXELS) { 1f }
        val seenTaps = mutableListOf<Pair<Float, Float>>()
        BubbleDetectorNative.predictMaskOverrideForTest = { _, tx, ty, _, allowModel, _ ->
            seenTaps.add(tx to ty)
            BubbleMaskPrediction(
                mask256 = fakeMask.copyOf(),
                minX = 48,
                minY = 48,
                maxX = 208,
                maxY = 208,
                area = 160 * 160,
                usedMicroUNet = allowModel,
            )
        }
        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ -> null },
                budget = BubbleRuntimeBudget.STANDARD,
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )
            val bloatedCandidate = BubbleCandidate(100f, 100f, 460f, 520f, 0.85f, BubbleKind.NORMAL_LIGHT)
            val tapX = 180f
            val tapY = 220f
            val resTap = coordinator.predictNaturalStickerMask(
                makeHit(tapX, tapY, display),
                bloatedCandidate,
                BubbleDetectorNative.activeEpoch,
            )
            assertNotNull(resTap)
            assertEquals(260f * 1.48f, resTap!!.roiEffective.width(), 1e-2f)
            val mappedTapX = ((tapX - resTap.roiEffective.left) * 256f / resTap.roiEffective.width()).coerceIn(0f, 255f)
            val mappedTapY = ((tapY - resTap.roiEffective.top) * 256f / resTap.roiEffective.height()).coerceIn(0f, 255f)
            assertEquals(mappedTapX, seenTaps[0].first, 1e-2f)
            assertEquals(mappedTapY, seenTaps[0].second, 1e-2f)

            // Stale tap far outside bubble+margin must NOT clamp ROI toward stale tap.
            seenTaps.clear()
            val resStale = coordinator.predictNaturalStickerMask(
                makeHit(960f, 1450f, display),
                bloatedCandidate,
                BubbleDetectorNative.activeEpoch,
            )
            assertNotNull(resStale)
            assertEquals(bloatedCandidate.centerX, resStale!!.roiEffective.centerX(), 1e-2f)
            assertEquals(bloatedCandidate.centerY, resStale.roiEffective.centerY(), 1e-2f)
            assertEquals(128f, seenTaps[0].first, 1e-2f)
            assertEquals(128f, seenTaps[0].second, 1e-2f)
        } finally {
            display.releaseOwner()
        }
    }

    @Test
    fun offCenterMultiLobeStage1TapBoxRefinementMatchesWebParity() {
        // 1:1 parity with book_c_p011_c34 (2025x2880, merged 960px box 759,1672 547x589, tap 920,1850 -> 768px seed 774,1663 323x454)
        val c34Orig = RectF(759f, 1672f, 759f + 547f, 1672f + 589f)
        assertTrue(
            BubbleDetectionCoordinator.shouldRefineOffCenterMultiLobeStage1TapBox(
                rect = c34Orig,
                pageWidth = 2025,
                pageHeight = 2880,
                tapX = 920f,
                tapY = 1850f,
            ),
        )
        val c34Seed = RectF(774f, 1663f, 774f + 323f, 1663f + 454f)
        assertEquals(
            c34Seed,
            BubbleDetectionCoordinator.selectRefinedStage1TapBox(
                origRect = c34Orig,
                localSeedRect = c34Seed,
                tapX = 920f,
                tapY = 1850f,
            ),
        )

        // Genuine connected twin-lobe bubble (ratio ~1.01 > 0.82) must NOT be shrunk or split.
        val twinSeed = RectF(756f, 1670f, 756f + 550f, 1670f + 590f)
        assertEquals(
            c34Orig,
            BubbleDetectionCoordinator.selectRefinedStage1TapBox(
                origRect = c34Orig,
                localSeedRect = twinSeed,
                tapX = 920f,
                tapY = 1850f,
            ),
        )

        // Centered tap inside large normal bubble (tapOffsetRatio < 0.16) skips refinement completely.
        assertFalse(
            BubbleDetectionCoordinator.shouldRefineOffCenterMultiLobeStage1TapBox(
                rect = c34Orig,
                pageWidth = 2025,
                pageHeight = 2880,
                tapX = 1030f,
                tapY = 1965f,
            ),
        )
    }
}
