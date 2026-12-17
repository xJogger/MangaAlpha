package io.github.xjogger.fakekomga115.reader.viewer

import android.app.Activity
import android.content.Context
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.ColorMatrix
import android.graphics.ColorMatrixColorFilter
import android.graphics.Paint
import androidx.compose.ui.graphics.asAndroidColorFilter
import io.github.xjogger.fakekomga115.ColorPipelineMode
import io.github.xjogger.fakekomga115.reader.ui.readerColorFilter
import io.github.xjogger.fakekomga115.reader.ui.readerComposeColorFilter
import io.github.xjogger.fakekomga115.resolveColorPipelineMode
import android.graphics.Point
import android.graphics.PointF
import android.graphics.Rect
import android.graphics.RectF
import android.os.Looper
import android.view.View
import android.view.ViewGroup
import android.widget.FrameLayout
import androidx.recyclerview.widget.RecyclerView
import com.davemorrissey.labs.subscaleview.ImageSource
import com.davemorrissey.labs.subscaleview.SubsamplingScaleImageView
import com.davemorrissey.labs.subscaleview.decoder.ImageRegionDecoder
import com.davemorrissey.labs.subscaleview.provider.InputProvider
import io.github.xjogger.fakekomga115.NativeReaderActivity
import io.github.xjogger.fakekomga115.reader.bubble.BubbleCandidate
import io.github.xjogger.fakekomga115.reader.bubble.BubbleDetectionCoordinator
import io.github.xjogger.fakekomga115.reader.bubble.BubbleGeometry
import io.github.xjogger.fakekomga115.reader.bubble.BubbleKind
import io.github.xjogger.fakekomga115.reader.bubble.BubblePageSlotKey
import io.github.xjogger.fakekomga115.reader.bubble.BubblePopupScaleResult
import io.github.xjogger.fakekomga115.reader.bubble.BubbleRuntimeBudget
import io.github.xjogger.fakekomga115.reader.bubble.BubbleTapHit
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.data.PageSize
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.data.ReaderPageStore
import io.github.xjogger.fakekomga115.reader.model.MangaFilterPresetId
import io.github.xjogger.fakekomga115.reader.model.ReaderAntiMoireFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderColorToneFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderLevelFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderMangaFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderMonochromeFilter
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.model.ResizeInterpolationMode
import io.github.xjogger.fakekomga115.reader.model.ScaleType
import io.github.xjogger.fakekomga115.reader.model.SpatialFilterSpec
import io.github.xjogger.fakekomga115.reader.model.ZoomStart
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.cancel
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.suspendCancellableCoroutine
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.annotation.Implementation
import org.robolectric.annotation.Implements
import org.robolectric.util.ReflectionHelpers
import tachiyomi.decoder.ImageDecoder
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.InputStream
import java.time.Duration
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import kotlin.coroutines.Continuation
import kotlin.coroutines.intrinsics.COROUTINE_SUSPENDED
import kotlin.coroutines.resume
import kotlin.jvm.internal.DefaultConstructorMarker
import kotlin.math.abs
import kotlin.math.max

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], qualifiers = "w393dp-h820dp-mdpi")
class MangaColorFilterTest {
    @get:Rule val temporary = TemporaryFolder()

    @Test
    fun precomputedColorLutSelectsOptimalModeAndMatchesGoldenFixture() {
        val goldenFile = locateGoldenFixture()
        val root = JSONObject(goldenFile.readText(Charsets.UTF_8))

        // 1. Mode selection checks.
        assertEquals(PrecomputedColorLut.Mode.IDENTITY, PrecomputedColorLut.build(ReaderMangaFilter.DEFAULT).mode)
        assertNull(PrecomputedColorLut.buildOrNull(ReaderMangaFilter.DEFAULT))
        assertEquals(
            PrecomputedColorLut.Mode.MODE_1D_LUT,
            PrecomputedColorLut.build(
                ReaderMangaFilter(level = ReaderLevelFilter(enabled = true, black = 10, white = 90)),
            ).mode,
        )
        assertEquals(
            PrecomputedColorLut.Mode.MODE_1D_LUT,
            PrecomputedColorLut.build(ReaderMangaFilter.DEFAULT, invertedColors = true).mode,
        )
        assertEquals(
            PrecomputedColorLut.Mode.MODE_3D_TETRA,
            PrecomputedColorLut.build(ReaderMangaFilter.DEFAULT, grayscale = true).mode,
        )
        assertEquals(
            PrecomputedColorLut.Mode.MODE_3D_TETRA,
            PrecomputedColorLut.build(MangaFilterPresetId.WARM_PAPER.filter).mode,
        )

        // 2. Verify all levelLutCases (0 LSB exact parity).
        val levelCases = root.getJSONArray("levelLutCases")
        assertTrue(levelCases.length() >= 3)
        for (i in 0 until levelCases.length()) {
            val item = levelCases.getJSONObject(i)
            val id = item.getString("id")
            val level = ReaderLevelFilter.fromJson(item.getJSONObject("level"))
            val expectedLut = item.getJSONArray("lut")
            val actualLut = level.computeLevelCurveLut256()
            assertEquals(256, expectedLut.length())
            for (k in 0 until 256) {
                assertEquals("levelLutCase=$id index=$k", expectedLut.getInt(k), actualLut[k].toInt() and 0xFF)
            }
        }

        // 3. Verify all colorCases across all 16 colorSamples against golden expectedRgba.
        val samplesJson = root.getJSONArray("colorSamples")
        val sampleCount = samplesJson.length()
        assertEquals(16, sampleCount)
        val samplePixels = IntArray(sampleCount + 1)
        for (i in 0 until sampleCount) {
            val rgba = samplesJson.getJSONObject(i).getJSONArray("rgba")
            samplePixels[i] = Color.argb(rgba.getInt(3), rgba.getInt(0), rgba.getInt(1), rgba.getInt(2))
        }
        // Extra transparent OLED pixel with non-zero RGB payload must become 0 (zero tint/bleed).
        samplePixels[sampleCount] = Color.argb(0, 255, 0, 255)

        val colorCases = root.getJSONArray("colorCases")
        assertTrue(colorCases.length() >= 8)
        for (c in 0 until colorCases.length()) {
            val caseObj = colorCases.getJSONObject(c)
            val id = caseObj.getString("id")
            val filter = ReaderMangaFilter.fromJson(caseObj.getJSONObject("mangaFilter"))
            val expectedArr = caseObj.getJSONArray("expectedRgba")
            val lut = PrecomputedColorLut.build(filter)
            val tolerance = if (lut.mode == PrecomputedColorLut.Mode.MODE_1D_LUT) 1 else 2

            val bmp = Bitmap.createBitmap(sampleCount + 1, 1, Bitmap.Config.ARGB_8888)
            try {
                bmp.setPixels(samplePixels, 0, sampleCount + 1, 0, 0, sampleCount + 1, 1)
                assertTrue("applyInPlace failed for $id", lut.applyInPlace(bmp))
                val outPixels = IntArray(sampleCount + 1)
                bmp.getPixels(outPixels, 0, sampleCount + 1, 0, 0, sampleCount + 1, 1)

                for (i in 0 until sampleCount) {
                    val exp = expectedArr.getJSONArray(i)
                    val expR = exp.getInt(0)
                    val expG = exp.getInt(1)
                    val expB = exp.getInt(2)
                    val expA = exp.getInt(3)
                    val got = outPixels[i]
                    val gotA = Color.alpha(got)
                    val gotR = Color.red(got)
                    val gotG = Color.green(got)
                    val gotB = Color.blue(got)
                    assertEquals("case=$id sample=$i alpha", expA, gotA)
                    // Semi-transparent pixels in Bitmap.getPixels/setPixels undergo premul/unpremul rounding (~1-2 LSB).
                    val tol = if (expA < 255) tolerance + 2 else tolerance
                    assertTrue(
                        "case=$id sample=$i expected=($expR,$expG,$expB) got=($gotR,$gotG,$gotB) tol=$tol",
                        abs(expR - gotR) <= tol && abs(expG - gotG) <= tol && abs(expB - gotB) <= tol,
                    )
                    // Neutral gray diagonal in grayscale/bwClean must have 0 chromatic drift.
                    if (id == "preset_bwClean" && i <= 4) {
                        assertEquals("Zero chroma drift on neutral gray ($id sample=$i)", gotR, gotG)
                        assertEquals("Zero chroma drift on neutral gray ($id sample=$i)", gotG, gotB)
                    }
                }
                // Fully transparent OLED border stays strictly transparent black.
                assertEquals("case=$id transparent pixel must remain 0", 0, outPixels[sampleCount])
            } finally {
                bmp.recycle()
            }
        }
    }

    @Test
    fun precomputedColorLutSupportsCopyCancellationAndPreservesSource() {
        val lut = PrecomputedColorLut.build(MangaFilterPresetId.WARM_PAPER.filter, invertedColors = true)
        val src = Bitmap.createBitmap(16, 32, Bitmap.Config.ARGB_8888).apply {
            eraseColor(Color.rgb(240, 240, 240))
        }
        val copy = lut.createColoredCopy(src)
        try {
            assertNotNull(copy)
            assertEquals(Color.rgb(240, 240, 240), src.getPixel(4, 4))
            assertNotEquals(Color.rgb(240, 240, 240), checkNotNull(copy).getPixel(4, 4))

            // Epoch cancellation aborts applyInPlace cleanly without crashing.
            val cancelBuf = PageResampler.createCancelBuffer(initialEpoch = 10)
            PageResampler.cancelEpoch(cancelBuf, nextEpoch = 11)
            assertFalse(lut.applyInPlace(copy, cancelBuf, jobEpoch = 10))
        } finally {
            copy?.recycle()
            src.recycle()
        }
    }

    @Test
    fun agslShaderSourceEnforcesThreeIroncladInvariantsAndGracefulNoOp() {
        val src = MangaAgslColorEffect.AGSL_SOURCE
        // 1. Transparent OLED border guard.
        assertTrue(src.contains("if (pm.a <= 1e-4) return half4(0.0);"))
        // 2. 256x1 uLevelLut pixel-center sampling & ZERO layout(color) annotations.
        assertTrue(src.contains("* 255.0 + 0.5, 0.5"))
        assertFalse("AGSL must never declare layout(color)", src.contains("layout(color)"))
        // 3. HSV/ColorSelect use highp float and mandatory curve / 100.0.
        assertTrue(src.contains("float3 rgb2hsv(float3 c)"))
        assertTrue(src.contains("float3 hsv2rgb(float3 c)"))
        assertTrue(src.contains("uSelect.z / 100.0"))
        // 4. Exact NeeView stage order.
        val order = listOf("applyLevel(", "applyHsv(", "applyColorSelect(", "applyMonochrome(", "applyColorTone(")
        val positions = order.map { src.indexOf(it, src.indexOf("half4 main(")) }
        assertTrue("Expected ordered stages in main(): $positions", positions.zipWithNext().all { (a, b) -> a in 0 until b })

        // Inactive filter returns null Compose RenderEffect and clears viewport cleanly.
        assertNull(MangaAgslColorEffect.createComposeRenderEffect(ReaderMangaFilter.DEFAULT, false, false))
        val activity = Robolectric.buildActivity(Activity::class.java).setup().get()
        val view = FrameLayout(activity)
        assertTrue(MangaAgslColorEffect.applyToViewport(view, ReaderMangaFilter.DEFAULT, false, false))
    }

    @Test
    fun viewportMatrixFallbackBuildsMatchingComposeColorFilterAndNeverTintsStickerShadow() {
        assertEquals(
            ColorPipelineMode.VIEWPORT_MATRIX,
            resolveColorPipelineMode(
                sdkInt = 29,
                hasColorEffect = true,
                agslApplied = false,
                lutAvailable = false,
            ),
        )
        assertNull(readerComposeColorFilter(grayscale = false, inverted = false))

        for ((grayscale, inverted) in listOf(true to false, false to true, true to true)) {
            val expectedFilter = readerColorFilter(grayscale, inverted)
            val expectedMatrix = ColorMatrix()
            expectedFilter.getColorMatrix(expectedMatrix)

            val composeFilter = checkNotNull(readerComposeColorFilter(grayscale, inverted))
            val androidFilter = composeFilter.asAndroidColorFilter() as ColorMatrixColorFilter
            val actualMatrix = ColorMatrix()
            androidFilter.getColorMatrix(actualMatrix)

            assertEquals(expectedMatrix.array.size, actualMatrix.array.size)
            for (i in expectedMatrix.array.indices) {
                assertEquals(
                    "Matrix mismatch at [$i] for grayscale=$grayscale inverted=$inverted",
                    expectedMatrix.array[i],
                    actualMatrix.array[i],
                    1e-5f,
                )
            }
        }

        // Guard §6.11 anti-halo contract: shadowBitmap block in NaturalBubbleStickerOverlay.kt must NEVER attach colorFilter or AGSL.
        val overlayPath = listOf(
            File("app/src/main/java/io/github/xjogger/fakekomga115/reader/ui/NaturalBubbleStickerOverlay.kt"),
            File("android/app/src/main/java/io/github/xjogger/fakekomga115/reader/ui/NaturalBubbleStickerOverlay.kt"),
            File("src/main/java/io/github/xjogger/fakekomga115/reader/ui/NaturalBubbleStickerOverlay.kt"),
        ).first { it.isFile }
        val overlaySrc = overlayPath.readText(Charsets.UTF_8)
        val shadowStart = overlaySrc.indexOf("if (shadowBitmap != null) {")
        assertTrue("Expected shadowBitmap block in NaturalBubbleStickerOverlay.kt", shadowStart >= 0)
        val shadowEnd = overlaySrc.indexOf("\n                }", shadowStart)
        assertTrue("Expected closing brace for shadowBitmap block", shadowEnd > shadowStart)
        val shadowBlock = overlaySrc.substring(shadowStart, shadowEnd)
        assertFalse(
            "shadowBitmap layer must NEVER attach colorFilter (causes inverted white halo under VIEWPORT_MATRIX)",
            shadowBlock.contains("colorFilter") || shadowBlock.contains("imageColorFilter"),
        )
        assertTrue(
            "foreground layer must attach colorFilter = imageColorFilter",
            overlaySrc.contains("colorFilter = imageColorFilter"),
        )
    }

    @Test
    fun colorFilteredRegionDecoderAppliesLutToMutableAndImmutableTilesDynamically() {
        var activeLut: PrecomputedColorLut? = PrecomputedColorLut.build(
            ReaderMangaFilter(
                monochrome = ReaderMonochromeFilter(enabled = true, intensity = 100, tintColor = "#ffffff"),
            ),
            invertedColors = true,
        )
        var emitImmutable = false
        val delegate = object : ImageRegionDecoder {
            override fun init(context: Context, provider: InputProvider) = Point(64, 64)
            override fun decodeRegion(sRect: Rect, sampleSize: Int): Bitmap {
                val base = Bitmap.createBitmap(sRect.width(), sRect.height(), Bitmap.Config.ARGB_8888).apply {
                    eraseColor(Color.rgb(255, 255, 255))
                }
                return if (emitImmutable) {
                    val ro = base.copy(Bitmap.Config.ARGB_8888, false)
                    base.recycle()
                    ro
                } else {
                    base
                }
            }
            override fun isReady() = true
            override fun recycle() = Unit
        }

        val decorator = ColorFilteredRegionDecoder(delegate) { activeLut }

        // 1. Mutable tile: pure white -> inverted monochrome -> pure black (0, 0, 0).
        val tile1 = decorator.decodeRegion(Rect(0, 0, 16, 16), 1)
        try {
            assertEquals(Color.BLACK, tile1.getPixel(8, 8))
        } finally {
            tile1.recycle()
        }

        // 2. Immutable tile is safely upgraded and colored in-place.
        emitImmutable = true
        val tile2 = decorator.decodeRegion(Rect(0, 0, 16, 16), 1)
        try {
            assertEquals(Color.BLACK, tile2.getPixel(8, 8))
        } finally {
            tile2.recycle()
        }

        // 3. Clearing LUT dynamically restores unfiltered white pixels without recreating decoder.
        activeLut = null
        emitImmutable = false
        val tile3 = decorator.decodeRegion(Rect(0, 0, 16, 16), 1)
        try {
            assertEquals(Color.WHITE, tile3.getPixel(8, 8))
        } finally {
            tile3.recycle()
        }
    }

    @Test
    fun pagerColorLutUpdateReusesSpatialBaseAndBubbleHitRoundTripsAcrossStretchAndZoom() {
        val pageBytes = solidPng(800, 1200, Color.WHITE)
        val spatialRenderCount = AtomicInteger(0)
        val renderBase: (java.io.InputStream, Rect?, Boolean, Int, Int, DownsampleFilter, Int) -> Bitmap? =
            { _, _, _, width, height, _, _ ->
                spatialRenderCount.incrementAndGet()
                Bitmap.createBitmap(width.coerceAtLeast(1), height.coerceAtLeast(1), Bitmap.Config.ARGB_8888).apply {
                    eraseColor(Color.WHITE)
                }
            }

        withViewer(
            mode = ReadingMode.LEFT_TO_RIGHT,
            scale = ScaleType.STRETCH,
            pages = listOf(ReaderPage(1, PageSize(800, 1200)), ReaderPage(2, PageSize(800, 1200))),
            configure = { it.copy(downsampleFilter = DownsampleFilter.MITCHELL) },
            fetchImage = { pageBytes },
            renderBase = renderBase,
        ) { viewer ->
            eventually { tiledPageAt(viewer, 1)?.let { field(it, "stream") != null } == true }
            val tile = checkNotNull(tiledPageAt(viewer, 1))
            val image = tile.getChildAt(0) as SubsamplingScaleImageView
            val srcBmp = Bitmap.createBitmap(800, 1200, Bitmap.Config.ARGB_8888).apply { eraseColor(Color.WHITE) }
            try {
                layout(viewer.view)
                setReadyImage(image, srcBmp)
                layout(viewer.view)
                eventually { field(tile, "spatialBase") != null }
                assertEquals(1, spatialRenderCount.get())

                // Switch ONLY color LUT (same SpatialFilterSpec): MUST NOT re-run spatial filter!
                val spatial = SpatialFilterSpec.from(
                    ReaderAntiMoireFilter(
                        enabled = true,
                        interpolation = ResizeInterpolationMode.MITCHELL,
                        descreen = 0,
                        sharpenEnabled = false,
                    ),
                )
                val invertLut = PrecomputedColorLut.build(ReaderMangaFilter.DEFAULT, invertedColors = true)
                viewer.updateFilterPipeline(spatial, invertLut)
                eventually { field(tile, "coloredBase") != null }
                assertEquals("Color tweak must reuse spatialBase with zero spatial re-run", 1, spatialRenderCount.get())

                // coloredBase is inverted (black), while leased spatialBase stays uncolored (white)!
                val coloredRetained = checkNotNull(field(tile, "coloredBase") as? RetainedBitmap)
                assertEquals(Color.BLACK, coloredRetained.withBitmap { it.getPixel(1, 1) })

                val visiblePages = viewer.visibleBubblePages()
                assertEquals(1, visiblePages.size)
                val visible = visiblePages.single()
                assertEquals(1, visible.page.number)
                assertEquals(PageSize(800, 1200), visible.effectiveSize)
                assertNotNull(visible.spatialBase)
                assertEquals(
                    "Bubble detector must receive uncolored spatialBase",
                    Color.WHITE,
                    visible.spatialBase!!.withBitmap { it.getPixel(1, 1) },
                )

                // Exact bubble coordinate round-trip under ScaleType.STRETCH.
                val testBubble = ViewerBubbleRect(x = 200f, y = 300f, width = 160f, height = 240f)
                val vpRect = checkNotNull(visible.orientedToViewport(testBubble))
                assertTrue(vpRect.width() > 0f && vpRect.height() > 0f)
                val hit = checkNotNull(viewer.hitTestBubblePage(vpRect.centerX(), vpRect.centerY()))
                assertEquals(1, hit.page.number)
                assertEquals(280f, hit.orientedPoint.x, 2f)
                assertEquals(420f, hit.orientedPoint.y, 2f)
                assertFalse(hit.isManuallyZoomed)

                // Manual zoom marks isManuallyZoomed = true and still round-trips cleanly.
                image.setScaleAndCenter(image.minScale * 2f, PointF(400f, 600f))
                val frame = Bitmap.createBitmap(image.width.coerceAtLeast(1), image.height.coerceAtLeast(1), Bitmap.Config.ARGB_8888)
                try {
                    image.draw(Canvas(frame))
                } finally {
                    frame.recycle()
                }
                val zoomedRect = checkNotNull(visible.orientedToViewport(ViewerBubbleRect(350f, 550f, 100f, 100f)))
                val zoomedHit = checkNotNull(viewer.hitTestBubblePage(zoomedRect.centerX(), zoomedRect.centerY()))
                assertTrue(zoomedHit.isManuallyZoomed)
                assertEquals(400f, zoomedHit.orientedPoint.x, 2f)
                assertEquals(600f, zoomedHit.orientedPoint.y, 2f)

                // Active lease on spatialBase prevents premature recycle when moving offscreen.
                val leasedSpatial = checkNotNull(hit.spatialBase)
                val leasedBmp = checkNotNull(leasedSpatial.tryAcquireLease())
                try {
                    viewer.move(true)
                    layout(viewer.view)
                    eventually { field(tile, "spatialBase") == null }
                    assertTrue(leasedSpatial.isOwnerReleased)
                    assertFalse("Leased bitmap must not be recycled while reader lease is held", leasedBmp.isRecycled)
                } finally {
                    leasedSpatial.releaseLease()
                }
                assertTrue("Bitmap must recycle once final lease releases", leasedBmp.isRecycled)
            } finally {
                image.recycle()
                srcBmp.recycle()
            }
        }
    }

    @Test
    fun webtoonColorLutStripDecodeBubbleRoundTripAndAlignViewportBehavior() {
        // 1. StripRegion.decode applies colorLut on both system-scaling and spatial-filtered paths.
        val invertLut = PrecomputedColorLut.build(ReaderMangaFilter.DEFAULT, invertedColors = true)
        val plan = StripImageView.Plan(width = 40, height = 60, sample = 1, stride = 30, filterRevision = 0, indices = 0..1)
        val region = StripRegion(Rect(0, 0, 80, 120), rotation = 0)
        val sysTile = region.decode(plan, 0, SpatialFilterSpec.DISABLED, colorLut = invertLut) { rect, _ ->
            Bitmap.createBitmap(rect.width(), rect.height(), Bitmap.Config.ARGB_8888).apply { eraseColor(Color.WHITE) }
        }
        val spatialTile = region.decode(
            plan = plan,
            index = 0,
            spatialSpec = SpatialFilterSpec(enabled = true, interpolation = ResizeInterpolationMode.MITCHELL, descreen = 0, sharpenEnabled = false),
            colorLut = invertLut,
        ) { rect, _ ->
            Bitmap.createBitmap(rect.width(), rect.height(), Bitmap.Config.ARGB_8888).apply { eraseColor(Color.WHITE) }
        }
        try {
            assertEquals(Color.BLACK, sysTile.bitmap.getPixel(5, 5))
            assertEquals(Color.BLACK, spatialTile.bitmap.getPixel(5, 5))
        } finally {
            sysTile.releaseOwner()
            spatialTile.releaseOwner()
        }

        // 2. Webtoon bubble hit-test round-trip + alignViewportToBubble (15%..85% band, e-ink instant scrollBy).
        withViewer(
            mode = ReadingMode.WEBTOON,
            einkMode = true,
            pages = listOf(ReaderPage(1, PageSize(400, 3200))),
        ) { viewer ->
            val list = (viewer.view as ViewGroup).getChildAt(0) as RecyclerView
            val visiblePages = viewer.visibleBubblePages()
            assertEquals(1, visiblePages.size)
            val pageVis = visiblePages.single()
            assertEquals(1, pageVis.page.number)
            assertEquals(PageSize(400, 3200), pageVis.effectiveSize)

            val bubble = ViewerBubbleRect(x = 100f, y = 240f, width = 120f, height = 160f)
            val vpRect = checkNotNull(pageVis.orientedToViewport(bubble))
            val hit = checkNotNull(viewer.hitTestBubblePage(vpRect.centerX(), vpRect.centerY()))
            assertEquals(1, hit.page.number)
            assertEquals(160f, hit.orientedPoint.x, 2f)
            assertEquals(320f, hit.orientedPoint.y, 2f)
            assertFalse(hit.isManuallyZoomed)

            // Bubble strictly inside 15%..85% comfort band -> no scroll.
            val rowBefore = checkNotNull(list.layoutManager?.findViewByPosition(1))
            val topBefore = rowBefore.top
            val insideBand = RectF(40f, viewer.view.height * 0.30f, 200f, viewer.view.height * 0.50f)
            viewer.alignViewportToBubble(1, PageHalf.FULL, insideBand)
            assertEquals(topBefore, rowBefore.top)

            // Bubble below 85% edge -> e-ink instant scrollBy shifts content up immediately.
            val belowBand = RectF(40f, viewer.view.height * 0.80f, 200f, viewer.view.height * 0.96f)
            viewer.alignViewportToBubble(1, PageHalf.FULL, belowBand)
            assertTrue("Expected instant scroll down for bubble past 85%", rowBefore.top < topBefore)
            assertEquals(RecyclerView.SCROLL_STATE_IDLE, list.scrollState)
        }
    }

    @Test
    fun colorFilteredRegionDecoderInstallsIdempotentlyAndInvalidatesSsivTiles() {
        val activity = Robolectric.buildActivity(Activity::class.java).setup().get()
        val ssiv = SubsamplingScaleImageView(activity)
        val invertLut = PrecomputedColorLut.build(ReaderMangaFilter.DEFAULT, invertedColors = true)
        val rawDecoder = object : ImageRegionDecoder {
            override fun init(context: Context, provider: InputProvider) = Point(64, 64)
            override fun decodeRegion(sRect: Rect, sampleSize: Int): Bitmap =
                Bitmap.createBitmap(sRect.width(), sRect.height(), Bitmap.Config.ARGB_8888).apply {
                    eraseColor(Color.WHITE)
                }
            override fun isReady() = true
            override fun recycle() = Unit
        }
        val decField = SubsamplingScaleImageView::class.java.getDeclaredField("decoder").apply { isAccessible = true }
        decField.set(ssiv, rawDecoder)

        assertTrue(ColorFilteredRegionDecoder.installOn(ssiv) { invertLut })
        val wrapped = decField.get(ssiv)
        assertTrue("SSIV decoder must be wrapped in ColorFilteredRegionDecoder", wrapped is ColorFilteredRegionDecoder)
        // Idempotent second install does not double-wrap.
        assertTrue(ColorFilteredRegionDecoder.installOn(ssiv) { invertLut })
        assertTrue(decField.get(ssiv) === wrapped)

        val decoded = (wrapped as ImageRegionDecoder).decodeRegion(Rect(0, 0, 12, 12), 1)
        try {
            assertEquals(Color.BLACK, decoded.getPixel(6, 6))
        } finally {
            decoded.recycle()
        }

        // Seed tileMap with a cached non-loading tile and verify invalidateTiles recycles it and clears tileMap.
        val tileClass = SubsamplingScaleImageView::class.java.declaredClasses.single { it.simpleName == "Tile" }
        val tileCtor = tileClass.getDeclaredConstructor().apply { isAccessible = true }
        val tile = tileCtor.newInstance()
        val cachedTileBmp = Bitmap.createBitmap(8, 8, Bitmap.Config.ARGB_8888)
        tileClass.getDeclaredField("bitmap").apply { isAccessible = true }.set(tile, cachedTileBmp)
        tileClass.getDeclaredField("loading").apply { isAccessible = true }.setBoolean(tile, false)
        val tileMapField = SubsamplingScaleImageView::class.java.getDeclaredField("tileMap").apply { isAccessible = true }
        tileMapField.set(ssiv, mapOf(1 to listOf(tile)))

        assertTrue(ColorFilteredRegionDecoder.invalidateTiles(ssiv))
        assertTrue("Cached tile bitmap must be recycled on color LUT invalidation", cachedTileBmp.isRecycled)
        assertNull("tileMap must be reset to null so SSIV reloads tiles with new LUT", tileMapField.get(ssiv))
    }

    @Test
    fun pagerDoublePageSpreadHitTestSeparatesLeftAndRightPages() {
        val pages = listOf(ReaderPage(1, PageSize(400, 800)), ReaderPage(2, PageSize(400, 800)))
        withViewer(
            mode = ReadingMode.LEFT_TO_RIGHT,
            pages = pages,
            configure = { it.copy(doublePages = true) },
            fetchImage = { solidPng(400, 800, Color.WHITE) },
        ) { viewer ->
            eventually {
                val child = (viewer.view as ViewGroup).getChildAt(0) as ViewGroup
                val list = child.getChildAt(0) as RecyclerView
                val holder = list.layoutManager?.findViewByPosition(1) as? ViewGroup
                val spread = holder?.getChildAt(0) as? ViewGroup
                spread != null && spread.childCount == 2 &&
                    field(spread.getChildAt(0), "stream") != null &&
                    field(spread.getChildAt(1), "stream") != null
            }
            val child = (viewer.view as ViewGroup).getChildAt(0) as ViewGroup
            val list = child.getChildAt(0) as RecyclerView
            val holder = checkNotNull(list.layoutManager?.findViewByPosition(1)) as ViewGroup
            val spread = holder.getChildAt(0) as ViewGroup
            val leftTile = spread.getChildAt(0) as ViewGroup
            val rightTile = spread.getChildAt(1) as ViewGroup
            val leftImg = leftTile.getChildAt(0) as SubsamplingScaleImageView
            val rightImg = rightTile.getChildAt(0) as SubsamplingScaleImageView
            val bmp1 = Bitmap.createBitmap(400, 800, Bitmap.Config.ARGB_8888)
            val bmp2 = Bitmap.createBitmap(400, 800, Bitmap.Config.ARGB_8888)
            try {
                layout(viewer.view)
                setReadyImage(leftImg, bmp1)
                setReadyImage(rightImg, bmp2)
                layout(viewer.view)

                val visible = viewer.visibleBubblePages()
                assertEquals(2, visible.size)
                assertEquals(listOf(1, 2), visible.map { it.page.number })

                for (pageEntry in visible) {
                    val bubble = ViewerBubbleRect(100f, 200f, 120f, 160f)
                    val vpRect = checkNotNull(pageEntry.orientedToViewport(bubble))
                    val hit = checkNotNull(viewer.hitTestBubblePage(vpRect.centerX(), vpRect.centerY()))
                    assertEquals(pageEntry.page.number, hit.page.number)
                    assertEquals(160f, hit.orientedPoint.x, 2f)
                    assertEquals(280f, hit.orientedPoint.y, 2f)
                }
            } finally {
                leftImg.recycle()
                rightImg.recycle()
                bmp1.recycle()
                bmp2.recycle()
            }
        }
    }

    @Test
    @Config(sdk = [26])
    fun api26ClassLoadingIsolatesAgslAndRunsLutPipelineCleanly() {
        val filter = MangaFilterPresetId.BW_CLEAN.filter
        val lut = PrecomputedColorLut.build(filter)
        assertEquals(PrecomputedColorLut.Mode.MODE_3D_TETRA, lut.mode)
        val bmp = Bitmap.createBitmap(8, 8, Bitmap.Config.ARGB_8888).apply {
            eraseColor(Color.rgb(210, 210, 210))
        }
        try {
            assertTrue(lut.applyInPlace(bmp))
            val px = bmp.getPixel(4, 4)
            assertEquals(Color.red(px), Color.green(px))
            assertEquals(Color.green(px), Color.blue(px))
            assertTrue(abs(Color.red(px) - 231) <= 2)
        } finally {
            bmp.recycle()
        }
    }

    @Test
    @Config(
        sdk = [34],
        qualifiers = "w393dp-h820dp-mdpi",
        shadows = [ShadowHostImageDecoder::class],
    )
    fun webtoonCropBordersBubbleCoordinateAlignmentAcrossFullHalfAndRotation() {
        val contentBg = Color.rgb(32, 32, 48)
        val bubbleColor = Color.rgb(0, 220, 40)

        fun encodePng(bitmap: Bitmap): ByteArray = try {
            ByteArrayOutputStream().also { out ->
                check(bitmap.compress(Bitmap.CompressFormat.PNG, 100, out))
            }.toByteArray()
        } finally {
            bitmap.recycle()
        }

        fun paintRect(bitmap: Bitmap, left: Int, top: Int, right: Int, bottom: Int, color: Int) {
            val canvas = Canvas(bitmap)
            val paint = Paint().apply { this.color = color }
            canvas.drawRect(left.toFloat(), top.toFloat(), right.toFloat(), bottom.toFloat(), paint)
        }

        fun runWebtoonCase(
            pngBytes: ByteArray,
            rawSize: PageSize,
            configure: (ViewerSpec) -> ViewerSpec,
            expectedHalf: PageHalf,
            expectedRotation: Int,
            expectedEffectiveSize: PageSize,
            expectedSourceRegion: Rect?,
            bubbleEffective: BubbleCandidate,
            expectedWorkingTopLeftColor: Int,
        ) {
            ShadowHostImageDecoder.reset()
            val controller = Robolectric.buildActivity(Activity::class.java).setup()
            val activity = controller.get()
            val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
            val store = ReaderPageStore(temporary.newFolder(), { true }) { _, _, transfer ->
                transfer(pngBytes.inputStream(), pngBytes.size.toLong())
            }
            val spec = configure(
                ViewerSpec(
                    effectiveMode = ReadingMode.WEBTOON,
                    scaleType = ScaleType.FIT_SCREEN,
                    zoomStart = ZoomStart.AUTOMATIC,
                    landscapeZoom = false,
                    navigateToPan = false,
                    cropBorders = false,
                    dualPageSplit = false,
                    dualPageInvert = false,
                    dualPageRotateToFit = false,
                    dualPageRotateToFitInvert = false,
                    doublePages = false,
                    shiftDoublePages = false,
                    webtoonSidePadding = 0,
                    webtoonDoubleTapZoom = false,
                    webtoonDisableZoomOut = false,
                    pageTransitions = false,
                    alwaysShowChapterTransition = true,
                    autoBackground = false,
                    downsampleFilter = DownsampleFilter.OFF,
                    einkMode = true,
                ),
            )
            val events = object : ViewerEvents {
                override val transitionAppearance = ChapterTransitionAppearance(Color.BLACK, false)
                override fun viewed(page: Int, pageFinished: Boolean, half: PageHalf) = Unit
                override fun tap(x: Float, y: Float) = Unit
                override fun longPress(target: LongPressPageTarget) = Unit
                override fun toggleControls() = Unit
                override fun pageError(error: Throwable) = Unit
                override fun transition(forward: Boolean) = Unit
                override fun transitionInfo(forward: Boolean) = ChapterTransitionInfo("Vol", "Next", forward)
                override fun pageBackgroundDetected(color: Int) = Unit
            }
            val book = ReaderBook("book-crop", "series-crop", "Volume", "1", 1)
            val pages = listOf(ReaderPage(1, rawSize))
            val viewer = WebtoonViewer(activity, scope, store, book, pages, spec, events, start = 1, startHalf = expectedHalf)
            try {
                activity.setContentView(
                    FrameLayout(activity).apply {
                        addView(viewer.view, FrameLayout.LayoutParams(393, 720))
                    },
                )
                layout(viewer.view)
                eventually {
                    layout(viewer.view)
                    val loadedSizes = field(viewer, "sizes") as Map<*, *>
                    loadedSizes.isNotEmpty() && viewer.visibleBubblePages().any {
                        it.half == expectedHalf &&
                            (expectedSourceRegion == null || it.sourceRegion != null)
                    }
                }
                layout(viewer.view)

                val visible = viewer.visibleBubblePages().first { it.half == expectedHalf }
                assertEquals(expectedSourceRegion, visible.sourceRegion)
                assertEquals(expectedEffectiveSize, visible.effectiveSize)
                assertEquals(expectedRotation, visible.rotation)

                val vpRect = checkNotNull(
                    visible.orientedToViewport(
                        ViewerBubbleRect(
                            x = bubbleEffective.x,
                            y = bubbleEffective.y,
                            width = bubbleEffective.width,
                            height = bubbleEffective.height,
                        ),
                    ),
                )
                val hit = checkNotNull(viewer.hitTestBubblePage(vpRect.centerX(), vpRect.centerY()))
                assertEquals(expectedHalf, hit.half)
                assertEquals(expectedRotation, hit.rotation)
                assertEquals(expectedEffectiveSize, hit.effectiveSize)
                assertEquals(expectedSourceRegion, hit.sourceRegion)
                assertEquals(bubbleEffective.centerX, hit.orientedPoint.x, 2f)
                assertEquals(bubbleEffective.centerY, hit.orientedPoint.y, 2f)

                val cropRect = checkNotNull(
                    BubbleGeometry.computeBubbleCropRect(
                        bubble = bubbleEffective,
                        effectiveW = hit.effectiveSize.width,
                        effectiveH = hit.effectiveSize.height,
                    ),
                )
                val slotKey = BubblePageSlotKey(
                    bookId = book.id,
                    pageNumber = hit.page.number,
                    half = hit.half,
                    cropBorders = spec.cropBorders,
                    rotation = hit.rotation,
                    effectiveW = hit.effectiveSize.width,
                    effectiveH = hit.effectiveSize.height,
                )
                val tapHit = BubbleTapHit(
                    book = book,
                    page = hit.page,
                    slotKey = slotKey,
                    effectiveX = hit.orientedPoint.x,
                    effectiveY = hit.orientedPoint.y,
                    contentRectPx = RectF(0f, 0f, 393f, 720f),
                    viewportWidthPx = 393,
                    viewportHeightPx = 720,
                    density = 1f,
                    sourceRegion = hit.sourceRegion?.let(::Rect),
                    displayBitmap = null,
                )
                val scaleResult = BubblePopupScaleResult(
                    contentWidthDp = cropRect.width().toFloat(),
                    contentHeightDp = cropRect.height().toFloat(),
                    cardWidthDp = cropRect.width().toFloat(),
                    cardHeightDp = cropRect.height().toFloat(),
                    canvasWidthPx = cropRect.width(),
                    canvasHeightPx = cropRect.height(),
                    scale = 1f,
                    density = 1f,
                )

                val coordinator = BubbleDetectionCoordinator(
                    openCachedOnly = { b, p -> store.openCachedOnly(b, p) },
                    budget = BubbleRuntimeBudget.STANDARD,
                    workerDispatcher = Dispatchers.Unconfined,
                    ioDispatcher = Dispatchers.Unconfined,
                )
                val cropped = checkNotNull(runBlocking { coordinator.cropFromCachedDisk(tapHit, bubbleEffective, scaleResult) })
                try {
                    assertEquals(cropRect.width(), cropped.width)
                    assertEquals(cropRect.height(), cropped.height)
                    // Center of cropped bubble must hit the real bubble pixels with zero (cropLeft, cropTop) offset.
                    assertEquals(bubbleColor, cropped.getPixel(cropped.width / 2, cropped.height / 2))
                    // Padded corner around the bubble must stay inside contentBg (never shifted into white margin).
                    assertEquals(contentBg, cropped.getPixel(0, 0))
                } finally {
                    cropped.recycle()
                }

                // Verify NativeReaderActivity.decodeCachedWorkingBitmap produces the exact aligned working bitmap.
                val readerActivity = Robolectric.buildActivity(NativeReaderActivity::class.java).get()
                NativeReaderActivity::class.java.getDeclaredField("store").apply { isAccessible = true }
                    .set(readerActivity, store)
                NativeReaderActivity::class.java.getDeclaredMethod("setViewerSpec", ViewerSpec::class.java)
                    .apply { isAccessible = true }
                    .invoke(readerActivity, spec)
                val decodeMethod = NativeReaderActivity::class.java.getDeclaredMethod(
                    "decodeCachedWorkingBitmap",
                    ReaderBook::class.java,
                    ViewerBubblePageHit::class.java,
                    Int::class.javaPrimitiveType,
                    Continuation::class.java,
                ).apply { isAccessible = true }
                val working = checkNotNull(
                    runBlocking {
                        suspendCancellableCoroutine<RetainedBitmap?> { cont ->
                            val immediate = decodeMethod.invoke(readerActivity, book, hit, 960, cont)
                            if (immediate !== COROUTINE_SUSPENDED) {
                                cont.resume(immediate as RetainedBitmap?)
                            }
                        }
                    },
                )
                try {
                    assertEquals(expectedEffectiveSize.width, working.width)
                    assertEquals(expectedEffectiveSize.height, working.height)
                    val centerPixel = working.withBitmap { bmp ->
                        bmp.getPixel(bubbleEffective.centerX.toInt(), bubbleEffective.centerY.toInt())
                    }
                    val topLeftPixel = working.withBitmap { bmp -> bmp.getPixel(0, 0) }
                    assertEquals(bubbleColor, centerPixel)
                    assertEquals(expectedWorkingTopLeftColor, topLeftPixel)
                } finally {
                    working.releaseOwner()
                }
            } finally {
                scope.cancel()
                viewer.recycle()
                store.close()
                shadowOf(Looper.getMainLooper()).idle()
                controller.destroy()
                ShadowHostImageDecoder.reset()
            }
        }

        // Case 1: FULL + cropBorders = true with asymmetric white margins (left=40, top=60, right=20, bottom=30).
        // Raw 300x450 -> cropped 240x360; bubble at cropped (16..64, 16..64) = raw (56..104, 76..124).
        val fullAsymmetricPng = encodePng(
            Bitmap.createBitmap(300, 450, Bitmap.Config.ARGB_8888).apply {
                eraseColor(Color.WHITE)
                paintRect(this, 40, 60, 280, 420, contentBg)
                paintRect(this, 56, 76, 104, 124, bubbleColor)
            },
        )
        runWebtoonCase(
            pngBytes = fullAsymmetricPng,
            rawSize = PageSize(300, 450),
            configure = { it.copy(cropBorders = true) },
            expectedHalf = PageHalf.FULL,
            expectedRotation = 0,
            expectedEffectiveSize = PageSize(240, 360),
            expectedSourceRegion = null,
            bubbleEffective = BubbleCandidate(16f, 16f, 48f, 48f, 0.95f, BubbleKind.NORMAL_LIGHT),
            expectedWorkingTopLeftColor = contentBg,
        )

        // Case 2: FULL + cropBorders = false on the same PNG -> uncropped 300x450, sourceRegion == null.
        runWebtoonCase(
            pngBytes = fullAsymmetricPng,
            rawSize = PageSize(300, 450),
            configure = { it.copy(cropBorders = false) },
            expectedHalf = PageHalf.FULL,
            expectedRotation = 0,
            expectedEffectiveSize = PageSize(300, 450),
            expectedSourceRegion = null,
            bubbleEffective = BubbleCandidate(56f, 76f, 48f, 48f, 0.95f, BubbleKind.NORMAL_LIGHT),
            expectedWorkingTopLeftColor = Color.WHITE,
        )

        // Case 3: FULL + cropBorders = true + dualPageRotateToFit (90° CW) on wide PNG with asymmetric borders.
        // Raw 460x310 with (left=40, top=60, right=20, bottom=30) -> cropped 400x220 -> rotated 90° CW = 220x400.
        // Cropped raw bubble (u=16..64, v=16..64) = raw (56..104, 76..124) -> rotated effective (ex=156..204, ey=16..64).
        val wideRotatePng = encodePng(
            Bitmap.createBitmap(460, 310, Bitmap.Config.ARGB_8888).apply {
                eraseColor(Color.WHITE)
                paintRect(this, 40, 60, 440, 280, contentBg)
                paintRect(this, 56, 76, 104, 124, bubbleColor)
            },
        )
        runWebtoonCase(
            pngBytes = wideRotatePng,
            rawSize = PageSize(460, 310),
            configure = { it.copy(cropBorders = true, dualPageRotateToFit = true) },
            expectedHalf = PageHalf.FULL,
            expectedRotation = 90,
            expectedEffectiveSize = PageSize(220, 400),
            expectedSourceRegion = null,
            bubbleEffective = BubbleCandidate(156f, 16f, 48f, 48f, 0.95f, BubbleKind.NORMAL_LIGHT),
            expectedWorkingTopLeftColor = contentBg,
        )

        // Case 4: HALF (LEFT) + cropBorders = true on wide spread PNG.
        // Raw 600x320; left half [0..300) x [0..320) has borders (left=40, top=50, right=10, bottom=30) -> Rect(40, 50, 290, 290).
        // Bubble at effective (16..64, 16..64) inside cropped left half = raw (56..104, 66..114).
        val splitSpreadPng = encodePng(
            Bitmap.createBitmap(600, 320, Bitmap.Config.ARGB_8888).apply {
                eraseColor(Color.WHITE)
                paintRect(this, 40, 50, 290, 290, contentBg)
                paintRect(this, 56, 66, 104, 114, bubbleColor)
                paintRect(this, 320, 20, 580, 300, contentBg)
            },
        )
        runWebtoonCase(
            pngBytes = splitSpreadPng,
            rawSize = PageSize(600, 320),
            configure = { it.copy(cropBorders = true, dualPageSplit = true) },
            expectedHalf = PageHalf.LEFT,
            expectedRotation = 0,
            expectedEffectiveSize = PageSize(250, 240),
            expectedSourceRegion = Rect(40, 50, 290, 290),
            bubbleEffective = BubbleCandidate(16f, 16f, 48f, 48f, 0.95f, BubbleKind.NORMAL_LIGHT),
            expectedWorkingTopLeftColor = contentBg,
        )

        // Case 5: HALF (LEFT) + cropBorders = false -> raw left half Rect(0, 0, 300, 320), effective 300x320.
        runWebtoonCase(
            pngBytes = splitSpreadPng,
            rawSize = PageSize(600, 320),
            configure = { it.copy(cropBorders = false, dualPageSplit = true) },
            expectedHalf = PageHalf.LEFT,
            expectedRotation = 0,
            expectedEffectiveSize = PageSize(300, 320),
            expectedSourceRegion = Rect(0, 0, 300, 320),
            bubbleEffective = BubbleCandidate(56f, 66f, 48f, 48f, 0.95f, BubbleKind.NORMAL_LIGHT),
            expectedWorkingTopLeftColor = Color.WHITE,
        )
    }

    @Implements(ImageDecoder::class)
    class ShadowHostImageDecoder {
        private data class DecodedEntry(val bitmap: Bitmap, val cropLeft: Int, val cropTop: Int)

        @Implementation
        protected fun nativeDecode(
            nativePtr: Long,
            sampleSize: Int,
            x: Int,
            y: Int,
            width: Int,
            height: Int,
        ): Bitmap? {
            val entry = entries[nativePtr] ?: return null
            val srcLeft = entry.cropLeft + x
            val srcTop = entry.cropTop + y
            val s = max(1, sampleSize)
            val outW = max(1, width / s)
            val outH = max(1, height / s)
            val out = Bitmap.createBitmap(outW, outH, Bitmap.Config.ARGB_8888)
            val canvas = Canvas(out)
            canvas.drawBitmap(
                entry.bitmap,
                Rect(srcLeft, srcTop, srcLeft + width, srcTop + height),
                Rect(0, 0, outW, outH),
                Paint(),
            )
            return out
        }

        @Implementation
        protected fun nativeRecycle(nativePtr: Long) {
            entries.remove(nativePtr)?.bitmap?.let { bmp ->
                if (!bmp.isRecycled) bmp.recycle()
            }
        }

        companion object {
            private val nextHandle = AtomicLong(1L)
            private val entries = ConcurrentHashMap<Long, DecodedEntry>()

            fun reset() {
                val iter = entries.entries.iterator()
                while (iter.hasNext()) {
                    val bmp = iter.next().value.bitmap
                    iter.remove()
                    if (!bmp.isRecycled) bmp.recycle()
                }
            }

            @Implementation
            @JvmStatic
            fun __staticInitializer__() {
                val ctor = ImageDecoder.Companion::class.java
                    .getDeclaredConstructor(DefaultConstructorMarker::class.java)
                    .apply { isAccessible = true }
                ReflectionHelpers.setStaticField(ImageDecoder::class.java, "Companion", ctor.newInstance(null))
            }

            @Implementation
            @JvmStatic
            fun nativeNewInstance(
                stream: InputStream,
                cropBorders: Boolean,
                displayProfile: ByteArray?,
            ): ImageDecoder? {
                val decoded = BitmapFactory.decodeStream(stream) ?: return null
                val bounds = if (cropBorders) computeWhiteBorderBounds(decoded) else Rect(0, 0, decoded.width, decoded.height)
                val handle = nextHandle.getAndIncrement()
                entries[handle] = DecodedEntry(decoded, bounds.left, bounds.top)
                val ctor = ImageDecoder::class.java.getDeclaredConstructor(
                    Long::class.javaPrimitiveType,
                    Int::class.javaPrimitiveType,
                    Int::class.javaPrimitiveType,
                ).apply { isAccessible = true }
                return ctor.newInstance(handle, bounds.width(), bounds.height())
            }

            private fun computeWhiteBorderBounds(bitmap: Bitmap): Rect {
                val w = bitmap.width
                val h = bitmap.height
                val pixels = IntArray(w * h)
                bitmap.getPixels(pixels, 0, w, 0, 0, w, h)
                fun isWhite(color: Int): Boolean =
                    Color.alpha(color) < 16 ||
                        (Color.red(color) >= 245 && Color.green(color) >= 245 && Color.blue(color) >= 245)

                var left = 0
                while (left < w && (0 until h).all { y -> isWhite(pixels[y * w + left]) }) left++
                var right = w
                while (right > left && (0 until h).all { y -> isWhite(pixels[y * w + right - 1]) }) right--
                var top = 0
                while (top < h && (left until right).all { x -> isWhite(pixels[top * w + x]) }) top++
                var bottom = h
                while (bottom > top && (left until right).all { x -> isWhite(pixels[(bottom - 1) * w + x]) }) bottom--
                return if (right > left && bottom > top) Rect(left, top, right, bottom) else Rect(0, 0, w, h)
            }
        }
    }

    private fun locateGoldenFixture(): File {
        val candidates = listOf(
            File("../tests/fixtures/manga-filter-golden.json"),
            File("../../tests/fixtures/manga-filter-golden.json"),
            File("tests/fixtures/manga-filter-golden.json"),
        )
        return candidates.firstOrNull { it.isFile }
            ?: error("Unable to locate tests/fixtures/manga-filter-golden.json from ${File(".").absolutePath}")
    }

    private fun solidPng(width: Int, height: Int, color: Int): ByteArray {
        val bmp = Bitmap.createBitmap(width, height, Bitmap.Config.ARGB_8888).apply { eraseColor(color) }
        return try {
            val out = ByteArrayOutputStream()
            check(bmp.compress(Bitmap.CompressFormat.PNG, 100, out))
            out.toByteArray()
        } finally {
            bmp.recycle()
        }
    }

    private fun withViewer(
        mode: ReadingMode,
        scale: ScaleType = ScaleType.FIT_SCREEN,
        einkMode: Boolean = false,
        pages: List<ReaderPage>,
        configure: (ViewerSpec) -> ViewerSpec = { it },
        fetchImage: (suspend (Int) -> ByteArray)? = null,
        renderBase: ((java.io.InputStream, Rect?, Boolean, Int, Int, DownsampleFilter, Int) -> Bitmap?)? = null,
        exercise: (ReaderViewer) -> Unit,
    ) {
        val controller = Robolectric.buildActivity(Activity::class.java).setup()
        val activity = controller.get()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        val store = ReaderPageStore(temporary.newFolder(), { true }) { key, _, transfer ->
            if (fetchImage == null) {
                awaitCancellation()
            } else {
                val bytes = fetchImage(key.number)
                transfer(bytes.inputStream(), bytes.size.toLong())
            }
        }
        val spec = configure(
            ViewerSpec(
                effectiveMode = mode,
                scaleType = scale,
                zoomStart = ZoomStart.AUTOMATIC,
                landscapeZoom = false,
                navigateToPan = false,
                cropBorders = false,
                dualPageSplit = false,
                dualPageInvert = false,
                dualPageRotateToFit = false,
                dualPageRotateToFitInvert = false,
                doublePages = false,
                shiftDoublePages = false,
                webtoonSidePadding = 0,
                webtoonDoubleTapZoom = false,
                webtoonDisableZoomOut = false,
                pageTransitions = !einkMode,
                alwaysShowChapterTransition = true,
                autoBackground = false,
                einkMode = einkMode,
            ),
        )
        val events = object : ViewerEvents {
            override val transitionAppearance = ChapterTransitionAppearance(Color.BLACK, false)
            override fun viewed(page: Int, pageFinished: Boolean, half: PageHalf) = Unit
            override fun tap(x: Float, y: Float) = Unit
            override fun longPress(target: LongPressPageTarget) = Unit
            override fun toggleControls() = Unit
            override fun pageError(error: Throwable) = Unit
            override fun transition(forward: Boolean) = Unit
            override fun transitionInfo(forward: Boolean) = ChapterTransitionInfo("Vol", "Next", forward)
            override fun pageBackgroundDetected(color: Int) = Unit
        }
        val book = ReaderBook("book", "series", "Volume", "1", pages.size)
        val viewer = if (mode.isWebtoonType) {
            createReaderViewer(activity, scope, store, book, pages, spec, events, 1, PageHalf.FULL)
        } else if (renderBase != null) {
            PagerViewer(activity, scope, store, book, pages, spec, events, 1, PageHalf.FULL, renderBase = renderBase)
        } else {
            PagerViewer(activity, scope, store, book, pages, spec, events, 1, PageHalf.FULL)
        }
        try {
            activity.setContentView(
                FrameLayout(activity).apply {
                    addView(viewer.view, FrameLayout.LayoutParams(393, 720))
                },
            )
            layout(viewer.view)
            exercise(viewer)
        } finally {
            scope.cancel()
            viewer.recycle()
            store.close()
            controller.destroy()
        }
    }

    private fun tiledPageAt(viewer: ReaderViewer, position: Int): ViewGroup? {
        val child = (viewer.view as ViewGroup).getChildAt(0) as ViewGroup
        val list = child.getChildAt(0) as RecyclerView
        val holder = list.layoutManager?.findViewByPosition(position) as? ViewGroup ?: return null
        val spread = holder.getChildAt(0) as? ViewGroup ?: return null
        return if (spread.childCount > 0) spread.getChildAt(0) as? ViewGroup else null
    }

    private fun field(target: Any, name: String): Any? =
        target.javaClass.getDeclaredField(name).apply { isAccessible = true }.get(target)

    private fun setReadyImage(image: SubsamplingScaleImageView, bitmap: Bitmap) {
        val frame = Bitmap.createBitmap(image.width.coerceAtLeast(1), image.height.coerceAtLeast(1), Bitmap.Config.ARGB_8888)
        try {
            image.setImage(ImageSource.cachedBitmap(bitmap))
            image.draw(Canvas(frame))
        } finally {
            frame.recycle()
        }
    }

    private fun layout(view: View) {
        view.measure(
            View.MeasureSpec.makeMeasureSpec(393, View.MeasureSpec.EXACTLY),
            View.MeasureSpec.makeMeasureSpec(720, View.MeasureSpec.EXACTLY),
        )
        view.layout(0, 0, 393, 720)
        shadowOf(Looper.getMainLooper()).idle()
    }

    private fun eventually(condition: () -> Boolean) {
        val deadline = System.nanoTime() + Duration.ofSeconds(5).toNanos()
        while (!condition() && System.nanoTime() < deadline) {
            shadowOf(Looper.getMainLooper()).idle()
            Thread.sleep(5)
        }
        assertTrue(condition())
    }
}
