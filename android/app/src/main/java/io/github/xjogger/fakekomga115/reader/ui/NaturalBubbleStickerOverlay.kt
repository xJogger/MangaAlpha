/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */
package io.github.xjogger.fakekomga115.reader.ui

import androidx.activity.compose.BackHandler
import androidx.compose.animation.core.Animatable
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.animation.core.spring
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.BlendMode
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.ColorFilter
import androidx.compose.ui.graphics.CompositingStrategy
import androidx.compose.ui.graphics.FilterQuality
import androidx.compose.ui.graphics.RectangleShape
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.unit.IntOffset
import androidx.compose.ui.unit.IntSize
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.i18n.ctr
import io.github.xjogger.fakekomga115.reader.bubble.BubbleGeometry
import io.github.xjogger.fakekomga115.reader.bubble.BubblePopupState
import kotlin.math.roundToInt

/**
 * In-place die-cut speech-bubble sticker overlay for the Android native comic reader.
 *
 * Architectural guarantees:
 * 1. **API 33+ Anti-Halo Dual-Layer Rendering**: inside the exact same transform `Box`,
 *    the bottom contour drop-shadow layer (`shadowBitmap`) NEVER attaches [agslImageModifier]
 *    so dark/inverted AGSL shaders cannot invert a black drop-shadow into a bright white halo;
 *    the top foreground layer (`foregroundBitmap`) attaches [agslImageModifier] with strictly
 *    `alpha == 0` outside the bubble silhouette (hitting AGSL `pm.a <= 1e-4` early exit).
 * 2. **Color-screen spring vs E-ink 0ms instant pop**:
 *    - Color screens animate from `R_tight` original panel center with a damped spring
 *      (`dampingRatio = 0.82f, stiffness = 680f`, ~180ms settle) to the minimal-shift safe center.
 *    - E-ink (`einkMode == true`) renders at `0ms` with zero animation, `shadowBitmap == null`,
 *      zero translucency, and pure `#FFFFFF` moat + `#000000` contour.
 * 3. **1A Deterministic Gestures**: any single tap on backdrop or sticker (or Back) unconditionally
 *    dismisses and consumes input (never triggers accidental page turn); double-tap sticker toggles
 *    `1.95x <-> 2.5x`; backdrop forwards optional [onBackdropLongPress] (wired only in
 *    `LONG_PRESS_BUBBLE` mode) for 1-step direct switch when long-pressing another genuine bubble.
 */
@Composable
internal fun NaturalBubbleStickerOverlay(
    state: BubblePopupState?,
    onDismiss: () -> Unit,
    onToggleZoom: () -> Unit,
    onBackdropTap: (Offset) -> Unit,
    modifier: Modifier = Modifier,
    einkMode: Boolean = LocalReaderEinkMode.current,
    agslImageModifier: Modifier = Modifier,
    imageColorFilter: ColorFilter? = null,
    rgbaOverlay: (@Composable () -> Unit)? = null,
    applyMaskedRgbaOnAgsl: Boolean = false,
    onBackdropLongPress: ((Offset) -> Unit)? = null,
) {
    BackHandler(enabled = state != null, onBack = onDismiss)
    if (state == null) return

    val placement = state.stickerPlacement ?: remember(state.sessionId, state.currentIndex, state.activeZoom) {
        val fallbackViewportW = (state.sourceRectDp.right + state.scaleResult.cardWidthDp).coerceAtLeast(360f)
        val fallbackViewportH = (state.sourceRectDp.bottom + state.scaleResult.cardHeightDp).coerceAtLeast(640f)
        BubbleGeometry.computeInPlaceStickerPlacement(
            tightRectDp = state.sourceRectDp,
            viewportWidthDp = fallbackViewportW,
            viewportHeightDp = fallbackViewportH,
            zoom = state.activeZoom,
            density = state.scaleResult.density,
            einkMode = einkMode,
        )
    }

    val stickerSpring = remember {
        spring<Float>(dampingRatio = 0.82f, stiffness = 680f)
    }

    val entryProgress = remember(state.sessionId, state.currentIndex) {
        Animatable(if (einkMode) 1f else 0f)
    }
    if (!einkMode) {
        LaunchedEffect(state.sessionId, state.currentIndex) {
            entryProgress.snapTo(0f)
            entryProgress.animateTo(1f, animationSpec = stickerSpring)
        }
    }

    val progress = if (einkMode) 1f else entryProgress.value
    val targetCenterX by animateFloatAsState(
        targetValue = placement.clampedCenterXDp,
        animationSpec = stickerSpring,
        label = "stickerCenterX",
    )
    val targetCenterY by animateFloatAsState(
        targetValue = placement.clampedCenterYDp,
        animationSpec = stickerSpring,
        label = "stickerCenterY",
    )
    val targetCanvasW by animateFloatAsState(
        targetValue = placement.canvasWidthDp,
        animationSpec = stickerSpring,
        label = "stickerCanvasW",
    )
    val targetCanvasH by animateFloatAsState(
        targetValue = placement.canvasHeightDp,
        animationSpec = stickerSpring,
        label = "stickerCanvasH",
    )

    val resolvedCenterX = if (einkMode) placement.clampedCenterXDp else targetCenterX
    val resolvedCenterY = if (einkMode) placement.clampedCenterYDp else targetCenterY
    val resolvedCanvasW = if (einkMode) placement.canvasWidthDp else targetCanvasW
    val resolvedCanvasH = if (einkMode) placement.canvasHeightDp else targetCanvasH

    val curCenterX = placement.originCenterXDp + (resolvedCenterX - placement.originCenterXDp) * progress
    val curCenterY = placement.originCenterYDp + (resolvedCenterY - placement.originCenterYDp) * progress
    val startScale = (1f / placement.scale.coerceAtLeast(1f)).coerceIn(0.25f, 1f)
    val curScale = if (einkMode) 1f else (startScale + (1f - startScale) * progress)

    val stickerLeftDp = curCenterX - resolvedCanvasW * 0.5f
    val stickerTopDp = curCenterY - resolvedCanvasH * 0.5f

    val foregroundBitmap = state.stickerForegroundBitmap?.takeUnless { it.isRecycled }
    val shadowBitmap = if (einkMode) null else state.stickerShadowBitmap?.takeUnless { it.isRecycled }
    val fallbackCrop = state.cropBitmap?.takeUnless { it.isRecycled }

    Box(
        modifier = modifier
            .fillMaxSize()
            .testTag("natural_bubble_sticker_backdrop")
            .background(if (einkMode) Color.Transparent else Color.Black.copy(alpha = 0.16f))
            .pointerInput(state.sessionId, onBackdropLongPress != null) {
                detectTapGestures(
                    onTap = onBackdropTap,
                    onLongPress = onBackdropLongPress,
                )
            },
    ) {
        Box(
            modifier = Modifier
                .offset(x = stickerLeftDp.dp, y = stickerTopDp.dp)
                .size(width = resolvedCanvasW.dp, height = resolvedCanvasH.dp)
                .graphicsLayer {
                    scaleX = curScale
                    scaleY = curScale
                }
                .testTag("natural_bubble_sticker_container")
                .pointerInput(state.sessionId, state.currentIndex) {
                    detectTapGestures(
                        onTap = { onDismiss() },
                        onDoubleTap = { onToggleZoom() },
                    )
                },
            contentAlignment = Alignment.Center,
        ) {
            if (foregroundBitmap != null) {
                val fgImageBitmap = remember(foregroundBitmap) { foregroundBitmap.asImageBitmap() }

                // Layer 1 (Bottom): Independent pure-black contour drop-shadow (color mode ONLY).
                // CRITICAL: NEVER attach `agslImageModifier` to `shadowBitmap` so AGSL invert shaders
                // cannot turn the black shadow into a white halo! INVARIANT(§6.11)
                if (shadowBitmap != null) {
                    val shadowImageBitmap = remember(shadowBitmap) { shadowBitmap.asImageBitmap() }
                    Image(
                        bitmap = shadowImageBitmap,
                        contentDescription = null,
                        contentScale = ContentScale.FillBounds,
                        filterQuality = FilterQuality.High,
                        modifier = Modifier
                            .fillMaxSize()
                            .testTag("natural_bubble_sticker_shadow"),
                    )
                }

                // Layer 2 (Top): Die-cut bubble foreground carrying `agslImageModifier`.
                // Pixels outside the guided-filter silhouette have alpha == 0, triggering AGSL
                // `pm.a <= 1e-4` early exit.
                if (applyMaskedRgbaOnAgsl && rgbaOverlay != null && !einkMode) {
                    Box(
                        modifier = Modifier
                            .fillMaxSize()
                            .graphicsLayer { compositingStrategy = CompositingStrategy.Offscreen },
                    ) {
                        Image(
                            bitmap = fgImageBitmap,
                            contentDescription = ctr("原位放大的漫画气泡"),
                            contentScale = ContentScale.FillBounds,
                            filterQuality = FilterQuality.High,
                            colorFilter = imageColorFilter,
                            modifier = Modifier
                                .fillMaxSize()
                                .testTag("natural_bubble_sticker_foreground")
                                .then(agslImageModifier),
                        )
                        rgbaOverlay()
                        Canvas(modifier = Modifier.fillMaxSize()) {
                            drawImage(
                                image = fgImageBitmap,
                                dstOffset = IntOffset.Zero,
                                dstSize = IntSize(size.width.roundToInt(), size.height.roundToInt()),
                                blendMode = BlendMode.DstIn,
                            )
                        }
                    }
                } else {
                    Image(
                        bitmap = fgImageBitmap,
                        contentDescription = ctr("原位放大的漫画气泡"),
                        contentScale = ContentScale.FillBounds,
                        filterQuality = FilterQuality.High,
                        colorFilter = imageColorFilter,
                        modifier = Modifier
                            .fillMaxSize()
                            .testTag("natural_bubble_sticker_foreground")
                            .then(agslImageModifier),
                    )
                }
            } else if (fallbackCrop != null) {
                // Immediate first-frame fallback while native mask / HD cutout finishes or in pure-JVM tests.
                val fallbackImage = remember(fallbackCrop) { fallbackCrop.asImageBitmap() }
                val fallbackShape = if (einkMode) RectangleShape else RoundedCornerShape(14.dp)
                val innerMod = if (einkMode) {
                    Modifier
                        .size(width = placement.targetWidthDp.dp, height = placement.targetHeightDp.dp)
                        .border(2.dp, Color.Black, RectangleShape)
                        .padding(2.dp)
                        .border(2.dp, Color.White, RectangleShape)
                        .background(Color.White)
                } else {
                    Modifier
                        .size(width = placement.targetWidthDp.dp, height = placement.targetHeightDp.dp)
                        .clip(fallbackShape)
                }
                Box(
                    modifier = innerMod.testTag("natural_bubble_sticker_fallback"),
                    contentAlignment = Alignment.Center,
                ) {
                    Image(
                        bitmap = fallbackImage,
                        contentDescription = ctr("原位放大的漫画气泡"),
                        contentScale = ContentScale.Fit,
                        filterQuality = FilterQuality.High,
                        colorFilter = imageColorFilter,
                        modifier = Modifier
                            .fillMaxSize()
                            .testTag("natural_bubble_sticker_foreground")
                            .then(agslImageModifier),
                    )
                    if (rgbaOverlay != null && !einkMode) {
                        rgbaOverlay()
                    }
                }
            }
        }
    }
}
