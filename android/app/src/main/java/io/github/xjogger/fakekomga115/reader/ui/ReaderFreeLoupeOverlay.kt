/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */
package io.github.xjogger.fakekomga115.reader.ui

import android.graphics.Paint as AndroidPaint
import android.graphics.Rect as AndroidRect
import android.graphics.RectF as AndroidRectF
import androidx.compose.animation.core.Animatable
import androidx.compose.animation.core.tween
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.ColorFilter
import androidx.compose.ui.graphics.asAndroidColorFilter
import androidx.compose.ui.graphics.drawscope.drawIntoCanvas
import androidx.compose.ui.graphics.nativeCanvas
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.IntOffset
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import io.github.xjogger.fakekomga115.reader.model.ReaderBubbleConfig
import io.github.xjogger.fakekomga115.reader.viewer.RetainedBitmap
import io.github.xjogger.fakekomga115.reader.viewer.ViewerStripTileSlice
import java.util.Locale
import kotlin.math.floor
import kotlin.math.ceil
import kotlin.math.max
import kotlin.math.min
import kotlin.math.roundToInt

internal const val FREE_LOUPE_LONG_PRESS_TIMEOUT_MS = 350L

internal enum class FreeLoupeGestureState {
    IDLE,
    PENDING,
    ACTIVE,
    CANCELLED,
}

internal enum class FreeLoupeTouchOutcome {
    /** Leave event untouched for normal viewer tap/swipe/scroll/pinch handling. */
    PASS_THROUGH,
    /** Consume event exclusively for the active loupe drag. */
    CONSUME_LOUPE,
    /** Active loupe was cancelled immediately by a second finger; hand touch back for pinch-zoom. */
    CANCELLED_FOR_MULTITOUCH,
}

/**
 * Pure gesture state machine for the zero-AI free-drag local loupe.
 *
 * - Single-finger hold within [touchSlopPx] for [longPressTimeoutMs] (~350ms) activates the loupe.
 * - Movement exceeding [touchSlopPx] or release before the timeout passes through untouched.
 * - Any second finger (`ACTION_POINTER_DOWN` / `pointerCount >= 2`) cancels the loupe immediately
 *   and hands touch control back for native pinch-zoom.
 */
internal class FreeLoupeTouchStateMachine(
    private val touchSlopPx: Float,
    private val longPressTimeoutMs: Long = FREE_LOUPE_LONG_PRESS_TIMEOUT_MS,
    private val scheduleTimer: (delayMs: Long, action: () -> Unit) -> Unit,
    private val cancelTimer: () -> Unit,
    private val canActivateAt: (x: Float, y: Float) -> Boolean,
    private val onActivate: (x: Float, y: Float) -> Unit,
    private val onMove: (x: Float, y: Float) -> Unit,
    private val onEnd: () -> Unit,
) {
    var enabled: Boolean = false
        set(value) {
            if (field == value) return
            field = value
            if (!value) reset()
        }

    var state: FreeLoupeGestureState = FreeLoupeGestureState.IDLE
        private set

    private var timerGeneration = 0
    private var activePointerId = -1
    private var downX = 0f
    private var downY = 0f
    private var lastX = 0f
    private var lastY = 0f

    val isActive: Boolean get() = state == FreeLoupeGestureState.ACTIVE

    fun onActionDown(
        pointerId: Int,
        x: Float,
        y: Float,
        hitsAction: Boolean = false,
    ): FreeLoupeTouchOutcome {
        if (!enabled || hitsAction) {
            reset()
            return FreeLoupeTouchOutcome.PASS_THROUGH
        }
        if (state == FreeLoupeGestureState.ACTIVE) {
            endActive(FreeLoupeGestureState.IDLE)
        } else {
            invalidateTimer()
        }
        activePointerId = pointerId
        downX = x
        downY = y
        lastX = x
        lastY = y
        state = FreeLoupeGestureState.PENDING
        val gen = ++timerGeneration
        scheduleTimer(longPressTimeoutMs) { handleTimer(gen) }
        return FreeLoupeTouchOutcome.PASS_THROUGH
    }

    fun onActionPointerDown(): FreeLoupeTouchOutcome {
        invalidateTimer()
        return when (state) {
            FreeLoupeGestureState.ACTIVE -> {
                endActive(FreeLoupeGestureState.CANCELLED)
                FreeLoupeTouchOutcome.CANCELLED_FOR_MULTITOUCH
            }
            FreeLoupeGestureState.PENDING -> {
                state = FreeLoupeGestureState.CANCELLED
                activePointerId = -1
                FreeLoupeTouchOutcome.PASS_THROUGH
            }
            else -> FreeLoupeTouchOutcome.PASS_THROUGH
        }
    }

    fun onActionMove(
        pointerCount: Int,
        findPointer: (pointerId: Int) -> Pair<Float, Float>?,
    ): FreeLoupeTouchOutcome {
        if (pointerCount >= 2) {
            return onActionPointerDown()
        }
        val currentState = state
        if (currentState != FreeLoupeGestureState.PENDING && currentState != FreeLoupeGestureState.ACTIVE) {
            return FreeLoupeTouchOutcome.PASS_THROUGH
        }
        val pos = findPointer(activePointerId)
        if (pos == null) {
            if (currentState == FreeLoupeGestureState.ACTIVE) {
                endActive(FreeLoupeGestureState.IDLE)
                return FreeLoupeTouchOutcome.CONSUME_LOUPE
            }
            invalidateTimer()
            state = FreeLoupeGestureState.CANCELLED
            activePointerId = -1
            return FreeLoupeTouchOutcome.PASS_THROUGH
        }
        val (x, y) = pos
        if (currentState == FreeLoupeGestureState.PENDING) {
            val dx = x - downX
            val dy = y - downY
            val slopSq = touchSlopPx * touchSlopPx
            if (dx * dx + dy * dy > slopSq) {
                invalidateTimer()
                state = FreeLoupeGestureState.CANCELLED
                activePointerId = -1
                return FreeLoupeTouchOutcome.PASS_THROUGH
            }
            lastX = x
            lastY = y
            return FreeLoupeTouchOutcome.PASS_THROUGH
        }
        lastX = x
        lastY = y
        onMove(x, y)
        return FreeLoupeTouchOutcome.CONSUME_LOUPE
    }

    fun onActionPointerUp(upPointerId: Int): FreeLoupeTouchOutcome {
        if (upPointerId != activePointerId) {
            return if (state == FreeLoupeGestureState.ACTIVE) {
                FreeLoupeTouchOutcome.CONSUME_LOUPE
            } else {
                FreeLoupeTouchOutcome.PASS_THROUGH
            }
        }
        invalidateTimer()
        if (state == FreeLoupeGestureState.ACTIVE) {
            endActive(FreeLoupeGestureState.IDLE)
            return FreeLoupeTouchOutcome.CONSUME_LOUPE
        }
        if (state == FreeLoupeGestureState.PENDING) {
            state = FreeLoupeGestureState.CANCELLED
            activePointerId = -1
        }
        return FreeLoupeTouchOutcome.PASS_THROUGH
    }

    fun onActionUpOrCancel(): FreeLoupeTouchOutcome {
        invalidateTimer()
        val wasActive = state == FreeLoupeGestureState.ACTIVE
        state = FreeLoupeGestureState.IDLE
        activePointerId = -1
        if (wasActive) {
            onEnd()
            return FreeLoupeTouchOutcome.CONSUME_LOUPE
        }
        return FreeLoupeTouchOutcome.PASS_THROUGH
    }

    fun reset() {
        invalidateTimer()
        val wasActive = state == FreeLoupeGestureState.ACTIVE
        state = FreeLoupeGestureState.IDLE
        activePointerId = -1
        if (wasActive) {
            onEnd()
        }
    }

    private fun handleTimer(gen: Int) {
        if (gen != timerGeneration || state != FreeLoupeGestureState.PENDING || !enabled) return
        if (!canActivateAt(lastX, lastY)) {
            state = FreeLoupeGestureState.CANCELLED
            activePointerId = -1
            return
        }
        state = FreeLoupeGestureState.ACTIVE
        onActivate(lastX, lastY)
    }

    private fun endActive(nextState: FreeLoupeGestureState) {
        invalidateTimer()
        state = nextState
        activePointerId = -1
        onEnd()
    }

    private fun invalidateTimer() {
        timerGeneration++
        cancelTimer()
    }
}

internal data class FreeLoupePlacement(
    val leftDp: Float,
    val topDp: Float,
    val widthDp: Float,
    val heightDp: Float,
    val placedBelow: Boolean,
    val aboveTopDp: Float = topDp,
    val belowTopDp: Float = topDp,
)

internal data class FreeLoupeSourceCrop(
    val srcLeft: Float,
    val srcTop: Float,
    val srcRight: Float,
    val srcBottom: Float,
    val dstLeft: Float,
    val dstTop: Float,
    val dstRight: Float,
    val dstBottom: Float,
) {
    val srcWidth: Float get() = (srcRight - srcLeft).coerceAtLeast(0f)
    val srcHeight: Float get() = (srcBottom - srcTop).coerceAtLeast(0f)
    val dstWidth: Float get() = (dstRight - dstLeft).coerceAtLeast(0f)
    val dstHeight: Float get() = (dstBottom - dstTop).coerceAtLeast(0f)
}

internal data class FreeLoupeState(
    val sessionId: Long,
    val touchXPx: Float,
    val touchYPx: Float,
    val normX: Float,
    val normY: Float,
    val effectiveWidth: Int,
    val effectiveHeight: Int,
    val contentScale: Float,
    val zoom: Float,
    val viewportWidthPx: Int,
    val viewportHeightPx: Int,
    val safeLeftPx: Int = 0,
    val safeTopPx: Int = 0,
    val safeRightPx: Int = 0,
    val safeBottomPx: Int = 0,
    /** Primary bitmap source (single-page spatialBase / coloredBase / cached HD bitmap). */
    val bitmap: RetainedBitmap? = null,
    /** True when [bitmap] already has API 26-32 PrecomputedColorLut baked into its pixels. */
    val bitmapIsColored: Boolean = false,
    /** Resident Webtoon strip tiles rendered zero-copy directly onto the loupe Canvas. */
    val stripTiles: List<ViewerStripTileSlice> = emptyList(),
    val pageBackgroundColor: Int = android.graphics.Color.BLACK,
)

internal object FreeLoupeGeometry {
    const val MARGIN_DP = 12f
    const val MIN_WIDTH_DP = 200f
    const val MAX_WIDTH_DP = 300f
    const val WIDTH_VIEWPORT_FRACTION = 0.66f
    const val TARGET_HEIGHT_DP = 196f
    const val MIN_HEIGHT_DP = 150f
    const val DEFAULT_FINGER_OFFSET_DP = 110f
    const val MIN_FINGER_OFFSET_DP = 36f
    const val FLIP_HYSTERESIS_DP = 20f
    const val MIN_SOURCE_SPAN_PX = 8f

    /**
     * Computes the rounded-rectangle loupe frame in viewport dp coordinates.
     *
     * - Default placement sits above the finger by ~110dp (adapted on short landscape screens)
     *   so the user's finger never occludes the magnified window.
     * - Horizontally clamped inside `[safeLeft + margin, viewportW - safeRight - margin]`.
     * - Flips smoothly below the finger with [FLIP_HYSTERESIS_DP] hysteresis whenever top space
     *   is insufficient, guaranteeing zero clipping against the top edge.
     */
    fun computePlacement(
        touchXDp: Float,
        touchYDp: Float,
        viewportWidthDp: Float,
        viewportHeightDp: Float,
        safeLeftDp: Float = 0f,
        safeTopDp: Float = 0f,
        safeRightDp: Float = 0f,
        safeBottomDp: Float = 0f,
        wasFlippedBelow: Boolean = false,
    ): FreeLoupePlacement {
        val safeW = viewportWidthDp.takeIf { it.isFinite() && it > 0f } ?: 360f
        val safeH = viewportHeightDp.takeIf { it.isFinite() && it > 0f } ?: 640f
        val leftInset = safeLeftDp.coerceIn(0f, safeW * 0.4f)
        val rightInset = safeRightDp.coerceIn(0f, safeW * 0.4f)
        val topInset = safeTopDp.coerceIn(0f, safeH * 0.4f)
        val bottomInset = safeBottomDp.coerceIn(0f, safeH * 0.4f)

        val usableW = (safeW - leftInset - rightInset - 2f * MARGIN_DP).coerceAtLeast(120f)
        val usableH = (safeH - topInset - bottomInset - 2f * MARGIN_DP).coerceAtLeast(120f)

        val widthDp = (safeW * WIDTH_VIEWPORT_FRACTION)
            .coerceIn(MIN_WIDTH_DP, MAX_WIDTH_DP)
            .coerceAtMost(usableW)
        val heightDp = TARGET_HEIGHT_DP
            .coerceAtMost(usableH * 0.45f)
            .coerceAtLeast(min(MIN_HEIGHT_DP, usableH))

        val effectiveOffsetDp = min(
            DEFAULT_FINGER_OFFSET_DP,
            max(MIN_FINGER_OFFSET_DP, (usableH - heightDp) * 0.28f),
        )

        val minLeft = leftInset + MARGIN_DP
        val maxLeft = max(minLeft, safeW - rightInset - MARGIN_DP - widthDp)
        val tx = touchXDp.takeIf { it.isFinite() } ?: (safeW * 0.5f)
        val ty = touchYDp.takeIf { it.isFinite() } ?: (safeH * 0.5f)
        val leftDp = (tx - widthDp * 0.5f).coerceIn(minLeft, maxLeft)

        val minTop = topInset + MARGIN_DP
        val safeBottomEdge = max(minTop + heightDp, safeH - bottomInset - MARGIN_DP)
        val maxTop = max(minTop, safeBottomEdge - heightDp)

        val aboveTop = ty - effectiveOffsetDp - heightDp
        val belowTop = ty + effectiveOffsetDp

        val placedBelow = if (wasFlippedBelow) {
            aboveTop < minTop + FLIP_HYSTERESIS_DP
        } else {
            val aboveOverflow = minTop - aboveTop
            if (aboveOverflow > 0f) {
                val belowOverflow = (belowTop + heightDp) - safeBottomEdge
                belowOverflow <= aboveOverflow
            } else {
                false
            }
        }

        val aboveTopClamped = aboveTop.coerceIn(minTop, maxTop)
        val belowTopClamped = belowTop.coerceIn(minTop, maxTop)
        val topDp = if (placedBelow) belowTopClamped else aboveTopClamped

        return FreeLoupePlacement(
            leftDp = leftDp,
            topDp = topDp,
            widthDp = widthDp,
            heightDp = heightDp,
            placedBelow = placedBelow,
            aboveTopDp = aboveTopClamped,
            belowTopDp = belowTopClamped,
        )
    }

    /**
     * Computes the effective-page source crop rectangle and destination canvas bounds around
     * `(normX, normY)` at magnification [zoom] without ever exceeding `[0, effectiveWidth] x [0, effectiveHeight]`
     * or distorting image aspect ratio.
     */
    fun computeSourceCrop(
        normX: Float,
        normY: Float,
        effectiveWidth: Int,
        effectiveHeight: Int,
        contentScale: Float,
        zoom: Float,
        loupeWidthPx: Float,
        loupeHeightPx: Float,
    ): FreeLoupeSourceCrop {
        val effW = effectiveWidth.coerceAtLeast(1).toFloat()
        val effH = effectiveHeight.coerceAtLeast(1).toFloat()
        val dstW = loupeWidthPx.takeIf { it.isFinite() && it > 1f } ?: 1f
        val dstH = loupeHeightPx.takeIf { it.isFinite() && it > 1f } ?: 1f
        val safeZoom = ReaderBubbleConfig.sanitizeFreeLoupeZoom(zoom)
        val safeScale = if (contentScale.isFinite() && contentScale > 1e-4f) contentScale else 1f

        val desiredW = max(MIN_SOURCE_SPAN_PX, dstW / (safeScale * safeZoom))
        val desiredH = max(MIN_SOURCE_SPAN_PX, dstH / (safeScale * safeZoom))

        val nx = (normX.takeIf { it.isFinite() } ?: 0.5f).coerceIn(0f, 1f)
        val ny = (normY.takeIf { it.isFinite() } ?: 0.5f).coerceIn(0f, 1f)
        val cx = nx * effW
        val cy = ny * effH

        val sampleW = min(desiredW, effW)
        val sampleH = min(desiredH, effH)
        val srcLeft = (cx - sampleW * 0.5f).coerceIn(0f, max(0f, effW - sampleW))
        val srcTop = (cy - sampleH * 0.5f).coerceIn(0f, max(0f, effH - sampleH))
        val srcRight = min(effW, srcLeft + sampleW)
        val srcBottom = min(effH, srcTop + sampleH)

        // When the entire source image is smaller than the loupe window along either axis,
        // preserve aspect ratio inside the loupe frame instead of stretching.
        val actualW = max(1e-3f, srcRight - srcLeft)
        val actualH = max(1e-3f, srcBottom - srcTop)
        val needsLetterbox = desiredW > effW + 0.5f || desiredH > effH + 0.5f
        if (!needsLetterbox) {
            return FreeLoupeSourceCrop(
                srcLeft = srcLeft,
                srcTop = srcTop,
                srcRight = srcRight,
                srcBottom = srcBottom,
                dstLeft = 0f,
                dstTop = 0f,
                dstRight = dstW,
                dstBottom = dstH,
            )
        }
        val fitScale = min(dstW / actualW, dstH / actualH)
        val renderW = actualW * fitScale
        val renderH = actualH * fitScale
        val dstLeft = (dstW - renderW) * 0.5f
        val dstTop = (dstH - renderH) * 0.5f
        return FreeLoupeSourceCrop(
            srcLeft = srcLeft,
            srcTop = srcTop,
            srcRight = srcRight,
            srcBottom = srcBottom,
            dstLeft = dstLeft,
            dstTop = dstTop,
            dstRight = dstLeft + renderW,
            dstBottom = dstTop + renderH,
        )
    }

    fun formatZoomBadge(zoom: Float): String {
        val safe = ReaderBubbleConfig.sanitizeFreeLoupeZoom(zoom)
        return String.format(Locale.US, "%.1fx", safe)
    }
}

/**
 * Zero-AI, zero-network, 60fps finger-tracking rounded-rectangle local loupe overlay
 * for the standard Android native reader.
 *
 * Strictly non-interactive (leaves all touch dispatch to the viewer's [FreeLoupeTouchStateMachine])
 * and draws directly via `Canvas.drawBitmap(src, srcRect, dstRect, paint)` with pre-allocated
 * rects/paint to avoid per-frame bitmap allocation and GC jitter.
 */
@Composable
internal fun ReaderFreeLoupeOverlay(
    state: FreeLoupeState?,
    modifier: Modifier = Modifier,
    imageModifier: Modifier = Modifier,
    imageColorFilter: ColorFilter? = null,
    rgbaOverlay: (@Composable () -> Unit)? = null,
) {
    if (state == null || LocalReaderEinkMode.current) return

    val density = LocalDensity.current
    val densityPx = density.density.takeIf { it.isFinite() && it > 0f } ?: 1f

    var wasFlippedBelow by remember(state.sessionId) { mutableStateOf(false) }

    val placement = FreeLoupeGeometry.computePlacement(
        touchXDp = state.touchXPx / densityPx,
        touchYDp = state.touchYPx / densityPx,
        viewportWidthDp = state.viewportWidthPx.coerceAtLeast(1) / densityPx,
        viewportHeightDp = state.viewportHeightPx.coerceAtLeast(1) / densityPx,
        safeLeftDp = state.safeLeftPx / densityPx,
        safeTopDp = state.safeTopPx / densityPx,
        safeRightDp = state.safeRightPx / densityPx,
        safeBottomDp = state.safeBottomPx / densityPx,
        wasFlippedBelow = wasFlippedBelow,
    )

    // Smoothly transition only the vertical above/below flip while keeping drag tracking instantaneous.
    val flipAnim = remember(state.sessionId) { Animatable(if (placement.placedBelow) 1f else 0f) }
    LaunchedEffect(state.sessionId, placement.placedBelow) {
        wasFlippedBelow = placement.placedBelow
        val target = if (placement.placedBelow) 1f else 0f
        if (flipAnim.targetValue != target) {
            flipAnim.animateTo(target, animationSpec = tween(durationMillis = 110))
        }
    }
    val animatedTopDp = placement.aboveTopDp + (placement.belowTopDp - placement.aboveTopDp) * flipAnim.value

    val colors = MaterialTheme.colorScheme
    val loupeShape = RoundedCornerShape(16.dp)
    val drawPaint = remember {
        AndroidPaint(AndroidPaint.FILTER_BITMAP_FLAG or AndroidPaint.ANTI_ALIAS_FLAG)
    }
    val reusableSrcRect = remember { AndroidRect() }
    val reusableDstRect = remember { AndroidRectF() }
    val sourceAlreadyColored = if (state.bitmap != null) {
        state.bitmapIsColored
    } else {
        state.stripTiles.any { it.isColored }
    }
    val effectiveImageModifier = if (sourceAlreadyColored) Modifier else imageModifier
    val effectiveColorFilter = if (sourceAlreadyColored) null else imageColorFilter
    val zoomLabel = remember(state.zoom) { FreeLoupeGeometry.formatZoomBadge(state.zoom) }

    Box(modifier = modifier.fillMaxSize()) {
        Surface(
            modifier = Modifier
                .offset {
                    IntOffset(
                        x = (placement.leftDp * densityPx).roundToInt(),
                        y = (animatedTopDp * densityPx).roundToInt(),
                    )
                }
                .size(width = placement.widthDp.dp, height = placement.heightDp.dp)
                .testTag("free_loupe_window"),
            shape = loupeShape,
            color = Color(state.pageBackgroundColor),
            shadowElevation = 10.dp,
            tonalElevation = 0.dp,
            border = BorderStroke(1.25.dp, colors.outlineVariant.copy(alpha = 0.9f)),
        ) {
            Box(modifier = Modifier.fillMaxSize()) {
                // Scoped image layer: AGSL / ColorMatrix / RGBA filter apply only to manga pixels,
                // never contaminating the loupe border, drop shadow, or zoom badge.
                Box(
                    modifier = Modifier
                        .fillMaxSize()
                        .clip(loupeShape)
                        .testTag("free_loupe_image_box"),
                ) {
                    Canvas(
                        modifier = Modifier
                            .fillMaxSize()
                            .then(effectiveImageModifier),
                    ) {
                        val crop = FreeLoupeGeometry.computeSourceCrop(
                            normX = state.normX,
                            normY = state.normY,
                            effectiveWidth = state.effectiveWidth,
                            effectiveHeight = state.effectiveHeight,
                            contentScale = state.contentScale,
                            zoom = state.zoom,
                            loupeWidthPx = size.width,
                            loupeHeightPx = size.height,
                        )
                        drawPaint.colorFilter = effectiveColorFilter?.asAndroidColorFilter()
                        drawIntoCanvas { canvas ->
                            val native = canvas.nativeCanvas
                            val primary = state.bitmap
                            if (primary != null) {
                                primary.withBitmap { bmp ->
                                    if (bmp.width <= 0 || bmp.height <= 0) return@withBitmap
                                    val sx = bmp.width.toFloat() / state.effectiveWidth.coerceAtLeast(1).toFloat()
                                    val sy = bmp.height.toFloat() / state.effectiveHeight.coerceAtLeast(1).toFloat()
                                    val l = floor(crop.srcLeft * sx).toInt().coerceIn(0, bmp.width - 1)
                                    val t = floor(crop.srcTop * sy).toInt().coerceIn(0, bmp.height - 1)
                                    val r = ceil(crop.srcRight * sx).toInt().coerceIn(l + 1, bmp.width)
                                    val b = ceil(crop.srcBottom * sy).toInt().coerceIn(t + 1, bmp.height)
                                    reusableSrcRect.set(l, t, r, b)
                                    reusableDstRect.set(crop.dstLeft, crop.dstTop, crop.dstRight, crop.dstBottom)
                                    native.drawBitmap(bmp, reusableSrcRect, reusableDstRect, drawPaint)
                                }
                            } else if (state.stripTiles.isNotEmpty()) {
                                val srcH = max(1e-3f, crop.srcHeight)
                                val dstScaleY = crop.dstHeight / srcH
                                for (slice in state.stripTiles) {
                                    val visTop = max(crop.srcTop, slice.effectiveTop)
                                    val visBottom = min(crop.srcBottom, slice.effectiveBottom)
                                    if (visBottom <= visTop) continue
                                    val bmpSpanY = slice.bitmapEffectiveBottom - slice.bitmapEffectiveTop
                                    if (!bmpSpanY.isFinite() || bmpSpanY <= 1e-3f) continue
                                    slice.retained.withBitmap { bmp ->
                                        if (bmp.width <= 0 || bmp.height <= 0) return@withBitmap
                                        val sx = bmp.width.toFloat() / state.effectiveWidth.coerceAtLeast(1).toFloat()
                                        val sy = bmp.height.toFloat() / bmpSpanY
                                        val l = floor(crop.srcLeft * sx).toInt().coerceIn(0, bmp.width - 1)
                                        val r = ceil(crop.srcRight * sx).toInt().coerceIn(l + 1, bmp.width)
                                        val t = floor((visTop - slice.bitmapEffectiveTop) * sy).toInt()
                                            .coerceIn(0, bmp.height - 1)
                                        val b = ceil((visBottom - slice.bitmapEffectiveTop) * sy).toInt()
                                            .coerceIn(t + 1, bmp.height)
                                        val dTop = crop.dstTop + (visTop - crop.srcTop) * dstScaleY
                                        val dBottom = crop.dstTop + (visBottom - crop.srcTop) * dstScaleY
                                        reusableSrcRect.set(l, t, r, b)
                                        reusableDstRect.set(crop.dstLeft, dTop, crop.dstRight, dBottom)
                                        native.drawBitmap(bmp, reusableSrcRect, reusableDstRect, drawPaint)
                                    }
                                }
                            }
                        }
                    }
                    rgbaOverlay?.invoke()
                }

                // Subtle corner zoom badge (unfiltered for consistent legibility).
                Box(
                    modifier = Modifier
                        .align(Alignment.BottomEnd)
                        .padding(8.dp)
                        .clip(RoundedCornerShape(8.dp))
                        .background(Color.Black.copy(alpha = 0.62f))
                        .padding(horizontal = 7.dp, vertical = 2.dp)
                        .testTag("free_loupe_zoom_badge"),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(
                        text = zoomLabel,
                        color = Color.White,
                        fontSize = 11.sp,
                        fontWeight = FontWeight.SemiBold,
                        maxLines = 1,
                    )
                }
            }
        }
    }
}
