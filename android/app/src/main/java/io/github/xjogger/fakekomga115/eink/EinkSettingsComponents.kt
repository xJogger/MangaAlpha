// INVARIANT(§6.12)

package io.github.xjogger.fakekomga115.eink

import android.app.Activity
import android.content.Context
import android.content.ContextWrapper
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.layout.SubcomposeLayout
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Constraints
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.i18n.ctr
import io.github.xjogger.fakekomga115.i18n.ctrf
import java.util.Locale

private data class SettingsBlockProbeKey(val index: Int)
private data class SettingsBlockVisibleKey(val index: Int)

/**
 * Height-driven automatic sub-pagination container isomorphic to `EinkModalSheet`:
 * keeps zero vertical scrollbars and prevents bottom clipping at 1.30x font scale,
 * 6-inch 300 PPI viewports, or landscape orientation.
 */
@Composable
internal fun EinkPagedBlockColumn(
    blocks: List<@Composable () -> Unit>,
    pageIndicatorPrefix: String,
    spacing: Dp,
    modifier: Modifier = Modifier,
    pageKey: Any = pageIndicatorPrefix,
) {
    var requestedSubPage by remember(pageKey) { mutableIntStateOf(0) }
    SubcomposeLayout(modifier = modifier) { constraints ->
        val width = constraints.maxWidth.coerceAtLeast(0)
        val maxHeight = constraints.maxHeight.coerceAtLeast(0)
        val spacingPx = spacing.roundToPx()
        val rowConstraints = Constraints.fixedWidth(width)

        // Height probes are measured at the same width, never placed, and stripped from semantics.
        val heights = blocks.mapIndexed { index, block ->
            subcompose(SettingsBlockProbeKey(index)) {
                Box(Modifier.fillMaxWidth().clearAndSetSemantics {}) { block() }
            }.single().measure(rowConstraints).height
        }
        val totalWithoutPager = heights.sum() + (heights.size - 1).coerceAtLeast(0) * spacingPx
        val needsSubPaging = heights.size > 1 && totalWithoutPager > maxHeight

        val subPagerHeight = if (needsSubPaging) {
            subcompose("sub_pager_probe") {
                Box(Modifier.fillMaxWidth().clearAndSetSemantics {}) {
                    EinkSubPagerBar(
                        prefix = pageIndicatorPrefix,
                        page = 1,
                        total = 2,
                        onPrevious = {},
                        onNext = {},
                    )
                }
            }.single().measure(rowConstraints).height
        } else {
            0
        }

        val starts = mutableListOf(0)
        if (needsSubPaging) {
            val bodyHeight = (maxHeight - subPagerHeight - spacingPx).coerceAtLeast(1)
            var used = 0
            for (index in heights.indices) {
                val gap = if (index > starts.last()) spacingPx else 0
                if (index > starts.last() && used + gap + heights[index] > bodyHeight) {
                    starts.add(index)
                    used = 0
                }
                used += (if (index > starts.last()) spacingPx else 0) + heights[index]
            }
        }

        val lastSubPage = starts.lastIndex
        val safePage = requestedSubPage.coerceIn(0, lastSubPage)
        val sliceStart = starts[safePage]
        val sliceEnd = starts.getOrNull(safePage + 1) ?: blocks.size

        val visiblePlaceables = (sliceStart until sliceEnd).map { index ->
            subcompose(SettingsBlockVisibleKey(index)) {
                Box(Modifier.fillMaxWidth()) { blocks[index]() }
            }.single().measure(rowConstraints)
        }

        val subPagerPlaceable = subcompose("sub_pager") {
            LaunchedEffect(lastSubPage) {
                if (requestedSubPage > lastSubPage) requestedSubPage = lastSubPage
            }
            if (lastSubPage > 0) {
                EinkSubPagerBar(
                    prefix = pageIndicatorPrefix,
                    page = safePage + 1,
                    total = starts.size,
                    onPrevious = { if (requestedSubPage > 0) requestedSubPage-- },
                    onNext = { if (requestedSubPage < lastSubPage) requestedSubPage++ },
                )
            }
        }.singleOrNull()?.measure(rowConstraints)

        layout(width, maxHeight) {
            var y = 0
            for (placeable in visiblePlaceables) {
                placeable.placeRelative(0, y)
                y += placeable.height + spacingPx
            }
            if (subPagerPlaceable != null) {
                subPagerPlaceable.placeRelative(0, (maxHeight - subPagerPlaceable.height).coerceAtLeast(0))
            }
        }
    }
}

@Composable
internal fun EinkSubPagerBar(
    prefix: String,
    page: Int,
    total: Int,
    onPrevious: () -> Unit,
    onNext: () -> Unit,
) {
    val colors = MaterialTheme.colorScheme
    Column(modifier = Modifier.fillMaxWidth()) {
        EinkDivider()
        Spacer(modifier = Modifier.height(4.dp))
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            EinkCompactPagerButton(
                label = ctr("上子页"),
                enabled = page > 1,
                onClick = onPrevious,
            )
            Text(
                text = "$prefix $page/$total",
                style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                color = colors.onBackground,
            )
            EinkCompactPagerButton(
                label = ctr("下子页"),
                enabled = page < total,
                onClick = onNext,
            )
        }
    }
}

@Composable
internal fun EinkCompactPagerButton(
    label: String,
    enabled: Boolean,
    onClick: () -> Unit,
) {
    val tokens = LocalEinkPaletteTokens.current
    val shape = tokens.subtleShape
    val bg = if (enabled && !tokens.highContrastMono) tokens.surfaceSubtle else tokens.surface
    val borderColor = when {
        tokens.highContrastMono -> tokens.borderStrong
        enabled -> tokens.borderSubtle
        else -> tokens.divider
    }
    Box(
        modifier = Modifier
            .heightIn(min = 36.dp)
            .background(bg, shape)
            .border(if (enabled && tokens.highContrastMono) 2.dp else 1.dp, borderColor, shape)
            .clickable(enabled = enabled, role = Role.Button, onClick = onClick)
            .padding(horizontal = 12.dp, vertical = 6.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = label,
            style = MaterialTheme.typography.labelMedium.copy(
                fontWeight = if (enabled) FontWeight.Bold else FontWeight.Normal,
            ),
            color = if (enabled) tokens.ink else tokens.inkMuted,
            textAlign = TextAlign.Center,
        )
    }
}

@Composable
internal fun EinkInfoBox(
    content: @Composable () -> Unit,
) {
    val tokens = LocalEinkPaletteTokens.current
    val shape = tokens.subtleShape
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .background(tokens.surface, shape)
            .border(1.dp, tokens.borderSubtle, shape)
            .padding(10.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        content()
    }
}

@Composable
internal fun EinkSettingSectionLabel(text: String) {
    Text(
        text = text,
        style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
        color = MaterialTheme.colorScheme.onBackground,
    )
}

@Composable
internal fun EinkKeyValueRow(
    label: String,
    value: String,
) {
    val colors = MaterialTheme.colorScheme
    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.Top,
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Text(
            text = ctrf("%s：", label),
            style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
            color = colors.onSurface,
        )
        Text(
            text = value,
            style = MaterialTheme.typography.bodyMedium,
            color = colors.onSurface,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.weight(1f),
        )
    }
}

@Composable
internal fun EinkToggleRow(
    label: String,
    checked: Boolean,
    enabled: Boolean = true,
    subtitle: String? = null,
    onToggle: () -> Unit,
) {
    val tokens = LocalEinkPaletteTokens.current
    val shape = tokens.subtleShape
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .background(tokens.surface, shape)
            .border(1.dp, tokens.borderSubtle, shape)
            .padding(horizontal = 10.dp, vertical = 5.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.SpaceBetween,
    ) {
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(2.dp),
        ) {
            Text(
                text = label,
                style = MaterialTheme.typography.bodyMedium.copy(
                    fontWeight = if (enabled) FontWeight.Bold else FontWeight.Normal,
                ),
                color = if (enabled) tokens.ink else tokens.inkMuted,
            )
            if (!subtitle.isNullOrBlank()) {
                Text(
                    text = subtitle,
                    style = MaterialTheme.typography.bodySmall,
                    color = tokens.inkMuted,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        Box(modifier = Modifier.padding(start = 8.dp)) {
            EinkMonoChip(
                label = if (checked) ctr("已开启") else ctr("已关闭"),
                selected = checked && enabled,
                enabled = enabled,
                onClick = onToggle,
            )
        }
    }
}

internal tailrec fun Context.findActivity(): Activity? = when (this) {
    is Activity -> this
    is ContextWrapper -> baseContext.findActivity()
    else -> null
}

internal fun formatColonFingerprint(sha256Hex: String): String {
    val clean = sha256Hex.trim().uppercase(Locale.ROOT)
    if (clean.length < 2) return clean
    val sb = StringBuilder(clean.length + clean.length / 2)
    var i = 0
    while (i < clean.length) {
        if (i > 0) sb.append(':')
        val end = minOf(i + 2, clean.length)
        sb.append(clean, i, end)
        i += 2
    }
    return sb.toString()
}

internal fun abbreviateFingerprint(sha256Hex: String): String {
    val full = formatColonFingerprint(sha256Hex)
    if (full.length <= 29) return full
    return full.substring(0, 14) + "…" + full.substring(full.length - 11)
}

internal fun formatByteSize(bytes: Long): String {
    val safe = bytes.coerceAtLeast(0L)
    val gib = 1024.0 * 1024.0 * 1024.0
    val mib = 1024.0 * 1024.0
    val kib = 1024.0
    return when {
        safe >= gib -> String.format(Locale.US, "%.2f GiB", safe / gib)
        safe >= mib -> String.format(Locale.US, "%.1f MiB", safe / mib)
        safe >= kib -> String.format(Locale.US, "%.1f KiB", safe / kib)
        else -> "$safe B"
    }
}
