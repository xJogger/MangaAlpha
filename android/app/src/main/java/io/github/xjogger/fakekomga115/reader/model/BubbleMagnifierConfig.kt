package io.github.xjogger.fakekomga115.reader.model

import org.json.JSONObject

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
 * Per-series / global configuration for the optional Android speech-bubble magnifier.
 * Default is strictly disabled (`enabled = false`, zero listeners and zero CV detection).
 */
internal data class ReaderBubbleConfig(
    val enabled: Boolean = false,
    val triggerMode: BubbleTriggerMode = BubbleTriggerMode.TAP_WHEN_ENABLED,
    val displayStyle: BubbleDisplayStyle = BubbleDisplayStyle.NATURAL_STICKER,
    /** `0f` means automatic `1.95x` magnification; otherwise clamped to `1.5f..3.0f`. */
    val zoom: Float = AUTO_ZOOM,
    val showOutlines: Boolean = false,
) {
    val isAutoZoom: Boolean get() = !zoom.isFinite() || zoom <= 0f

    val effectiveZoom: Float
        get() = if (isAutoZoom) AUTO_EFFECTIVE_ZOOM else zoom.coerceIn(MIN_ZOOM, MAX_ZOOM)

    fun sanitize(): ReaderBubbleConfig = ReaderBubbleConfig(
        enabled = enabled,
        triggerMode = triggerMode,
        displayStyle = displayStyle,
        zoom = sanitizeZoom(zoom),
        showOutlines = showOutlines,
    )

    fun signature(): String {
        val s = sanitize()
        val zoomTag = if (s.isAutoZoom) "auto" else formatJsDecimal(s.zoom)
        return "${if (s.enabled) 1 else 0}:${s.triggerMode.name}:${s.displayStyle.name}:${if (s.showOutlines) 1 else 0}:$zoomTag"
    }

    fun toJson(): JSONObject {
        val s = sanitize()
        return JSONObject()
            .put("enabled", s.enabled)
            .put("triggerMode", s.triggerMode.name)
            .put("displayStyle", s.displayStyle.name)
            .put("zoom", if (s.isAutoZoom) 0.0 else roundedDouble(s.zoom, 2))
            .put("showOutlines", s.showOutlines)
    }

    companion object {
        const val AUTO_ZOOM = 0f
        const val AUTO_EFFECTIVE_ZOOM = 1.95f
        const val MIN_ZOOM = 1.5f
        const val MAX_ZOOM = 3.0f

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
            return ReaderBubbleConfig(
                enabled = obj.opt("enabled") as? Boolean ?: DEFAULT.enabled,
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
            ).sanitize()
        }

        private fun sanitizeZoom(value: Float): Float {
            if (!value.isFinite() || value <= 0f) return AUTO_ZOOM
            return sanitizeDecimalFloat(value, MIN_ZOOM, MAX_ZOOM, AUTO_ZOOM, decimals = 2)
        }
    }
}
