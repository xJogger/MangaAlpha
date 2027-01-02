/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */
package io.github.xjogger.fakekomga115.reader.bubble

import android.graphics.Color
import android.graphics.Rect
import android.graphics.RectF
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.data.PageSize
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.model.BubbleDisplayStyle
import io.github.xjogger.fakekomga115.reader.model.BubbleTriggerMode
import io.github.xjogger.fakekomga115.reader.model.ReaderBubbleConfig
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class BubbleDetectionCoordinatorHitAndFallbackTest : BubbleDetectionCoordinatorTestSupport() {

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
