// SPDX-License-Identifier: Apache-2.0
// INVARIANT(§6.12)
// Reader bars and chapter navigation adapted from Mihon v0.21.3 (Mihon Open Source Project).
package io.github.xjogger.fakekomga115.reader.ui

import androidx.compose.animation.core.tween
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.slideInVertically
import androidx.compose.animation.slideOutVertically
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.combinedClickable
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.WindowInsetsSides
import androidx.compose.foundation.layout.displayCutout
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.navigationBars
import androidx.compose.foundation.layout.navigationBarsIgnoringVisibility
import androidx.compose.foundation.layout.only
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBars
import androidx.compose.foundation.layout.statusBarsIgnoringVisibility
import androidx.compose.foundation.layout.union
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.layout.windowInsetsPadding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilledIconButton
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.IconButtonDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.PlainTooltip
import androidx.compose.material3.Slider
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TooltipBox
import androidx.compose.material3.TooltipDefaults
import androidx.compose.material3.rememberTooltipState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.SideEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.graphics.vector.PathParser
import androidx.compose.ui.hapticfeedback.HapticFeedbackType
import androidx.compose.ui.layout.layout
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalHapticFeedback
import androidx.compose.ui.platform.LocalLayoutDirection
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Constraints
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import io.github.xjogger.fakekomga115.eink.EinkBottomBarStyle
import io.github.xjogger.fakekomga115.eink.EinkIcons
import io.github.xjogger.fakekomga115.eink.LocalEinkBottomBarStyle
import io.github.xjogger.fakekomga115.eink.LocalEinkPaletteTokens
import io.github.xjogger.fakekomga115.i18n.ctr
import io.github.xjogger.fakekomga115.i18n.ctrf
import io.github.xjogger.fakekomga115.reader.model.MagnifierMode
import kotlin.math.roundToInt

private const val ChromeAnimationMillis = 200

private object ReaderAppBarExtraIcons {
    val PageActions = icon(
        "PageActions",
        "M12,8c1.1,0 2,-.9 2,-2s-.9,-2 -2,-2 -2,.9 -2,2 .9,2 2,2z M12,10c-1.1,0 -2,.9 -2,2s.9,2 2,2 2,-.9 2,-2 -.9,-2 -2,-2z M12,16c-1.1,0 -2,.9 -2,2s.9,2 2,2 2,-.9 2,-2 -.9,-2 -2,-2z",
    )
    val LoupeZoom = icon(
        "LoupeZoom",
        "M15.5,14h-.79l-.28,-.27A6.47,6.47 0,0 0,16 9.5 6.5,6.5 0,1 0,9.5 16c1.61,0 3.09,-.59 4.23,-1.57l.27,.28v.79l5,4.99L20.49,19l-4.99,-5z M9.5,14C7.01,14 5,11.99 5,9.5S7.01,5 9.5,5 14,7.01 14,9.5 11.99,14 9.5,14z M12,10h-2v2H9v-2H7V9h2V7h1v2h2v1z",
    )

    private fun icon(name: String, path: String): ImageVector =
        ImageVector.Builder(name, 24.dp, 24.dp, 24f, 24f)
            .addPath(pathData = PathParser().parsePathString(path).toNodes(), fill = SolidColor(Color.Black))
            .build()
}

// Reserve stable bar bounds so a transient system-bar swipe cannot move or cover reader controls.
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun readerStatusBarInsets(): WindowInsets =
    if (LocalReaderEinkMode.current) WindowInsets.statusBarsIgnoringVisibility else WindowInsets.statusBars

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun readerNavigationBarInsets(): WindowInsets =
    if (LocalReaderEinkMode.current) WindowInsets.navigationBarsIgnoringVisibility else WindowInsets.navigationBars

@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun ReaderTopBar(
    visible: Boolean,
    seriesTitle: String,
    bookTitle: String,
    incognito: Boolean,
    onBack: () -> Unit,
    onWeb: (() -> Unit)?,
    modifier: Modifier = Modifier,
    onPageActions: (() -> Unit)? = null,
    pageFavoriteActive: Boolean = false,
    onTogglePageFavorite: (() -> Unit)? = null,
) {
    val einkMode = LocalReaderEinkMode.current
    ReaderChromeVisibility(
        visible = visible,
        modifier = modifier,
        enter = slideInVertically(tween(ChromeAnimationMillis)) { -it } + fadeIn(tween(ChromeAnimationMillis)),
        exit = slideOutVertically(tween(ChromeAnimationMillis)) { -it } + fadeOut(tween(ChromeAnimationMillis)),
    ) {
        Surface(
            color = readerChromeBackgroundColor(),
            contentColor = MaterialTheme.colorScheme.onSurface,
        ) {
            Column(
                Modifier.fillMaxWidth().windowInsetsPadding(
                    readerStatusBarInsets().union(
                        WindowInsets.displayCutout.only(WindowInsetsSides.Horizontal + WindowInsetsSides.Top),
                    ),
                ),
            ) {
                if (incognito) IncognitoBanner()
                Row(
                    modifier = Modifier.fillMaxWidth().height(60.dp).padding(horizontal = 4.dp),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    ChromeButton(ReaderIcons.ArrowBack, ctr("返回"), onBack)
                    Column(Modifier.weight(1f).padding(horizontal = 8.dp)) {
                        Text(
                            seriesTitle,
                            color = MaterialTheme.colorScheme.onSurface,
                            style = MaterialTheme.typography.titleMedium,
                            fontWeight = FontWeight.SemiBold,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                        Text(
                            bookTitle + if (incognito) ctr(" · 无痕") else "",
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                    if (!incognito && onTogglePageFavorite != null) {
                        ReaderTopBarPageFavoriteButton(
                            einkMode = einkMode,
                            active = pageFavoriteActive,
                            onClick = onTogglePageFavorite,
                        )
                    }
                    if (!incognito && onWeb != null) {
                        val label = ctr("在网页阅读器中打开")
                        TooltipBox(
                            positionProvider = TooltipDefaults.rememberPlainTooltipPositionProvider(),
                            tooltip = { PlainTooltip { Text(label) } },
                            state = rememberTooltipState(),
                        ) {
                            ChromeButton(ReaderIcons.OpenInBrowser, label, onWeb)
                        }
                    }
                    if (!einkMode && onPageActions != null) {
                        val pageActionsLabel = ctr("页面操作")
                        TooltipBox(
                            positionProvider = TooltipDefaults.rememberPlainTooltipPositionProvider(),
                            tooltip = { PlainTooltip { Text(ctr("页面操作（保存 / 分享 / 设为封面）")) } },
                            state = rememberTooltipState(),
                        ) {
                            ChromeButton(
                                icon = ReaderAppBarExtraIcons.PageActions,
                                label = pageActionsLabel,
                                onClick = onPageActions,
                                modifier = Modifier.testTag("reader_top_bar_page_actions"),
                            )
                        }
                    }
                }
                if (einkMode) {
                    HorizontalDivider(thickness = 1.dp, color = LocalEinkPaletteTokens.current.divider)
                }
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun ReaderTopBarPageFavoriteButton(
    einkMode: Boolean,
    active: Boolean,
    onClick: () -> Unit,
) {
    val label = if (active) ctr("取消收藏本页") else ctr("收藏本页")
    val stateDesc = if (active) ctr("已收藏") else ctr("未收藏")
    if (einkMode) {
        val interactions = rememberEinkControlInteractions()
        IconButton(
            onClick = onClick,
            modifier = Modifier
                .testTag("reader_top_bar_page_favorite")
                .einkControlIndication(interactions)
                .semantics { stateDescription = stateDesc },
            interactionSource = interactions,
        ) {
            if (active) {
                val colors = MaterialTheme.colorScheme
                val shape = LocalEinkPaletteTokens.current.subtleShape
                Box(
                    modifier = Modifier
                        .size(26.dp)
                        .background(colors.primary, shape)
                        .border(1.dp, colors.outline, shape),
                    contentAlignment = Alignment.Center,
                ) {
                    Icon(
                        ReaderIcons.StarFilled,
                        contentDescription = label,
                        tint = colors.onPrimary,
                        modifier = Modifier.size(20.dp),
                    )
                }
            } else {
                Icon(
                    ReaderIcons.StarOutline,
                    contentDescription = label,
                    tint = MaterialTheme.colorScheme.onSurface,
                )
            }
        }
        return
    }
    TooltipBox(
        positionProvider = TooltipDefaults.rememberPlainTooltipPositionProvider(),
        tooltip = { PlainTooltip { Text(label) } },
        state = rememberTooltipState(),
    ) {
        IconButton(
            onClick = onClick,
            modifier = Modifier
                .testTag("reader_top_bar_page_favorite")
                .semantics { stateDescription = stateDesc },
        ) {
            Icon(
                imageVector = if (active) ReaderIcons.StarFilled else ReaderIcons.StarOutline,
                contentDescription = label,
                tint = if (active) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.onSurface,
            )
        }
    }
}

@Composable
internal fun ReaderBottomBar(
    cropBorders: Boolean,
    onMode: () -> Unit,
    onOrientation: () -> Unit,
    onCrop: () -> Unit,
    onSettings: () -> Unit,
    bubbleEnabled: Boolean = false,
    onToggleBubble: (() -> Unit)? = null,
    magnifierMode: MagnifierMode? = null,
    quickSheetActions: EinkReaderQuickSheetActions? = null,
    bottomBarStyle: EinkBottomBarStyle? = null,
) {
    val einkMode = LocalReaderEinkMode.current
    val effectiveMagnifierActive = if (magnifierMode != null) magnifierMode != MagnifierMode.OFF else bubbleEnabled
    val magnifierStateDesc = when (magnifierMode) {
        MagnifierMode.SMART_BUBBLE -> ctr("智能气泡放大")
        MagnifierMode.FREE_LOUPE -> ctr("普通局部放大镜")
        MagnifierMode.OFF -> ctr("已关闭")
        null -> if (bubbleEnabled) ctr("已开启") else ctr("已关闭")
    }
    if (einkMode) {
        EinkReaderBottomBar(
            cropBorders = cropBorders,
            onMode = onMode,
            onOrientation = onOrientation,
            onCrop = onCrop,
            onSettings = onSettings,
            bubbleActive = effectiveMagnifierActive,
            magnifierStateDesc = magnifierStateDesc,
            onToggleBubble = onToggleBubble,
            quickSheetActions = quickSheetActions,
            barStyle = bottomBarStyle ?: LocalEinkBottomBarStyle.current,
        )
        return
    }
    val magnifierIcon = when {
        magnifierMode == MagnifierMode.FREE_LOUPE -> ReaderAppBarExtraIcons.LoupeZoom
        effectiveMagnifierActive -> ReaderIcons.BubbleZoom
        else -> ReaderIcons.BubbleZoomOff
    }
    val magnifierContentDesc = if (magnifierMode == MagnifierMode.FREE_LOUPE) {
        ctr("普通局部放大镜")
    } else {
        ctr("气泡放大")
    }
    Surface(
        color = readerChromeBackgroundColor(),
        contentColor = MaterialTheme.colorScheme.onSurface,
    ) {
        Column {
            Row(
                modifier = Modifier.fillMaxWidth().windowInsetsPadding(
                    readerNavigationBarInsets().union(
                        WindowInsets.displayCutout.only(WindowInsetsSides.Horizontal),
                    ),
                ).height(56.dp),
                horizontalArrangement = Arrangement.SpaceEvenly,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                ChromeButton(ReaderIcons.ReadingMode, ctr("阅读模式"), onMode)
                ChromeButton(ReaderIcons.ScreenRotation, ctr("屏幕旋转"), onOrientation)
                val cropStateDesc = if (cropBorders) ctr("已开启") else ctr("已关闭")
                IconButton(
                    onClick = onCrop,
                    modifier = Modifier.semantics { stateDescription = cropStateDesc },
                ) {
                    Icon(
                        if (cropBorders) ReaderIcons.CropBorders else ReaderIcons.CropBordersOff,
                        contentDescription = ctr("自动裁切白边"),
                        tint = if (cropBorders) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.onSurface,
                    )
                }
                if (onToggleBubble != null) {
                    IconButton(
                        onClick = onToggleBubble,
                        modifier = Modifier.semantics { stateDescription = magnifierStateDesc },
                    ) {
                        Icon(
                            magnifierIcon,
                            contentDescription = magnifierContentDesc,
                            tint = if (effectiveMagnifierActive) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.onSurface,
                        )
                    }
                }
                ChromeButton(ReaderIcons.Settings, ctr("阅读设置"), onSettings)
            }
        }
    }
}

/**
 * K1 e-ink reader 5-key bottom bar:
 * - Supports `icon_text` (default) and `icon_only` modes synced with `EinkShelfPrefs`.
 * - Every key supports short tap (direct action) and long press (`combinedClickable`) to open
 *   its corresponding lightweight `EinkModalSheet` semantic quick panel.
 * - Strictly excludes duplicate frontlight controls.
 */
@Composable
private fun EinkReaderBottomBar(
    cropBorders: Boolean,
    onMode: () -> Unit,
    onOrientation: () -> Unit,
    onCrop: () -> Unit,
    onSettings: () -> Unit,
    bubbleActive: Boolean,
    magnifierStateDesc: String,
    onToggleBubble: (() -> Unit)?,
    quickSheetActions: EinkReaderQuickSheetActions?,
    barStyle: EinkBottomBarStyle,
) {
    val tokens = LocalEinkPaletteTokens.current
    val quickSheetHost = LocalEinkReaderQuickSheetHost.current
    val view = LocalView.current
    val resolvedActions = remember(quickSheetActions, cropBorders, onMode, onOrientation, onCrop, onSettings) {
        (quickSheetActions ?: EinkReaderQuickSheetActions()).copy(
            cropBorders = quickSheetActions?.cropBorders ?: cropBorders,
            onToggleCrop = quickSheetActions?.onToggleCrop ?: onCrop,
            onOpenModeFallback = quickSheetActions?.onOpenModeFallback ?: onMode,
            onOpenOrientationFallback = quickSheetActions?.onOpenOrientationFallback ?: onOrientation,
            onOpenFullSettings = quickSheetActions?.onOpenFullSettings ?: onSettings,
        )
    }
    SideEffect {
        quickSheetHost?.updateActions(resolvedActions)
    }
    val cropStateDesc = if (cropBorders) ctr("已开启") else ctr("已关闭")

    Surface(
        color = tokens.surface,
        contentColor = tokens.ink,
        modifier = Modifier.testTag("eink_reader_bottom_bar"),
    ) {
        Column {
            HorizontalDivider(thickness = 1.dp, color = tokens.divider)
            Row(
                modifier = Modifier.fillMaxWidth().windowInsetsPadding(
                    readerNavigationBarInsets().union(
                        WindowInsets.displayCutout.only(WindowInsetsSides.Horizontal + WindowInsetsSides.Bottom),
                    ),
                ).height(56.dp),
                horizontalArrangement = Arrangement.SpaceEvenly,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                EinkReaderBottomBarKey(
                    icon = ReaderIcons.ReadingMode,
                    contentDesc = ctr("阅读模式"),
                    shortLabel = ctr("模式"),
                    barStyle = barStyle,
                    active = false,
                    onClick = onMode,
                    onLongClick = { quickSheetHost?.open(EinkReaderQuickSheetKind.READING_MODE, resolvedActions) },
                    modifier = Modifier.weight(1f).testTag("eink_reader_key_mode"),
                )
                EinkReaderBottomBarKey(
                    icon = ReaderIcons.ScreenRotation,
                    contentDesc = ctr("屏幕旋转"),
                    shortLabel = ctr("旋转"),
                    barStyle = barStyle,
                    active = false,
                    onClick = onOrientation,
                    onLongClick = { quickSheetHost?.open(EinkReaderQuickSheetKind.ROTATION, resolvedActions) },
                    modifier = Modifier.weight(1f).testTag("eink_reader_key_rotation"),
                )
                EinkReaderBottomBarKey(
                    icon = if (cropBorders) ReaderIcons.CropBorders else ReaderIcons.CropBordersOff,
                    contentDesc = ctr("自动裁切白边"),
                    shortLabel = ctr("裁边"),
                    barStyle = barStyle,
                    active = cropBorders,
                    stateDesc = cropStateDesc,
                    onClick = onCrop,
                    onLongClick = { quickSheetHost?.open(EinkReaderQuickSheetKind.CONTRAST_LEVELS, resolvedActions) },
                    modifier = Modifier.weight(1f).testTag("eink_reader_key_crop"),
                )
                if (onToggleBubble != null) {
                    EinkReaderBottomBarKey(
                        icon = if (bubbleActive) ReaderIcons.BubbleZoom else ReaderIcons.BubbleZoomOff,
                        contentDesc = ctr("气泡放大"),
                        shortLabel = ctr("气泡"),
                        barStyle = barStyle,
                        active = bubbleActive,
                        activeInvertedBox = bubbleActive,
                        stateDesc = magnifierStateDesc,
                        onClick = onToggleBubble,
                        onLongClick = { quickSheetHost?.open(EinkReaderQuickSheetKind.FULL_REFRESH, resolvedActions) },
                        modifier = Modifier.weight(1f).testTag("eink_reader_key_bubble"),
                    )
                } else {
                    EinkReaderBottomBarKey(
                        icon = EinkIcons.FullRefresh,
                        contentDesc = ctr("全刷"),
                        shortLabel = ctr("全刷"),
                        barStyle = barStyle,
                        active = false,
                        onClick = {
                            val cb = resolvedActions.onFullRefresh
                            if (cb != null) cb() else runCatching { EinkRefreshHelper.process.refresh(view) }
                        },
                        onLongClick = { quickSheetHost?.open(EinkReaderQuickSheetKind.FULL_REFRESH, resolvedActions) },
                        modifier = Modifier.weight(1f).testTag("eink_reader_key_refresh"),
                    )
                }
                EinkReaderBottomBarKey(
                    icon = ReaderIcons.Settings,
                    contentDesc = ctr("阅读设置"),
                    shortLabel = ctr("设置"),
                    barStyle = barStyle,
                    active = false,
                    onClick = onSettings,
                    onLongClick = { quickSheetHost?.open(EinkReaderQuickSheetKind.QUICK_TOOLS, resolvedActions) },
                    modifier = Modifier.weight(1f).testTag("eink_reader_key_settings"),
                )
            }
        }
    }
}

@OptIn(ExperimentalFoundationApi::class)
@Composable
private fun EinkReaderBottomBarKey(
    icon: ImageVector,
    contentDesc: String,
    shortLabel: String,
    barStyle: EinkBottomBarStyle,
    active: Boolean,
    onClick: () -> Unit,
    onLongClick: () -> Unit,
    modifier: Modifier = Modifier,
    activeInvertedBox: Boolean = false,
    stateDesc: String? = null,
) {
    val tokens = LocalEinkPaletteTokens.current
    val interactions = rememberEinkControlInteractions()
    val longPressDesc = ctr("长按展开快捷面板")
    val isIconOnly = barStyle == EinkBottomBarStyle.ICON_ONLY
    val fg = if (active || tokens.highContrastMono) tokens.ink else tokens.inkSecondary
    Column(
        modifier = modifier
            .fillMaxHeight()
            .einkControlIndication(interactions)
            .combinedClickable(
                interactionSource = interactions,
                indication = null,
                role = Role.Button,
                onClickLabel = contentDesc,
                onLongClickLabel = longPressDesc,
                onClick = onClick,
                onLongClick = onLongClick,
            )
            .semantics {
                if (stateDesc != null) stateDescription = stateDesc
            }
            .padding(horizontal = 2.dp, vertical = 2.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.Center,
    ) {
        if (activeInvertedBox) {
            val shape = tokens.subtleShape
            Box(
                modifier = Modifier
                    .size(26.dp)
                    .background(tokens.accentBg, shape)
                    .border(1.dp, tokens.borderStrong, shape),
                contentAlignment = Alignment.Center,
            ) {
                Icon(
                    imageVector = icon,
                    contentDescription = contentDesc,
                    tint = tokens.accentInk,
                    modifier = Modifier.size(22.dp),
                )
            }
        } else {
            Icon(
                imageVector = icon,
                contentDescription = contentDesc,
                tint = fg,
                modifier = Modifier.size(if (isIconOnly) 24.dp else 20.dp),
            )
        }
        if (!isIconOnly) {
            Text(
                text = shortLabel,
                style = MaterialTheme.typography.labelSmall.copy(
                    fontSize = 10.sp,
                    lineHeight = 12.sp,
                    fontWeight = if (active) FontWeight.Bold else FontWeight.Normal,
                ),
                color = if (active) tokens.ink else tokens.inkMuted,
                maxLines = 1,
                softWrap = false,
                overflow = TextOverflow.Clip,
                textAlign = TextAlign.Center,
            )
        }
    }
}

@Composable
private fun ChromeButton(
    icon: ImageVector,
    label: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val interactions = rememberEinkControlInteractions()
    IconButton(onClick, modifier.einkControlIndication(interactions), interactionSource = interactions) {
        Icon(icon, label, tint = MaterialTheme.colorScheme.onSurface)
    }
}

@Composable
internal fun ChapterNavigator(
    page: Int,
    total: Int,
    rightToLeft: Boolean,
    canPrevious: Boolean,
    canNext: Boolean,
    onSeek: (Int) -> Unit,
    onVolume: (Boolean) -> Unit,
    modifier: Modifier = Modifier,
    onJump: () -> Unit = {},
    halfNumber: Int? = null,
) {
    val einkMode = LocalReaderEinkMode.current
    val tokens = LocalEinkPaletteTokens.current
    PageNavigationState(page, total, onSeek) { shown, change, seek ->
        CompositionLocalProvider(LocalLayoutDirection provides LayoutDirection.Ltr) {
            Row(
                modifier.widthIn(max = 560.dp).fillMaxWidth().padding(horizontal = 16.dp),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                VolumeButton(rightToLeft, if (rightToLeft) canNext else canPrevious, onVolume, pointsForward = false)
                Surface(
                    modifier = Modifier.weight(1f),
                    shape = if (einkMode) tokens.pillShape else RoundedCornerShape(24.dp),
                    color = if (einkMode) {
                        if (tokens.highContrastMono) tokens.surface else tokens.surfaceSubtle
                    } else {
                        readerChromeBackgroundColor()
                    },
                    contentColor = MaterialTheme.colorScheme.onSurface,
                    border = if (einkMode) BorderStroke(1.dp, tokens.borderSubtle) else null,
                ) {
                    CompositionLocalProvider(
                        LocalLayoutDirection provides if (rightToLeft) LayoutDirection.Rtl else LayoutDirection.Ltr,
                    ) {
                        Row(
                            Modifier.padding(horizontal = if (einkMode) 4.dp else 8.dp),
                            horizontalArrangement = Arrangement.spacedBy(if (einkMode) 2.dp else 0.dp),
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            if (einkMode) {
                                EinkCompactPageStep(-1, page, total, onSeek)
                                EinkCompactJumpLabel(
                                    label = ctrf("第 %1\$s / %2\$d 页", readerPageLabel(page, halfNumber), total),
                                    modifier = Modifier.weight(1f),
                                    onClick = onJump,
                                )
                                EinkCompactPageStep(1, page, total, onSeek)
                            } else {
                                NavigatorNumber(shown, total, halfNumber.takeIf { shown == page })
                                PageNavigationSlider(shown, total, change, seek, Modifier.weight(1f))
                                NavigatorNumber(total, total)
                            }
                        }
                    }
                }
                VolumeButton(!rightToLeft, if (rightToLeft) canPrevious else canNext, onVolume, pointsForward = true)
            }
        }
    }
}

@Composable
internal fun VerticalChapterNavigator(
    page: Int,
    total: Int,
    canPrevious: Boolean,
    canNext: Boolean,
    onSeek: (Int) -> Unit,
    onVolume: (Boolean) -> Unit,
    modifier: Modifier = Modifier,
    onJump: () -> Unit = {},
    halfNumber: Int? = null,
) {
    if (LocalReaderEinkMode.current) {
        val tokens = LocalEinkPaletteTokens.current
        Column(
            modifier, horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.SpaceBetween,
        ) {
            VolumeButton(false, canPrevious, onVolume, size = 36.dp)
            Surface(
                color = tokens.surface,
                contentColor = tokens.ink,
                shape = tokens.pillShape,
                border = BorderStroke(1.dp, tokens.borderSubtle),
            ) {
                Column(
                    Modifier.widthIn(min = 54.dp).padding(horizontal = 4.dp, vertical = 4.dp),
                    verticalArrangement = Arrangement.spacedBy(2.dp),
                    horizontalAlignment = Alignment.CenterHorizontally,
                ) {
                    EinkCompactPageStep(-1, page, total, onSeek)
                    EinkCompactJumpLabel("${readerPageLabel(page, halfNumber)}/$total", onClick = onJump)
                    EinkCompactPageStep(1, page, total, onSeek)
                }
            }
            VolumeButton(true, canNext, onVolume, size = 36.dp)
        }
        return
    }
    PageNavigationState(page, total, onSeek) { shown, change, seek ->
        Column(
            modifier,
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            VolumeButton(false, canPrevious, onVolume)
            Surface(
                modifier = Modifier.weight(1f),
                shape = RoundedCornerShape(24.dp),
                color = readerChromeBackgroundColor(),
                contentColor = MaterialTheme.colorScheme.onSurface,
            ) {
                Column(Modifier.width(48.dp).padding(vertical = 8.dp), horizontalAlignment = Alignment.CenterHorizontally) {
                    NavigatorNumber(shown, total, halfNumber.takeIf { shown == page })
                    CompositionLocalProvider(LocalLayoutDirection provides LayoutDirection.Ltr) {
                        // Transpose measurement and rotate the slider layer so its touch target follows the track.
                        PageNavigationSlider(
                            shown, total, change, seek,
                            Modifier.weight(1f).fillMaxWidth().layout { measurable, constraints ->
                                val width = constraints.maxWidth
                                val height = constraints.maxHeight
                                val slider = measurable.measure(Constraints.fixed(height, width))
                                layout(width, height) {
                                    slider.placeWithLayer((width - height) / 2, (height - width) / 2) {
                                        rotationZ = 90f
                                    }
                                }
                            },
                        )
                    }
                    NavigatorNumber(total, total)
                }
            }
            VolumeButton(true, canNext, onVolume)
        }
    }
}

@Composable
private fun EinkCompactPageStep(delta: Int, page: Int, total: Int, onSeek: (Int) -> Unit) {
    val target = page + delta
    val enabled = target in 1..total
    val tokens = LocalEinkPaletteTokens.current
    Box(
        modifier = Modifier
            .widthIn(min = 38.dp)
            .heightIn(min = 34.dp)
            .clickable(enabled = enabled, role = Role.Button) { onSeek(target) }
            .padding(horizontal = 8.dp, vertical = 4.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = if (delta > 0) "+1" else "-1",
            style = MaterialTheme.typography.labelLarge.copy(
                fontWeight = if (enabled) FontWeight.Bold else FontWeight.Normal,
            ),
            color = if (enabled) tokens.ink else tokens.inkMuted,
            textAlign = TextAlign.Center,
            maxLines = 1,
        )
    }
}

@Composable
private fun EinkCompactJumpLabel(
    label: String,
    modifier: Modifier = Modifier,
    onClick: () -> Unit,
) {
    val tokens = LocalEinkPaletteTokens.current
    Box(
        modifier = modifier
            .heightIn(min = 34.dp)
            .clickable(role = Role.Button, onClick = onClick)
            .padding(horizontal = 8.dp, vertical = 4.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = label,
            style = MaterialTheme.typography.labelMedium.copy(
                fontWeight = FontWeight.Bold,
                fontFeatureSettings = "tnum",
            ),
            color = tokens.ink,
            textAlign = TextAlign.Center,
            maxLines = 1,
        )
    }
}

@Composable
private fun PageNavigationState(
    page: Int,
    total: Int,
    onSeek: (Int) -> Unit,
    content: @Composable (Int, (Float) -> Unit, () -> Unit) -> Unit,
) {
    var preview by remember(total) { mutableStateOf<Int?>(null) }
    val shown = preview ?: page.coerceIn(1, total)
    val haptic = LocalHapticFeedback.current
    content(
        shown,
        { value ->
            val next = value.roundToInt().coerceIn(1, total)
            if (next != (preview ?: shown)) {
                haptic.performHapticFeedback(HapticFeedbackType.TextHandleMove)
                preview = next
                onSeek(next)
            }
        },
        { preview = null },
    )
}

@Composable
private fun PageNavigationSlider(
    page: Int,
    total: Int,
    onChange: (Float) -> Unit,
    onFinish: () -> Unit,
    modifier: Modifier,
) {
    val interactions = rememberEinkControlInteractions()
    val jumpDesc = ctr("跳转页码")
    Slider(
        value = page.toFloat(),
        onValueChange = onChange,
        modifier = modifier.einkControlIndication(interactions).semantics { contentDescription = jumpDesc },
        interactionSource = interactions ?: remember { MutableInteractionSource() },
        enabled = total > 1,
        valueRange = 1f..total.coerceAtLeast(2).toFloat(),
        steps = if (total <= 120) (total - 2).coerceAtLeast(0) else 0,
        onValueChangeFinished = onFinish,
    )
}

@Composable
private fun NavigatorNumber(page: Int, total: Int, halfNumber: Int? = null) {
    val digits = total.toString().length.coerceAtLeast(2)
    val width = with(LocalDensity.current) { (digits * 8 + if (halfNumber == null) 0 else 12).sp.toDp() }
    Box(Modifier.width(width), contentAlignment = Alignment.Center) {
        Text(
            text = readerPageLabel(page, halfNumber),
            color = MaterialTheme.colorScheme.onSurface,
            style = MaterialTheme.typography.labelMedium.copy(fontFeatureSettings = "tnum"),
            textAlign = TextAlign.Center,
            maxLines = 1,
        )
    }
}

@Composable
private fun VolumeButton(
    next: Boolean,
    enabled: Boolean,
    onVolume: (Boolean) -> Unit,
    pointsForward: Boolean = next,
    size: Dp = 48.dp,
) {
    val colors = MaterialTheme.colorScheme
    val background = readerChromeBackgroundColor()
    val interactions = rememberEinkControlInteractions()
    FilledIconButton(
        onClick = { onVolume(next) },
        enabled = enabled,
        modifier = Modifier.size(size).einkControlIndication(interactions),
        interactionSource = interactions,
        colors = IconButtonDefaults.filledIconButtonColors(
            containerColor = background,
            contentColor = colors.onSurface,
            disabledContainerColor = background,
            disabledContentColor = colors.onSurfaceVariant,
        ),
    ) {
        Icon(if (pointsForward) ReaderIcons.SkipNext else ReaderIcons.SkipPrevious, if (next) ctr("下一卷") else ctr("上一卷"))
    }
}
