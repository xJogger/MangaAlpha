// SPDX-License-Identifier: Apache-2.0
// Reader settings sheet adapted from Mihon v0.21.3 (Mihon Open Source Project).
package io.github.xjogger.fakekomga115.reader.ui

import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.PrimaryTabRow
import androidx.compose.material3.Slider
import androidx.compose.material3.Switch
import androidx.compose.material3.Tab
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.PathEffect
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.i18n.LocalAppLanguage
import io.github.xjogger.fakekomga115.i18n.ctr
import io.github.xjogger.fakekomga115.i18n.ctrOption
import io.github.xjogger.fakekomga115.i18n.ctrf
import io.github.xjogger.fakekomga115.reader.data.LowBandwidthState
import io.github.xjogger.fakekomga115.reader.model.BubbleDisplayStyle
import io.github.xjogger.fakekomga115.reader.model.BubbleTriggerMode
import io.github.xjogger.fakekomga115.reader.model.ColorFilterBlendMode
import io.github.xjogger.fakekomga115.reader.model.EinkDefaultFlashInterval
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadCapabilities
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadConfig
import io.github.xjogger.fakekomga115.reader.model.FlashColor
import io.github.xjogger.fakekomga115.reader.model.MagnifierMode
import io.github.xjogger.fakekomga115.reader.model.MangaFilterPresetId
import io.github.xjogger.fakekomga115.reader.model.NavBarMode
import io.github.xjogger.fakekomga115.reader.model.ReaderBackground
import io.github.xjogger.fakekomga115.reader.model.ReaderBubbleConfig
import io.github.xjogger.fakekomga115.reader.model.ReaderConfigSnapshot
import io.github.xjogger.fakekomga115.reader.model.ReaderLevelFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderMangaFilter
import io.github.xjogger.fakekomga115.reader.model.ReaderOrientation
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.model.ResizeInterpolationMode
import io.github.xjogger.fakekomga115.reader.model.ScaleType
import io.github.xjogger.fakekomga115.reader.model.SpreadCombineMode
import io.github.xjogger.fakekomga115.reader.model.TapInvert
import io.github.xjogger.fakekomga115.reader.model.TapLayout
import io.github.xjogger.fakekomga115.reader.model.ZoomStart
import io.github.xjogger.fakekomga115.reader.viewer.DownsampleFilter
import java.util.Locale
import kotlin.math.abs
import kotlin.math.roundToInt

internal enum class ReaderQuickSetting { MODE, ORIENTATION }

internal data class ReaderSettingControls(
    val perSeries: Boolean,
    val onScope: (Boolean) -> Unit,
    val hasOverride: (String) -> Boolean,
    val hasAnyOverride: Boolean,
    val onClear: (String) -> Unit,
    val onReset: () -> Unit,
    val onChange: (String, Any, Boolean) -> Unit,
    val onPreview: (String, Int) -> Unit,
) {
    fun change(field: String, value: Any) = onChange(field, value, perSeries)
}

internal const val ReaderColorTab = 2

private val MONO_TINT_SWATCHES = listOf(
    "#ffffff" to "纯白",
    "#f3ead8" to "暖纸",
    "#e8dfc8" to "复古米黄",
    "#d8e6df" to "淡绿护眼",
    "#dbe4f0" to "冷蓝",
    "#f5d8c8" to "棕褐",
)

private val TONE_DARK_SWATCHES = listOf(
    "#1c1917" to "炭墨",
    "#1f1b16" to "暖棕黑",
    "#17202a" to "深靛蓝",
    "#2b1e16" to "深褐",
    "#0f172a" to "夜蓝",
)

private val TONE_LIGHT_SWATCHES = listOf(
    "#f3ead8" to "暖纸白",
    "#f2ead9" to "护眼米白",
    "#e7f0e6" to "淡青纸",
    "#e6edf7" to "柔冷白",
    "#f7e8d8" to "柔和杏",
)

private val BUBBLE_ZOOM_OPTIONS = listOf(
    ReaderBubbleConfig.AUTO_ZOOM to "自动适配",
    2.0f to "2.0x",
    2.5f to "2.5x",
    3.0f to "3.0x",
)

private val FREE_LOUPE_ZOOM_PRESETS = listOf(
    1.5f to "1.5x",
    2.2f to "2.2x",
    3.0f to "3.0x",
    4.0f to "4.0x",
)

@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun ReaderSettingsSheet(
    config: ReaderConfigSnapshot,
    effectiveMode: ReadingMode,
    fallbackMode: ReadingMode,
    controls: ReaderSettingControls,
    selectedTab: Int,
    onTabChange: (Int) -> Unit,
    onDismiss: () -> Unit,
    showLowBandwidth: Boolean = false,
    lowBandwidthState: LowBandwidthState? = null,
    savingLowBandwidth: Boolean = false,
    onLowBandwidthChange: (Boolean) -> Unit = {},
    waterRippleSupported: Boolean = EinkWaterRipple.process.isSupported,
    onMarkEinkProbeBaseline: (() -> Unit)? = null,
    onReportEinkProbe: (() -> Unit)? = null,
    einkProbeBaselineMarked: Boolean = false,
    einkProbeBusy: Boolean = false,
    onMangaFilterChange: ((ReaderMangaFilter) -> Unit)? = null,
    onMangaFilterPreview: ((ReaderMangaFilter?) -> Unit)? = null,
    onSaveGlobalMangaFilter: ((ReaderMangaFilter) -> Unit)? = null,
    onClearSeriesMangaFilter: (() -> Unit)? = null,
    onImportWebSeriesFilter: (() -> Unit)? = null,
    onCompareOriginalChange: ((Boolean) -> Unit)? = null,
    onBubbleConfigChange: ((ReaderBubbleConfig) -> Unit)? = null,
    onClearSeriesBubbleConfig: (() -> Unit)? = null,
    hasBubbleOverride: Boolean = false,
    bubbleUnavailableReason: String? = null,
    einkOffloadCapabilities: EinkOffloadCapabilities? = null,
    onEinkOffloadChange: ((EinkOffloadConfig) -> Unit)? = null,
    onClearSeriesEinkOffload: (() -> Unit)? = null,
    hasEinkOffloadOverride: Boolean = false,
) {
    @Suppress("UNUSED_VARIABLE")
    val activeLang = LocalAppLanguage.current
    val einkMode = LocalReaderEinkMode.current
    val colorPreview = selectedTab == ReaderColorTab
    val scrim = if (colorPreview || einkMode) Color.Transparent else Color.Black.copy(alpha = 0.48f)
    var sliderDragging by remember(selectedTab) { mutableStateOf(false) }
    var comparingOriginal by remember(selectedTab) { mutableStateOf(false) }
    var offloadAdvancedExpanded by remember(selectedTab, controls.perSeries) { mutableStateOf(false) }

    DisposableEffect(selectedTab) {
        onDispose {
            onCompareOriginalChange?.invoke(false)
            onMangaFilterPreview?.invoke(null)
        }
    }

    val blocks = SettingBlocks(einkMode).apply {
        when (selectedTab) {
            0 -> readingModePage(config, effectiveMode, fallbackMode, controls)
            1 -> {
                if (einkMode) {
                    generalSettingsPage(
                        config = config,
                        controls = controls,
                        showWaterRipple = waterRippleSupported && effectiveMode.isHorizontalPaged,
                        showLowBandwidth = showLowBandwidth,
                        lowBandwidthState = lowBandwidthState,
                        savingLowBandwidth = savingLowBandwidth,
                        onLowBandwidthChange = onLowBandwidthChange,
                        onMarkEinkProbeBaseline = onMarkEinkProbeBaseline,
                        onReportEinkProbe = onReportEinkProbe,
                        einkProbeBaselineMarked = einkProbeBaselineMarked,
                        einkProbeBusy = einkProbeBusy,
                        onBubbleConfigChange = onBubbleConfigChange,
                        onClearSeriesBubbleConfig = onClearSeriesBubbleConfig,
                        hasBubbleOverride = hasBubbleOverride,
                        bubbleUnavailableReason = bubbleUnavailableReason,
                    )
                } else {
                    if (showLowBandwidth) {
                        lowBandwidthBlocks(lowBandwidthState, savingLowBandwidth, onLowBandwidthChange)
                    }
                    generalSettingsPage(
                        config = config,
                        controls = controls,
                        showWaterRipple = waterRippleSupported && effectiveMode.isHorizontalPaged,
                        onMarkEinkProbeBaseline = onMarkEinkProbeBaseline,
                        onReportEinkProbe = onReportEinkProbe,
                        einkProbeBaselineMarked = einkProbeBaselineMarked,
                        einkProbeBusy = einkProbeBusy,
                        onBubbleConfigChange = onBubbleConfigChange,
                        onClearSeriesBubbleConfig = onClearSeriesBubbleConfig,
                        hasBubbleOverride = hasBubbleOverride,
                        bubbleUnavailableReason = bubbleUnavailableReason,
                    )
                }
            }
            ReaderColorTab -> {
                if (einkMode) {
                    if (onEinkOffloadChange != null) {
                        items += einkOffloadSettingBlocks(
                            config = config.einkOffload,
                            capabilities = einkOffloadCapabilities,
                            advancedExpanded = offloadAdvancedExpanded,
                            onToggleAdvancedExpanded = { offloadAdvancedExpanded = !offloadAdvancedExpanded },
                            onConfigChange = onEinkOffloadChange,
                            hasSeriesOverride = controls.perSeries && hasEinkOffloadOverride,
                            onClearSeriesOverride = onClearSeriesEinkOffload,
                        )
                    }
                    einkColorFilterPage(
                        config = config,
                        controls = controls,
                        onMangaFilterChange = onMangaFilterChange,
                    )
                } else {
                    add {
                        ColorFilterAccordionPanel(
                            config = config,
                            controls = controls,
                            onMangaFilterChange = onMangaFilterChange,
                            onMangaFilterPreview = onMangaFilterPreview,
                            onSaveGlobalMangaFilter = onSaveGlobalMangaFilter,
                            onClearSeriesMangaFilter = onClearSeriesMangaFilter,
                            onImportWebSeriesFilter = onImportWebSeriesFilter,
                            comparingOriginal = comparingOriginal,
                            onCompareOriginalChange = { active ->
                                comparingOriginal = active
                                onCompareOriginalChange?.invoke(active)
                            },
                            onDraggingChange = { dragging ->
                                sliderDragging = dragging
                            },
                        )
                    }
                }
            }
        }
    }
    if (einkMode) {
        key(selectedTab, controls.perSeries) {
            val scope = einkScopeBlocks(controls)
            EinkModalSheet(
                onDismiss, ctr("阅读设置"), scrim, colorPreview,
                header = { ReaderSettingsTabs(selectedTab, onTabChange) },
                blocks = scope + blocks.items,
                pinnedCount = scope.size,
                compactHeader = { ReaderSettingsTabs(selectedTab, onTabChange, onDismiss) },
            )
        }
    } else {
        val height = LocalConfiguration.current.screenHeightDp.dp * if (colorPreview) 0.55f else 0.82f
        val sheetAlpha = if (colorPreview && (sliderDragging || comparingOriginal)) 0.25f else 1f
        ReaderModalSheet(onDismiss, scrim, clearDim = true, containerAlpha = sheetAlpha) {
            Column(Modifier.fillMaxWidth().heightIn(max = height)) {
                ScopeControls(controls)
                ReaderSettingsTabs(selectedTab, onTabChange)
                key(selectedTab, controls.perSeries) {
                    Column(
                        Modifier.fillMaxWidth().verticalScroll(rememberScrollState())
                            .padding(horizontal = 16.dp, vertical = 8.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        blocks.items.forEach { it() }
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun ReaderSettingsTabs(
    selectedTab: Int,
    onTabChange: (Int) -> Unit,
    onDismiss: (() -> Unit)? = null,
) {
    val labels = listOf(ctr("阅读模式"), ctr("常规"), ctr("色彩滤镜"))
    if (LocalReaderEinkMode.current) {
        val colors = MaterialTheme.colorScheme
        Row(
            Modifier.fillMaxWidth().padding(horizontal = if (onDismiss == null) 16.dp else 8.dp),
            horizontalArrangement = Arrangement.spacedBy(if (onDismiss == null) 0.dp else 4.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Row(Modifier.weight(1f).selectableGroup()) {
                labels.forEachIndexed { index, label ->
                    val selected = selectedTab == index
                    val weight = if (onDismiss == null) 1f else label.length + 1f
                    Box(
                        Modifier.weight(weight).heightIn(min = 32.dp)
                            .background(if (selected) colors.primary else colors.surface)
                            .border(1.dp, colors.outline)
                            .selectable(selected = selected, role = Role.Tab, onClick = { onTabChange(index) })
                            .padding(4.dp),
                        contentAlignment = Alignment.Center,
                    ) {
                        Text(
                            label, color = if (selected) colors.onPrimary else colors.onSurface,
                            style = MaterialTheme.typography.labelMedium, textAlign = TextAlign.Center,
                        )
                    }
                }
            }
            if (onDismiss != null) EinkButton(ctr("关闭"), onClick = onDismiss)
        }
    } else {
        PrimaryTabRow(
            selectedTabIndex = selectedTab,
            containerColor = MaterialTheme.colorScheme.surfaceContainerHigh,
            contentColor = MaterialTheme.colorScheme.onSurface,
        ) {
            labels.forEachIndexed { index, label ->
                Tab(
                    selected = selectedTab == index,
                    onClick = { onTabChange(index) },
                    selectedContentColor = MaterialTheme.colorScheme.primary,
                    unselectedContentColor = MaterialTheme.colorScheme.onSurface,
                    text = { Text(label) },
                )
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun ReaderQuickSettingsSheet(
    setting: ReaderQuickSetting,
    config: ReaderConfigSnapshot,
    effectiveMode: ReadingMode,
    effectiveOrientation: ReaderOrientation,
    fallbackMode: ReadingMode,
    controls: ReaderSettingControls,
    onDismiss: () -> Unit,
) {
    @Suppress("UNUSED_VARIABLE")
    val activeLang = LocalAppLanguage.current
    val isMode = setting == ReaderQuickSetting.MODE
    val label = if (isMode) ctr("阅读模式") else ctr("屏幕旋转")
    val current = if (isMode) ctr(effectiveMode.label) else ctr(effectiveOrientation.label)
    val einkMode = LocalReaderEinkMode.current
    val blocks = SettingBlocks(einkMode).apply {
        if (isMode) {
            choices(null, "mode", config.mode, ReadingMode.entries, { modeLabel(it, fallbackMode) }, controls, onDismiss)
        } else {
            choices(null, "orientation", config.orientation, ReaderOrientation.entries, { AppStrings.tr(it.label) }, controls, onDismiss)
        }
    }
    val currentBlock: @Composable () -> Unit = {
        Text(
            ctrf("当前：%s", current),
            Modifier.padding(vertical = 4.dp),
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            style = MaterialTheme.typography.bodySmall,
        )
    }
    if (einkMode) {
        key(controls.perSeries) {
            EinkModalSheet(onDismiss, label, blocks = listOf(currentBlock) + einkScopeBlocks(controls) + blocks.items)
        }
    } else {
        ReaderModalSheet(onDismiss) {
            Column(Modifier.fillMaxWidth().verticalScroll(rememberScrollState()).padding(bottom = 16.dp)) {
                Column(Modifier.padding(horizontal = 16.dp)) {
                    Text(label, style = MaterialTheme.typography.titleLarge)
                    currentBlock()
                }
                ScopeControls(controls)
                Column(Modifier.padding(horizontal = 16.dp)) { blocks.items.forEach { it() } }
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun ReaderModalSheet(
    onDismiss: () -> Unit,
    scrim: Color = Color.Black.copy(alpha = 0.32f),
    clearDim: Boolean = false,
    containerAlpha: Float = 1f,
    content: @Composable () -> Unit,
) {
    val clampedAlpha = containerAlpha.coerceIn(0.2f, 1f)
    val baseContainer = MaterialTheme.colorScheme.surfaceContainerHigh
    ModalBottomSheet(
        onDismissRequest = onDismiss,
        modifier = if (clampedAlpha < 1f) Modifier.alpha(clampedAlpha) else Modifier,
        sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true),
        containerColor = if (clampedAlpha < 1f) baseContainer.copy(alpha = clampedAlpha) else baseContainer,
        contentColor = MaterialTheme.colorScheme.onSurface,
        scrimColor = scrim,
    ) {
        ReaderSheetSystemBars(clearDim)
        content()
    }
}

private fun einkScopeBlocks(controls: ReaderSettingControls): List<@Composable () -> Unit> = buildList {
    add {
        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            EinkButton(ctr("当前系列"), selected = controls.perSeries) {
                if (!controls.perSeries) controls.onScope(true)
            }
            EinkButton(ctr("全局默认"), selected = !controls.perSeries) {
                if (controls.perSeries) controls.onScope(false)
            }
        }
    }
    if (controls.hasAnyOverride) add { EinkButton(ctr("重置本系列覆盖"), onClick = controls.onReset) }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ScopeControls(controls: ReaderSettingControls) {
    FlowRow(
        Modifier.fillMaxWidth().padding(horizontal = 16.dp),
        horizontalArrangement = Arrangement.spacedBy(8.dp),
        verticalArrangement = Arrangement.Center,
    ) {
        ReaderFilterChip(
            selected = controls.perSeries,
            onClick = { if (!controls.perSeries) controls.onScope(true) },
            label = { Text(ctr("当前系列")) },
        )
        ReaderFilterChip(
            selected = !controls.perSeries,
            onClick = { if (controls.perSeries) controls.onScope(false) },
            label = { Text(ctr("全局默认")) },
        )
        if (controls.hasAnyOverride) {
            ReaderTextButton(onClick = controls.onReset) { Text(ctr("重置本系列覆盖")) }
        }
    }
}

private fun SettingBlocks.readingModePage(
    config: ReaderConfigSnapshot,
    effectiveMode: ReadingMode,
    fallbackMode: ReadingMode,
    controls: ReaderSettingControls,
) {
    choices(AppStrings.tr("阅读模式"), "mode", config.mode, ReadingMode.entries, { modeLabel(it, fallbackMode) }, controls)
    choices(AppStrings.tr("屏幕旋转"), "orientation", config.orientation, ReaderOrientation.entries, { AppStrings.tr(it.label) }, controls)
    if (effectiveMode.isWebtoonType) {
        numberSetting(AppStrings.tr("侧边留白"), "webtoonSidePadding", config.webtoonSidePadding, 0..25, controls, suffix = "%")
        toggle(AppStrings.tr("双击缩放"), "webtoonDoubleTapZoom", config.webtoonDoubleTapZoom, controls)
        toggle(AppStrings.tr("禁止缩小至原宽以下"), "webtoonDisableZoomOut", config.webtoonDisableZoomOut, controls)
        toggle(AppStrings.tr("自动裁切白边"), "cropBordersWebtoon", config.cropBordersWebtoon, controls)
        toggle(AppStrings.tr("宽幅双页自动拆分"), "webtoonDualPageSplit", config.webtoonDualPageSplit, controls)
        if (config.webtoonDualPageSplit) {
            toggle(AppStrings.tr("反转拆分顺序"), "webtoonDualPageInvert", config.webtoonDualPageInvert, controls)
        } else {
            toggle(AppStrings.tr("旋转宽幅双页适配屏幕"), "webtoonDualPageRotate", config.webtoonDualPageRotate, controls)
            if (config.webtoonDualPageRotate) {
                toggle(AppStrings.tr("反向旋转 180°"), "webtoonDualPageRotateInvert", config.webtoonDualPageRotateInvert, controls)
            }
        }
        choices(AppStrings.tr("点击区域方案"), "webtoonTapLayout", config.webtoonTapLayout, TapLayout.entries, { AppStrings.tr(it.label) }, controls)
        choices(AppStrings.tr("点击区翻转"), "webtoonTapInvert", config.webtoonTapInvert, TapInvert.entries, { AppStrings.tr(it.label) }, controls)
    } else {
        choices(AppStrings.tr("缩放类型"), "scaleType", config.scaleType, ScaleType.entries, { AppStrings.tr(it.label) }, controls)
        choices(AppStrings.tr("缩放起始位置"), "zoomStart", config.zoomStart, ZoomStart.entries, { AppStrings.tr(it.label) }, controls)
        toggle(AppStrings.tr("横屏自动缩放宽图"), "landscapeZoom", config.landscapeZoom, controls)
        toggle(AppStrings.tr("点击翻页优先平移宽图"), "navigateToPan", config.navigateToPan, controls)
        toggle(AppStrings.tr("自动裁切白边"), "cropBordersPager", config.cropBordersPager, controls)
        toggle(AppStrings.tr("宽幅双页自动拆分"), "dualPageSplit", config.dualPageSplit, controls)
        if (config.dualPageSplit) {
            toggle(AppStrings.tr("反转拆分顺序"), "dualPageInvert", config.dualPageInvert, controls)
        } else {
            toggle(AppStrings.tr("旋转宽幅双页适配屏幕"), "dualPageRotateToFit", config.dualPageRotateToFit, controls)
            if (config.dualPageRotateToFit) {
                toggle(AppStrings.tr("反向旋转 180°"), "dualPageRotateToFitInvert", config.dualPageRotateToFitInvert, controls)
            }
            choices(AppStrings.tr("单页并排合并双页"), "spreadCombine", config.spreadCombine, SpreadCombineMode.entries, { AppStrings.trContext("opt", it.label) }, controls)
            if (config.spreadCombine != SpreadCombineMode.NONE) {
                toggle(AppStrings.tr("双页首页单放"), "shiftDoublePages", config.shiftDoublePages, controls)
            }
        }
        choices(AppStrings.tr("点击区域方案"), "pagerTapLayout", config.pagerTapLayout, TapLayout.entries, { AppStrings.tr(it.label) }, controls)
        choices(AppStrings.tr("点击区翻转"), "pagerTapInvert", config.pagerTapInvert, TapInvert.entries, { AppStrings.tr(it.label) }, controls)
    }
}

private const val LowBandwidthScope = "账号级同步，适用于两种模式"

private fun SettingBlocks.lowBandwidthBlocks(
    state: LowBandwidthState?,
    saving: Boolean,
    onChange: (Boolean) -> Unit,
) {
    val scopeText = AppStrings.tr(LowBandwidthScope)
    val detail = when {
        state?.policy == "force_on" -> AppStrings.tr("管理员已全服强制开启")
        state == null -> AppStrings.tr("当前服务器的省流设置不可用")
        else -> null
    }
    val inlineDescriptions = if (einkMode) emptyList() else listOfNotNull(scopeText, detail)
    add { LowBandwidthToggle(state, saving, onChange, inlineDescriptions) }
    if (einkMode) {
        add { LowBandwidthDescription(scopeText) }
        if (detail != null) add { LowBandwidthDescription(detail) }
    }
}

@Composable
private fun LowBandwidthToggle(
    state: LowBandwidthState?,
    saving: Boolean,
    onChange: (Boolean) -> Unit,
    descriptions: List<String>,
) {
    val forced = state?.policy == "force_on"
    val checked = forced || state?.effective == true
    val enabled = state != null && !forced && !saving
    Row(
        Modifier.fillMaxWidth().heightIn(min = 48.dp).toggleable(
            value = checked, enabled = enabled, role = Role.Switch, onValueChange = onChange,
        ),
        horizontalArrangement = Arrangement.spacedBy(8.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Column(Modifier.weight(1f)) {
            Text(ctr("省流模式（压缩至 1280px）"), style = MaterialTheme.typography.bodyMedium)
            for (description in descriptions) LowBandwidthDescription(description)
        }
        SettingSwitch(checked, enabled)
    }
}

@Composable
private fun LowBandwidthDescription(text: String) {
    Text(text, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
}

private fun SettingBlocks.generalSettingsPage(
    config: ReaderConfigSnapshot,
    controls: ReaderSettingControls,
    showWaterRipple: Boolean,
    showLowBandwidth: Boolean = false,
    lowBandwidthState: LowBandwidthState? = null,
    savingLowBandwidth: Boolean = false,
    onLowBandwidthChange: (Boolean) -> Unit = {},
    onMarkEinkProbeBaseline: (() -> Unit)? = null,
    onReportEinkProbe: (() -> Unit)? = null,
    einkProbeBaselineMarked: Boolean = false,
    einkProbeBusy: Boolean = false,
    onBubbleConfigChange: ((ReaderBubbleConfig) -> Unit)? = null,
    onClearSeriesBubbleConfig: (() -> Unit)? = null,
    hasBubbleOverride: Boolean = false,
    bubbleUnavailableReason: String? = null,
) {
    if (einkMode) {
        // Common e-ink controls aligned across Android and KOReader (D3).
        toggle(AppStrings.tr("显示底部页码"), "showPageNumber", config.showPageNumber, controls)
        toggle(AppStrings.tr("始终显示切卷过渡页"), "alwaysShowChapterTransition", config.alwaysShowChapterTransition, controls)
        toggle(AppStrings.tr("显示点击区引导"), "showTapZonesOverlay", config.showTapZonesOverlay, controls)
        toggle(AppStrings.tr("反转音量键"), "invertVolumeKeys", config.invertVolumeKeys, controls)
        toggle(AppStrings.tr("全刷消残影频率"), "flashOnPageChange", config.flashOnPageChange, controls)
        if (config.flashOnPageChange) {
            numberSetting(AppStrings.tr("全刷间隔"), "flashEveryPages", config.flashEveryPages, 1..10, controls, suffix = AppStrings.tr(" 页"))
        } else {
            add { Text(ctrf("默认每 %d 次翻页全刷一次。", EinkDefaultFlashInterval), style = MaterialTheme.typography.bodySmall) }
        }
        // Android-specific e-ink controls.
        if (showLowBandwidth) {
            lowBandwidthBlocks(lowBandwidthState, savingLowBandwidth, onLowBandwidthChange)
        }
        choices(AppStrings.tr("缩放采样"), "downsampleFilter", config.downsampleFilter, DownsampleFilter.entries, { AppStrings.tr(it.label) }, controls)
        if (showWaterRipple) {
            choices(
                AppStrings.tr("水波纹翻页"), "waterRippleMode", config.waterRippleMode, WaterRippleMode.entries, { AppStrings.trContext("opt", it.label) },
                controls.copy(perSeries = false),
            )
        }
        toggle(AppStrings.tr("全屏沉浸模式"), "fullscreen", config.fullscreen, controls)
        if (config.fullscreen) toggle(AppStrings.tr("延伸至刘海/挖孔区域"), "drawUnderCutout", config.drawUnderCutout, controls)
        toggle(AppStrings.tr("保持屏幕常亮"), "keepScreenOn", config.keepScreenOn, controls)
        choices(AppStrings.tr("页码按钮位置"), "navBarMode", config.navBarMode, NavBarMode.entries, { AppStrings.tr(it.label) }, controls)
        if (config.navBarMode != NavBarMode.BOTTOM) {
            numberSetting(AppStrings.tr("侧栏高度"), "verticalNavHeightPercent", config.verticalNavHeightPercent, 65..100, controls, suffix = "%")
            if (config.navBarMode == NavBarMode.PORTRAIT_VERTICAL || config.navBarMode == NavBarMode.LANDSCAPE_VERTICAL) {
                toggle(AppStrings.tr("侧栏靠右"), "verticalNavSideRight", config.verticalNavSideRight, controls)
            }
        }
        bubbleSettingsBlocks(
            bubbleConfig = config.bubbleConfig,
            controls = controls,
            onBubbleConfigChange = onBubbleConfigChange,
            onClearSeriesBubbleConfig = onClearSeriesBubbleConfig,
            hasBubbleOverride = hasBubbleOverride,
            bubbleUnavailableReason = bubbleUnavailableReason,
        )
        if (onMarkEinkProbeBaseline != null && onReportEinkProbe != null) {
            add { Text(ctr("墨水屏硬件探测（免 ADB）"), style = MaterialTheme.typography.titleSmall) }
            add {
                Text(
                    when {
                        einkProbeBusy -> ctr("正在探测并上报硬件信息…")
                        einkProbeBaselineMarked -> ctr("已记录基线，切换系统阅读器翻页后可切回上报")
                        else -> ctr("先记录基线，切到系统阅读器翻页后再切回上报")
                    },
                    style = MaterialTheme.typography.bodySmall,
                )
            }
            add {
                EinkButton(ctr("记录基线（翻页前点）"), Modifier.fillMaxWidth(), enabled = !einkProbeBusy) {
                    onMarkEinkProbeBaseline()
                }
            }
            add {
                EinkButton(ctr("探测并上报硬件信息"), Modifier.fillMaxWidth(), enabled = !einkProbeBusy) {
                    onReportEinkProbe()
                }
            }
        }
        return
    }
    choices(AppStrings.tr("背景颜色"), "background", config.background, ReaderBackground.entries, { AppStrings.tr(it.label) }, controls)
    choices(AppStrings.tr("缩放采样"), "downsampleFilter", config.downsampleFilter, DownsampleFilter.entries, { AppStrings.tr(it.label) }, controls)
    toggle(AppStrings.tr("翻页平滑动画"), "pageTransitions", config.pageTransitions, controls)
    if (showWaterRipple) {
        choices(
            AppStrings.tr("水波纹翻页"), "waterRippleMode", config.waterRippleMode, WaterRippleMode.entries, { AppStrings.trContext("opt", it.label) },
            controls.copy(perSeries = false),
        )
    }
    toggle(AppStrings.tr("显示底部页码"), "showPageNumber", config.showPageNumber, controls)
    toggle(AppStrings.tr("全屏沉浸模式"), "fullscreen", config.fullscreen, controls)
    if (config.fullscreen) toggle(AppStrings.tr("延伸至刘海/挖孔区域"), "drawUnderCutout", config.drawUnderCutout, controls)
    toggle(AppStrings.tr("保持屏幕常亮"), "keepScreenOn", config.keepScreenOn, controls)
    toggle(AppStrings.tr("始终显示切卷过渡页"), "alwaysShowChapterTransition", config.alwaysShowChapterTransition, controls)
    toggle(AppStrings.tr("显示点击区彩色引导"), "showTapZonesOverlay", config.showTapZonesOverlay, controls)
    choices(AppStrings.tr("进度滑块位置"), "navBarMode", config.navBarMode, NavBarMode.entries, { AppStrings.tr(it.label) }, controls)
    if (config.navBarMode != NavBarMode.BOTTOM) {
        numberSetting(AppStrings.tr("侧面滑块高度"), "verticalNavHeightPercent", config.verticalNavHeightPercent, 65..100, controls, suffix = "%")
        if (config.navBarMode == NavBarMode.PORTRAIT_VERTICAL || config.navBarMode == NavBarMode.LANDSCAPE_VERTICAL) {
            toggle(AppStrings.tr("侧面滑块靠右"), "verticalNavSideRight", config.verticalNavSideRight, controls)
        }
    }
    toggle(AppStrings.tr("音量键翻页"), "volumeKeys", config.volumeKeys, controls)
    if (config.volumeKeys) toggle(AppStrings.tr("反转音量键"), "invertVolumeKeys", config.invertVolumeKeys, controls)
    bubbleSettingsBlocks(
        bubbleConfig = config.bubbleConfig,
        controls = controls,
        onBubbleConfigChange = onBubbleConfigChange,
        onClearSeriesBubbleConfig = onClearSeriesBubbleConfig,
        hasBubbleOverride = hasBubbleOverride,
        bubbleUnavailableReason = bubbleUnavailableReason,
    )
    toggle(AppStrings.tr("墨水屏刷新消残影"), "flashOnPageChange", config.flashOnPageChange, controls)
    if (config.flashOnPageChange) {
        choices(AppStrings.tr("闪屏颜色"), "flashColor", config.flashColor, FlashColor.entries, { AppStrings.tr(it.label) }, controls)
        numberSetting(AppStrings.tr("闪屏时长"), "flashDurationMillis", config.flashDurationMillis, 100..1500, controls, step = 50, suffix = " ms")
        numberSetting(AppStrings.tr("闪屏间隔"), "flashEveryPages", config.flashEveryPages, 1..10, controls, suffix = AppStrings.tr(" 页"))
    }
    add { Text(ctr("默认阅读器"), style = MaterialTheme.typography.titleSmall) }
    add { DefaultReaderChoices(config, controls) }
}

private fun SettingBlocks.bubbleSettingsBlocks(
    bubbleConfig: ReaderBubbleConfig,
    controls: ReaderSettingControls,
    onBubbleConfigChange: ((ReaderBubbleConfig) -> Unit)?,
    onClearSeriesBubbleConfig: (() -> Unit)?,
    hasBubbleOverride: Boolean,
    bubbleUnavailableReason: String? = null,
) {
    val safeBubble = bubbleConfig.sanitize()
    val unavailable = bubbleUnavailableReason != null
    val update: (ReaderBubbleConfig) -> Unit = { next ->
        onBubbleConfigChange?.invoke(next.sanitize())
    }
    if (einkMode) {
        val effectiveChecked = !unavailable && safeBubble.isSmartBubbleActive
        add {
            val colors = MaterialTheme.colorScheme
            Row(
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Row(
                    Modifier.weight(1f)
                        .heightIn(min = 36.dp)
                        .toggleable(
                            value = effectiveChecked,
                            enabled = !unavailable,
                            role = Role.Switch,
                            onValueChange = {
                                update(
                                    safeBubble.withMagnifierMode(
                                        if (it) MagnifierMode.SMART_BUBBLE else MagnifierMode.OFF,
                                    ),
                                )
                            },
                        ),
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Column(Modifier.weight(1f)) {
                        Text(
                            ctr("气泡点击放大"),
                            style = MaterialTheme.typography.bodyMedium,
                            color = colors.onSurface,
                        )
                        if (bubbleUnavailableReason != null) {
                            Text(
                                ctr(bubbleUnavailableReason),
                                style = MaterialTheme.typography.bodySmall,
                                color = colors.onSurfaceVariant,
                            )
                        }
                    }
                    if (unavailable) {
                        Text(
                            ctr("不可用"),
                            Modifier
                                .background(colors.surface)
                                .border(1.dp, colors.outline)
                                .padding(horizontal = 8.dp, vertical = 4.dp),
                            style = MaterialTheme.typography.labelMedium,
                            color = colors.onSurface,
                        )
                    } else {
                        SettingSwitch(effectiveChecked, enabled = true)
                    }
                }
                if (!unavailable && controls.perSeries && hasBubbleOverride && onClearSeriesBubbleConfig != null) {
                    EinkButton(ctr("沿用全局"), onClick = onClearSeriesBubbleConfig)
                }
            }
        }
        if (unavailable || !safeBubble.isSmartBubbleActive) return
        add { Text(ctr("气泡展示样式"), style = MaterialTheme.typography.titleSmall) }
        BubbleDisplayStyle.entries.chunked(2).forEach { row ->
            add {
                Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(4.dp)) {
                    row.forEach { style ->
                        EinkButton(ctr(style.label), Modifier.weight(1f), selected = safeBubble.displayStyle == style) {
                            update(safeBubble.copy(displayStyle = style))
                        }
                    }
                }
            }
        }
        add { Text(ctr("气泡触发方式"), style = MaterialTheme.typography.titleSmall) }
        BubbleTriggerMode.entries.chunked(2).forEach { row ->
            add {
                Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(4.dp)) {
                    row.forEach { mode ->
                        EinkButton(ctr(mode.label), Modifier.weight(1f), selected = safeBubble.triggerMode == mode) {
                            update(safeBubble.copy(triggerMode = mode))
                        }
                    }
                }
            }
        }
        add { Text(ctr("气泡默认倍率"), style = MaterialTheme.typography.titleSmall) }
        BUBBLE_ZOOM_OPTIONS.chunked(2).forEach { row ->
            add {
                Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(4.dp)) {
                    row.forEach { (zoomValue, label) ->
                        val selected = isZoomOptionSelected(safeBubble, zoomValue)
                        EinkButton(ctr(label), Modifier.weight(1f), selected = selected) {
                            update(safeBubble.copy(zoom = zoomValue))
                        }
                    }
                }
            }
        }
        add {
            SimpleToggleRow(
                title = ctr("显示气泡轮廓提示"),
                checked = safeBubble.showOutlines,
                onCheckedChange = { update(safeBubble.copy(showOutlines = it)) },
            )
        }
        return
    }

    val effectiveMode = if (unavailable && safeBubble.isSmartBubbleActive) {
        MagnifierMode.OFF
    } else {
        safeBubble.magnifierMode
    }
    add {
        Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween,
            ) {
                Text(ctr("页面局部放大"), style = MaterialTheme.typography.titleSmall)
                if (controls.perSeries && hasBubbleOverride && onClearSeriesBubbleConfig != null) {
                    ReaderTextButton(onClick = onClearSeriesBubbleConfig) { Text(ctr("沿用全局")) }
                }
            }
            @OptIn(ExperimentalLayoutApi::class)
            FlowRow(
                Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                for (mode in MagnifierMode.entries) {
                    val disabled = mode == MagnifierMode.SMART_BUBBLE && unavailable
                    ReaderFilterChip(
                        selected = effectiveMode == mode,
                        onClick = {
                            if (!disabled) {
                                update(safeBubble.withMagnifierMode(mode))
                            }
                        },
                        label = { Text(ctrOption(mode.label)) },
                        modifier = Modifier
                            .testTag("magnifier_mode_${mode.wireValue}")
                            .then(if (disabled) Modifier.alpha(0.45f) else Modifier),
                        enabled = !disabled,
                    )
                }
            }
            if (bubbleUnavailableReason != null) {
                Text(
                    ctrf("%s（普通局部放大镜仍可正常使用）", ctr(bubbleUnavailableReason)),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            when (effectiveMode) {
                MagnifierMode.OFF -> Unit
                MagnifierMode.SMART_BUBBLE -> {
                    Text(ctr("气泡展示样式"), style = MaterialTheme.typography.titleSmall)
                    @OptIn(ExperimentalLayoutApi::class)
                    FlowRow(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        for (style in BubbleDisplayStyle.entries) {
                            ReaderFilterChip(
                                selected = safeBubble.displayStyle == style,
                                onClick = { update(safeBubble.copy(displayStyle = style)) },
                                label = { Text(ctr(style.label)) },
                            )
                        }
                    }
                    Text(ctr("气泡触发方式"), style = MaterialTheme.typography.titleSmall)
                    @OptIn(ExperimentalLayoutApi::class)
                    FlowRow(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        for (mode in BubbleTriggerMode.entries) {
                            ReaderFilterChip(
                                selected = safeBubble.triggerMode == mode,
                                onClick = { update(safeBubble.copy(triggerMode = mode)) },
                                label = { Text(ctrOption(mode.label)) },
                            )
                        }
                    }
                    Text(ctr("气泡默认倍率"), style = MaterialTheme.typography.titleSmall)
                    @OptIn(ExperimentalLayoutApi::class)
                    FlowRow(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        BUBBLE_ZOOM_OPTIONS.forEach { (zoomValue, label) ->
                            ReaderFilterChip(
                                selected = isZoomOptionSelected(safeBubble, zoomValue),
                                onClick = { update(safeBubble.copy(zoom = zoomValue)) },
                                label = { Text(ctr(label)) },
                            )
                        }
                    }
                    SimpleToggleRow(
                        title = ctr("显示气泡轮廓提示"),
                        checked = safeBubble.showOutlines,
                        onCheckedChange = { update(safeBubble.copy(showOutlines = it)) },
                    )
                }
                MagnifierMode.FREE_LOUPE -> {
                    val loupeZoom = safeBubble.effectiveFreeLoupeZoom
                    val loupeSliderDesc = ctr("局部放大镜倍率")
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.SpaceBetween,
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Text(ctr("放大倍率"), style = MaterialTheme.typography.titleSmall)
                        Text(
                            text = FreeLoupeGeometry.formatZoomBadge(loupeZoom),
                            style = MaterialTheme.typography.labelLarge,
                            color = MaterialTheme.colorScheme.primary,
                            modifier = Modifier.testTag("free_loupe_zoom_value"),
                        )
                    }
                    Slider(
                        value = loupeZoom,
                        onValueChange = { raw ->
                            val snapped = ((raw * 10f).roundToInt() / 10f).coerceIn(
                                ReaderBubbleConfig.MIN_FREE_LOUPE_ZOOM,
                                ReaderBubbleConfig.MAX_FREE_LOUPE_ZOOM,
                            )
                            if (abs(snapped - loupeZoom) >= 0.05f) {
                                update(safeBubble.copy(freeLoupeZoom = snapped))
                            }
                        },
                        valueRange = ReaderBubbleConfig.MIN_FREE_LOUPE_ZOOM..ReaderBubbleConfig.MAX_FREE_LOUPE_ZOOM,
                        steps = 24,
                        modifier = Modifier
                            .fillMaxWidth()
                            .testTag("free_loupe_zoom_slider")
                            .semantics { contentDescription = loupeSliderDesc },
                    )
                    @OptIn(ExperimentalLayoutApi::class)
                    FlowRow(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        FREE_LOUPE_ZOOM_PRESETS.forEach { (presetZoom, label) ->
                            ReaderFilterChip(
                                selected = abs(loupeZoom - presetZoom) < 0.05f,
                                onClick = { update(safeBubble.copy(freeLoupeZoom = presetZoom)) },
                                label = { Text(label) },
                                modifier = Modifier.testTag("free_loupe_zoom_preset_$label"),
                            )
                        }
                    }
                    Text(
                        text = ctr("在漫画页面长按并拖动即可局部放大，双指缩放不受影响；单页保存/设封面请点顶/底栏页面操作"),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.testTag("free_loupe_hint"),
                    )
                }
            }
        }
    }
}

private fun isZoomOptionSelected(config: ReaderBubbleConfig, optionZoom: Float): Boolean =
    if (optionZoom <= 0f) config.isAutoZoom else !config.isAutoZoom && abs(config.zoom - optionZoom) < 0.05f

@Composable
private fun DefaultReaderChoices(config: ReaderConfigSnapshot, controls: ReaderSettingControls) {
    Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
        ReaderFilterChip(
            !config.useWebReader,
            onClick = { controls.onChange("useWebReader", false, false) },
            label = { Text(ctr("原生 Mihon 阅读器")) },
        )
        ReaderFilterChip(
            config.useWebReader,
            onClick = { controls.onChange("useWebReader", true, false) },
            label = { Text(ctr("网页内置阅读器")) },
        )
    }
}

/**
 * E-ink dedicated filter tab: strictly hides web-filter import, color presets,
 * HSV, monochrome tint, duotone, and color-select; offers only anti-moire resampling,
 * 1D Level clean-contrast (click-step controls), brightness, legacy RGBA, grayscale, and invert.
 */
private fun SettingBlocks.einkColorFilterPage(
    config: ReaderConfigSnapshot,
    controls: ReaderSettingControls,
    onMangaFilterChange: ((ReaderMangaFilter) -> Unit)?,
) {
    val filter = config.mangaFilter.sanitize()
    val commitFilter: (ReaderMangaFilter) -> Unit = { next ->
        onMangaFilterChange?.invoke(next.sanitize())
    }
    val isCleanContrast = MangaFilterPresetId.match(filter, includeEink = true) == MangaFilterPresetId.EINK_CLEAN_CONTRAST
    // Group 2: Common local contrast / invert / grayscale controls (D3).
    add {
        Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(4.dp)) {
            EinkButton(ctr("原图关闭"), Modifier.weight(1f), selected = !filter.hasActiveFilter()) {
                commitFilter(ReaderMangaFilter.DEFAULT)
            }
            EinkButton(ctr(MangaFilterPresetId.EINK_CLEAN_CONTRAST.label), Modifier.weight(1f), selected = isCleanContrast) {
                commitFilter(MangaFilterPresetId.EINK_CLEAN_CONTRAST.filter)
            }
        }
    }
    add {
        SimpleToggleRow(
            title = ctr("净底强对比（色阶）"),
            checked = filter.level.enabled,
            onCheckedChange = { enabled ->
                val nextLevel = if (enabled && filter.level.black == 0 && filter.level.white == 100 && filter.level.center == 50) {
                    MangaFilterPresetId.EINK_CLEAN_CONTRAST.filter.level
                } else {
                    filter.level.copy(enabled = enabled)
                }
                commitFilter(filter.copy(level = nextLevel))
            },
        )
    }
    if (filter.level.enabled) {
        add {
            EinkDirectNumberSetting(ctr("输入黑场"), filter.level.black, ReaderLevelFilter.MIN_BLACK..ReaderLevelFilter.MAX_BLACK, "%") { next ->
                commitFilter(filter.copy(level = filter.level.copy(black = next)))
            }
        }
        add {
            EinkDirectNumberSetting(ctr("输入白场"), filter.level.white, ReaderLevelFilter.MIN_WHITE..ReaderLevelFilter.MAX_WHITE, "%") { next ->
                commitFilter(filter.copy(level = filter.level.copy(white = next)))
            }
        }
        add {
            EinkDirectNumberSetting(ctr("伽马中点"), filter.level.center, ReaderLevelFilter.MIN_CENTER..ReaderLevelFilter.MAX_CENTER, "%") { next ->
                commitFilter(filter.copy(level = filter.level.copy(center = next)))
            }
        }
    }
    toggle(AppStrings.tr("反色模式"), "invertedColors", config.invertedColors, controls)
    toggle(AppStrings.tr("灰度模式"), "grayscale", config.grayscale, controls)
    // Android-only local resampling / brightness / RGBA overlay controls.
    add {
        SimpleToggleRow(
            title = ctr("防撞网重采样"),
            checked = filter.antiMoire.enabled,
            onCheckedChange = { enabled ->
                commitFilter(
                    filter.copy(
                        antiMoire = filter.antiMoire.copy(
                            enabled = enabled,
                            descreen = 0,
                            sharpenEnabled = false,
                        ),
                    ),
                )
            },
        )
    }
    if (filter.antiMoire.enabled) {
        add { Text(ctr("重采样核"), style = MaterialTheme.typography.titleSmall) }
        ResizeInterpolationMode.entries.chunked(2).forEach { row ->
            add {
                Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(4.dp)) {
                    row.forEach { mode ->
                        EinkButton(ctr(mode.label), Modifier.weight(1f), selected = filter.antiMoire.interpolation == mode) {
                            commitFilter(
                                filter.copy(
                                    antiMoire = filter.antiMoire.copy(
                                        enabled = true,
                                        interpolation = mode,
                                        descreen = 0,
                                        sharpenEnabled = false,
                                    ),
                                ),
                            )
                        }
                    }
                }
            }
        }
    }
    toggle(AppStrings.tr("自定义亮度"), "customBrightness", config.customBrightness, controls)
    if (config.customBrightness) {
        numberSetting(AppStrings.tr("亮度"), "customBrightnessValue", config.customBrightnessValue, -75..100, controls, suffix = "%", preview = true)
    }
    toggle(AppStrings.tr("色彩滤镜叠加"), "colorFilterEnabled", config.colorFilterEnabled, controls)
    if (config.colorFilterEnabled) {
        numberSetting(AppStrings.tr("红色 R"), "colorFilterR", config.colorFilterR, 0..255, controls, preview = true)
        numberSetting(AppStrings.tr("绿色 G"), "colorFilterG", config.colorFilterG, 0..255, controls, preview = true)
        numberSetting(AppStrings.tr("蓝色 B"), "colorFilterB", config.colorFilterB, 0..255, controls, preview = true)
        numberSetting(AppStrings.tr("不透明度 A"), "colorFilterA", config.colorFilterA, 0..255, controls, preview = true)
        choices(AppStrings.tr("滤镜混合模式"), "colorFilterBlendMode", config.colorFilterBlendMode, ColorFilterBlendMode.entries, { AppStrings.tr(it.label) }, controls)
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ColorFilterAccordionPanel(
    config: ReaderConfigSnapshot,
    controls: ReaderSettingControls,
    onMangaFilterChange: ((ReaderMangaFilter) -> Unit)?,
    onMangaFilterPreview: ((ReaderMangaFilter?) -> Unit)?,
    onSaveGlobalMangaFilter: ((ReaderMangaFilter) -> Unit)?,
    onClearSeriesMangaFilter: (() -> Unit)?,
    onImportWebSeriesFilter: (() -> Unit)?,
    comparingOriginal: Boolean,
    onCompareOriginalChange: (Boolean) -> Unit,
    onDraggingChange: (Boolean) -> Unit,
) {
    var expandedLayer by remember { mutableStateOf<Int?>(null) }
    var draftFilter by remember { mutableStateOf<ReaderMangaFilter?>(null) }
    val activeFilter = (draftFilter ?: config.mangaFilter).sanitize()
    val matchedPreset = MangaFilterPresetId.match(activeFilter, includeEink = false)

    fun commitFilter(next: ReaderMangaFilter) {
        val clean = next.sanitize()
        draftFilter = null
        onDraggingChange(false)
        onMangaFilterPreview?.invoke(null)
        onMangaFilterChange?.invoke(clean)
    }

    fun previewColorFilter(next: ReaderMangaFilter) {
        val clean = next.sanitize()
        draftFilter = clean
        onDraggingChange(true)
        onMangaFilterPreview?.invoke(clean)
    }

    fun draftSpatialFilter(next: ReaderMangaFilter) {
        draftFilter = next.sanitize()
        onDraggingChange(true)
    }

    Column(
        modifier = Modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(6.dp),
    ) {
        // Top action bar: press-and-hold original comparison + web series import + scope save/clear.
        FlowRow(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            CompareOriginalButton(
                active = comparingOriginal,
                onActiveChange = onCompareOriginalChange,
            )
            if (config.webSeriesMangaFilter != null && onImportWebSeriesFilter != null) {
                FilterActionPill(
                    label = ctr("复制网页端本系列滤镜"),
                    testTag = "filter_import_web_series",
                    highlighted = true,
                    onClick = {
                        draftFilter = null
                        onImportWebSeriesFilter()
                    },
                )
            }
            if (controls.perSeries && onSaveGlobalMangaFilter != null) {
                FilterActionPill(
                    label = ctr("设为全局默认"),
                    testTag = "filter_save_global",
                    highlighted = false,
                    onClick = { onSaveGlobalMangaFilter(activeFilter) },
                )
            }
            if (controls.perSeries && config.hasSeriesMangaFilter && onClearSeriesMangaFilter != null) {
                FilterActionPill(
                    label = ctr("清除本系列覆盖"),
                    testTag = "filter_clear_series",
                    highlighted = false,
                    onClick = {
                        draftFilter = null
                        onClearSeriesMangaFilter()
                    },
                )
            }
        }

        // 7-preset horizontal scrollable pill row.
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .testTag("filter_presets_row")
                .horizontalScroll(rememberScrollState()),
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            for (preset in MangaFilterPresetId.standardPresets) {
                ReaderFilterChip(
                    selected = matchedPreset == preset,
                    onClick = { commitFilter(preset.filter) },
                    label = { Text(ctr(preset.label), maxLines = 1, softWrap = false) },
                )
            }
        }

        // Layer 1: Clarity & Anti-Moire.
        val antiMoire = activeFilter.antiMoire
        val layer1Summary = if (!antiMoire.enabled) {
            ctr("已关闭")
        } else {
            val parts = buildList {
                add(ctr(antiMoire.interpolation.label))
                if (antiMoire.descreen > 0) add(ctrf("去网 %d", antiMoire.descreen))
                if (antiMoire.sharpenEnabled && antiMoire.sharpenAmount > 0) add(ctrf("锐化 %d%%", antiMoire.sharpenAmount))
            }
            parts.joinToString(" · ")
        }
        FilterAccordionSection(
            title = ctr("清晰度与防撞网"),
            summary = layer1Summary,
            expanded = expandedLayer == 1,
            testTag = "filter_accordion_1",
            onToggle = { expandedLayer = if (expandedLayer == 1) null else 1 },
        ) {
            SimpleToggleRow(
                title = ctr("启用防撞网与锐化"),
                checked = antiMoire.enabled,
                onCheckedChange = { enabled ->
                    commitFilter(activeFilter.copy(antiMoire = antiMoire.copy(enabled = enabled)))
                },
            )
            Text(ctr("缩放插值核"), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
            FlowRow(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                ReaderFilterChip(
                    selected = !antiMoire.enabled,
                    onClick = { commitFilter(activeFilter.copy(antiMoire = antiMoire.copy(enabled = false))) },
                    label = { Text(ctrOption("关闭")) },
                )
                for (mode in ResizeInterpolationMode.entries) {
                    ReaderFilterChip(
                        selected = antiMoire.enabled && antiMoire.interpolation == mode,
                        onClick = {
                            commitFilter(
                                activeFilter.copy(
                                    antiMoire = antiMoire.copy(enabled = true, interpolation = mode),
                                ),
                            )
                        },
                        label = { Text(ctrOption(mode.label)) },
                    )
                }
            }
            if (antiMoire.enabled) {
                SimpleToggleRow(
                    title = ctr("去网点降噪"),
                    checked = antiMoire.descreen > 0,
                    onCheckedChange = { on ->
                        commitFilter(
                            activeFilter.copy(
                                antiMoire = antiMoire.copy(descreen = if (on) 25 else 0),
                            ),
                        )
                    },
                )
                DirectIntSlider(
                    title = ctr("去网点强度"),
                    value = antiMoire.descreen,
                    range = 0..100,
                    onValueChange = { v -> draftSpatialFilter(activeFilter.copy(antiMoire = antiMoire.copy(descreen = v))) },
                    onValueChangeFinished = { commitFilter(activeFilter) },
                )
                SimpleToggleRow(
                    title = ctr("仅大图缩小时自适应生效（推荐）"),
                    checked = antiMoire.scaleAdaptive,
                    onCheckedChange = { adaptive ->
                        commitFilter(activeFilter.copy(antiMoire = antiMoire.copy(scaleAdaptive = adaptive)))
                    },
                )
                SimpleToggleRow(
                    title = ctr("1:1 点对点保留（DotKeep）"),
                    checked = antiMoire.dotKeep,
                    onCheckedChange = { v -> commitFilter(activeFilter.copy(antiMoire = antiMoire.copy(dotKeep = v))) },
                )
                SimpleToggleRow(
                    title = ctr("USM 锐化"),
                    checked = antiMoire.sharpenEnabled,
                    onCheckedChange = { v -> commitFilter(activeFilter.copy(antiMoire = antiMoire.copy(sharpenEnabled = v))) },
                )
                if (antiMoire.sharpenEnabled) {
                    DirectIntSlider(
                        title = ctr("锐化强度"),
                        value = antiMoire.sharpenAmount,
                        range = 0..200,
                        suffix = "%",
                        onValueChange = { v -> draftSpatialFilter(activeFilter.copy(antiMoire = antiMoire.copy(sharpenAmount = v))) },
                        onValueChangeFinished = { commitFilter(activeFilter) },
                    )
                    DirectFloatSlider(
                        title = ctr("锐化半径"),
                        value = antiMoire.sharpenRadius,
                        min = 0.3f,
                        max = 3.0f,
                        step = 0.1f,
                        suffix = " px",
                        onValueChange = { v -> draftSpatialFilter(activeFilter.copy(antiMoire = antiMoire.copy(sharpenRadius = v))) },
                        onValueChangeFinished = { commitFilter(activeFilter) },
                    )
                    DirectIntSlider(
                        title = ctr("边缘阈值"),
                        value = antiMoire.sharpenThreshold,
                        range = 0..20,
                        onValueChange = { v -> draftSpatialFilter(activeFilter.copy(antiMoire = antiMoire.copy(sharpenThreshold = v))) },
                        onValueChangeFinished = { commitFilter(activeFilter) },
                    )
                }
            }
        }

        // Layer 2: Levels & Color Grading (full NeeView suite).
        val layer2Parts = buildList {
            if (activeFilter.level.enabled) add(ctr("色阶"))
            if (activeFilter.hsv.enabled) add("HSV")
            if (activeFilter.monochrome.enabled) add(ctr("单色"))
            if (activeFilter.colorTone.enabled) add(ctr("双色调"))
            if (activeFilter.colorSelect.enabled) add(ctr("选色"))
        }
        FilterAccordionSection(
            title = ctr("色阶与色调"),
            summary = if (layer2Parts.isEmpty()) ctr("未启用") else layer2Parts.joinToString(" · "),
            expanded = expandedLayer == 2,
            testTag = "filter_accordion_2",
            onToggle = { expandedLayer = if (expandedLayer == 2) null else 2 },
        ) {
            val level = activeFilter.level
            SimpleToggleRow(
                title = ctr("启用色阶调节"),
                checked = level.enabled,
                onCheckedChange = { on -> commitFilter(activeFilter.copy(level = level.copy(enabled = on))) },
            )
            LevelCurvePreview(level = level)
            if (level.enabled) {
                DirectIntSlider(
                    title = ctr("输入黑场"),
                    value = level.black,
                    range = ReaderLevelFilter.MIN_BLACK..ReaderLevelFilter.MAX_BLACK,
                    suffix = "%",
                    onValueChange = { v -> previewColorFilter(activeFilter.copy(level = level.copy(black = v))) },
                    onValueChangeFinished = { commitFilter(activeFilter) },
                )
                DirectIntSlider(
                    title = ctr("输入白场"),
                    value = level.white,
                    range = ReaderLevelFilter.MIN_WHITE..ReaderLevelFilter.MAX_WHITE,
                    suffix = "%",
                    onValueChange = { v -> previewColorFilter(activeFilter.copy(level = level.copy(white = v))) },
                    onValueChangeFinished = { commitFilter(activeFilter) },
                )
                DirectIntSlider(
                    title = ctr("伽马中点"),
                    value = level.center,
                    range = ReaderLevelFilter.MIN_CENTER..ReaderLevelFilter.MAX_CENTER,
                    suffix = "%",
                    onValueChange = { v -> previewColorFilter(activeFilter.copy(level = level.copy(center = v))) },
                    onValueChangeFinished = { commitFilter(activeFilter) },
                )
                DirectIntSlider(
                    title = ctr("输出黑场"),
                    value = level.minimum,
                    range = ReaderLevelFilter.MIN_OUTPUT..ReaderLevelFilter.MAX_OUTPUT_MIN,
                    suffix = "%",
                    onValueChange = { v -> previewColorFilter(activeFilter.copy(level = level.copy(minimum = v))) },
                    onValueChangeFinished = { commitFilter(activeFilter) },
                )
                DirectIntSlider(
                    title = ctr("输出白场"),
                    value = level.maximum,
                    range = ReaderLevelFilter.MIN_OUTPUT_MAX..ReaderLevelFilter.MAX_OUTPUT,
                    suffix = "%",
                    onValueChange = { v -> previewColorFilter(activeFilter.copy(level = level.copy(maximum = v))) },
                    onValueChangeFinished = { commitFilter(activeFilter) },
                )
            }

            HorizontalDivider(color = MaterialTheme.colorScheme.outlineVariant)
            val hsv = activeFilter.hsv
            SimpleToggleRow(
                title = ctr("启用 HSV 色调"),
                checked = hsv.enabled,
                onCheckedChange = { on -> commitFilter(activeFilter.copy(hsv = hsv.copy(enabled = on))) },
            )
            if (hsv.enabled) {
                DirectIntSlider(
                    title = ctr("色相"),
                    value = hsv.hue,
                    range = -180..180,
                    suffix = "°",
                    onValueChange = { v -> previewColorFilter(activeFilter.copy(hsv = hsv.copy(hue = v))) },
                    onValueChangeFinished = { commitFilter(activeFilter) },
                )
                DirectIntSlider(
                    title = ctr("饱和度"),
                    value = hsv.saturation,
                    range = -100..100,
                    onValueChange = { v -> previewColorFilter(activeFilter.copy(hsv = hsv.copy(saturation = v))) },
                    onValueChangeFinished = { commitFilter(activeFilter) },
                )
                DirectIntSlider(
                    title = ctr("明度"),
                    value = hsv.value,
                    range = -100..100,
                    onValueChange = { v -> previewColorFilter(activeFilter.copy(hsv = hsv.copy(value = v))) },
                    onValueChangeFinished = { commitFilter(activeFilter) },
                )
            }

            HorizontalDivider(color = MaterialTheme.colorScheme.outlineVariant)
            val mono = activeFilter.monochrome
            SimpleToggleRow(
                title = ctr("启用单色着色"),
                checked = mono.enabled,
                onCheckedChange = { on -> commitFilter(activeFilter.copy(monochrome = mono.copy(enabled = on))) },
            )
            if (mono.enabled) {
                DirectIntSlider(
                    title = ctr("单色强度"),
                    value = mono.intensity,
                    range = 0..100,
                    suffix = "%",
                    onValueChange = { v -> previewColorFilter(activeFilter.copy(monochrome = mono.copy(intensity = v))) },
                    onValueChangeFinished = { commitFilter(activeFilter) },
                )
                HexColorSwatchRow(
                    title = ctr("着色色调"),
                    selectedHex = mono.tintColor,
                    swatches = MONO_TINT_SWATCHES,
                    onSelect = { hex -> commitFilter(activeFilter.copy(monochrome = mono.copy(tintColor = hex))) },
                )
            }

            HorizontalDivider(color = MaterialTheme.colorScheme.outlineVariant)
            val tone = activeFilter.colorTone
            SimpleToggleRow(
                title = ctr("启用双色调"),
                checked = tone.enabled,
                onCheckedChange = { on -> commitFilter(activeFilter.copy(colorTone = tone.copy(enabled = on))) },
            )
            if (tone.enabled) {
                HexColorSwatchRow(
                    title = ctr("暗部颜色"),
                    selectedHex = tone.darkColor,
                    swatches = TONE_DARK_SWATCHES,
                    onSelect = { hex -> commitFilter(activeFilter.copy(colorTone = tone.copy(darkColor = hex))) },
                )
                HexColorSwatchRow(
                    title = ctr("亮部颜色"),
                    selectedHex = tone.lightColor,
                    swatches = TONE_LIGHT_SWATCHES,
                    onSelect = { hex -> commitFilter(activeFilter.copy(colorTone = tone.copy(lightColor = hex))) },
                )
                DirectIntSlider(
                    title = ctr("着色强度"),
                    value = tone.toneAmount,
                    range = 0..100,
                    suffix = "%",
                    onValueChange = { v -> previewColorFilter(activeFilter.copy(colorTone = tone.copy(toneAmount = v))) },
                    onValueChangeFinished = { commitFilter(activeFilter) },
                )
                DirectIntSlider(
                    title = ctr("去饱和度"),
                    value = tone.desaturation,
                    range = 0..100,
                    suffix = "%",
                    onValueChange = { v -> previewColorFilter(activeFilter.copy(colorTone = tone.copy(desaturation = v))) },
                    onValueChangeFinished = { commitFilter(activeFilter) },
                )
            }

            HorizontalDivider(color = MaterialTheme.colorScheme.outlineVariant)
            val select = activeFilter.colorSelect
            SimpleToggleRow(
                title = ctr("启用色彩选择"),
                checked = select.enabled,
                onCheckedChange = { on -> commitFilter(activeFilter.copy(colorSelect = select.copy(enabled = on))) },
            )
            if (select.enabled) {
                DirectIntSlider(
                    title = ctr("目标色相"),
                    value = select.hue,
                    range = 0..360,
                    suffix = "°",
                    onValueChange = { v -> previewColorFilter(activeFilter.copy(colorSelect = select.copy(hue = v))) },
                    onValueChangeFinished = { commitFilter(activeFilter) },
                )
                DirectIntSlider(
                    title = ctr("保留范围"),
                    value = select.range,
                    range = 0..100,
                    suffix = "%",
                    onValueChange = { v -> previewColorFilter(activeFilter.copy(colorSelect = select.copy(range = v))) },
                    onValueChangeFinished = { commitFilter(activeFilter) },
                )
                DirectIntSlider(
                    title = ctr("衰减曲线"),
                    value = select.curve,
                    range = 1..20,
                    onValueChange = { v -> previewColorFilter(activeFilter.copy(colorSelect = select.copy(curve = v))) },
                    onValueChangeFinished = { commitFilter(activeFilter) },
                )
            }
        }

        // Layer 3: Legacy RGBA Overlay & Custom Brightness.
        val layer3Parts = buildList {
            if (config.customBrightness) add(ctrf("亮度 %d%%", config.customBrightnessValue))
            if (config.colorFilterEnabled) add("RGBA")
        }
        FilterAccordionSection(
            title = ctr("传统叠加与亮度"),
            summary = if (layer3Parts.isEmpty()) ctr("默认") else layer3Parts.joinToString(" · "),
            expanded = expandedLayer == 3,
            testTag = "filter_accordion_3",
            onToggle = { expandedLayer = if (expandedLayer == 3) null else 3 },
        ) {
            ToggleSetting(ctr("自定义亮度"), "customBrightness", config.customBrightness, controls)
            if (config.customBrightness) {
                SliderSetting(
                    title = ctr("亮度"),
                    field = "customBrightnessValue",
                    value = config.customBrightnessValue,
                    range = -75..100,
                    controls = controls,
                    suffix = "%",
                    preview = true,
                    onDraggingChange = onDraggingChange,
                )
            }
            ToggleSetting(ctr("色彩滤镜叠加"), "colorFilterEnabled", config.colorFilterEnabled, controls)
            if (config.colorFilterEnabled) {
                SliderSetting(ctr("红色 R"), "colorFilterR", config.colorFilterR, 0..255, controls, preview = true, onDraggingChange = onDraggingChange)
                SliderSetting(ctr("绿色 G"), "colorFilterG", config.colorFilterG, 0..255, controls, preview = true, onDraggingChange = onDraggingChange)
                SliderSetting(ctr("蓝色 B"), "colorFilterB", config.colorFilterB, 0..255, controls, preview = true, onDraggingChange = onDraggingChange)
                SliderSetting(ctr("不透明度 A"), "colorFilterA", config.colorFilterA, 0..255, controls, preview = true, onDraggingChange = onDraggingChange)
                ChoiceGroup(ctr("滤镜混合模式"), "colorFilterBlendMode", config.colorFilterBlendMode, ColorFilterBlendMode.entries, { AppStrings.tr(it.label) }, controls)
            }
        }

        // Quick basic switches kept directly reachable on the sheet surface.
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(12.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Box(Modifier.weight(1f)) {
                ToggleSetting(ctr("灰度模式"), "grayscale", config.grayscale, controls)
            }
            Box(Modifier.weight(1f)) {
                ToggleSetting(ctr("反色模式"), "invertedColors", config.invertedColors, controls)
            }
        }
    }
}

@Composable
private fun CompareOriginalButton(
    active: Boolean,
    onActiveChange: (Boolean) -> Unit,
) {
    val colors = MaterialTheme.colorScheme
    val shape = RoundedCornerShape(10.dp)
    val bg = if (active) colors.primaryContainer else colors.surfaceContainer
    val fg = if (active) colors.onPrimaryContainer else colors.onSurface
    val borderColor = if (active) colors.primary else colors.outlineVariant
    Row(
        modifier = Modifier
            .testTag("filter_compare_original")
            .heightIn(min = 34.dp)
            .clip(shape)
            .background(bg)
            .border(1.dp, borderColor, shape)
            .pointerInput(Unit) {
                detectTapGestures(
                    onPress = {
                        onActiveChange(true)
                        try {
                            tryAwaitRelease()
                        } finally {
                            onActiveChange(false)
                        }
                    },
                )
            }
            .padding(horizontal = 10.dp, vertical = 6.dp),
        horizontalArrangement = Arrangement.spacedBy(6.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Icon(
            imageVector = ReaderIcons.Visibility,
            contentDescription = null,
            tint = fg,
            modifier = Modifier.size(16.dp),
        )
        Text(
            text = if (active) ctr("对比原图中…") else ctr("按住对比原图"),
            style = MaterialTheme.typography.labelMedium,
            color = fg,
            maxLines = 1,
        )
    }
}

@Composable
private fun FilterActionPill(
    label: String,
    testTag: String,
    highlighted: Boolean,
    onClick: () -> Unit,
) {
    val colors = MaterialTheme.colorScheme
    val shape = RoundedCornerShape(10.dp)
    val bg = if (highlighted) colors.secondaryContainer else colors.surfaceContainer
    val fg = if (highlighted) colors.onSecondaryContainer else colors.onSurface
    val borderColor = if (highlighted) colors.primary else colors.outlineVariant
    Box(
        modifier = Modifier
            .testTag(testTag)
            .heightIn(min = 34.dp)
            .clip(shape)
            .background(bg)
            .border(1.dp, borderColor, shape)
            .clickable(role = Role.Button, onClick = onClick)
            .padding(horizontal = 10.dp, vertical = 6.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = label,
            style = MaterialTheme.typography.labelMedium,
            color = fg,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
private fun FilterAccordionSection(
    title: String,
    summary: String,
    expanded: Boolean,
    testTag: String,
    onToggle: () -> Unit,
    content: @Composable () -> Unit,
) {
    val colors = MaterialTheme.colorScheme
    val shape = RoundedCornerShape(12.dp)
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(shape)
            .background(colors.surfaceContainer)
            .border(1.dp, colors.outlineVariant, shape),
    ) {
        val stateDesc = if (expanded) ctr("已展开") else ctr("已折叠")
        val toggleIconDesc = if (expanded) ctrf("折叠 %s", title) else ctrf("展开 %s", title)
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .testTag(testTag)
                .heightIn(min = 42.dp)
                .clickable(role = Role.Button, onClick = onToggle)
                .semantics { stateDescription = stateDesc }
                .padding(horizontal = 12.dp, vertical = 8.dp),
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Text(
                text = title,
                style = MaterialTheme.typography.titleSmall,
                fontWeight = FontWeight.Medium,
                color = colors.onSurface,
                maxLines = 1,
            )
            Text(
                text = summary,
                modifier = Modifier.weight(1f),
                style = MaterialTheme.typography.labelSmall,
                color = colors.onSurfaceVariant,
                textAlign = TextAlign.End,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            Icon(
                imageVector = if (expanded) ReaderIcons.ExpandLess else ReaderIcons.ExpandMore,
                contentDescription = toggleIconDesc,
                tint = colors.onSurfaceVariant,
                modifier = Modifier.size(20.dp),
            )
        }
        if (expanded) {
            HorizontalDivider(color = colors.outlineVariant)
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 12.dp, vertical = 10.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                content()
            }
        }
    }
}

@Composable
private fun LevelCurvePreview(level: ReaderLevelFilter) {
    val colors = MaterialTheme.colorScheme
    val curveColor = if (level.enabled) colors.primary else colors.onSurfaceVariant.copy(alpha = 0.55f)
    val fillColor = if (level.enabled) colors.primary.copy(alpha = 0.14f) else Color.Transparent
    val gridColor = colors.outlineVariant.copy(alpha = 0.6f)
    val guideColor = colors.onSurfaceVariant.copy(alpha = 0.35f)
    val sanitized = level.sanitize()
    Box(
        modifier = Modifier
            .fillMaxWidth()
            .height(72.dp)
            .testTag("filter_level_curve_canvas")
            .clip(RoundedCornerShape(8.dp))
            .background(colors.surfaceContainerLowest)
            .border(1.dp, colors.outlineVariant, RoundedCornerShape(8.dp))
            .padding(6.dp),
    ) {
        Canvas(modifier = Modifier.fillMaxWidth().height(60.dp)) {
            val w = size.width
            val h = size.height
            if (w <= 1f || h <= 1f) return@Canvas
            val strokePx = 1.dp.toPx()
            for (step in 1..3) {
                val frac = step / 4f
                drawLine(gridColor, Offset(w * frac, 0f), Offset(w * frac, h), strokeWidth = strokePx)
                drawLine(gridColor, Offset(0f, h * frac), Offset(w, h * frac), strokeWidth = strokePx)
            }
            val dash = PathEffect.dashPathEffect(floatArrayOf(4.dp.toPx(), 4.dp.toPx()), 0f)
            drawLine(guideColor, Offset(0f, h), Offset(w, 0f), strokeWidth = strokePx, pathEffect = dash)

            val samples = 64
            val curvePath = Path()
            val fillPath = Path()
            for (i in 0..samples) {
                val xNorm = i.toDouble() / samples
                val yNorm = if (sanitized.enabled) sanitized.evaluateChannel(xNorm) else xNorm
                val px = (xNorm * w).toFloat()
                val py = ((1.0 - yNorm) * h).toFloat().coerceIn(0f, h)
                if (i == 0) {
                    curvePath.moveTo(px, py)
                    fillPath.moveTo(px, h)
                    fillPath.lineTo(px, py)
                } else {
                    curvePath.lineTo(px, py)
                    fillPath.lineTo(px, py)
                }
            }
            fillPath.lineTo(w, h)
            fillPath.close()
            if (sanitized.enabled) {
                drawPath(fillPath, color = fillColor)
            }
            drawPath(
                path = curvePath,
                color = curveColor,
                style = Stroke(width = 2.dp.toPx(), cap = StrokeCap.Round),
            )
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun HexColorSwatchRow(
    title: String,
    selectedHex: String,
    swatches: List<Pair<String, String>>,
    onSelect: (String) -> Unit,
) {
    val colors = MaterialTheme.colorScheme
    Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
        Text("$title · ${selectedHex.uppercase(Locale.ROOT)}", style = MaterialTheme.typography.labelMedium, color = colors.onSurfaceVariant)
        FlowRow(horizontalArrangement = Arrangement.spacedBy(10.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
            for ((hex, label) in swatches) {
                val selected = selectedHex.equals(hex, ignoreCase = true)
                val parsed = parseSwatchColor(hex)
                val swatchDesc = ctrf("%1\$s：%2\$s", title, ctr(label))
                val swatchState = if (selected) ctr("已选中") else ctr("未选中")
                Box(
                    modifier = Modifier
                        .size(28.dp)
                        .clip(CircleShape)
                        .background(parsed)
                        .border(
                            width = if (selected) 2.5.dp else 1.dp,
                            color = if (selected) colors.primary else colors.outline,
                            shape = CircleShape,
                        )
                        .semantics {
                            contentDescription = swatchDesc
                            stateDescription = swatchState
                        }
                        .clickable(role = Role.RadioButton) { onSelect(hex) },
                )
            }
        }
    }
}

private fun parseSwatchColor(hex: String): Color {
    val clean = hex.removePrefix("#")
    val rgb = clean.toIntOrNull(16) ?: 0xFFFFFF
    return Color((0xFF shl 24) or (rgb and 0xFFFFFF))
}

@Composable
private fun SimpleToggleRow(
    title: String,
    checked: Boolean,
    onCheckedChange: (Boolean) -> Unit,
) {
    Row(
        Modifier.fillMaxWidth()
            .heightIn(min = if (LocalReaderEinkMode.current) 36.dp else 44.dp)
            .toggleable(
                value = checked,
                role = Role.Switch,
                onValueChange = onCheckedChange,
            ),
        horizontalArrangement = Arrangement.spacedBy(8.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Text(title, Modifier.weight(1f), style = MaterialTheme.typography.bodyMedium)
        SettingSwitch(checked)
    }
}

@Composable
private fun DirectIntSlider(
    title: String,
    value: Int,
    range: IntRange,
    suffix: String = "",
    onValueChange: (Int) -> Unit,
    onValueChangeFinished: () -> Unit,
) {
    val shown = value.coerceIn(range)
    Column {
        Text("$title · $shown$suffix", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurface)
        Slider(
            value = shown.toFloat(),
            onValueChange = { raw ->
                val next = raw.roundToInt().coerceIn(range)
                if (next != shown) onValueChange(next)
            },
            modifier = Modifier.fillMaxWidth().semantics { contentDescription = title },
            valueRange = range.first.toFloat()..range.last.toFloat(),
            onValueChangeFinished = onValueChangeFinished,
        )
    }
}

@Composable
private fun DirectFloatSlider(
    title: String,
    value: Float,
    min: Float,
    max: Float,
    step: Float,
    suffix: String = "",
    onValueChange: (Float) -> Unit,
    onValueChangeFinished: () -> Unit,
) {
    val shown = value.coerceIn(min, max)
    val labelValue = String.format(Locale.US, "%.1f", shown)
    Column {
        Text("$title · $labelValue$suffix", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurface)
        Slider(
            value = shown,
            onValueChange = { raw ->
                val stepped = (min + ((raw - min) / step).roundToInt() * step).coerceIn(min, max)
                val rounded = (stepped * 10f).roundToInt() / 10f
                if (abs(rounded - shown) >= 0.01f) onValueChange(rounded)
            },
            modifier = Modifier.fillMaxWidth().semantics { contentDescription = title },
            valueRange = min..max,
            onValueChangeFinished = onValueChangeFinished,
        )
    }
}

@Composable
private fun EinkDirectNumberSetting(
    title: String,
    value: Int,
    range: IntRange,
    suffix: String,
    onChange: (Int) -> Unit,
) {
    val shown = value.coerceIn(range)
    val largeRange = range.last - range.first >= 50
    Column {
        Text(title, style = MaterialTheme.typography.titleSmall)
        Row(
            Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(4.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            if (largeRange) StepButton(-10, shown, range, onChange)
            StepButton(-1, shown, range, onChange)
            Text(
                "$shown$suffix",
                Modifier.weight(1f),
                textAlign = TextAlign.Center,
                style = MaterialTheme.typography.bodyMedium,
            )
            StepButton(1, shown, range, onChange)
            if (largeRange) StepButton(10, shown, range, onChange)
        }
    }
}

private fun modeLabel(mode: ReadingMode, fallback: ReadingMode): String =
    if (mode == ReadingMode.DEFAULT) AppStrings.trf("默认（当前：%s）", AppStrings.tr(fallback.label)) else AppStrings.tr(mode.label)

private class SettingBlocks(val einkMode: Boolean) {
    val items = mutableListOf<@Composable () -> Unit>()

    fun add(block: @Composable () -> Unit) {
        items += block
    }

    fun <T : Enum<T>> choices(
        title: String?,
        field: String,
        selected: T,
        options: List<T>,
        label: (T) -> String,
        controls: ReaderSettingControls,
        onSelect: () -> Unit = {},
    ) {
        if (!einkMode) {
            add { ChoiceGroup(title, field, selected, options, label, controls, onSelect) }
            return
        }
        if (title != null) add { FieldHeading(title, field, controls) }
        options.chunked(2).forEach { row ->
            add {
                Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(4.dp)) {
                    row.forEach { item ->
                        EinkButton(label(item), Modifier.weight(1f), selected = item == selected) {
                            controls.change(field, item.name)
                            onSelect()
                        }
                    }
                }
            }
        }
        if (title == null && controls.perSeries && controls.hasOverride(field)) add { Inherit(field, controls) }
    }

    fun toggle(title: String, field: String, checked: Boolean, controls: ReaderSettingControls) {
        add { ToggleSetting(title, field, checked, controls) }
    }

    fun numberSetting(
        title: String,
        field: String,
        value: Int,
        range: IntRange,
        controls: ReaderSettingControls,
        step: Int = 1,
        suffix: String = "",
        preview: Boolean = false,
    ) {
        add {
            if (einkMode) EinkNumberSetting(title, field, value, range, controls, suffix)
            else SliderSetting(title, field, value, range, controls, step, suffix, preview)
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun <T : Enum<T>> ChoiceGroup(
    title: String?,
    field: String,
    selected: T,
    options: List<T>,
    label: (T) -> String,
    controls: ReaderSettingControls,
    onSelect: () -> Unit = {},
) {
    Column {
        if (title != null) FieldHeading(title, field, controls)
        FlowRow(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            for (item in options) {
                ReaderFilterChip(
                    item == selected,
                    onClick = {
                        controls.change(field, item.name)
                        onSelect()
                    },
                    label = { Text(label(item)) },
                )
            }
        }
        if (title == null) Inherit(field, controls)
    }
}

@Composable
private fun ToggleSetting(title: String, field: String, checked: Boolean, controls: ReaderSettingControls) {
    Row(verticalAlignment = Alignment.CenterVertically) {
        Row(
            Modifier.weight(1f).heightIn(min = if (LocalReaderEinkMode.current) 36.dp else 48.dp).toggleable(
                value = checked,
                role = Role.Switch,
                onValueChange = { controls.change(field, it) },
            ),
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Text(title, Modifier.weight(1f), style = MaterialTheme.typography.bodyMedium)
            SettingSwitch(checked)
        }
        Inherit(field, controls)
    }
}

@Composable
private fun SettingSwitch(checked: Boolean, enabled: Boolean = true) {
    if (LocalReaderEinkMode.current) {
        val colors = MaterialTheme.colorScheme
        Text(
            if (checked) ctr("开") else ctr("关"),
            Modifier.background(if (checked) colors.primary else colors.surface).border(1.dp, colors.outline)
                .clearAndSetSemantics {}.padding(horizontal = 12.dp, vertical = 4.dp),
            color = if (checked) colors.onPrimary else colors.onSurface,
        )
    } else {
        Switch(checked = checked, onCheckedChange = null, enabled = enabled)
    }
}

@Composable
private fun EinkNumberSetting(
    title: String,
    field: String,
    value: Int,
    range: IntRange,
    controls: ReaderSettingControls,
    suffix: String,
) {
    val shown = value.coerceIn(range)
    val largeRange = range.last - range.first >= 100
    Column {
        FieldHeading(title, field, controls)
        Row(
            Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(4.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            if (largeRange) StepButton(-10, shown, range) { controls.change(field, it) }
            StepButton(-1, shown, range) { controls.change(field, it) }
            Text(
                "$shown$suffix", Modifier.weight(1f), textAlign = TextAlign.Center,
                style = MaterialTheme.typography.bodyMedium,
            )
            StepButton(1, shown, range) { controls.change(field, it) }
            if (largeRange) StepButton(10, shown, range) { controls.change(field, it) }
        }
    }
}

@Composable
private fun StepButton(delta: Int, value: Int, range: IntRange, onChange: (Int) -> Unit) {
    val next = (value + delta).coerceIn(range)
    EinkButton(if (delta > 0) "+$delta" else "$delta", enabled = next != value) { onChange(next) }
}

@Composable
private fun SliderSetting(
    title: String,
    field: String,
    value: Int,
    range: IntRange,
    controls: ReaderSettingControls,
    step: Int = 1,
    suffix: String = "",
    preview: Boolean = false,
    onDraggingChange: ((Boolean) -> Unit)? = null,
) {
    var draft by remember { mutableStateOf<Int?>(null) }
    val shown = draft ?: value.coerceIn(range)
    val increments = (range.last - range.first) / step
    val interactions = rememberEinkControlInteractions()
    Column {
        FieldHeading("$title · $shown$suffix", field, controls)
        Slider(
            value = shown.toFloat(),
            onValueChange = {
                val next = (range.first + ((it - range.first) / step).roundToInt() * step).coerceIn(range)
                if (next != (draft ?: shown)) {
                    draft = next
                    onDraggingChange?.invoke(true)
                    if (preview) controls.onPreview(field, next)
                }
            },
            modifier = Modifier.fillMaxWidth().einkControlIndication(interactions).semantics { contentDescription = title },
            interactionSource = interactions ?: remember { MutableInteractionSource() },
            valueRange = range.first.toFloat()..range.last.toFloat(),
            steps = if (increments <= 40) increments - 1 else 0,
            onValueChangeFinished = {
                onDraggingChange?.invoke(false)
                draft?.let { controls.change(field, it) }
                draft = null
            },
        )
    }
}

@Composable
private fun FieldHeading(title: String, field: String, controls: ReaderSettingControls) {
    Row(verticalAlignment = Alignment.CenterVertically) {
        Text(title, Modifier.weight(1f), style = MaterialTheme.typography.titleSmall)
        Inherit(field, controls)
    }
}

@Composable
private fun Inherit(field: String, controls: ReaderSettingControls) {
    if (controls.perSeries && controls.hasOverride(field)) {
        if (LocalReaderEinkMode.current) EinkButton(ctr("沿用全局")) { controls.onClear(field) }
        else ReaderTextButton(onClick = { controls.onClear(field) }) { Text(ctr("沿用全局")) }
    }
}

@Composable
internal fun ReaderFilterChip(
    selected: Boolean,
    onClick: () -> Unit,
    label: @Composable () -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
) {
    val interactions = rememberEinkControlInteractions()
    FilterChip(
        selected = selected,
        onClick = onClick,
        label = label,
        modifier = modifier.einkControlIndication(interactions),
        enabled = enabled,
        interactionSource = interactions,
    )
}

@Composable
private fun ReaderTextButton(onClick: () -> Unit, content: @Composable () -> Unit) {
    val interactions = rememberEinkControlInteractions()
    TextButton(onClick, Modifier.einkControlIndication(interactions), interactionSource = interactions) { content() }
}
