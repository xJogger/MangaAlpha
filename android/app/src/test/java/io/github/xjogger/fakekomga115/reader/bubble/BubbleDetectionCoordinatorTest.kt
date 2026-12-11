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
import io.github.xjogger.fakekomga115.bubbleWorkingMaxPixels
import io.github.xjogger.fakekomga115.computeBubbleWorkingSampleSize
import io.github.xjogger.fakekomga115.isBubbleWorkingWithinBudget
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.data.PageSize
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.model.BubbleTriggerMode
import io.github.xjogger.fakekomga115.reader.model.ReaderBubbleConfig
import io.github.xjogger.fakekomga115.reader.viewer.RetainedBitmap
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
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
import java.util.concurrent.atomic.AtomicInteger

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
            val config = ReaderBubbleConfig(enabled = true, triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED)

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
    fun openPopupSwitchesDirectlyToAnotherBubbleAndConsumesBlankTapToClose() = runBlocking {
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

            assertTrue(controller.onSingleTap(makeHit(150f, 150f, display), config, hudVisible = false))
            controller.awaitPendingJobsForTest()
            assertEquals(0, controller.popupState.value?.currentIndex)

            // Tap another bubble while popup is open -> one-step seamless switch!
            assertTrue(controller.onSingleTap(makeHit(700f, 200f, display), config, hudVisible = false))
            assertNotNull(controller.popupState.value)
            assertEquals(1, controller.popupState.value?.currentIndex)
            assertEquals(bubbleB, controller.popupState.value?.currentBubble)

            // Tap blank space while popup is open -> closes popup AND returns true (consumes tap, no accidental page turn!).
            assertTrue(controller.onSingleTap(makeHit(20f, 1450f, display), config, hudVisible = false))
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
    fun lowRamBudgetForcesLocalOnly256AndNeverCallsOpenCachedOnly() = runBlocking {
        val lowRamByMem = BubbleRuntimeBudget.resolve(
            totalMemBytes = 768L * 1024L * 1024L,
            isLowRamDevice = false,
            einkMode = false,
        )
        assertEquals(BubbleBudgetTier.LOW_RAM_LOCAL_ONLY, lowRamByMem.tier)
        assertTrue(lowRamByMem.localOnly)
        assertEquals(256, lowRamByMem.maxWorkingSide)
        assertFalse(lowRamByMem.allowHighResDecodeRegion)
        assertFalse(lowRamByMem.allowFullPageRefinement)

        val lowRamByFlag = BubbleRuntimeBudget.resolve(
            totalMemBytes = 3L * 1024L * 1024L * 1024L,
            isLowRamDevice = true,
            einkMode = false,
        )
        assertTrue(lowRamByFlag.localOnly)
        assertEquals(256, lowRamByFlag.maxWorkingSide)

        val eink = BubbleRuntimeBudget.resolve(
            totalMemBytes = 2L * 1024L * 1024L * 1024L,
            isLowRamDevice = false,
            einkMode = true,
        )
        assertEquals(BubbleBudgetTier.EINK_ON_DEMAND, eink.tier)
        assertEquals(768, eink.maxWorkingSide)
        assertFalse(eink.allowBackgroundPrescan)

        val openCachedCalls = AtomicInteger(0)
        val provider = FakeProvider(onDetectPage = { _, _ -> listOf(bubbleA) })
        val display = makeDisplayBitmap()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Unconfined)
        try {
            val coordinator = BubbleDetectionCoordinator(
                openCachedOnly = { _, _ ->
                    openCachedCalls.incrementAndGet()
                    ByteArrayInputStream(byteArrayOf(1, 2, 3))
                },
                budget = lowRamByMem,
                detectorProvider = { provider },
                workerDispatcher = Dispatchers.Unconfined,
                ioDispatcher = Dispatchers.Unconfined,
            )
            val controller = BubbleSessionController(coordinator, scope)
            val config = ReaderBubbleConfig(enabled = true, triggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED)

            assertTrue(controller.onSingleTap(makeHit(180f, 160f, display), config, hudVisible = false))
            controller.awaitPendingJobsForTest()

            assertEquals(256, provider.lastMaxWorkingSide)
            assertEquals(0, openCachedCalls.get())
            assertTrue(controller.popupState.value!!.localOnly)
            assertNotNull(controller.popupState.value!!.cropBitmap)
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

            // Case 3: Runtime LinkageError during refinement trips circuit breaker and auto-closes open popup.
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
            linkCtrl.onSingleTap(makeHit(180f, 160f, display), config, hudVisible = false)
            linkCtrl.awaitPendingJobsForTest()
            assertTrue(linkCtrl.isCircuitBroken)
            assertNull(linkCtrl.popupState.value)
            assertEquals(1, linkToasts.size)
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
}
