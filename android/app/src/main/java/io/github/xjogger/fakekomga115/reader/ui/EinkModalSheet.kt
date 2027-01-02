package io.github.xjogger.fakekomga115.reader.ui

import androidx.activity.compose.BackHandler
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.displayCutout
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.union
import androidx.compose.foundation.layout.windowInsetsPadding
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.RectangleShape
import androidx.compose.ui.layout.SubcomposeLayout
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.paneTitle
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.Constraints
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.eink.LocalEinkPaletteTokens
import io.github.xjogger.fakekomga115.i18n.ctr
import io.github.xjogger.fakekomga115.i18n.ctrf
import kotlin.math.roundToInt

@Composable
internal fun EinkModalSheet(
    onDismiss: () -> Unit,
    title: String,
    scrim: Color = Color.Transparent,
    colorPreview: Boolean = false,
    header: @Composable () -> Unit = {},
    blocks: List<@Composable () -> Unit>,
    pinnedCount: Int = 0,
    compactHeader: (@Composable () -> Unit)? = null,
) {
    val colors = MaterialTheme.colorScheme
    val tokens = LocalEinkPaletteTokens.current
    val isEinkDark = LocalReaderEinkDarkMode.current
    // Enforce zero translucent scrim in e-ink mode (zero grey dim overlay over manga page).
    val effectiveScrim = if (isEinkDark) Color.Transparent else scrim
    val sheetShape = if (tokens.highContrastMono) {
        RectangleShape
    } else {
        RoundedCornerShape(topStart = tokens.subtleRadius, topEnd = tokens.subtleRadius)
    }
    BackHandler(onBack = onDismiss)
    Box(Modifier.fillMaxSize()) {
        Box(
            Modifier.matchParentSize().background(effectiveScrim)
                .clickable(interactionSource = null, indication = null, onClickLabel = ctr("关闭菜单"), onClick = onDismiss),
        )
        BoxWithConstraints(
            Modifier.fillMaxSize().windowInsetsPadding(
                readerStatusBarInsets().union(readerNavigationBarInsets()).union(WindowInsets.displayCutout),
            ),
            contentAlignment = Alignment.BottomCenter,
        ) {
            val useCompactHeader = maxHeight < 210.dp && compactHeader != null
            Surface(
                Modifier.fillMaxWidth()
                    .then(if (isEinkDark) Modifier.border(1.dp, tokens.borderSubtle, sheetShape) else Modifier)
                    .semantics { paneTitle = title },
                shape = sheetShape,
                color = colors.surface,
                contentColor = colors.onSurface,
            ) {
                EinkSheetPages(
                    colorPreview,
                    title = {
                        Column {
                            HorizontalDivider(color = tokens.divider)
                            if (useCompactHeader) {
                                compactHeader?.invoke()
                            } else {
                                Row(
                                    Modifier.fillMaxWidth().padding(horizontal = 12.dp, vertical = 2.dp),
                                    horizontalArrangement = Arrangement.spacedBy(4.dp),
                                    verticalAlignment = Alignment.CenterVertically,
                                ) {
                                    Text(
                                        title,
                                        Modifier.weight(1f),
                                        style = MaterialTheme.typography.titleSmall,
                                        color = colors.onSurface,
                                    )
                                    EinkButton(ctr("关闭"), onClick = onDismiss)
                                }
                                header()
                            }
                        }
                    },
                    blocks = blocks,
                    pinnedCount = pinnedCount,
                )
            }
        }
    }
}

@Composable
private fun EinkSheetPages(
    colorPreview: Boolean,
    title: @Composable () -> Unit,
    blocks: List<@Composable () -> Unit>,
    pinnedCount: Int,
) {
    var requestedPage by remember { mutableIntStateOf(0) }
    SubcomposeLayout { constraints ->
        val width = constraints.maxWidth
        val rowConstraints = Constraints.fixedWidth(width)
        val heading = subcompose("title", title).single().measure(rowConstraints)
        val blockPadding = Modifier.fillMaxWidth().padding(horizontal = 12.dp, vertical = 2.dp)
        // Probes are measured at the same width, but are never placed or exposed to accessibility. INVARIANT(§6.12)
        val heights = blocks.mapIndexed { index, block ->
            subcompose(Probe(index)) {
                Box(Modifier.clearAndSetSemantics {}.then(blockPadding)) { block() }
            }.single().measure(rowConstraints).height
        }
        val footerHeight = subcompose("footer size") {
            Box(Modifier.clearAndSetSemantics {}) { EinkSheetFooter(blocks.size, blocks.size, {}) }
        }.single().measure(rowConstraints).height
        val heightFraction = when {
            colorPreview -> 0.55f
            constraints.maxHeight < 240.dp.roundToPx() -> 1f
            else -> 0.85f
        }
        val preferred = (constraints.maxHeight * heightFraction).roundToInt()
        val largest = heights.maxOrNull() ?: 0
        val minimum = heading.height + footerHeight + largest
        val height = maxOf(preferred, minimum).coerceIn(constraints.minHeight, constraints.maxHeight)
        val pinnedHeight = heights.take(pinnedCount).sum()
        val available = height - heading.height - footerHeight
        val pinned = if (available >= pinnedHeight + largest) pinnedCount else 0
        val bodyHeight = available - if (pinned > 0) pinnedHeight else 0
        val starts = mutableListOf(pinned)
        var used = 0
        for (index in pinned until heights.size) {
            if (index > starts.last() && used + heights[index] > bodyHeight) {
                starts.add(index)
                used = 0
            }
            used += heights[index]
        }
        val lastPage = starts.lastIndex
        val page = requestedPage.coerceAtMost(lastPage)
        val visible = (0 until pinned) + (starts[page] until (starts.getOrNull(page + 1) ?: blocks.size))
        val items = visible.map { index ->
            subcompose(index) {
                Box(blockPadding) { blocks[index]() }
            }.single().measure(rowConstraints)
        }
        val footer = subcompose("footer") {
            LaunchedEffect(lastPage) { requestedPage = requestedPage.coerceAtMost(lastPage) }
            if (lastPage > 0) {
                EinkSheetFooter(page + 1, starts.size) { requestedPage = it - 1 }
            }
        }.singleOrNull()?.measure(rowConstraints)
        layout(width, height) {
            heading.placeRelative(0, 0)
            var y = heading.height
            for (item in items) {
                item.placeRelative(0, y)
                y += item.height
            }
            footer?.placeRelative(0, height - footer.height)
        }
    }
}

private data class Probe(val index: Int)

@Composable
private fun EinkSheetFooter(page: Int, total: Int, onPage: (Int) -> Unit) {
    val tokens = LocalEinkPaletteTokens.current
    Column {
        HorizontalDivider(color = tokens.divider)
        Row(
            Modifier.fillMaxWidth().padding(horizontal = 12.dp, vertical = 2.dp),
            horizontalArrangement = Arrangement.spacedBy(4.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            EinkButton(ctr("上一页"), enabled = page > 1) { onPage(page - 1) }
            Text(
                ctrf("第 %1\$d / %2\$d 页", page, total), Modifier.weight(1f),
                style = MaterialTheme.typography.labelMedium, textAlign = TextAlign.Center,
                color = tokens.ink,
            )
            EinkButton(ctr("下一页"), enabled = page < total) { onPage(page + 1) }
        }
    }
}

@Composable
internal fun EinkButton(
    label: String,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
    selected: Boolean? = null,
    onClick: () -> Unit,
) {
    val tokens = LocalEinkPaletteTokens.current
    val shape = tokens.subtleShape
    val inverted = selected == true
    val bg = when {
        inverted -> tokens.accentBg
        enabled && !tokens.highContrastMono -> tokens.surfaceSubtle
        else -> tokens.surface
    }
    val fg = when {
        inverted -> tokens.accentInk
        !enabled -> tokens.inkMuted
        else -> tokens.ink
    }
    val borderColor = if (inverted || tokens.highContrastMono) tokens.borderStrong else tokens.borderSubtle
    val action = if (selected == null) Modifier.clickable(enabled = enabled, role = Role.Button, onClick = onClick)
    else Modifier.selectable(selected, enabled = enabled, role = Role.RadioButton, onClick = onClick)
    Box(
        modifier.heightIn(min = 32.dp)
            .background(bg, shape)
            .then(if (enabled) Modifier.border(1.dp, borderColor, shape) else Modifier)
            .then(action).padding(horizontal = 6.dp, vertical = 3.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            label, style = MaterialTheme.typography.labelMedium, textAlign = TextAlign.Center,
            color = fg,
        )
    }
}
