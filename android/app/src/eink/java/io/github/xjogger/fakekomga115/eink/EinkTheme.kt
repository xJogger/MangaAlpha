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
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.LocalContentColor
import androidx.compose.material3.LocalRippleConfiguration
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.SideEffect
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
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
import kotlinx.coroutines.launch

/**
 * Pure monochrome (#000000 / #FFFFFF) color scheme for zero-greyscale e-ink UI.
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
 * Zero-ripple, zero-animation press/focus indication that draws a crisp 2dp pure-black inner frame.
 */
internal data object EinkSolidBorderIndication : IndicationNodeFactory {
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
                            color = Color.Black,
                            topLeft = Offset(half, half),
                            size = Size(drawW, drawH),
                            style = Stroke(width = strokePx),
                        )
                    }
                }
            }
        }
}

@OptIn(ExperimentalFoundationApi::class, ExperimentalMaterial3Api::class)
@Composable
internal fun EinkMonoTheme(
    textScale: EinkTextScale = EinkTextScale.NORMAL,
    content: @Composable () -> Unit,
) {
    val baseDensity = LocalDensity.current
    val scaledDensity = Density(
        density = baseDensity.density,
        fontScale = baseDensity.fontScale * textScale.multiplier,
    )
    MaterialTheme(colorScheme = EinkMonoColorScheme) {
        CompositionLocalProvider(
            LocalDensity provides scaledDensity,
            LocalIndication provides EinkSolidBorderIndication,
            LocalRippleConfiguration provides null,
            LocalOverscrollConfiguration provides null,
            LocalContentColor provides Color.Black,
            content = content,
        )
    }
}

/**
 * Pure-white double-bordered e-ink dialog with zero dim scrim and zero window animation.
 * Outer 2dp black border + 4dp white inset + inner 1dp black border.
 */
@Composable
internal fun EinkDialog(
    onDismissRequest: () -> Unit,
    title: String? = null,
    properties: DialogProperties = DialogProperties(usePlatformDefaultWidth = false),
    content: @Composable ColumnScope.() -> Unit,
) {
    Dialog(onDismissRequest = onDismissRequest, properties = properties) {
        val view = LocalView.current
        SideEffect {
            val window = (view.parent as? DialogWindowProvider)?.window
            if (window != null) {
                window.clearFlags(WindowManager.LayoutParams.FLAG_DIM_BEHIND)
                window.setDimAmount(0f)
                window.setWindowAnimations(0)
            }
        }
        Box(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = 20.dp)
                .background(Color.White)
                .border(2.dp, Color.Black)
                .padding(4.dp)
                .border(1.dp, Color.Black)
                .background(Color.White)
                .padding(16.dp),
        ) {
            Column(modifier = Modifier.fillMaxWidth()) {
                if (!title.isNullOrBlank()) {
                    Text(
                        text = title,
                        style = MaterialTheme.typography.titleMedium.copy(fontWeight = FontWeight.Bold),
                        color = Color.Black,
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
    val bg = if (filled && enabled) Color.Black else Color.White
    val fg = if (filled && enabled) Color.White else Color.Black
    val borderWidth = if (enabled) 2.dp else 1.dp
    Box(
        modifier = modifier
            .heightIn(min = 44.dp)
            .background(bg)
            .border(borderWidth, Color.Black)
            .clickable(enabled = enabled, role = Role.Button, onClick = onClick)
            .padding(horizontal = 14.dp, vertical = 10.dp),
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
    val bg = if (selected) Color.Black else Color.White
    val fg = if (selected) Color.White else Color.Black
    Box(
        modifier = modifier
            .heightIn(min = 38.dp)
            .background(bg)
            .border(if (selected) 2.dp else 1.dp, Color.Black)
            .selectable(selected = selected, enabled = enabled, role = Role.RadioButton, onClick = onClick)
            .padding(horizontal = 12.dp, vertical = 8.dp),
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
        color = Color.Black,
    )
}
