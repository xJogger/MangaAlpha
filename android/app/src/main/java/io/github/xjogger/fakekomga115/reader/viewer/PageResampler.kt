package io.github.xjogger.fakekomga115.reader.viewer

import android.app.ActivityManager
import android.content.Context
import android.graphics.Bitmap
import android.graphics.Matrix
import io.github.xjogger.fakekomga115.reader.model.ResizeInterpolationMode
import io.github.xjogger.fakekomga115.reader.model.SpatialFilterSpec
import io.github.xjogger.fakekomga115.reader.model.resolveScaleAdaptiveSpatial
import kotlinx.coroutines.CancellationException
import java.nio.ByteBuffer
import java.nio.ByteOrder
import java.util.concurrent.Semaphore
import kotlin.math.PI
import kotlin.math.abs
import kotlin.math.ceil
import kotlin.math.exp
import kotlin.math.floor
import kotlin.math.max
import kotlin.math.min
import kotlin.math.roundToInt
import kotlin.math.sin
import kotlin.math.sqrt

internal enum class DownsampleFilter(val label: String, val nativeCode: Int) {
    OFF("关闭（系统原生）", -1),
    MITCHELL("Mitchell", 0),
    AREA("区域平均", 1),
    CATMULL_ROM("Catmull-Rom", 2),
    LANCZOS3("Lanczos3", 3),
}

internal object PageResampler {
    // Leave room for two concurrent decodes, rotation, SSIV tiles and the display bitmap. INVARIANT(§6.10)
    const val MAX_SOURCE_PIXELS = 6L * 1024 * 1024
    private const val MAX_TARGET_PIXELS = 4L * 1024 * 1024
    const val MAX_TARGET_PIXELS_MODERN = 6_000_000L
    const val MAX_TARGET_PIXELS_LOW_RAM = 4_000_000L
    const val MAX_TARGET_PIXELS_EINK = 2_500_000L
    const val MAX_TARGET_EDGE = 8192
    private const val MAX_SOURCE_EDGE = 32_768

    private const val FILTER_OK = 0
    private const val FILTER_ERR_CANCELLED = -3
    private const val CANCEL_ROW_MASK = 15

    private val standardSemaphore = Semaphore(2, true)
    private val einkSemaphore = Semaphore(1, true)

    internal val isNativeAvailable: Boolean by lazy {
        try {
            System.loadLibrary("mangaresample")
            true
        } catch (_: UnsatisfiedLinkError) {
            false
        } catch (_: SecurityException) {
            false
        }
    }

    fun recommendedMaxTargetPixels(einkMode: Boolean, lowRam: Boolean = false): Long = when {
        einkMode -> MAX_TARGET_PIXELS_EINK
        lowRam -> MAX_TARGET_PIXELS_LOW_RAM
        else -> MAX_TARGET_PIXELS_MODERN
    }

    fun isLowRamDevice(context: Context): Boolean = runCatching {
        val am = context.getSystemService(Context.ACTIVITY_SERVICE) as? ActivityManager
        am?.isLowRamDevice == true
    }.getOrDefault(false)

    /**
     * Clamps requested target dimensions to [MAX_TARGET_EDGE] and [maxTargetPixels] while
     * preserving exact aspect ratio, preventing high-resolution tablets from abandoning
     * anti-moire downsampling when screen dimensions exceed the legacy 4M pixel cap.
     */
    fun clampTargetSize(
        width: Int,
        height: Int,
        maxTargetPixels: Long = MAX_TARGET_PIXELS_MODERN,
    ): Pair<Int, Int> {
        require(width > 0 && height > 0) { "Target dimensions must be positive: ${width}x$height" }
        require(maxTargetPixels > 0L) { "maxTargetPixels must be positive: $maxTargetPixels" }

        var w = width
        var h = height
        if (w > MAX_TARGET_EDGE || h > MAX_TARGET_EDGE) {
            val edgeScale = min(MAX_TARGET_EDGE.toDouble() / w, MAX_TARGET_EDGE.toDouble() / h)
            w = (w * edgeScale).roundToInt().coerceIn(1, MAX_TARGET_EDGE)
            h = (h * edgeScale).roundToInt().coerceIn(1, MAX_TARGET_EDGE)
        }
        if (w.toLong() * h.toLong() > maxTargetPixels) {
            val areaScale = sqrt(maxTargetPixels.toDouble() / (w.toDouble() * h.toDouble()))
            w = floor(w * areaScale).toInt().coerceIn(1, MAX_TARGET_EDGE)
            h = floor(h * areaScale).toInt().coerceIn(1, MAX_TARGET_EDGE)
            while (w.toLong() * h.toLong() > maxTargetPixels && (w > 1 || h > 1)) {
                if (w >= h && w > 1) w-- else if (h > 1) h-- else break
            }
        }
        return w to h
    }

    fun createCancelBuffer(initialEpoch: Int = 0): ByteBuffer =
        ByteBuffer.allocateDirect(4).order(ByteOrder.nativeOrder()).apply {
            putInt(0, initialEpoch)
        }

    fun cancelEpoch(cancelBuf: ByteBuffer, nextEpoch: Int) {
        if (cancelBuf.isDirect && cancelBuf.capacity() >= 4) {
            cancelBuf.order(ByteOrder.nativeOrder())
            cancelBuf.putInt(0, nextEpoch)
        }
    }

    fun isCancelled(cancelBuf: ByteBuffer?, jobEpoch: Int): Boolean {
        if (cancelBuf == null || !cancelBuf.isDirect || cancelBuf.capacity() < 4) return false
        return cancelBuf.order(ByteOrder.nativeOrder()).getInt(0) != jobEpoch
    }

    fun computeDescreenHaloRows(descreen: Int): Int {
        val clamped = descreen.coerceIn(0, 100)
        if (clamped <= 0) return 0
        val sigma = max(0.3, 0.3 + (clamped / 100.0) * 2.4)
        return ceil(3.0 * sigma).toInt().coerceAtLeast(1)
    }

    fun computeUsmHaloRows(spatialSpec: SpatialFilterSpec): Int {
        if (!spatialSpec.enabled || !spatialSpec.sharpenEnabled || spatialSpec.sharpenAmount <= 0) return 0
        val radius = spatialSpec.sharpenRadius.coerceIn(0.3f, 3.0f).toDouble()
        return ceil(3.0 * radius).toInt().coerceAtLeast(1)
    }

    /**
     * Computes source-space vertical halo rows required for seamless webtoon strip filtering
     * across Pass 1 (descreen), Pass 2 (resampling kernel support), and Pass 3 (target-space USM).
     */
    fun computeSourceHaloRows(spatialSpec: SpatialFilterSpec, step: Double, sample: Int): Double {
        if (!spatialSpec.enabled) return 0.0
        val descreenHalo = computeDescreenHaloRows(spatialSpec.descreen) * sample.toDouble()
        val kernelSupport = when (spatialSpec.interpolation) {
            ResizeInterpolationMode.BILINEAR, ResizeInterpolationMode.AREA -> 1.0
            ResizeInterpolationMode.MITCHELL, ResizeInterpolationMode.BICUBIC -> 2.0
            ResizeInterpolationMode.LANCZOS3, ResizeInterpolationMode.SPLINE36 -> 3.0
        }
        val resampleHalo = kernelSupport * max(step, sample.toDouble())
        val usmHalo = computeUsmHaloRows(spatialSpec) * max(step, 1.0)
        return descreenHalo + resampleHalo + usmHalo + sample.toDouble() * 2.0
    }

    fun supportsTarget(width: Int, height: Int): Boolean =
        width in 1..MAX_TARGET_EDGE && height in 1..MAX_TARGET_EDGE &&
            width.toLong() * height <= MAX_TARGET_PIXELS

    fun decodeSample(width: Int, height: Int): Int {
        require(width > 0 && height > 0)
        var sample = 1
        while (!supportsSource(
                (width.toLong() + sample - 1) / sample,
                (height.toLong() + sample - 1) / sample,
            )
        ) sample *= 2
        return sample
    }

    private fun supportsSource(width: Long, height: Long): Boolean =
        width <= MAX_SOURCE_EDGE && height <= MAX_SOURCE_EDGE && width * height <= MAX_SOURCE_PIXELS

    /** The output covers [top, bottom] in source pixel edges, including any fractional offsets. */
    fun resize(
        source: Bitmap, width: Int, height: Int, filter: DownsampleFilter,
        top: Double = 0.0, bottom: Double = source.height.toDouble(),
    ): Bitmap {
        require(filter != DownsampleFilter.OFF)
        require(supportsTarget(width, height))
        require(supportsSource(source.width.toLong(), source.height.toLong()))
        require(top >= 0.0 && bottom > top && bottom <= source.height)
        if (width == source.width && height == source.height && top == 0.0 && bottom == source.height.toDouble()) {
            return source
        }
        val result = Bitmap.createBitmap(width, height, Bitmap.Config.ARGB_8888)
        try {
            val resized = isNativeAvailable && source.config == Bitmap.Config.ARGB_8888 &&
                (!source.hasAlpha() || source.isPremultiplied) &&
                resizeNative(source, result, filter.nativeCode, top, bottom)
            if (!resized) resizeKotlin(source, result, filter, top, bottom)
            result.setHasAlpha(source.hasAlpha())
            return result
        } catch (error: Throwable) {
            result.recycle()
            throw error
        }
    }

    /** Takes ownership of the decoded bitmap and returns a bitmap owned by the caller. */
    fun resizeDecoded(
        decoded: Bitmap, width: Int, height: Int, filter: DownsampleFilter, rotation: Int = 0,
        top: Double = 0.0, bottom: Double? = null,
    ): Bitmap {
        var source = decoded
        var result: Bitmap? = null
        try {
            if (rotation != 0) {
                val matrix = Matrix().apply { setRotate(rotation.toFloat()) }
                source = Bitmap.createBitmap(decoded, 0, 0, decoded.width, decoded.height, matrix, false)
            }
            return resize(source, width, height, filter, top, bottom ?: source.height.toDouble()).also { result = it }
        } finally {
            if (source !== decoded) decoded.recycle()
            if (source !== result) source.recycle()
        }
    }

    fun resizeStrip(
        decoded: Bitmap, layoutWidth: Int, layoutHeight: Int, filter: DownsampleFilter,
        rotation: Int, top: Double, bottom: Double,
    ): Bitmap {
        val width = layoutWidth.coerceAtMost(MAX_TARGET_EDGE)
        val height = (layoutHeight.toDouble() * width / layoutWidth).roundToInt().coerceAtLeast(1)
        return resizeDecoded(decoded, width, height, filter, rotation, top, bottom)
    }

    /**
     * Full 3-pass spatial anti-moire pipeline (`Descreen -> 6-kernel Resample -> BT.709 USM`)
     * with target clamping, global concurrency throttling, cooperative `DirectByteBuffer` epoch
     * cancellation, and seamless webtoon subrect halo support.
     *
     * Takes ownership of [decoded] and returns a newly owned bitmap (or [decoded] on identity).
     * Always recycles [decoded] on cancellation or failure.
     */
    fun renderSpatialDecoded(
        decoded: Bitmap,
        targetW: Int,
        targetH: Int,
        spatialSpec: SpatialFilterSpec,
        rotation: Int = 0,
        top: Double = 0.0,
        bottom: Double? = null,
        cancelBuf: ByteBuffer? = null,
        jobEpoch: Int = 0,
        maxTargetPixels: Long = MAX_TARGET_PIXELS_MODERN,
        einkMode: Boolean = false,
        overrideScaleRatio: Double = 0.0,
    ): Bitmap {
        var source = decoded
        var result: Bitmap? = null
        var acquired = false
        val semaphore = if (einkMode || maxTargetPixels <= MAX_TARGET_PIXELS_EINK) einkSemaphore else standardSemaphore
        try {
            if (isCancelled(cancelBuf, jobEpoch)) {
                throw CancellationException("Spatial filter cancelled before acquire")
            }
            try {
                semaphore.acquire()
                acquired = true
            } catch (_: InterruptedException) {
                Thread.currentThread().interrupt()
                throw CancellationException("Spatial filter interrupted")
            }
            if (isCancelled(cancelBuf, jobEpoch)) {
                throw CancellationException("Spatial filter cancelled")
            }
            if (rotation != 0) {
                val matrix = Matrix().apply { setRotate(rotation.toFloat()) }
                source = Bitmap.createBitmap(decoded, 0, 0, decoded.width, decoded.height, matrix, false)
            }
            val subTop = top.coerceAtLeast(0.0)
            val subBottom = (bottom ?: source.height.toDouble()).coerceAtMost(source.height.toDouble())
            require(subBottom > subTop) { "Invalid subrect [$subTop, $subBottom] for height=${source.height}" }

            val sanitized = SpatialFilterSpec.from(spatialSpec.toAntiMoireFilter())
            val (clampedW, clampedH) = clampTargetSize(targetW, targetH, maxTargetPixels)
            val effW: Int
            val effH: Int
            if (sanitized.enabled && sanitized.dotKeep) {
                val subH = floor((subBottom - subTop) + 0.5).toInt().coerceAtLeast(1)
                effW = min(clampedW, source.width).coerceAtLeast(1)
                effH = min(clampedH, subH).coerceAtLeast(1)
            } else {
                effW = clampedW
                effH = clampedH
            }

            val adaptive = if (sanitized.enabled) {
                resolveScaleAdaptiveSpatial(
                    srcW = source.width,
                    subH = subBottom - subTop,
                    dstW = effW,
                    dstH = effH,
                    spatialSpec = sanitized,
                    overrideScaleRatio = overrideScaleRatio,
                )
            } else {
                null
            }
            val noOpSpatial = adaptive == null || (!adaptive.hasDescreen && !adaptive.hasUsm)
            if (noOpSpatial && effW == source.width && effH == source.height &&
                subTop == 0.0 && subBottom == source.height.toDouble()
            ) {
                result = source
                return source
            }

            val effectiveSpec = if (sanitized.enabled) {
                sanitized
            } else {
                SpatialFilterSpec(
                    enabled = true,
                    interpolation = ResizeInterpolationMode.BILINEAR,
                    descreen = 0,
                    dotKeep = false,
                    sharpenEnabled = false,
                )
            }

            result = executeSpatialFilter(
                source = source,
                dstW = effW,
                dstH = effH,
                spatialSpec = effectiveSpec,
                subTop = subTop,
                subBottom = subBottom,
                cancelBuf = cancelBuf,
                jobEpoch = jobEpoch,
                overrideScaleRatio = overrideScaleRatio,
            )
            return result
        } finally {
            if (acquired) semaphore.release()
            if (source !== decoded && !decoded.isRecycled) decoded.recycle()
            if (source !== result && !source.isRecycled) source.recycle()
        }
    }

    /**
     * High-quality local crop resize helper for Wave 3 bubble magnifier.
     * Does NOT recycle [source]; always returns a newly allocated `ARGB_8888` bitmap owned by the caller.
     */
    fun resizeCrop(
        source: Bitmap,
        targetW: Int,
        targetH: Int,
        spatialSpec: SpatialFilterSpec = SpatialFilterSpec.DISABLED,
    ): Bitmap {
        require(!source.isRecycled && source.width > 0 && source.height > 0) { "Invalid crop source bitmap" }
        val (clampedW, clampedH) = clampTargetSize(targetW, targetH, MAX_TARGET_PIXELS_MODERN)
        val effectiveSpec = if (spatialSpec.enabled) {
            SpatialFilterSpec.from(spatialSpec.toAntiMoireFilter())
        } else {
            SpatialFilterSpec(
                enabled = true,
                interpolation = ResizeInterpolationMode.LANCZOS3,
                descreen = 0,
                dotKeep = false,
                sharpenEnabled = false,
            )
        }
        return executeSpatialFilter(
            source = source,
            dstW = clampedW,
            dstH = clampedH,
            spatialSpec = effectiveSpec,
            subTop = 0.0,
            subBottom = source.height.toDouble(),
            cancelBuf = null,
            jobEpoch = 0,
        )
    }

    private fun executeSpatialFilter(
        source: Bitmap,
        dstW: Int,
        dstH: Int,
        spatialSpec: SpatialFilterSpec,
        subTop: Double,
        subBottom: Double,
        cancelBuf: ByteBuffer?,
        jobEpoch: Int,
        overrideScaleRatio: Double = 0.0,
    ): Bitmap {
        val output = Bitmap.createBitmap(dstW, dstH, Bitmap.Config.ARGB_8888)
        try {
            val padTop = if (subTop > 0.0) computeUsmHaloRows(spatialSpec) else 0
            val padBottom = if (subBottom < source.height.toDouble()) computeUsmHaloRows(spatialSpec) else 0
            val nativeStatus = if (isNativeAvailable &&
                source.config == Bitmap.Config.ARGB_8888 &&
                (!source.hasAlpha() || source.isPremultiplied)
            ) {
                runSpatialFilterNative(
                    input = source,
                    output = output,
                    interpolation = spatialSpec.interpolation.nativeCode,
                    descreen = spatialSpec.descreen.toFloat(),
                    dotKeep = spatialSpec.dotKeep,
                    sharpenEnabled = spatialSpec.sharpenEnabled,
                    sharpenAmount = spatialSpec.sharpenAmount.toFloat(),
                    sharpenRadius = spatialSpec.sharpenRadius,
                    sharpenThreshold = spatialSpec.sharpenThreshold.toFloat(),
                    scaleAdaptive = spatialSpec.scaleAdaptive,
                    overrideScaleRatio = overrideScaleRatio,
                    top = subTop,
                    bottom = subBottom,
                    padTop = padTop,
                    padBottom = padBottom,
                    cancelBuf = cancelBuf,
                    jobEpoch = jobEpoch,
                )
            } else {
                Int.MIN_VALUE
            }

            when (nativeStatus) {
                FILTER_OK -> {
                    output.setHasAlpha(source.hasAlpha())
                    return output
                }
                FILTER_ERR_CANCELLED -> throw CancellationException("Spatial filter cancelled")
                else -> {
                    runSpatialFilterKotlin(
                        source = source,
                        target = output,
                        spatialSpec = spatialSpec,
                        top = subTop,
                        bottom = subBottom,
                        cancelBuf = cancelBuf,
                        jobEpoch = jobEpoch,
                        overrideScaleRatio = overrideScaleRatio,
                    )
                    output.setHasAlpha(source.hasAlpha())
                    return output
                }
            }
        } catch (error: Throwable) {
            output.recycle()
            throw error
        }
    }

    private external fun resizeNative(
        source: Bitmap, target: Bitmap, filter: Int, top: Double, bottom: Double,
    ): Boolean

    private external fun runSpatialFilterNative(
        input: Bitmap,
        output: Bitmap,
        interpolation: Int,
        descreen: Float,
        dotKeep: Boolean,
        sharpenEnabled: Boolean,
        sharpenAmount: Float,
        sharpenRadius: Float,
        sharpenThreshold: Float,
        scaleAdaptive: Boolean,
        overrideScaleRatio: Double,
        top: Double,
        bottom: Double,
        padTop: Int,
        padBottom: Int,
        cancelBuf: ByteBuffer?,
        jobEpoch: Int,
    ): Int

    private fun runSpatialFilterKotlin(
        source: Bitmap,
        target: Bitmap,
        spatialSpec: SpatialFilterSpec,
        top: Double,
        bottom: Double,
        cancelBuf: ByteBuffer?,
        jobEpoch: Int,
        overrideScaleRatio: Double = 0.0,
    ) {
        val srcW = source.width
        val srcH = source.height
        val dstW = target.width
        val dstH = target.height
        val adaptive = resolveScaleAdaptiveSpatial(
            srcW = srcW,
            subH = bottom - top,
            dstW = dstW,
            dstH = dstH,
            spatialSpec = spatialSpec,
            overrideScaleRatio = overrideScaleRatio,
        )

        // Unpack source to premultiplied RGBA float [0..255].
        val rawPixels = IntArray(srcW * srcH)
        source.getPixels(rawPixels, 0, srcW, 0, 0, srcW, srcH)
        var srcPm = FloatArray(srcW * srcH * 4)
        for (i in rawPixels.indices) {
            val px = rawPixels[i]
            val a = px ushr 24
            val o = i * 4
            if (a == 0) {
                srcPm[o] = 0f
                srcPm[o + 1] = 0f
                srcPm[o + 2] = 0f
                srcPm[o + 3] = 0f
            } else {
                val af = a / 255f
                srcPm[o] = ((px ushr 16) and 0xFF) * af
                srcPm[o + 1] = ((px ushr 8) and 0xFF) * af
                srcPm[o + 2] = (px and 0xFF) * af
                srcPm[o + 3] = a.toFloat()
            }
        }

        // Pass 1: Separable premultiplied Gaussian descreen.
        if (adaptive.hasDescreen) {
            val sigma = max(0.3, adaptive.effSigma)
            val radius = ceil(sigma * 2.5).toInt().coerceIn(1, 10)
            val kernel = gaussianKernel(sigma, radius)
            val horiz = FloatArray(srcW * srcH * 4)
            for (y in 0 until srcH) {
                if ((y and CANCEL_ROW_MASK) == 0 && isCancelled(cancelBuf, jobEpoch)) {
                    throw CancellationException("Spatial filter cancelled during descreen")
                }
                val rowOff = y * srcW * 4
                for (x in 0 until srcW) {
                    var r = 0f; var g = 0f; var b = 0f; var a = 0f
                    for (k in -radius..radius) {
                        val sx = (x + k).coerceIn(0, srcW - 1)
                        val o = rowOff + sx * 4
                        val w = kernel[k + radius]
                        r += srcPm[o] * w
                        g += srcPm[o + 1] * w
                        b += srcPm[o + 2] * w
                        a += srcPm[o + 3] * w
                    }
                    val d = rowOff + x * 4
                    horiz[d] = r; horiz[d + 1] = g; horiz[d + 2] = b; horiz[d + 3] = a
                }
            }
            val blurred = FloatArray(srcW * srcH * 4)
            for (y in 0 until srcH) {
                if ((y and CANCEL_ROW_MASK) == 0 && isCancelled(cancelBuf, jobEpoch)) {
                    throw CancellationException("Spatial filter cancelled during descreen")
                }
                val dstRow = y * srcW * 4
                for (x in 0 until srcW) {
                    var r = 0f; var g = 0f; var b = 0f; var a = 0f
                    for (k in -radius..radius) {
                        val sy = (y + k).coerceIn(0, srcH - 1)
                        val o = (sy * srcW + x) * 4
                        val w = kernel[k + radius]
                        r += horiz[o] * w
                        g += horiz[o + 1] * w
                        b += horiz[o + 2] * w
                        a += horiz[o + 3] * w
                    }
                    val d = dstRow + x * 4
                    val aByte = a.roundToInt().coerceIn(0, 255)
                    if (aByte == 0) {
                        blurred[d] = 0f; blurred[d + 1] = 0f; blurred[d + 2] = 0f; blurred[d + 3] = 0f
                    } else {
                        blurred[d] = r.coerceIn(0f, a).roundToInt().coerceAtMost(aByte).toFloat()
                        blurred[d + 1] = g.coerceIn(0f, a).roundToInt().coerceAtMost(aByte).toFloat()
                        blurred[d + 2] = b.coerceIn(0f, a).roundToInt().coerceAtMost(aByte).toFloat()
                        blurred[d + 3] = aByte.toFloat()
                    }
                }
            }
            srcPm = blurred
        }

        // Pass 2: Separable 6-kernel resampling with optional USM vertical halo rows.
        val hasUsm = adaptive.hasUsm
        val uSigma = max(0.5, spatialSpec.sharpenRadius.coerceIn(0.3f, 3.0f).toDouble())
        val uRadius = if (hasUsm) ceil(uSigma * 2.0).toInt().coerceIn(1, 6) else 0
        val scaleX = srcW.toDouble() / dstW.toDouble()
        val scaleY = (bottom - top) / dstH.toDouble()
        val availTopHalo = if (hasUsm && top > 0.0) min(uRadius, floor(top / scaleY + 1e-9).toInt()) else 0
        val availBotHalo = if (hasUsm && bottom < srcH.toDouble()) {
            min(uRadius, floor((srcH.toDouble() - bottom) / scaleY + 1e-9).toInt())
        } else 0
        val totalOutH = dstH + availTopHalo + availBotHalo

        val pointX = (srcW == dstW) || (spatialSpec.dotKeep && scaleX < 1.0)
        val pointY = (abs(top - floor(top)) < 1e-9 && abs((bottom - top) - dstH) < 1e-9) ||
            (spatialSpec.dotKeep && scaleY < 1.0)
        val horizTaps = if (pointX) null else sampleWeightsMode(srcW, dstW, spatialSpec.interpolation, 0.0, srcW.toDouble())

        val resampledPm = FloatArray(dstW * totalOutH * 4)
        val tmpH = FloatArray(srcH * dstW * 4)
        for (sy in 0 until srcH) {
            if ((sy and CANCEL_ROW_MASK) == 0 && isCancelled(cancelBuf, jobEpoch)) {
                throw CancellationException("Spatial filter cancelled during horizontal resample")
            }
            val sOff = sy * srcW * 4
            val dOff = sy * dstW * 4
            if (srcW == dstW) {
                System.arraycopy(srcPm, sOff, tmpH, dOff, dstW * 4)
            } else if (pointX) {
                for (ox in 0 until dstW) {
                    val sx = floor((ox + 0.5) * scaleX).toInt().coerceIn(0, srcW - 1)
                    val sp = sOff + sx * 4
                    val dp = dOff + ox * 4
                    tmpH[dp] = srcPm[sp]; tmpH[dp + 1] = srcPm[sp + 1]
                    tmpH[dp + 2] = srcPm[sp + 2]; tmpH[dp + 3] = srcPm[sp + 3]
                }
            } else {
                val taps = checkNotNull(horizTaps)
                for (ox in 0 until dstW) {
                    val t = taps[ox]
                    var r = 0f; var g = 0f; var b = 0f; var a = 0f
                    for (k in t.weights.indices) {
                        val sx = (t.start + k).coerceIn(0, srcW - 1)
                        val sp = sOff + sx * 4
                        val w = t.weights[k]
                        r += srcPm[sp] * w; g += srcPm[sp + 1] * w
                        b += srcPm[sp + 2] * w; a += srcPm[sp + 3] * w
                    }
                    val dp = dOff + ox * 4
                    tmpH[dp] = r; tmpH[dp + 1] = g; tmpH[dp + 2] = b; tmpH[dp + 3] = a
                }
            }
        }

        val extTop = top - availTopHalo * scaleY
        val extBottom = bottom + availBotHalo * scaleY
        val vertTaps = if (pointY) null else sampleWeightsMode(srcH, totalOutH, spatialSpec.interpolation, extTop, extBottom)
        for (rowIdx in 0 until totalOutH) {
            if ((rowIdx and CANCEL_ROW_MASK) == 0 && isCancelled(cancelBuf, jobEpoch)) {
                throw CancellationException("Spatial filter cancelled during vertical resample")
            }
            val oy = rowIdx - availTopHalo
            val dOff = rowIdx * dstW * 4
            if (pointY) {
                val sy = (if (abs(top - floor(top)) < 1e-9 && abs((bottom - top) - dstH) < 1e-9) {
                    floor(top + 0.5).toInt() + oy
                } else {
                    floor(top + (oy + 0.5) * scaleY).toInt()
                }).coerceIn(0, srcH - 1)
                val sOff = sy * dstW * 4
                for (ox in 0 until dstW) {
                    quantizePremulPixel(
                        tmpH[sOff + ox * 4],
                        tmpH[sOff + ox * 4 + 1],
                        tmpH[sOff + ox * 4 + 2],
                        tmpH[sOff + ox * 4 + 3],
                        resampledPm,
                        dOff + ox * 4,
                    )
                }
            } else {
                val t = checkNotNull(vertTaps)[rowIdx]
                for (ox in 0 until dstW) {
                    var r = 0f; var g = 0f; var b = 0f; var a = 0f
                    for (k in t.weights.indices) {
                        val sy = (t.start + k).coerceIn(0, srcH - 1)
                        val sp = (sy * dstW + ox) * 4
                        val w = t.weights[k]
                        r += tmpH[sp] * w; g += tmpH[sp + 1] * w
                        b += tmpH[sp + 2] * w; a += tmpH[sp + 3] * w
                    }
                    quantizePremulPixel(r, g, b, a, resampledPm, dOff + ox * 4)
                }
            }
        }

        // Pass 3: Target-space separable 1D BT.709 USM sharpening.
        val outRow = IntArray(dstW)
        if (!hasUsm) {
            for (oy in 0 until dstH) {
                val rowOff = (oy + availTopHalo) * dstW * 4
                for (ox in 0 until dstW) {
                    outRow[ox] = packPremulFloatToStraightArgb(resampledPm, rowOff + ox * 4)
                }
                target.setPixels(outRow, 0, dstW, 0, oy, dstW, 1)
            }
            return
        }

        val uKernel = gaussianKernel(uSigma, uRadius)
        val lumaH = FloatArray(totalOutH * dstW)
        for (ry in 0 until totalOutH) {
            if ((ry and CANCEL_ROW_MASK) == 0 && isCancelled(cancelBuf, jobEpoch)) {
                throw CancellationException("Spatial filter cancelled during USM")
            }
            val rowOff = ry * dstW * 4
            val lumaRow = FloatArray(dstW) { ox ->
                val o = rowOff + ox * 4
                0.2126f * resampledPm[o] + 0.7152f * resampledPm[o + 1] + 0.0722f * resampledPm[o + 2]
            }
            val lDst = ry * dstW
            for (ox in 0 until dstW) {
                var sum = 0f
                for (k in -uRadius..uRadius) {
                    val sx = (ox + k).coerceIn(0, dstW - 1)
                    sum += lumaRow[sx] * uKernel[k + uRadius]
                }
                lumaH[lDst + ox] = sum
            }
        }

        val gain = adaptive.effUsmAmount / 100f
        val threshold = spatialSpec.sharpenThreshold.toFloat()
        for (oy in 0 until dstH) {
            if ((oy and CANCEL_ROW_MASK) == 0 && isCancelled(cancelBuf, jobEpoch)) {
                throw CancellationException("Spatial filter cancelled during USM")
            }
            val centerRy = oy + availTopHalo
            val rowOff = centerRy * dstW * 4
            for (ox in 0 until dstW) {
                val o = rowOff + ox * 4
                val aF = resampledPm[o + 3]
                val aByte = aF.roundToInt().coerceIn(0, 255)
                if (aByte == 0) {
                    outRow[ox] = 0
                    continue
                }
                var blur = 0f
                for (k in -uRadius..uRadius) {
                    val ry = (centerRy + k).coerceIn(0, totalOutH - 1)
                    blur += lumaH[ry * dstW + ox] * uKernel[k + uRadius]
                }
                var pmR = resampledPm[o]
                var pmG = resampledPm[o + 1]
                var pmB = resampledPm[o + 2]
                val lumaPm = 0.2126f * pmR + 0.7152f * pmG + 0.0722f * pmB
                val delta = lumaPm - blur
                if (abs(delta) > threshold) {
                    val adj = delta * gain
                    pmR = (pmR + adj).coerceIn(0f, aF)
                    pmG = (pmG + adj).coerceIn(0f, aF)
                    pmB = (pmB + adj).coerceIn(0f, aF)
                }
                val sr = (pmR * 255f / aF).roundToInt().coerceIn(0, 255)
                val sg = (pmG * 255f / aF).roundToInt().coerceIn(0, 255)
                val sb = (pmB * 255f / aF).roundToInt().coerceIn(0, 255)
                outRow[ox] = (aByte shl 24) or (sr shl 16) or (sg shl 8) or sb
            }
            target.setPixels(outRow, 0, dstW, 0, oy, dstW, 1)
        }
    }

    private fun quantizePremulPixel(rIn: Float, gIn: Float, bIn: Float, aIn: Float, dst: FloatArray, offset: Int) {
        if (aIn <= 1e-5f * 255f) {
            dst[offset] = 0f; dst[offset + 1] = 0f; dst[offset + 2] = 0f; dst[offset + 3] = 0f
            return
        }
        var r = rIn; var g = gIn; var b = bIn; var a = aIn
        if (a > 255f) {
            val inv = 255f / a
            r *= inv; g *= inv; b *= inv; a = 255f
        }
        val aByte = a.roundToInt().coerceIn(0, 255)
        if (aByte == 0) {
            dst[offset] = 0f; dst[offset + 1] = 0f; dst[offset + 2] = 0f; dst[offset + 3] = 0f
        } else {
            dst[offset] = r.coerceIn(0f, a).roundToInt().coerceAtMost(aByte).toFloat()
            dst[offset + 1] = g.coerceIn(0f, a).roundToInt().coerceAtMost(aByte).toFloat()
            dst[offset + 2] = b.coerceIn(0f, a).roundToInt().coerceAtMost(aByte).toFloat()
            dst[offset + 3] = aByte.toFloat()
        }
    }

    private fun packPremulFloatToStraightArgb(buf: FloatArray, offset: Int): Int {
        val aF = buf[offset + 3]
        val aByte = aF.roundToInt().coerceIn(0, 255)
        if (aByte == 0) return 0
        val r = (buf[offset] * 255f / aF).roundToInt().coerceIn(0, 255)
        val g = (buf[offset + 1] * 255f / aF).roundToInt().coerceIn(0, 255)
        val b = (buf[offset + 2] * 255f / aF).roundToInt().coerceIn(0, 255)
        return (aByte shl 24) or (r shl 16) or (g shl 8) or b
    }

    private fun gaussianKernel(sigma: Double, radius: Int): FloatArray {
        val invTwoSigma2 = 1.0 / (2.0 * sigma * sigma)
        val raw = DoubleArray(radius * 2 + 1) { i ->
            val k = i - radius
            exp(-(k * k) * invTwoSigma2)
        }
        val sum = raw.sum().coerceAtLeast(1e-12)
        return FloatArray(raw.size) { (raw[it] / sum).toFloat() }
    }

    private fun resizeKotlin(source: Bitmap, target: Bitmap, filter: DownsampleFilter, top: Double, bottom: Double) {
        val horizontal = sampleWeights(source.width, target.width, filter, 0.0, source.width.toDouble())
        val vertical = sampleWeights(source.height, target.height, filter, top, bottom)
        val input = IntArray(source.width)
        val output = IntArray(target.width)
        val row = FloatArray(target.width * 4)
        val sum = FloatArray(row.size)
        var lastRow = -1
        for ((y, taps) in vertical.withIndex()) {
            sum.fill(0f)
            for ((offset, weight) in taps.weights.withIndex()) {
                val sourceY = (taps.start + offset).coerceIn(0, source.height - 1)
                if (sourceY != lastRow) {
                    source.getPixels(input, 0, source.width, 0, sourceY, source.width, 1)
                    filterRow(input, horizontal, row)
                    lastRow = sourceY
                }
                for (index in row.indices) sum[index] += row[index] * weight
            }
            for (x in output.indices) {
                val index = x * 4
                val alpha = sum[index + 3].roundToInt().coerceIn(0, 255)
                fun channel(offset: Int) = (sum[index + offset] * 255f / sum[index + 3]).roundToInt().coerceIn(0, 255)
                output[x] = if (alpha == 0) 0 else
                    (alpha shl 24) or (channel(0) shl 16) or (channel(1) shl 8) or channel(2)
            }
            target.setPixels(output, 0, target.width, 0, y, target.width, 1)
        }
    }

    private fun filterRow(input: IntArray, horizontal: Array<Taps>, row: FloatArray) {
        row.fill(0f)
        for ((x, taps) in horizontal.withIndex()) {
            val index = x * 4
            for ((offset, weight) in taps.weights.withIndex()) {
                val color = input[(taps.start + offset).coerceIn(0, input.lastIndex)]
                val alpha = color ushr 24
                val premultipliedWeight = weight * (alpha / 255f)
                row[index] += ((color ushr 16) and 255) * premultipliedWeight
                row[index + 1] += ((color ushr 8) and 255) * premultipliedWeight
                row[index + 2] += (color and 255) * premultipliedWeight
                row[index + 3] += alpha * weight
            }
        }
    }

    private data class Taps(val start: Int, val weights: FloatArray)

    private fun sampleWeights(input: Int, output: Int, filter: DownsampleFilter, start: Double, end: Double): Array<Taps> {
        val mode = when (filter) {
            DownsampleFilter.OFF -> error("System scaling does not use resampling weights")
            DownsampleFilter.AREA -> ResizeInterpolationMode.AREA
            DownsampleFilter.MITCHELL -> ResizeInterpolationMode.MITCHELL
            DownsampleFilter.CATMULL_ROM -> ResizeInterpolationMode.BICUBIC
            DownsampleFilter.LANCZOS3 -> ResizeInterpolationMode.LANCZOS3
        }
        return sampleWeightsMode(input, output, mode, start, end)
    }

    private fun sampleWeightsMode(
        input: Int,
        output: Int,
        mode: ResizeInterpolationMode,
        start: Double,
        end: Double,
    ): Array<Taps> {
        val step = (end - start) / output
        val stretch = maxOf(step, 1.0)
        val radius = when (mode) {
            ResizeInterpolationMode.AREA -> (step + 1) / 2
            ResizeInterpolationMode.BILINEAR -> 1.0 * stretch
            ResizeInterpolationMode.LANCZOS3, ResizeInterpolationMode.SPLINE36 -> 3.0 * stretch
            ResizeInterpolationMode.MITCHELL, ResizeInterpolationMode.BICUBIC -> 2.0 * stretch
        }
        return Array(output) { index ->
            val center = start + (index + .5) * step
            if (step == 1.0 && start == floor(start)) {
                Taps((start.toInt() + index).coerceIn(0, input - 1), floatArrayOf(1f))
            } else {
                val first = ceil(center - .5 - radius).toInt()
                val last = floor(center - .5 + radius).toInt()
                val weights = DoubleArray(last - first + 1) { offset ->
                    val distance = abs(first + offset + .5 - center)
                    when (mode) {
                        ResizeInterpolationMode.AREA -> minOf(step, 1.0, radius - distance).coerceAtLeast(0.0)
                        ResizeInterpolationMode.BILINEAR -> (1.0 - distance / stretch).coerceAtLeast(0.0)
                        ResizeInterpolationMode.MITCHELL -> cubic(distance / stretch, 1.0 / 3, 1.0 / 3)
                        ResizeInterpolationMode.BICUBIC -> cubic(distance / stretch, 0.0, .5)
                        ResizeInterpolationMode.SPLINE36 -> spline36(distance / stretch)
                        ResizeInterpolationMode.LANCZOS3 -> {
                            val x = distance / stretch
                            if (x < 3.0) sinc(x) * sinc(x / 3) else 0.0
                        }
                    }
                }
                val total = weights.sum()
                if (abs(total) > 1e-6) {
                    Taps(first, FloatArray(weights.size) { (weights[it] / total).toFloat() })
                } else {
                    Taps(floor(center).toInt().coerceIn(0, input - 1), floatArrayOf(1f))
                }
            }
        }
    }

    private fun spline36(ax: Double): Double = when {
        ax < 1.0 -> poly3(ax, 1.0, -3.0 / 209.0, -453.0 / 209.0, 13.0 / 11.0)
        ax < 2.0 -> poly3(ax - 1.0, 0.0, -156.0 / 209.0, 270.0 / 209.0, -6.0 / 11.0)
        ax < 3.0 -> poly3(ax - 2.0, 0.0, 26.0 / 209.0, -45.0 / 209.0, 1.0 / 11.0)
        else -> 0.0
    }

    private fun poly3(x: Double, c0: Double, c1: Double, c2: Double, c3: Double): Double =
        c0 + x * (c1 + x * (c2 + x * c3))

    private fun cubic(x: Double, b: Double, c: Double): Double = when {
        x < 1 -> ((12 - 9 * b - 6 * c) * x * x * x + (-18 + 12 * b + 6 * c) * x * x + 6 - 2 * b) / 6
        x < 2 -> ((-b - 6 * c) * x * x * x + (6 * b + 30 * c) * x * x + (-12 * b - 48 * c) * x + 8 * b + 24 * c) / 6
        else -> 0.0
    }

    private fun sinc(x: Double): Double = if (x == 0.0) 1.0 else sin(PI * x) / (PI * x)
}
