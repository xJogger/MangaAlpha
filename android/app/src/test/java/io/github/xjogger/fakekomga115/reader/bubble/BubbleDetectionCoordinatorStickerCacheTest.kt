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
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.model.BubbleDisplayStyle
import io.github.xjogger.fakekomga115.reader.model.BubbleTriggerMode
import io.github.xjogger.fakekomga115.reader.model.ReaderBubbleConfig
import io.github.xjogger.fakekomga115.reader.viewer.RetainedBitmap
import io.github.xjogger.fakekomga115.reader.viewer.ViewerStripTileSlice
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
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
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class BubbleDetectionCoordinatorStickerCacheTest : BubbleDetectionCoordinatorTestSupport() {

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
}
