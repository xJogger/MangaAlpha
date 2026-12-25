package io.github.xjogger.fakekomga115.reader.viewer

import android.graphics.Bitmap
import android.graphics.Color
import android.graphics.Rect
import io.github.xjogger.fakekomga115.reader.model.ReaderAntiMoireFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderColorToneFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderLevelFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderMangaFilter
import io.github.xjogger.fakekomga115.reader.model.ResizeInterpolationMode
import io.github.xjogger.fakekomga115.reader.model.SpatialFilterSpec
import kotlinx.coroutines.CancellationException
import kotlin.math.abs
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotSame
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class PageResamplerTest {
    private val filters = DownsampleFilter.entries.filter { it != DownsampleFilter.OFF }

    @Test
    fun nativeFilterCodesAreStableAfterAddingSystemScaling() {
        assertEquals(-1, DownsampleFilter.OFF.nativeCode)
        assertEquals(0, DownsampleFilter.MITCHELL.nativeCode)
        assertEquals(1, DownsampleFilter.AREA.nativeCode)
        assertEquals(2, DownsampleFilter.CATMULL_ROM.nativeCode)
        assertEquals(3, DownsampleFilter.LANCZOS3.nativeCode)
    }

    @Test
    fun webtoonSystemScalingKeepsDecodedPixelsAndOwnsTheBitmap() {
        val decoded = bitmap(80, 60) { _, _ -> Color.RED }
        val plan = StripImageView.Plan(40, 120, 1, 30, 0, 1..1)
        val strip = StripRegion(Rect(0, 0, 80, 240), rotation = 0).decode(plan, 1, DownsampleFilter.OFF) { rect, sample ->
            assertEquals(Rect(0, 60, 80, 120), rect)
            assertEquals(1, sample)
            decoded
        }
        try {
            assertTrue(decoded === strip.bitmap)
            assertFalse(decoded.isRecycled)
        } finally {
            decoded.recycle()
        }
    }

    @Test
    fun webtoonSystemScalingCapsDecodedStripHeightAt4096Pixels() {
        val decoded = bitmap(100, 3000) { _, _ -> Color.BLUE }
        val plan = StripImageView.Plan(100, 100, 1, 100, 0, 0..0)
        var capturedSample = 0
        var capturedRect: Rect? = null
        val strip = StripRegion(Rect(0, 0, 400, 12000), rotation = 0).decode(plan, 0, DownsampleFilter.OFF) { rect, sample ->
            capturedRect = rect
            capturedSample = sample
            decoded
        }
        try {
            assertEquals(4, capturedSample)
            assertEquals(Rect(0, 0, 400, 12000), capturedRect)
            assertTrue(checkNotNull(capturedRect).height().toLong() <= 4096L * capturedSample)
            assertTrue(decoded === strip.bitmap)
        } finally {
            decoded.recycle()
        }
    }

    @Test
    fun einkChoosesItsFirstFrameOnceAndDiscardsLateResampling() {
        val fallback = EinkPagePresentation()
        assertTrue(fallback.waiting)
        fallback.showNative()
        assertFalse(fallback.waiting)
        assertFalse(fallback.acceptResampled())

        val highQuality = EinkPagePresentation()
        assertTrue(highQuality.acceptResampled())
        assertFalse(highQuality.waiting)
        assertFalse(highQuality.acceptResampled())
    }

    @Test
    fun fourFiltersProduceDistinctImpulseResponsesAndPreserveOpacity() {
        val source = bitmap(17, 1) { x, _ -> if (x == 7) Color.WHITE else Color.BLACK }
        val responses = filters.map { filter ->
            val resized = PageResampler.resize(source, 7, 1, filter)
            try {
                val response = (0 until resized.width).map { x ->
                    val pixel = resized.getPixel(x, 0)
                    assertEquals(255, Color.alpha(pixel))
                    Color.red(pixel)
                }
                response
            } finally {
                resized.recycle()
            }
        }
        assertEquals(4, responses.toSet().size)
        assertEquals(listOf(0, 0, 30, 75, 0, 0, 0), responses[filters.indexOf(DownsampleFilter.AREA)])
        source.recycle()
    }

    @Test
    fun checkerboardDownsamplingSuppressesMoireWithEveryFilter() {
        val source = bitmap(197, 181) { x, y -> if ((x + y) % 2 == 0) Color.BLACK else Color.WHITE }
        for (filter in filters) {
            val result = PageResampler.resize(source, 34, 31, filter)
            var maxDeviation = 0
            for (y in 2 until result.height - 2) {
                for (x in 2 until result.width - 2) {
                    maxDeviation = maxOf(maxDeviation, abs(Color.red(result.getPixel(x, y)) - 128))
                }
            }
            assertTrue("$filter leaves $maxDeviation levels of checkerboard contrast", maxDeviation <= 4)
            result.recycle()
        }
        source.recycle()
    }

    @Test
    fun areaWeightsFractionalFootprintsAndAlphaCoverage() {
        val source = bitmap(3, 1) { x, _ -> if (x == 0) Color.WHITE else Color.BLACK }
        val fractional = PageResampler.resize(source, 2, 1, DownsampleFilter.AREA)
        assertEquals(Color.rgb(170, 170, 170), fractional.getPixel(0, 0))
        assertEquals(Color.BLACK, fractional.getPixel(1, 0))
        fractional.recycle()
        source.recycle()

        val alpha = bitmap(2, 1) { x, _ -> if (x == 0) Color.RED else Color.TRANSPARENT }
        for (filter in filters) {
            val result = PageResampler.resize(alpha, 1, 1, filter)
            val pixel = result.getPixel(0, 0)
            assertTrue(abs(Color.alpha(pixel) - 128) <= 1)
            assertEquals(255, Color.red(pixel))
            result.recycle()
        }
        alpha.recycle()
    }

    @Test
    fun filteredBandsKeepThePhaseOfTheWholeImage() {
        val source = bitmap(29, 73) { x, y -> Color.rgb((x * 10 + y * 13) % 256, 180, 100) }
        val piece = Bitmap.createBitmap(source, 0, 12, 29, 40)
        for (filter in filters) {
            val full = PageResampler.resize(source, 11, 31, filter)
            val band = PageResampler.resize(piece, 11, 6, filter, 10 * 73.0 / 31 - 12, 16 * 73.0 / 31 - 12)
            for (y in 0 until band.height) {
                for (x in 0 until band.width) {
                    assertTrue(abs(Color.red(full.getPixel(x, y + 10)) - Color.red(band.getPixel(x, y))) <= 1)
                }
            }
            full.recycle()
            band.recycle()
        }
        piece.recycle()
        source.recycle()
    }

    @Test
    fun decodeBudgetKeepsFullResolutionWhenPossible() {
        assertEquals(1, PageResampler.decodeSample(2000, 3000))
        assertEquals(2, PageResampler.decodeSample(4000, 6000))
        assertEquals(4, PageResampler.decodeSample(9000, 9000))
        assertFalse(PageResampler.supportsTarget(6000, 6000))
    }

    @Test
    fun webtoonStripAtThreeTimesTabletWidthFitsTheResampler() {
        val source = bitmap(320, 9) { _, _ -> Color.RED }
        val result = PageResampler.resizeStrip(
            source, 2880 * 3, 88, DownsampleFilter.MITCHELL, rotation = 0, top = 0.0, bottom = 9.0,
        )
        try {
            assertEquals(8192, result.width)
            assertEquals(83, result.height)
            assertEquals(Color.RED, result.getPixel(result.width - 1, result.height - 1))
            assertTrue(source.isRecycled)
        } finally {
            result.recycle()
        }
    }

    @Test
    fun clampTargetSizeDownscalesHighResTabletsPreservingAspectRatio() {
        // High-res tablet 2560x3600 (9.216M px) exceeds legacy 4M cap -> clamped smoothly to <= 6M.
        val (modW, modH) = PageResampler.clampTargetSize(2560, 3600, PageResampler.MAX_TARGET_PIXELS_MODERN)
        assertTrue(modW.toLong() * modH <= PageResampler.MAX_TARGET_PIXELS_MODERN)
        assertTrue(modW.toLong() * modH > 5_900_000L)
        assertEquals(2560.0 / 3600.0, modW.toDouble() / modH.toDouble(), 0.002)

        // Low-RAM cap (4M) and e-ink cap (2.5M).
        val (lowW, lowH) = PageResampler.clampTargetSize(2560, 3600, PageResampler.MAX_TARGET_PIXELS_LOW_RAM)
        assertTrue(lowW.toLong() * lowH <= PageResampler.MAX_TARGET_PIXELS_LOW_RAM)
        assertEquals(2560.0 / 3600.0, lowW.toDouble() / lowH.toDouble(), 0.002)

        val (einkW, einkH) = PageResampler.clampTargetSize(1800, 2400, PageResampler.MAX_TARGET_PIXELS_EINK)
        assertTrue(einkW.toLong() * einkH <= PageResampler.MAX_TARGET_PIXELS_EINK)
        assertEquals(1800.0 / 2400.0, einkW.toDouble() / einkH.toDouble(), 0.002)

        // Within budget stays untouched.
        assertEquals(1800 to 2400, PageResampler.clampTargetSize(1800, 2400, PageResampler.MAX_TARGET_PIXELS_MODERN))

        // Edge cap > 8192 preserves aspect ratio.
        val (edgeW, edgeH) = PageResampler.clampTargetSize(12000, 300, PageResampler.MAX_TARGET_PIXELS_MODERN)
        assertEquals(PageResampler.MAX_TARGET_EDGE, edgeW)
        assertTrue(edgeH in 200..210)
    }

    @Test
    fun spatialFilterSpecAndBaseRequestExcludeColorParameters() {
        val baseAntiMoire = ReaderAntiMoireFilter(
            enabled = true,
            interpolation = ResizeInterpolationMode.SPLINE36,
            descreen = 30,
            dotKeep = false,
            sharpenEnabled = true,
            sharpenAmount = 50,
            sharpenRadius = 1.2f,
            sharpenThreshold = 4,
        )
        val plain = ReaderMangaFilter(antiMoire = baseAntiMoire)
        val heavilyColored = plain.copy(
            level = ReaderLevelFilter(enabled = true, black = 12, white = 88, center = 44),
            colorTone = ReaderColorToneFilter(enabled = true, toneAmount = 70, desaturation = 85),
        )
        assertEquals(plain.spatialSpec(), heavilyColored.spatialSpec())
        assertEquals(plain.spatialSpec().signature(), heavilyColored.spatialSpec().signature())
        assertEquals(
            PagerViewer.SpatialBaseRequest(1080, 1620, plain.spatialSpec()),
            PagerViewer.SpatialBaseRequest(1080, 1620, heavilyColored.spatialSpec()),
        )

        val changedSpatial = plain.copy(antiMoire = baseAntiMoire.copy(descreen = 55))
        assertNotEquals(plain.spatialSpec(), changedSpatial.spatialSpec())
    }

    @Test
    fun renderSpatialDecodedSupportsDotKeepEpochCancelAndSeamlessWebtoonStrips() {
        // 1. dotKeep prevents upscaling beyond source dimensions.
        val tiny = bitmap(24, 16) { x, _ -> if (x < 12) Color.BLACK else Color.WHITE }
        val dotSpec = SpatialFilterSpec(
            enabled = true,
            interpolation = ResizeInterpolationMode.LANCZOS3,
            descreen = 0,
            dotKeep = true,
            sharpenEnabled = false,
        )
        val dotOut = PageResampler.renderSpatialDecoded(tiny, 64, 48, dotSpec)
        try {
            assertEquals(24, dotOut.width)
            assertEquals(16, dotOut.height)
            assertEquals(Color.BLACK, dotOut.getPixel(11, 8))
            assertEquals(Color.WHITE, dotOut.getPixel(12, 8))
        } finally {
            dotOut.recycle()
        }

        // 2. DirectByteBuffer epoch cancellation throws CancellationException and recycles input.
        val cancelInput = bitmap(40, 40) { _, _ -> Color.GRAY }
        val cancelBuf = PageResampler.createCancelBuffer(initialEpoch = 1)
        PageResampler.cancelEpoch(cancelBuf, nextEpoch = 2)
        val spec = SpatialFilterSpec(
            enabled = true,
            interpolation = ResizeInterpolationMode.SPLINE36,
            descreen = 40,
            sharpenEnabled = true,
            sharpenAmount = 60,
        )
        val cancelErr = runCatching {
            PageResampler.renderSpatialDecoded(
                decoded = cancelInput,
                targetW = 20,
                targetH = 20,
                spatialSpec = spec,
                cancelBuf = cancelBuf,
                jobEpoch = 1,
            )
        }.exceptionOrNull()
        assertTrue("Expected CancellationException, got $cancelErr", cancelErr is CancellationException)
        assertTrue("Owned input must be recycled on cancellation", cancelInput.isRecycled)

        // 3. Webtoon cropped strip with full descreen + resample + USM halo matches full render at seam.
        val fullSrc = bitmap(48, 96) { x, y ->
            val v = if (((x + y) % 2 == 0) && y < 48) 220 else (x * 4 + y * 2) % 256
            Color.rgb(v, (v + 40) % 256, (255 - v))
        }
        val stripSpec = SpatialFilterSpec(
            enabled = true,
            interpolation = ResizeInterpolationMode.SPLINE36,
            descreen = 35,
            dotKeep = false,
            sharpenEnabled = true,
            sharpenAmount = 75,
            sharpenRadius = 1.2f,
            sharpenThreshold = 4,
        )
        val fullCopy = fullSrc.copy(Bitmap.Config.ARGB_8888, false)
        val fullOut = PageResampler.renderSpatialDecoded(fullCopy, 24, 48, stripSpec)
        val plan = StripImageView.Plan(width = 24, height = 48, sample = 1, stride = 24, filterRevision = 0, indices = 0..1)
        val region = StripRegion(Rect(0, 0, 48, 96), rotation = 0)
        val topStrip = region.decode(plan, 0, stripSpec) { rect, _ ->
            Bitmap.createBitmap(fullSrc, rect.left, rect.top, rect.width(), rect.height())
        }
        val botStrip = region.decode(plan, 1, stripSpec) { rect, _ ->
            Bitmap.createBitmap(fullSrc, rect.left, rect.top, rect.width(), rect.height())
        }
        try {
            assertEquals(24, topStrip.bitmap.height)
            assertEquals(24, botStrip.bitmap.height)
            // Verify rows across seam [22, 23] (top strip bottom) and [24, 25] (bottom strip top).
            for (x in 0 until 24) {
                for (y in 22..23) {
                    val expected = fullOut.getPixel(x, y)
                    val actual = topStrip.bitmap.getPixel(x, y)
                    assertTrue(
                        "Top seam mismatch at ($x,$y)",
                        abs(Color.red(expected) - Color.red(actual)) <= 2 &&
                            abs(Color.green(expected) - Color.green(actual)) <= 2 &&
                            abs(Color.blue(expected) - Color.blue(actual)) <= 2,
                    )
                }
                for (y in 24..25) {
                    val expected = fullOut.getPixel(x, y)
                    val actual = botStrip.bitmap.getPixel(x, y - 24)
                    assertTrue(
                        "Bottom seam mismatch at ($x,$y)",
                        abs(Color.red(expected) - Color.red(actual)) <= 2 &&
                            abs(Color.green(expected) - Color.green(actual)) <= 2 &&
                            abs(Color.blue(expected) - Color.blue(actual)) <= 2,
                    )
                }
            }
        } finally {
            topStrip.releaseOwner()
            botStrip.releaseOwner()
            fullOut.recycle()
            fullSrc.recycle()
        }
    }

    @Test
    fun resizeCropProducesIndependentBitmapWithoutRecyclingSource() {
        val source = bitmap(40, 30) { x, _ -> if (x < 20) Color.RED else Color.BLUE }
        val cropped = PageResampler.resizeCrop(source, 80, 60)
        try {
            assertFalse("resizeCrop must not recycle caller source", source.isRecycled)
            assertNotSame(source, cropped)
            assertEquals(80, cropped.width)
            assertEquals(60, cropped.height)
            assertEquals(Color.RED, cropped.getPixel(5, 30))
            assertEquals(Color.BLUE, cropped.getPixel(75, 30))
        } finally {
            cropped.recycle()
            source.recycle()
        }
    }

    @Test
    fun scaleAdaptiveProtectsNearOneToOneAndLocksWebtoonStripRatio() {
        val adaptiveSpec = SpatialFilterSpec(
            enabled = true,
            interpolation = ResizeInterpolationMode.MITCHELL,
            descreen = 25,
            dotKeep = false,
            sharpenEnabled = true,
            sharpenAmount = 40,
            sharpenRadius = 1.2f,
            sharpenThreshold = 4,
            scaleAdaptive = true,
        )

        // 1. Formula checkpoints matching C++ / Web / Go.
        val r100 = io.github.xjogger.fakekomga115.reader.model.resolveScaleAdaptiveSpatial(1200, 1600.0, 1200, 1600, adaptiveSpec)
        assertFalse(r100.hasDescreen)
        assertFalse(r100.hasUsm)
        assertEquals(0.0, r100.effSigma, 1e-6)
        assertEquals(0, r100.effUsmAmount)

        val r088 = io.github.xjogger.fakekomga115.reader.model.resolveScaleAdaptiveSpatial(1200, 1600.0, 1056, 1408, adaptiveSpec)
        assertFalse(r088.hasDescreen)
        assertFalse(r088.hasUsm)

        val r070 = io.github.xjogger.fakekomga115.reader.model.resolveScaleAdaptiveSpatial(1000, 1000.0, 700, 700, adaptiveSpec)
        assertTrue(r070.hasDescreen)
        assertEquals(0.30, r070.effSigma, 1e-6)
        assertEquals(20, r070.effUsmAmount)

        val r047 = io.github.xjogger.fakekomga115.reader.model.resolveScaleAdaptiveSpatial(2400, 3200.0, 1128, 1504, adaptiveSpec)
        assertTrue(r047.hasDescreen)
        assertEquals(0.42 / 0.47, r047.effSigma, 1e-6)
        assertEquals(40, r047.effUsmAmount)

        val fixedSpec = adaptiveSpec.copy(scaleAdaptive = false)
        val rFixed = io.github.xjogger.fakekomga115.reader.model.resolveScaleAdaptiveSpatial(1200, 1600.0, 1200, 1600, fixedSpec)
        assertTrue(rFixed.hasDescreen)
        assertEquals(0.90, rFixed.effSigma, 1e-6)
        assertEquals(40, rFixed.effUsmAmount)

        // 2. r=1.00 hits zero-copy fast path (exact identity bitmap returned).
        val src100 = bitmap(40, 40) { x, y -> if ((x % 5 == 0) || (y % 5 == 0)) Color.BLACK else Color.WHITE }
        val out100 = PageResampler.renderSpatialDecoded(src100, 40, 40, adaptiveSpec)
        try {
            assertTrue("r=1.00 adaptive must return exact source without blur", out100 === src100)
        } finally {
            out100.recycle()
        }

        // 3. r=0.88 matches pure Mitchell (descreen=0, sharpenEnabled=false) with 0 LSB diff.
        val src88 = bitmap(50, 50) { x, y -> if ((x % 4 == 0) || (y % 7 == 0)) Color.BLACK else Color.WHITE }
        val pureMitchell = adaptiveSpec.copy(descreen = 0, sharpenEnabled = false, scaleAdaptive = false)
        val out88Adapt = PageResampler.renderSpatialDecoded(src88.copy(Bitmap.Config.ARGB_8888, false), 44, 44, adaptiveSpec)
        val out88Pure = PageResampler.renderSpatialDecoded(src88.copy(Bitmap.Config.ARGB_8888, false), 44, 44, pureMitchell)
        try {
            for (y in 0 until 44) {
                for (x in 0 until 44) {
                    assertEquals("r=0.88 adaptive must equal pure Mitchell at ($x,$y)", out88Pure.getPixel(x, y), out88Adapt.getPixel(x, y))
                }
            }
        } finally {
            out88Adapt.recycle()
            out88Pure.recycle()
            src88.recycle()
        }

        // 4. Webtoon transition-zone (r=0.67) uneven trailing strip keeps seamless seam via overrideScaleRatio.
        val stripSrc = bitmap(48, 72) { x, y ->
            val v = if ((x + y) % 2 == 0) 224 else 32
            Color.rgb(v, v, v)
        }
        val fullCopy = stripSrc.copy(Bitmap.Config.ARGB_8888, false)
        val fullOut = PageResampler.renderSpatialDecoded(
            decoded = fullCopy,
            targetW = 32,
            targetH = 48,
            spatialSpec = adaptiveSpec,
            overrideScaleRatio = 32.0 / 48.0,
        )
        val plan = StripImageView.Plan(width = 32, height = 48, sample = 1, stride = 36, filterRevision = 0, indices = 0..1)
        val region = StripRegion(Rect(0, 0, 48, 72), rotation = 0)
        val topStrip = region.decode(plan, 0, adaptiveSpec) { rect, _ ->
            Bitmap.createBitmap(stripSrc, rect.left, rect.top, rect.width(), rect.height())
        }
        val botStrip = region.decode(plan, 1, adaptiveSpec) { rect, _ ->
            Bitmap.createBitmap(stripSrc, rect.left, rect.top, rect.width(), rect.height())
        }
        try {
            assertEquals(36, topStrip.bitmap.height)
            assertEquals(12, botStrip.bitmap.height)
            for (x in 0 until 32) {
                val topDiff = abs(Color.red(fullOut.getPixel(x, 35)) - Color.red(topStrip.bitmap.getPixel(x, 35)))
                val botDiff = abs(Color.red(fullOut.getPixel(x, 36)) - Color.red(botStrip.bitmap.getPixel(x, 0)))
                assertTrue("Webtoon adaptive seam diff too large at x=$x (top=$topDiff bot=$botDiff)", topDiff <= 2 && botDiff <= 2)
            }
        } finally {
            topStrip.releaseOwner()
            botStrip.releaseOwner()
            fullOut.recycle()
            stripSrc.recycle()
        }
    }

    private fun bitmap(width: Int, height: Int, pixel: (x: Int, y: Int) -> Int): Bitmap =
        Bitmap.createBitmap(
            IntArray(width * height) { pixel(it % width, it / width) }, width, height, Bitmap.Config.ARGB_8888,
        )
}
