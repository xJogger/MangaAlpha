// INVARIANT(§6.12)
package io.github.xjogger.fakekomga115.reader.model

import android.content.Context
import android.graphics.Rect
import android.graphics.RectF
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.data.PageSize
import org.json.JSONArray
import org.json.JSONObject
import java.nio.charset.StandardCharsets
import java.security.MessageDigest
import java.util.Locale
import kotlin.math.abs

/**
 * Shared preference coordinates for e-ink shell state read by both `src/eink` and `src/main`
 * (without coupling `src/main` to flavor-only `src/eink` classes).
 */
internal const val EINK_SHELF_PREFS_NAME = "eink_shelf_prefs"
internal const val EINK_SHELF_KEY_DARK_MODE = "dark_mode"
internal const val EINK_SHELF_KEY_OFFLOAD_CONFIG = "eink_offload_config"

internal fun readEinkDarkModePref(context: Context): Boolean {
    val appCtx = context.applicationContext ?: context
    return appCtx.getSharedPreferences(EINK_SHELF_PREFS_NAME, Context.MODE_PRIVATE)
        .getBoolean(EINK_SHELF_KEY_DARK_MODE, false)
}

internal fun readEinkOffloadConfigPref(context: Context): EinkOffloadConfig {
    val appCtx = context.applicationContext ?: context
    val raw = appCtx.getSharedPreferences(EINK_SHELF_PREFS_NAME, Context.MODE_PRIVATE)
        .getString(EINK_SHELF_KEY_OFFLOAD_CONFIG, null)
    return EinkOffloadConfig.fromJsonOrNull(raw) ?: EinkOffloadConfig.DEFAULT
}

internal fun writeEinkOffloadConfigPref(context: Context, config: EinkOffloadConfig) {
    val appCtx = context.applicationContext ?: context
    appCtx.getSharedPreferences(EINK_SHELF_PREFS_NAME, Context.MODE_PRIVATE)
        .edit()
        .putString(EINK_SHELF_KEY_OFFLOAD_CONFIG, config.sanitize().toJson().toString())
        .apply()
}

/**
 * Server capability descriptor for `capabilities.eink_offload_v1` returned by
 * `GET /admin/api/auth/status` when authenticated (Frozen Contract v1.2 §1).
 */
internal data class EinkOffloadCapabilities(
    val enabled: Boolean = false,
    val version: Int = 0,
    val endpoints: List<String> = emptyList(),
    val presets: List<String> = emptyList(),
    val ops: List<String> = emptyList(),
    val appliedOpsTokens: List<String> = emptyList(),
    val resamplers: List<String> = emptyList(),
    val dithers: List<String> = emptyList(),
    val formats: List<String> = emptyList(),
    val maxEdge: Int = DEFAULT_MAX_EDGE,
    val maxPixels: Long = DEFAULT_MAX_PIXELS,
) {
    val isSupportedAndEnabled: Boolean
        get() = enabled && version >= 1

    fun supportsPreset(preset: EinkOffloadPreset): Boolean =
        presets.isEmpty() || presets.any { it.equals(preset.wireValue, ignoreCase = true) }

    fun supportsResampler(resampler: EinkOffloadResampler): Boolean =
        resamplers.isEmpty() || resamplers.any { it.equals(resampler.wireValue, ignoreCase = true) }

    fun supportsDither(dither: EinkOffloadDither): Boolean =
        dithers.isEmpty() || dithers.any { it.equals(dither.wireValue, ignoreCase = true) }

    companion object {
        const val MIN_EDGE = 64
        const val DEFAULT_MAX_EDGE = 3200
        const val DEFAULT_MAX_PIXELS = 40_000_000L

        fun fromJson(obj: JSONObject?): EinkOffloadCapabilities? {
            if (obj == null) return null
            val version = obj.optInt("version", 0)
            val maxEdge = obj.optInt("max_edge", DEFAULT_MAX_EDGE).coerceIn(MIN_EDGE, DEFAULT_MAX_EDGE)
            val maxPixels = obj.optLong("max_pixels", DEFAULT_MAX_PIXELS).coerceAtLeast(1L)
            return EinkOffloadCapabilities(
                enabled = obj.optBoolean("enabled", false),
                version = version,
                endpoints = parseStringArray(obj.optJSONArray("endpoints")),
                presets = parseStringArray(obj.optJSONArray("presets")),
                ops = parseStringArray(obj.optJSONArray("ops")),
                appliedOpsTokens = parseStringArray(obj.optJSONArray("applied_ops_tokens")),
                resamplers = parseStringArray(obj.optJSONArray("resamplers")),
                dithers = parseStringArray(obj.optJSONArray("dithers")),
                formats = parseStringArray(obj.optJSONArray("formats")),
                maxEdge = maxEdge,
                maxPixels = maxPixels,
            )
        }

        fun fromAuthStatusJson(root: JSONObject?): EinkOffloadCapabilities? {
            if (root == null || !root.optBoolean("authenticated", false)) return null
            val capabilities = root.optJSONObject("capabilities") ?: return null
            return fromJson(capabilities.optJSONObject("eink_offload_v1"))
        }
    }
}

internal data class ServerAuthCapabilities(
    val authenticated: Boolean = false,
    val koreaderSettings: Boolean = false,
    val einkOffload: EinkOffloadCapabilities? = null,
) {
    companion object {
        val UNSUPPORTED = ServerAuthCapabilities()

        fun fromAuthStatusJson(root: JSONObject?): ServerAuthCapabilities {
            if (root == null || !root.optBoolean("authenticated", false)) return UNSUPPORTED
            val caps = root.optJSONObject("capabilities")
                ?: return ServerAuthCapabilities(authenticated = true)
            return ServerAuthCapabilities(
                authenticated = true,
                koreaderSettings = caps.optBoolean("koreader_settings", false),
                einkOffload = EinkOffloadCapabilities.fromJson(caps.optJSONObject("eink_offload_v1")),
            )
        }
    }
}

internal enum class EinkOffloadAvailability(val canUse: Boolean) {
    AVAILABLE(true),
    SERVER_UNSUPPORTED(false),
    DISABLED_BY_ADMIN(false),
    ;

    fun statusDescription(capabilities: EinkOffloadCapabilities?): String = when (this) {
        AVAILABLE -> {
            val ver = capabilities?.version?.takeIf { it >= 1 } ?: 1
            val edge = capabilities?.maxEdge ?: EinkOffloadCapabilities.DEFAULT_MAX_EDGE
            "服务端已开启实时算力卸载（v$ver，最大边长 ${edge}px），由服务器完成切白边、抗摩尔纹、色阶与抖动。"
        }
        SERVER_UNSUPPORTED ->
            "当前服务器版本不支持实时算力卸载（需 MangaAlpha v4.9.0+），已自动回落本机渲染，不会发送卸载请求。"
        DISABLED_BY_ADMIN ->
            "服务端管理员已在后台关闭实时算力卸载总开关，已自动回落本机渲染，不会发送卸载请求。"
    }
}

internal fun resolveEinkOffloadAvailability(capabilities: EinkOffloadCapabilities?): EinkOffloadAvailability =
    when {
        capabilities == null || capabilities.version < 1 -> EinkOffloadAvailability.SERVER_UNSUPPORTED
        !capabilities.enabled -> EinkOffloadAvailability.DISABLED_BY_ADMIN
        else -> EinkOffloadAvailability.AVAILABLE
    }

internal enum class EinkOffloadResampler(val wireValue: String, val label: String) {
    CATMULLROM("catmullrom", "Catmull-Rom"),
    MITCHELL("mitchell", "Mitchell"),
    LANCZOS3("lanczos3", "Lanczos3"),
    AREA("area", "区域平均"),
    ;

    companion object {
        fun fromWireOrNull(raw: String?): EinkOffloadResampler? {
            val normalized = raw?.trim()?.lowercase(Locale.ROOT) ?: return null
            if (normalized.isEmpty()) return null
            return entries.firstOrNull { it.wireValue == normalized || it.name.lowercase(Locale.ROOT) == normalized }
        }
    }
}

internal enum class EinkOffloadDither(val wireValue: String, val label: String) {
    NONE("none", "关闭"),
    FLOYD16("floyd16", "Floyd 16 级"),
    BAYER16("bayer16", "Bayer 16 级"),
    ;

    companion object {
        fun fromWireOrNull(raw: String?): EinkOffloadDither? {
            val normalized = raw?.trim()?.lowercase(Locale.ROOT) ?: return null
            if (normalized.isEmpty()) return null
            return entries.firstOrNull { it.wireValue == normalized || it.name.lowercase(Locale.ROOT) == normalized }
        }
    }
}

internal enum class EinkOffloadFit(val wireValue: String) {
    CONTAIN("contain"),
    WIDTH("width"),
    HEIGHT("height"),
    ORIGINAL("original"),
    ;

    companion object {
        fun fromWire(raw: String?, fallback: EinkOffloadFit = CONTAIN): EinkOffloadFit {
            val normalized = raw?.trim()?.lowercase(Locale.ROOT) ?: return fallback
            return entries.firstOrNull { it.wireValue == normalized } ?: fallback
        }
    }
}

internal enum class EinkOffloadPart(val wireValue: String) {
    FULL("full"),
    LEFT("left"),
    RIGHT("right"),
    ;

    companion object {
        fun fromPageHalf(half: PageHalf): EinkOffloadPart = when (half) {
            PageHalf.FULL -> FULL
            PageHalf.LEFT -> LEFT
            PageHalf.RIGHT -> RIGHT
        }
    }
}

/**
 * Three one-click presets + explicit `custom` mode matching Frozen Contract v1.2 §3.3 (Decision Q1A).
 */
internal enum class EinkOffloadPreset(
    val wireValue: String,
    val label: String,
    val description: String,
    val defaultCrop: Boolean,
    val defaultDescreen: Int,
    val defaultResample: EinkOffloadResampler,
    val defaultUsm: Int,
    val defaultAutoLevels: Boolean,
    val defaultDither: EinkOffloadDither,
    val defaultQuality: Int,
) {
    BALANCED(
        wireValue = "balanced",
        label = "均衡清晰",
        description = "黑白/彩墨通用：省流兼顾清晰与轻抗摩尔纹（JPEG q=85）",
        defaultCrop = true,
        defaultDescreen = 20,
        defaultResample = EinkOffloadResampler.CATMULLROM,
        defaultUsm = 25,
        defaultAutoLevels = true,
        defaultDither = EinkOffloadDither.NONE,
        defaultQuality = 85,
    ),
    CRISP_BW(
        wireValue = "crisp_bw",
        label = "网点极致锐利",
        description = "日漫网点极致抗撞网：Lanczos3 + Floyd 16 级无损灰度 PNG",
        defaultCrop = true,
        defaultDescreen = 40,
        defaultResample = EinkOffloadResampler.LANCZOS3,
        defaultUsm = 35,
        defaultAutoLevels = true,
        defaultDither = EinkOffloadDither.FLOYD16,
        defaultQuality = 85,
    ),
    FAST(
        wireValue = "fast",
        label = "纯省电极速",
        description = "弱性能 NAS 极速省电模式：仅切白边、缩放与温和自动色阶",
        defaultCrop = true,
        defaultDescreen = 0,
        defaultResample = EinkOffloadResampler.CATMULLROM,
        defaultUsm = 0,
        defaultAutoLevels = true,
        defaultDither = EinkOffloadDither.NONE,
        defaultQuality = 82,
    ),
    CUSTOM(
        wireValue = "custom",
        label = "自定义",
        description = "完全按高级微调参数逐项控制",
        defaultCrop = false,
        defaultDescreen = 0,
        defaultResample = EinkOffloadResampler.CATMULLROM,
        defaultUsm = 0,
        defaultAutoLevels = false,
        defaultDither = EinkOffloadDither.NONE,
        defaultQuality = 85,
    ),
    ;

    companion object {
        val quickPresets: List<EinkOffloadPreset> = listOf(BALANCED, CRISP_BW, FAST)

        fun fromWire(raw: String?, fallback: EinkOffloadPreset = BALANCED): EinkOffloadPreset {
            val normalized = raw?.trim()?.lowercase(Locale.ROOT) ?: return fallback
            if (normalized.isEmpty()) return fallback
            return entries.firstOrNull {
                it.wireValue == normalized || it.name.lowercase(Locale.ROOT) == normalized
            } ?: fallback
        }
    }
}

/**
 * Client-side configuration for `eink_offload_v1` (Decision C1 + Q1A).
 * Default is strictly `enabled = false` (explicit opt-in).
 */
internal data class EinkOffloadConfig(
    val enabled: Boolean = false,
    val preset: EinkOffloadPreset = EinkOffloadPreset.BALANCED,
    /** Optional Gaussian descreen override (0..100); null inherits preset default. */
    val descreen: Int? = null,
    /** Optional resampling kernel override (`catmullrom|mitchell|lanczos3|area`); null inherits preset default. */
    val resample: String? = null,
    /** Optional USM sharpen strength override (0..200); null inherits preset default. */
    val usm: Int? = null,
    /** Optional 16-level dither override (`none|floyd16|bayer16`); null inherits preset default. Ignored when `gray == false`. */
    val dither: String? = null,
    /** `true` = 8-bit grayscale B&W e-ink (default); `false` = color Kaleido e-ink. */
    val gray: Boolean = true,
    /** Color Kaleido anti-rainbow filter; effective only when `gray == false`. */
    val antiRainbow: Boolean = false,
) {
    val effectiveAntiRainbow: Boolean
        get() = !gray && antiRainbow

    fun effectiveDescreen(): Int = descreen?.coerceIn(MIN_DESCREEN, MAX_DESCREEN) ?: preset.defaultDescreen

    fun effectiveResampler(): EinkOffloadResampler =
        EinkOffloadResampler.fromWireOrNull(resample) ?: preset.defaultResample

    fun effectiveUsm(): Int = usm?.coerceIn(MIN_USM, MAX_USM) ?: preset.defaultUsm

    fun effectiveDither(): EinkOffloadDither =
        if (!gray) EinkOffloadDither.NONE
        else (EinkOffloadDither.fromWireOrNull(dither) ?: preset.defaultDither)

    fun hasAdvancedOverrides(): Boolean =
        descreen != null || resample != null || usm != null || dither != null

    fun clearAdvancedOverrides(): EinkOffloadConfig = copy(
        descreen = null,
        resample = null,
        usm = null,
        dither = null,
    )

    fun sanitize(): EinkOffloadConfig {
        val cleanDescreen = descreen?.coerceIn(MIN_DESCREEN, MAX_DESCREEN)
        val cleanResample = EinkOffloadResampler.fromWireOrNull(resample)?.wireValue
        val cleanUsm = usm?.coerceIn(MIN_USM, MAX_USM)
        val cleanDither = EinkOffloadDither.fromWireOrNull(dither)?.wireValue
        return EinkOffloadConfig(
            enabled = enabled,
            preset = preset,
            descreen = cleanDescreen,
            resample = cleanResample,
            usm = cleanUsm,
            dither = cleanDither,
            gray = gray,
            antiRainbow = !gray && antiRainbow,
        )
    }

    fun toJson(): JSONObject {
        val s = sanitize()
        return JSONObject().apply {
            put("enabled", s.enabled)
            put("preset", s.preset.wireValue)
            if (s.descreen != null) put("descreen", s.descreen)
            if (s.resample != null) put("resample", s.resample)
            if (s.usm != null) put("usm", s.usm)
            if (s.dither != null) put("dither", s.dither)
            put("gray", s.gray)
            put("antiRainbow", s.antiRainbow)
        }
    }

    companion object {
        const val MIN_DESCREEN = 0
        const val MAX_DESCREEN = 100
        const val MIN_USM = 0
        const val MAX_USM = 200

        val DEFAULT = EinkOffloadConfig()

        fun fromJson(raw: Any?): EinkOffloadConfig = fromJsonOrNull(raw) ?: DEFAULT

        fun fromJsonOrNull(raw: Any?): EinkOffloadConfig? {
            val obj = when (raw) {
                is JSONObject -> raw
                is String -> raw.trim().takeIf { it.isNotEmpty() }?.let {
                    runCatching { JSONObject(it) }.getOrNull()
                }
                else -> null
            } ?: return null

            val descreenVal = obj.opt("descreen").takeUnless { it == null || it == JSONObject.NULL }
                ?.let { (it as? Number)?.toInt() ?: it.toString().toIntOrNull() }
            val resampleVal = obj.opt("resample").takeUnless { it == null || it == JSONObject.NULL }
                ?.toString()
            val usmVal = obj.opt("usm").takeUnless { it == null || it == JSONObject.NULL }
                ?.let { (it as? Number)?.toInt() ?: it.toString().toIntOrNull() }
            val ditherVal = obj.opt("dither").takeUnless { it == null || it == JSONObject.NULL }
                ?.toString()
            val grayVal = obj.opt("gray") as? Boolean ?: true
            val antiRainbowVal = obj.opt("antiRainbow") as? Boolean ?: obj.opt("anti_rainbow") as? Boolean ?: false

            return EinkOffloadConfig(
                enabled = obj.opt("enabled") as? Boolean ?: false,
                preset = EinkOffloadPreset.fromWire(obj.opt("preset") as? String, EinkOffloadPreset.BALANCED),
                descreen = descreenVal,
                resample = resampleVal,
                usm = usmVal,
                dither = ditherVal,
                gray = grayVal,
                antiRainbow = antiRainbowVal,
            ).sanitize()
        }
    }
}

/**
 * Normalized sub-rectangle in uncropped original image coordinates `[0, 1]^2` (Contract §3.2).
 */
internal data class EinkOffloadSubrect(
    val x: Float,
    val y: Float,
    val w: Float,
    val h: Float,
) {
    fun sanitizedOrNull(): EinkOffloadSubrect? {
        if (!x.isFinite() || !y.isFinite() || !w.isFinite() || !h.isFinite()) return null
        if (w <= 0f || h <= 0f) return null
        val x0 = x.coerceIn(0f, 1f)
        val y0 = y.coerceIn(0f, 1f)
        val x1 = (x + w).coerceIn(0f, 1f)
        val y1 = (y + h).coerceIn(0f, 1f)
        if (x1 <= x0 || y1 <= y0) return null
        return EinkOffloadSubrect(x0, y0, x1 - x0, y1 - y0)
    }

    fun toQueryValue(): String =
        "${formatContractFloat(x)},${formatContractFloat(y)},${formatContractFloat(w)},${formatContractFloat(h)}"
}

/**
 * Full per-page request specification for `eink_offload_v1` (Contract §3.2, §3.3, §5.2, §5.3).
 */
internal data class EinkOffloadRequest(
    val config: EinkOffloadConfig,
    /** Final post-rotation display viewport width in pixels (`0` = unbounded). */
    val viewportWidth: Int = 0,
    /** Final post-rotation display viewport height in pixels (`0` = unbounded). */
    val viewportHeight: Int = 0,
    val fit: EinkOffloadFit = EinkOffloadFit.CONTAIN,
    /** Explicit crop override (`null` inherits preset default). */
    val crop: Boolean? = null,
    val part: EinkOffloadPart = EinkOffloadPart.FULL,
    /** Mutually exclusive with [part]; takes precedence when present and valid. */
    val subrect: EinkOffloadSubrect? = null,
    /** Clockwise rotation degrees (`0`, `90`, `180`, `270`). Executed after crop/slice, before scale. */
    val rotate: Int = 0,
    /**
     * Local manual levels filter.
     * Contract §5.3: ONLY transmitted when `enabled == true` AND non-default (`!= 0,100,50`).
     * When `null` or `enabled == false`, `levels` MUST be omitted so server `auto_levels=1` stays intact.
     */
    val levelFilter: ReaderLevelFilter? = null,
    /** Gamma curve (`0.1..4.0`); omitted when identity (`1.0`). */
    val gamma: Float = 1.0f,
    /**
     * Manga image inversion (`invert=1`).
     * Strictly decoupled from UI dark mode (Decision D1) and driven only by reader image inversion.
     */
    val invert: Boolean = false,
    /** Optional explicit output format (`auto`, `png`, `jpeg`). */
    val format: String? = null,
    /** Optional explicit JPEG quality (`50..95`). */
    val quality: Int? = null,
    /** Server `max_edge` capability bound (defaults to `3200`). */
    val maxEdge: Int = EinkOffloadCapabilities.DEFAULT_MAX_EDGE,
) {
    fun normalizedRotate(): Int {
        val mod = ((rotate % 360) + 360) % 360
        return when (mod) {
            90, 180, 270 -> mod
            else -> 0
        }
    }

    /**
     * Builds canonical `eink=1` query parameters strictly obeying Frozen Contract v1.2 §3.2 & §5.3.
     */
    fun toQueryParams(): List<Pair<String, String>> {
        val clean = config.sanitize()
        val capEdge = maxEdge.coerceIn(EinkOffloadCapabilities.MIN_EDGE, EinkOffloadCapabilities.DEFAULT_MAX_EDGE)
        val out = ArrayList<Pair<String, String>>(16)

        out.add("eink" to "1")
        out.add("eink_preset" to clean.preset.wireValue)

        if (fit == EinkOffloadFit.ORIGINAL) {
            out.add("fit" to EinkOffloadFit.ORIGINAL.wireValue)
        } else {
            val effW = if (viewportWidth > 0) viewportWidth.coerceIn(EinkOffloadCapabilities.MIN_EDGE, capEdge) else 0
            val effH = if (viewportHeight > 0) viewportHeight.coerceIn(EinkOffloadCapabilities.MIN_EDGE, capEdge) else 0
            if (effW > 0) out.add("w" to effW.toString())
            if (effH > 0) out.add("h" to effH.toString())
            if (effW > 0 || effH > 0 || fit != EinkOffloadFit.CONTAIN) {
                out.add("fit" to fit.wireValue)
            }
        }

        if (crop != null) {
            out.add("crop" to if (crop) "1" else "0")
        }

        val cleanSubrect = subrect?.sanitizedOrNull()
        if (cleanSubrect != null) {
            out.add("subrect" to cleanSubrect.toQueryValue())
        } else if (part != EinkOffloadPart.FULL) {
            out.add("part" to part.wireValue)
        }

        val rot = normalizedRotate()
        if (rot != 0) {
            out.add("rotate" to rot.toString())
        }

        if (clean.descreen != null) {
            out.add("descreen" to clean.descreen.toString())
        }
        if (clean.resample != null) {
            out.add("resample" to clean.resample)
        }
        if (clean.usm != null) {
            out.add("usm" to clean.usm.toString())
        }

        if (!clean.gray) {
            out.add("gray" to "0")
            if (clean.antiRainbow) {
                out.add("anti_rainbow" to "1")
            }
        } else if (clean.dither != null) {
            out.add("dither" to clean.dither)
        }

        // Contract §5.3: strictly omit `levels` unless local manual levels is explicitly enabled AND non-default.
        val lvl = levelFilter?.sanitize()
        if (lvl != null && lvl.enabled && (lvl.black != 0 || lvl.white != 100 || lvl.center != 50)) {
            out.add("levels" to "${lvl.black},${lvl.white},${lvl.center}")
        }

        val safeGamma = if (gamma.isFinite()) gamma.coerceIn(MIN_GAMMA, MAX_GAMMA) else 1.0f
        if (abs(safeGamma - 1.0f) > 0.005f) {
            out.add("gamma" to formatContractFloat(safeGamma))
        }

        if (invert) {
            out.add("invert" to "1")
        }

        val cleanFormat = format?.trim()?.lowercase(Locale.ROOT)
        if (cleanFormat == "png" || cleanFormat == "jpeg") {
            out.add("fmt" to cleanFormat)
        }
        if (quality != null) {
            out.add("q" to quality.coerceIn(MIN_QUALITY, MAX_QUALITY).toString())
        }

        return out
    }

    /**
     * Deterministic cache-key digest covering all effective offload parameters and slice identifiers
     * so toggling offload, changing presets/viewport/slices, or changing invert/levels never hits
     * a stale cached page (Contract §5.2).
     */
    fun canonicalKey(): String {
        val params = toQueryParams()
        val sb = StringBuilder(params.size * 18)
        sb.append("einkv1:")
        for (i in params.indices) {
            if (i > 0) sb.append('&')
            sb.append(params[i].first).append('=').append(params[i].second)
        }
        val digest = MessageDigest.getInstance("SHA-256")
            .digest(sb.toString().toByteArray(StandardCharsets.UTF_8))
        val hex = StringBuilder(32)
        for (i in 0 until 16) {
            val b = digest[i].toInt() and 0xFF
            hex.append(HEX_CHARS[b ushr 4])
            hex.append(HEX_CHARS[b and 0x0F])
        }
        return "einkv1:$hex"
    }

    companion object {
        const val MIN_GAMMA = 0.1f
        const val MAX_GAMMA = 4.0f
        const val MIN_QUALITY = 50
        const val MAX_QUALITY = 95

        /**
         * Resolves an active [EinkOffloadRequest] from current reader config and server capabilities.
         * Returns `null` when offload is disabled by user, unsupported by legacy server, or disabled
         * by server admin (Contract §1.2), ensuring zero `eink=1` queries are emitted.
         */
        fun fromReaderConfig(
            config: ReaderConfigSnapshot,
            capabilities: EinkOffloadCapabilities?,
            viewportWidth: Int,
            viewportHeight: Int,
            cropBorders: Boolean,
            part: EinkOffloadPart = EinkOffloadPart.FULL,
            subrect: EinkOffloadSubrect? = null,
            rotate: Int = 0,
            fit: EinkOffloadFit = EinkOffloadFit.CONTAIN,
            gamma: Float = 1.0f,
            compareOriginal: Boolean = false,
        ): EinkOffloadRequest? {
            if (!config.einkOffload.enabled) return null
            if (capabilities?.isSupportedAndEnabled != true) return null
            val rawOffload = config.einkOffload.sanitize()
            val effectiveOffload = if (!compareOriginal && config.grayscale) {
                rawOffload.copy(gray = true, antiRainbow = false)
            } else {
                rawOffload
            }
            return EinkOffloadRequest(
                config = effectiveOffload,
                viewportWidth = viewportWidth,
                viewportHeight = viewportHeight,
                fit = fit,
                crop = cropBorders,
                part = part,
                subrect = subrect,
                rotate = rotate,
                levelFilter = if (compareOriginal) ReaderLevelFilter.DEFAULT else config.mangaFilter.level,
                gamma = gamma,
                invert = !compareOriginal && config.invertedColors,
                maxEdge = capabilities.maxEdge,
            )
        }
    }
}

/**
 * Actual operations applied by the server, parsed strictly from the HTTP response header
 * `X-MA-Applied-Ops` (never trusted from request-side assumptions; Contract §3.5 & §5.2).
 */
internal data class EinkOffloadAppliedOps(
    val cropped: Boolean = false,
    val rotated: Boolean = false,
    val filtered: Boolean = false,
    val fitted: Boolean = false,
    val dithered: Boolean = false,
) {
    val anyApplied: Boolean
        get() = cropped || rotated || filtered || fitted || dithered

    /** Skip local border cropping and duplicate `part`/`subrect` slicing. */
    val skipLocalCropAndSlice: Boolean get() = cropped

    /** Skip local secondary rotation to prevent `90°+90°=180°` double rotation. */
    val skipLocalRotate: Boolean get() = rotated

    /** Skip local levels/invert/grayscale LUT and local anti-moire filtering. */
    val skipLocalColorAndAntiMoire: Boolean get() = filtered

    /** Skip local secondary rescaling and re-dithering (1:1 direct draw). */
    val skipLocalScaleAndDither: Boolean get() = fitted || dithered

    companion object {
        val NONE = EinkOffloadAppliedOps()

        fun parse(rawHeader: String?): EinkOffloadAppliedOps {
            val trimmed = rawHeader?.trim().orEmpty()
            if (trimmed.isEmpty() || trimmed.equals("none", ignoreCase = true)) {
                return NONE
            }
            var cropped = false
            var rotated = false
            var filtered = false
            var fitted = false
            var dithered = false
            for (token in trimmed.split(',')) {
                when (token.trim().lowercase(Locale.ROOT)) {
                    "cropped" -> cropped = true
                    "rotated" -> rotated = true
                    "filtered" -> filtered = true
                    "fitted" -> fitted = true
                    "dithered" -> dithered = true
                }
            }
            return EinkOffloadAppliedOps(
                cropped = cropped,
                rotated = rotated,
                filtered = filtered,
                fitted = fitted,
                dithered = dithered,
            )
        }
    }
}

/**
 * Pre-rotation original image pixel rectangle parsed from `X-MA-Crop-Rect: <x>,<y>,<w>,<h>`
 * (Contract §3.5 & §5.4).
 */
internal data class EinkOffloadCropRect(
    val x: Int,
    val y: Int,
    val width: Int,
    val height: Int,
) {
    fun toAndroidRect(): Rect = Rect(x, y, x + width, y + height)

    /**
     * Contract §5.4: maps a normalized display viewport box `[0, 1]^2` on a clockwise-rotated
     * offloaded image back to pre-rotation original pixel coordinates inside this crop rect.
     */
    fun mapDisplayBoxToOriginalPixels(displayBox: RectF, clockwiseRotateDegrees: Int): RectF {
        val x0 = displayBox.left.coerceIn(0f, 1f)
        val y0 = displayBox.top.coerceIn(0f, 1f)
        val x1 = displayBox.right.coerceIn(x0, 1f)
        val y1 = displayBox.bottom.coerceIn(y0, 1f)
        val rot = ((clockwiseRotateDegrees % 360) + 360) % 360
        // Inverse of clockwise rotation on normalized [0, 1]^2:
        // CW 90:  (u, v) -> (1 - v, u)     => inverse (u', v') -> (v', 1 - u')
        // CW 180: (u, v) -> (1 - u, 1 - v) => inverse (u', v') -> (1 - u', 1 - v')
        // CW 270: (u, v) -> (v, 1 - u)     => inverse (u', v') -> (1 - v', u')
        val (u0, v0, u1, v1) = when (rot) {
            90 -> floatArrayOf(y0, 1f - x1, y1, 1f - x0)
            180 -> floatArrayOf(1f - x1, 1f - y1, 1f - x0, 1f - y0)
            270 -> floatArrayOf(1f - y1, x0, 1f - y0, x1)
            else -> floatArrayOf(x0, y0, x1, y1)
        }
        return RectF(
            x + u0 * width,
            y + v0 * height,
            x + u1 * width,
            y + v1 * height,
        )
    }

    companion object {
        fun parse(raw: String?): EinkOffloadCropRect? {
            val trimmed = raw?.trim().orEmpty()
            if (trimmed.isEmpty()) return null
            val parts = trimmed.split(',')
            if (parts.size != 4) return null
            val x = parts[0].trim().toIntOrNull() ?: return null
            val y = parts[1].trim().toIntOrNull() ?: return null
            val w = parts[2].trim().toIntOrNull() ?: return null
            val h = parts[3].trim().toIntOrNull() ?: return null
            if (x < 0 || y < 0 || w <= 0 || h <= 0) return null
            return EinkOffloadCropRect(x, y, w, h)
        }
    }
}

/**
 * Authoritative response metadata parsed from HTTP response headers for an `eink=1` page fetch
 * (Contract §3.5 & §5.2).
 */
internal data class EinkOffloadResponseMeta(
    val appliedOps: EinkOffloadAppliedOps = EinkOffloadAppliedOps.NONE,
    val origSize: PageSize? = null,
    val cropRect: EinkOffloadCropRect? = null,
    val outSize: PageSize? = null,
    val preset: String? = null,
    val fallback: Boolean = false,
    val etag: String? = null,
    val contentType: String? = null,
) {
    /**
     * Only genuine non-fallback offload responses may be written into the offload page cache.
     * Fallback responses (`X-MA-Offload-Fallback: 1`) or headerless legacy responses MUST NEVER
     * poison offload cache (Contract §3.5 & §5.2).
     */
    val isCacheableOffloadResult: Boolean
        get() = !fallback && (appliedOps.anyApplied || !preset.isNullOrEmpty())

    companion object {
        const val HEADER_APPLIED_OPS = "X-MA-Applied-Ops"
        const val HEADER_ORIG_SIZE = "X-MA-Orig-Size"
        const val HEADER_CROP_RECT = "X-MA-Crop-Rect"
        const val HEADER_OUT_SIZE = "X-MA-Out-Size"
        const val HEADER_OFFLOAD_PRESET = "X-MA-Offload-Preset"
        const val HEADER_OFFLOAD_FALLBACK = "X-MA-Offload-Fallback"

        val NONE = EinkOffloadResponseMeta()

        fun fromHeaders(headerLookup: (String) -> String?): EinkOffloadResponseMeta {
            val rawFallback = headerLookup(HEADER_OFFLOAD_FALLBACK)?.trim().orEmpty()
            val fallback = rawFallback == "1" || rawFallback.equals("true", ignoreCase = true)
            val appliedOps = if (fallback) {
                EinkOffloadAppliedOps.NONE
            } else {
                EinkOffloadAppliedOps.parse(headerLookup(HEADER_APPLIED_OPS))
            }
            val origSize = parseWxH(headerLookup(HEADER_ORIG_SIZE))
            val cropRect = EinkOffloadCropRect.parse(headerLookup(HEADER_CROP_RECT))
            val outSize = parseWxH(headerLookup(HEADER_OUT_SIZE))
            val preset = headerLookup(HEADER_OFFLOAD_PRESET)?.trim()?.lowercase(Locale.ROOT)?.ifEmpty { null }
            val etag = headerLookup("ETag")?.trim()?.ifEmpty { null }
            val contentType = headerLookup("Content-Type")?.trim()?.ifEmpty { null }
            return EinkOffloadResponseMeta(
                appliedOps = appliedOps,
                origSize = origSize,
                cropRect = cropRect,
                outSize = outSize,
                preset = preset,
                fallback = fallback,
                etag = etag,
                contentType = contentType,
            )
        }
    }
}

private fun parseWxH(raw: String?): PageSize? {
    val trimmed = raw?.trim().orEmpty()
    if (trimmed.isEmpty()) return null
    val sepIdx = trimmed.indexOf('x').takeIf { it > 0 }
        ?: trimmed.indexOf('X').takeIf { it > 0 }
        ?: return null
    val w = trimmed.substring(0, sepIdx).trim().toIntOrNull() ?: return null
    val h = trimmed.substring(sepIdx + 1).trim().toIntOrNull() ?: return null
    if (w <= 0 || h <= 0) return null
    return PageSize(w, h)
}

private fun parseStringArray(array: JSONArray?): List<String> {
    if (array == null || array.length() == 0) return emptyList()
    val out = ArrayList<String>(array.length())
    for (i in 0 until array.length()) {
        val item = array.opt(i)
        if (item != null && item != JSONObject.NULL) {
            val s = item.toString().trim()
            if (s.isNotEmpty()) out.add(s)
        }
    }
    return out
}

private fun formatContractFloat(value: Float): String {
    val formatted = String.format(Locale.US, "%.4f", value.toDouble())
    return formatted.trimEnd('0').trimEnd('.')
}

private val HEX_CHARS = charArrayOf(
    '0', '1', '2', '3', '4', '5', '6', '7',
    '8', '9', 'a', 'b', 'c', 'd', 'e', 'f',
)
