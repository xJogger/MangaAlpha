// SPDX-License-Identifier: Apache-2.0
// Reader chrome adapted from Mihon v0.21.3 (Mihon Open Source Project).
package io.github.xjogger.fakekomga115.reader.ui

import android.content.Context
import android.content.SharedPreferences
import android.content.res.Configuration
import android.view.View
import android.view.Window
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.EnterTransition
import androidx.compose.animation.ExitTransition
import androidx.compose.foundation.ExperimentalFoundationApi
import androidx.compose.foundation.IndicationNodeFactory
import androidx.compose.foundation.LocalIndication
import androidx.compose.foundation.LocalOverscrollConfiguration
import androidx.compose.foundation.indication
import androidx.compose.foundation.interaction.FocusInteraction
import androidx.compose.foundation.interaction.Interaction
import androidx.compose.foundation.interaction.InteractionSource
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.interaction.PressInteraction
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.ColorScheme
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.LocalContentColor
import androidx.compose.material3.LocalRippleConfiguration
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.material3.surfaceColorAtElevation
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.SideEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.compositionLocalOf
import androidx.compose.runtime.compositionLocalWithComputedDefaultOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.drawscope.ContentDrawScope
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.node.DelegatableNode
import androidx.compose.ui.node.DrawModifierNode
import androidx.compose.ui.node.invalidateDraw
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import androidx.compose.ui.window.DialogWindowProvider
import androidx.core.view.WindowCompat
import io.github.xjogger.fakekomga115.eink.EinkBottomBarStyle
import io.github.xjogger.fakekomga115.eink.EinkGrayscaleColorScheme
import io.github.xjogger.fakekomga115.eink.EinkGrayscaleDarkColorScheme
import io.github.xjogger.fakekomga115.eink.EinkShelfPrefs
import io.github.xjogger.fakekomga115.eink.LocalEinkBottomBarStyle
import io.github.xjogger.fakekomga115.eink.LocalEinkDarkMode
import io.github.xjogger.fakekomga115.eink.LocalEinkHighContrastMono
import io.github.xjogger.fakekomga115.eink.LocalEinkPaletteTokens
import io.github.xjogger.fakekomga115.eink.resolveEinkPaletteTokens
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.i18n.LocalAppLanguage
import io.github.xjogger.fakekomga115.i18n.ctr
import io.github.xjogger.fakekomga115.reader.model.EINK_SHELF_KEY_DARK_MODE
import io.github.xjogger.fakekomga115.reader.model.EINK_SHELF_PREFS_NAME
import io.github.xjogger.fakekomga115.reader.model.readEinkDarkModePref
import kotlinx.coroutines.launch

// Mihon's Default palette, from TachiyomiColorScheme (primary #2979FF, neutral #919094).
internal val ReaderMihonDarkColors = darkColorScheme(
    primary = Color(0xFFB0C6FF),
    onPrimary = Color(0xFF002D6E),
    primaryContainer = Color(0xFF00429B),
    onPrimaryContainer = Color(0xFFD9E2FF),
    inversePrimary = Color(0xFF0058CA),
    secondary = Color(0xFFB0C6FF),
    onSecondary = Color(0xFF002D6E),
    secondaryContainer = Color(0xFF00429B),
    onSecondaryContainer = Color(0xFFD9E2FF),
    tertiary = Color(0xFF7ADC77),
    onTertiary = Color(0xFF003909),
    tertiaryContainer = Color(0xFF005312),
    onTertiaryContainer = Color(0xFF95F990),
    background = Color(0xFF1B1B1F),
    onBackground = Color(0xFFE3E2E6),
    surface = Color(0xFF1B1B1F),
    onSurface = Color(0xFFE3E2E6),
    surfaceVariant = Color(0xFF211F26),
    onSurfaceVariant = Color(0xFFC5C6D0),
    surfaceTint = Color(0xFFB0C6FF),
    inverseSurface = Color(0xFFE3E2E6),
    inverseOnSurface = Color(0xFF1B1B1F),
    error = Color(0xFFFFB4AB),
    onError = Color(0xFF690005),
    errorContainer = Color(0xFF93000A),
    onErrorContainer = Color(0xFFFFDAD6),
    outline = Color(0xFF8F9099),
    outlineVariant = Color(0xFF44464F),
    surfaceContainerLowest = Color(0xFF1A181D),
    surfaceContainerLow = Color(0xFF1E1C22),
    surfaceContainer = Color(0xFF211F26),
    surfaceContainerHigh = Color(0xFF292730),
    surfaceContainerHighest = Color(0xFF302E38),
)

internal val ReaderMihonLightColors = lightColorScheme(
    primary = Color(0xFF0058CA),
    onPrimary = Color(0xFFFFFFFF),
    primaryContainer = Color(0xFFD9E2FF),
    onPrimaryContainer = Color(0xFF001945),
    inversePrimary = Color(0xFFB0C6FF),
    secondary = Color(0xFF0058CA),
    onSecondary = Color(0xFFFFFFFF),
    secondaryContainer = Color(0xFFD9E2FF),
    onSecondaryContainer = Color(0xFF001945),
    tertiary = Color(0xFF006E1B),
    onTertiary = Color(0xFFFFFFFF),
    tertiaryContainer = Color(0xFF95F990),
    onTertiaryContainer = Color(0xFF002203),
    background = Color(0xFFFEFBFF),
    onBackground = Color(0xFF1B1B1F),
    surface = Color(0xFFFEFBFF),
    onSurface = Color(0xFF1B1B1F),
    surfaceVariant = Color(0xFFF3EDF7),
    onSurfaceVariant = Color(0xFF44464F),
    surfaceTint = Color(0xFF0058CA),
    inverseSurface = Color(0xFF303034),
    inverseOnSurface = Color(0xFFF2F0F4),
    error = Color(0xFFBA1A1A),
    onError = Color(0xFFFFFFFF),
    errorContainer = Color(0xFFFFDAD6),
    onErrorContainer = Color(0xFF410002),
    outline = Color(0xFF757780),
    outlineVariant = Color(0xFFC5C6D0),
    surfaceContainerLowest = Color(0xFFF5F1F8),
    surfaceContainerLow = Color(0xFFF7F2FA),
    surfaceContainer = Color(0xFFF3EDF7),
    surfaceContainerHigh = Color(0xFFFCF7FF),
    surfaceContainerHighest = Color(0xFFFCF7FF),
)

internal val ReaderEinkColors = lightColorScheme(
    primary = Color.Black, onPrimary = Color.White,
    primaryContainer = Color.Black, onPrimaryContainer = Color.White, inversePrimary = Color.White,
    secondary = Color.Black, onSecondary = Color.White,
    secondaryContainer = Color.Black, onSecondaryContainer = Color.White,
    tertiary = Color.Black, onTertiary = Color.White,
    tertiaryContainer = Color.Black, onTertiaryContainer = Color.White,
    background = Color.White, onBackground = Color.Black,
    surface = Color.White, onSurface = Color.Black,
    surfaceVariant = Color.White, onSurfaceVariant = Color.Black, surfaceTint = Color.White,
    surfaceBright = Color.White, surfaceDim = Color.White,
    surfaceContainerLowest = Color.White, surfaceContainerLow = Color.White,
    surfaceContainer = Color.White, surfaceContainerHigh = Color.White, surfaceContainerHighest = Color.White,
    inverseSurface = Color.Black, inverseOnSurface = Color.White,
    outline = Color.Black, outlineVariant = Color.Black,
    error = Color.Black, onError = Color.White,
    errorContainer = Color.Black, onErrorContainer = Color.White, scrim = Color.Black,
)

/**
 * Pure monochrome dark color scheme (#000000 / #FFFFFF) for e-ink UI chrome (Decision D1).
 * Strictly affects reader UI chrome only; never mutates manga image `invertedColors`.
 */
internal val ReaderEinkDarkColors = darkColorScheme(
    primary = Color.White, onPrimary = Color.Black,
    primaryContainer = Color.White, onPrimaryContainer = Color.Black, inversePrimary = Color.Black,
    secondary = Color.White, onSecondary = Color.Black,
    secondaryContainer = Color.White, onSecondaryContainer = Color.Black,
    tertiary = Color.White, onTertiary = Color.Black,
    tertiaryContainer = Color.White, onTertiaryContainer = Color.Black,
    background = Color.Black, onBackground = Color.White,
    surface = Color.Black, onSurface = Color.White,
    surfaceVariant = Color.Black, onSurfaceVariant = Color.White, surfaceTint = Color.Black,
    surfaceBright = Color.Black, surfaceDim = Color.Black,
    surfaceContainerLowest = Color.Black, surfaceContainerLow = Color.Black,
    surfaceContainer = Color.Black, surfaceContainerHigh = Color.Black, surfaceContainerHighest = Color.Black,
    inverseSurface = Color.White, inverseOnSurface = Color.Black,
    outline = Color.White, outlineVariant = Color.White,
    error = Color.White, onError = Color.Black,
    errorContainer = Color.Black, onErrorContainer = Color.White, scrim = Color.Black,
)

internal val ReaderEinkGrayscaleColors = EinkGrayscaleColorScheme
internal val ReaderEinkGrayscaleDarkColors = EinkGrayscaleDarkColorScheme

internal val LocalReaderEinkMode = compositionLocalOf { false }

internal val LocalReaderEinkDarkMode = compositionLocalOf { false }

internal val LocalReaderDarkTheme = compositionLocalWithComputedDefaultOf {
    (LocalConfiguration.currentValue.uiMode and Configuration.UI_MODE_NIGHT_MASK) ==
        Configuration.UI_MODE_NIGHT_YES
}

internal fun readerBarBackgroundColor(colorScheme: ColorScheme, isDark: Boolean): Color =
    colorScheme.surfaceColorAtElevation(3.dp).copy(alpha = if (isDark) 0.90f else 0.95f)

@Composable
internal fun readerChromeBackgroundColor(): Color = if (LocalReaderEinkMode.current) {
    MaterialTheme.colorScheme.surface
} else {
    readerBarBackgroundColor(MaterialTheme.colorScheme, LocalReaderDarkTheme.current)
}

@Composable
internal fun ReaderChromeVisibility(
    visible: Boolean,
    modifier: Modifier,
    enter: EnterTransition,
    exit: ExitTransition,
    content: @Composable () -> Unit,
) {
    if (LocalReaderEinkMode.current) {
        if (visible) Box(modifier) { content() }
    } else {
        AnimatedVisibility(visible, modifier, enter, exit) { content() }
    }
}

@OptIn(ExperimentalFoundationApi::class, ExperimentalMaterial3Api::class)
@Composable
internal fun ReaderTheme(
    einkMode: Boolean = false,
    einkDarkMode: Boolean? = null,
    einkHighContrastMono: Boolean? = null,
    einkBottomBarStyle: EinkBottomBarStyle? = null,
    quickSheetHost: EinkReaderQuickSheetHostState? = null,
    content: @Composable () -> Unit,
) {
    val context = LocalContext.current
    var persistedEinkDark by remember(context, einkMode) {
        mutableStateOf(
            if (einkMode) runCatching { readEinkDarkModePref(context) }.getOrDefault(false) else false,
        )
    }
    var persistedHighContrast by remember(context, einkMode) {
        mutableStateOf(
            if (einkMode) runCatching { EinkShelfPrefs.isHighContrastMono(context) }.getOrDefault(false) else false,
        )
    }
    var persistedBottomBarStyle by remember(context, einkMode) {
        mutableStateOf(
            if (einkMode) {
                runCatching { EinkShelfPrefs.loadBottomBarStyle(context) }.getOrDefault(EinkBottomBarStyle.ICON_TEXT)
            } else {
                EinkBottomBarStyle.ICON_TEXT
            },
        )
    }
    if (einkMode && (einkDarkMode == null || einkHighContrastMono == null || einkBottomBarStyle == null)) {
        DisposableEffect(context) {
            val prefs = runCatching {
                val appCtx = context.applicationContext ?: context
                appCtx.getSharedPreferences(EINK_SHELF_PREFS_NAME, Context.MODE_PRIVATE)
            }.getOrNull()
            if (prefs != null) {
                persistedEinkDark = prefs.getBoolean(EINK_SHELF_KEY_DARK_MODE, false)
                persistedHighContrast = prefs.getBoolean(EinkShelfPrefs.KEY_HIGH_CONTRAST_MONO, false)
                persistedBottomBarStyle = EinkBottomBarStyle.fromWire(prefs.getString(EinkShelfPrefs.KEY_BOTTOM_BAR_STYLE, null))
            }
            val listener = SharedPreferences.OnSharedPreferenceChangeListener { sp, key ->
                if (key == null || key == EINK_SHELF_KEY_DARK_MODE) {
                    persistedEinkDark = sp.getBoolean(EINK_SHELF_KEY_DARK_MODE, false)
                }
                if (key == null || key == EinkShelfPrefs.KEY_HIGH_CONTRAST_MONO) {
                    persistedHighContrast = sp.getBoolean(EinkShelfPrefs.KEY_HIGH_CONTRAST_MONO, false)
                }
                if (key == null || key == EinkShelfPrefs.KEY_BOTTOM_BAR_STYLE) {
                    persistedBottomBarStyle = EinkBottomBarStyle.fromWire(sp.getString(EinkShelfPrefs.KEY_BOTTOM_BAR_STYLE, null))
                }
            }
            prefs?.registerOnSharedPreferenceChangeListener(listener)
            onDispose {
                prefs?.unregisterOnSharedPreferenceChangeListener(listener)
            }
        }
    }
    val resolvedEinkDark = einkMode && (einkDarkMode ?: persistedEinkDark)
    val resolvedHighContrast = einkMode && (einkHighContrastMono ?: persistedHighContrast)
    val resolvedBarStyle = einkBottomBarStyle ?: persistedBottomBarStyle
    val isDark = if (einkMode) resolvedEinkDark else isSystemInDarkTheme()
    val colors = when {
        einkMode && resolvedHighContrast && resolvedEinkDark -> ReaderEinkDarkColors
        einkMode && resolvedHighContrast -> ReaderEinkColors
        einkMode && resolvedEinkDark -> ReaderEinkGrayscaleDarkColors
        einkMode -> ReaderEinkGrayscaleColors
        isDark -> ReaderMihonDarkColors
        else -> ReaderMihonLightColors
    }
    val tokens = resolveEinkPaletteTokens(darkMode = resolvedEinkDark, highContrastMono = resolvedHighContrast)
    val resolvedQuickSheetHost = if (einkMode) quickSheetHost ?: remember { EinkReaderQuickSheetHostState() } else null
    CompositionLocalProvider(
        LocalReaderEinkMode provides einkMode,
        LocalReaderEinkDarkMode provides resolvedEinkDark,
    ) {
        ReaderTheme(colors, isDark) {
            if (einkMode) {
                CompositionLocalProvider(
                    LocalEinkDarkMode provides resolvedEinkDark,
                    LocalEinkHighContrastMono provides resolvedHighContrast,
                    LocalEinkPaletteTokens provides tokens,
                    LocalEinkBottomBarStyle provides resolvedBarStyle,
                    LocalEinkReaderQuickSheetHost provides resolvedQuickSheetHost,
                    LocalIndication provides if (resolvedEinkDark) EinkDarkControlIndication else EinkControlIndication,
                    LocalRippleConfiguration provides null,
                    LocalOverscrollConfiguration provides null,
                ) {
                    content()
                    if (resolvedQuickSheetHost != null) {
                        EinkReaderQuickSheetHostOverlay(resolvedQuickSheetHost)
                    }
                }
            } else {
                content()
            }
        }
    }
}

@Composable
private fun EinkReaderQuickSheetHostOverlay(host: EinkReaderQuickSheetHostState) {
    val activeSheet = host.activeSheet ?: return
    EinkReaderQuickSheetOverlay(
        kind = activeSheet,
        actions = host.activeActions,
        onDismiss = host::dismiss,
    )
}

@Composable
internal fun rememberEinkControlInteractions(): MutableInteractionSource? =
    if (LocalReaderEinkMode.current) remember { MutableInteractionSource() } else null

@Composable
internal fun Modifier.einkControlIndication(interactions: MutableInteractionSource?): Modifier {
    if (interactions == null) return this
    val resolved = LocalIndication.current.takeIf { it === EinkControlIndication || it === EinkDarkControlIndication }
        ?: if (LocalReaderEinkDarkMode.current) EinkDarkControlIndication else EinkControlIndication
    return indication(interactions, resolved)
}

private data object EinkControlIndication : IndicationNodeFactory {
    override fun create(interactionSource: InteractionSource): DelegatableNode =
        object : Modifier.Node(), DrawModifierNode {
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

            override fun onDetach() = active.clear()

            override fun ContentDrawScope.draw() {
                drawContent()
                if (active.isNotEmpty()) {
                    drawRect(Color.White, style = Stroke(4.dp.toPx()))
                    drawRect(Color.Black, style = Stroke(2.dp.toPx()))
                }
            }
        }
}

private data object EinkDarkControlIndication : IndicationNodeFactory {
    override fun create(interactionSource: InteractionSource): DelegatableNode =
        object : Modifier.Node(), DrawModifierNode {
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

            override fun onDetach() = active.clear()

            override fun ContentDrawScope.draw() {
                drawContent()
                if (active.isNotEmpty()) {
                    drawRect(Color.Black, style = Stroke(4.dp.toPx()))
                    drawRect(Color.White, style = Stroke(2.dp.toPx()))
                }
            }
        }
}

@Composable
internal fun ReaderTheme(colors: ColorScheme, isDark: Boolean, content: @Composable () -> Unit) {
    val currentLang by AppStrings.languageFlow.collectAsState()
    MaterialTheme(colorScheme = colors) {
        CompositionLocalProvider(
            LocalAppLanguage provides currentLang,
            LocalReaderDarkTheme provides isDark,
            LocalContentColor provides colors.onSurface,
            content = content,
        )
    }
}

internal fun applyReaderSystemBarAppearance(window: Window, view: View, lightBars: Boolean) {
    WindowCompat.getInsetsController(window, view).apply {
        isAppearanceLightNavigationBars = lightBars
        isAppearanceLightStatusBars = lightBars
    }
}

@Composable
internal fun ReaderSheetSystemBars(clearDim: Boolean = false) {
    val view = LocalView.current
    val window = (view.parent as? DialogWindowProvider)?.window
    val lightBars = !LocalReaderDarkTheme.current
    SideEffect {
        if (window != null) {
            if (clearDim) window.setDimAmount(0f)
            applyReaderSystemBarAppearance(window, view, lightBars)
        }
    }
}

@Composable
internal fun IncognitoBanner() {
    Surface(
        color = MaterialTheme.colorScheme.surfaceContainerHigh,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Text(
            text = ctr("无痕阅读模式"),
            modifier = Modifier.padding(horizontal = 16.dp, vertical = 4.dp),
            style = MaterialTheme.typography.labelSmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            textAlign = TextAlign.Center,
        )
    }
}
