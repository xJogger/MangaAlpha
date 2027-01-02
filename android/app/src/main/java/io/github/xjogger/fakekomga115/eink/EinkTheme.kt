// INVARIANT(§6.12)

package io.github.xjogger.fakekomga115.eink

import android.view.WindowManager
import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.IndicationNodeFactory
import androidx.compose.foundation.LocalIndication
import androidx.compose.foundation.LocalOverscrollConfiguration
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.interaction.FocusInteraction
import androidx.compose.foundation.interaction.Interaction
import androidx.compose.foundation.interaction.InteractionSource
import androidx.compose.foundation.interaction.PressInteraction
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.ColorScheme
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.LocalContentColor
import androidx.compose.material3.LocalRippleConfiguration
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.SideEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.compositionLocalOf
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.RectangleShape
import androidx.compose.ui.graphics.Shape
import androidx.compose.ui.graphics.drawscope.ContentDrawScope
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.node.DelegatableNode
import androidx.compose.ui.node.DrawModifierNode
import androidx.compose.ui.node.invalidateDraw
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.Density
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import androidx.compose.ui.window.Dialog
import androidx.compose.ui.window.DialogProperties
import androidx.compose.ui.window.DialogWindowProvider
import androidx.core.view.WindowCompat
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.i18n.LocalAppLanguage
import kotlinx.coroutines.launch

/**
 * Semantic 16-level e-ink grayscale & high-contrast binary palette tokens aligned 1:1 with
 * `koplugin/ui/theme_tokens.lua`. Every color is strictly achromatic (`R == G == B`, `alpha == 1f`).
 */
internal data class EinkPaletteTokens(
    val isDark: Boolean,
    val highContrastMono: Boolean,
    val surface: Color,
    val background: Color,
    val surfaceSubtle: Color,
    val surfaceTint: Color,
    val divider: Color,
    val borderSubtle: Color,
    val borderStrong: Color,
    val inkMuted: Color,
    val inkSecondary: Color,
    val ink: Color,
    val accentBg: Color,
    val accentInk: Color,
    val subtleRadius: Dp,
    val pillRadius: Dp,
    val activeIndicatorHeight: Dp,
) {
    val subtleShape: Shape
        get() = if (subtleRadius > 0.dp) RoundedCornerShape(subtleRadius) else RectangleShape

    val pillShape: Shape
        get() = if (pillRadius > 0.dp) RoundedCornerShape(pillRadius) else RectangleShape
}

internal val EinkGrayscaleDayTokens = EinkPaletteTokens(
    isDark = false,
    highContrastMono = false,
    surface = Color(0xFFFFFFFF),
    background = Color(0xFFFFFFFF),
    surfaceSubtle = Color(0xFFEEEEEE),
    surfaceTint = Color(0xFFDDDDDD),
    divider = Color(0xFFDDDDDD),
    borderSubtle = Color(0xFFBBBBBB),
    borderStrong = Color(0xFF000000),
    inkMuted = Color(0xFF555555),
    inkSecondary = Color(0xFF222222),
    ink = Color(0xFF000000),
    accentBg = Color(0xFF000000),
    accentInk = Color(0xFFFFFFFF),
    subtleRadius = 4.dp,
    pillRadius = 10.dp,
    activeIndicatorHeight = 3.dp,
)

internal val EinkGrayscaleNightTokens = EinkPaletteTokens(
    isDark = true,
    highContrastMono = false,
    surface = Color(0xFF000000),
    background = Color(0xFF000000),
    surfaceSubtle = Color(0xFF111111),
    surfaceTint = Color(0xFF222222),
    divider = Color(0xFF333333),
    borderSubtle = Color(0xFF555555),
    borderStrong = Color(0xFFFFFFFF),
    inkMuted = Color(0xFFAAAAAA),
    inkSecondary = Color(0xFFDDDDDD),
    ink = Color(0xFFFFFFFF),
    accentBg = Color(0xFFFFFFFF),
    accentInk = Color(0xFF000000),
    subtleRadius = 4.dp,
    pillRadius = 10.dp,
    activeIndicatorHeight = 3.dp,
)

internal val EinkHighContrastDayTokens = EinkPaletteTokens(
    isDark = false,
    highContrastMono = true,
    surface = Color.White,
    background = Color.White,
    surfaceSubtle = Color.White,
    surfaceTint = Color.White,
    divider = Color.Black,
    borderSubtle = Color.Black,
    borderStrong = Color.Black,
    inkMuted = Color.Black,
    inkSecondary = Color.Black,
    ink = Color.Black,
    accentBg = Color.Black,
    accentInk = Color.White,
    subtleRadius = 0.dp,
    pillRadius = 0.dp,
    activeIndicatorHeight = 3.dp,
)

internal val EinkHighContrastNightTokens = EinkPaletteTokens(
    isDark = true,
    highContrastMono = true,
    surface = Color.Black,
    background = Color.Black,
    surfaceSubtle = Color.Black,
    surfaceTint = Color.Black,
    divider = Color.White,
    borderSubtle = Color.White,
    borderStrong = Color.White,
    inkMuted = Color.White,
    inkSecondary = Color.White,
    ink = Color.White,
    accentBg = Color.White,
    accentInk = Color.Black,
    subtleRadius = 0.dp,
    pillRadius = 0.dp,
    activeIndicatorHeight = 3.dp,
)

internal fun resolveEinkPaletteTokens(
    darkMode: Boolean,
    highContrastMono: Boolean,
): EinkPaletteTokens = when {
    highContrastMono && darkMode -> EinkHighContrastNightTokens
    highContrastMono -> EinkHighContrastDayTokens
    darkMode -> EinkGrayscaleNightTokens
    else -> EinkGrayscaleDayTokens
}

/**
 * 16-level achromatic day color scheme (`R == G == B`, `alpha == 1f`).
 */
internal val EinkGrayscaleColorScheme = lightColorScheme(
    primary = EinkGrayscaleDayTokens.accentBg,
    onPrimary = EinkGrayscaleDayTokens.accentInk,
    primaryContainer = EinkGrayscaleDayTokens.accentBg,
    onPrimaryContainer = EinkGrayscaleDayTokens.accentInk,
    inversePrimary = EinkGrayscaleDayTokens.surface,
    secondary = EinkGrayscaleDayTokens.inkSecondary,
    onSecondary = EinkGrayscaleDayTokens.surface,
    secondaryContainer = EinkGrayscaleDayTokens.surfaceSubtle,
    onSecondaryContainer = EinkGrayscaleDayTokens.ink,
    tertiary = EinkGrayscaleDayTokens.inkSecondary,
    onTertiary = EinkGrayscaleDayTokens.surface,
    tertiaryContainer = EinkGrayscaleDayTokens.surfaceTint,
    onTertiaryContainer = EinkGrayscaleDayTokens.ink,
    background = EinkGrayscaleDayTokens.background,
    onBackground = EinkGrayscaleDayTokens.ink,
    surface = EinkGrayscaleDayTokens.surface,
    onSurface = EinkGrayscaleDayTokens.ink,
    surfaceVariant = EinkGrayscaleDayTokens.surfaceSubtle,
    onSurfaceVariant = EinkGrayscaleDayTokens.inkMuted,
    surfaceTint = EinkGrayscaleDayTokens.surfaceTint,
    surfaceBright = EinkGrayscaleDayTokens.surface,
    surfaceDim = EinkGrayscaleDayTokens.surfaceSubtle,
    surfaceContainerLowest = EinkGrayscaleDayTokens.surface,
    surfaceContainerLow = EinkGrayscaleDayTokens.surfaceSubtle,
    surfaceContainer = EinkGrayscaleDayTokens.surfaceTint,
    surfaceContainerHigh = EinkGrayscaleDayTokens.surface,
    surfaceContainerHighest = EinkGrayscaleDayTokens.surfaceSubtle,
    inverseSurface = EinkGrayscaleDayTokens.accentBg,
    inverseOnSurface = EinkGrayscaleDayTokens.accentInk,
    outline = EinkGrayscaleDayTokens.borderStrong,
    outlineVariant = EinkGrayscaleDayTokens.borderSubtle,
    error = EinkGrayscaleDayTokens.ink,
    onError = EinkGrayscaleDayTokens.surface,
    errorContainer = EinkGrayscaleDayTokens.surfaceSubtle,
    onErrorContainer = EinkGrayscaleDayTokens.ink,
    scrim = EinkGrayscaleDayTokens.surface,
)

/**
 * 16-level achromatic night color scheme (`R == G == B`, `alpha == 1f`).
 */
internal val EinkGrayscaleDarkColorScheme = darkColorScheme(
    primary = EinkGrayscaleNightTokens.accentBg,
    onPrimary = EinkGrayscaleNightTokens.accentInk,
    primaryContainer = EinkGrayscaleNightTokens.accentBg,
    onPrimaryContainer = EinkGrayscaleNightTokens.accentInk,
    inversePrimary = EinkGrayscaleNightTokens.surface,
    secondary = EinkGrayscaleNightTokens.inkSecondary,
    onSecondary = EinkGrayscaleNightTokens.surface,
    secondaryContainer = EinkGrayscaleNightTokens.surfaceSubtle,
    onSecondaryContainer = EinkGrayscaleNightTokens.ink,
    tertiary = EinkGrayscaleNightTokens.inkSecondary,
    onTertiary = EinkGrayscaleNightTokens.surface,
    tertiaryContainer = EinkGrayscaleNightTokens.surfaceTint,
    onTertiaryContainer = EinkGrayscaleNightTokens.ink,
    background = EinkGrayscaleNightTokens.background,
    onBackground = EinkGrayscaleNightTokens.ink,
    surface = EinkGrayscaleNightTokens.surface,
    onSurface = EinkGrayscaleNightTokens.ink,
    surfaceVariant = EinkGrayscaleNightTokens.surfaceSubtle,
    onSurfaceVariant = EinkGrayscaleNightTokens.inkMuted,
    surfaceTint = EinkGrayscaleNightTokens.surfaceTint,
    surfaceBright = EinkGrayscaleNightTokens.surfaceSubtle,
    surfaceDim = EinkGrayscaleNightTokens.surface,
    surfaceContainerLowest = EinkGrayscaleNightTokens.surface,
    surfaceContainerLow = EinkGrayscaleNightTokens.surfaceSubtle,
    surfaceContainer = EinkGrayscaleNightTokens.surfaceTint,
    surfaceContainerHigh = EinkGrayscaleNightTokens.surface,
    surfaceContainerHighest = EinkGrayscaleNightTokens.surfaceSubtle,
    inverseSurface = EinkGrayscaleNightTokens.accentBg,
    inverseOnSurface = EinkGrayscaleNightTokens.accentInk,
    outline = EinkGrayscaleNightTokens.borderStrong,
    outlineVariant = EinkGrayscaleNightTokens.borderSubtle,
    error = EinkGrayscaleNightTokens.ink,
    onError = EinkGrayscaleNightTokens.surface,
    errorContainer = EinkGrayscaleNightTokens.surfaceSubtle,
    onErrorContainer = EinkGrayscaleNightTokens.ink,
    scrim = EinkGrayscaleNightTokens.surface,
)

/**
 * Pure monochrome (#000000 / #FFFFFF) color scheme for high-contrast fast-refresh e-ink mode.
 */
internal val EinkMonoColorScheme = lightColorScheme(
    primary = Color.Black,
    onPrimary = Color.White,
    primaryContainer = Color.Black,
    onPrimaryContainer = Color.White,
    inversePrimary = Color.White,
    secondary = Color.Black,
    onSecondary = Color.White,
    secondaryContainer = Color.Black,
    onSecondaryContainer = Color.White,
    tertiary = Color.Black,
    onTertiary = Color.White,
    tertiaryContainer = Color.Black,
    onTertiaryContainer = Color.White,
    background = Color.White,
    onBackground = Color.Black,
    surface = Color.White,
    onSurface = Color.Black,
    surfaceVariant = Color.White,
    onSurfaceVariant = Color.Black,
    surfaceTint = Color.White,
    surfaceBright = Color.White,
    surfaceDim = Color.White,
    surfaceContainerLowest = Color.White,
    surfaceContainerLow = Color.White,
    surfaceContainer = Color.White,
    surfaceContainerHigh = Color.White,
    surfaceContainerHighest = Color.White,
    inverseSurface = Color.Black,
    inverseOnSurface = Color.White,
    outline = Color.Black,
    outlineVariant = Color.Black,
    error = Color.Black,
    onError = Color.White,
    errorContainer = Color.White,
    onErrorContainer = Color.Black,
    scrim = Color.White,
)

/**
 * Pure monochrome dark (#000000 background / #FFFFFF foreground) color scheme for high-contrast mode.
 * Strictly zero greyscale, zero alpha, zero chroma; inverted buttons use pure white bg / black text.
 */
internal val EinkMonoDarkColorScheme = darkColorScheme(
    primary = Color.White,
    onPrimary = Color.Black,
    primaryContainer = Color.White,
    onPrimaryContainer = Color.Black,
    inversePrimary = Color.Black,
    secondary = Color.White,
    onSecondary = Color.Black,
    secondaryContainer = Color.White,
    onSecondaryContainer = Color.Black,
    tertiary = Color.White,
    onTertiary = Color.Black,
    tertiaryContainer = Color.White,
    onTertiaryContainer = Color.Black,
    background = Color.Black,
    onBackground = Color.White,
    surface = Color.Black,
    onSurface = Color.White,
    surfaceVariant = Color.Black,
    onSurfaceVariant = Color.White,
    surfaceTint = Color.Black,
    surfaceBright = Color.Black,
    surfaceDim = Color.Black,
    surfaceContainerLowest = Color.Black,
    surfaceContainerLow = Color.Black,
    surfaceContainer = Color.Black,
    surfaceContainerHigh = Color.Black,
    surfaceContainerHighest = Color.Black,
    inverseSurface = Color.White,
    inverseOnSurface = Color.Black,
    outline = Color.White,
    outlineVariant = Color.White,
    error = Color.White,
    onError = Color.Black,
    errorContainer = Color.Black,
    onErrorContainer = Color.White,
    scrim = Color.Black,
)

internal fun resolveEinkColorScheme(
    darkMode: Boolean,
    highContrastMono: Boolean,
): ColorScheme = when {
    highContrastMono && darkMode -> EinkMonoDarkColorScheme
    highContrastMono -> EinkMonoColorScheme
    darkMode -> EinkGrayscaleDarkColorScheme
    else -> EinkGrayscaleColorScheme
}

internal val LocalEinkDarkMode = compositionLocalOf { false }
internal val LocalEinkHighContrastMono = compositionLocalOf { false }
internal val LocalEinkPaletteTokens = compositionLocalOf { EinkGrayscaleDayTokens }
internal val LocalEinkBottomBarStyle = compositionLocalOf { EinkBottomBarStyle.ICON_TEXT }

/**
 * Zero-ripple, zero-animation press/focus indication that draws a crisp 2dp monochrome inner frame.
 */
internal data object EinkSolidBorderIndication : IndicationNodeFactory {
    override fun create(interactionSource: InteractionSource): DelegatableNode =
        createBorderIndicationNode(interactionSource, Color.Black)
}

internal data object EinkSolidWhiteBorderIndication : IndicationNodeFactory {
    override fun create(interactionSource: InteractionSource): DelegatableNode =
        createBorderIndicationNode(interactionSource, Color.White)
}

private fun createBorderIndicationNode(
    interactionSource: InteractionSource,
    borderColor: Color,
): DelegatableNode = object : Modifier.Node(), DrawModifierNode {
    private val active = mutableSetOf<Interaction>()

    override fun onAttach() {
        coroutineScope.launch {
            interactionSource.interactions.collect { interaction ->
                when (interaction) {
                    is PressInteraction.Press, is FocusInteraction.Focus -> active.add(interaction)
                    is PressInteraction.Release -> active.remove(interaction.press)
                    is PressInteraction.Cancel -> active.remove(interaction.press)
                    is FocusInteraction.Unfocus -> active.remove(interaction.focus)
                }
                invalidateDraw()
            }
        }
    }

    override fun onDetach() {
        active.clear()
    }

    override fun ContentDrawScope.draw() {
        drawContent()
        if (active.isNotEmpty()) {
            val strokePx = 2.dp.toPx()
            val half = strokePx / 2f
            val drawW = (size.width - strokePx).coerceAtLeast(0f)
            val drawH = (size.height - strokePx).coerceAtLeast(0f)
            if (drawW > 0f && drawH > 0f) {
                drawRect(
                    color = borderColor,
                    topLeft = Offset(half, half),
                    size = Size(drawW, drawH),
                    style = Stroke(width = strokePx),
                )
            }
        }
    }
}

@OptIn(ExperimentalFoundationApi::class, ExperimentalMaterial3Api::class)
@Composable
internal fun EinkMonoTheme(
    textScale: EinkTextScale = EinkTextScale.NORMAL,
    darkMode: Boolean = false,
    highContrastMono: Boolean = false,
    bottomBarStyle: EinkBottomBarStyle = EinkBottomBarStyle.ICON_TEXT,
    content: @Composable () -> Unit,
) {
    val tokens = resolveEinkPaletteTokens(darkMode = darkMode, highContrastMono = highContrastMono)
    val colors = resolveEinkColorScheme(darkMode = darkMode, highContrastMono = highContrastMono)
    val indication = if (darkMode) EinkSolidWhiteBorderIndication else EinkSolidBorderIndication
    val currentLang by AppStrings.languageFlow.collectAsState()
    val baseDensity = LocalDensity.current
    val scaledDensity = Density(
        density = baseDensity.density,
        fontScale = baseDensity.fontScale * textScale.multiplier,
    )
    MaterialTheme(colorScheme = colors) {
        CompositionLocalProvider(
            LocalAppLanguage provides currentLang,
            LocalEinkDarkMode provides darkMode,
            LocalEinkHighContrastMono provides highContrastMono,
            LocalEinkPaletteTokens provides tokens,
            LocalEinkBottomBarStyle provides bottomBarStyle,
            LocalDensity provides scaledDensity,
            LocalIndication provides indication,
            LocalRippleConfiguration provides null,
            LocalOverscrollConfiguration provides null,
            LocalContentColor provides colors.onBackground,
            content = content,
        )
    }
}

/**
 * E-ink modal dialog with zero dim scrim and zero window animation.
 * High-contrast mode uses classic double-border square frame; default 16-level grayscale uses a
 * subtle 4dp rounded border with hairline header divider.
 */
@Composable
internal fun EinkDialog(
    onDismissRequest: () -> Unit,
    title: String? = null,
    properties: DialogProperties = DialogProperties(usePlatformDefaultWidth = false),
    content: @Composable ColumnScope.() -> Unit,
) {
    val tokens = LocalEinkPaletteTokens.current
    val darkMode = LocalEinkDarkMode.current
    Dialog(onDismissRequest = onDismissRequest, properties = properties) {
        val view = LocalView.current
        SideEffect {
            val window = (view.parent as? DialogWindowProvider)?.window
            if (window != null) {
                window.clearFlags(WindowManager.LayoutParams.FLAG_DIM_BEHIND)
                window.setDimAmount(0f)
                window.setWindowAnimations(0)
                WindowCompat.getInsetsController(window, view).apply {
                    isAppearanceLightStatusBars = !darkMode
                    isAppearanceLightNavigationBars = !darkMode
                }
            }
        }
        val frameModifier = if (tokens.highContrastMono) {
            Modifier
                .fillMaxWidth()
                .padding(horizontal = 20.dp)
                .background(tokens.background)
                .border(2.dp, tokens.borderStrong)
                .padding(4.dp)
                .border(1.dp, tokens.borderStrong)
                .background(tokens.background)
                .padding(16.dp)
        } else {
            val shape = tokens.subtleShape
            Modifier
                .fillMaxWidth()
                .padding(horizontal = 20.dp)
                .background(tokens.background, shape)
                .border(1.dp, tokens.borderStrong, shape)
                .padding(16.dp)
        }
        Box(modifier = frameModifier) {
            Column(modifier = Modifier.fillMaxWidth()) {
                if (!title.isNullOrBlank()) {
                    Text(
                        text = title,
                        style = MaterialTheme.typography.titleMedium.copy(fontWeight = FontWeight.Bold),
                        color = tokens.ink,
                        modifier = Modifier.padding(bottom = 10.dp),
                    )
                    EinkDivider(modifier = Modifier.padding(bottom = 12.dp))
                }
                content()
            }
        }
    }
}

@Composable
internal fun EinkMonoButton(
    label: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
    filled: Boolean = false,
) {
    val tokens = LocalEinkPaletteTokens.current
    val shape = tokens.subtleShape
    val bg = when {
        filled && enabled -> tokens.accentBg
        enabled && !tokens.highContrastMono -> tokens.surfaceSubtle
        else -> tokens.surface
    }
    val fg = when {
        filled && enabled -> tokens.accentInk
        !enabled -> tokens.inkMuted
        else -> tokens.ink
    }
    val borderWidth = if (tokens.highContrastMono && enabled) 2.dp else 1.dp
    val borderColor = when {
        filled && enabled -> tokens.accentBg
        !enabled && !tokens.highContrastMono -> tokens.divider
        tokens.highContrastMono -> tokens.borderStrong
        else -> tokens.borderSubtle
    }
    Box(
        modifier = modifier
            .heightIn(min = 40.dp)
            .background(bg, shape)
            .border(borderWidth, borderColor, shape)
            .clickable(enabled = enabled, role = Role.Button, onClick = onClick)
            .padding(horizontal = 12.dp, vertical = 8.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = label,
            style = MaterialTheme.typography.labelLarge.copy(
                fontWeight = if (filled || enabled) FontWeight.Bold else FontWeight.Normal,
            ),
            color = fg,
            textAlign = TextAlign.Center,
        )
    }
}

@Composable
internal fun EinkMonoChip(
    label: String,
    selected: Boolean,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
) {
    val tokens = LocalEinkPaletteTokens.current
    val shape = tokens.pillShape
    val bg = when {
        selected -> tokens.accentBg
        !tokens.highContrastMono -> tokens.surfaceSubtle
        else -> tokens.surface
    }
    val fg = when {
        selected -> tokens.accentInk
        !enabled -> tokens.inkMuted
        else -> tokens.ink
    }
    val borderWidth = if (selected && tokens.highContrastMono) 2.dp else 1.dp
    val borderColor = when {
        selected -> tokens.borderStrong
        tokens.highContrastMono -> tokens.borderStrong
        else -> tokens.borderSubtle
    }
    Box(
        modifier = modifier
            .heightIn(min = 36.dp)
            .background(bg, shape)
            .border(borderWidth, borderColor, shape)
            .selectable(selected = selected, enabled = enabled, role = Role.RadioButton, onClick = onClick)
            .padding(horizontal = 10.dp, vertical = 6.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = label,
            style = MaterialTheme.typography.labelMedium.copy(
                fontWeight = if (selected) FontWeight.Bold else FontWeight.Normal,
            ),
            color = fg,
            textAlign = TextAlign.Center,
        )
    }
}

@Composable
internal fun EinkDivider(
    modifier: Modifier = Modifier,
    thickness: Dp = 1.dp,
) {
    HorizontalDivider(
        modifier = modifier.fillMaxWidth(),
        thickness = thickness,
        color = LocalEinkPaletteTokens.current.divider,
    )
}
