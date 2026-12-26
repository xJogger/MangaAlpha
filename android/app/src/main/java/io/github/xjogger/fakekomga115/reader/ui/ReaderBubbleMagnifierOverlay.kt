/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */
package io.github.xjogger.fakekomga115.reader.ui

import android.graphics.RectF
import androidx.activity.compose.BackHandler
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.ColorFilter
import androidx.compose.ui.graphics.FilterQuality
import androidx.compose.ui.graphics.PathEffect
import androidx.compose.ui.graphics.RectangleShape
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.graphics.vector.PathParser
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import io.github.xjogger.fakekomga115.i18n.ctr
import io.github.xjogger.fakekomga115.reader.bubble.BubblePopupState
import io.github.xjogger.fakekomga115.reader.model.BubbleTriggerMode
import java.util.Locale

private object BubbleMagnifierIcons {
    val ChevronLeft = icon("ChevronLeft", "M15.41,7.41 14,6l-6,6 6,6 1.41,-1.41L10.83,12z")
    val ChevronRight = icon("ChevronRight", "M10,6 8.59,7.41 13.17,12l-4.58,4.59L10,18l6,-6z")
    val Close = icon(
        "Close",
        "M19,6.41 17.59,5 12,10.59 6.41,5 5,6.41 10.59,12 5,17.59 6.41,19 12,13.41 17.59,19 19,17.59 13.41,12z",
    )
    val MoreHoriz = icon(
        "MoreHoriz",
        "M6,10a2,2 0,1 0,0 4 2,2 0,0 0,0 -4z M12,10a2,2 0,1 0,0 4 2,2 0,0 0,0 -4z M18,10a2,2 0,1 0,0 4 2,2 0,0 0,0 -4z",
    )

    private fun icon(name: String, path: String): ImageVector =
        ImageVector.Builder(name, 24.dp, 24.dp, 24f, 24f)
            .addPath(pathData = PathParser().parsePathString(path).toNodes(), fill = SolidColor(Color.Black))
            .build()
}

/**
 * Floating speech-bubble magnifier overlay for the Android native comic reader.
 *
 * - Renders the source bubble highlight frame and the positioned floating magnifier card.
 * - E-ink mode (`einkMode == true`) disables shadows, animations, and translucent scrims,
 *   using a pure high-contrast monochrome highlight plus a `2dp` black outer frame with a
 *   `2dp` white inner liner border.
 * - Exposes [imageModifier] (for API 33+ AGSL `RenderEffect`) and [rgbaOverlay] scoped strictly
 *   to the magnified image container so page color tinting never contaminates footer controls.
 * - Registers [BackHandler] while open so Back dismisses the popup first.
 */
@Composable
internal fun ReaderBubbleMagnifierOverlay(
    state: BubblePopupState?,
    onDismiss: () -> Unit,
    onStepPrevious: () -> Unit,
    onStepNext: () -> Unit,
    onToggleZoom: () -> Unit,
    onBackdropTap: (Offset) -> Unit,
    modifier: Modifier = Modifier,
    einkMode: Boolean = LocalReaderEinkMode.current,
    imageModifier: Modifier = Modifier,
    imageColorFilter: ColorFilter? = null,
    rgbaOverlay: (@Composable () -> Unit)? = null,
    onOpenPageMenu: (() -> Unit)? = null,
) {
    BackHandler(enabled = state != null, onBack = onDismiss)
    if (state == null) return

    val colors = MaterialTheme.colorScheme
    val scale = state.scaleResult
    val placement = state.placementResult
    val sourceDp = state.sourceRectDp

    Box(
        modifier = modifier
            .fillMaxSize()
            .testTag("bubble_magnifier_backdrop")
            .background(if (einkMode) Color.Transparent else Color.Black.copy(alpha = 0.32f))
            .pointerInput(state.sessionId) {
                detectTapGestures(onTap = onBackdropTap)
            },
    ) {
        // Source bubble highlight box in viewport coordinates.
        if (sourceDp.width() > 0f && sourceDp.height() > 0f) {
            Canvas(
                modifier = Modifier
                    .fillMaxSize()
                    .testTag("bubble_magnifier_source_highlight"),
            ) {
                val topLeft = Offset(sourceDp.left.dp.toPx(), sourceDp.top.dp.toPx())
                val boxSize = Size(sourceDp.width().dp.toPx(), sourceDp.height().dp.toPx())
                if (einkMode) {
                    // Monochrome double solid stroke with zero translucency.
                    drawRect(
                        color = Color.White,
                        topLeft = topLeft,
                        size = boxSize,
                        style = Stroke(width = 4.dp.toPx()),
                    )
                    drawRect(
                        color = Color.Black,
                        topLeft = topLeft,
                        size = boxSize,
                        style = Stroke(width = 2.dp.toPx()),
                    )
                } else {
                    val corner = CornerRadius(10.dp.toPx(), 10.dp.toPx())
                    drawRoundRect(
                        color = Color.Black.copy(alpha = 0.35f),
                        topLeft = topLeft,
                        size = boxSize,
                        cornerRadius = corner,
                        style = Stroke(width = 3.5.dp.toPx()),
                    )
                    drawRoundRect(
                        color = colors.primary,
                        topLeft = topLeft,
                        size = boxSize,
                        cornerRadius = corner,
                        style = Stroke(width = 2.dp.toPx()),
                    )
                }
            }
        }

        val cardShape = if (einkMode) RectangleShape else RoundedCornerShape(16.dp)
        val cardBorder = if (einkMode) {
            BorderStroke(2.dp, colors.outline)
        } else {
            BorderStroke(1.dp, colors.outlineVariant)
        }
        val cardContainerColor = if (einkMode) colors.surface else colors.surfaceContainerHigh
        val cardContentColor = colors.onSurface

        Surface(
            modifier = Modifier
                .offset(x = placement.xDp.dp, y = placement.yDp.dp)
                .size(width = scale.cardWidthDp.dp, height = scale.cardHeightDp.dp)
                .testTag("bubble_magnifier_card")
                .pointerInput(Unit) {
                    // Consume taps inside the card so they never leak to the backdrop.
                    detectTapGestures { }
                },
            shape = cardShape,
            color = cardContainerColor,
            contentColor = cardContentColor,
            shadowElevation = if (einkMode) 0.dp else 8.dp,
            tonalElevation = 0.dp,
            border = cardBorder,
        ) {
            val innerLinerModifier = if (einkMode) {
                // 2dp contrasting inner liner directly inside the 2dp outer frame.
                Modifier
                    .fillMaxSize()
                    .padding(2.dp)
                    .border(2.dp, colors.surface, RectangleShape)
            } else {
                Modifier.fillMaxSize()
            }

            Box(modifier = innerLinerModifier) {
                Column(
                    modifier = Modifier.fillMaxSize(),
                    verticalArrangement = Arrangement.Top,
                ) {
                    // Exact vertical budget: 12dp top + contentHeightDp + 8dp gap + 44dp footer + 4dp bottom
                    // == contentHeightDp + 24dp + 44dp == scale.cardHeightDp (matches §6.9).
                    Spacer(Modifier.height(if (einkMode) 10.dp else 12.dp))

                    val imageShape = if (einkMode) RectangleShape else RoundedCornerShape(10.dp)
                    Box(
                        modifier = Modifier
                            .size(width = scale.contentWidthDp.dp, height = scale.contentHeightDp.dp)
                            .align(Alignment.CenterHorizontally)
                            .testTag("bubble_magnifier_image_box")
                            .clip(imageShape)
                            .background(if (einkMode) colors.surface else colors.surfaceContainerLowest),
                        contentAlignment = Alignment.Center,
                    ) {
                        val cropBitmap = state.cropBitmap
                        if (cropBitmap != null && !cropBitmap.isRecycled) {
                            val imageBitmap = remember(cropBitmap) { cropBitmap.asImageBitmap() }
                            Image(
                                bitmap = imageBitmap,
                                contentDescription = ctr("放大的漫画气泡"),
                                contentScale = ContentScale.Fit,
                                filterQuality = FilterQuality.High,
                                colorFilter = imageColorFilter,
                                modifier = Modifier
                                    .fillMaxSize()
                                    .then(imageModifier),
                            )
                        } else if (!einkMode) {
                            CircularProgressIndicator(
                                modifier = Modifier.size(20.dp),
                                strokeWidth = 2.dp,
                            )
                        }
                        // RGBA overlay is scoped strictly inside the image crop container.
                        rgbaOverlay?.invoke()
                    }

                    Spacer(Modifier.height(if (einkMode) 6.dp else 8.dp))

                    BubbleMagnifierFooter(
                        state = state,
                        einkMode = einkMode,
                        onStepPrevious = onStepPrevious,
                        onStepNext = onStepNext,
                        onToggleZoom = onToggleZoom,
                        onDismiss = onDismiss,
                        onOpenPageMenu = onOpenPageMenu,
                    )
                }
            }
        }
    }
}

@Composable
private fun BubbleMagnifierFooter(
    state: BubblePopupState,
    einkMode: Boolean,
    onStepPrevious: () -> Unit,
    onStepNext: () -> Unit,
    onToggleZoom: () -> Unit,
    onDismiss: () -> Unit,
    onOpenPageMenu: (() -> Unit)?,
) {
    val colors = MaterialTheme.colorScheme
    val dividerColor = if (einkMode) colors.outline else colors.outlineVariant
    val showPageMenu = state.triggerMode == BubbleTriggerMode.LONG_PRESS_BUBBLE && onOpenPageMenu != null
    val zoomLabel = remember(state.activeZoom) { formatBubbleZoomLabel(state.activeZoom) }

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .height(44.dp),
    ) {
        HorizontalDivider(thickness = 1.dp, color = dividerColor)
        Row(
            modifier = Modifier
                .fillMaxSize()
                .padding(horizontal = 4.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            if (state.localOnly) {
                Text(
                    text = ctr("局部"),
                    fontSize = 11.sp,
                    maxLines = 1,
                    softWrap = false,
                    overflow = TextOverflow.Clip,
                    color = if (einkMode) colors.onSurface else colors.onSurfaceVariant,
                    modifier = Modifier
                        .padding(start = 6.dp)
                        .testTag("bubble_magnifier_counter"),
                )
            } else {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(1.dp),
                ) {
                    CompactMagnifierIconButton(
                        icon = BubbleMagnifierIcons.ChevronLeft,
                        contentDescription = ctr("上一个气泡"),
                        enabled = state.canStepPrevious,
                        einkMode = einkMode,
                        onClick = onStepPrevious,
                        testTag = "bubble_magnifier_prev",
                    )
                    Text(
                        text = "${state.currentIndex + 1}/${state.bubbles.size}",
                        fontSize = 11.sp,
                        fontWeight = FontWeight.Medium,
                        maxLines = 1,
                        softWrap = false,
                        overflow = TextOverflow.Clip,
                        color = colors.onSurface,
                        modifier = Modifier.testTag("bubble_magnifier_counter"),
                    )
                    CompactMagnifierIconButton(
                        icon = BubbleMagnifierIcons.ChevronRight,
                        contentDescription = ctr("下一个气泡"),
                        enabled = state.canStepNext,
                        einkMode = einkMode,
                        onClick = onStepNext,
                        testTag = "bubble_magnifier_next",
                    )
                }
            }

            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(2.dp),
            ) {
                BubbleZoomChip(
                    label = zoomLabel,
                    einkMode = einkMode,
                    onClick = onToggleZoom,
                )
                if (showPageMenu) {
                    CompactMagnifierIconButton(
                        icon = BubbleMagnifierIcons.MoreHoriz,
                        contentDescription = ctr("页面菜单"),
                        enabled = true,
                        einkMode = einkMode,
                        onClick = onOpenPageMenu!!,
                        testTag = "bubble_magnifier_page_menu",
                    )
                }
                CompactMagnifierIconButton(
                    icon = BubbleMagnifierIcons.Close,
                    contentDescription = ctr("关闭气泡放大"),
                    enabled = true,
                    einkMode = einkMode,
                    onClick = onDismiss,
                    testTag = "bubble_magnifier_close",
                )
            }
        }
    }
}

@Composable
private fun CompactMagnifierIconButton(
    icon: ImageVector,
    contentDescription: String,
    enabled: Boolean,
    einkMode: Boolean,
    onClick: () -> Unit,
    testTag: String,
) {
    val colors = MaterialTheme.colorScheme
    val tint = when {
        einkMode -> colors.onSurface
        enabled -> colors.onSurface
        else -> colors.onSurface.copy(alpha = 0.38f)
    }
    Box(
        modifier = Modifier
            .size(width = 26.dp, height = 34.dp)
            .testTag(testTag)
            .semantics { this.contentDescription = contentDescription }
            .clickable(
                enabled = enabled,
                role = Role.Button,
                onClick = onClick,
            ),
        contentAlignment = Alignment.Center,
    ) {
        if (!einkMode || enabled) {
            Icon(
                imageVector = icon,
                contentDescription = null,
                tint = tint,
                modifier = Modifier.size(18.dp),
            )
        }
    }
}

@Composable
private fun BubbleZoomChip(
    label: String,
    einkMode: Boolean,
    onClick: () -> Unit,
) {
    val colors = MaterialTheme.colorScheme
    val shape = if (einkMode) RectangleShape else RoundedCornerShape(8.dp)
    val bgColor = if (einkMode) colors.surface else colors.secondaryContainer
    val fgColor = if (einkMode) colors.onSurface else colors.onSecondaryContainer
    val borderMod = if (einkMode) Modifier.border(1.dp, colors.outline, shape) else Modifier

    Box(
        modifier = Modifier
            .height(26.dp)
            .widthIn(min = 34.dp)
            .testTag("bubble_magnifier_zoom_toggle")
            .clip(shape)
            .background(bgColor)
            .then(borderMod)
            .clickable(
                role = Role.Button,
                onClickLabel = ctr("切换放大倍率"),
                onClick = onClick,
            )
            .padding(horizontal = 6.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = label,
            fontSize = 11.sp,
            fontWeight = FontWeight.SemiBold,
            color = fgColor,
            maxLines = 1,
            softWrap = false,
            overflow = TextOverflow.Clip,
        )
    }
}

/**
 * Optional lightweight outline overlay rendered over the current page when
 * `ReaderBubbleConfig.showOutlines` is enabled. Non-interactive (leaves touch dispatch untouched).
 */
@Composable
internal fun ReaderBubbleOutlinesOverlay(
    outlinesDp: List<RectF>,
    modifier: Modifier = Modifier,
    einkMode: Boolean = LocalReaderEinkMode.current,
) {
    if (outlinesDp.isEmpty()) return
    val colors = MaterialTheme.colorScheme
    val primary = colors.primary
    val einkOutline = colors.outline
    Canvas(modifier = modifier.fillMaxSize()) {
        val dash = PathEffect.dashPathEffect(floatArrayOf(6.dp.toPx(), 4.dp.toPx()), 0f)
        val strokeWidth = if (einkMode) 1.5.dp.toPx() else 1.dp.toPx()
        val strokeColor = if (einkMode) einkOutline else primary.copy(alpha = 0.55f)
        for (rect in outlinesDp) {
            if (rect.width() <= 0f || rect.height() <= 0f) continue
            val topLeft = Offset(rect.left.dp.toPx(), rect.top.dp.toPx())
            val size = Size(rect.width().dp.toPx(), rect.height().dp.toPx())
            if (einkMode) {
                drawRect(
                    color = strokeColor,
                    topLeft = topLeft,
                    size = size,
                    style = Stroke(width = strokeWidth, pathEffect = dash),
                )
            } else {
                drawRoundRect(
                    color = strokeColor,
                    topLeft = topLeft,
                    size = size,
                    cornerRadius = CornerRadius(8.dp.toPx(), 8.dp.toPx()),
                    style = Stroke(width = strokeWidth, pathEffect = dash),
                )
            }
        }
    }
}

internal fun formatBubbleZoomLabel(activeZoom: Float): String {
    if (!activeZoom.isFinite() || activeZoom <= 0f) return "Auto"
    val rounded = kotlin.math.round(activeZoom * 10f) / 10f
    return if (rounded == rounded.toInt().toFloat()) {
        "${rounded.toInt()}x"
    } else {
        String.format(Locale.US, "%.1fx", rounded)
    }
}
