// SPDX-License-Identifier: Apache-2.0
// Global Mihon Default palette (TachiyomiColorScheme) with AMOLED pure-black option (`2.2A`).
package io.github.xjogger.fakekomga115.mihon

import android.app.Activity
import android.os.Build
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.material3.ColorScheme
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.SideEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.compositionLocalOf
import androidx.compose.runtime.getValue
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.toArgb
import androidx.compose.ui.platform.LocalView
import androidx.core.view.WindowCompat
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.i18n.LocalAppLanguage

val MihonLightColorScheme: ColorScheme = lightColorScheme(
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
    surfaceContainerLowest = Color(0xFFFFFFFF),
    surfaceContainerLow = Color(0xFFF7F2FA),
    surfaceContainer = Color(0xFFF3EDF7),
    surfaceContainerHigh = Color(0xFFECE6F0),
    surfaceContainerHighest = Color(0xFFE6E0E9),
)

val MihonDarkColorScheme: ColorScheme = darkColorScheme(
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

/** Pure-black AMOLED dark palette (`2.2A`): background, surface & lowest container drop to `#000000`. */
val MihonAmoledDarkColorScheme: ColorScheme = MihonDarkColorScheme.copy(
    background = Color(0xFF000000),
    surface = Color(0xFF000000),
    surfaceVariant = Color(0xFF0C0C0F),
    surfaceContainerLowest = Color(0xFF000000),
    surfaceContainerLow = Color(0xFF08080A),
    surfaceContainer = Color(0xFF0E0E12),
    surfaceContainerHigh = Color(0xFF16161C),
    surfaceContainerHighest = Color(0xFF1E1E26),
    outlineVariant = Color(0xFF2C2D35),
)

val LocalMihonDarkTheme = compositionLocalOf { false }

data class ResolvedMihonTheme(
    val colorScheme: ColorScheme,
    val isDark: Boolean,
    val isAmoled: Boolean,
)

fun resolveMihonTheme(
    mode: MihonThemeMode,
    amoledPureBlack: Boolean,
    systemDark: Boolean,
): ResolvedMihonTheme {
    val isDark = when (mode) {
        MihonThemeMode.LIGHT -> false
        MihonThemeMode.DARK -> true
        MihonThemeMode.SYSTEM -> systemDark
    }
    val useAmoled = isDark && amoledPureBlack
    val scheme = when {
        useAmoled -> MihonAmoledDarkColorScheme
        isDark -> MihonDarkColorScheme
        else -> MihonLightColorScheme
    }
    return ResolvedMihonTheme(colorScheme = scheme, isDark = isDark, isAmoled = useAmoled)
}

@Composable
fun MangaAlphaMihonTheme(
    themeMode: MihonThemeMode = MihonThemeMode.SYSTEM,
    amoledPureBlack: Boolean = false,
    content: @Composable () -> Unit,
) {
    val resolved = resolveMihonTheme(themeMode, amoledPureBlack, isSystemInDarkTheme())
    val currentLang by AppStrings.languageFlow.collectAsState()
    val view = LocalView.current

    SideEffect {
        val window = (view.context as? Activity)?.window
        if (window != null) {
            val barColor = resolved.colorScheme.surface.toArgb()
            if (Build.VERSION.SDK_INT < 35) {
                @Suppress("DEPRECATION")
                window.statusBarColor = barColor
                @Suppress("DEPRECATION")
                window.navigationBarColor = resolved.colorScheme.surfaceContainer.toArgb()
            }
            val controller = WindowCompat.getInsetsController(window, view)
            controller.isAppearanceLightStatusBars = !resolved.isDark
            controller.isAppearanceLightNavigationBars = !resolved.isDark
        }
    }

    MaterialTheme(colorScheme = resolved.colorScheme) {
        CompositionLocalProvider(
            LocalAppLanguage provides currentLang,
            LocalMihonDarkTheme provides resolved.isDark,
            content = content,
        )
    }
}
