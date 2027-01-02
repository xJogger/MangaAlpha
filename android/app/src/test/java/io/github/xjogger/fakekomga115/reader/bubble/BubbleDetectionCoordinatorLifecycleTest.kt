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
import io.github.xjogger.fakekomga115.BackdropLongPressAction
import io.github.xjogger.fakekomga115.bubbleWorkingMaxPixels
import io.github.xjogger.fakekomga115.computeBubbleWorkingSampleSize
import io.github.xjogger.fakekomga115.dispatchBubbleBackdropLongPress
import io.github.xjogger.fakekomga115.isBubbleWorkingWithinBudget
import io.github.xjogger.fakekomga115.resolveBubbleUnavailableReason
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
class BubbleDetectionCoordinatorLifecycleTest : BubbleDetectionCoordinatorTestSupport() {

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
}
