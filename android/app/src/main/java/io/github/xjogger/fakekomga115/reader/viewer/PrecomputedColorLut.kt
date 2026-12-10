package io.github.xjogger.fakekomga115.reader.viewer

import android.graphics.Bitmap
import io.github.xjogger.fakekomga115.reader.model.ReaderMangaFilter
import java.nio.ByteBuffer
import kotlin.math.PI
import kotlin.math.abs
import kotlin.math.cos
import kotlin.math.floor
import kotlin.math.max
import kotlin.math.min

/**
 * Immutable, thread-safe precomputed color LUT for the full NeeView color pipeline
 * (`Level -> HSV -> ColorSelect -> Monochrome(BT.709) -> ColorTone -> Grayscale -> Invert`).
 *
 * Used on API 26-32 (and as fallback whenever AGSL is unavailable):
 * - [Mode.IDENTITY]: no-op (0 extra memory)
 * - [Mode.MODE_1D_LUT]: channel-independent stages (Level / Invert), 768 bytes
 * - [Mode.MODE_3D_TETRA]: cross-channel stages, 256-entry pre-Level shaper + 33^3 * 4 float
 *   Sakamoto tetrahedral LUT (~562 KiB) preserving neutral gray diagonal with 0 chroma drift.
 *
 * Delegates LUT construction and pixel application to `libmangaresample.so` (`color_lut_core.cpp`)
 * when available, with a mathematically identical pure-Kotlin fallback for JVM/Robolectric tests.
 */
internal class PrecomputedColorLut private constructor(
    val mode: Mode,
    val signature: String,
    val filter: ReaderMangaFilter,
    val grayscale: Boolean,
    val invertedColors: Boolean,
    private val preLevelBytes: ByteArray?,
    private val tableBytes: ByteArray?,
    private val kotlinLut1d: ByteArray?,
    private val kotlinPreLevel: FloatArray?,
    private val kotlinLut3d: FloatArray?,
) {
    enum class Mode(val nativeCode: Int) {
        IDENTITY(0),
        MODE_1D_LUT(1),
        MODE_3D_TETRA(2),
    }

    val isIdentity: Boolean
        get() = mode == Mode.IDENTITY

    /**
     * Applies this color LUT in-place onto a mutable `ARGB_8888` [bitmap].
     * Returns `true` on completion, or `false` if cancelled via [cancelBuf]/[jobEpoch] or invalid.
     */
    fun applyInPlace(
        bitmap: Bitmap,
        cancelBuf: ByteBuffer? = null,
        jobEpoch: Int = 0,
    ): Boolean {
        if (bitmap.isRecycled || bitmap.width <= 0 || bitmap.height <= 0) return false
        if (isIdentity) return true
        if (!bitmap.isMutable || bitmap.config != Bitmap.Config.ARGB_8888) return false
        if (cancelBuf != null && PageResampler.isCancelled(cancelBuf, jobEpoch)) return false

        if (PageResampler.isNativeAvailable && (!bitmap.hasAlpha() || bitmap.isPremultiplied) && tableBytes != null) {
            return applyColorLutNative(
                bitmap,
                bitmap,
                mode.nativeCode,
                preLevelBytes,
                tableBytes,
                cancelBuf,
                jobEpoch,
            )
        }
        return applyKotlin(bitmap, bitmap, cancelBuf, jobEpoch)
    }

    /**
     * Applies this color LUT from [src] into [dst] (`src` and `dst` may be the same mutable bitmap).
     * Returns `true` on completion, or `false` if cancelled or invalid.
     */
    fun applyCopy(
        src: Bitmap,
        dst: Bitmap,
        cancelBuf: ByteBuffer? = null,
        jobEpoch: Int = 0,
    ): Boolean {
        if (src.isRecycled || dst.isRecycled) return false
        if (src.width <= 0 || src.height <= 0 || src.width != dst.width || src.height != dst.height) return false
        if (!dst.isMutable || dst.config != Bitmap.Config.ARGB_8888) return false
        if (cancelBuf != null && PageResampler.isCancelled(cancelBuf, jobEpoch)) return false

        if (PageResampler.isNativeAvailable &&
            src.config == Bitmap.Config.ARGB_8888 &&
            (!src.hasAlpha() || src.isPremultiplied) &&
            (!dst.hasAlpha() || dst.isPremultiplied) &&
            (isIdentity || tableBytes != null)
        ) {
            return applyColorLutNative(
                src,
                dst,
                mode.nativeCode,
                preLevelBytes,
                tableBytes,
                cancelBuf,
                jobEpoch,
            )
        }
        return applyKotlin(src, dst, cancelBuf, jobEpoch)
    }

    /**
     * Allocates a new `ARGB_8888` bitmap containing the color-filtered pixels of [src].
     * Returns `null` if cancelled or if applying the LUT fails; never modifies [src].
     */
    fun createColoredCopy(
        src: Bitmap,
        cancelBuf: ByteBuffer? = null,
        jobEpoch: Int = 0,
    ): Bitmap? {
        if (src.isRecycled || src.width <= 0 || src.height <= 0) return null
        if (cancelBuf != null && PageResampler.isCancelled(cancelBuf, jobEpoch)) return null
        val dst = Bitmap.createBitmap(src.width, src.height, Bitmap.Config.ARGB_8888)
        dst.setHasAlpha(src.hasAlpha())
        return try {
            if (applyCopy(src, dst, cancelBuf, jobEpoch)) {
                dst
            } else {
                dst.recycle()
                null
            }
        } catch (t: Throwable) {
            dst.recycle()
            throw t
        }
    }

    private fun applyKotlin(
        src: Bitmap,
        dst: Bitmap,
        cancelBuf: ByteBuffer?,
        jobEpoch: Int,
    ): Boolean {
        val width = src.width
        val height = src.height
        val row = IntArray(width)

        when (mode) {
            Mode.IDENTITY -> {
                if (src === dst) return true
                for (y in 0 until height) {
                    if ((y and CANCEL_ROW_MASK) == 0 && cancelBuf != null && PageResampler.isCancelled(cancelBuf, jobEpoch)) {
                        return false
                    }
                    src.getPixels(row, 0, width, 0, y, width, 1)
                    dst.setPixels(row, 0, width, 0, y, width, 1)
                }
                return true
            }
            Mode.MODE_1D_LUT -> {
                val lut1d = kotlinLut1d ?: tableBytes ?: return false
                if (lut1d.size < LUT_1D_BYTES) return false
                for (y in 0 until height) {
                    if ((y and CANCEL_ROW_MASK) == 0 && cancelBuf != null && PageResampler.isCancelled(cancelBuf, jobEpoch)) {
                        return false
                    }
                    src.getPixels(row, 0, width, 0, y, width, 1)
                    for (x in 0 until width) {
                        val px = row[x]
                        val a = px ushr 24
                        if (a == 0) {
                            row[x] = 0
                        } else {
                            val r = (px ushr 16) and 0xFF
                            val g = (px ushr 8) and 0xFF
                            val b = px and 0xFF
                            val outR = lut1d[r].toInt() and 0xFF
                            val outG = lut1d[256 + g].toInt() and 0xFF
                            val outB = lut1d[512 + b].toInt() and 0xFF
                            row[x] = (a shl 24) or (outR shl 16) or (outG shl 8) or outB
                        }
                    }
                    dst.setPixels(row, 0, width, 0, y, width, 1)
                }
                return true
            }
            Mode.MODE_3D_TETRA -> {
                val pre = kotlinPreLevel ?: decodeFloatArray(preLevelBytes, 256) ?: return false
                val lut3d = kotlinLut3d ?: decodeFloatArray(tableBytes, LUT_3D_FLOAT_COUNT) ?: return false
                val outRgb = FloatArray(3)
                for (y in 0 until height) {
                    if ((y and CANCEL_ROW_MASK) == 0 && cancelBuf != null && PageResampler.isCancelled(cancelBuf, jobEpoch)) {
                        return false
                    }
                    src.getPixels(row, 0, width, 0, y, width, 1)
                    for (x in 0 until width) {
                        val px = row[x]
                        val a = px ushr 24
                        if (a == 0) {
                            row[x] = 0
                        } else {
                            val r = (px ushr 16) and 0xFF
                            val g = (px ushr 8) and 0xFF
                            val b = px and 0xFF
                            sampleTetra3d255(lut3d, pre[r], pre[g], pre[b], outRgb)
                            val outR = roundClampU8F(outRgb[0])
                            val outG = roundClampU8F(outRgb[1])
                            val outB = roundClampU8F(outRgb[2])
                            row[x] = (a shl 24) or (outR shl 16) or (outG shl 8) or outB
                        }
                    }
                    dst.setPixels(row, 0, width, 0, y, width, 1)
                }
                return true
            }
        }
    }

    companion object {
        internal const val LUT_3D_SIZE = 33
        private const val LUT_3D_STRIDE_B = 4
        private const val LUT_3D_STRIDE_G = LUT_3D_SIZE * LUT_3D_STRIDE_B
        private const val LUT_3D_STRIDE_R = LUT_3D_SIZE * LUT_3D_STRIDE_G
        internal const val LUT_3D_FLOAT_COUNT = LUT_3D_SIZE * LUT_3D_SIZE * LUT_3D_SIZE * 4
        internal const val LUT_1D_BYTES = 3 * 256
        internal const val PRE_LEVEL_BYTES = 256 * 4
        internal const val LUT_3D_BYTES = LUT_3D_FLOAT_COUNT * 4
        private const val CANCEL_ROW_MASK = 15
        private const val EPS = 1.0e-10

        fun colorSignature(
            filter: ReaderMangaFilter,
            grayscale: Boolean = false,
            invertedColors: Boolean = false,
        ): String {
            val base = filter.colorSignature()
            val parts = ArrayList<String>(3)
            if (base != "none") parts.add(base)
            if (grayscale) parts.add("gray:1")
            if (invertedColors) parts.add("inv:1")
            return if (parts.isEmpty()) "none" else parts.joinToString("|")
        }

        fun buildOrNull(
            filter: ReaderMangaFilter,
            grayscale: Boolean = false,
            invertedColors: Boolean = false,
        ): PrecomputedColorLut? = build(filter, grayscale, invertedColors).takeUnless { it.isIdentity }

        fun build(
            filter: ReaderMangaFilter,
            grayscale: Boolean = false,
            invertedColors: Boolean = false,
        ): PrecomputedColorLut {
            val s = filter.sanitize()
            val sig = colorSignature(s, grayscale, invertedColors)
            val expectedMode = selectMode(s, grayscale, invertedColors)

            if (expectedMode == Mode.IDENTITY) {
                return PrecomputedColorLut(
                    mode = Mode.IDENTITY,
                    signature = sig,
                    filter = s,
                    grayscale = grayscale,
                    invertedColors = invertedColors,
                    preLevelBytes = null,
                    tableBytes = null,
                    kotlinLut1d = null,
                    kotlinPreLevel = null,
                    kotlinLut3d = null,
                )
            }

            if (PageResampler.isNativeAvailable) {
                val preBuf = if (expectedMode == Mode.MODE_3D_TETRA) ByteArray(PRE_LEVEL_BYTES) else null
                val tableBuf = ByteArray(if (expectedMode == Mode.MODE_1D_LUT) LUT_1D_BYTES else LUT_3D_BYTES)
                val nativeMode = buildLutNative(
                    levelEnabled = s.level.enabled,
                    levelBlack = s.level.black.toFloat(),
                    levelWhite = s.level.white.toFloat(),
                    levelCenter = s.level.center.toFloat(),
                    levelMinimum = s.level.minimum.toFloat(),
                    levelMaximum = s.level.maximum.toFloat(),
                    hsvEnabled = s.hsv.enabled,
                    hsvHue = s.hsv.hue.toFloat(),
                    hsvSaturation = s.hsv.saturation.toFloat(),
                    hsvValue = s.hsv.value.toFloat(),
                    colorSelectEnabled = s.colorSelect.enabled,
                    colorSelectHue = s.colorSelect.hue.toFloat(),
                    colorSelectRange = s.colorSelect.range.toFloat(),
                    colorSelectCurve = s.colorSelect.curve.toFloat(),
                    monochromeEnabled = s.monochrome.enabled,
                    monochromeIntensity = s.monochrome.intensity.toFloat(),
                    monochromeTintRgb = s.monochrome.tintColorRgb(),
                    colorToneEnabled = s.colorTone.enabled,
                    colorToneDarkRgb = s.colorTone.darkColorRgb(),
                    colorToneLightRgb = s.colorTone.lightColorRgb(),
                    colorToneAmount = s.colorTone.toneAmount.toFloat(),
                    colorToneDesaturation = s.colorTone.desaturation.toFloat(),
                    grayscale = grayscale,
                    invert = invertedColors,
                    outPreLevelBytes = preBuf,
                    outTableBytes = tableBuf,
                )
                val resolved = Mode.entries.find { it.nativeCode == nativeMode }
                if (resolved != null) {
                    return PrecomputedColorLut(
                        mode = resolved,
                        signature = sig,
                        filter = s,
                        grayscale = grayscale,
                        invertedColors = invertedColors,
                        preLevelBytes = if (resolved == Mode.MODE_3D_TETRA) preBuf else null,
                        tableBytes = if (resolved == Mode.IDENTITY) null else tableBuf,
                        kotlinLut1d = if (resolved == Mode.MODE_1D_LUT) tableBuf else null,
                        kotlinPreLevel = null,
                        kotlinLut3d = null,
                    )
                }
            }

            return buildKotlin(s, grayscale, invertedColors, expectedMode, sig)
        }

        private fun selectMode(
            s: ReaderMangaFilter,
            grayscale: Boolean,
            invertedColors: Boolean,
        ): Mode {
            val hasCrossChannel = s.hsv.enabled ||
                s.colorSelect.enabled ||
                s.monochrome.enabled ||
                s.colorTone.enabled ||
                grayscale
            if (hasCrossChannel) return Mode.MODE_3D_TETRA
            val hasChannelIndependent = s.level.enabled || invertedColors
            return if (hasChannelIndependent) Mode.MODE_1D_LUT else Mode.IDENTITY
        }

        private fun buildKotlin(
            s: ReaderMangaFilter,
            grayscale: Boolean,
            invertedColors: Boolean,
            mode: Mode,
            sig: String,
        ): PrecomputedColorLut {
            if (mode == Mode.MODE_1D_LUT) {
                val lut1d = ByteArray(LUT_1D_BYTES)
                val out = DoubleArray(3)
                for (i in 0 until 256) {
                    val v = i / 255.0
                    evaluateNeeViewColorD(v, v, v, s, grayscale, invertedColors, out)
                    lut1d[i] = unitToU8D(out[0]).toByte()
                    lut1d[256 + i] = unitToU8D(out[1]).toByte()
                    lut1d[512 + i] = unitToU8D(out[2]).toByte()
                }
                return PrecomputedColorLut(
                    mode = Mode.MODE_1D_LUT,
                    signature = sig,
                    filter = s,
                    grayscale = grayscale,
                    invertedColors = invertedColors,
                    preLevelBytes = null,
                    tableBytes = lut1d,
                    kotlinLut1d = lut1d,
                    kotlinPreLevel = null,
                    kotlinLut3d = null,
                )
            }

            val gridScale = (LUT_3D_SIZE - 1).toDouble()
            val preLevel = FloatArray(256) { i ->
                val t = i / 255.0
                val shaped = if (s.level.enabled) s.level.evaluateChannel(t) else t
                (shaped * gridScale).toFloat()
            }

            val tailFilter = s.copy(level = s.level.copy(enabled = false))
            val lut3d = FloatArray(LUT_3D_FLOAT_COUNT)
            val invGrid = 1.0 / gridScale
            val out = DoubleArray(3)
            var idx = 0
            for (ri in 0 until LUT_3D_SIZE) {
                val r = ri * invGrid
                for (gi in 0 until LUT_3D_SIZE) {
                    val g = gi * invGrid
                    for (bi in 0 until LUT_3D_SIZE) {
                        val b = bi * invGrid
                        evaluateNeeViewColorD(r, g, b, tailFilter, grayscale, invertedColors, out)
                        lut3d[idx] = (out[0] * 255.0).toFloat()
                        lut3d[idx + 1] = (out[1] * 255.0).toFloat()
                        lut3d[idx + 2] = (out[2] * 255.0).toFloat()
                        lut3d[idx + 3] = 0f
                        idx += 4
                    }
                }
            }

            return PrecomputedColorLut(
                mode = Mode.MODE_3D_TETRA,
                signature = sig,
                filter = s,
                grayscale = grayscale,
                invertedColors = invertedColors,
                preLevelBytes = null,
                tableBytes = null,
                kotlinLut1d = null,
                kotlinPreLevel = preLevel,
                kotlinLut3d = lut3d,
            )
        }

        private fun decodeFloatArray(bytes: ByteArray?, expectedFloats: Int): FloatArray? {
            if (bytes == null || bytes.size < expectedFloats * 4) return null
            val fb = ByteBuffer.wrap(bytes).order(java.nio.ByteOrder.nativeOrder()).asFloatBuffer()
            return FloatArray(expectedFloats).also { fb.get(it) }
        }

        private fun evaluateNeeViewColorD(
            inR: Double,
            inG: Double,
            inB: Double,
            s: ReaderMangaFilter,
            grayscale: Boolean,
            invertedColors: Boolean,
            out: DoubleArray,
        ) {
            var r = inR
            var g = inG
            var b = inB

            // 1. Level (NeeView LevelEffect.fx)
            if (s.level.enabled) {
                r = s.level.evaluateChannel(r)
                g = s.level.evaluateChannel(g)
                b = s.level.evaluateChannel(b)
            }

            // 2. HSV (NeeView HsvEffect.fx: quadratic positive soft gain)
            if (s.hsv.enabled) {
                val hsv = rgbToHsvD(r, g, b)
                val h = fracD(hsv[0] + s.hsv.hue / 360.0 + 1.0).coerceIn(0.0, 1.0)
                val sat = s.hsv.saturation / 100.0
                val ns = (if (sat >= 0.0) hsv[1] + (1.0 - hsv[1]) * sat * hsv[1] else hsv[1] * (1.0 + sat))
                    .coerceIn(0.0, 1.0)
                val vAdj = s.hsv.value / 100.0
                val nv = (if (vAdj >= 0.0) hsv[2] + (1.0 - hsv[2]) * vAdj * hsv[2] else hsv[2] * (1.0 + vAdj))
                    .coerceIn(0.0, 1.0)
                val rgb = hsvToRgbD(h, ns, nv)
                r = rgb[0]
                g = rgb[1]
                b = rgb[2]
            }

            // 3. ColorSelect (NeeView ColorSelectEffect.fx: curve / 100.0)
            if (s.colorSelect.enabled) {
                val hsv = rgbToHsvD(r, g, b)
                val targetH = s.colorSelect.hue / 360.0
                val distance = abs(fracD(fracD(targetH - hsv[0] + 1.0) + 0.5) - 0.5)
                val curveFraction = max(s.colorSelect.curve / 100.0, 1.0e-4)
                val radius = ((PI * (distance - (s.colorSelect.range / 100.0) * 0.5)) / curveFraction)
                    .coerceIn(0.0, PI)
                val ns = (hsv[1] * (cos(radius) * 0.5 + 0.5)).coerceIn(0.0, 1.0)
                val rgb = hsvToRgbD(hsv[0], ns, hsv[2])
                r = rgb[0]
                g = rgb[1]
                b = rgb[2]
            }

            // 4. Monochrome (BT.709 luma * tintColor)
            if (s.monochrome.enabled) {
                val luma = lumaBt709D(r, g, b)
                val amount = (s.monochrome.intensity / 100.0).coerceIn(0.0, 1.0)
                val tint = s.monochrome.tintColorRgb()
                val tintR = ((tint ushr 16) and 0xFF) / 255.0
                val tintG = ((tint ushr 8) and 0xFF) / 255.0
                val tintB = (tint and 0xFF) / 255.0
                r += (luma * tintR - r) * amount
                g += (luma * tintG - g) * amount
                b += (luma * tintB - b) * amount
            }

            // 5. ColorTone (BT.709 desaturation + dark/light linear ramp)
            if (s.colorTone.enabled) {
                val gray = lumaBt709D(r, g, b)
                val desat = (s.colorTone.desaturation / 100.0).coerceIn(0.0, 1.0)
                val baseR = r + (gray - r) * desat
                val baseG = g + (gray - g) * desat
                val baseB = b + (gray - b) * desat
                val mixAmount = (s.colorTone.toneAmount / 100.0).coerceIn(0.0, 1.0)
                val dark = s.colorTone.darkColorRgb()
                val light = s.colorTone.lightColorRgb()
                val darkR = ((dark ushr 16) and 0xFF) / 255.0
                val darkG = ((dark ushr 8) and 0xFF) / 255.0
                val darkB = (dark and 0xFF) / 255.0
                val lightR = ((light ushr 16) and 0xFF) / 255.0
                val lightG = ((light ushr 8) and 0xFF) / 255.0
                val lightB = (light and 0xFF) / 255.0
                val grayClamped = gray.coerceIn(0.0, 1.0)
                val toneR = darkR + (lightR - darkR) * grayClamped
                val toneG = darkG + (lightG - darkG) * grayClamped
                val toneB = darkB + (lightB - darkB) * grayClamped
                r = baseR + (toneR - baseR) * mixAmount
                g = baseG + (toneG - baseG) * mixAmount
                b = baseB + (toneB - baseB) * mixAmount
            }

            // 6. Basic filters (BT.709 Grayscale + Invert)
            if (grayscale) {
                val gray = lumaBt709D(r, g, b)
                r = gray
                g = gray
                b = gray
            }
            if (invertedColors) {
                r = 1.0 - r
                g = 1.0 - g
                b = 1.0 - b
            }

            out[0] = r.coerceIn(0.0, 1.0)
            out[1] = g.coerceIn(0.0, 1.0)
            out[2] = b.coerceIn(0.0, 1.0)
        }

        private fun sampleTetra3d255(
            lut3d: FloatArray,
            inFr: Float,
            inFg: Float,
            inFb: Float,
            outRgb: FloatArray,
        ) {
            val maxCoord = (LUT_3D_SIZE - 1).toFloat()
            val fr = clampF(inFr, 0f, maxCoord)
            val fg = clampF(inFg, 0f, maxCoord)
            val fb = clampF(inFb, 0f, maxCoord)

            val r0 = min(fr.toInt(), LUT_3D_SIZE - 2)
            val g0 = min(fg.toInt(), LUT_3D_SIZE - 2)
            val b0 = min(fb.toInt(), LUT_3D_SIZE - 2)

            val rx = fr - r0
            val gx = fg - g0
            val bx = fb - b0

            val c000 = r0 * LUT_3D_STRIDE_R + g0 * LUT_3D_STRIDE_G + b0 * LUT_3D_STRIDE_B
            val c111 = c000 + LUT_3D_STRIDE_R + LUT_3D_STRIDE_G + LUT_3D_STRIDE_B

            val p1: Int
            val p2: Int
            val w0: Float
            val w1: Float
            val w2: Float
            val w3: Float

            if (rx >= gx) {
                if (gx >= bx) {
                    p1 = c000 + LUT_3D_STRIDE_R
                    p2 = p1 + LUT_3D_STRIDE_G
                    w0 = 1f - rx
                    w1 = rx - gx
                    w2 = gx - bx
                    w3 = bx
                } else if (rx >= bx) {
                    p1 = c000 + LUT_3D_STRIDE_R
                    p2 = p1 + LUT_3D_STRIDE_B
                    w0 = 1f - rx
                    w1 = rx - bx
                    w2 = bx - gx
                    w3 = gx
                } else {
                    p1 = c000 + LUT_3D_STRIDE_B
                    p2 = p1 + LUT_3D_STRIDE_R
                    w0 = 1f - bx
                    w1 = bx - rx
                    w2 = rx - gx
                    w3 = gx
                }
            } else {
                if (bx >= gx) {
                    p1 = c000 + LUT_3D_STRIDE_B
                    p2 = p1 + LUT_3D_STRIDE_G
                    w0 = 1f - bx
                    w1 = bx - gx
                    w2 = gx - rx
                    w3 = rx
                } else if (bx >= rx) {
                    p1 = c000 + LUT_3D_STRIDE_G
                    p2 = p1 + LUT_3D_STRIDE_B
                    w0 = 1f - gx
                    w1 = gx - bx
                    w2 = bx - rx
                    w3 = rx
                } else {
                    p1 = c000 + LUT_3D_STRIDE_G
                    p2 = p1 + LUT_3D_STRIDE_R
                    w0 = 1f - gx
                    w1 = gx - rx
                    w2 = rx - bx
                    w3 = bx
                }
            }

            outRgb[0] = ((lut3d[c000] * w0 + lut3d[p1] * w1) + lut3d[p2] * w2) + lut3d[c111] * w3
            outRgb[1] = ((lut3d[c000 + 1] * w0 + lut3d[p1 + 1] * w1) + lut3d[p2 + 1] * w2) + lut3d[c111 + 1] * w3
            outRgb[2] = ((lut3d[c000 + 2] * w0 + lut3d[p1 + 2] * w1) + lut3d[p2 + 2] * w2) + lut3d[c111 + 2] * w3
        }

        private fun rgbToHsvD(r: Double, g: Double, b: Double): DoubleArray {
            val maximum = max(r, max(g, b))
            val minimum = min(r, min(g, b))
            val delta = maximum - minimum
            var hue = 0.0
            if (delta > EPS) {
                hue = when (maximum) {
                    r -> ((g - b) / delta) % 6.0
                    g -> (b - r) / delta + 2.0
                    else -> (r - g) / delta + 4.0
                }
                hue /= 6.0
                if (hue < 0.0) hue += 1.0
            }
            val sat = if (maximum > EPS) delta / maximum else 0.0
            return doubleArrayOf(hue, sat, maximum)
        }

        private fun hsvToRgbD(h: Double, s: Double, v: Double): DoubleArray {
            val wrapped = fracD(h + 1.0)
            val sector = floor(wrapped * 6.0).toInt()
            val fraction = wrapped * 6.0 - sector
            val p = v * (1.0 - s)
            val q = v * (1.0 - fraction * s)
            val t = v * (1.0 - (1.0 - fraction) * s)
            return when (((sector % 6) + 6) % 6) {
                0 -> doubleArrayOf(v, t, p)
                1 -> doubleArrayOf(q, v, p)
                2 -> doubleArrayOf(p, v, t)
                3 -> doubleArrayOf(p, q, v)
                4 -> doubleArrayOf(t, p, v)
                else -> doubleArrayOf(v, p, q)
            }
        }

        private fun lumaBt709D(r: Double, g: Double, b: Double): Double =
            0.2126 * r + 0.7152 * g + 0.0722 * b

        private fun fracD(v: Double): Double = v - floor(v)

        private fun clampF(v: Float, lo: Float, hi: Float): Float = when {
            !(v >= lo) -> lo
            v > hi -> hi
            else -> v
        }

        private fun unitToU8D(v: Double): Int = when {
            !(v > 0.0) -> 0
            v >= 1.0 -> 255
            else -> (v * 255.0 + 0.5).toInt().coerceIn(0, 255)
        }

        private fun roundClampU8F(v: Float): Int = when {
            !(v > 0f) -> 0
            v >= 255f -> 255
            else -> (v + 0.5f).toInt().coerceIn(0, 255)
        }

        @JvmStatic
        private external fun buildLutNative(
            levelEnabled: Boolean,
            levelBlack: Float,
            levelWhite: Float,
            levelCenter: Float,
            levelMinimum: Float,
            levelMaximum: Float,
            hsvEnabled: Boolean,
            hsvHue: Float,
            hsvSaturation: Float,
            hsvValue: Float,
            colorSelectEnabled: Boolean,
            colorSelectHue: Float,
            colorSelectRange: Float,
            colorSelectCurve: Float,
            monochromeEnabled: Boolean,
            monochromeIntensity: Float,
            monochromeTintRgb: Int,
            colorToneEnabled: Boolean,
            colorToneDarkRgb: Int,
            colorToneLightRgb: Int,
            colorToneAmount: Float,
            colorToneDesaturation: Float,
            grayscale: Boolean,
            invert: Boolean,
            outPreLevelBytes: ByteArray?,
            outTableBytes: ByteArray?,
        ): Int

        @JvmStatic
        private external fun applyColorLutNative(
            srcBitmap: Bitmap,
            dstBitmap: Bitmap,
            mode: Int,
            preLevelBytes: ByteArray?,
            tableBytes: ByteArray?,
            cancelBuf: ByteBuffer?,
            jobEpoch: Int,
        ): Boolean
    }
}
