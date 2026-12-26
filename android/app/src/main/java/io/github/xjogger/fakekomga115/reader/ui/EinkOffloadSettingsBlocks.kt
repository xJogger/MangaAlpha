// INVARIANT(§6.12)
package io.github.xjogger.fakekomga115.reader.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.i18n.ctr
import io.github.xjogger.fakekomga115.i18n.ctrf
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadAntiMoire
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadAvailability
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadCapabilities
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadConfig
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadDither
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadPreset
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadResampler
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadSharpen
import io.github.xjogger.fakekomga115.reader.model.resolveEinkOffloadAvailability

/**
 * Pure monochrome (#000000 / #FFFFFF, zero alpha / zero ripple / zero animation) settings blocks
 * for `eink_offload_v1` real-time server compute offload, aligned across Android, KOReader, and
 * Server (`算力卸载档位` / `抗摩尔纹` / `服务端抖动` / `线条锐化` + collapsible advanced tuning).
 */
internal fun einkOffloadSettingBlocks(
    config: EinkOffloadConfig,
    capabilities: EinkOffloadCapabilities?,
    advancedExpanded: Boolean,
    onToggleAdvancedExpanded: () -> Unit,
    onConfigChange: (EinkOffloadConfig) -> Unit,
    hasSeriesOverride: Boolean = false,
    onClearSeriesOverride: (() -> Unit)? = null,
): List<@Composable () -> Unit> {
    val clean = config.sanitize()
    val availability = resolveEinkOffloadAvailability(capabilities)
    val canEnable = availability.canUse
    val active = canEnable && clean.enabled

    val items = ArrayList<@Composable () -> Unit>(16)

    // Block 1: Master switch + optional series override clear
    items.add {
        val colors = MaterialTheme.colorScheme
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            Text(
                text = ctr("服务端实时算力卸载"),
                style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.Bold),
                color = colors.onSurface,
                modifier = Modifier.weight(1f),
            )
            if (hasSeriesOverride && onClearSeriesOverride != null) {
                EinkButton(ctr("沿用全局"), onClick = onClearSeriesOverride)
            }
            EinkButton(
                label = when {
                    !canEnable -> ctr("不可用")
                    clean.enabled -> ctr("已开启")
                    else -> ctr("已关闭")
                },
                enabled = canEnable,
                selected = active,
                onClick = {
                    if (canEnable) {
                        onConfigChange(clean.copy(enabled = !clean.enabled))
                    }
                },
            )
        }
    }

    // Block 2: Plain-language availability / fallback note
    items.add {
        val colors = MaterialTheme.colorScheme
        Box(
            modifier = Modifier
                .fillMaxWidth()
                .background(colors.surface)
                .border(1.dp, colors.outline)
                .padding(horizontal = 8.dp, vertical = 6.dp),
        ) {
            Text(
                text = einkOffloadStatusDescription(availability, capabilities),
                style = MaterialTheme.typography.bodySmall,
                color = colors.onSurface,
            )
        }
    }

    if (!active) {
        return items
    }

    // Block 3: 3 one-click offload tiers (锐利黑白 | 平衡 | 极速)
    items.add {
        val colors = MaterialTheme.colorScheme
        Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
            Text(
                text = ctr("算力卸载档位"),
                style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.Bold),
                color = colors.onSurface,
            )
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(4.dp),
            ) {
                for (preset in EinkOffloadPreset.quickPresets) {
                    val supported = capabilities?.supportsPreset(preset) != false
                    EinkButton(
                        label = ctr(preset.label),
                        modifier = Modifier.weight(1f),
                        enabled = supported,
                        selected = clean.preset == preset && !clean.hasAdvancedOverrides(),
                        onClick = {
                            onConfigChange(clean.clearAdvancedOverrides().copy(preset = preset))
                        },
                    )
                }
            }
            Text(
                text = ctr(clean.preset.description),
                style = MaterialTheme.typography.bodySmall,
                color = colors.onSurface,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }

    // Block 4: Semantic anti-moire axis (智能自适应 | 纯净重采样 | 强力去网 | 关)
    items.add {
        val colors = MaterialTheme.colorScheme
        val effAntiMoire = clean.effectiveAntiMoire()
        Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
            Text(
                text = ctr("抗摩尔纹"),
                style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.Bold),
                color = colors.onSurface,
            )
            for (row in EinkOffloadAntiMoire.entries.chunked(2)) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    for (mode in row) {
                        EinkButton(
                            label = ctr(mode.label),
                            modifier = Modifier.weight(1f),
                            selected = effAntiMoire == mode,
                            onClick = { onConfigChange(clean.withAntiMoire(mode)) },
                        )
                    }
                }
            }
        }
    }

    // Block 5: Server 16-level dither (B&W) OR Kaleido anti-rainbow (color)
    if (clean.gray) {
        items.add {
            val colors = MaterialTheme.colorScheme
            val effDither = clean.effectiveDither()
            Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                Text(
                    text = ctr("服务端抖动"),
                    style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.Bold),
                    color = colors.onSurface,
                )
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    for (dither in EinkOffloadDither.entries) {
                        val supported = capabilities?.supportsDither(dither) != false
                        EinkButton(
                            label = ctr(dither.label),
                            modifier = Modifier.weight(1f),
                            enabled = supported,
                            selected = effDither == dither,
                            onClick = { onConfigChange(clean.copy(dither = dither.wireValue)) },
                        )
                    }
                }
            }
        }
    } else {
        items.add {
            val colors = MaterialTheme.colorScheme
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Column(modifier = Modifier.weight(1f)) {
                    Text(
                        text = ctr("彩墨去彩虹纹"),
                        style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.Bold),
                        color = colors.onSurface,
                    )
                    Text(
                        text = ctr("仅彩墨屏生效；彩墨模式下自动关闭灰度抖动。"),
                        style = MaterialTheme.typography.bodySmall,
                        color = colors.onSurface,
                    )
                }
                EinkButton(
                    label = if (clean.antiRainbow) ctr("已开启") else ctr("已关闭"),
                    selected = clean.antiRainbow,
                    onClick = { onConfigChange(clean.copy(antiRainbow = !clean.antiRainbow)) },
                )
            }
        }
    }

    // Block 6: Semantic line sharpen axis (标准 | 柔和 | 增强 | 关)
    items.add {
        val colors = MaterialTheme.colorScheme
        val effSharpen = clean.effectiveSharpen()
        Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
            Text(
                text = ctr("线条锐化"),
                style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.Bold),
                color = colors.onSurface,
            )
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(4.dp),
            ) {
                for (tier in EinkOffloadSharpen.entries) {
                    EinkButton(
                        label = ctr(tier.label),
                        modifier = Modifier.weight(1f),
                        selected = effSharpen == tier,
                        onClick = { onConfigChange(clean.withSharpen(tier)) },
                    )
                }
            }
        }
    }

    // Block 7: Screen color mode (B&W grayscale vs Kaleido color e-ink)
    items.add {
        val colors = MaterialTheme.colorScheme
        Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
            Text(
                text = ctr("墨水屏色彩模式"),
                style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.Bold),
                color = colors.onSurface,
            )
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(4.dp),
            ) {
                EinkButton(
                    label = ctr("黑白屏（8-bit 灰度）"),
                    modifier = Modifier.weight(1f),
                    selected = clean.gray,
                    onClick = { onConfigChange(clean.copy(gray = true, antiRainbow = false)) },
                )
                EinkButton(
                    label = ctr("彩墨屏（Kaleido）"),
                    modifier = Modifier.weight(1f),
                    selected = !clean.gray,
                    onClick = { onConfigChange(clean.copy(gray = false)) },
                )
            }
        }
    }

    // Block 8: Collapsible advanced tuning toggle header
    items.add {
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(4.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            EinkButton(
                label = if (advancedExpanded) ctr("▼ 高级参数微调（收起）") else ctr("▶ 高级参数微调（展开）"),
                modifier = Modifier.weight(1f),
                selected = advancedExpanded,
                onClick = onToggleAdvancedExpanded,
            )
            if (clean.hasAdvancedOverrides()) {
                EinkButton(
                    label = ctr("恢复预设"),
                    onClick = { onConfigChange(clean.clearAdvancedOverrides()) },
                )
            }
        }
    }

    if (!advancedExpanded) {
        return items
    }

    // Block 9: Raw Descreen (0..100) + adaptive toggle
    items.add {
        val effDescreen = clean.effectiveDescreen()
        EinkOffloadStepRow(
            label = ctr("去网点强度"),
            valueText = if (clean.descreen == null) ctrf("%d（默认）", effDescreen) else "$effDescreen",
            value = effDescreen,
            range = EinkOffloadConfig.MIN_DESCREEN..EinkOffloadConfig.MAX_DESCREEN,
            step = 10,
            onValueChange = { next -> onConfigChange(clean.copy(descreen = next)) },
        )
    }

    items.add {
        val effAdaptive = clean.effectiveDescreenAdaptive()
        val supported = capabilities?.supportsScaleAdaptivePipeline != false
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            Text(
                text = ctr("仅大图缩小时自适应生效"),
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurface,
                modifier = Modifier.weight(1f),
            )
            EinkButton(
                label = if (effAdaptive) ctr("已开启") else ctr("固定强度"),
                enabled = supported,
                selected = effAdaptive && supported,
                onClick = { onConfigChange(clean.copy(descreenAdaptive = !effAdaptive)) },
            )
        }
    }

    // Block 10: All 6 Resampling kernels
    items.add {
        val colors = MaterialTheme.colorScheme
        val effKernel = clean.effectiveResampler()
        Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
            Text(
                text = ctr("重采样核"),
                style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.Bold),
                color = colors.onSurface,
            )
            val rows = EinkOffloadResampler.entries.chunked(3)
            for (row in rows) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    for (kernel in row) {
                        val supported = capabilities?.supportsResampler(kernel) != false
                        EinkButton(
                            label = ctr(kernel.label),
                            modifier = Modifier.weight(1f),
                            enabled = supported,
                            selected = effKernel == kernel,
                            onClick = { onConfigChange(clean.copy(resample = kernel.wireValue)) },
                        )
                    }
                }
            }
        }
    }

    // Block 11: Raw USM sharpen (0..200%)
    items.add {
        val effUsm = clean.effectiveUsm()
        EinkOffloadStepRow(
            label = ctr("USM 锐化强度"),
            valueText = if (clean.usm == null) ctrf("%d%%（默认）", effUsm) else "$effUsm%",
            value = effUsm,
            range = EinkOffloadConfig.MIN_USM..EinkOffloadConfig.MAX_USM,
            step = 10,
            onValueChange = { next -> onConfigChange(clean.copy(usm = next)) },
        )
    }

    return items
}

/**
 * Self-contained, zero-scroll panel for `EinkSettingsScreen.kt` (fits 600x800 e-ink displays in
 * both collapsed 4-axis semantic mode and expanded advanced-tuning mode with zero vertical scrolling).
 */
@Composable
internal fun EinkOffloadSettingsPanel(
    config: EinkOffloadConfig,
    capabilities: EinkOffloadCapabilities?,
    onConfigChange: (EinkOffloadConfig) -> Unit,
    modifier: Modifier = Modifier,
) {
    val colors = MaterialTheme.colorScheme
    val clean = config.sanitize()
    val availability = resolveEinkOffloadAvailability(capabilities)
    val canEnable = availability.canUse
    val active = canEnable && clean.enabled
    var advancedExpanded by remember { mutableStateOf(false) }

    Column(
        modifier = modifier.fillMaxWidth(),
        verticalArrangement = Arrangement.spacedBy(5.dp),
    ) {
        // Server capability status box
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .background(colors.surface)
                .border(1.dp, colors.outline)
                .padding(horizontal = 10.dp, vertical = 5.dp),
            verticalArrangement = Arrangement.spacedBy(2.dp),
        ) {
            val statusHeading = when (availability) {
                EinkOffloadAvailability.AVAILABLE -> ctr("服务端能力：可用（eink_offload_v1）")
                EinkOffloadAvailability.DISABLED_BY_ADMIN -> ctr("服务端能力：已关闭（后台禁用）")
                EinkOffloadAvailability.SERVER_UNSUPPORTED -> ctr("服务端能力：不支持（旧版服务端）")
            }
            Text(
                text = statusHeading,
                style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                color = colors.onSurface,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            Text(
                text = einkOffloadStatusDescription(availability, capabilities),
                style = MaterialTheme.typography.bodySmall,
                color = colors.onSurface,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }

        // Master switch row
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .border(1.dp, colors.outline)
                .padding(horizontal = 10.dp, vertical = 5.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Column(modifier = Modifier.weight(1f)) {
                Text(
                    text = ctr("启用服务端实时算力卸载"),
                    style = MaterialTheme.typography.bodyMedium.copy(
                        fontWeight = if (canEnable) FontWeight.Bold else FontWeight.Normal,
                    ),
                    color = colors.onSurface,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = if (canEnable) {
                        ctr("默认关闭；开启后翻页由服务端实时处理，异常自动回落本机")
                    } else {
                        ctr("当前不可用，已自动回落本机渲染")
                    },
                    style = MaterialTheme.typography.bodySmall,
                    color = colors.onSurface,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            EinkButton(
                label = when {
                    !canEnable -> ctr("不可用")
                    clean.enabled -> ctr("已开启")
                    else -> ctr("已关闭")
                },
                enabled = canEnable,
                selected = active,
                onClick = {
                    if (canEnable) {
                        onConfigChange(clean.copy(enabled = !clean.enabled))
                    }
                },
            )
        }

        if (active) {
            // Axis 1: Offload preset tiers (锐利黑白 | 平衡 | 极速)
            Text(
                text = ctr("算力卸载档位"),
                style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                color = colors.onBackground,
            )
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                for (preset in EinkOffloadPreset.quickPresets) {
                    val supported = capabilities?.supportsPreset(preset) != false
                    EinkButton(
                        label = ctr(preset.label),
                        modifier = Modifier.weight(1f),
                        enabled = supported,
                        selected = clean.preset == preset && !clean.hasAdvancedOverrides(),
                        onClick = {
                            onConfigChange(clean.clearAdvancedOverrides().copy(preset = preset))
                        },
                    )
                }
            }

            if (!advancedExpanded) {
                // Axis 2: Semantic Anti-Moire
                val effAntiMoire = clean.effectiveAntiMoire()
                Text(
                    text = ctr("抗摩尔纹"),
                    style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                    color = colors.onBackground,
                )
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    for (mode in EinkOffloadAntiMoire.entries) {
                        EinkButton(
                            label = ctr(mode.label),
                            modifier = Modifier.weight(1f),
                            selected = effAntiMoire == mode,
                            onClick = { onConfigChange(clean.withAntiMoire(mode)) },
                        )
                    }
                }

                // Axis 3: Server Dither (B&W) or Anti-Rainbow (Color)
                if (clean.gray) {
                    val effDither = clean.effectiveDither()
                    Text(
                        text = ctr("服务端抖动"),
                        style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                        color = colors.onBackground,
                    )
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(4.dp),
                    ) {
                        for (dither in EinkOffloadDither.entries) {
                            val supported = capabilities?.supportsDither(dither) != false
                            EinkButton(
                                label = ctr(dither.label),
                                modifier = Modifier.weight(1f),
                                enabled = supported,
                                selected = effDither == dither,
                                onClick = { onConfigChange(clean.copy(dither = dither.wireValue)) },
                            )
                        }
                    }
                } else {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.SpaceBetween,
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Text(
                            text = ctr("彩墨去彩虹纹"),
                            style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                            color = colors.onBackground,
                        )
                        EinkButton(
                            label = if (clean.antiRainbow) ctr("已开启") else ctr("已关闭"),
                            selected = clean.antiRainbow,
                            onClick = { onConfigChange(clean.copy(antiRainbow = !clean.antiRainbow)) },
                        )
                    }
                }

                // Axis 4: Line Sharpen
                val effSharpen = clean.effectiveSharpen()
                Text(
                    text = ctr("线条锐化"),
                    style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                    color = colors.onBackground,
                )
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    for (tier in EinkOffloadSharpen.entries) {
                        EinkButton(
                            label = ctr(tier.label),
                            modifier = Modifier.weight(1f),
                            selected = effSharpen == tier,
                            onClick = { onConfigChange(clean.withSharpen(tier)) },
                        )
                    }
                }
            }

            // Screen color type row
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(6.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    text = ctr("屏幕类型"),
                    style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                    color = colors.onBackground,
                )
                EinkButton(
                    label = ctr("黑白屏"),
                    modifier = Modifier.weight(1f),
                    selected = clean.gray,
                    onClick = { onConfigChange(clean.copy(gray = true, antiRainbow = false)) },
                )
                EinkButton(
                    label = ctr("彩墨屏"),
                    modifier = Modifier.weight(1f),
                    selected = !clean.gray,
                    onClick = { onConfigChange(clean.copy(gray = false)) },
                )
            }

            // Collapsible advanced tuning toggle
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(6.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                EinkButton(
                    label = if (advancedExpanded) ctr("▼ 高级参数微调（收起）") else ctr("▶ 高级参数微调（展开）"),
                    modifier = Modifier.weight(1f),
                    selected = advancedExpanded,
                    onClick = { advancedExpanded = !advancedExpanded },
                )
                if (clean.hasAdvancedOverrides()) {
                    EinkButton(
                        label = ctr("恢复预设"),
                        onClick = { onConfigChange(clean.clearAdvancedOverrides()) },
                    )
                }
            }

            if (advancedExpanded) {
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .border(1.dp, colors.outline)
                        .padding(horizontal = 8.dp, vertical = 5.dp),
                    verticalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    val effDescreen = clean.effectiveDescreen()
                    EinkOffloadStepRow(
                        label = ctr("去网点强度"),
                        valueText = "$effDescreen",
                        value = effDescreen,
                        range = EinkOffloadConfig.MIN_DESCREEN..EinkOffloadConfig.MAX_DESCREEN,
                        step = 10,
                        onValueChange = { next -> onConfigChange(clean.copy(descreen = next)) },
                    )

                    val effAdaptive = clean.effectiveDescreenAdaptive()
                    val adaptiveSupported = capabilities?.supportsScaleAdaptivePipeline != false
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.SpaceBetween,
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Text(
                            text = ctr("仅大图缩小时自适应"),
                            style = MaterialTheme.typography.labelMedium.copy(fontWeight = FontWeight.Bold),
                            color = colors.onSurface,
                        )
                        EinkButton(
                            label = if (effAdaptive) ctr("已开启") else ctr("固定"),
                            enabled = adaptiveSupported,
                            selected = effAdaptive && adaptiveSupported,
                            onClick = { onConfigChange(clean.copy(descreenAdaptive = !effAdaptive)) },
                        )
                    }

                    val effUsm = clean.effectiveUsm()
                    EinkOffloadStepRow(
                        label = ctr("USM 锐化"),
                        valueText = "$effUsm%",
                        value = effUsm,
                        range = EinkOffloadConfig.MIN_USM..EinkOffloadConfig.MAX_USM,
                        step = 10,
                        onValueChange = { next -> onConfigChange(clean.copy(usm = next)) },
                    )

                    HorizontalDivider(color = colors.outline)

                    val effKernel = clean.effectiveResampler()
                    for (row in EinkOffloadResampler.entries.chunked(3)) {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            horizontalArrangement = Arrangement.spacedBy(4.dp),
                        ) {
                            for (kernel in row) {
                                val supported = capabilities?.supportsResampler(kernel) != false
                                val shortLabel = when (kernel) {
                                    EinkOffloadResampler.CATMULLROM -> "Catmull"
                                    EinkOffloadResampler.MITCHELL -> "Mitchell"
                                    EinkOffloadResampler.LANCZOS3 -> "Lanczos3"
                                    EinkOffloadResampler.SPLINE36 -> "Spline36"
                                    EinkOffloadResampler.BILINEAR -> "Bilinear"
                                    EinkOffloadResampler.AREA -> ctr("区域")
                                }
                                EinkButton(
                                    label = shortLabel,
                                    modifier = Modifier.weight(1f),
                                    enabled = supported,
                                    selected = effKernel == kernel,
                                    onClick = { onConfigChange(clean.copy(resample = kernel.wireValue)) },
                                )
                            }
                        }
                    }

                    if (clean.gray) {
                        val effDither = clean.effectiveDither()
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            horizontalArrangement = Arrangement.spacedBy(4.dp),
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            Text(
                                text = ctr("抖动"),
                                style = MaterialTheme.typography.labelMedium.copy(fontWeight = FontWeight.Bold),
                                color = colors.onSurface,
                            )
                            for (dither in EinkOffloadDither.entries) {
                                val supported = capabilities?.supportsDither(dither) != false
                                EinkButton(
                                    label = ctr(dither.label),
                                    modifier = Modifier.weight(1f),
                                    enabled = supported,
                                    selected = effDither == dither,
                                    onClick = { onConfigChange(clean.copy(dither = dither.wireValue)) },
                                )
                            }
                        }
                    } else {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            horizontalArrangement = Arrangement.SpaceBetween,
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            Text(
                                text = ctr("彩墨去彩虹纹"),
                                style = MaterialTheme.typography.labelMedium.copy(fontWeight = FontWeight.Bold),
                                color = colors.onSurface,
                            )
                            EinkButton(
                                label = if (clean.antiRainbow) ctr("已开启") else ctr("已关闭"),
                                selected = clean.antiRainbow,
                                onClick = { onConfigChange(clean.copy(antiRainbow = !clean.antiRainbow)) },
                            )
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun einkOffloadStatusDescription(
    availability: EinkOffloadAvailability,
    capabilities: EinkOffloadCapabilities?,
): String = when (availability) {
    EinkOffloadAvailability.AVAILABLE -> {
        val ver = capabilities?.version?.takeIf { it >= 1 } ?: 1
        val edge = capabilities?.maxEdge ?: EinkOffloadCapabilities.DEFAULT_MAX_EDGE
        if (capabilities != null && !capabilities.supportsScaleAdaptivePipeline) {
            ctrf("服务端已开启算力卸载（v%1\$d，旧版管线兼容模式，最大边长 %2\$dpx），已自动绕过旧版过度去网模糊。", ver, edge)
        } else {
            ctrf("服务端已开启实时算力卸载（v%1\$d，自适应抗摩尔纹，最大边长 %2\$dpx），由服务器完成切白边、抗撞网、色阶与抖动。", ver, edge)
        }
    }
    EinkOffloadAvailability.SERVER_UNSUPPORTED ->
        ctr("当前服务器版本不支持实时算力卸载（需 MangaAlpha v4.9.0+），已自动回落本机渲染，不会发送卸载请求。")
    EinkOffloadAvailability.DISABLED_BY_ADMIN ->
        ctr("服务端管理员已在后台关闭实时算力卸载总开关，已自动回落本机渲染，不会发送卸载请求。")
}

@Composable
private fun EinkOffloadStepRow(
    label: String,
    valueText: String,
    value: Int,
    range: IntRange,
    step: Int,
    onValueChange: (Int) -> Unit,
) {
    val colors = MaterialTheme.colorScheme
    val dec = (value - step).coerceIn(range)
    val inc = (value + step).coerceIn(range)
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .heightIn(min = 32.dp),
        horizontalArrangement = Arrangement.spacedBy(4.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Text(
            text = label,
            style = MaterialTheme.typography.labelMedium.copy(fontWeight = FontWeight.Bold),
            color = colors.onSurface,
            modifier = Modifier.weight(1f),
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
        EinkButton(
            label = "-$step",
            enabled = dec != value,
            onClick = { onValueChange(dec) },
        )
        Text(
            text = valueText,
            style = MaterialTheme.typography.labelMedium.copy(fontWeight = FontWeight.Bold),
            color = colors.onSurface,
            textAlign = TextAlign.Center,
            modifier = Modifier.padding(horizontal = 4.dp),
        )
        EinkButton(
            label = "+$step",
            enabled = inc != value,
            onClick = { onValueChange(inc) },
        )
    }
}
