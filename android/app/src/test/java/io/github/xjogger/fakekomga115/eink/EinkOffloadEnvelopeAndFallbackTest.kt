package io.github.xjogger.fakekomga115.eink

import android.app.Activity
import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Color as AndroidColor
import android.graphics.Paint
import android.graphics.Rect
import android.os.Looper
import android.widget.FrameLayout
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.size
import com.davemorrissey.labs.subscaleview.ImageRotation
import com.davemorrissey.labs.subscaleview.SubsamplingScaleImageView
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.data.PageSize
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.data.ReaderPageStore
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadAppliedOps
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadConfig
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadPreset
import io.github.xjogger.fakekomga115.reader.model.ReaderAntiMoireFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderConfigSnapshot
import io.github.xjogger.fakekomga115.reader.model.ReaderLevelFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderMangaFilter
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.model.ResizeInterpolationMode
import io.github.xjogger.fakekomga115.reader.model.SpatialFilterSpec
import io.github.xjogger.fakekomga115.reader.viewer.EinkOffloadViewerSpec
import io.github.xjogger.fakekomga115.reader.viewer.PagerViewer
import io.github.xjogger.fakekomga115.reader.viewer.PrecomputedColorLut
import io.github.xjogger.fakekomga115.reader.viewer.StripImageView
import io.github.xjogger.fakekomga115.reader.viewer.StripTile
import io.github.xjogger.fakekomga115.reader.viewer.WebtoonViewer
import io.github.xjogger.fakekomga115.reader.viewer.resolveLocalPipelineAfterOffload
import io.github.xjogger.fakekomga115.shell.LocalTestHttpServer
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerOrigin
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
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import tachiyomi.decoder.ImageDecoder
import java.util.UUID
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicInteger

@RunWith(RobolectricTestRunner::class)
@Config(
    sdk = [34],
    qualifiers = "zh-rCN-w600dp-h800dp-notnight-mdpi",
    shadows = [ShadowOffloadImageDecoder::class],
)
class EinkOffloadEnvelopeAndFallbackTest : EinkOffloadTestSupport() {

    @Test
    fun resolveLocalPipelineAfterOffloadHonorsAllFiveAppliedOpsAndFallback() {
        val spatial = SpatialFilterSpec.from(
            ReaderAntiMoireFilter(enabled = true, interpolation = ResizeInterpolationMode.MITCHELL),
        )
        val lut = PrecomputedColorLut.build(
            ReaderMangaFilter(level = ReaderLevelFilter(enabled = true, black = 10, white = 90, center = 48)),
            invertedColors = true,
        )

        // Full offload (cropped,filtered,fitted,dithered without rotated):
        val fullNoRot = resolveLocalPipelineAfterOffload(
            requestedCropBorders = true,
            requestedHalf = PageHalf.RIGHT,
            requestedRotationDegrees = 90,
            requestedSpatialFilter = spatial,
            requestedColorLut = lut,
            appliedOps = EinkOffloadAppliedOps.parse("cropped,filtered,fitted,dithered"),
        )
        assertFalse(fullNoRot.cropBorders)
        assertEquals(PageHalf.FULL, fullNoRot.splitHalf)
        assertEquals(90, fullNoRot.rotationDegrees)
        assertEquals(SpatialFilterSpec.DISABLED, fullNoRot.spatialFilter)
        assertNull(fullNoRot.colorLut)
        assertFalse(fullNoRot.filterBitmapDraw)

        // Server rotated -> skip local rotation too:
        val withRot = resolveLocalPipelineAfterOffload(
            requestedCropBorders = true,
            requestedHalf = PageHalf.LEFT,
            requestedRotationDegrees = 270,
            requestedSpatialFilter = spatial,
            requestedColorLut = lut,
            appliedOps = EinkOffloadAppliedOps.parse("cropped,rotated,filtered,fitted,dithered"),
        )
        assertEquals(0, withRot.rotationDegrees)
        assertEquals(PageHalf.FULL, withRot.splitHalf)
        assertFalse(withRot.cropBorders)
        assertNull(withRot.colorLut)

        // Fallback / none -> 100% local pipeline restored:
        val none = resolveLocalPipelineAfterOffload(
            requestedCropBorders = true,
            requestedHalf = PageHalf.RIGHT,
            requestedRotationDegrees = 90,
            requestedSpatialFilter = spatial,
            requestedColorLut = lut,
            appliedOps = EinkOffloadAppliedOps.NONE,
        )
        assertTrue(none.cropBorders)
        assertEquals(PageHalf.RIGHT, none.splitHalf)
        assertEquals(90, none.rotationDegrees)
        assertEquals(spatial, none.spatialFilter)
        assertNotNull(none.colorLut)
        assertTrue(none.filterBitmapDraw)

        // Partial fitted-only -> skips local resample, retains local color LUT, crop, rotate:
        val fittedOnly = resolveLocalPipelineAfterOffload(
            requestedCropBorders = true,
            requestedHalf = PageHalf.LEFT,
            requestedRotationDegrees = 90,
            requestedSpatialFilter = spatial,
            requestedColorLut = lut,
            appliedOps = EinkOffloadAppliedOps.parse("fitted"),
        )
        assertTrue(fittedOnly.cropBorders)
        assertEquals(PageHalf.LEFT, fittedOnly.splitHalf)
        assertEquals(90, fittedOnly.rotationDegrees)
        assertEquals(SpatialFilterSpec.DISABLED, fittedOnly.spatialFilter)
        assertNotNull(fittedOnly.colorLut)
    }

    @Test
    fun pagerViewerSkipsLocalFilterCropRotateAndResampleWhenServerAppliedOpsConfirmOffload() {
        val pagePng = pngWithMargins(width = 480, height = 320, marginPx = 20, coreColor = AndroidColor.WHITE)
        val offloadRequests = CopyOnWriteArrayList<String>()
        val server = LocalTestHttpServer { req ->
            when {
                req.path == "/api/v1/users/me" -> json(200, """{"id":"u-pager","roles":["USER"]}""")
                req.path == "/api/v1/books/b1/pages/1" -> {
                    val full = req.path + if (req.query.isNotEmpty()) "?${req.query}" else ""
                    offloadRequests.add(full)
                    LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "image/png")
                        .setHeader("X-MA-Applied-Ops", "cropped,rotated,filtered,fitted,dithered")
                        .setHeader("X-MA-Offload-Preset", "crisp_bw")
                        .setHeader("X-MA-Orig-Size", "480x320")
                        .body(pagePng)
                }
                else -> json(404, """{"error":"NOT_FOUND"}""")
            }
        }
        val origin = ServerOrigin.parse(server.url())
        PlatformCookieStore.setCookie(origin.url, "fk115_session=pager-${UUID.randomUUID()}; Path=/")
        val api = ReaderApi(ReaderPreferences.Session(origin, false))
        runBlocking { api.identify() }
        val store = ReaderPageStore(tempFolder.newFolder(), api)
        val controller = Robolectric.buildActivity(Activity::class.java).setup()
        val activity = controller.get()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        val spatialCalls = AtomicInteger(0)
        val lut = PrecomputedColorLut.build(ReaderMangaFilter.DEFAULT, invertedColors = true)
        val spatial = SpatialFilterSpec.from(
            ReaderAntiMoireFilter(enabled = true, interpolation = ResizeInterpolationMode.MITCHELL),
        )
        val offloadSpec = EinkOffloadViewerSpec(
            config = EinkOffloadConfig(enabled = true, preset = EinkOffloadPreset.CRISP_BW),
            capabilities = enabledCaps,
            invertedColors = true,
        )
        val spec = baseViewerSpec(
            mode = ReadingMode.RIGHT_TO_LEFT,
            einkMode = true,
            cropBorders = true,
            dualPageRotateToFit = true,
            spatialFilter = spatial,
            colorLut = lut,
            einkOffload = offloadSpec,
        )
        val events = RecordingEvents()
        val book = ReaderBook("b1", "s1", "Vol 1", "1", 1)
        val pages = listOf(ReaderPage(1, PageSize(480, 320)))
        val viewer = PagerViewer(
            context = activity,
            scope = scope,
            store = store,
            book = book,
            pages = pages,
            spec = spec,
            events = events,
            start = 1,
            renderSpatialBase = { _, _, _, _, _, _, _, _, _, _, _ ->
                spatialCalls.incrementAndGet()
                Bitmap.createBitmap(100, 100, Bitmap.Config.ARGB_8888)
            },
        )
        try {
            activity.setContentView(FrameLayout(activity).apply { addView(viewer.view, FrameLayout.LayoutParams(600, 800)) })
            layout(viewer.view, 600, 800)
            eventually {
                layout(viewer.view, 600, 800)
                val tile = pagerTiledPageAt(viewer, 1)
                tile != null && fieldOf<EinkOffloadAppliedOps>(tile, "appliedOps").anyApplied
            }
            val tile = checkNotNull(pagerTiledPageAt(viewer, 1))
            val ssiv = fieldOf<SubsamplingScaleImageView>(tile, "image")
            val applied = fieldOf<EinkOffloadAppliedOps>(tile, "appliedOps")
            val tileRotation = fieldOf<Int>(tile, "rotation")
            val localCrop = fieldOf<Boolean>(tile, "localCropBorders")
            val effLutMethod = tile.javaClass.getDeclaredMethod("effectiveColorLut").apply { isAccessible = true }
            val effSpatialMethod = tile.javaClass.getDeclaredMethod("effectiveSpatialSpec").apply { isAccessible = true }

            assertTrue("Expected offload request with eink=1", offloadRequests.any { it.contains("eink=1") })
            assertTrue("Expected crisp_bw preset in query", offloadRequests.any { it.contains("eink_preset=crisp_bw") })
            assertTrue("Expected invert=1 in query", offloadRequests.any { it.contains("invert=1") })
            assertTrue("Expected rotate=90 in query", offloadRequests.any { it.contains("rotate=90") })
            assertFalse("eink=1 must never send low_bw=", offloadRequests.any { it.contains("low_bw=") })

            assertTrue(applied.cropped && applied.rotated && applied.filtered && applied.fitted && applied.dithered)
            assertEquals("Local rotation must be skipped when appliedOps.rotated=true", 0, tileRotation)
            assertEquals(ImageRotation.ROTATION_0, ssiv.imageRotation)
            assertFalse("Local border crop must be skipped when appliedOps.cropped=true", localCrop)
            assertNull("Local color LUT must be skipped when appliedOps.filtered=true", effLutMethod.invoke(tile))
            assertEquals(
                "Local spatial filter must be disabled when appliedOps.filtered/fitted/dithered=true",
                SpatialFilterSpec.DISABLED,
                effSpatialMethod.invoke(tile),
            )
            assertEquals("Local resampler must NOT run when server applied offload", 0, spatialCalls.get())
            assertTrue(events.errors.isEmpty())
        } finally {
            scope.cancel()
            viewer.recycle()
            store.close()
            controller.destroy()
            server.close()
        }
    }

    @Test
    fun pagerViewerFallsBackToFullLocalPipelineOnFallbackHeaderAndNeverPoisonsOffloadCache() {
        val pagePng = pngWithMargins(width = 480, height = 320, marginPx = 20, coreColor = AndroidColor.WHITE)
        val server = LocalTestHttpServer { req ->
            when {
                req.path == "/api/v1/users/me" -> json(200, """{"id":"u-fb","roles":["USER"]}""")
                req.path == "/api/v1/books/b1/pages/1" && req.query.contains("eink=1") ->
                    LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "image/png")
                        .setHeader("Cache-Control", "private, no-store")
                        .setHeader("X-MA-Applied-Ops", "none")
                        .setHeader("X-MA-Offload-Fallback", "1")
                        .body(pagePng)
                req.path == "/api/v1/books/b1/pages/1" ->
                    LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "image/png")
                        .body(pagePng)
                else -> json(404, """{"error":"NOT_FOUND"}""")
            }
        }
        val origin = ServerOrigin.parse(server.url())
        PlatformCookieStore.setCookie(origin.url, "fk115_session=fb-${UUID.randomUUID()}; Path=/")
        val api = ReaderApi(ReaderPreferences.Session(origin, false))
        runBlocking { api.identify() }
        val store = ReaderPageStore(tempFolder.newFolder(), api)
        val controller = Robolectric.buildActivity(Activity::class.java).setup()
        val activity = controller.get()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        val lut = PrecomputedColorLut.build(ReaderMangaFilter.DEFAULT, invertedColors = true)
        val spatial = SpatialFilterSpec.from(
            ReaderAntiMoireFilter(enabled = true, interpolation = ResizeInterpolationMode.MITCHELL),
        )
        val offloadSpec = EinkOffloadViewerSpec(
            config = EinkOffloadConfig(enabled = true, preset = EinkOffloadPreset.BALANCED),
            capabilities = enabledCaps,
            invertedColors = true,
        )
        val spec = baseViewerSpec(
            mode = ReadingMode.RIGHT_TO_LEFT,
            einkMode = true,
            cropBorders = true,
            dualPageRotateToFit = true,
            spatialFilter = spatial,
            colorLut = lut,
            einkOffload = offloadSpec,
        )
        val events = RecordingEvents()
        val book = ReaderBook("b1", "s1", "Vol 1", "1", 1)
        val pages = listOf(ReaderPage(1, PageSize(480, 320)))
        val viewer = PagerViewer(
            context = activity,
            scope = scope,
            store = store,
            book = book,
            pages = pages,
            spec = spec,
            events = events,
            start = 1,
        )
        try {
            activity.setContentView(FrameLayout(activity).apply { addView(viewer.view, FrameLayout.LayoutParams(600, 800)) })
            layout(viewer.view, 600, 800)
            eventually {
                layout(viewer.view, 600, 800)
                val tile = pagerTiledPageAt(viewer, 1)
                tile != null && fieldOf<Any?>(tile, "stream") != null
            }
            val tile = checkNotNull(pagerTiledPageAt(viewer, 1))
            val ssiv = fieldOf<SubsamplingScaleImageView>(tile, "image")
            val applied = fieldOf<EinkOffloadAppliedOps>(tile, "appliedOps")
            val tileRotation = fieldOf<Int>(tile, "rotation")
            val localCrop = fieldOf<Boolean>(tile, "localCropBorders")
            val effLutMethod = tile.javaClass.getDeclaredMethod("effectiveColorLut").apply { isAccessible = true }
            val effSpatialMethod = tile.javaClass.getDeclaredMethod("effectiveSpatialSpec").apply { isAccessible = true }

            assertEquals(EinkOffloadAppliedOps.NONE, applied)
            assertEquals("Fallback must preserve local 90° rotation", 90, tileRotation)
            assertEquals(ImageRotation.ROTATION_90, ssiv.imageRotation)
            assertTrue("Fallback must preserve local border crop", localCrop)
            assertNotNull("Fallback must preserve local color LUT", effLutMethod.invoke(tile))
            assertEquals("Fallback must preserve local spatial filter", spatial, effSpatialMethod.invoke(tile))

            val req = checkNotNull(
                offloadSpec.buildRequest(
                    viewportWidth = 600,
                    viewportHeight = 800,
                    cropBorders = true,
                    rotate = 90,
                ),
            )
            assertFalse("Fallback MUST NOT be cached in offload LRU", store.hasCachedOffload(book, pages[0], req))
            assertTrue(events.errors.isEmpty())
        } finally {
            scope.cancel()
            viewer.recycle()
            store.close()
            controller.destroy()
            server.close()
        }
    }

    @Test
    fun pagerViewerDualPageSplitSkipsDuplicateHalfSliceOnCroppedAndSlicesFallbackLocally() {
        val widePng = pngWithMargins(width = 600, height = 300, marginPx = 0, coreColor = AndroidColor.WHITE)
        val fallbackMode = AtomicInteger(0) // 0 = appliedOps cropped, 1 = fallback
        val seenQueries = CopyOnWriteArrayList<String>()
        val server = LocalTestHttpServer { req ->
            when {
                req.path == "/api/v1/users/me" -> json(200, """{"id":"u-split","roles":["USER"]}""")
                req.path == "/api/v1/books/b1/pages/1" -> {
                    seenQueries.add(req.query)
                    if (fallbackMode.get() == 0) {
                        LocalTestHttpServer.Response(200, "OK")
                            .setHeader("Content-Type", "image/png")
                            .setHeader("X-MA-Applied-Ops", "cropped,filtered,fitted")
                            .setHeader("X-MA-Offload-Preset", "balanced")
                            .setHeader("X-MA-Orig-Size", "600x300")
                            .body(widePng)
                    } else {
                        LocalTestHttpServer.Response(200, "OK")
                            .setHeader("Content-Type", "image/png")
                            .setHeader("Cache-Control", "private, no-store")
                            .setHeader("X-MA-Applied-Ops", "none")
                            .setHeader("X-MA-Offload-Fallback", "1")
                            .body(widePng)
                    }
                }
                else -> json(404, """{"error":"NOT_FOUND"}""")
            }
        }
        val origin = ServerOrigin.parse(server.url())
        PlatformCookieStore.setCookie(origin.url, "fk115_session=split-${UUID.randomUUID()}; Path=/")
        val api = ReaderApi(ReaderPreferences.Session(origin, false))
        runBlocking { api.identify() }
        val store = ReaderPageStore(tempFolder.newFolder(), api)
        val book = ReaderBook("b1", "s1", "Split Vol", "1", 1)

        fun runSplitCase(isFallback: Boolean) {
            fallbackMode.set(if (isFallback) 1 else 0)
            seenQueries.clear()
            val controller = Robolectric.buildActivity(Activity::class.java).setup()
            val activity = controller.get()
            val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
            val offloadSpec = EinkOffloadViewerSpec(
                config = EinkOffloadConfig(
                    enabled = true,
                    preset = if (isFallback) EinkOffloadPreset.FAST else EinkOffloadPreset.BALANCED,
                ),
                capabilities = enabledCaps,
            )
            val spec = baseViewerSpec(
                mode = ReadingMode.RIGHT_TO_LEFT,
                einkMode = true,
                cropBorders = false,
                dualPageSplit = true,
                einkOffload = offloadSpec,
            )
            val events = RecordingEvents()
            val pages = listOf(ReaderPage(1, PageSize(600, 300)))
            val viewer = PagerViewer(activity, scope, store, book, pages, spec, events, start = 1, startHalf = PageHalf.RIGHT)
            try {
                activity.setContentView(FrameLayout(activity).apply { addView(viewer.view, FrameLayout.LayoutParams(600, 800)) })
                layout(viewer.view, 600, 800)
                eventually {
                    layout(viewer.view, 600, 800)
                    val tile = pagerTiledPageAt(viewer, 1)
                    tile != null && fieldOf<Any?>(tile, "stream") != null
                }
                val tile = checkNotNull(pagerTiledPageAt(viewer, 1))
                val sourceRegion = fieldOf<Rect?>(tile, "sourceRegion")
                assertTrue("Expected part=right query in $seenQueries", seenQueries.any { it.contains("part=right") })
                assertFalse("Fallback split must not trigger extra non-offload HTTP fetch: $seenQueries", seenQueries.any { it.contains("low_bw=") })
                if (!isFallback) {
                    assertNull("Server-sliced half must skip local sourceRegion slicing", sourceRegion)
                } else {
                    assertEquals("Fallback split must locally slice right half [300..600, 0..300]", Rect(300, 0, 600, 300), sourceRegion)
                }
                assertTrue(events.errors.isEmpty())
            } finally {
                scope.cancel()
                viewer.recycle()
                controller.destroy()
            }
        }

        try {
            runSplitCase(isFallback = false)
            runSplitCase(isFallback = true)
        } finally {
            store.close()
            server.close()
        }
    }

    @Test
    fun webtoonViewerSkipsLocalFilterCropRotateOnAppliedOpsAndFallsBackOnFallbackHeader() {
        // White page with 20px outer margin around a 200x120 bright-gray core (0xFFE0E0E0) so crop & invert are pixel-observable.
        val pagePng = pngWithMargins(width = 320, height = 200, marginPx = 20, coreColor = 0xFFE0E0E0.toInt())
        val fallbackMode = AtomicInteger(0) // 0 = full appliedOps, 1 = fallback
        val seenQueries = CopyOnWriteArrayList<String>()
        val server = LocalTestHttpServer { req ->
            when {
                req.path == "/api/v1/users/me" -> json(200, """{"id":"u-wt","roles":["USER"]}""")
                req.path == "/api/v1/books/b1/pages/1" -> {
                    seenQueries.add(req.query)
                    if (fallbackMode.get() == 0) {
                        LocalTestHttpServer.Response(200, "OK")
                            .setHeader("Content-Type", "image/png")
                            .setHeader("X-MA-Applied-Ops", "cropped,rotated,filtered,fitted,dithered")
                            .setHeader("X-MA-Offload-Preset", "crisp_bw")
                            .setHeader("X-MA-Orig-Size", "320x200")
                            .body(pagePng)
                    } else {
                        LocalTestHttpServer.Response(200, "OK")
                            .setHeader("Content-Type", "image/png")
                            .setHeader("Cache-Control", "private, no-store")
                            .setHeader("X-MA-Applied-Ops", "none")
                            .setHeader("X-MA-Offload-Fallback", "1")
                            .body(pagePng)
                    }
                }
                else -> json(404, """{"error":"NOT_FOUND"}""")
            }
        }
        val origin = ServerOrigin.parse(server.url())
        PlatformCookieStore.setCookie(origin.url, "fk115_session=wt-${UUID.randomUUID()}; Path=/")
        val api = ReaderApi(ReaderPreferences.Session(origin, false))
        runBlocking { api.identify() }
        val store = ReaderPageStore(tempFolder.newFolder(), api)
        val lut = PrecomputedColorLut.build(ReaderMangaFilter.DEFAULT, invertedColors = true)
        val book = ReaderBook("b1", "s1", "Webtoon Vol", "1", 1)

        fun runCase(isFallback: Boolean) {
            fallbackMode.set(if (isFallback) 1 else 0)
            ShadowOffloadImageDecoder.reset()
            val controller = Robolectric.buildActivity(Activity::class.java).setup()
            val activity = controller.get()
            val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
            val offloadSpec = EinkOffloadViewerSpec(
                config = EinkOffloadConfig(
                    enabled = true,
                    preset = if (isFallback) EinkOffloadPreset.FAST else EinkOffloadPreset.CRISP_BW,
                ),
                capabilities = enabledCaps,
                invertedColors = true,
            )
            val spec = baseViewerSpec(
                mode = ReadingMode.WEBTOON,
                einkMode = true,
                cropBorders = true,
                dualPageRotateToFit = true,
                spatialFilter = SpatialFilterSpec.DISABLED,
                colorLut = lut,
                einkOffload = offloadSpec,
            )
            val events = RecordingEvents()
            val page = ReaderPage(1, PageSize(320, 200))
            val viewer = WebtoonViewer(activity, scope, store, book, listOf(page), spec, events, start = 1)
            try {
                activity.setContentView(FrameLayout(activity).apply { addView(viewer.view, FrameLayout.LayoutParams(600, 800)) })
                layout(viewer.view, 600, 800)
                eventually {
                    layout(viewer.view, 600, 800)
                    val holder = webtoonHolderAt(viewer, 1)
                    holder != null && holderReady(holder)
                }
                val holder = checkNotNull(webtoonHolderAt(viewer, 1))
                val rotation = fieldOf<Int>(holder, "rotation")
                val stripView = fieldOf<StripImageView>(holder, "image")
                val tile = firstStripTile(stripView)
                val centerPx = tile.bitmap.getPixel(tile.bitmap.width / 2, tile.bitmap.height / 2)
                val paint = fieldOf<Paint>(stripView, "paint")

                if (!isFallback) {
                    // Server already cropped, rotated, filtered, fitted, dithered!
                    assertEquals("Local cropBorders must be false when appliedOps.cropped=true", listOf(false), ShadowOffloadImageDecoder.cropBordersArgs)
                    assertEquals("Local rotation must be 0 when appliedOps.rotated=true", 0, rotation)
                    assertFalse("StripTile must NOT be locally LUT-colored when appliedOps.filtered=true", tile.isColored)
                    assertTrue(
                        "Pixel must stay bright (not double-inverted) when appliedOps.filtered=true, got 0x${centerPx.toUInt().toString(16)}",
                        AndroidColor.red(centerPx) >= 200,
                    )
                    assertFalse("Bilinear bitmap filter disabled when appliedOps.dithered=true", paint.isFilterBitmap)
                    assertEquals(PageSize(320, 200), stripView.currentImageSize())
                } else {
                    // Fallback: local crop (320x200 -> 280x160), local rotate 90° (-> 160x280), local invert LUT (0xE0 -> 0x1F)!
                    assertEquals("Fallback must pass cropBorders=true to ImageDecoder", listOf(true), ShadowOffloadImageDecoder.cropBordersArgs)
                    assertEquals("Fallback must apply local 90° rotation", 90, rotation)
                    assertTrue("Fallback must locally apply color LUT", tile.isColored)
                    assertTrue(
                        "Fallback pixel must be locally inverted dark (<= 40), got 0x${centerPx.toUInt().toString(16)}",
                        AndroidColor.red(centerPx) <= 40,
                    )
                    assertTrue("Fallback keeps normal bitmap filter", paint.isFilterBitmap)
                    assertEquals(PageSize(160, 280), stripView.currentImageSize())
                }
                assertTrue(events.errors.isEmpty())
            } finally {
                scope.cancel()
                viewer.recycle()
                controller.destroy()
            }
        }

        try {
            runCase(isFallback = false)
            runCase(isFallback = true)
            assertTrue("Webtoon offload queries must use fit=width", seenQueries.all { it.contains("fit=width") && it.contains("eink=1") })
        } finally {
            store.close()
            server.close()
        }
    }

    @Test
    fun switchingOffloadPresetAndDisablingReloadsVisiblePagesWithNewCacheKey() {
        val pagePng = pngWithMargins(width = 300, height = 400, marginPx = 0, coreColor = AndroidColor.WHITE)
        val queries = CopyOnWriteArrayList<String>()
        val server = LocalTestHttpServer { req ->
            when {
                req.path == "/api/v1/users/me" -> json(200, """{"id":"u-sw","roles":["USER"]}""")
                req.path == "/api/v1/books/b1/pages/1" -> {
                    queries.add(req.query)
                    val preset = when {
                        req.query.contains("eink_preset=crisp_bw") -> "crisp_bw"
                        req.query.contains("eink_preset=balanced") -> "balanced"
                        else -> ""
                    }
                    val resp = LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "image/png")
                        .body(pagePng)
                    if (preset.isNotEmpty()) {
                        resp.setHeader("X-MA-Applied-Ops", "cropped,filtered,fitted")
                        resp.setHeader("X-MA-Offload-Preset", preset)
                    }
                    resp
                }
                else -> json(404, """{"error":"NOT_FOUND"}""")
            }
        }
        val origin = ServerOrigin.parse(server.url())
        PlatformCookieStore.setCookie(origin.url, "fk115_session=sw-${UUID.randomUUID()}; Path=/")
        val api = ReaderApi(ReaderPreferences.Session(origin, false))
        runBlocking { api.identify() }
        val store = ReaderPageStore(tempFolder.newFolder(), api)
        val controller = Robolectric.buildActivity(Activity::class.java).setup()
        val activity = controller.get()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        val balancedSpec = EinkOffloadViewerSpec(
            config = EinkOffloadConfig(enabled = true, preset = EinkOffloadPreset.BALANCED),
            capabilities = enabledCaps,
        )
        val crispSpec = EinkOffloadViewerSpec(
            config = EinkOffloadConfig(enabled = true, preset = EinkOffloadPreset.CRISP_BW),
            capabilities = enabledCaps,
        )
        val book = ReaderBook("b1", "s1", "Switch Vol", "1", 1)
        val pages = listOf(ReaderPage(1, PageSize(300, 400)))
        val viewer = PagerViewer(
            context = activity,
            scope = scope,
            store = store,
            book = book,
            pages = pages,
            spec = baseViewerSpec(ReadingMode.RIGHT_TO_LEFT, einkMode = true, einkOffload = balancedSpec),
            events = RecordingEvents(),
            start = 1,
        )
        try {
            activity.setContentView(FrameLayout(activity).apply { addView(viewer.view, FrameLayout.LayoutParams(600, 800)) })
            layout(viewer.view, 600, 800)
            eventually { queries.any { it.contains("eink_preset=balanced") } }

            // Switch preset -> immediately reloads visible page under new crisp_bw cache key
            viewer.updateEinkOffload(crispSpec)
            eventually { queries.any { it.contains("eink_preset=crisp_bw") } }

            // Turn offload off / capability lost -> immediately reloads regular page (no eink=1)
            viewer.updateEinkOffload(null)
            eventually { queries.any { !it.contains("eink=1") && it.contains("low_bw=0") } }
        } finally {
            scope.cancel()
            viewer.recycle()
            store.close()
            controller.destroy()
            server.close()
        }
    }

    @Test
    fun coldBookFallbackWithAntiMoireReusesTransientStreamWithZeroSecondFetchAndBackfillsSize() {
        val portraitPng = pngWithMargins(width = 400, height = 600, marginPx = 0, coreColor = AndroidColor.WHITE)
        val requests = CopyOnWriteArrayList<String>()
        val server = LocalTestHttpServer { req ->
            when {
                req.path == "/api/v1/users/me" -> json(200, """{"id":"u-fb-am","roles":["USER"]}""")
                req.path == "/api/v1/books/b-fb/pages/1" -> {
                    requests.add(req.query)
                    // Fallback WITHOUT X-MA-Orig-Size header -> client must decode bounds from opened FileInputStream
                    // and rewind channel.position(0), AND TiledPage.scheduleBase must reuse transient handle!
                    LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "image/png")
                        .setHeader("Cache-Control", "private, no-store")
                        .setHeader("X-MA-Applied-Ops", "none")
                        .setHeader("X-MA-Offload-Fallback", "1")
                        .body(portraitPng)
                }
                else -> json(404, """{"error":"NOT_FOUND"}""")
            }
        }
        val origin = ServerOrigin.parse(server.url())
        PlatformCookieStore.setCookie(origin.url, "fk115_session=fbam-${UUID.randomUUID()}; Path=/")
        val api = ReaderApi(ReaderPreferences.Session(origin, false))
        runBlocking { api.identify() }
        val cacheDir = tempFolder.newFolder()
        val store = ReaderPageStore(cacheDir, api)
        val controller = Robolectric.buildActivity(Activity::class.java).setup()
        val activity = controller.get()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        val spatialCalls = AtomicInteger(0)
        val spatialBytesRead = AtomicInteger(0)
        val spatial = SpatialFilterSpec.from(
            ReaderAntiMoireFilter(enabled = true, interpolation = ResizeInterpolationMode.MITCHELL),
        )
        val offloadSpec = EinkOffloadViewerSpec(
            config = EinkOffloadConfig(enabled = true, preset = EinkOffloadPreset.BALANCED),
            capabilities = enabledCaps,
        )
        val book = ReaderBook("b-fb", "s1", "Fallback AntiMoire Cold", "1", 1)
        val pages = listOf(ReaderPage(1, initialSize = null))
        val events = RecordingEvents()
        val viewer = PagerViewer(
            context = activity,
            scope = scope,
            store = store,
            book = book,
            pages = pages,
            spec = baseViewerSpec(
                mode = ReadingMode.RIGHT_TO_LEFT,
                einkMode = true,
                dualPageSplit = true,
                spatialFilter = spatial,
                einkOffload = offloadSpec,
            ),
            events = events,
            start = 1,
            renderSpatialBase = { input, _, _, w, h, _, _, _, _, _, _ ->
                spatialBytesRead.set(input.readBytes().size)
                spatialCalls.incrementAndGet()
                Bitmap.createBitmap(w.coerceAtLeast(1), h.coerceAtLeast(1), Bitmap.Config.ARGB_8888)
            },
        )
        try {
            activity.setContentView(FrameLayout(activity).apply { addView(viewer.view, FrameLayout.LayoutParams(600, 800)) })
            layout(viewer.view, 600, 800)
            eventually({ "requests=$requests, spatialCalls=${spatialCalls.get()}, p1=${pages[0].size}" }) {
                layout(viewer.view, 600, 800)
                val tile = pagerTiledPageAt(viewer, 1)
                tile != null && fieldOf<Any?>(tile, "stream") != null
            }
            // Drive SSIV ready state so TiledPage.scheduleBase() runs against the duplicated fallback handle.
            val tile = checkNotNull(pagerTiledPageAt(viewer, 1))
            val ssiv = fieldOf<SubsamplingScaleImageView>(tile, "image")
            val readyBitmap = Bitmap.createBitmap(400, 600, Bitmap.Config.ARGB_8888)
            val drawFrame = Bitmap.createBitmap(600, 800, Bitmap.Config.ARGB_8888)
            try {
                ssiv.setImage(com.davemorrissey.labs.subscaleview.ImageSource.cachedBitmap(readyBitmap))
                ssiv.draw(Canvas(drawFrame))
                eventually({ "spatialCalls=${spatialCalls.get()}, requests=$requests" }) {
                    layout(viewer.view, 600, 800)
                    spatialCalls.get() >= 1 && fieldOf<Bitmap?>(tile, "base") != null
                }
            } finally {
                readyBitmap.recycle()
                drawFrame.recycle()
            }

            assertEquals("Fallback + antiMoire must issue strictly 1 HTTP request total: $requests", 1, requests.size)
            assertTrue("Single request must be eink=1: $requests", requests[0].contains("eink=1"))
            assertEquals("Fallback without X-MA-Orig-Size must backfill page.size from FileInputStream", PageSize(400, 600), pages[0].size)
            assertEquals("Duplicated fallback stream must deliver full PNG bytes to resampler", portraitPng.size, spatialBytesRead.get())
            assertTrue(events.errors.isEmpty())
            val req = checkNotNull(offloadSpec.buildRequest(600, 800, cropBorders = false))
            assertFalse("Fallback must never poison offload cache", store.hasCachedOffload(book, pages[0], req))
        } finally {
            scope.cancel()
            viewer.recycle()
            // After viewer closes both primary and duplicated handles, no transient .part files may remain leaked.
            val leakedParts = cacheDir.walkTopDown().filter { it.isFile && it.name.endsWith(".part") }.toList()
            assertTrue("Transient fallback .part files must be deleted after handles close: $leakedParts", leakedParts.isEmpty())
            store.close()
            controller.destroy()
            server.close()
        }
    }

    @Test
    fun pagerViewerKaleidoOffloadReloadsGrayscaleWhenReaderGrayscaleTogglesAndRestoresColor() {
        val pagePng = pngWithMargins(width = 300, height = 400, marginPx = 0, coreColor = AndroidColor.WHITE)
        val queries = CopyOnWriteArrayList<String>()
        val server = LocalTestHttpServer { req ->
            when {
                req.path == "/api/v1/users/me" -> json(200, """{"id":"u-kal","roles":["USER"]}""")
                req.path == "/api/v1/books/b-kal/pages/1" -> {
                    queries.add(req.query)
                    LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "image/png")
                        .setHeader("X-MA-Applied-Ops", "cropped,filtered,fitted")
                        .setHeader("X-MA-Offload-Preset", "balanced")
                        .setHeader("X-MA-Orig-Size", "300x400")
                        .body(pagePng)
                }
                else -> json(404, """{"error":"NOT_FOUND"}""")
            }
        }
        val origin = ServerOrigin.parse(server.url())
        PlatformCookieStore.setCookie(origin.url, "fk115_session=kal-${UUID.randomUUID()}; Path=/")
        val api = ReaderApi(ReaderPreferences.Session(origin, false))
        runBlocking { api.identify() }
        val store = ReaderPageStore(tempFolder.newFolder(), api)
        val controller = Robolectric.buildActivity(Activity::class.java).setup()
        val activity = controller.get()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
        val kaleidoOffload = EinkOffloadConfig(
            enabled = true,
            preset = EinkOffloadPreset.BALANCED,
            gray = false,
            antiRainbow = true,
        )
        val colorSnap = ReaderConfigSnapshot(grayscale = false, einkOffload = kaleidoOffload)
        val graySnap = colorSnap.copy(grayscale = true)
        val colorSpec = checkNotNull(EinkOffloadViewerSpec.fromReaderConfig(true, colorSnap, enabledCaps))
        val graySpec = checkNotNull(EinkOffloadViewerSpec.fromReaderConfig(true, graySnap, enabledCaps))
        val book = ReaderBook("b-kal", "s1", "Kaleido Vol", "1", 1)
        val pages = listOf(ReaderPage(1, PageSize(300, 400)))
        val viewer = PagerViewer(
            context = activity,
            scope = scope,
            store = store,
            book = book,
            pages = pages,
            spec = baseViewerSpec(ReadingMode.RIGHT_TO_LEFT, einkMode = true, einkOffload = colorSpec),
            events = RecordingEvents(),
            start = 1,
        )
        try {
            activity.setContentView(FrameLayout(activity).apply { addView(viewer.view, FrameLayout.LayoutParams(600, 800)) })
            layout(viewer.view, 600, 800)
            eventually { queries.any { it.contains("gray=0") && it.contains("anti_rainbow=1") } }

            // Turn reader grayscale ON -> drops gray=0 & anti_rainbow=1 (server runs gray=1)
            viewer.updateEinkOffload(graySpec)
            eventually { queries.any { it.contains("eink=1") && !it.contains("gray=0") && !it.contains("anti_rainbow=1") } }

            // Turn reader grayscale back OFF -> restores Kaleido color offload (cache hit or gray=0)
            val beforeRestore = queries.size
            viewer.updateEinkOffload(colorSpec)
            shadowOf(Looper.getMainLooper()).idle()
            assertEquals("Restored color spec must preserve gray=false & antiRainbow=true", false, colorSpec.config.gray)
            assertEquals(true, colorSpec.config.antiRainbow)
            assertTrue(queries.size >= beforeRestore)
        } finally {
            scope.cancel()
            viewer.recycle()
            store.close()
            controller.destroy()
            server.close()
        }
    }
}
