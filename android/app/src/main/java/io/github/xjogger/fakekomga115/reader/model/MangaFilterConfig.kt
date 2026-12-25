package io.github.xjogger.fakekomga115.reader.model

import io.github.xjogger.fakekomga115.reader.viewer.DownsampleFilter
import org.json.JSONObject
import java.util.Locale
import kotlin.math.max
import kotlin.math.min
import kotlin.math.pow
import kotlin.math.roundToInt

/**
 * Resampling interpolation kernel matching both `web/reader/host/ReaderFilterTypes.ts`
 * and `manga_filter::ResizeKernel` in `android/app/src/main/jni/spatial_filter_core.h`.
 */
internal enum class ResizeInterpolationMode(
    val wireValue: String,
    val nativeCode: Int,
    val label: String,
) {
    LANCZOS3("lanczos3", 0, "Lanczos3"),
    SPLINE36("spline36", 1, "Spline36"),
    MITCHELL("mitchell", 2, "Mitchell"),
    BICUBIC("bicubic", 3, "Bicubic (Catmull-Rom)"),
    BILINEAR("bilinear", 4, "Bilinear"),
    AREA("area", 5, "区域平均"),
    ;

    companion object {
        fun fromWire(raw: String?, fallback: ResizeInterpolationMode = LANCZOS3): ResizeInterpolationMode {
            if (raw.isNullOrBlank()) return fallback
            val normalized = raw.trim().lowercase(Locale.ROOT)
            return entries.find {
                it.wireValue == normalized || it.name.lowercase(Locale.ROOT) == normalized
            } ?: fallback
        }
    }
}

internal data class ReaderAntiMoireFilter(
    val enabled: Boolean = false,
    val interpolation: ResizeInterpolationMode = ResizeInterpolationMode.LANCZOS3,
    /** Low-pass Gaussian descreen strength, 0..100. */
    val descreen: Int = 25,
    /** Keep source pixels 1:1 when display size reaches or exceeds source resolution. */
    val dotKeep: Boolean = false,
    val sharpenEnabled: Boolean = true,
    /** USM amount, 0..200 (%). */
    val sharpenAmount: Int = 45,
    /** USM Gaussian radius, 0.3..3.0 px (rounded to 2 decimals). */
    val sharpenRadius: Float = 1.2f,
    /** USM edge-protection threshold, 0..20 (8-bit BT.709 luma delta). */
    val sharpenThreshold: Int = 4,
    /** Gate descreen/USM by downscale ratio r = min(dstW/srcW, dstH/srcH) to protect near-1:1 pages. */
    val scaleAdaptive: Boolean = true,
) {
    fun sanitize(): ReaderAntiMoireFilter = ReaderAntiMoireFilter(
        enabled = enabled,
        interpolation = interpolation,
        descreen = descreen.coerceIn(MIN_DESCREEN, MAX_DESCREEN),
        dotKeep = dotKeep,
        sharpenEnabled = sharpenEnabled,
        sharpenAmount = sharpenAmount.coerceIn(MIN_SHARPEN_AMOUNT, MAX_SHARPEN_AMOUNT),
        sharpenRadius = sanitizeDecimalFloat(
            value = sharpenRadius,
            min = MIN_SHARPEN_RADIUS,
            max = MAX_SHARPEN_RADIUS,
            fallback = DEFAULT_SHARPEN_RADIUS,
            decimals = 2,
        ),
        sharpenThreshold = sharpenThreshold.coerceIn(MIN_SHARPEN_THRESHOLD, MAX_SHARPEN_THRESHOLD),
        scaleAdaptive = scaleAdaptive,
    )

    fun signature(): String {
        val s = sanitize()
        if (!s.enabled) return "none"
        val fixedSuffix = if (!s.scaleAdaptive && (s.descreen > 0 || (s.sharpenEnabled && s.sharpenAmount > 0))) ":fixed" else ""
        return "am:${s.interpolation.wireValue}:${s.descreen}:${if (s.dotKeep) 1 else 0}:" +
            "${if (s.sharpenEnabled) 1 else 0}:${s.sharpenAmount}:${formatJsDecimal(s.sharpenRadius)}:${s.sharpenThreshold}$fixedSuffix"
    }

    fun toJson(): JSONObject {
        val s = sanitize()
        return JSONObject()
            .put("enabled", s.enabled)
            .put("interpolation", s.interpolation.wireValue)
            .put("descreen", s.descreen)
            .put("dotKeep", s.dotKeep)
            .put("sharpenEnabled", s.sharpenEnabled)
            .put("sharpenAmount", s.sharpenAmount)
            .put("sharpenRadius", roundedDouble(s.sharpenRadius, 2))
            .put("sharpenThreshold", s.sharpenThreshold)
            .put("scaleAdaptive", s.scaleAdaptive)
    }

    companion object {
        const val MIN_DESCREEN = 0
        const val MAX_DESCREEN = 100
        const val MIN_SHARPEN_AMOUNT = 0
        const val MAX_SHARPEN_AMOUNT = 200
        const val MIN_SHARPEN_RADIUS = 0.3f
        const val MAX_SHARPEN_RADIUS = 3.0f
        const val DEFAULT_SHARPEN_RADIUS = 1.2f
        const val MIN_SHARPEN_THRESHOLD = 0
        const val MAX_SHARPEN_THRESHOLD = 20

        val DEFAULT = ReaderAntiMoireFilter()

        fun fromJson(raw: Any?): ReaderAntiMoireFilter {
            val obj = parseFilterJsonObject(raw) ?: return DEFAULT
            return ReaderAntiMoireFilter(
                enabled = parseBool(obj.opt("enabled"), DEFAULT.enabled),
                interpolation = ResizeInterpolationMode.fromWire(
                    obj.opt("interpolation") as? String,
                    DEFAULT.interpolation,
                ),
                descreen = parseClampedInt(obj.opt("descreen"), MIN_DESCREEN, MAX_DESCREEN, DEFAULT.descreen),
                dotKeep = parseBool(obj.opt("dotKeep"), DEFAULT.dotKeep),
                sharpenEnabled = parseBool(obj.opt("sharpenEnabled"), DEFAULT.sharpenEnabled),
                sharpenAmount = parseClampedInt(
                    obj.opt("sharpenAmount"),
                    MIN_SHARPEN_AMOUNT,
                    MAX_SHARPEN_AMOUNT,
                    DEFAULT.sharpenAmount,
                ),
                sharpenRadius = parseClampedFloat(
                    obj.opt("sharpenRadius"),
                    MIN_SHARPEN_RADIUS,
                    MAX_SHARPEN_RADIUS,
                    DEFAULT.sharpenRadius,
                    decimals = 2,
                ),
                sharpenThreshold = parseClampedInt(
                    obj.opt("sharpenThreshold"),
                    MIN_SHARPEN_THRESHOLD,
                    MAX_SHARPEN_THRESHOLD,
                    DEFAULT.sharpenThreshold,
                ),
                scaleAdaptive = parseBool(obj.opt("scaleAdaptive"), DEFAULT.scaleAdaptive),
            ).sanitize()
        }
    }
}

/**
 * Pure spatial anti-moire specification for `PagerViewer` / `PageResampler` cache keys.
 * Deliberately excludes all color-stage parameters so color tweaks never invalidate
 * cached spatial resampling results. INVARIANT(§6.10)
 */
internal data class SpatialFilterSpec(
    val enabled: Boolean = false,
    val interpolation: ResizeInterpolationMode = ResizeInterpolationMode.LANCZOS3,
    val descreen: Int = 25,
    val dotKeep: Boolean = false,
    val sharpenEnabled: Boolean = true,
    val sharpenAmount: Int = 45,
    val sharpenRadius: Float = 1.2f,
    val sharpenThreshold: Int = 4,
    val scaleAdaptive: Boolean = true,
) {
    val isActive: Boolean get() = enabled

    fun signature(): String = toAntiMoireFilter().signature()

    fun toAntiMoireFilter(): ReaderAntiMoireFilter = ReaderAntiMoireFilter(
        enabled = enabled,
        interpolation = interpolation,
        descreen = descreen,
        dotKeep = dotKeep,
        sharpenEnabled = sharpenEnabled,
        sharpenAmount = sharpenAmount,
        sharpenRadius = sharpenRadius,
        sharpenThreshold = sharpenThreshold,
        scaleAdaptive = scaleAdaptive,
    )

    companion object {
        val DISABLED = SpatialFilterSpec(enabled = false)

        fun from(filter: ReaderAntiMoireFilter): SpatialFilterSpec {
            val s = filter.sanitize()
            return if (!s.enabled) {
                DISABLED
            } else {
                SpatialFilterSpec(
                    enabled = true,
                    interpolation = s.interpolation,
                    descreen = s.descreen,
                    dotKeep = s.dotKeep,
                    sharpenEnabled = s.sharpenEnabled,
                    sharpenAmount = s.sharpenAmount,
                    sharpenRadius = s.sharpenRadius,
                    sharpenThreshold = s.sharpenThreshold,
                    scaleAdaptive = s.scaleAdaptive,
                )
            }
        }

        fun from(filter: ReaderMangaFilter): SpatialFilterSpec = from(filter.antiMoire)
    }
}

/**
 * Shared scale-adaptive anti-moire calculation matching C++ `resolveScaleAdaptiveSpatial`
 * (`spatial_filter_core.cpp`), Web `ReaderFilterTypes.ts`, and Go `internal/einkimg`.
 */
internal data class ScaleAdaptiveSpatialResult(
    val scaleRatio: Double,
    val alpha: Double,
    val effSigma: Double,
    val hasDescreen: Boolean,
    val effUsmAmount: Int,
    val hasUsm: Boolean,
)

internal fun resolveScaleAdaptiveSpatial(
    srcW: Int,
    subH: Double,
    dstW: Int,
    dstH: Int,
    spatialSpec: SpatialFilterSpec,
    overrideScaleRatio: Double = 0.0,
): ScaleAdaptiveSpatialResult {
    val descreen = spatialSpec.descreen.coerceIn(ReaderAntiMoireFilter.MIN_DESCREEN, ReaderAntiMoireFilter.MAX_DESCREEN)
    val sharpenAmount = spatialSpec.sharpenAmount.coerceIn(
        ReaderAntiMoireFilter.MIN_SHARPEN_AMOUNT,
        ReaderAntiMoireFilter.MAX_SHARPEN_AMOUNT,
    )
    val r = if (overrideScaleRatio.isFinite() && overrideScaleRatio > 0.0) {
        overrideScaleRatio
    } else {
        val rx = if (srcW > 0 && dstW > 0) dstW.toDouble() / srcW.toDouble() else 1.0
        val ry = if (subH > 0.0 && dstH > 0) dstH.toDouble() / subH else 1.0
        min(rx, ry)
    }

    if (!spatialSpec.scaleAdaptive) {
        val hasDescreen = descreen > 0
        val effSigma = if (hasDescreen) max(0.3, 0.3 + (descreen / 100.0) * 2.4) else 0.0
        val hasUsm = spatialSpec.sharpenEnabled && sharpenAmount > 0
        val effUsm = if (hasUsm) sharpenAmount else 0
        return ScaleAdaptiveSpatialResult(r, 1.0, effSigma, hasDescreen, effUsm, hasUsm)
    }

    val alpha = when {
        r >= 0.85 -> 0.0
        r <= 0.55 -> 1.0
        else -> (0.85 - r) / 0.30
    }
    var effSigma = 0.0
    var hasDescreen = false
    if (descreen > 0 && alpha > 0.0) {
        val sigmaBase = 0.3 + (descreen / 100.0) * 2.4
        val sigmaDstCap = 0.42 * (sigmaBase / 0.90)
        val cand = min(sigmaBase, (sigmaDstCap * alpha) / max(r, 1e-4))
        if (cand >= 0.30) {
            effSigma = cand
            hasDescreen = true
        }
    }
    var effUsm = 0
    var hasUsm = false
    if (spatialSpec.sharpenEnabled && sharpenAmount > 0 && alpha > 0.0) {
        val rounded = kotlin.math.floor(sharpenAmount.toDouble() * alpha + 0.5).toInt()
        if (rounded > 0) {
            effUsm = rounded
            hasUsm = true
        }
    }
    return ScaleAdaptiveSpatialResult(r, alpha, effSigma, hasDescreen, effUsm, hasUsm)
}

internal data class ReaderLevelFilter(
    val enabled: Boolean = false,
    /** Input black point, 0..95 (%). */
    val black: Int = 0,
    /** Input white point, 5..100 (%), always >= black + 5. */
    val white: Int = 100,
    /** Midtone bias, 5..95 (%). */
    val center: Int = 50,
    /** Output black point, 0..95 (%). */
    val minimum: Int = 0,
    /** Output white point, 5..100 (%), always >= minimum + 1. */
    val maximum: Int = 100,
) {
    fun sanitize(): ReaderLevelFilter {
        var b = black.coerceIn(MIN_BLACK, MAX_BLACK)
        var w = white.coerceIn(MIN_WHITE, MAX_WHITE)
        if (w < b + MIN_INPUT_GAP) w = min(MAX_WHITE, b + MIN_INPUT_GAP)
        if (b > w - MIN_INPUT_GAP) b = max(MIN_BLACK, w - MIN_INPUT_GAP)

        var lo = minimum.coerceIn(MIN_OUTPUT, MAX_OUTPUT_MIN)
        var hi = maximum.coerceIn(MIN_OUTPUT_MAX, MAX_OUTPUT)
        if (hi < lo + MIN_OUTPUT_GAP) hi = min(MAX_OUTPUT, lo + MIN_OUTPUT_GAP)
        if (lo > hi - MIN_OUTPUT_GAP) lo = max(MIN_OUTPUT, hi - MIN_OUTPUT_GAP)

        return ReaderLevelFilter(
            enabled = enabled,
            black = b,
            white = w,
            center = center.coerceIn(MIN_CENTER, MAX_CENTER),
            minimum = lo,
            maximum = hi,
        )
    }

    /** Exact NeeView `LevelEffect.fx` single-channel evaluation matching `ReaderFilterTypes.ts` and `color_lut_core.cpp`. */
    fun evaluateChannel(t: Double): Double {
        val s = sanitize()
        val b = s.black / 100.0
        val w = s.white / 100.0
        val span = max(0.0001, w - b)
        val clamped = clamp01D(if (t.isFinite()) t else 0.0)
        val stretched = clamp01D((clamped - b) / span)
        val biased = computeLevelBias(s.center / 100.0, stretched)
        val lo = s.minimum / 100.0
        val hi = s.maximum / 100.0
        return clamp01D(lo + (hi - lo) * biased)
    }

    /**
     * Exact 256-entry 8-bit Level LUT matching `tests/fixtures/manga-filter-golden.json`
     * and `manga_filter::computeLevelCurveLut256`.
     * Returns identity `[0..255]` when `enabled == false`.
     */
    fun computeLevelCurveLut256(): ByteArray {
        val s = sanitize()
        return ByteArray(256) { i ->
            if (!s.enabled) {
                i.toByte()
            } else {
                val v = s.evaluateChannel(i / 255.0)
                val quantized = when {
                    !(v > 0.0) -> 0
                    v >= 1.0 -> 255
                    else -> (v * 255.0 + 0.5).toInt().coerceIn(0, 255)
                }
                quantized.toByte()
            }
        }
    }

    fun toJson(): JSONObject {
        val s = sanitize()
        return JSONObject()
            .put("enabled", s.enabled)
            .put("black", s.black)
            .put("white", s.white)
            .put("center", s.center)
            .put("minimum", s.minimum)
            .put("maximum", s.maximum)
    }

    companion object {
        const val MIN_BLACK = 0
        const val MAX_BLACK = 95
        const val MIN_WHITE = 5
        const val MAX_WHITE = 100
        const val MIN_INPUT_GAP = 5
        const val MIN_CENTER = 5
        const val MAX_CENTER = 95
        const val MIN_OUTPUT = 0
        const val MAX_OUTPUT_MIN = 95
        const val MIN_OUTPUT_MAX = 5
        const val MAX_OUTPUT = 100
        const val MIN_OUTPUT_GAP = 1

        val DEFAULT = ReaderLevelFilter()

        fun computeLevelBias(p2: Double, t: Double): Double {
            val p = (if (p2.isFinite()) p2 else 0.5).coerceIn(0.05, 0.95)
            val x = clamp01D(if (t.isFinite()) t else 0.0)
            return if (x <= p) {
                (x * (1.0 - p)) / p
            } else {
                ((x - p) * p) / (1.0 - p) + (1.0 - p)
            }
        }

        fun fromJson(raw: Any?): ReaderLevelFilter {
            val obj = parseFilterJsonObject(raw) ?: return DEFAULT
            return ReaderLevelFilter(
                enabled = parseBool(obj.opt("enabled"), DEFAULT.enabled),
                black = parseClampedInt(obj.opt("black"), MIN_BLACK, MAX_BLACK, DEFAULT.black),
                white = parseClampedInt(obj.opt("white"), MIN_WHITE, MAX_WHITE, DEFAULT.white),
                center = parseClampedInt(obj.opt("center"), MIN_CENTER, MAX_CENTER, DEFAULT.center),
                minimum = parseClampedInt(obj.opt("minimum"), MIN_OUTPUT, MAX_OUTPUT_MIN, DEFAULT.minimum),
                maximum = parseClampedInt(obj.opt("maximum"), MIN_OUTPUT_MAX, MAX_OUTPUT, DEFAULT.maximum),
            ).sanitize()
        }
    }
}

internal data class ReaderMonochromeFilter(
    val enabled: Boolean = false,
    /** Blend amount, 0..100. */
    val intensity: Int = 100,
    /** BT.709 luminance tint color, `#rrggbb`. */
    val tintColor: String = "#ffffff",
) {
    fun sanitize(): ReaderMonochromeFilter = ReaderMonochromeFilter(
        enabled = enabled,
        intensity = intensity.coerceIn(MIN_INTENSITY, MAX_INTENSITY),
        tintColor = normalizeHexColor(tintColor, DEFAULT.tintColor),
    )

    fun tintColorRgb(): Int = parseHexRgb24(sanitize().tintColor, 0xFFFFFF)

    fun toJson(): JSONObject {
        val s = sanitize()
        return JSONObject()
            .put("enabled", s.enabled)
            .put("intensity", s.intensity)
            .put("tintColor", s.tintColor)
    }

    companion object {
        const val MIN_INTENSITY = 0
        const val MAX_INTENSITY = 100

        val DEFAULT = ReaderMonochromeFilter()

        fun fromJson(raw: Any?): ReaderMonochromeFilter {
            val obj = parseFilterJsonObject(raw) ?: return DEFAULT
            return ReaderMonochromeFilter(
                enabled = parseBool(obj.opt("enabled"), DEFAULT.enabled),
                intensity = parseClampedInt(obj.opt("intensity"), MIN_INTENSITY, MAX_INTENSITY, DEFAULT.intensity),
                tintColor = normalizeHexColor(obj.opt("tintColor"), DEFAULT.tintColor),
            ).sanitize()
        }
    }
}

internal data class ReaderColorToneFilter(
    val enabled: Boolean = false,
    val darkColor: String = "#1c1917",
    val lightColor: String = "#f3ead8",
    /** 0..100. */
    val toneAmount: Int = 60,
    /** 0..100. */
    val desaturation: Int = 80,
) {
    fun sanitize(): ReaderColorToneFilter = ReaderColorToneFilter(
        enabled = enabled,
        darkColor = normalizeHexColor(darkColor, DEFAULT.darkColor),
        lightColor = normalizeHexColor(lightColor, DEFAULT.lightColor),
        toneAmount = toneAmount.coerceIn(MIN_PERCENT, MAX_PERCENT),
        desaturation = desaturation.coerceIn(MIN_PERCENT, MAX_PERCENT),
    )

    fun darkColorRgb(): Int = parseHexRgb24(sanitize().darkColor, 0x1C1917)

    fun lightColorRgb(): Int = parseHexRgb24(sanitize().lightColor, 0xF3EAD8)

    fun toJson(): JSONObject {
        val s = sanitize()
        return JSONObject()
            .put("enabled", s.enabled)
            .put("darkColor", s.darkColor)
            .put("lightColor", s.lightColor)
            .put("toneAmount", s.toneAmount)
            .put("desaturation", s.desaturation)
    }

    companion object {
        const val MIN_PERCENT = 0
        const val MAX_PERCENT = 100

        val DEFAULT = ReaderColorToneFilter()

        fun fromJson(raw: Any?): ReaderColorToneFilter {
            val obj = parseFilterJsonObject(raw) ?: return DEFAULT
            return ReaderColorToneFilter(
                enabled = parseBool(obj.opt("enabled"), DEFAULT.enabled),
                darkColor = normalizeHexColor(obj.opt("darkColor"), DEFAULT.darkColor),
                lightColor = normalizeHexColor(obj.opt("lightColor"), DEFAULT.lightColor),
                toneAmount = parseClampedInt(obj.opt("toneAmount"), MIN_PERCENT, MAX_PERCENT, DEFAULT.toneAmount),
                desaturation = parseClampedInt(obj.opt("desaturation"), MIN_PERCENT, MAX_PERCENT, DEFAULT.desaturation),
            ).sanitize()
        }
    }
}

internal data class ReaderHsvFilter(
    val enabled: Boolean = false,
    /** -180..180 degrees. */
    val hue: Int = 0,
    /** -100..100. */
    val saturation: Int = 0,
    /** -100..100. */
    val value: Int = 0,
) {
    fun sanitize(): ReaderHsvFilter = ReaderHsvFilter(
        enabled = enabled,
        hue = hue.coerceIn(MIN_HUE, MAX_HUE),
        saturation = saturation.coerceIn(MIN_DELTA, MAX_DELTA),
        value = value.coerceIn(MIN_DELTA, MAX_DELTA),
    )

    fun toJson(): JSONObject {
        val s = sanitize()
        return JSONObject()
            .put("enabled", s.enabled)
            .put("hue", s.hue)
            .put("saturation", s.saturation)
            .put("value", s.value)
    }

    companion object {
        const val MIN_HUE = -180
        const val MAX_HUE = 180
        const val MIN_DELTA = -100
        const val MAX_DELTA = 100

        val DEFAULT = ReaderHsvFilter()

        fun fromJson(raw: Any?): ReaderHsvFilter {
            val obj = parseFilterJsonObject(raw) ?: return DEFAULT
            return ReaderHsvFilter(
                enabled = parseBool(obj.opt("enabled"), DEFAULT.enabled),
                hue = parseClampedInt(obj.opt("hue"), MIN_HUE, MAX_HUE, DEFAULT.hue),
                saturation = parseClampedInt(obj.opt("saturation"), MIN_DELTA, MAX_DELTA, DEFAULT.saturation),
                value = parseClampedInt(obj.opt("value"), MIN_DELTA, MAX_DELTA, DEFAULT.value),
            ).sanitize()
        }
    }
}

internal data class ReaderColorSelectFilter(
    val enabled: Boolean = false,
    /** 0..360 degrees. */
    val hue: Int = 15,
    /** 0..100 (% of hue wheel). */
    val range: Int = 10,
    /** 1..20 falloff curve (represents 0.01..0.20 after mandatory `/ 100.0`). */
    val curve: Int = 10,
) {
    fun sanitize(): ReaderColorSelectFilter = ReaderColorSelectFilter(
        enabled = enabled,
        hue = hue.coerceIn(MIN_HUE, MAX_HUE),
        range = range.coerceIn(MIN_RANGE, MAX_RANGE),
        curve = curve.coerceIn(MIN_CURVE, MAX_CURVE),
    )

    fun toJson(): JSONObject {
        val s = sanitize()
        return JSONObject()
            .put("enabled", s.enabled)
            .put("hue", s.hue)
            .put("range", s.range)
            .put("curve", s.curve)
    }

    companion object {
        const val MIN_HUE = 0
        const val MAX_HUE = 360
        const val MIN_RANGE = 0
        const val MAX_RANGE = 100
        const val MIN_CURVE = 1
        const val MAX_CURVE = 20

        val DEFAULT = ReaderColorSelectFilter()

        fun fromJson(raw: Any?): ReaderColorSelectFilter {
            val obj = parseFilterJsonObject(raw) ?: return DEFAULT
            return ReaderColorSelectFilter(
                enabled = parseBool(obj.opt("enabled"), DEFAULT.enabled),
                hue = parseClampedInt(obj.opt("hue"), MIN_HUE, MAX_HUE, DEFAULT.hue),
                range = parseClampedInt(obj.opt("range"), MIN_RANGE, MAX_RANGE, DEFAULT.range),
                curve = parseClampedInt(obj.opt("curve"), MIN_CURVE, MAX_CURVE, DEFAULT.curve),
            ).sanitize()
        }
    }
}

/**
 * Full NeeView-compatible manga filter stack aligned 1:1 with `web/reader/host/ReaderFilterTypes.ts`
 * and `tests/fixtures/manga-filter-golden.json`.
 */
internal data class ReaderMangaFilter(
    val antiMoire: ReaderAntiMoireFilter = ReaderAntiMoireFilter.DEFAULT,
    val level: ReaderLevelFilter = ReaderLevelFilter.DEFAULT,
    val monochrome: ReaderMonochromeFilter = ReaderMonochromeFilter.DEFAULT,
    val colorTone: ReaderColorToneFilter = ReaderColorToneFilter.DEFAULT,
    val hsv: ReaderHsvFilter = ReaderHsvFilter.DEFAULT,
    val colorSelect: ReaderColorSelectFilter = ReaderColorSelectFilter.DEFAULT,
) {
    fun sanitize(): ReaderMangaFilter = ReaderMangaFilter(
        antiMoire = antiMoire.sanitize(),
        level = level.sanitize(),
        monochrome = monochrome.sanitize(),
        colorTone = colorTone.sanitize(),
        hsv = hsv.sanitize(),
        colorSelect = colorSelect.sanitize(),
    )

    fun hasActiveSpatialFilter(): Boolean = antiMoire.enabled

    fun hasActiveColorFilter(): Boolean =
        level.enabled || monochrome.enabled || colorTone.enabled || hsv.enabled || colorSelect.enabled

    fun hasActiveFilter(): Boolean = hasActiveSpatialFilter() || hasActiveColorFilter()

    fun spatialSpec(): SpatialFilterSpec = SpatialFilterSpec.from(antiMoire)

    fun spatialSignature(): String = antiMoire.signature()

    fun colorSignature(): String {
        val s = sanitize()
        val parts = ArrayList<String>(5)
        if (s.level.enabled) {
            val l = s.level
            parts.add("lv:${l.black}:${l.white}:${l.center}:${l.minimum}:${l.maximum}")
        }
        if (s.monochrome.enabled) {
            val m = s.monochrome
            parts.add("mono:${m.intensity}:${m.tintColor}")
        }
        if (s.colorTone.enabled) {
            val c = s.colorTone
            parts.add("tone:${c.darkColor}:${c.lightColor}:${c.toneAmount}:${c.desaturation}")
        }
        if (s.hsv.enabled) {
            val h = s.hsv
            parts.add("hsv:${h.hue}:${h.saturation}:${h.value}")
        }
        if (s.colorSelect.enabled) {
            val cs = s.colorSelect
            parts.add("sel:${cs.hue}:${cs.range}:${cs.curve}")
        }
        return if (parts.isEmpty()) "none" else parts.joinToString("|")
    }

    /** Full filter signature matching `getMangaFilterSignature()` in `ReaderFilterTypes.ts`. */
    fun signature(): String {
        val spatial = spatialSignature()
        val color = colorSignature()
        return when {
            spatial == "none" && color == "none" -> "none"
            spatial == "none" -> color
            color == "none" -> spatial
            else -> "$spatial|$color"
        }
    }

    fun toJson(): JSONObject {
        val s = sanitize()
        return JSONObject()
            .put("antiMoire", s.antiMoire.toJson())
            .put("level", s.level.toJson())
            .put("monochrome", s.monochrome.toJson())
            .put("colorTone", s.colorTone.toJson())
            .put("hsv", s.hsv.toJson())
            .put("colorSelect", s.colorSelect.toJson())
    }

    companion object {
        val DEFAULT = ReaderMangaFilter()

        fun fromJson(raw: Any?): ReaderMangaFilter = fromJsonOrNull(raw) ?: DEFAULT

        fun fromJsonOrNull(raw: Any?): ReaderMangaFilter? {
            val obj = parseFilterJsonObject(raw) ?: return null
            return ReaderMangaFilter(
                antiMoire = ReaderAntiMoireFilter.fromJson(obj.opt("antiMoire")),
                level = ReaderLevelFilter.fromJson(obj.opt("level")),
                monochrome = ReaderMonochromeFilter.fromJson(obj.opt("monochrome")),
                colorTone = ReaderColorToneFilter.fromJson(obj.opt("colorTone")),
                hsv = ReaderHsvFilter.fromJson(obj.opt("hsv")),
                colorSelect = ReaderColorSelectFilter.fromJson(obj.opt("colorSelect")),
            ).sanitize()
        }
    }
}

private val ANTI_MOIRE_CLEAR = ReaderAntiMoireFilter(
    enabled = true,
    interpolation = ResizeInterpolationMode.LANCZOS3,
    descreen = 25,
    dotKeep = false,
    sharpenEnabled = true,
    sharpenAmount = 45,
    sharpenRadius = 1.2f,
    sharpenThreshold = 4,
)

private val LIGHT_ANTI_MOIRE = ReaderAntiMoireFilter(
    enabled = true,
    interpolation = ResizeInterpolationMode.LANCZOS3,
    descreen = 18,
    dotKeep = false,
    sharpenEnabled = true,
    sharpenAmount = 28,
    sharpenRadius = 1.1f,
    sharpenThreshold = 5,
)

/**
 * Built-in presets aligned 1:1 with `MANGA_FILTER_PRESETS` in `ReaderFilterTypes.ts`,
 * plus the e-ink-only `EINK_CLEAN_CONTRAST` quick preset.
 */
internal enum class MangaFilterPresetId(
    val wireId: String,
    val label: String,
    val description: String?,
    val einkOnly: Boolean,
    val filter: ReaderMangaFilter,
) {
    RESET(
        wireId = "reset",
        label = "原图关闭",
        description = null,
        einkOnly = false,
        filter = ReaderMangaFilter.DEFAULT,
    ),
    PURE_ANTI_MOIRE(
        wireId = "pureAntiMoire",
        label = "纯净抗撞网",
        description = "面向高清数字原稿：仅做 Mitchell 抗撞网缩放，不模糊、不锐化、不改色",
        einkOnly = false,
        filter = ReaderMangaFilter(
            antiMoire = ReaderAntiMoireFilter(
                enabled = true,
                interpolation = ResizeInterpolationMode.MITCHELL,
                descreen = 0,
                dotKeep = false,
                sharpenEnabled = false,
                sharpenAmount = 45,
                sharpenRadius = 1.2f,
                sharpenThreshold = 4,
            ),
        ),
    ),
    ANTI_MOIRE(
        wireId = "antiMoire",
        label = "抗撞网清晰",
        description = null,
        einkOnly = false,
        filter = ReaderMangaFilter(
            antiMoire = ANTI_MOIRE_CLEAR,
        ),
    ),
    STRONG_DESCREEN(
        wireId = "strongDescreen",
        label = "强力去网",
        description = null,
        einkOnly = false,
        filter = ReaderMangaFilter(
            antiMoire = ReaderAntiMoireFilter(
                enabled = true,
                interpolation = ResizeInterpolationMode.MITCHELL,
                descreen = 55,
                dotKeep = false,
                sharpenEnabled = true,
                sharpenAmount = 35,
                sharpenRadius = 1.4f,
                sharpenThreshold = 6,
                scaleAdaptive = false,
            ),
            level = ReaderLevelFilter(
                enabled = true,
                black = 4,
                white = 96,
                center = 50,
                minimum = 0,
                maximum = 100,
            ),
        ),
    ),
    BW_CLEAN(
        wireId = "bwClean",
        label = "黑白漫提纯",
        description = null,
        einkOnly = false,
        filter = ReaderMangaFilter(
            antiMoire = ANTI_MOIRE_CLEAR,
            level = ReaderLevelFilter(
                enabled = true,
                black = 10,
                white = 90,
                center = 50,
                minimum = 0,
                maximum = 100,
            ),
            monochrome = ReaderMonochromeFilter(
                enabled = true,
                intensity = 100,
                tintColor = "#ffffff",
            ),
        ),
    ),
    WARM_PAPER(
        wireId = "warmPaper",
        label = "护眼暖纸",
        description = null,
        einkOnly = false,
        filter = ReaderMangaFilter(
            antiMoire = LIGHT_ANTI_MOIRE,
            colorTone = ReaderColorToneFilter(
                enabled = true,
                darkColor = "#1f1b16",
                lightColor = "#f2ead9",
                toneAmount = 55,
                desaturation = 85,
            ),
        ),
    ),
    NIGHT_SOFT(
        wireId = "nightSoft",
        label = "暗夜柔光",
        description = null,
        einkOnly = false,
        filter = ReaderMangaFilter(
            antiMoire = LIGHT_ANTI_MOIRE,
            level = ReaderLevelFilter(
                enabled = true,
                black = 0,
                white = 100,
                center = 48,
                minimum = 4,
                maximum = 84,
            ),
        ),
    ),
    EINK_CLEAN_CONTRAST(
        wireId = "einkCleanContrast",
        label = "墨水屏净底强对比",
        description = "专为墨水屏优化：提纯白底黑墨对比度，关闭去网纹与锐化以省电快速刷新",
        einkOnly = true,
        filter = ReaderMangaFilter(
            antiMoire = ReaderAntiMoireFilter(
                enabled = false,
                interpolation = ResizeInterpolationMode.LANCZOS3,
                descreen = 0,
                dotKeep = false,
                sharpenEnabled = false,
                sharpenAmount = 45,
                sharpenRadius = 1.2f,
                sharpenThreshold = 4,
            ),
            level = ReaderLevelFilter(
                enabled = true,
                black = 12,
                white = 88,
                center = 46,
                minimum = 0,
                maximum = 100,
            ),
        ),
    ),
    ;

    companion object {
        val standardPresets: List<MangaFilterPresetId> = entries.filter { !it.einkOnly }

        fun presetsFor(einkMode: Boolean): List<MangaFilterPresetId> =
            if (einkMode) entries.toList() else standardPresets

        fun fromWireId(raw: String?): MangaFilterPresetId? {
            if (raw.isNullOrBlank()) return null
            val trimmed = raw.trim()
            return entries.find { it.wireId == trimmed || it.name == trimmed }
        }

        fun match(filter: ReaderMangaFilter, includeEink: Boolean = false): MangaFilterPresetId? {
            val sig = filter.signature()
            val candidates = if (includeEink) entries else standardPresets
            return candidates.find { it.filter.signature() == sig }
        }
    }
}

/**
 * Lossless migration from pre-v4.3 [DownsampleFilter] to [ReaderAntiMoireFilter].
 * Active legacy filters preserve exact pure resampling semantics (`descreen = 0`,
 * `sharpenEnabled = false`, `dotKeep = false`).
 */
internal fun migrateLegacyDownsampleFilter(filter: DownsampleFilter): ReaderAntiMoireFilter = when (filter) {
    DownsampleFilter.OFF -> ReaderAntiMoireFilter.DEFAULT.copy(enabled = false)
    DownsampleFilter.MITCHELL -> ReaderAntiMoireFilter(
        enabled = true,
        interpolation = ResizeInterpolationMode.MITCHELL,
        descreen = 0,
        dotKeep = false,
        sharpenEnabled = false,
    )
    DownsampleFilter.AREA -> ReaderAntiMoireFilter(
        enabled = true,
        interpolation = ResizeInterpolationMode.AREA,
        descreen = 0,
        dotKeep = false,
        sharpenEnabled = false,
    )
    DownsampleFilter.CATMULL_ROM -> ReaderAntiMoireFilter(
        enabled = true,
        interpolation = ResizeInterpolationMode.BICUBIC,
        descreen = 0,
        dotKeep = false,
        sharpenEnabled = false,
    )
    DownsampleFilter.LANCZOS3 -> ReaderAntiMoireFilter(
        enabled = true,
        interpolation = ResizeInterpolationMode.LANCZOS3,
        descreen = 0,
        dotKeep = false,
        sharpenEnabled = false,
    )
}

private val HEX_COLOR_REGEX = Regex("^#[0-9a-fA-F]{6}$")

internal fun parseFilterJsonObject(raw: Any?): JSONObject? = when (raw) {
    is JSONObject -> raw
    is String -> raw.trim().takeIf { it.startsWith("{") }?.let {
        runCatching { JSONObject(it) }.getOrNull()
    }
    else -> null
}

private fun parseBool(raw: Any?, fallback: Boolean): Boolean = raw as? Boolean ?: fallback

private fun parseFiniteDouble(raw: Any?): Double? {
    val parsed = when (raw) {
        is Number -> raw.toDouble()
        is String -> raw.trim().takeIf { it.isNotEmpty() }?.toDoubleOrNull()
        else -> null
    }
    return parsed?.takeIf { it.isFinite() }
}

private fun parseClampedInt(raw: Any?, min: Int, max: Int, fallback: Int): Int {
    val numeric = parseFiniteDouble(raw) ?: return fallback
    val clamped = numeric.coerceIn(min.toDouble(), max.toDouble())
    return clamped.roundToInt().coerceIn(min, max)
}

private fun parseClampedFloat(raw: Any?, min: Float, max: Float, fallback: Float, decimals: Int): Float {
    val numeric = parseFiniteDouble(raw) ?: return fallback
    return sanitizeDecimalFloat(numeric.toFloat(), min, max, fallback, decimals)
}

internal fun sanitizeDecimalFloat(value: Float, min: Float, max: Float, fallback: Float, decimals: Int): Float {
    if (!value.isFinite()) return fallback
    val clamped = value.coerceIn(min, max)
    if (decimals <= 0) return clamped.roundToInt().toFloat().coerceIn(min, max)
    val factor = 10.0.pow(decimals)
    return ((clamped.toDouble() * factor).roundToInt() / factor).toFloat().coerceIn(min, max)
}

internal fun roundedDouble(value: Float, decimals: Int): Double {
    val factor = 10.0.pow(decimals)
    return (value.toDouble() * factor).roundToInt() / factor
}

internal fun formatJsDecimal(value: Float, maxDecimals: Int = 2): String {
    if (!value.isFinite()) return "0"
    val factorInt = 10.0.pow(maxDecimals).toInt()
    val scaled = (value.toDouble() * factorInt).roundToInt()
    if (scaled % factorInt == 0) {
        return (scaled / factorInt).toString()
    }
    val rounded = scaled.toDouble() / factorInt
    return String.format(Locale.ROOT, "%.${maxDecimals}f", rounded).trimEnd('0').trimEnd('.')
}

private fun normalizeHexColor(raw: Any?, fallback: String): String {
    val text = raw as? String ?: return fallback
    return if (HEX_COLOR_REGEX.matches(text)) text.lowercase(Locale.ROOT) else fallback
}

private fun parseHexRgb24(hex: String, fallback: Int): Int {
    if (!HEX_COLOR_REGEX.matches(hex)) return fallback
    return hex.substring(1).toIntOrNull(16) ?: fallback
}

private fun clamp01D(v: Double): Double = v.coerceIn(0.0, 1.0)
