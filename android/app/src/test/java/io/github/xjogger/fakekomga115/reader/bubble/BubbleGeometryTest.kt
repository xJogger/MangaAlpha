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
import android.graphics.Matrix
import android.graphics.Rect
import android.graphics.RectF
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.model.ReaderBubbleConfig
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import kotlin.math.abs
import kotlin.math.hypot

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class BubbleGeometryTest {

    @Test
    fun effectiveCropToDecoderRegionMatchesMatrixRotationPixelsFor0_90_270Degrees() {
        val rawW = 24
        val rawH = 16
        val source = Bitmap.createBitmap(rawW, rawH, Bitmap.Config.ARGB_8888)
        for (y in 0 until rawH) {
            for (x in 0 until rawW) {
                // Encode unique (x, y) into RGB so any rotational / flip bug mismatches immediately.
                source.setPixel(x, y, Color.rgb(x * 10, y * 15, (x + y) * 5))
            }
        }

        try {
            for (rotation in intArrayOf(0, 90, 270)) {
                val matrix = Matrix().apply { setRotate(rotation.toFloat()) }
                val effectiveBitmap = Bitmap.createBitmap(source, 0, 0, rawW, rawH, matrix, false)
                try {
                    val effW = effectiveBitmap.width
                    val effH = effectiveBitmap.height
                    val effectiveCrop = Rect(3, 2, effW - 4, effH - 5)

                    val decoderRegion = BubbleGeometry.effectiveCropToDecoderRegion(
                        crop = effectiveCrop,
                        sourceRegion = null,
                        effectiveW = effW,
                        effectiveH = effH,
                        rotation = rotation,
                    )

                    // Forward round-trip must be exact (0px error when scales match).
                    val roundTrip = BubbleGeometry.decoderRegionToEffectiveRect(
                        decoderRegion = decoderRegion,
                        sourceRegion = null,
                        effectiveW = effW,
                        effectiveH = effH,
                        rotation = rotation,
                    )
                    assertEquals("rotation=$rotation round-trip mismatch", effectiveCrop, roundTrip)

                    // Extract decoderRegion from unrotated source, rotate it by `rotation`, and compare
                    // every pixel against cropping directly from `effectiveBitmap`.
                    val rawSub = Bitmap.createBitmap(
                        source,
                        decoderRegion.left,
                        decoderRegion.top,
                        decoderRegion.width(),
                        decoderRegion.height(),
                    )
                    val rotatedSub = Bitmap.createBitmap(
                        rawSub,
                        0,
                        0,
                        rawSub.width,
                        rawSub.height,
                        matrix,
                        false,
                    )
                    try {
                        assertEquals("rotation=$rotation crop width", effectiveCrop.width(), rotatedSub.width)
                        assertEquals("rotation=$rotation crop height", effectiveCrop.height(), rotatedSub.height)
                        for (cy in 0 until effectiveCrop.height()) {
                            for (cx in 0 until effectiveCrop.width()) {
                                val expected = effectiveBitmap.getPixel(effectiveCrop.left + cx, effectiveCrop.top + cy)
                                val actual = rotatedSub.getPixel(cx, cy)
                                assertEquals(
                                    "rotation=$rotation pixel mismatch at ($cx,$cy)",
                                    expected,
                                    actual,
                                )
                            }
                        }
                    } finally {
                        if (rotatedSub !== rawSub) rotatedSub.recycle()
                        rawSub.recycle()
                    }
                } finally {
                    if (effectiveBitmap !== source) effectiveBitmap.recycle()
                }
            }
        } finally {
            source.recycle()
        }
    }

    @Test
    fun effectiveCropToDecoderRegionWithSourceRegionRoundTripsWithinOnePixel() {
        // Right half of a 2400x1600 spread with 20px border crop -> 1160x1540 unrotated region.
        val sourceRegion = Rect(1220, 30, 2380, 1570)
        for (rotation in intArrayOf(0, 90, 270)) {
            val effW = if (rotation == 0) sourceRegion.width() else sourceRegion.height()
            val effH = if (rotation == 0) sourceRegion.height() else sourceRegion.width()
            val crop = Rect(120, 210, 560, 790)

            val decoderRect = BubbleGeometry.effectiveCropToDecoderRegion(
                crop = crop,
                sourceRegion = sourceRegion,
                effectiveW = effW,
                effectiveH = effH,
                rotation = rotation,
            )
            assertTrue(
                "decoderRect $decoderRect must stay inside $sourceRegion for rotation=$rotation",
                sourceRegion.contains(decoderRect),
            )
            val roundTrip = BubbleGeometry.decoderRegionToEffectiveRect(
                decoderRegion = decoderRect,
                sourceRegion = sourceRegion,
                effectiveW = effW,
                effectiveH = effH,
                rotation = rotation,
            )
            assertEquals("unscaled split round-trip rotation=$rotation", crop, roundTrip)

            // Also verify scaled logical effective space (half resolution) round-trips within <= 1px.
            val scaledEffW = effW / 2
            val scaledEffH = effH / 2
            val scaledCrop = Rect(60, 105, 280, 395)
            val scaledDecoder = BubbleGeometry.effectiveCropToDecoderRegion(
                crop = scaledCrop,
                sourceRegion = sourceRegion,
                effectiveW = scaledEffW,
                effectiveH = scaledEffH,
                rotation = rotation,
            )
            val scaledRoundTrip = BubbleGeometry.decoderRegionToEffectiveRect(
                decoderRegion = scaledDecoder,
                sourceRegion = sourceRegion,
                effectiveW = scaledEffW,
                effectiveH = scaledEffH,
                rotation = rotation,
            )
            assertTrue(abs(scaledRoundTrip.left - scaledCrop.left) <= 1)
            assertTrue(abs(scaledRoundTrip.top - scaledCrop.top) <= 1)
            assertTrue(abs(scaledRoundTrip.right - scaledCrop.right) <= 1)
            assertTrue(abs(scaledRoundTrip.bottom - scaledCrop.bottom) <= 1)
        }
    }

    @Test
    fun borderDistanceToAndFindBubbleAtUseShortestBorderEuclideanDistance() {
        val large = BubbleCandidate(
            x = 100f,
            y = 100f,
            width = 240f,
            height = 320f,
            score = 0.9f,
            kind = BubbleKind.NORMAL_LIGHT,
        )
        // Signed interior distance is negative; border is 0; exterior is positive Euclidean.
        assertEquals(-120f, large.borderDistanceTo(220f, 260f), 1e-4f)
        assertEquals(-10f, large.borderDistanceTo(110f, 260f), 1e-4f)
        assertEquals(0f, large.borderDistanceTo(100f, 260f), 1e-4f)
        assertEquals(12f, large.borderDistanceTo(352f, 260f), 1e-4f)
        assertEquals(hypot(12f, 12f), large.borderDistanceTo(352f, 432f), 1e-4f)

        val bubbles = listOf(large)
        // 12px outside each edge of a 240x320 bubble MUST hit with tolerancePx = 24
        // (center distance would be >= 132px and falsely miss).
        assertSame(large, BubbleGeometry.findBubbleAt(bubbles, 352f, 260f, 24f))
        assertSame(large, BubbleGeometry.findBubbleAt(bubbles, 88f, 260f, 24f))
        assertSame(large, BubbleGeometry.findBubbleAt(bubbles, 220f, 88f, 24f))
        assertSame(large, BubbleGeometry.findBubbleAt(bubbles, 220f, 432f, 24f))
        // 12px diagonally outside bottom-right corner: hypot(12, 12) ~= 16.97 <= 24.
        assertSame(large, BubbleGeometry.findBubbleAt(bubbles, 352f, 432f, 24f))
        // 25px outside right edge exceeds tolerance=24.
        assertNull(BubbleGeometry.findBubbleAt(bubbles, 365f, 260f, 24f))
        // 20px diagonally outside corner: hypot(20, 20) ~= 28.28 > 24.
        assertNull(BubbleGeometry.findBubbleAt(bubbles, 360f, 440f, 24f))
    }

    @Test
    fun findBubbleAtPrefersSmallerEnclosingInnerBubbleRegardlessOfOrder() {
        val outer = BubbleCandidate(50f, 50f, 300f, 300f, 0.95f, BubbleKind.BOX_NARRATION)
        val inner = BubbleCandidate(120f, 120f, 80f, 70f, 0.80f, BubbleKind.NORMAL_LIGHT)

        // Inner bubble must win when point lies inside both, whether outer is first or second.
        assertSame(inner, BubbleGeometry.findBubbleAt(listOf(outer, inner), 150f, 150f, 16f))
        assertSame(inner, BubbleGeometry.findBubbleAt(listOf(inner, outer), 150f, 150f, 16f))
        // Point inside outer but outside inner selects outer.
        assertSame(outer, BubbleGeometry.findBubbleAt(listOf(outer, inner), 70f, 70f, 16f))
    }

    @Test
    fun computeBubblePopupScaleAligns195AutoZoomTiny176DpNoStretchAndCanvasMemoryCap() {
        // 1:1 parity with web auto-zoom regression: 0.65 * (300 / 100) = 1.95x.
        val auto195 = BubbleGeometry.computeBubblePopupScale(
            cropWidth = 100f,
            cropHeight = 100f,
            contentScale = 1f,
            viewportWidthDp = 300f,
            viewportHeightDp = 300f,
            marginDp = 0f,
            paddingDp = 12f,
            footerHeightDp = 44f,
            zoom = ReaderBubbleConfig.AUTO_ZOOM,
        )
        assertEquals(1.95f, auto195.scale, 1e-4f)
        assertEquals(195f, auto195.contentWidthDp, 1e-3f)
        assertEquals(195f, auto195.contentHeightDp, 1e-3f)

        // Tiny bubble: card widens to minCardWidthDp = 176dp without stretching content canvas!
        val tiny = BubbleGeometry.computeBubblePopupScale(
            cropWidth = 8f,
            cropHeight = 8f,
            contentScale = 1f,
            viewportWidthDp = 390f,
            viewportHeightDp = 844f,
            paddingDp = 12f,
            minCardWidthDp = 176f,
            footerHeightDp = 44f,
            zoom = 3f,
            density = 3f,
        )
        assertEquals(176f, tiny.cardWidthDp, 1e-3f)
        assertEquals(24f, tiny.contentWidthDp, 1e-3f)
        assertEquals(24f, tiny.contentHeightDp, 1e-3f)
        assertEquals(24f + 24f + 44f, tiny.cardHeightDp, 1e-3f)

        // Hard canvas memory ceiling on high-DPR flagship screen (<= 1024px long side & <= 786,432 px).
        val huge = BubbleGeometry.computeBubblePopupScale(
            cropWidth = 900f,
            cropHeight = 900f,
            contentScale = 1f,
            viewportWidthDp = 1200f,
            viewportHeightDp = 1200f,
            paddingDp = 12f,
            footerHeightDp = 44f,
            zoom = 3f,
            density = 3f,
        )
        assertTrue("canvasWidthPx=${huge.canvasWidthPx}", huge.canvasWidthPx <= 1024)
        assertTrue("canvasHeightPx=${huge.canvasHeightPx}", huge.canvasHeightPx <= 1024)
        assertTrue(
            "canvas pixels=${huge.canvasWidthPx.toLong() * huge.canvasHeightPx}",
            huge.canvasWidthPx.toLong() * huge.canvasHeightPx <= 786_432L,
        )
    }

    @Test
    fun chooseBubblePopupPlacementRespectsNotchInsetsAvoidsSourceAndCentersWhenTight() {
        val notchInsets = BubblePopupInsets(top = 48f, right = 16f, bottom = 34f, left = 16f)
        val margin = 8f
        val viewportW = 390f
        val viewportH = 844f

        // Bubble in lower half -> card placed ABOVE source and strictly inside safe notch bounds.
        val above = BubbleGeometry.chooseBubblePopupPlacement(
            sourceDp = RectF(140f, 520f, 240f, 600f),
            cardWidthDp = 240f,
            cardHeightDp = 200f,
            viewportWidthDp = viewportW,
            viewportHeightDp = viewportH,
            insetsDp = notchInsets,
            gapDp = 14f,
            marginDp = margin,
        )
        assertEquals(BubblePopupPlacement.ABOVE, above.placement)
        assertTrue(above.xDp >= notchInsets.left + margin - 1e-3f)
        assertTrue(above.xDp + 240f <= viewportW - notchInsets.right - margin + 1e-3f)
        assertTrue(above.yDp >= notchInsets.top + margin - 1e-3f)
        assertTrue(above.yDp + 200f <= 520f - 14f + 1e-3f)

        // Bubble near top under notch -> card placed BELOW source.
        val below = BubbleGeometry.chooseBubblePopupPlacement(
            sourceDp = RectF(140f, 60f, 240f, 130f),
            cardWidthDp = 240f,
            cardHeightDp = 200f,
            viewportWidthDp = viewportW,
            viewportHeightDp = viewportH,
            insetsDp = notchInsets,
            gapDp = 14f,
            marginDp = margin,
        )
        assertEquals(BubblePopupPlacement.BELOW, below.placement)
        assertTrue(below.yDp >= 130f + 14f - 1e-3f)
        assertTrue(below.yDp + 200f <= viewportH - notchInsets.bottom - margin + 1e-3f)

        // Giant bubble occupying center where none of the 4 sides can fit -> degrades to CENTERED clamped inside safe rect.
        val centered = BubbleGeometry.chooseBubblePopupPlacement(
            sourceDp = RectF(40f, 180f, 350f, 660f),
            cardWidthDp = 320f,
            cardHeightDp = 420f,
            viewportWidthDp = viewportW,
            viewportHeightDp = viewportH,
            insetsDp = notchInsets,
            gapDp = 14f,
            marginDp = margin,
        )
        assertEquals(BubblePopupPlacement.CENTERED, centered.placement)
        assertTrue(centered.xDp >= notchInsets.left + margin - 1e-3f)
        assertTrue(centered.xDp + 320f <= viewportW - notchInsets.right - margin + 1e-3f)
        assertTrue(centered.yDp >= notchInsets.top + margin - 1e-3f)
        assertTrue(centered.yDp + 420f <= viewportH - notchInsets.bottom - margin + 1e-3f)
    }

    @Test
    fun slotKeySourceTokenMatchesInvariant69AndInvalidatesOnAnyTransformChange() {
        val base = BubblePageSlotKey(
            bookId = "book-42",
            pageNumber = 7,
            half = PageHalf.FULL,
            cropBorders = false,
            rotation = 0,
            effectiveW = 1200,
            effectiveH = 1800,
        )
        val token = base.toSourceToken("classic-cv", "classic-cv-1")
        assertTrue(token.startsWith("classic-cv@classic-cv-1|"))
        assertTrue(token.contains("|1200x1800|"))
        assertTrue(token.endsWith("|book-42/7"))

        assertNotEquals(token, base.toSourceToken("ml-onnx", "2.0"))
        assertNotEquals(token, base.copy(half = PageHalf.RIGHT).toSourceToken("classic-cv", "classic-cv-1"))
        assertNotEquals(token, base.copy(cropBorders = true).toSourceToken("classic-cv", "classic-cv-1"))
        assertNotEquals(token, base.copy(rotation = 90).toSourceToken("classic-cv", "classic-cv-1"))
        assertNotEquals(token, base.copy(effectiveW = 1100).toSourceToken("classic-cv", "classic-cv-1"))

        val crop = BubbleGeometry.computeBubbleCropRect(
            BubbleCandidate(100f, 100f, 80f, 60f, 0.9f, BubbleKind.NORMAL_LIGHT),
            effectiveW = 1200,
            effectiveH = 1800,
        )
        assertNotNull(crop)
    }

    @Test
    fun computeInPlaceStickerPlacementScales195And250WithMinimalSafeAreaShiftAndCapsCanvas() {
        val insets = BubblePopupInsets(top = 48f, right = 12f, bottom = 32f, left = 12f)
        val margin = 8f
        val viewportW = 390f
        val viewportH = 844f

        // 1. Centered bubble: default zoom = 1.95x, ZERO center shift!
        val centered = BubbleGeometry.computeInPlaceStickerPlacement(
            tightRectDp = RectF(150f, 350f, 230f, 450f),
            viewportWidthDp = viewportW,
            viewportHeightDp = viewportH,
            insetsDp = insets,
            marginDp = margin,
            zoom = ReaderBubbleConfig.AUTO_ZOOM,
            density = 3f,
            einkMode = false,
        )
        assertEquals(1.95f, centered.scale, 1e-4f)
        assertEquals(190f, centered.originCenterXDp, 1e-3f)
        assertEquals(400f, centered.originCenterYDp, 1e-3f)
        assertEquals(centered.originCenterXDp, centered.clampedCenterXDp, 1e-3f)
        assertEquals(centered.originCenterYDp, centered.clampedCenterYDp, 1e-3f)
        assertEquals(80f * 1.95f, centered.targetWidthDp, 1e-2f)
        assertEquals(100f * 1.95f, centered.targetHeightDp, 1e-2f)

        // 2. Double-tap toggles 1.95x -> 2.5x on same bubble.
        val zoomed25 = BubbleGeometry.computeInPlaceStickerPlacement(
            tightRectDp = RectF(150f, 350f, 230f, 450f),
            viewportWidthDp = viewportW,
            viewportHeightDp = viewportH,
            insetsDp = insets,
            marginDp = margin,
            zoom = BubbleGeometry.DOUBLE_TAP_STICKER_ZOOM,
            density = 3f,
            einkMode = false,
        )
        assertEquals(2.5f, zoomed25.scale, 1e-4f)
        assertEquals(80f * 2.5f, zoomed25.targetWidthDp, 1e-2f)

        // 3. Corner bubble under notch shifts by exact minimum offset to stay strictly within safe bounds.
        val corner = BubbleGeometry.computeInPlaceStickerPlacement(
            tightRectDp = RectF(10f, 40f, 90f, 140f),
            viewportWidthDp = viewportW,
            viewportHeightDp = viewportH,
            insetsDp = insets,
            marginDp = margin,
            zoom = ReaderBubbleConfig.AUTO_ZOOM,
            density = 2f,
            einkMode = false,
        )
        val safeLeft = insets.left + margin
        val safeTop = insets.top + margin
        assertEquals(safeLeft + corner.targetWidthDp * 0.5f, corner.clampedCenterXDp, 1e-2f)
        assertEquals(safeTop + corner.targetHeightDp * 0.5f, corner.clampedCenterYDp, 1e-2f)

        // 4. Giant bubble clamped to safe viewport + canvas memory caps (<= 1024px long side & <= 786,432 px).
        val giant = BubbleGeometry.computeInPlaceStickerPlacement(
            tightRectDp = RectF(0f, 0f, 380f, 700f),
            viewportWidthDp = viewportW,
            viewportHeightDp = viewportH,
            insetsDp = insets,
            marginDp = margin,
            zoom = 2.5f,
            density = 3f,
            einkMode = false,
        )
        val safeW = viewportW - insets.left - insets.right - 2f * margin
        val safeH = viewportH - insets.top - insets.bottom - 2f * margin
        assertTrue(giant.targetWidthDp <= safeW + 1e-2f)
        assertTrue(giant.targetHeightDp <= safeH + 1e-2f)
        assertTrue(giant.canvasWidthPx <= BubbleGeometry.MAX_CANVAS_LONG_SIDE_PX)
        assertTrue(giant.canvasHeightPx <= BubbleGeometry.MAX_CANVAS_LONG_SIDE_PX)
        assertTrue(giant.canvasWidthPx.toLong() * giant.canvasHeightPx <= BubbleGeometry.MAX_CANVAS_PIXELS.toLong())
        assertTrue(giant.padPx >= 2)

        // 5. Adaptive square ROI stays square and centered on bubble.
        val roi = BubbleGeometry.computeAdaptiveStickerRoi(
            BubbleCandidate(100f, 200f, 80f, 120f, 0.9f, BubbleKind.NORMAL_LIGHT),
            effectiveW = 1000,
            effectiveH = 1500,
        )
        assertEquals(roi.width(), roi.height(), 1e-3f)
        assertEquals(140f, roi.centerX(), 1e-3f)
        assertEquals(260f, roi.centerY(), 1e-3f)
    }

    @Test
    fun stage2OversizedCandidateCapsRoiSpanAndRecentersTowardTapWith055Weight() {
        // Page 1000x1500 -> pageMinSide=1000, 0.72*minSide=720, 0.74*minSide=740, 28% pageArea=420_000.
        // 0. Medium-large bubble (600x400: long side 0.60<=0.72, area 240_000<=420_000) is NOT capped!
        val mediumLarge = BubbleCandidate(150f, 300f, 600f, 400f, 0.9f, BubbleKind.NORMAL_LIGHT)
        val roiNormal = BubbleGeometry.computeAdaptiveStickerRoi(
            bubble = mediumLarge,
            effectiveW = 1000,
            effectiveH = 1500,
            tapX = 200f,
            tapY = 350f,
        )
        assertEquals(600f * 1.48f, roiNormal.width(), 1e-2f)
        assertEquals(mediumLarge.centerX, roiNormal.centerX(), 1e-2f)
        assertEquals(mediumLarge.centerY, roiNormal.centerY(), 1e-2f)

        // 1. Long side > 0.72 * pageMinSide (760 > 720) triggers 0.74 cap & 0.45/0.55 tap recenter.
        val giantBySide = BubbleCandidate(100f, 100f, 760f, 300f, 0.9f, BubbleKind.NORMAL_LIGHT)
        val roiSide = BubbleGeometry.computeAdaptiveStickerRoi(
            bubble = giantBySide,
            effectiveW = 1000,
            effectiveH = 1500,
            tapX = 180f,
            tapY = 200f,
        )
        assertEquals(740f, roiSide.width(), 1e-3f)
        assertEquals(740f, roiSide.height(), 1e-3f)
        assertEquals(giantBySide.centerX * 0.45f + 180f * 0.55f, roiSide.centerX(), 1e-2f)
        assertEquals(giantBySide.centerY * 0.45f + 200f * 0.55f, roiSide.centerY(), 1e-2f)

        // 2. Area > 28% pageArea (650x700 = 455_000 > 420_000, max side 700 <= 720) also triggers cap & 0.45/0.55 recenter.
        val giantByArea = BubbleCandidate(150f, 200f, 650f, 700f, 0.85f, BubbleKind.NORMAL_LIGHT)
        val roiArea = BubbleGeometry.computeAdaptiveStickerRoi(
            bubble = giantByArea,
            effectiveW = 1000,
            effectiveH = 1500,
            tapX = 280f,
            tapY = 310f,
        )
        assertEquals(740f, roiArea.width(), 1e-3f)
        assertEquals(giantByArea.centerX * 0.45f + 280f * 0.55f, roiArea.centerX(), 1e-2f)
        assertEquals(giantByArea.centerY * 0.45f + 310f * 0.55f, roiArea.centerY(), 1e-2f)
    }

    @Test
    fun stage2IsOversizedBubbleAndComputeStickerSeedAlignWithWebContract() {
        val effW = 1000
        val effH = 1500
        // Boundary checks for isOversizedBubble (0.72 * 1000 = 720, 0.28 * 1_500_000 = 420_000)
        val normalBoundary = BubbleCandidate(100f, 200f, 720f, 500f, 0.9f, BubbleKind.NORMAL_LIGHT)
        val oversizedBySide = BubbleCandidate(120f, 350f, 760f, 300f, 0.92f, BubbleKind.NORMAL_LIGHT)
        val oversizedByArea = BubbleCandidate(150f, 200f, 650f, 650f, 0.88f, BubbleKind.NORMAL_LIGHT)
        assertEquals(false, BubbleGeometry.isOversizedBubble(normalBoundary, effW, effH))
        assertEquals(true, BubbleGeometry.isOversizedBubble(oversizedBySide, effW, effH))
        assertEquals(true, BubbleGeometry.isOversizedBubble(oversizedByArea, effW, effH))
        assertEquals(false, BubbleGeometry.isOversizedBubble(oversizedBySide, 0, effH))

        // 1. Normal bubble interior tap -> gentle 0.70 * tap + 0.30 * bubbleCenter pull.
        val normal = BubbleCandidate(200f, 300f, 200f, 160f, 0.9f, BubbleKind.NORMAL_LIGHT)
        val insideSeed = BubbleGeometry.computeStickerSeed(normal, 230f, 330f, effW, effH)
        assertEquals(0.70f * 230f + 0.30f * normal.centerX, insideSeed.x, 1e-3f)
        assertEquals(0.70f * 330f + 0.30f * normal.centerY, insideSeed.y, 1e-3f)

        // 2. Giant bubble tap -> preserves raw (tapX, tapY) without 0.70/0.30 inward pull.
        val giantInsideSeed = BubbleGeometry.computeStickerSeed(oversizedBySide, 220f, 440f, effW, effH)
        assertEquals(220f, giantInsideSeed.x, 1e-4f)
        assertEquals(440f, giantInsideSeed.y, 1e-4f)
        val giantAreaSeed = BubbleGeometry.computeStickerSeed(oversizedByArea, 260f, 310f, effW, effH)
        assertEquals(260f, giantAreaSeed.x, 1e-4f)
        assertEquals(310f, giantAreaSeed.y, 1e-4f)

        // 3. Tap outside normal bubble within margin = max(16f, min(w, h) * 0.20f) -> preserves raw tap.
        // normal: min(200, 160) * 0.20 = 32f -> x in [168..432], y in [268..492].
        val nearEdgeSeed = BubbleGeometry.computeStickerSeed(normal, 170f, 380f, effW, effH)
        assertEquals(170f, nearEdgeSeed.x, 1e-4f)
        assertEquals(380f, nearEdgeSeed.y, 1e-4f)
        val nearCornerSeed = BubbleGeometry.computeStickerSeed(normal, 432f, 492f, effW, effH)
        assertEquals(432f, nearCornerSeed.x, 1e-4f)
        assertEquals(492f, nearCornerSeed.y, 1e-4f)

        // Tiny bubble exercises the 16f minimum margin floor: min(50, 40) * 0.20 = 8 < 16 -> margin = 16f.
        val tiny = BubbleCandidate(200f, 300f, 50f, 40f, 0.9f, BubbleKind.NORMAL_LIGHT)
        val tinyNearSeed = BubbleGeometry.computeStickerSeed(tiny, 185f, 320f, effW, effH)
        assertEquals(185f, tinyNearSeed.x, 1e-4f)
        assertEquals(320f, tinyNearSeed.y, 1e-4f)
        val tinyOutsideSeed = BubbleGeometry.computeStickerSeed(tiny, 183f, 320f, effW, effH)
        assertEquals(tiny.centerX, tinyOutsideSeed.x, 1e-4f)
        assertEquals(tiny.centerY, tinyOutsideSeed.y, 1e-4f)

        // 4. Far outside normal bubble (beyond margin) or non-finite tap -> falls back to bubble.center.
        val farSeed = BubbleGeometry.computeStickerSeed(normal, 167f, 380f, effW, effH)
        assertEquals(normal.centerX, farSeed.x, 1e-4f)
        assertEquals(normal.centerY, farSeed.y, 1e-4f)
        val nanSeed = BubbleGeometry.computeStickerSeed(normal, Float.NaN, 380f, effW, effH)
        assertEquals(normal.centerX, nanSeed.x, 1e-4f)
        assertEquals(normal.centerY, nanSeed.y, 1e-4f)
    }

    @Test
    fun stage2R6AnchoredWallHitExpands142xSingleWall152xDualWallAndSupports320And384Grid() {
        val effW = 1000
        val effH = 1500
        val innerRoi = RectF(300f, 400f, 500f, 600f)  // span=200, center=(400, 500), well inside page
        val scale256 = 200f / 256f

        // 1. Clean interior mask strictly inside (4..251) at @256 (wallMargin = 3) -> null (no false retry!).
        assertNull(
            BubbleGeometry.computeExpandedRoiOnWallHit(innerRoi, 4, 4, 251, 251, effW, effH),
        )
        // Explicit boundary check: minX == 4 (previously triggered at wallMargin=6) must NOT trigger expansion!
        assertNull(
            BubbleGeometry.computeExpandedRoiOnWallHit(innerRoi, 4, 40, 249, 220, effW, effH),
        )

        // 2. Left inner wall boundary (minX == 3 @256) -> triggers 1.42x & anchors non-hit right edge at +0.14*oldSpan.
        val expNewSpanSingle = 200f * 1.42f
        val expandedLeftBoundary = BubbleGeometry.computeExpandedRoiOnWallHit(innerRoi, 3, 40, 210, 210, effW, effH)
        assertNotNull(expandedLeftBoundary)
        assertEquals(expNewSpanSingle, expandedLeftBoundary!!.width(), 1e-2f)
        assertEquals(expNewSpanSingle, expandedLeftBoundary.height(), 1e-2f)
        assertEquals((300f + 210f * scale256) + 0.14f * 200f, expandedLeftBoundary.right, 1e-2f)
        assertEquals(500f, expandedLeftBoundary.centerY(), 1e-2f)

        // 3. Right inner wall hit (maxX == 252 @256) -> expands 1.42x & anchors non-hit left edge at maskLeftEff - 0.14*oldSpan.
        val expandedRight = BubbleGeometry.computeExpandedRoiOnWallHit(innerRoi, 40, 40, 252, 220, effW, effH)
        assertNotNull(expandedRight)
        assertEquals(expNewSpanSingle, expandedRight!!.width(), 1e-2f)
        assertEquals(expNewSpanSingle, expandedRight.height(), 1e-2f)
        val expectedLeftAnchor = (300f + 40f * scale256) - 0.14f * 200f
        assertEquals(expectedLeftAnchor, expandedRight.left, 1e-2f)
        assertEquals(500f, expandedRight.centerY(), 1e-2f)

        // 4. Top-left inner wall hit (minX == 3, minY == 2) -> expands 1.42x & anchors right/bottom edges at +0.14*oldSpan.
        val expandedTopLeft = BubbleGeometry.computeExpandedRoiOnWallHit(innerRoi, 3, 2, 210, 210, effW, effH)
        assertNotNull(expandedTopLeft)
        assertEquals(expNewSpanSingle, expandedTopLeft!!.width(), 1e-2f)
        assertEquals((300f + 210f * scale256) + 0.14f * 200f, expandedTopLeft.right, 1e-2f)
        assertEquals((400f + 210f * scale256) + 0.14f * 200f, expandedTopLeft.bottom, 1e-2f)

        // 5. Opposite dual-wall hit on X (hitLeft && hitRight) -> expands 1.52x & pulls X 40% toward bubbleCenterX.
        val expandedDualX = BubbleGeometry.computeExpandedRoiOnWallHit(
            roiEffective = innerRoi,
            minX = 3,
            minY = 40,
            maxX = 252,
            maxY = 220,
            effectiveW = effW,
            effectiveH = effH,
            bubbleCenterX = 480f,
            bubbleCenterY = 500f,
        )
        assertNotNull(expandedDualX)
        assertEquals(200f * 1.52f, expandedDualX!!.width(), 1e-2f)
        assertEquals(200f * 1.52f, expandedDualX.height(), 1e-2f)
        assertEquals(0.60f * 400f + 0.40f * 480f, expandedDualX.centerX(), 1e-2f)
        assertEquals(500f, expandedDualX.centerY(), 1e-2f)

        // 6. Dual-wall hit on Y + single right-wall hit on X -> 1.52x span, Y pulls 40% to bubbleCenterY, X anchors left edge.
        val expandedDualYSingleX = BubbleGeometry.computeExpandedRoiOnWallHit(
            roiEffective = innerRoi,
            minX = 40,
            minY = 3,
            maxX = 252,
            maxY = 253,
            effectiveW = effW,
            effectiveH = effH,
            bubbleCenterX = 480f,
            bubbleCenterY = 620f,
        )
        assertNotNull(expandedDualYSingleX)
        assertEquals(200f * 1.52f, expandedDualYSingleX!!.width(), 1e-2f)
        assertEquals(expectedLeftAnchor, expandedDualYSingleX.left, 1e-2f)
        assertEquals(0.60f * 500f + 0.40f * 620f, expandedDualYSingleX.centerY(), 1e-2f)

        // 7. Dual-wall hit WITHOUT bubbleCenter supplied -> expands 1.52x and keeps original roiCenter.
        val expandedDualNoCenter = BubbleGeometry.computeExpandedRoiOnWallHit(
            innerRoi, 2, 40, 253, 200, effW, effH,
        )
        assertNotNull(expandedDualNoCenter)
        assertEquals(200f * 1.52f, expandedDualNoCenter!!.width(), 1e-2f)
        assertEquals(400f, expandedDualNoCenter.centerX(), 1e-2f)
        assertEquals(500f, expandedDualNoCenter.centerY(), 1e-2f)

        // 8. Dynamic modelSize = 320 -> wallMargin = floor(3 * 320 / 256 + 0.5) = 4 -> (5..314) clean, 4 or 315 hits!
        assertNull(
            BubbleGeometry.computeExpandedRoiOnWallHit(innerRoi, 5, 5, 314, 314, effW, effH, modelSize = 320),
        )
        val expanded320Left = BubbleGeometry.computeExpandedRoiOnWallHit(
            innerRoi, 4, 50, 260, 260, effW, effH, modelSize = 320,
        )
        assertNotNull(expanded320Left)
        assertEquals(200f * 1.42f, expanded320Left!!.width(), 1e-2f)
        val expanded320 = BubbleGeometry.computeExpandedRoiOnWallHit(
            innerRoi, 50, 50, 315, 260, effW, effH, modelSize = 320,
        )
        assertNotNull(expanded320)
        assertEquals(200f * 1.42f, expanded320!!.width(), 1e-2f)
        val scale320 = 200f / 320f
        assertEquals((300f + 50f * scale320) - 0.14f * 200f, expanded320.left, 1e-2f)
        assertEquals(
            Rect(80, 0, 320, 320),
            BubbleGeometry.computeValidMaskBounds(RectF(-50f, 200f, 150f, 400f), effW, effH, modelSize = 320),
        )

        // 9. Dynamic modelSize = 384 -> wallMargin = floor(3 * 384 / 256 + 0.5) = 5 -> (6..377) clean, 5 or 378 hits!
        assertNull(
            BubbleGeometry.computeExpandedRoiOnWallHit(innerRoi, 6, 6, 377, 377, effW, effH, modelSize = 384),
        )
        val expanded384Left = BubbleGeometry.computeExpandedRoiOnWallHit(
            innerRoi, 5, 60, 300, 300, effW, effH, modelSize = 384,
        )
        assertNotNull(expanded384Left)
        assertEquals(200f * 1.42f, expanded384Left!!.width(), 1e-2f)
        val expanded384Right = BubbleGeometry.computeExpandedRoiOnWallHit(
            innerRoi, 60, 60, 378, 300, effW, effH, modelSize = 384,
        )
        assertNotNull(expanded384Right)
        assertEquals(200f * 1.42f, expanded384Right!!.width(), 1e-2f)
        val scale384 = 200f / 384f
        assertEquals((300f + 60f * scale384) - 0.14f * 200f, expanded384Right.left, 1e-2f)

        // 10. Touching REAL physical left/top page edge (roi.left <= pageEdgeEps) -> null (no pointless retry!).
        val leftEdgeRoi = RectF(0f, 500f, 200f, 700f)
        assertNull(
            BubbleGeometry.computeExpandedRoiOnWallHit(leftEdgeRoi, 0, 40, 200, 200, effW, effH),
        )
        val rightEdgeRoi = RectF(800f, 500f, 1005f, 705f)
        assertNull(
            BubbleGeometry.computeExpandedRoiOnWallHit(rightEdgeRoi, 40, 40, 256, 200, effW, effH),
        )
    }

    @Test
    fun computeLocalSearchRoiUses280Min720MaxRadiusAnd065RatioDefaultsWithEdgeClamping() {
        // 1. Large 1600x2400 page: 0.65 * 1600 = 1040 -> clamped to maxRadius = 720 => 1440x1440 ROI.
        val largePageRoi = BubbleGeometry.computeLocalSearchRoi(
            tapEffectiveX = 800f,
            tapEffectiveY = 1200f,
            effectiveW = 1600,
            effectiveH = 2400,
            bitmapW = 1600,
            bitmapH = 2400,
        )
        assertNotNull(largePageRoi)
        assertEquals(1440, largePageRoi!!.width())
        assertEquals(1440, largePageRoi.height())
        assertEquals(Rect(80, 480, 1520, 1920), largePageRoi)

        // 2. Medium 800x1200 page: 0.65 * 800 = 520 (within 280..720) => sw=min(800, 1040)=800, sh=1040.
        val mediumPageRoi = BubbleGeometry.computeLocalSearchRoi(
            tapEffectiveX = 400f,
            tapEffectiveY = 600f,
            effectiveW = 800,
            effectiveH = 1200,
            bitmapW = 800,
            bitmapH = 1200,
        )
        assertNotNull(mediumPageRoi)
        assertEquals(800, mediumPageRoi!!.width())
        assertEquals(1040, mediumPageRoi.height())
        assertEquals(Rect(0, 80, 800, 1120), mediumPageRoi)

        // 3. Narrow 400x900 page: 0.65 * 400 = 260 -> clamped up to minRadius = 280 => sw=400, sh=560.
        val narrowPageRoi = BubbleGeometry.computeLocalSearchRoi(
            tapEffectiveX = 200f,
            tapEffectiveY = 450f,
            effectiveW = 400,
            effectiveH = 900,
            bitmapW = 400,
            bitmapH = 900,
        )
        assertNotNull(narrowPageRoi)
        assertEquals(400, narrowPageRoi!!.width())
        assertEquals(560, narrowPageRoi.height())
        assertEquals(Rect(0, 170, 400, 730), narrowPageRoi)

        // 4. Edge tap near top-left clamps to (0, 0) without truncating 1440x1440 window span.
        val edgeRoi = BubbleGeometry.computeLocalSearchRoi(
            tapEffectiveX = 40f,
            tapEffectiveY = 80f,
            effectiveW = 1600,
            effectiveH = 2400,
            bitmapW = 1600,
            bitmapH = 2400,
        )
        assertEquals(Rect(0, 0, 1440, 1440), edgeRoi)
    }

    @Test
    fun computeValidMaskBounds256ClipsOutOfPageBleedMarginsAccurately() {
        val effW = 1000
        val effH = 1500

        // 1. Interior ROI -> full [0, 0, 256, 256].
        assertEquals(
            Rect(0, 0, 256, 256),
            BubbleGeometry.computeValidMaskBounds256(RectF(100f, 200f, 300f, 400f), effW, effH),
        )

        // 2. Left-bleed ROI extending 50px past left edge (25% of 200px width) -> validX0 = 64.
        assertEquals(
            Rect(64, 0, 256, 256),
            BubbleGeometry.computeValidMaskBounds256(RectF(-50f, 200f, 150f, 400f), effW, effH),
        )

        // 3. Top-right bleed ROI extending 25px past top and 50px past right -> [0, 32, 192, 256].
        assertEquals(
            Rect(0, 32, 192, 256),
            BubbleGeometry.computeValidMaskBounds256(RectF(850f, -25f, 1050f, 175f), effW, effH),
        )

        // 4. Bottom-left bleed ROI extending 25px past left and 50px past bottom -> [32, 0, 256, 192].
        assertEquals(
            Rect(32, 0, 256, 192),
            BubbleGeometry.computeValidMaskBounds256(RectF(-25f, 1350f, 175f, 1550f), effW, effH),
        )

        // 5. Completely off-page ROI -> empty rect (left == right).
        val offPage = BubbleGeometry.computeValidMaskBounds256(RectF(-200f, 0f, -10f, 190f), effW, effH)
        assertTrue("Off-page ROI must yield empty valid rect, got $offPage", offPage.isEmpty)
    }

    @Test
    fun computeValidRectInCanvasMatchesWebHalfUpRoundingAndMin1PxOverlapFloor() {
        val effW = 1000
        val effH = 1500

        // 1. Fractional left/top bleed: < 0.5 rounds down, >= 0.5 rounds up (`floor(v + 0.5)` 1:1 with Web).
        assertEquals(
            Rect(0, 0, 256, 256),
            BubbleGeometry.computeValidMaskBounds256(RectF(-0.25f, -0.49f, 255.75f, 255.51f), effW, effH),
        )
        assertEquals(
            Rect(1, 1, 256, 256),
            BubbleGeometry.computeValidMaskBounds256(RectF(-0.5f, -0.5f, 255.5f, 255.5f), effW, effH),
        )
        // 10 / 200 * 256 = 12.8 -> floor(12.8 + 0.5) = 13 (old floor gave 12).
        assertEquals(
            Rect(13, 13, 256, 256),
            BubbleGeometry.computeValidMaskBounds256(RectF(-10f, -10f, 190f, 190f), effW, effH),
        )

        // 2. Fractional right/bottom bleed: symmetric `floor(v + 0.5)` instead of `ceil` (no 1px off-page white leak).
        // 190 / 200 * 256 = 243.2 -> floor(243.2 + 0.5) = 243 (old ceil gave 244).
        assertEquals(
            Rect(0, 0, 243, 243),
            BubbleGeometry.computeValidMaskBounds256(RectF(810f, 1310f, 1010f, 1510f), effW, effH),
        )
        // 255.25 -> 255, 255.5 -> 256.
        assertEquals(
            Rect(0, 0, 255, 255),
            BubbleGeometry.computeValidMaskBounds256(RectF(744.75f, 1244.75f, 1000.75f, 1500.75f), effW, effH),
        )
        assertEquals(
            Rect(0, 0, 256, 256),
            BubbleGeometry.computeValidMaskBounds256(RectF(744.5f, 1244.5f, 1000.5f, 1500.5f), effW, effH),
        )

        // 3. Arbitrary non-square Guided Filter canvas with IEEE-754 double precision parity with JS.
        assertEquals(
            Rect(78, 0, 300, 90),
            BubbleGeometry.computeValidRectInCanvas(
                canvasRectEffective = RectF(-7.5f, 1410.5f, 21.5f, 1590.5f),
                effectiveW = effW,
                effectiveH = effH,
                canvasW = 300,
                canvasH = 180,
            ),
        )
        assertEquals(
            Rect(8, 0, 29, 29),
            BubbleGeometry.computeValidRectInCanvas(
                canvasRectEffective = RectF(-7.5f, 0f, 21.5f, 29f),
                effectiveW = effW,
                effectiveH = effH,
                canvasW = 29,
                canvasH = 29,
            ),
        )

        // 4. Tiny positive overlap (< 0.5 canvas px) preserves minimum 1px valid span clamped to [0, size].
        assertEquals(
            Rect(255, 0, 256, 256),
            BubbleGeometry.computeValidMaskBounds256(RectF(-199.9f, 100f, 0.1f, 300f), effW, effH),
        )
        assertEquals(
            Rect(0, 0, 1, 256),
            BubbleGeometry.computeValidMaskBounds256(RectF(999.9f, 100f, 1199.9f, 300f), effW, effH),
        )
        assertEquals(
            Rect(0, 255, 256, 256),
            BubbleGeometry.computeValidMaskBounds256(RectF(100f, -199.9f, 300f, 0.1f), effW, effH),
        )
        assertEquals(
            Rect(0, 0, 256, 1),
            BubbleGeometry.computeValidMaskBounds256(RectF(100f, 1499.9f, 300f, 1699.9f), effW, effH),
        )
        assertEquals(
            Rect(128, 128, 129, 129),
            BubbleGeometry.computeValidMaskBounds256(RectF(-1000f, -1000f, 1000f, 1000f), 1, 1),
        )

        // 5. Boundary-touching zero-overlap ROIs return empty rect.
        assertTrue(BubbleGeometry.computeValidMaskBounds256(RectF(-200f, 0f, 0f, 200f), effW, effH).isEmpty)
        assertTrue(BubbleGeometry.computeValidMaskBounds256(RectF(1000f, 0f, 1200f, 200f), effW, effH).isEmpty)
        assertTrue(BubbleGeometry.computeValidMaskBounds256(RectF(100f, -200f, 300f, 0f), effW, effH).isEmpty)
        assertTrue(BubbleGeometry.computeValidMaskBounds256(RectF(100f, 1500f, 300f, 1700f), effW, effH).isEmpty)
    }
}
