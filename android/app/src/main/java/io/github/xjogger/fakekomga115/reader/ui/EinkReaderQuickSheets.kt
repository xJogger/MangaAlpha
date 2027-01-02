// INVARIANT(§6.12)

package io.github.xjogger.fakekomga115.reader.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.compositionLocalOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.eink.EinkBottomBarStyle
import io.github.xjogger.fakekomga115.eink.EinkShelfPrefs
import io.github.xjogger.fakekomga115.eink.LocalEinkBottomBarStyle
import io.github.xjogger.fakekomga115.eink.LocalEinkDarkMode
import io.github.xjogger.fakekomga115.eink.LocalEinkHighContrastMono
import io.github.xjogger.fakekomga115.eink.LocalEinkPaletteTokens
import io.github.xjogger.fakekomga115.i18n.ctr
import io.github.xjogger.fakekomga115.i18n.ctrOption
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadConfig
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadPreset
import io.github.xjogger.fakekomga115.reader.model.ReaderOrientation
import io.github.xjogger.fakekomga115.reader.model.ReadingMode

internal enum class EinkReaderQuickSheetKind {
    READING_MODE,
    ROTATION,
    CONTRAST_LEVELS,
    FULL_REFRESH,
    QUICK_TOOLS,
}

internal data class EinkReaderQuickSheetActions(
    val currentMode: ReadingMode? = null,
    val currentDoublePages: Boolean = false,
    val currentOrientation: ReaderOrientation? = null,
    val cropBorders: Boolean? = null,
    val invertedColors: Boolean = false,
    val einkOffloadConfig: EinkOffloadConfig? = null,
    val refreshIntervalPages: Int? = null,
    val onSelectReadingMode: ((mode: ReadingMode, doublePages: Boolean) -> Unit)? = null,
    val onSelectOrientation: ((ReaderOrientation) -> Unit)? = null,
    val onToggleCrop: (() -> Unit)? = null,
    val onToggleInvert: (() -> Unit)? = null,
    val onSelectContrastPreset: ((EinkOffloadPreset?) -> Unit)? = null,
    val onFullRefresh: (() -> Unit)? = null,
    val onRefreshIntervalChange: ((Int) -> Unit)? = null,
    val onBottomBarStyleChange: ((EinkBottomBarStyle) -> Unit)? = null,
    val onHighContrastChange: ((Boolean) -> Unit)? = null,
    val onDarkModeChange: ((Boolean) -> Unit)? = null,
    val onOpenModeFallback: (() -> Unit)? = null,
    val onOpenOrientationFallback: (() -> Unit)? = null,
    val onOpenColorSettings: (() -> Unit)? = null,
    val onOpenFullSettings: (() -> Unit)? = null,
)

internal class EinkReaderQuickSheetHostState {
    var activeSheet by mutableStateOf<EinkReaderQuickSheetKind?>(null)
        private set
    var activeActions by mutableStateOf(EinkReaderQuickSheetActions())
        private set

    fun updateActions(actions: EinkReaderQuickSheetActions) {
        if (activeActions != actions) {
            activeActions = actions
        }
    }

    fun open(kind: EinkReaderQuickSheetKind, actions: EinkReaderQuickSheetActions) {
        activeActions = actions
        activeSheet = kind
    }

    fun dismiss() {
        activeSheet = null
    }
}

internal val LocalEinkReaderQuickSheetHost = compositionLocalOf<EinkReaderQuickSheetHostState?> { null }

private val QUICK_REFRESH_INTERVALS = listOf(
    0 to "关闭",
    1 to "每 1 页",
    3 to "每 3 页",
    5 to "每 5 页",
    10 to "每 10 页",
)

/**
 * Lightweight K1 semantic long-press quick sheets for the 5 e-ink reader bottom bar controls.
 * Strictly gated to `LocalReaderEinkMode.current == true`; never affects standard color reader.
 */
@Composable
internal fun EinkReaderQuickSheetOverlay(
    kind: EinkReaderQuickSheetKind,
    actions: EinkReaderQuickSheetActions,
    onDismiss: () -> Unit,
) {
    when (kind) {
        EinkReaderQuickSheetKind.READING_MODE -> ReadingModeQuickSheet(actions, onDismiss)
        EinkReaderQuickSheetKind.ROTATION -> RotationQuickSheet(actions, onDismiss)
        EinkReaderQuickSheetKind.CONTRAST_LEVELS -> ContrastLevelsQuickSheet(actions, onDismiss)
        EinkReaderQuickSheetKind.FULL_REFRESH -> FullRefreshQuickSheet(actions, onDismiss)
        EinkReaderQuickSheetKind.QUICK_TOOLS -> QuickToolsQuickSheet(actions, onDismiss)
    }
}

@Composable
private fun ReadingModeQuickSheet(
    actions: EinkReaderQuickSheetActions,
    onDismiss: () -> Unit,
) {
    val choices = listOf(
        Triple(ctr("单页左翻"), ReadingMode.LEFT_TO_RIGHT, false),
        Triple(ctr("单页右翻"), ReadingMode.RIGHT_TO_LEFT, false),
        Triple(ctr("双页模式"), ReadingMode.RIGHT_TO_LEFT, true),
        Triple(ctr("连续条漫"), ReadingMode.WEBTOON, false),
    )
    val blocks = listOf<@Composable () -> Unit>(
        {
            Column(
                modifier = Modifier.fillMaxWidth().testTag("eink_quick_sheet_reading_mode"),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                for (pair in choices.chunked(2)) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        for ((label, mode, doublePages) in pair) {
                            val selected = if (doublePages) {
                                actions.currentDoublePages
                            } else {
                                !actions.currentDoublePages && actions.currentMode == mode
                            }
                            EinkButton(
                                label = label,
                                modifier = Modifier.weight(1f),
                                selected = selected,
                                onClick = {
                                    onDismiss()
                                    val cb = actions.onSelectReadingMode
                                    if (cb != null) cb(mode, doublePages) else actions.onOpenModeFallback?.invoke()
                                },
                            )
                        }
                    }
                }
            }
        },
        {
            EinkButton(
                label = ctr("更多模式设置"),
                modifier = Modifier.fillMaxWidth(),
                onClick = {
                    onDismiss()
                    actions.onOpenModeFallback?.invoke()
                },
            )
        },
    )
    EinkModalSheet(onDismiss = onDismiss, title = ctr("阅读模式速切"), blocks = blocks)
}

@Composable
private fun RotationQuickSheet(
    actions: EinkReaderQuickSheetActions,
    onDismiss: () -> Unit,
) {
    val choices = listOf(
        ctr("跟随系统") to ReaderOrientation.FREE,
        ctr("竖屏") to ReaderOrientation.PORTRAIT,
        ctr("横屏左") to ReaderOrientation.LOCKED_LANDSCAPE,
        ctr("横屏右") to ReaderOrientation.LANDSCAPE,
        ctr("倒置竖屏") to ReaderOrientation.REVERSE_PORTRAIT,
    )
    val blocks = listOf<@Composable () -> Unit>(
        {
            Column(
                modifier = Modifier.fillMaxWidth().testTag("eink_quick_sheet_rotation"),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                for (row in choices.chunked(3)) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(6.dp),
                    ) {
                        for ((label, orientation) in row) {
                            EinkButton(
                                label = label,
                                modifier = Modifier.weight(1f),
                                selected = actions.currentOrientation == orientation,
                                onClick = {
                                    onDismiss()
                                    val cb = actions.onSelectOrientation
                                    if (cb != null) cb(orientation) else actions.onOpenOrientationFallback?.invoke()
                                },
                            )
                        }
                    }
                }
            }
        },
        {
            EinkButton(
                label = ctr("更多旋转设置"),
                modifier = Modifier.fillMaxWidth(),
                onClick = {
                    onDismiss()
                    actions.onOpenOrientationFallback?.invoke()
                },
            )
        },
    )
    EinkModalSheet(onDismiss = onDismiss, title = ctr("四向旋转直选"), blocks = blocks)
}

@Composable
private fun ContrastLevelsQuickSheet(
    actions: EinkReaderQuickSheetActions,
    onDismiss: () -> Unit,
) {
    val context = LocalContext.current
    val tokens = LocalEinkPaletteTokens.current
    var fallbackOffloadCfg by remember {
        mutableStateOf(
            runCatching { EinkShelfPrefs.loadOffloadConfig(context) }.getOrDefault(EinkOffloadConfig.DEFAULT),
        )
    }
    val offloadCfg = actions.einkOffloadConfig ?: fallbackOffloadCfg
    val presets = listOf(
        ctr("高对比锐化") to EinkOffloadPreset.CRISP_BW,
        ctr("标准画质") to EinkOffloadPreset.BALANCED,
        ctr("柔和防撞网") to EinkOffloadPreset.FAST,
    )

    val blocks = listOf<@Composable () -> Unit>(
        {
            Column(
                modifier = Modifier.fillMaxWidth().testTag("eink_quick_sheet_contrast"),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Text(
                    text = ctr("快速画面预设"),
                    style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                    color = tokens.ink,
                )
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    for ((label, preset) in presets) {
                        val active = offloadCfg.enabled && offloadCfg.preset == preset
                        EinkButton(
                            label = label,
                            modifier = Modifier.weight(1f),
                            selected = active,
                            onClick = {
                                val next = offloadCfg.clearAdvancedOverrides().copy(enabled = true, preset = preset)
                                if (actions.einkOffloadConfig == null) fallbackOffloadCfg = next
                                val cb = actions.onSelectContrastPreset
                                if (cb != null) cb(preset) else runCatching { EinkShelfPrefs.saveOffloadConfig(context, next) }
                            },
                        )
                    }
                }
                EinkButton(
                    label = ctr("关闭算力卸载（本机原图）"),
                    modifier = Modifier.fillMaxWidth(),
                    selected = !offloadCfg.enabled,
                    onClick = {
                        val next = offloadCfg.copy(enabled = false)
                        if (actions.einkOffloadConfig == null) fallbackOffloadCfg = next
                        val cb = actions.onSelectContrastPreset
                        if (cb != null) cb(null) else runCatching { EinkShelfPrefs.saveOffloadConfig(context, next) }
                    },
                )
            }
        },
        {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                EinkButton(
                    label = ctr("自动裁切白边"),
                    modifier = Modifier.weight(1f),
                    selected = actions.cropBorders == true,
                    onClick = { actions.onToggleCrop?.invoke() },
                )
                EinkButton(
                    label = ctr("反色显示"),
                    modifier = Modifier.weight(1f),
                    selected = actions.invertedColors,
                    onClick = {
                        val cb = actions.onToggleInvert
                        if (cb != null) {
                            cb()
                        } else {
                            onDismiss()
                            (actions.onOpenColorSettings ?: actions.onOpenFullSettings)?.invoke()
                        }
                    },
                )
            }
        },
        {
            EinkButton(
                label = ctr("打开完整色彩与色阶"),
                modifier = Modifier.fillMaxWidth(),
                onClick = {
                    onDismiss()
                    (actions.onOpenColorSettings ?: actions.onOpenFullSettings)?.invoke()
                },
            )
        },
    )
    EinkModalSheet(onDismiss = onDismiss, title = ctr("对比度与色阶速调"), colorPreview = true, blocks = blocks)
}

@Composable
private fun FullRefreshQuickSheet(
    actions: EinkReaderQuickSheetActions,
    onDismiss: () -> Unit,
) {
    val view = LocalView.current
    val tokens = LocalEinkPaletteTokens.current
    // Bound strictly to reader NativeReaderSettings (flashOnPageChange / flashEveryPages);
    // never reads or mutates bookshelf EinkShelfPrefs.autoFullRefreshEveryPages.
    var fallbackInterval by remember { mutableIntStateOf(actions.refreshIntervalPages ?: 0) }
    val interval = actions.refreshIntervalPages ?: fallbackInterval
    var refreshedHint by remember { mutableStateOf(false) }

    val blocks = listOf<@Composable () -> Unit>(
        {
            Column(
                modifier = Modifier.fillMaxWidth().testTag("eink_quick_sheet_refresh"),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                EinkButton(
                    label = ctr("立即全刷清残影"),
                    modifier = Modifier.fillMaxWidth(),
                    selected = true,
                    onClick = {
                        val cb = actions.onFullRefresh
                        if (cb != null) cb() else runCatching { EinkRefreshHelper.process.refresh(view) }
                        refreshedHint = true
                    },
                )
                if (refreshedHint) {
                    Text(
                        text = ctr("已触发一次全屏刷新"),
                        style = MaterialTheme.typography.bodySmall,
                        color = tokens.inkMuted,
                    )
                }
            }
        },
        {
            Column(
                modifier = Modifier.fillMaxWidth(),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Text(
                    text = ctr("全刷间隔页数"),
                    style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                    color = tokens.ink,
                )
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    for ((pages, rawLabel) in QUICK_REFRESH_INTERVALS) {
                        EinkButton(
                            label = ctrOption(rawLabel),
                            modifier = Modifier.weight(1f),
                            selected = interval == pages,
                            onClick = {
                                if (actions.refreshIntervalPages == null) fallbackInterval = pages
                                actions.onRefreshIntervalChange?.invoke(pages)
                            },
                        )
                    }
                }
            }
        },
    )
    EinkModalSheet(onDismiss = onDismiss, title = ctr("全刷消残影"), blocks = blocks)
}

@Composable
private fun QuickToolsQuickSheet(
    actions: EinkReaderQuickSheetActions,
    onDismiss: () -> Unit,
) {
    val context = LocalContext.current
    val tokens = LocalEinkPaletteTokens.current
    val currentBarStyle = LocalEinkBottomBarStyle.current
    val currentHighContrast = LocalEinkHighContrastMono.current
    val currentDarkMode = LocalEinkDarkMode.current

    val blocks = listOf<@Composable () -> Unit>(
        {
            Column(
                modifier = Modifier.fillMaxWidth().testTag("eink_quick_sheet_tools"),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Text(
                    text = ctr("底栏显示模式"),
                    style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                    color = tokens.ink,
                )
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    for (style in EinkBottomBarStyle.entries) {
                        EinkButton(
                            label = ctr(style.label),
                            modifier = Modifier.weight(1f),
                            selected = currentBarStyle == style,
                            onClick = {
                                runCatching { EinkShelfPrefs.setBottomBarStyle(context, style) }
                                actions.onBottomBarStyleChange?.invoke(style)
                            },
                        )
                    }
                }
            }
        },
        {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                EinkButton(
                    label = ctr("高对比纯黑白"),
                    modifier = Modifier.weight(1f),
                    selected = currentHighContrast,
                    onClick = {
                        val next = !currentHighContrast
                        runCatching { EinkShelfPrefs.setHighContrastMono(context, next) }
                        actions.onHighContrastChange?.invoke(next)
                    },
                )
                EinkButton(
                    label = ctr("黑夜模式"),
                    modifier = Modifier.weight(1f),
                    selected = currentDarkMode,
                    onClick = {
                        val next = !currentDarkMode
                        runCatching { EinkShelfPrefs.setDarkMode(context, next) }
                        actions.onDarkModeChange?.invoke(next)
                    },
                )
            }
        },
        {
            EinkButton(
                label = ctr("打开完整阅读设置"),
                modifier = Modifier.fillMaxWidth(),
                selected = true,
                onClick = {
                    onDismiss()
                    actions.onOpenFullSettings?.invoke()
                },
            )
        },
    )
    EinkModalSheet(onDismiss = onDismiss, title = ctr("快捷工具与外观"), blocks = blocks)
}
