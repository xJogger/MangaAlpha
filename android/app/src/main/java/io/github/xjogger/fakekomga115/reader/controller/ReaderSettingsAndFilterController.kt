// INVARIANT(§6.5, §6.12)

package io.github.xjogger.fakekomga115.reader.controller

import android.app.Activity
import android.widget.Toast
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import io.github.xjogger.fakekomga115.i18n.AppErrorMessages
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderHttpError
import io.github.xjogger.fakekomga115.reader.data.ReaderSeries
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadCapabilities
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadConfig
import io.github.xjogger.fakekomga115.reader.model.NativeReaderSettings
import io.github.xjogger.fakekomga115.reader.model.ReaderBubbleConfig
import io.github.xjogger.fakekomga115.reader.model.ReaderConfigSnapshot
import io.github.xjogger.fakekomga115.reader.model.ReaderMangaFilter
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.model.SeriesReadingDirection
import io.github.xjogger.fakekomga115.reader.model.SharedPreferencesSeriesOverrideStore
import io.github.xjogger.fakekomga115.reader.model.SpreadCombineMode
import io.github.xjogger.fakekomga115.reader.model.TapLayout
import io.github.xjogger.fakekomga115.reader.model.migrateLegacyDownsampleFilter
import io.github.xjogger.fakekomga115.reader.model.readEinkOffloadConfigPref
import io.github.xjogger.fakekomga115.reader.model.writeEinkOffloadConfigPref
import io.github.xjogger.fakekomga115.reader.ui.EinkReaderQuickSheetActions
import io.github.xjogger.fakekomga115.reader.ui.EinkReaderQuickSheetHostState
import io.github.xjogger.fakekomga115.reader.viewer.DownsampleFilter
import io.github.xjogger.fakekomga115.resolveEffectiveMangaFilter
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs
import io.github.xjogger.fakekomga115.shell.EinkDeviceProbe
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import org.json.JSONObject

internal interface ReaderSettingsHost {
    val activity: Activity
    val readerScope: CoroutineScope
    val api: ReaderApi
    val seriesId: String
    val isEinkMode: Boolean
    val isClosing: Boolean
    val isDestroyed: Boolean
    val isResumed: Boolean
    val isReady: Boolean
    val isStatusVisible: Boolean
    val book: ReaderBook?
    val page: Int
    val selectedPage: Int?
    val hasPrefetchJob: Boolean
    val effectiveMode: ReadingMode
    val readingDirection: SeriesReadingDirection
    val bookReadingDirectionHint: ReadingMode?
    fun onSeriesTitleLoaded(title: String)
    fun onReadingDirectionLoaded(direction: SeriesReadingDirection)
    fun onBackgroundSettingChanged()
    fun onShowGuideChanged(visible: Boolean)
    fun onFlashSettingChanged()
    fun onCancelInspecting()
    fun onConfigRefreshedForMagnifier(updated: ReaderConfigSnapshot)
    fun onApplyBrightness()
    fun onApplyAppearance()
    fun onRenderViewer()
    fun onSyncFreeLoupeHost()
    fun onInspectWebtoon()
    fun onPrefetchNext()
    fun toast(message: String)
}

/**
 * Manages per-series / global reader setting overrides, live manga filter preview & persistence,
 * `eink_offload_v1` capabilities/settings sync, and no-ADB e-ink hardware probe callbacks for
 * [io.github.xjogger.fakekomga115.NativeReaderActivity].
 */
internal class ReaderSettingsAndFilterController(
    private val host: ReaderSettingsHost,
) {
    var settings: NativeReaderSettings? = null
        private set
    var config by mutableStateOf<ReaderConfigSnapshot?>(null)
        private set
    var settingsConfig by mutableStateOf<ReaderConfigSnapshot?>(null)
        private set
    var colorPreview by mutableStateOf<Pair<String, Int>?>(null)
        private set
    var mangaFilterPreview by mutableStateOf<ReaderMangaFilter?>(null)
        private set
    var compareOriginal by mutableStateOf(false)
        private set
    var perSeries by mutableStateOf(true)
        private set
    var settingsRevision by mutableIntStateOf(0)
        private set
    var offloadCapabilities by mutableStateOf<EinkOffloadCapabilities?>(null)
        private set
    private var offloadCapabilitiesJob: Job? = null
    private var offloadCapabilitiesResolved = false
    var einkProbeBaselineMarked by mutableStateOf(EinkDeviceProbe.hasBaseline())
        private set
    var einkProbeBusy by mutableStateOf(false)
        private set
    private var einkProbeJob: Job? = null
    val einkQuickSheetHost = EinkReaderQuickSheetHostState()
    val isEinkQuickSheetOpen: Boolean
        get() = einkQuickSheetHost.activeSheet != null

    val isOffloadCapabilitiesPending: Boolean
        get() = host.isEinkMode &&
            config?.einkOffload?.enabled == true &&
            offloadCapabilities == null &&
            !offloadCapabilitiesResolved &&
            offloadCapabilitiesJob?.isActive == true

    fun displayEffects(colorTabVisible: Boolean): ReaderConfigSnapshot? =
        (if (colorTabVisible) settingsConfig ?: config else config)?.let(::previewConfig)

    fun clearPreviews() {
        colorPreview = null
        mangaFilterPreview = null
        compareOriginal = false
        einkQuickSheetHost.dismiss()
    }

    suspend fun fetchRawSettings(): JSONObject? = try {
        host.api.settings()
    } catch (cancel: CancellationException) {
        throw cancel
    } catch (error: ReaderHttpError) {
        when {
            error.status == 400 -> JSONObject()
            error.status in SESSION_ERRORS -> throw error
            else -> null
        }
    } catch (_: Exception) {
        null
    }

    suspend fun applyConfiguration(series: ReaderSeries, rawSettings: JSONObject?) {
        val metadata = series.data.optJSONObject("metadata") ?: JSONObject()
        host.onSeriesTitleLoaded(metadata.optString("title").ifBlank { series.data.optString("name") })
        host.onReadingDirectionLoaded(
            SeriesReadingDirection.fromMetadata(
                metadata = metadata,
                explicitDirectionSupported = series.explicitDirectionSupported,
                readingDirectionLock = series.readingDirectionLock,
            ),
        )

        val preferences = NativeReaderSettings(
            api = host.api,
            seriesId = host.seriesId,
            einkMode = host.isEinkMode,
            localEinkOffloadFallback = if (host.isEinkMode) readEinkOffloadConfigPref(host.activity) else null,
            overrideStore = SharedPreferencesSeriesOverrideStore.forContext(host.activity),
        )
        if (rawSettings != null) {
            preferences.loadFrom(rawSettings)
            if (host.isEinkMode) {
                writeEinkOffloadConfigPref(host.activity, preferences.snapshot(perSeriesView = false).einkOffload)
            }
        } else {
            preferences.loadFromLocalFallback()
        }
        settings = preferences
        refreshSettings()
    }

    fun fetchEinkOffloadCapabilitiesAsync() {
        if (!host.isEinkMode || host.isClosing || offloadCapabilitiesJob?.isActive == true) return
        offloadCapabilitiesResolved = false
        offloadCapabilitiesJob = host.readerScope.launch {
            val caps = try {
                host.api.fetchEinkOffloadCapabilities()
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (_: Exception) {
                null
            }
            if (host.isClosing || host.isDestroyed || !host.api.session.current()) return@launch
            offloadCapabilitiesResolved = true
            val changed = offloadCapabilities != caps
            if (changed) {
                offloadCapabilities = caps
                if (!host.isStatusVisible && host.book != null) {
                    host.onApplyAppearance()
                    host.onRenderViewer()
                }
            }
            if (!host.isStatusVisible && host.book != null && host.isResumed && host.isReady && host.selectedPage == host.page) {
                host.onInspectWebtoon()
                if (changed || !host.hasPrefetchJob) {
                    host.onPrefetchNext()
                }
            }
        }
    }

    fun refreshSettings() {
        val preferences = settings ?: return
        val old = config
        val updated = preferences.snapshot()
        val previousMode = host.effectiveMode
        if (old?.background != updated.background) host.onBackgroundSettingChanged()
        config = updated
        settingsConfig = preferences.snapshot(perSeriesView = perSeries)
        settingsRevision++
        val currentMode = host.effectiveMode
        val webtoon = currentMode.isWebtoonType
        val tapSettingsChanged = old?.let {
            previousMode != currentMode ||
                (if (webtoon) it.webtoonTapLayout != updated.webtoonTapLayout || it.webtoonTapInvert != updated.webtoonTapInvert
                else it.pagerTapLayout != updated.pagerTapLayout || it.pagerTapInvert != updated.pagerTapInvert)
        } ?: true
        val tapLayout = if (webtoon) updated.webtoonTapLayout else updated.pagerTapLayout
        if (updated.showTapZonesOverlay && tapLayout != TapLayout.DISABLED) {
            if (old?.showTapZonesOverlay != true || tapSettingsChanged) host.onShowGuideChanged(true)
        } else {
            host.onShowGuideChanged(false)
        }
        if (old == null || old.flashOnPageChange != updated.flashOnPageChange ||
            old.flashEveryPages != updated.flashEveryPages || old.flashColor != updated.flashColor ||
            old.flashDurationMillis != updated.flashDurationMillis
        ) {
            host.onFlashSettingChanged()
        }
        if (!host.readingDirection.detectWebtoon(updated, host.bookReadingDirectionHint)) {
            host.onCancelInspecting()
        }
        host.onConfigRefreshedForMagnifier(updated)
        host.onApplyAppearance()
        host.onRenderViewer()
        host.onSyncFreeLoupeHost()
        host.onInspectWebtoon()
    }

    fun changeSettingsScope(useSeries: Boolean) {
        perSeries = useSeries
        clearPreviews()
        settingsConfig = settings?.snapshot(perSeriesView = perSeries)
        host.onApplyAppearance()
    }

    fun changeSetting(field: String, value: Any, useSeries: Boolean) {
        colorPreview = null
        if (host.isClosing || !host.api.session.current()) return
        val baseMangaFilter = if (field == "downsampleFilter") {
            settings?.snapshot(perSeriesView = useSeries)?.mangaFilter ?: ReaderMangaFilter.DEFAULT
        } else {
            null
        }
        settings?.update(field, value, useSeries, ::settingsSyncError)
        if (field == "downsampleFilter") {
            val legacy = (value as? String)?.let { name -> DownsampleFilter.entries.find { it.name == name } }
            if (legacy != null) {
                val base = baseMangaFilter ?: ReaderMangaFilter.DEFAULT
                val synced = base.copy(antiMoire = migrateLegacyDownsampleFilter(legacy))
                if (useSeries) settings?.updateSeriesMangaFilter(synced, ::settingsSyncError)
                else settings?.saveGlobalMangaFilter(synced, ::settingsSyncError)
            }
        }
        refreshSettings()
    }

    fun clearSettingOverride(field: String) {
        if (host.isClosing || !host.api.session.current()) return
        colorPreview = null
        mangaFilterPreview = null
        settings?.clearSeriesOverride(field, ::settingsSyncError)
        refreshSettings()
    }

    fun clearAllSettingOverrides() {
        if (host.isClosing || !host.api.session.current()) return
        clearPreviews()
        settings?.clearAllSeriesOverrides(::settingsSyncError)
        refreshSettings()
    }

    fun updateMangaFilter(filter: ReaderMangaFilter) {
        if (host.isClosing || !host.api.session.current()) return
        mangaFilterPreview = null
        val sanitized = resolveEffectiveMangaFilter(filter, host.isEinkMode, compareOriginal = false)
        if (perSeries) settings?.updateSeriesMangaFilter(sanitized, ::settingsSyncError)
        else settings?.saveGlobalMangaFilter(sanitized, ::settingsSyncError)
        refreshSettings()
    }

    fun previewMangaFilter(filter: ReaderMangaFilter?) {
        if (host.isClosing) return
        mangaFilterPreview = filter?.let { resolveEffectiveMangaFilter(it, host.isEinkMode, compareOriginal = false) }
        host.onApplyAppearance()
    }

    fun saveGlobalMangaFilter(filter: ReaderMangaFilter) {
        if (host.isClosing || !host.api.session.current()) return
        mangaFilterPreview = null
        val sanitized = resolveEffectiveMangaFilter(filter, host.isEinkMode, compareOriginal = false)
        settings?.saveGlobalMangaFilter(sanitized, ::settingsSyncError)
        if (perSeries && settings?.snapshot()?.hasSeriesMangaFilter == true) {
            settings?.clearSeriesMangaFilter(::settingsSyncError)
        }
        refreshSettings()
        host.toast("已设为全局默认滤镜")
    }

    fun clearSeriesMangaFilter() {
        if (host.isClosing || !host.api.session.current()) return
        mangaFilterPreview = null
        settings?.clearSeriesMangaFilter(::settingsSyncError)
        refreshSettings()
        host.toast("已清除本系列滤镜覆盖")
    }

    fun importWebSeriesFilter() {
        if (host.isEinkMode || host.isClosing || !host.api.session.current()) return
        val imported = settings?.importWebSeriesMangaFilter(::settingsSyncError) ?: return
        mangaFilterPreview = null
        refreshSettings()
        if (imported.hasActiveFilter()) host.toast("已复制网页端本系列滤镜")
        else host.toast("已复制网页端本系列滤镜（原图）")
    }

    fun updateCompareOriginal(active: Boolean) {
        if (compareOriginal == active) return
        compareOriginal = active
        host.onApplyAppearance()
    }

    fun updateBubbleConfig(updated: ReaderBubbleConfig, useSeries: Boolean) {
        if (host.isClosing || !host.api.session.current()) return
        val clean = updated.sanitize()
        if (useSeries) settings?.updateSeriesBubbleConfig(clean, ::settingsSyncError)
        else settings?.updateGlobalBubbleConfig(clean, ::settingsSyncError)
        refreshSettings()
    }

    fun clearSeriesBubbleConfig() {
        if (host.isClosing || !host.api.session.current()) return
        settings?.clearSeriesBubbleConfig(::settingsSyncError)
        refreshSettings()
    }

    fun updateEinkOffload(updated: EinkOffloadConfig, useSeries: Boolean) {
        if (!host.isEinkMode || host.isClosing || !host.api.session.current()) return
        val clean = updated.sanitize()
        if (useSeries) {
            settings?.updateSeriesEinkOffload(clean, ::settingsSyncError)
        } else {
            settings?.updateGlobalEinkOffload(clean, ::settingsSyncError)
            writeEinkOffloadConfigPref(host.activity, clean)
        }
        refreshSettings()
    }

    fun clearSeriesEinkOffload() {
        if (!host.isEinkMode || host.isClosing || !host.api.session.current()) return
        settings?.clearSeriesEinkOffload(::settingsSyncError)
        refreshSettings()
    }

    fun toggleCrop() {
        val snapshot = config ?: return
        val webtoon = host.effectiveMode.isWebtoonType
        val field = if (webtoon) "cropBordersWebtoon" else "cropBordersPager"
        val enabled = !(if (webtoon) snapshot.cropBordersWebtoon else snapshot.cropBordersPager)
        changeSetting(field, enabled, perSeries || settings?.hasOverride(field) == true)
        host.toast(if (enabled) "已开启自动裁白边" else "已关闭自动裁白边")
    }

    fun previewSetting(field: String, value: Int) {
        colorPreview = field to value
        if (field == "customBrightnessValue") host.onApplyBrightness()
    }

    fun previewConfig(snapshot: ReaderConfigSnapshot): ReaderConfigSnapshot {
        var result = snapshot
        colorPreview?.let { (field, value) ->
            result = when (field) {
                "customBrightnessValue" -> result.copy(customBrightnessValue = value)
                "colorFilterR" -> result.copy(colorFilterR = value)
                "colorFilterG" -> result.copy(colorFilterG = value)
                "colorFilterB" -> result.copy(colorFilterB = value)
                "colorFilterA" -> result.copy(colorFilterA = value)
                else -> result
            }
        }
        mangaFilterPreview?.let { preview ->
            result = result.copy(mangaFilter = preview)
        }
        if (compareOriginal) {
            result = result.copy(
                mangaFilter = ReaderMangaFilter.DEFAULT,
                colorFilterEnabled = false,
                grayscale = false,
                invertedColors = false,
            )
        }
        return result
    }

    fun syncEinkProbeBaselineStatus() {
        einkProbeBaselineMarked = EinkDeviceProbe.hasBaseline()
    }

    fun markEinkProbeBaseline() {
        if (!host.isEinkMode || host.isClosing || einkProbeBusy) return
        einkProbeBusy = true
        val appContext = host.activity.applicationContext ?: host.activity
        einkProbeJob = host.readerScope.launch {
            try {
                withContext(Dispatchers.IO) { EinkDeviceProbe.markBaseline(appContext) }
                einkProbeBaselineMarked = EinkDeviceProbe.hasBaseline()
                host.toast("已记录硬件基线，请切到系统阅读器翻页后切回上报")
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (_: Exception) {
                host.toast("记录基线失败，请重试")
            } finally {
                einkProbeBusy = false
            }
        }
    }

    fun reportEinkProbe() {
        if (!host.isEinkMode || host.isClosing || einkProbeBusy) return
        einkProbeBusy = true
        val appContext = host.activity.applicationContext ?: host.activity
        val session = host.api.session
        val knownUid = host.api.userId
        val appDeviceId = AppBootstrapPrefs(host.activity).deviceId()
        einkProbeJob = host.readerScope.launch {
            try {
                val result = withContext(Dispatchers.IO) {
                    EinkDeviceProbe.probeAndUpload(appContext, session, knownUid, appDeviceId)
                }
                if (!host.isClosing && !host.isDestroyed) {
                    Toast.makeText(
                        host.activity,
                        AppErrorMessages.localizeProbeUploadMessage(result.statusCode, result.message),
                        if (result.ok) Toast.LENGTH_SHORT else Toast.LENGTH_LONG,
                    ).show()
                }
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (_: Exception) {
                host.toast("硬件探测上报失败，请重试")
            } finally {
                einkProbeBusy = false
            }
        }
    }

    fun buildEinkQuickSheetActions(
        doublePages: Boolean,
        onFullRefresh: () -> Unit,
        onOpenMode: () -> Unit,
        onOpenOrientation: () -> Unit,
        onOpenColorSettings: () -> Unit,
        onOpenFullSettings: () -> Unit,
    ): EinkReaderQuickSheetActions {
        val snapshot = config
        val webtoon = host.effectiveMode.isWebtoonType
        val crop = if (webtoon) snapshot?.cropBordersWebtoon == true else snapshot?.cropBordersPager == true
        val refreshInterval = if (snapshot?.flashOnPageChange == true) {
            snapshot.flashEveryPages.coerceIn(1, 10)
        } else {
            0
        }
        return EinkReaderQuickSheetActions(
            currentMode = host.effectiveMode,
            currentDoublePages = doublePages,
            currentOrientation = snapshot?.orientation,
            cropBorders = crop,
            invertedColors = snapshot?.invertedColors == true,
            einkOffloadConfig = snapshot?.einkOffload,
            refreshIntervalPages = refreshInterval,
            onSelectReadingMode = { mode, enableDoublePages ->
                if (!host.isClosing && host.api.session.current()) {
                    val changes = linkedMapOf<String, Any>("mode" to mode)
                    if (!mode.isWebtoonType) {
                        changes["spreadCombine"] = if (enableDoublePages) SpreadCombineMode.ALWAYS else SpreadCombineMode.NONE
                    }
                    val useSeries = perSeries || settings?.hasOverride("mode") == true ||
                        (!mode.isWebtoonType && settings?.hasOverride("spreadCombine") == true)
                    settings?.updateMany(changes, useSeries, ::settingsSyncError)
                    refreshSettings()
                }
            },
            onSelectOrientation = { orientation ->
                changeSetting("orientation", orientation, perSeries || settings?.hasOverride("orientation") == true)
            },
            onToggleCrop = ::toggleCrop,
            onToggleInvert = {
                val enabled = !(config?.invertedColors == true)
                changeSetting("invertedColors", enabled, perSeries || settings?.hasOverride("invertedColors") == true)
            },
            onSelectContrastPreset = { preset ->
                val base = config?.einkOffload ?: EinkOffloadConfig.DEFAULT
                val next = if (preset != null) {
                    base.clearAdvancedOverrides().copy(enabled = true, preset = preset)
                } else {
                    base.copy(enabled = false)
                }
                updateEinkOffload(next, perSeries)
            },
            onFullRefresh = onFullRefresh,
            onRefreshIntervalChange = { pages ->
                if (!host.isClosing && host.api.session.current()) {
                    val useSeries = perSeries || settings?.hasOverride("flashOnPageChange") == true ||
                        settings?.hasOverride("flashEveryPages") == true
                    val changes: Map<String, Any> = if (pages <= 0) {
                        mapOf("flashOnPageChange" to false)
                    } else {
                        mapOf("flashOnPageChange" to true, "flashEveryPages" to pages.coerceIn(1, 10))
                    }
                    settings?.updateMany(changes, useSeries, ::settingsSyncError)
                    refreshSettings()
                }
            },
            onDarkModeChange = { host.onApplyAppearance() },
            onOpenModeFallback = onOpenMode,
            onOpenOrientationFallback = onOpenOrientation,
            onOpenColorSettings = onOpenColorSettings,
            onOpenFullSettings = onOpenFullSettings,
        )
    }

    fun cancelJobs() {
        einkQuickSheetHost.dismiss()
        offloadCapabilitiesJob?.cancel()
        offloadCapabilitiesJob = null
        einkProbeJob?.cancel()
        einkProbeJob = null
    }

    private fun settingsSyncError(unsupportedEinkSettings: Boolean) {
        host.toast(if (unsupportedEinkSettings) "当前服务端版本不支持保存电纸书独立阅读设置" else "阅读设置暂未同步")
    }

    private companion object {
        val SESSION_ERRORS = setOf(401, 403, 409)
    }
}
