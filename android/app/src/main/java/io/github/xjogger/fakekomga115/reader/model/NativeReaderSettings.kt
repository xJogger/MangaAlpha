// SPDX-License-Identifier: Apache-2.0
// Reader settings adapted from Mihon v0.21.3 (Mihon contributors).
package io.github.xjogger.fakekomga115.reader.model

import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.ReaderHttpError
import io.github.xjogger.fakekomga115.reader.ui.EinkWaterRipple
import io.github.xjogger.fakekomga115.reader.ui.WaterRippleMode
import io.github.xjogger.fakekomga115.reader.viewer.DownsampleFilter
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import org.json.JSONObject
import java.io.IOException
import java.util.Locale

internal const val EinkDefaultFlashInterval = 5

internal data class ReaderConfigSnapshot(
    val mode: ReadingMode = ReadingMode.DEFAULT,
    val seriesMode: ReadingMode? = null,
    val globalMode: ReadingMode = ReadingMode.DEFAULT,
    val downsampleFilter: DownsampleFilter = DownsampleFilter.MITCHELL,
    val mangaFilter: ReaderMangaFilter = ReaderMangaFilter(
        antiMoire = migrateLegacyDownsampleFilter(DownsampleFilter.MITCHELL),
    ),
    val hasSeriesMangaFilter: Boolean = false,
    val webSeriesMangaFilter: ReaderMangaFilter? = null,
    val bubbleConfig: ReaderBubbleConfig = ReaderBubbleConfig.DEFAULT,
    val orientation: ReaderOrientation = ReaderOrientation.DEFAULT,
    val scaleType: ScaleType = ScaleType.FIT_SCREEN,
    val zoomStart: ZoomStart = ZoomStart.AUTOMATIC,
    val landscapeZoom: Boolean = false,
    val navigateToPan: Boolean = true,
    val cropBordersPager: Boolean = true,
    val cropBordersWebtoon: Boolean = false,
    val dualPageSplit: Boolean = false,
    val dualPageInvert: Boolean = false,
    val dualPageRotateToFit: Boolean = false,
    val dualPageRotateToFitInvert: Boolean = false,
    val spreadCombine: SpreadCombineMode = SpreadCombineMode.AUTO,
    val shiftDoublePages: Boolean = false,
    val webtoonSidePadding: Int = 0,
    val webtoonDoubleTapZoom: Boolean = true,
    val webtoonDisableZoomOut: Boolean = false,
    val webtoonDualPageSplit: Boolean = false,
    val webtoonDualPageInvert: Boolean = false,
    val webtoonDualPageRotate: Boolean = false,
    val webtoonDualPageRotateInvert: Boolean = false,
    val pagerTapLayout: TapLayout = TapLayout.DEFAULT,
    val pagerTapInvert: TapInvert = TapInvert.NONE,
    val webtoonTapLayout: TapLayout = TapLayout.L_SHAPED,
    val webtoonTapInvert: TapInvert = TapInvert.NONE,
    val background: ReaderBackground = ReaderBackground.BLACK,
    val fullscreen: Boolean = true,
    val drawUnderCutout: Boolean = false,
    val keepScreenOn: Boolean = true,
    val showPageNumber: Boolean = true,
    val pageTransitions: Boolean = true,
    val waterRippleMode: WaterRippleMode = WaterRippleMode.OFF,
    val alwaysShowChapterTransition: Boolean = true,
    val showTapZonesOverlay: Boolean = false,
    val volumeKeys: Boolean = false,
    val invertVolumeKeys: Boolean = false,
    val navBarMode: NavBarMode = NavBarMode.BOTTOM,
    val verticalNavSideRight: Boolean = false,
    val verticalNavHeightPercent: Int = 85,
    val flashOnPageChange: Boolean = false,
    val flashColor: FlashColor = FlashColor.BLACK,
    val flashDurationMillis: Int = 250,
    val flashEveryPages: Int = 1,
    val customBrightness: Boolean = false,
    val customBrightnessValue: Int = 0,
    val colorFilterEnabled: Boolean = false,
    val colorFilterR: Int = 0,
    val colorFilterG: Int = 0,
    val colorFilterB: Int = 0,
    val colorFilterA: Int = 64,
    val colorFilterBlendMode: ColorFilterBlendMode = ColorFilterBlendMode.DEFAULT,
    val grayscale: Boolean = false,
    val invertedColors: Boolean = false,
    val useWebReader: Boolean = false,
    val einkOffload: EinkOffloadConfig = EinkOffloadConfig.DEFAULT,
    val hasSeriesEinkOffload: Boolean = false,
)

/** Keep writes serialized across reader windows. INVARIANT(§6.5) */
internal object ReaderWrites {
    val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    val progress = Mutex()
    val settings = Mutex()
}

internal class NativeReaderSettings(
    private val api: ReaderApi,
    seriesId: String,
    private val einkMode: Boolean,
    private val waterRippleSupported: Boolean = EinkWaterRipple.process.isSupported,
    private val localEinkOffloadFallback: EinkOffloadConfig? = null,
) {
    private val globalKey = ReaderApi.globalKey(einkMode)
    private val seriesKey = ReaderApi.seriesKey(seriesId, einkMode)
    private val webSeriesKey = "$WEB_SERIES_PREFIX$seriesId"
    private val defaults = if (einkMode) einkDefaults else standardDefaults
    private var warnedUnsupported = false
    private val account = api.session.key to requireNotNull(api.userId)
    private var global = JSONObject()
    private var series = JSONObject()
    private var webSeriesMangaFilter: ReaderMangaFilter? = null

    suspend fun load() = ReaderWrites.settings.withLock {
        val all = try {
            api.settings()
        } catch (error: ReaderHttpError) {
            if (error.status == 400) JSONObject() else throw error
        }
        global = unpack(all, globalKey)
        series = unpack(all, seriesKey)
        webSeriesMangaFilter = if (einkMode) null else extractWebSeriesMangaFilter(all, webSeriesKey)
    }

    suspend fun loadFrom(all: JSONObject) = ReaderWrites.settings.withLock {
        global = unpack(all, globalKey)
        series = unpack(all, seriesKey)
        webSeriesMangaFilter = if (einkMode) null else extractWebSeriesMangaFilter(all, webSeriesKey)
    }

    private fun unpack(all: JSONObject, key: String): JSONObject {
        val value = all.optJSONObject(key)?.opt("value")
        val result = when (value) {
            is JSONObject -> value
            is String -> runCatching { JSONObject(value) }.getOrDefault(JSONObject())
            else -> JSONObject()
        }
        memory[account to key]?.forEach { (field, edit) -> apply(result, field, edit.value) }
        return result
    }

    fun snapshot(perSeriesView: Boolean = true): ReaderConfigSnapshot {
        val values = if (perSeriesView) listOf(series, global) else listOf(global)
        fun value(field: String): Any? = values.firstNotNullOfOrNull { stored(it, field) }
        fun string(field: String) = value(field) as? String
        fun bool(field: String, fallback: Boolean) = value(field) as? Boolean ?: fallback
        fun int(field: String, fallback: Int, range: IntRange) =
            ((value(field) as? Number)?.toInt() ?: fallback).coerceIn(range)
        fun webtoonValue(field: String) = values.firstNotNullOfOrNull { explicitValue(it, field) } ?: value(field)
        val split = bool("dualPageSplit", defaults.dualPageSplit)
        val webtoonSplit = bool("webtoonDualPageSplit", defaults.webtoonDualPageSplit)

        val globalMode = ReadingMode.fromStored(stored(global, "mode") as? String)
        val seriesMode = (stored(series, "mode") as? String)?.let(ReadingMode::fromStored)
        val seriesMangaFilter = resolveMangaFilterFrom(series)
        val globalMangaFilter = resolveMangaFilterFrom(global) ?: defaults.mangaFilter
        val effectiveMangaFilter = if (perSeriesView) seriesMangaFilter ?: globalMangaFilter else globalMangaFilter
        val seriesBubbleConfig = resolveBubbleConfigFrom(series)
        val globalBubbleConfig = resolveBubbleConfigFrom(global) ?: defaults.bubbleConfig
        val effectiveBubbleConfig = if (perSeriesView) seriesBubbleConfig ?: globalBubbleConfig else globalBubbleConfig
        val seriesEinkOffload = if (einkMode) resolveEinkOffloadFrom(series) else null
        val globalEinkOffload = if (einkMode) {
            resolveEinkOffloadFrom(global) ?: localEinkOffloadFallback?.sanitize() ?: defaults.einkOffload
        } else {
            EinkOffloadConfig.DEFAULT
        }
        val effectiveEinkOffload = if (perSeriesView) seriesEinkOffload ?: globalEinkOffload else globalEinkOffload
        return ReaderConfigSnapshot(
            mode = if (perSeriesView) seriesMode ?: ReadingMode.DEFAULT else globalMode,
            seriesMode = seriesMode,
            globalMode = globalMode,
            downsampleFilter = choice(string("downsampleFilter"), defaults.downsampleFilter),
            mangaFilter = effectiveMangaFilter,
            hasSeriesMangaFilter = seriesMangaFilter != null,
            webSeriesMangaFilter = if (einkMode) null else webSeriesMangaFilter,
            bubbleConfig = effectiveBubbleConfig,
            orientation = choice(string("orientation"), defaults.orientation),
            scaleType = choice(string("scaleType"), defaults.scaleType),
            zoomStart = choice(string("zoomStart"), defaults.zoomStart),
            landscapeZoom = bool("landscapeZoom", defaults.landscapeZoom),
            navigateToPan = bool("navigateToPan", defaults.navigateToPan),
            cropBordersPager = bool("cropBordersPager", defaults.cropBordersPager),
            cropBordersWebtoon = webtoonValue("cropBordersWebtoon") as? Boolean ?: defaults.cropBordersWebtoon,
            dualPageSplit = split,
            dualPageInvert = bool("dualPageInvert", defaults.dualPageInvert),
            dualPageRotateToFit = !split && bool("dualPageRotateToFit", defaults.dualPageRotateToFit),
            dualPageRotateToFitInvert = bool("dualPageRotateToFitInvert", defaults.dualPageRotateToFitInvert),
            spreadCombine = if (split) SpreadCombineMode.NONE else SpreadCombineMode.fromStored(string("spreadCombine")),
            shiftDoublePages = bool("shiftDoublePages", defaults.shiftDoublePages),
            webtoonSidePadding = int("webtoonSidePadding", defaults.webtoonSidePadding, 0..25),
            webtoonDoubleTapZoom = bool("webtoonDoubleTapZoom", defaults.webtoonDoubleTapZoom),
            webtoonDisableZoomOut = bool("webtoonDisableZoomOut", defaults.webtoonDisableZoomOut),
            webtoonDualPageSplit = webtoonSplit,
            webtoonDualPageInvert = bool("webtoonDualPageInvert", defaults.webtoonDualPageInvert),
            webtoonDualPageRotate = !webtoonSplit && bool("webtoonDualPageRotate", defaults.webtoonDualPageRotate),
            webtoonDualPageRotateInvert = bool("webtoonDualPageRotateInvert", defaults.webtoonDualPageRotateInvert),
            pagerTapLayout = TapLayout.fromStored(string("pagerTapLayout")),
            pagerTapInvert = choice(string("pagerTapInvert"), defaults.pagerTapInvert),
            webtoonTapLayout = TapLayout.fromStored(webtoonValue("webtoonTapLayout") as? String, defaults.webtoonTapLayout),
            webtoonTapInvert = choice(webtoonValue("webtoonTapInvert") as? String, defaults.webtoonTapInvert),
            background = string("background")?.let(ReaderBackground::fromStored) ?: defaults.background,
            fullscreen = bool("fullscreen", defaults.fullscreen),
            drawUnderCutout = bool("drawUnderCutout", defaults.drawUnderCutout),
            keepScreenOn = bool("keepScreenOn", defaults.keepScreenOn),
            showPageNumber = bool("showPageNumber", defaults.showPageNumber),
            pageTransitions = bool("pageTransitions", defaults.pageTransitions),
            waterRippleMode = choice(
                stored(global, "waterRippleMode") as? String,
                if (waterRippleSupported) WaterRippleMode.STANDARD else WaterRippleMode.OFF,
            ),
            alwaysShowChapterTransition = bool("alwaysShowChapterTransition", defaults.alwaysShowChapterTransition),
            showTapZonesOverlay = bool("showTapZonesOverlay", defaults.showTapZonesOverlay),
            volumeKeys = bool("volumeKeys", defaults.volumeKeys),
            invertVolumeKeys = bool("invertVolumeKeys", defaults.invertVolumeKeys),
            navBarMode = choice(string("navBarMode"), defaults.navBarMode),
            verticalNavSideRight = bool("verticalNavSideRight", defaults.verticalNavSideRight),
            verticalNavHeightPercent = int("verticalNavHeightPercent", defaults.verticalNavHeightPercent, 65..100),
            flashOnPageChange = bool("flashOnPageChange", defaults.flashOnPageChange),
            flashColor = choice(string("flashColor"), defaults.flashColor),
            flashDurationMillis = int("flashDurationMillis", defaults.flashDurationMillis, 100..1500),
            flashEveryPages = int("flashEveryPages", defaults.flashEveryPages, 1..10),
            customBrightness = bool("customBrightness", defaults.customBrightness),
            customBrightnessValue = int("customBrightnessValue", defaults.customBrightnessValue, -75..100),
            colorFilterEnabled = bool("colorFilterEnabled", defaults.colorFilterEnabled),
            colorFilterR = int("colorFilterR", defaults.colorFilterR, 0..255),
            colorFilterG = int("colorFilterG", defaults.colorFilterG, 0..255),
            colorFilterB = int("colorFilterB", defaults.colorFilterB, 0..255),
            colorFilterA = int("colorFilterA", defaults.colorFilterA, 0..255),
            colorFilterBlendMode = choice(string("colorFilterBlendMode"), defaults.colorFilterBlendMode),
            grayscale = bool("grayscale", defaults.grayscale),
            invertedColors = bool("invertedColors", defaults.invertedColors),
            useWebReader = webDefault(),
            einkOffload = effectiveEinkOffload,
            hasSeriesEinkOffload = seriesEinkOffload != null,
        )
    }

    fun update(field: String, value: Any, perSeries: Boolean = false, onError: (Boolean) -> Unit = {}) =
        updateMany(mapOf(field to value), perSeries, onError)

    fun updateMany(changes: Map<String, Any>, perSeries: Boolean = false, onError: (Boolean) -> Unit = {}) {
        val patch = linkedMapOf<String, Any>()
        for ((field, raw) in changes) {
            val value = if (raw is Enum<*>) raw.name else raw
            patch[field] = value
            when {
                field == "dualPageSplit" && value == true -> {
                    patch["dualPageRotateToFit"] = false
                    patch["spreadCombine"] = SpreadCombineMode.NONE.name
                }
                field == "dualPageRotateToFit" && value == true -> patch["dualPageSplit"] = false
                field == "spreadCombine" && value in listOf("AUTO", "ALWAYS", "DOUBLE") -> patch["dualPageSplit"] = false
                field == "webtoonDualPageSplit" && value == true -> patch["webtoonDualPageRotate"] = false
                field == "webtoonDualPageRotate" && value == true -> patch["webtoonDualPageSplit"] = false
            }
        }
        if (perSeries) {
            val globalPatch = patch.filterKeys { it in globalOnlyFields }
            val seriesPatch = patch.filterKeys { it !in globalOnlyFields }
            write(globalPatch, false, onError)
            write(seriesPatch, true, onError)
        } else {
            write(patch, false, onError)
        }
    }

    fun clearSeriesOverride(field: String, onError: (Boolean) -> Unit = {}) {
        val patch = linkedMapOf<String, Any>(field to JSONObject.NULL)
        legacyFields[field]?.let { legacy ->
            patch[legacy] = JSONObject.NULL
            legacyFields.filter { (other, alias) -> other != field && alias == legacy }.keys.forEach { other ->
                seriesOverride(other)?.let { patch[other] = it }
            }
        }
        write(patch, true, onError)
    }

    fun clearAllSeriesOverrides(onError: (Boolean) -> Unit = {}) {
        write(series.keys().asSequence().associateWith { JSONObject.NULL }, true, onError)
    }

    fun updateSeriesMangaFilter(filter: ReaderMangaFilter, onError: (Boolean) -> Unit = {}) {
        write(mapOf(FIELD_MANGA_FILTER to filter.sanitize().toJson()), perSeries = true, onError = onError)
    }

    fun saveGlobalMangaFilter(filter: ReaderMangaFilter, onError: (Boolean) -> Unit = {}) {
        write(mapOf(FIELD_MANGA_FILTER to filter.sanitize().toJson()), perSeries = false, onError = onError)
    }

    fun clearSeriesMangaFilter(onError: (Boolean) -> Unit = {}) {
        write(
            linkedMapOf<String, Any>(
                FIELD_MANGA_FILTER to JSONObject.NULL,
                FIELD_DOWNSAMPLE_FILTER to JSONObject.NULL,
            ),
            perSeries = true,
            onError = onError,
        )
    }

    /**
     * Copies the web reader's per-series manga filter into this Android series override.
     * Strictly disabled in e-ink mode and never mutates web reader or global settings.
     */
    fun importWebSeriesMangaFilter(onError: (Boolean) -> Unit = {}): ReaderMangaFilter? {
        if (einkMode) return null
        val imported = webSeriesMangaFilter?.sanitize() ?: return null
        updateSeriesMangaFilter(imported, onError)
        return imported
    }

    fun updateSeriesBubbleConfig(config: ReaderBubbleConfig, onError: (Boolean) -> Unit = {}) {
        write(mapOf(FIELD_BUBBLE_CONFIG to config.sanitize().toJson()), perSeries = true, onError = onError)
    }

    fun updateGlobalBubbleConfig(config: ReaderBubbleConfig, onError: (Boolean) -> Unit = {}) {
        write(mapOf(FIELD_BUBBLE_CONFIG to config.sanitize().toJson()), perSeries = false, onError = onError)
    }

    fun clearSeriesBubbleConfig(onError: (Boolean) -> Unit = {}) {
        write(mapOf(FIELD_BUBBLE_CONFIG to JSONObject.NULL), perSeries = true, onError = onError)
    }

    fun updateGlobalEinkOffload(config: EinkOffloadConfig, onError: (Boolean) -> Unit = {}) {
        if (!einkMode) return
        write(mapOf(FIELD_EINK_OFFLOAD to config.sanitize().toJson()), perSeries = false, onError = onError)
    }

    fun updateSeriesEinkOffload(config: EinkOffloadConfig, onError: (Boolean) -> Unit = {}) {
        if (!einkMode) return
        write(mapOf(FIELD_EINK_OFFLOAD to config.sanitize().toJson()), perSeries = true, onError = onError)
    }

    fun clearSeriesEinkOffload(onError: (Boolean) -> Unit = {}) {
        if (!einkMode) return
        write(mapOf(FIELD_EINK_OFFLOAD to JSONObject.NULL), perSeries = true, onError = onError)
    }

    fun hasSeriesEinkOffloadOverride(): Boolean =
        einkMode && resolveEinkOffloadFrom(series) != null

    fun hasOverride(field: String): Boolean = field !in globalOnlyFields && seriesOverride(field) != null

    private fun seriesOverride(field: String): Any? =
        if (field in webtoonLegacyFields && explicitValue(global, field) != null) explicitValue(series, field)
        else stored(series, field)

    fun hasAnySeriesOverride(): Boolean =
        series.keys().asSequence().any { it !in globalOnlyFields && !series.isNull(it) }

    fun webDefault(): Boolean = !einkMode && (
        stored(global, "useWebReader") as? Boolean ?: ReaderPreferences.useWebReader(api.session)
    )

    private fun write(changes: Map<String, Any>, perSeries: Boolean, onError: (Boolean) -> Unit) {
        if (changes.isEmpty()) return
        val key = if (perSeries) seriesKey else globalKey
        val target = if (perSeries) series else global
        val cacheKey = account to key
        val pending = memory.getOrPut(cacheKey) { linkedMapOf() }
        val edits = changes.mapValues { Edit(it.value) }
        edits.forEach { (field, edit) ->
            apply(target, field, edit.value)
            pending[field] = edit
        }
        while (memory.size > 64) memory.remove(memory.keys.first())

        if (!einkMode) {
            ReaderWrites.scope.launch {
                ReaderWrites.settings.withLock { sync(key, pending, edits, onError) }
            }
            return
        }

        // Keep only the latest unsent value for each field. An in-flight write finishes first.
        val batch = batches.getOrPut(cacheKey) { Batch() }
        batch.edits.putAll(edits)
        batch.job?.cancel()
        batch.job = ReaderWrites.scope.launch {
            delay(250)
            ReaderWrites.settings.withLock {
                batches.remove(cacheKey)
                sync(key, pending, batch.edits, onError)
            }
        }
    }

    private suspend fun sync(
        key: String,
        pending: MutableMap<String, Edit>,
        edits: Map<String, Edit>,
        onError: (Boolean) -> Unit,
    ) {
        val changes = edits.mapValues { it.value.value }
        val webDefault = if (key == ReaderApi.GLOBAL) changes["useWebReader"] as? Boolean else null
        try {
            api.changeSettings(key, JSONObject(changes))
            for ((field, edit) in edits) {
                if (pending[field] === edit) pending.remove(field)
            }
            if (webDefault != null) ReaderPreferences.noteWebReader(api.session, webDefault, false)
        } catch (error: ReaderHttpError) {
            if (einkMode && error.status in 400..499 && error.status !in setOf(401, 409, 429)) {
                if (!warnedUnsupported) onError(true)
                warnedUnsupported = true
            } else {
                if (error.status == 400 && webDefault != null) {
                    ReaderPreferences.noteWebReader(api.session, webDefault, true)
                }
                if (error.status != 400 || changes.size != 1 || webDefault == null) onError(false)
            }
        } catch (_: IOException) {
            onError(false)
        }
    }

    companion object {
        private const val WEB_SERIES_PREFIX = "webui.reader.series."
        private const val FIELD_MANGA_FILTER = "mangaFilter"
        private const val FIELD_DOWNSAMPLE_FILTER = "downsampleFilter"
        private const val FIELD_BUBBLE_CONFIG = "bubbleConfig"
        private const val FIELD_EINK_OFFLOAD = "einkOffload"

        private val globalOnlyFields = setOf("useWebReader", "waterRippleMode")

        private class Edit(val value: Any)
        private class Batch {
            val edits = linkedMapOf<String, Edit>()
            var job: Job? = null
        }
        private val standardDefaults = ReaderConfigSnapshot()
        private val einkDefaults = ReaderConfigSnapshot(
            background = ReaderBackground.WHITE,
            downsampleFilter = DownsampleFilter.OFF,
            mangaFilter = ReaderMangaFilter(
                antiMoire = migrateLegacyDownsampleFilter(DownsampleFilter.OFF),
            ),
            pageTransitions = false,
            flashEveryPages = EinkDefaultFlashInterval,
        )
        private val memory = LinkedHashMap<Pair<Pair<String, String>, String>, MutableMap<String, Edit>>(16, .75f, true)
        private val batches = mutableMapOf<Pair<Pair<String, String>, String>, Batch>()
        private val webtoonLegacyFields = mapOf(
            "cropBordersWebtoon" to "cropBorders",
            "webtoonTapLayout" to "tapLayout",
            "webtoonTapInvert" to "tapInvert",
        )
        private val legacyFields = mapOf(
            "cropBordersPager" to "cropBorders",
            "spreadCombine" to "spread",
            "pagerTapLayout" to "tapLayout",
            "pagerTapInvert" to "tapInvert",
            "fullscreen" to "immersive",
            "drawUnderCutout" to "avoidCutout",
            "customBrightness" to "brightness",
            "customBrightnessValue" to "brightness",
            "grayscale" to "filter",
            "invertedColors" to "filter",
            FIELD_MANGA_FILTER to FIELD_DOWNSAMPLE_FILTER,
        ) + webtoonLegacyFields

        private fun resolveMangaFilterFrom(settings: JSONObject): ReaderMangaFilter? {
            explicitValue(settings, FIELD_MANGA_FILTER)?.let { raw ->
                ReaderMangaFilter.fromJsonOrNull(raw)?.let { return it }
            }
            (explicitValue(settings, FIELD_DOWNSAMPLE_FILTER) as? String)?.let { raw ->
                DownsampleFilter.entries.find { it.name == raw }?.let { legacy ->
                    return ReaderMangaFilter(antiMoire = migrateLegacyDownsampleFilter(legacy))
                }
            }
            return null
        }

        private fun resolveBubbleConfigFrom(settings: JSONObject): ReaderBubbleConfig? =
            explicitValue(settings, FIELD_BUBBLE_CONFIG)?.let(ReaderBubbleConfig::fromJsonOrNull)

        private fun resolveEinkOffloadFrom(settings: JSONObject): EinkOffloadConfig? =
            explicitValue(settings, FIELD_EINK_OFFLOAD)?.let(EinkOffloadConfig::fromJsonOrNull)

        private fun extractWebSeriesMangaFilter(all: JSONObject, key: String): ReaderMangaFilter? {
            val container = parseFilterJsonObject(all.optJSONObject(key)?.opt("value")) ?: return null
            parseFilterJsonObject(container.opt(FIELD_MANGA_FILTER))?.let {
                return ReaderMangaFilter.fromJson(it)
            }
            parseFilterJsonObject(container.opt("customFilter"))?.let { custom ->
                parseFilterJsonObject(custom.opt(FIELD_MANGA_FILTER))?.let {
                    return ReaderMangaFilter.fromJson(it)
                }
            }
            parseFilterJsonObject(container.opt("webUI_customFilter"))?.let { custom ->
                parseFilterJsonObject(custom.opt(FIELD_MANGA_FILTER))?.let {
                    return ReaderMangaFilter.fromJson(it)
                }
            }
            return null
        }

        private fun explicitValue(settings: JSONObject, field: String): Any? =
            settings.opt(field).takeUnless { settings.isNull(field) }

        private fun stored(settings: JSONObject, field: String): Any? {
            explicitValue(settings, field)?.let { return it }
            val legacy = legacyFields[field] ?: return null
            val value = explicitValue(settings, legacy)
            return when (field) {
                "drawUnderCutout" -> (value as? Boolean)?.not()
                "customBrightness" -> (value as? Number)?.toInt()?.let { it > 0 }
                "customBrightnessValue" -> (value as? Number)?.toInt()?.takeIf { settings.isNull("customBrightness") }
                "grayscale" -> legacyFilter(value)?.let { it == "GRAY" }
                "invertedColors" -> legacyFilter(value)?.let { it == "INVERT" }
                else -> value
            }
        }

        private fun legacyFilter(value: Any?): String? =
            (value as? String)?.takeIf { it in listOf("NONE", "GRAY", "INVERT", "WARM") }

        private fun apply(target: JSONObject, field: String, value: Any) {
            if (value == JSONObject.NULL) target.remove(field) else target.put(field, value)
        }

        private inline fun <reified T : Enum<T>> choice(raw: String?, fallback: T): T =
            enumValues<T>().find { it.name == raw } ?: fallback
    }
}

internal data class SeriesReadingDirection(
    val serverMode: ReadingMode? = null,
    val webtoonTag: Boolean = false,
    val serverModeLocked: Boolean = false,
) {
    // Explicit directions bypass webtoon inference.
    fun detectWebtoon(config: ReaderConfigSnapshot?, bookHint: ReadingMode? = null): Boolean =
        serverMode == null && bookHint.manualMode() == null && !webtoonTag &&
            config?.seriesMode.manualMode() == null && config?.globalMode.manualMode() == null

    fun resolve(
        config: ReaderConfigSnapshot?,
        inferredWebtoon: Boolean,
        includeSeries: Boolean = true,
        bookHint: ReadingMode? = null,
    ): ReadingMode {
        val serverTakesPrecedence = serverMode != null && (
            serverModeLocked || serverMode == ReadingMode.WEBTOON || serverMode == ReadingMode.VERTICAL
        )
        return (if (includeSeries) config?.seriesMode.manualMode() else null)
            ?: (if (serverTakesPrecedence) serverMode else null)
            ?: bookHint.manualMode()
            ?: serverMode
            ?: config?.globalMode.manualMode()
            ?: if (webtoonTag || inferredWebtoon) ReadingMode.WEBTOON else ReadingMode.RIGHT_TO_LEFT
    }

    private fun ReadingMode?.manualMode() = takeUnless { it == ReadingMode.DEFAULT }

    companion object {
        fun fromMetadata(
            metadata: JSONObject,
            explicitDirectionSupported: Boolean,
            readingDirectionLock: Boolean = metadata.optBoolean("readingDirectionLock"),
        ): SeriesReadingDirection {
            val mode = when (metadata.optString("readingDirection").trim().uppercase(Locale.ROOT)) {
                "WEBTOON" -> ReadingMode.WEBTOON
                "VERTICAL" -> ReadingMode.VERTICAL
                // Legacy MangaAlpha servers sent unlocked LTR for unset series.
                "LEFT_TO_RIGHT" -> ReadingMode.LEFT_TO_RIGHT.takeIf {
                    explicitDirectionSupported || readingDirectionLock
                }
                "RIGHT_TO_LEFT" -> ReadingMode.RIGHT_TO_LEFT
                else -> null
            }
            val tags = sequenceOf(metadata.optJSONArray("tags"), metadata.optJSONArray("genres"))
                .filterNotNull().flatMap { source -> (0 until source.length()).asSequence().map(source::optString) }
            val hasWebtoonTag = tags.any { tag ->
                val lower = tag.lowercase(Locale.ROOT)
                listOf("webtoon", "条漫", "條漫", "条带", "長條", "长条", "scroll comic", "웹툰").any(lower::contains)
            }
            return SeriesReadingDirection(
                serverMode = mode,
                webtoonTag = hasWebtoonTag,
                serverModeLocked = readingDirectionLock && mode != null,
            )
        }
    }
}
