package io.github.xjogger.fakekomga115.eink

import android.content.ComponentName
import android.content.Context
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.Canvas
import android.graphics.Color as AndroidColor
import android.graphics.Paint
import android.graphics.Rect
import android.os.Looper
import android.view.View
import android.view.ViewGroup
import androidx.activity.ComponentActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.height
import androidx.compose.ui.semantics.SemanticsNode
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onRoot
import androidx.core.graphics.ColorUtils
import androidx.recyclerview.widget.RecyclerView
import androidx.viewpager2.widget.ViewPager2
import io.github.xjogger.fakekomga115.NativeReaderActivity
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadCapabilities
import io.github.xjogger.fakekomga115.reader.model.ReaderConfigSnapshot
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.model.ScaleType
import io.github.xjogger.fakekomga115.reader.model.SpatialFilterSpec
import io.github.xjogger.fakekomga115.reader.model.ZoomStart
import io.github.xjogger.fakekomga115.reader.viewer.ChapterTransitionAppearance
import io.github.xjogger.fakekomga115.reader.viewer.ChapterTransitionInfo
import io.github.xjogger.fakekomga115.reader.viewer.DownsampleFilter
import io.github.xjogger.fakekomga115.reader.viewer.EinkOffloadViewerSpec
import io.github.xjogger.fakekomga115.reader.viewer.LongPressPageTarget
import io.github.xjogger.fakekomga115.reader.viewer.PagerViewer
import io.github.xjogger.fakekomga115.reader.viewer.PrecomputedColorLut
import io.github.xjogger.fakekomga115.reader.viewer.StripImageView
import io.github.xjogger.fakekomga115.reader.viewer.StripTile
import io.github.xjogger.fakekomga115.reader.viewer.ViewerEvents
import io.github.xjogger.fakekomga115.reader.viewer.ViewerSpec
import io.github.xjogger.fakekomga115.reader.viewer.WebtoonViewer
import io.github.xjogger.fakekomga115.shell.LocalTestHttpServer
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ServerHttp
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.rules.ExternalResource
import org.junit.rules.TemporaryFolder
import org.robolectric.RuntimeEnvironment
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
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicLong
import kotlin.jvm.internal.DefaultConstructorMarker
import kotlin.math.ceil
import kotlin.math.floor
import kotlin.math.max

abstract class EinkOffloadTestSupport {
    @get:Rule(order = 0)
    val registerTestActivity = object : ExternalResource() {
        override fun before() {
            val app = RuntimeEnvironment.getApplication()
            shadowOf(app.packageManager).addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
        }
    }

    @get:Rule(order = 1)
    val compose = createComposeRule()

    @get:Rule(order = 2)
    val tempFolder = TemporaryFolder()

    internal val app get() = RuntimeEnvironment.getApplication()

    internal val enabledCaps = EinkOffloadCapabilities(
        enabled = true,
        version = 1,
        presets = listOf("balanced", "crisp_bw", "fast", "custom"),
        resamplers = listOf("catmullrom", "mitchell", "lanczos3", "area"),
        dithers = listOf("none", "floyd16", "bayer16"),
        maxEdge = 3200,
        maxPixels = 40_000_000L,
    )

    @Before
    fun setUp() {
        ServerHttp.init(app)
        PlatformCookieStore.clearAll()
        EinkShelfPrefs.prefs(app).edit().clear().commit()
        app.getSharedPreferences("reader_progress_queue", Context.MODE_PRIVATE).edit().clear().commit()
        ShadowOffloadImageDecoder.reset()
        shadowOf(Looper.getMainLooper()).idle()
    }

    @After
    fun tearDown() {
        ShadowOffloadImageDecoder.reset()
        PlatformCookieStore.clearAll()
        EinkShelfPrefs.prefs(app).edit().clear().commit()
        shadowOf(Looper.getMainLooper()).idle()
    }

    // -------------------------------------------------------------------------
    // Helpers & Host ImageDecoder Shadow
    // -------------------------------------------------------------------------

    internal fun baseViewerSpec(
        mode: ReadingMode,
        einkMode: Boolean,
        cropBorders: Boolean = false,
        dualPageSplit: Boolean = false,
        dualPageRotateToFit: Boolean = false,
        spatialFilter: SpatialFilterSpec = SpatialFilterSpec.DISABLED,
        colorLut: PrecomputedColorLut? = null,
        einkOffload: EinkOffloadViewerSpec? = null,
    ) = ViewerSpec(
        effectiveMode = mode,
        scaleType = ScaleType.FIT_SCREEN,
        zoomStart = ZoomStart.AUTOMATIC,
        landscapeZoom = false,
        navigateToPan = false,
        cropBorders = cropBorders,
        dualPageSplit = dualPageSplit,
        dualPageInvert = false,
        dualPageRotateToFit = dualPageRotateToFit,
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
        einkMode = einkMode,
        spatialFilter = spatialFilter,
        colorLut = colorLut,
        einkOffload = einkOffload,
    )

    internal fun pagerTiledPageAt(viewer: PagerViewer, position: Int): ViewGroup? {
        val pager = (viewer.view as ViewGroup).getChildAt(0) as ViewPager2
        val recycler = pager.getChildAt(0) as RecyclerView
        val holderView = recycler.layoutManager?.findViewByPosition(position) as? ViewGroup ?: return null
        val row = holderView.getChildAt(0) as? ViewGroup ?: return null
        return if (row.childCount > 0) row.getChildAt(0) as? ViewGroup else null
    }

    internal fun webtoonHolderAt(viewer: WebtoonViewer, position: Int): RecyclerView.ViewHolder? {
        val list = (viewer.view as ViewGroup).getChildAt(0) as RecyclerView
        return list.findViewHolderForAdapterPosition(position)
    }

    internal fun holderReady(holder: RecyclerView.ViewHolder): Boolean {
        val method = holder.javaClass.getDeclaredMethod("getReady").apply { isAccessible = true }
        return method.invoke(holder) as Boolean
    }

    @Suppress("UNCHECKED_CAST")
    internal fun firstStripTile(stripView: StripImageView): StripTile {
        val map = fieldOf<Map<Int, Any>>(stripView, "bitmaps")
        val firstTileWrapper = checkNotNull(map.values.firstOrNull())
        return fieldOf(firstTileWrapper, "strip")
    }

    internal fun viewerSpecOf(activity: NativeReaderActivity): ViewerSpec? {
        val method = NativeReaderActivity::class.java.getDeclaredMethod("getViewerSpec").apply { isAccessible = true }
        return method.invoke(activity) as? ViewerSpec
    }

    internal fun configOf(activity: NativeReaderActivity): ReaderConfigSnapshot {
        val method = NativeReaderActivity::class.java.getDeclaredMethod("getConfig").apply { isAccessible = true }
        return checkNotNull(method.invoke(activity) as? ReaderConfigSnapshot)
    }

    @Suppress("UNCHECKED_CAST")
    internal fun pagesOf(activity: NativeReaderActivity): List<ReaderPage> {
        val method = NativeReaderActivity::class.java.getDeclaredMethod("getPages").apply { isAccessible = true }
        return checkNotNull(method.invoke(activity) as? List<ReaderPage>)
    }

    internal fun assertReadableOnBg(
        image: Bitmap,
        bounds: androidx.compose.ui.geometry.Rect,
        background: Int,
        label: String,
    ) {
        val left = floor(bounds.left).toInt().coerceIn(0, image.width - 1)
        val top = floor(bounds.top).toInt().coerceIn(0, image.height - 1)
        val right = ceil(bounds.right).toInt().coerceIn(left + 1, image.width)
        val bottom = ceil(bounds.bottom).toInt().coerceIn(top + 1, image.height)
        var readable = 0
        for (y in top until bottom) {
            for (x in left until right) {
                if (ColorUtils.calculateContrast(image.getPixel(x, y), background) >= 7.0) {
                    readable++
                }
            }
        }
        assertTrue("$label has only $readable high-contrast (>= 7:1) pixels on bg=0x${background.toUInt().toString(16)}", readable >= 4)
    }

    @Suppress("UNCHECKED_CAST")
    internal fun <T> fieldOf(target: Any, name: String): T {
        var cls: Class<*>? = target.javaClass
        while (cls != null) {
            try {
                val f = cls.getDeclaredField(name)
                f.isAccessible = true
                return f.get(target) as T
            } catch (_: NoSuchFieldException) {
                cls = cls.superclass
            }
        }
        throw NoSuchFieldException("$name on ${target.javaClass.name}")
    }

    internal fun layout(view: View, w: Int, h: Int) {
        view.measure(
            View.MeasureSpec.makeMeasureSpec(w, View.MeasureSpec.EXACTLY),
            View.MeasureSpec.makeMeasureSpec(h, View.MeasureSpec.EXACTLY),
        )
        view.layout(0, 0, w, h)
        shadowOf(Looper.getMainLooper()).idle()
    }

    internal fun eventually(detail: (() -> String)? = null, condition: () -> Boolean) {
        val deadline = System.nanoTime() + Duration.ofSeconds(6).toNanos()
        while (!condition() && System.nanoTime() < deadline) {
            shadowOf(Looper.getMainLooper()).idleFor(20, TimeUnit.MILLISECONDS)
            Thread.sleep(10)
        }
        assertTrue(detail?.invoke() ?: "Condition timed out", condition())
    }

    internal val LocalTestHttpServer.Request.query: String
        get() = target.substringAfter('?', "")

    internal fun json(status: Int, body: String) =
        LocalTestHttpServer.Response(status, if (status == 200) "OK" else "Error")
            .setHeader("Content-Type", "application/json; charset=utf-8")
            .body(body)

    internal fun pngWithMargins(width: Int, height: Int, marginPx: Int, coreColor: Int): ByteArray {
        val bitmap = Bitmap.createBitmap(width, height, Bitmap.Config.ARGB_8888)
        return try {
            bitmap.eraseColor(AndroidColor.WHITE)
            val canvas = Canvas(bitmap)
            val paint = Paint().apply { color = coreColor }
            canvas.drawRect(
                marginPx.toFloat(),
                marginPx.toFloat(),
                (width - marginPx).toFloat(),
                (height - marginPx).toFloat(),
                paint,
            )
            val out = ByteArrayOutputStream()
            check(bitmap.compress(Bitmap.CompressFormat.PNG, 100, out))
            out.toByteArray()
        } finally {
            bitmap.recycle()
        }
    }

    internal fun assertStrictMonochromeScreenshot(
        file: File,
        expectedW: Int,
        expectedH: Int,
        excludeSmallIconGlyphs: Boolean = false,
        extraExcludedRects: List<Rect> = emptyList(),
    ) {
        val opts = BitmapFactory.Options().apply { inPreferredConfig = Bitmap.Config.ARGB_8888 }
        val bitmap = requireNotNull(BitmapFactory.decodeFile(file.absolutePath, opts))
        try {
            assertEquals(expectedW, bitmap.width)
            assertEquals(expectedH, bitmap.height)
            // Collect text rects (and optionally central 26x26px vector icon glyph boxes) to exclude only AA edges.
            val excluded = ArrayList<Rect>(extraExcludedRects)
            fun walk(node: SemanticsNode) {
                val cfg = node.config
                val b = node.boundsInRoot
                if (SemanticsProperties.Text in cfg || SemanticsProperties.EditableText in cfg) {
                    val r = Rect(
                        (floor(b.left).toInt() - 2).coerceIn(0, bitmap.width),
                        (floor(b.top).toInt() - 2).coerceIn(0, bitmap.height),
                        (ceil(b.right).toInt() + 2).coerceIn(0, bitmap.width),
                        (ceil(b.bottom).toInt() + 2).coerceIn(0, bitmap.height),
                    )
                    if (!r.isEmpty) excluded.add(r)
                } else if (excludeSmallIconGlyphs &&
                    SemanticsProperties.ContentDescription in cfg &&
                    b.width <= 52f && b.height <= 52f
                ) {
                    val cx = ((b.left + b.right) * 0.5f).toInt()
                    val cy = ((b.top + b.bottom) * 0.5f).toInt()
                    val r = Rect(
                        (cx - 13).coerceIn(0, bitmap.width),
                        (cy - 13).coerceIn(0, bitmap.height),
                        (cx + 13).coerceIn(0, bitmap.width),
                        (cy + 13).coerceIn(0, bitmap.height),
                    )
                    if (!r.isEmpty) excluded.add(r)
                }
                for (child in node.children) walk(child)
            }
            walk(compose.onRoot(useUnmergedTree = true).fetchSemanticsNode())

            val row = IntArray(bitmap.width)
            var chromaViolations = 0
            var greyViolations = 0
            for (y in 0 until bitmap.height) {
                bitmap.getPixels(row, 0, bitmap.width, 0, y, bitmap.width, 1)
                for (x in 0 until bitmap.width) {
                    val px = row[x]
                    val a = (px ushr 24) and 0xFF
                    val r = (px ushr 16) and 0xFF
                    val g = (px ushr 8) and 0xFF
                    val b = px and 0xFF
                    if (a != 0xFF || r != g || g != b) {
                        chromaViolations++
                        continue
                    }
                    if (px != AndroidColor.BLACK && px != AndroidColor.WHITE) {
                        val insideText = excluded.any { x >= it.left && x < it.right && y >= it.top && y < it.bottom }
                        if (!insideText) greyViolations++
                    }
                }
            }
            assertEquals("${file.name}: colored/translucent pixels detected", 0, chromaViolations)
            assertEquals("${file.name}: non-binary grey chrome pixels (alpha/shadow/ripple) detected", 0, greyViolations)
        } finally {
            bitmap.recycle()
        }
    }

    internal fun screenshot(name: String) = File(screenshotDirectory, "$name.png")

    internal class RecordingEvents : ViewerEvents {
        override val transitionAppearance = ChapterTransitionAppearance(AndroidColor.WHITE, false)
        val errors = CopyOnWriteArrayList<Throwable>()
        @Volatile var viewedPage: Int = 0
        override fun viewed(page: Int, pageFinished: Boolean, half: PageHalf) { viewedPage = page }
        override fun tap(x: Float, y: Float) = Unit
        override fun longPress(target: LongPressPageTarget) = Unit
        override fun toggleControls() = Unit
        override fun pageError(error: Throwable) { errors.add(error) }
        override fun transition(forward: Boolean) = Unit
        override fun transitionInfo(forward: Boolean) = ChapterTransitionInfo("Vol 1", "Vol 2", forward)
        override fun pageBackgroundDetected(color: Int) = Unit
    }

    internal companion object {
        val screenshotDirectory = File(
            System.getProperty("mangaalpha.roborazzi.outputDir") ?: "build/outputs/roborazzi",
        ).apply { mkdirs() }
    }
}

@Implements(ImageDecoder::class)
class ShadowOffloadImageDecoder {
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
        val cropBordersArgs = CopyOnWriteArrayList<Boolean>()

        fun reset() {
            cropBordersArgs.clear()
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
            cropBordersArgs.add(cropBorders)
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
            var minX = bitmap.width
            var minY = bitmap.height
            var maxX = -1
            var maxY = -1
            for (y in 0 until bitmap.height) {
                for (x in 0 until bitmap.width) {
                    val px = bitmap.getPixel(x, y)
                    if (AndroidColor.red(px) < 250 || AndroidColor.green(px) < 250 || AndroidColor.blue(px) < 250) {
                        if (x < minX) minX = x
                        if (y < minY) minY = y
                        if (x > maxX) maxX = x
                        if (y > maxY) maxY = y
                    }
                }
            }
            return if (maxX < minX || maxY < minY) {
                Rect(0, 0, bitmap.width, bitmap.height)
            } else {
                Rect(minX, minY, maxX + 1, maxY + 1)
            }
        }
    }
}
