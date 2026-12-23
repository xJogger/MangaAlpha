package io.github.xjogger.fakekomga115.reader.model

import org.json.JSONObject

/**
 * Top-level magnifier mode for the Android native comic reader.
 *
 * - [OFF]: disabled (zero listeners, zero AI/CV detection).
 * - [SMART_BUBBLE]: speech-bubble AI/CV detection and sticker/card magnification.
 * - [FREE_LOUPE]: zero-AI, zero-network free-drag local loupe (standard edition only).
 */
internal enum class MagnifierMode(
    val wireValue: String,
    val label: String,
) {
    OFF("off", "关闭"),
    SMART_BUBBLE("bubble", "智能气泡放大"),
    FREE_LOUPE("loupe", "普通局部放大镜"),
    ;

    companion object {
        fun fromStored(raw: String?, fallback: MagnifierMode = OFF): MagnifierMode {
            if (raw.isNullOrBlank()) return fallback
            val trimmed = raw.trim()
            return entries.find {
                it.name.equals(trimmed, ignoreCase = true) || it.wireValue.equals(trimmed, ignoreCase = true)
            } ?: fallback
        }
    }
}

/**
 * Gesture trigger mode for the optional speech-bubble magnifier in the Android native reader.
 */
internal enum class BubbleTriggerMode(
    val wireValue: String,
    val label: String,
) {
    TAP_WHEN_ENABLED("tapWhenEnabled", "开启时轻点气泡"),
    LONG_PRESS_BUBBLE("longPressBubble", "长按气泡放大"),
    ;

    companion object {
        fun fromStored(raw: String?, fallback: BubbleTriggerMode = TAP_WHEN_ENABLED): BubbleTriggerMode {
            if (raw.isNullOrBlank()) return fallback
            val trimmed = raw.trim()
            return entries.find {
                it.name.equals(trimmed, ignoreCase = true) || it.wireValue.equals(trimmed, ignoreCase = true)
            } ?: fallback
        }
    }
}

/**
 * Visual presentation style for the speech-bubble magnifier in the Android native reader.
 * Both standard and e-ink editions default to [NATURAL_STICKER] (in-place die-cut bubble sticker);
 * users may switch back to [CLASSIC_CARD] in reader bubble settings at any time.
 */
internal enum class BubbleDisplayStyle(
    val wireValue: String,
    val label: String,
) {
    NATURAL_STICKER("naturalSticker", "原位气泡贴纸"),
    CLASSIC_CARD("classicCard", "经典浮窗卡片"),
    ;

    companion object {
        fun fromStored(raw: String?, fallback: BubbleDisplayStyle = NATURAL_STICKER): BubbleDisplayStyle {
            if (raw.isNullOrBlank()) return fallback
            val trimmed = raw.trim()
            return entries.find {
                it.name.equals(trimmed, ignoreCase = true) || it.wireValue.equals(trimmed, ignoreCase = true)
            } ?: fallback
        }
    }
}

/**
 * Per-series / global configuration for the optional Android reader magnifier.
 * Default is strictly disabled (`magnifierMode = OFF`, `enabled = false`, zero listeners and zero CV detection).
 *
 * Backward-compatibility rule:
 * - [enabled] stays strictly aligned with `magnifierMode == MagnifierMode.SMART_BUBBLE` so legacy callers
 *   and `BubbleDetectionCoordinator` NEVER initialize or trigger smart-bubble CV/MicroUNet in [MagnifierMode.FREE_LOUPE].
 */
internal data class ReaderBubbleConfig(
    val enabled: Boolean = false,
    val triggerMode: BubbleTriggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED,
    val displayStyle: BubbleDisplayStyle = BubbleDisplayStyle.NATURAL_STICKER,
    /** `0f` means automatic `1.95x` magnification; otherwise clamped to `1.5f..3.0f`. */
    val zoom: Float = AUTO_ZOOM,
    val showOutlines: Boolean = false,
    val magnifierMode: MagnifierMode = if (enabled) MagnifierMode.SMART_BUBBLE else MagnifierMode.OFF,
    /** Magnification factor for [MagnifierMode.FREE_LOUPE], clamped to `1.5f..4.0f`. */
    val freeLoupeZoom: Float = DEFAULT_FREE_LOUPE_ZOOM,
) {
    val isSmartBubbleActive: Boolean get() = magnifierMode == MagnifierMode.SMART_BUBBLE

    val isFreeLoupeActive: Boolean get() = magnifierMode == MagnifierMode.FREE_LOUPE

    val isAutoZoom: Boolean get() = !zoom.isFinite() || zoom <= 0f

    val effectiveZoom: Float
        get() = if (isAutoZoom) AUTO_EFFECTIVE_ZOOM else zoom.coerceIn(MIN_ZOOM, MAX_ZOOM)

    val effectiveFreeLoupeZoom: Float
        get() = sanitizeFreeLoupeZoom(freeLoupeZoom)

    fun withMagnifierMode(mode: MagnifierMode): ReaderBubbleConfig = copy(
        enabled = mode == MagnifierMode.SMART_BUBBLE,
        magnifierMode = mode,
    ).sanitize()

    fun sanitize(): ReaderBubbleConfig = ReaderBubbleConfig(
        enabled = magnifierMode == MagnifierMode.SMART_BUBBLE,
        triggerMode = triggerMode,
        displayStyle = displayStyle,
        zoom = sanitizeZoom(zoom),
        showOutlines = showOutlines,
        magnifierMode = magnifierMode,
        freeLoupeZoom = sanitizeFreeLoupeZoom(freeLoupeZoom),
    )

    fun signature(): String {
        val s = sanitize()
        val zoomTag = if (s.isAutoZoom) "auto" else formatJsDecimal(s.zoom)
        val loupeZoomTag = formatJsDecimal(s.freeLoupeZoom)
        return "${if (s.enabled) 1 else 0}:${s.magnifierMode.wireValue}:${s.triggerMode.name}:${s.displayStyle.name}:${if (s.showOutlines) 1 else 0}:$zoomTag:$loupeZoomTag"
    }

    fun toJson(): JSONObject {
        val s = sanitize()
        return JSONObject()
            .put("enabled", s.enabled)
            .put("magnifierMode", s.magnifierMode.wireValue)
            .put("triggerMode", s.triggerMode.name)
            .put("displayStyle", s.displayStyle.name)
            .put("zoom", if (s.isAutoZoom) 0.0 else roundedDouble(s.zoom, 2))
            .put("freeLoupeZoom", roundedDouble(s.freeLoupeZoom, 2))
            .put("showOutlines", s.showOutlines)
    }

    companion object {
        const val AUTO_ZOOM = 0f
        const val AUTO_EFFECTIVE_ZOOM = 1.95f
        const val MIN_ZOOM = 1.5f
        const val MAX_ZOOM = 3.0f
        const val DEFAULT_FREE_LOUPE_ZOOM = 2.2f
        const val MIN_FREE_LOUPE_ZOOM = 1.5f
        const val MAX_FREE_LOUPE_ZOOM = 4.0f

        val DEFAULT = ReaderBubbleConfig()

        fun fromJson(raw: Any?): ReaderBubbleConfig = fromJsonOrNull(raw) ?: DEFAULT

        fun fromJsonOrNull(raw: Any?): ReaderBubbleConfig? {
            val obj = parseFilterJsonObject(raw) ?: return null
            val rawZoom = obj.opt("zoom")
            val parsedZoom = when {
                rawZoom is String && rawZoom.trim().equals("auto", ignoreCase = true) -> AUTO_ZOOM
                rawZoom is Number -> rawZoom.toFloat()
                rawZoom is String -> rawZoom.trim().toFloatOrNull() ?: AUTO_ZOOM
                else -> AUTO_ZOOM
            }
            val rawFreeLoupeZoom = obj.opt("freeLoupeZoom")
            val parsedFreeLoupeZoom = when (rawFreeLoupeZoom) {
                is Number -> rawFreeLoupeZoom.toFloat()
                is String -> rawFreeLoupeZoom.trim().toFloatOrNull() ?: DEFAULT_FREE_LOUPE_ZOOM
                else -> DEFAULT_FREE_LOUPE_ZOOM
            }
            val parsedEnabled = obj.opt("enabled") as? Boolean ?: DEFAULT.enabled
            val legacyFallbackMode = if (parsedEnabled) MagnifierMode.SMART_BUBBLE else MagnifierMode.OFF
            val rawMode = obj.opt("magnifierMode") as? String
            val parsedMode = if (!rawMode.isNullOrBlank()) {
                MagnifierMode.fromStored(rawMode, legacyFallbackMode)
            } else {
                legacyFallbackMode
            }
            return ReaderBubbleConfig(
                enabled = parsedMode == MagnifierMode.SMART_BUBBLE,
                triggerMode = BubbleTriggerMode.fromStored(
                    obj.opt("triggerMode") as? String,
                    DEFAULT.triggerMode,
                ),
                displayStyle = BubbleDisplayStyle.fromStored(
                    obj.opt("displayStyle") as? String,
                    DEFAULT.displayStyle,
                ),
                zoom = parsedZoom,
                showOutlines = obj.opt("showOutlines") as? Boolean ?: DEFAULT.showOutlines,
                magnifierMode = parsedMode,
                freeLoupeZoom = parsedFreeLoupeZoom,
            ).sanitize()
        }

        fun sanitizeFreeLoupeZoom(value: Float): Float =
            sanitizeDecimalFloat(
                value,
                MIN_FREE_LOUPE_ZOOM,
                MAX_FREE_LOUPE_ZOOM,
                DEFAULT_FREE_LOUPE_ZOOM,
                decimals = 2,
            )

        private fun sanitizeZoom(value: Float): Float {
            if (!value.isFinite() || value <= 0f) return AUTO_ZOOM
            return sanitizeDecimalFloat(value, MIN_ZOOM, MAX_ZOOM, AUTO_ZOOM, decimals = 2)
        }
    }
}
