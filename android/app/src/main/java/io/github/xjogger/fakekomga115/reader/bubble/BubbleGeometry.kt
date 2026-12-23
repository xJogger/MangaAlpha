/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */
package io.github.xjogger.fakekomga115.reader.bubble

import android.graphics.PointF
import android.graphics.Rect
import android.graphics.RectF
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.model.ReaderBubbleConfig
import kotlin.math.abs
import kotlin.math.ceil
import kotlin.math.floor
import kotlin.math.max
import kotlin.math.min
import kotlin.math.roundToInt
import kotlin.math.sqrt

/**
 * Uniquely identifies a logical rendered page slot across all geometry-altering transforms
 * (book, page, half-split, border crop, rotation, and effective dimensions).
 *
 * [toSourceToken] strictly matches the §6.9 cache key format:
 * `<detector.id>@<detector.version>|<slotSpec>|<effectiveW>x<effectiveH>|<bookId>/<pageNumber>`
 */
internal data class BubblePageSlotKey(
    val bookId: String,
    val pageNumber: Int,
    val half: PageHalf = PageHalf.FULL,
    val cropBorders: Boolean = false,
    val rotation: Int = 0,
    val effectiveW: Int,
    val effectiveH: Int,
) {
    fun toSourceToken(detectorId: String, version: String): String {
        val rot = BubbleGeometry.normalizeRotation(rotation)
        val slotSpec = "$bookId:$pageNumber:${half.name}:${if (cropBorders) 1 else 0}:$rot"
        return "$detectorId@$version|$slotSpec|${effectiveW}x${effectiveH}|$bookId/$pageNumber"
    }
}

/**
 * Safe-area / display-cutout insets in dp.
 */
internal data class BubblePopupInsets(
    val top: Float = 0f,
    val right: Float = 0f,
    val bottom: Float = 0f,
    val left: Float = 0f,
) {
    fun normalized(): BubblePopupInsets = BubblePopupInsets(
        top = top.takeIf { it.isFinite() && it > 0f } ?: 0f,
        right = right.takeIf { it.isFinite() && it > 0f } ?: 0f,
        bottom = bottom.takeIf { it.isFinite() && it > 0f } ?: 0f,
        left = left.takeIf { it.isFinite() && it > 0f } ?: 0f,
    )

    companion object {
        val ZERO = BubblePopupInsets()

        fun fromPx(rect: Rect, density: Float): BubblePopupInsets {
            val d = density.takeIf { it.isFinite() && it > 0f } ?: 1f
            return BubblePopupInsets(
                top = max(0f, rect.top / d),
                right = max(0f, rect.right / d),
                bottom = max(0f, rect.bottom / d),
                left = max(0f, rect.left / d),
            )
        }
    }
}

internal data class BubblePopupScaleInput(
    val cropWidth: Float,
    val cropHeight: Float,
    /** Rendered dp per effective page pixel (i.e. renderedPageWidthDp / effectiveW). */
    val contentScale: Float,
    val viewportWidthDp: Float,
    val viewportHeightDp: Float,
    val insetsDp: BubblePopupInsets = BubblePopupInsets.ZERO,
    val marginDp: Float = BubbleGeometry.DEFAULT_MARGIN_DP,
    /** `<= 0f` selects automatic magnification aligned with web `0.65x` (`1.95x` at 3:1). */
    val zoom: Float = ReaderBubbleConfig.AUTO_ZOOM,
    val paddingDp: Float = BubbleGeometry.DEFAULT_PADDING_DP,
    val minCardWidthDp: Float = BubbleGeometry.DEFAULT_MIN_CARD_WIDTH_DP,
    val footerHeightDp: Float = BubbleGeometry.DEFAULT_FOOTER_HEIGHT_DP,
    val density: Float = 1f,
    val maxCanvasLongSidePx: Int = BubbleGeometry.MAX_CANVAS_LONG_SIDE_PX,
    val maxCanvasPixels: Int = BubbleGeometry.MAX_CANVAS_PIXELS,
)

internal data class BubblePopupScaleResult(
    val contentWidthDp: Float,
    val contentHeightDp: Float,
    val cardWidthDp: Float,
    val cardHeightDp: Float,
    val canvasWidthPx: Int,
    val canvasHeightPx: Int,
    val scale: Float,
    val density: Float,
)

internal enum class BubblePopupPlacement {
    ABOVE,
    BELOW,
    LEFT,
    RIGHT,
    CENTERED,
}

internal data class BubblePopupPlacementResult(
    val xDp: Float,
    val yDp: Float,
    val placement: BubblePopupPlacement,
    /** 0..1 estimate of how well the card fit in the selected placement. */
    val fit: Float,
)

/**
 * In-place die-cut bubble sticker geometry computed from tight bubble bounds `R_tight`
 * in viewport dp, scaling around its original panel center with minimal safe-area shift.
 */
internal data class InPlaceStickerPlacement(
    val originCenterXDp: Float,
    val originCenterYDp: Float,
    val clampedCenterXDp: Float,
    val clampedCenterYDp: Float,
    val originWidthDp: Float,
    val originHeightDp: Float,
    val targetWidthDp: Float,
    val targetHeightDp: Float,
    /** Total sticker canvas dimensions in dp (target tight bounds + 2 * padDp for drop shadow / e-ink moat). */
    val canvasWidthDp: Float,
    val canvasHeightDp: Float,
    val canvasWidthPx: Int,
    val canvasHeightPx: Int,
    /** Symmetric transparent guard margin around `R_tight` in canvas pixels. */
    val padPx: Int,
    /** Symmetric transparent guard margin in dp at target scale. */
    val padDp: Float,
    val scale: Float,
    val density: Float,
) {
    /** Canvas top-left X in viewport dp when fully grown to [clampedCenterXDp]. */
    val targetLeftDp: Float get() = clampedCenterXDp - canvasWidthDp * 0.5f

    /** Canvas top-left Y in viewport dp when fully grown to [clampedCenterYDp]. */
    val targetTopDp: Float get() = clampedCenterYDp - canvasHeightDp * 0.5f
}

/**
 * Four-layer coordinate geometry for the Android comic speech-bubble magnifier:
 * 1. Decoder raw pixel coordinates (unrotated archive image space, before split/rotation)
 * 2. Effective logical page coordinates (`[0, effectiveW] x [0, effectiveH]`)
 * 3. Viewport-rendered page content box (px / dp on screen)
 * 4. Magnifier popup card scale & display-cutout-safe placement (dp + capped canvas px)
 */
internal object BubbleGeometry {
    const val AUTO_ZOOM_MULTIPLIER: Double = 0.65
    const val MIN_ZOOM: Double = 1.5
    const val MAX_ZOOM: Double = 3.0
    const val DEFAULT_PADDING_DP: Float = 12f
    const val DEFAULT_MIN_CARD_WIDTH_DP: Float = 176f
    const val DEFAULT_FOOTER_HEIGHT_DP: Float = 44f
    const val DEFAULT_MARGIN_DP: Float = 8f
    const val DEFAULT_GAP_DP: Float = 14f
    const val MAX_CANVAS_LONG_SIDE_PX: Int = 1024
    const val MAX_CANVAS_PIXELS: Int = 786_432
    const val TAP_BORDER_TOLERANCE_DP: Float = 6f
    const val DEFAULT_STICKER_ZOOM: Float = ReaderBubbleConfig.AUTO_EFFECTIVE_ZOOM
    const val DOUBLE_TAP_STICKER_ZOOM: Float = 2.5f
    const val DEFAULT_STICKER_PAD_COLOR_DP: Float = 18f
    const val DEFAULT_STICKER_PAD_EINK_DP: Float = 10f

    fun normalizeRotation(rotation: Int): Int {
        val mod = ((rotation % 360) + 360) % 360
        return when (mod) {
            90, 180, 270 -> mod
            else -> 0
        }
    }

    /**
     * Maps a crop [Rect] in effective (post-split, post-rotation) logical coordinates
     * `[0, effectiveW] x [0, effectiveH]` inversely back to unrotated decoder raw coordinates.
     *
     * Strictly matches Android `Matrix.setRotate(rotation)` (clockwise in y-down space) and
     * `SubsamplingScaleImageView` `ImageRotation` (`0° / 90° / 270°`, plus `180°` completeness):
     * - `0°`:   `u = ex`,                 `v = ey`
     * - `90°`:  `u = ey`,                 `v = effectiveW - ex`
     * - `180°`: `u = effectiveW - ex`,    `v = effectiveH - ey`
     * - `270°`: `u = effectiveH - ey`,    `v = ex`
     */
    fun effectiveCropToDecoderRegion(
        crop: Rect,
        sourceRegion: Rect?,
        effectiveW: Int,
        effectiveH: Int,
        rotation: Int,
    ): Rect {
        if (effectiveW <= 0 || effectiveH <= 0) return Rect(0, 0, 0, 0)

        val cl = crop.left.coerceIn(0, effectiveW)
        val ct = crop.top.coerceIn(0, effectiveH)
        val cr = crop.right.coerceIn(cl, effectiveW)
        val cb = crop.bottom.coerceIn(ct, effectiveH)
        if (cr <= cl || cb <= ct) return Rect(0, 0, 0, 0)

        val rot = normalizeRotation(rotation)
        val swapped = rot == 90 || rot == 270
        val hasSourceRegion = sourceRegion != null && !sourceRegion.isEmpty
        val originX = if (hasSourceRegion) sourceRegion!!.left else 0
        val originY = if (hasSourceRegion) sourceRegion!!.top else 0
        val rawW = when {
            hasSourceRegion -> sourceRegion!!.width()
            swapped -> effectiveH
            else -> effectiveW
        }
        val rawH = when {
            hasSourceRegion -> sourceRegion!!.height()
            swapped -> effectiveW
            else -> effectiveH
        }
        if (rawW <= 0 || rawH <= 0) return Rect(0, 0, 0, 0)

        val u0: Int
        val u1: Int
        val v0: Int
        val v1: Int
        when (rot) {
            90 -> {
                u0 = mapSpan(ct, effectiveH, rawW)
                u1 = mapSpan(cb, effectiveH, rawW)
                v0 = mapSpan(effectiveW - cr, effectiveW, rawH)
                v1 = mapSpan(effectiveW - cl, effectiveW, rawH)
            }
            180 -> {
                u0 = mapSpan(effectiveW - cr, effectiveW, rawW)
                u1 = mapSpan(effectiveW - cl, effectiveW, rawW)
                v0 = mapSpan(effectiveH - cb, effectiveH, rawH)
                v1 = mapSpan(effectiveH - ct, effectiveH, rawH)
            }
            270 -> {
                u0 = mapSpan(effectiveH - cb, effectiveH, rawW)
                u1 = mapSpan(effectiveH - ct, effectiveH, rawW)
                v0 = mapSpan(cl, effectiveW, rawH)
                v1 = mapSpan(cr, effectiveW, rawH)
            }
            else -> {
                u0 = mapSpan(cl, effectiveW, rawW)
                u1 = mapSpan(cr, effectiveW, rawW)
                v0 = mapSpan(ct, effectiveH, rawH)
                v1 = mapSpan(cb, effectiveH, rawH)
            }
        }

        val leftLocal = u0.coerceIn(0, rawW - 1)
        val topLocal = v0.coerceIn(0, rawH - 1)
        val rightLocal = max(leftLocal + 1, u1.coerceIn(0, rawW))
        val bottomLocal = max(topLocal + 1, v1.coerceIn(0, rawH))
        return Rect(
            originX + leftLocal,
            originY + topLocal,
            originX + rightLocal,
            originY + bottomLocal,
        )
    }

    /**
     * Forward counterpart to [effectiveCropToDecoderRegion]: maps a rectangle in unrotated
     * decoder raw coordinates into effective logical page coordinates `[0, effectiveW] x [0, effectiveH]`.
     */
    fun decoderRegionToEffectiveRect(
        decoderRegion: Rect,
        sourceRegion: Rect?,
        effectiveW: Int,
        effectiveH: Int,
        rotation: Int,
    ): Rect {
        if (effectiveW <= 0 || effectiveH <= 0) return Rect(0, 0, 0, 0)
        val rot = normalizeRotation(rotation)
        val swapped = rot == 90 || rot == 270
        val hasSourceRegion = sourceRegion != null && !sourceRegion.isEmpty
        val originX = if (hasSourceRegion) sourceRegion!!.left else 0
        val originY = if (hasSourceRegion) sourceRegion!!.top else 0
        val rawW = when {
            hasSourceRegion -> sourceRegion!!.width()
            swapped -> effectiveH
            else -> effectiveW
        }
        val rawH = when {
            hasSourceRegion -> sourceRegion!!.height()
            swapped -> effectiveW
            else -> effectiveH
        }
        if (rawW <= 0 || rawH <= 0) return Rect(0, 0, 0, 0)

        val u0 = (decoderRegion.left - originX).coerceIn(0, rawW)
        val v0 = (decoderRegion.top - originY).coerceIn(0, rawH)
        val u1 = (decoderRegion.right - originX).coerceIn(u0, rawW)
        val v1 = (decoderRegion.bottom - originY).coerceIn(v0, rawH)
        if (u1 <= u0 || v1 <= v0) return Rect(0, 0, 0, 0)

        val ex0: Int
        val ex1: Int
        val ey0: Int
        val ey1: Int
        when (rot) {
            90 -> {
                ex0 = mapSpan(rawH - v1, rawH, effectiveW)
                ex1 = mapSpan(rawH - v0, rawH, effectiveW)
                ey0 = mapSpan(u0, rawW, effectiveH)
                ey1 = mapSpan(u1, rawW, effectiveH)
            }
            180 -> {
                ex0 = mapSpan(rawW - u1, rawW, effectiveW)
                ex1 = mapSpan(rawW - u0, rawW, effectiveW)
                ey0 = mapSpan(rawH - v1, rawH, effectiveH)
                ey1 = mapSpan(rawH - v0, rawH, effectiveH)
            }
            270 -> {
                ex0 = mapSpan(v0, rawH, effectiveW)
                ex1 = mapSpan(v1, rawH, effectiveW)
                ey0 = mapSpan(rawW - u1, rawW, effectiveH)
                ey1 = mapSpan(rawW - u0, rawW, effectiveH)
            }
            else -> {
                ex0 = mapSpan(u0, rawW, effectiveW)
                ex1 = mapSpan(u1, rawW, effectiveW)
                ey0 = mapSpan(v0, rawH, effectiveH)
                ey1 = mapSpan(v1, rawH, effectiveH)
            }
        }

        val left = ex0.coerceIn(0, effectiveW - 1)
        val top = ey0.coerceIn(0, effectiveH - 1)
        val right = max(left + 1, ex1.coerceIn(0, effectiveW))
        val bottom = max(top + 1, ey1.coerceIn(0, effectiveH))
        return Rect(left, top, right, bottom)
    }

    /**
     * Maps a viewport-space point (px) into effective logical page coordinates, or `null`
     * if outside the rendered page content box.
     */
    fun viewportToEffective(
        viewX: Float,
        viewY: Float,
        contentRectPx: RectF,
        effectiveW: Int,
        effectiveH: Int,
    ): PointF? {
        if (effectiveW <= 0 || effectiveH <= 0 || contentRectPx.width() <= 0f || contentRectPx.height() <= 0f) {
            return null
        }
        val ex = (viewX - contentRectPx.left) * effectiveW / contentRectPx.width()
        val ey = (viewY - contentRectPx.top) * effectiveH / contentRectPx.height()
        if (!ex.isFinite() || !ey.isFinite()) return null
        if (ex < 0f || ey < 0f || ex > effectiveW || ey > effectiveH) return null
        return PointF(ex, ey)
    }

    /**
     * Maps a [BubbleCandidate] in effective logical coordinates into viewport-space dp.
     */
    fun effectiveBubbleToViewportDp(
        bubble: BubbleCandidate,
        contentRectPx: RectF,
        effectiveW: Int,
        effectiveH: Int,
        density: Float,
    ): RectF = effectiveRectToViewportDp(
        rect = RectF(bubble.x, bubble.y, bubble.x + bubble.width, bubble.y + bubble.height),
        contentRectPx = contentRectPx,
        effectiveW = effectiveW,
        effectiveH = effectiveH,
        density = density,
    )

    /**
     * Maps an arbitrary effective-page [RectF] (e.g., neural/classic tight mask box `R_tight`)
     * into viewport-space dp.
     */
    fun effectiveRectToViewportDp(
        rect: RectF,
        contentRectPx: RectF,
        effectiveW: Int,
        effectiveH: Int,
        density: Float,
    ): RectF {
        val d = density.takeIf { it.isFinite() && it > 0f } ?: 1f
        if (effectiveW <= 0 || effectiveH <= 0 || contentRectPx.width() <= 0f || contentRectPx.height() <= 0f) {
            return RectF()
        }
        val sx = contentRectPx.width() / effectiveW
        val sy = contentRectPx.height() / effectiveH
        return RectF(
            (contentRectPx.left + rect.left * sx) / d,
            (contentRectPx.top + rect.top * sy) / d,
            (contentRectPx.left + rect.right * sx) / d,
            (contentRectPx.top + rect.bottom * sy) / d,
        )
    }

    /**
     * Returns `true` when [bubble] exceeds Stage-2 oversized thresholds (`longSide > 0.72 * pageMinSide`
     * or `area > 28%` of page area), 1:1 aligned with Web `NaturalBubbleStickerEngine.ts`.
     */
    fun isOversizedBubble(
        bubble: BubbleCandidate,
        effectiveW: Int,
        effectiveH: Int,
    ): Boolean {
        if (effectiveW <= 0 || effectiveH <= 0) return false
        val pageMinSide = min(effectiveW, effectiveH).toFloat()
        val pageArea = effectiveW.toFloat() * effectiveH.toFloat()
        val bw = max(0f, bubble.width)
        val bh = max(0f, bubble.height)
        return max(bw, bh) > 0.72f * pageMinSide || (bw * bh) > 0.28f * pageArea
    }

    /**
     * Computes the Stage-2 sticker seed point in effective page coordinates, 1:1 aligned with
     * Web `NaturalBubbleStickerEngine.ts#computeNaturalStickerRoi`:
     * - Non-oversized bubble interior tap: gentle inward pull `0.70 * tap + 0.30 * bubbleCenter`.
     * - Oversized bubble OR tap within `margin = max(16f, min(w, h) * 0.20f)` outside [bubble]:
     *   preserves the raw ([tapX], [tapY]) point.
     * - Far outside [bubble] (or non-finite tap): falls back to `(bubble.centerX, bubble.centerY)`.
     */
    fun computeStickerSeed(
        bubble: BubbleCandidate,
        tapX: Float,
        tapY: Float,
        effectiveW: Int,
        effectiveH: Int,
    ): PointF {
        if (!tapX.isFinite() || !tapY.isFinite()) {
            return PointF(bubble.centerX, bubble.centerY)
        }
        val isGiant = isOversizedBubble(bubble, effectiveW, effectiveH)
        if (!isGiant && bubble.contains(tapX, tapY)) {
            return PointF(
                0.70f * tapX + 0.30f * bubble.centerX,
                0.70f * tapY + 0.30f * bubble.centerY,
            )
        }
        val margin = max(16f, min(bubble.width, bubble.height) * 0.20f)
        val nearBubble = tapX >= bubble.x - margin &&
            tapX <= bubble.x + bubble.width + margin &&
            tapY >= bubble.y - margin &&
            tapY <= bubble.y + bubble.height + margin
        return if (isGiant || nearBubble) {
            PointF(tapX, tapY)
        } else {
            PointF(bubble.centerX, bubble.centerY)
        }
    }

    /**
     * Computes square adaptive ROI `R_roi` in effective page coordinates centered on [bubble]
     * (`span = max(bw, bh) * 1.48`), matching the BubbleMicroUNet v2.2 training framing.
     *
     * Stage-2 (R2/R3) oversized box protection: when Stage-1 produces a giant candidate (long side
     * `> 0.72 * pageMinSide` or area `> 28%` of page area, e.g. cross-panel false merge), caps
     * `roiSpan` to `0.74 * pageMinSide` and pulls the ROI center toward ([tapX], [tapY]) with
     * `0.55` weight (`0.45 * bubbleCenter + 0.55 * tap`).
     *
     * Note: `R_roi` may extend beyond `[0, effectiveW] x [0, effectiveH]`; out-of-bounds pixels
     * must be padded with pure white paper (255, 255, 255) rather than stretched.
     */
    fun computeAdaptiveStickerRoi(
        bubble: BubbleCandidate,
        effectiveW: Int,
        effectiveH: Int,
        scaleMul: Float = 1.48f,
        tapX: Float = Float.NaN,
        tapY: Float = Float.NaN,
    ): RectF {
        val bw = max(16f, bubble.width)
        val bh = max(16f, bubble.height)
        val effWf = max(1f, effectiveW.toFloat())
        val effHf = max(1f, effectiveH.toFloat())
        val pageMinSide = max(64f, min(effectiveW, effectiveH).toFloat())
        val maxPageSpan = max(64f, max(effectiveW, effectiveH).toFloat())

        var span = (max(bw, bh) * scaleMul).coerceIn(48f, maxPageSpan)
        var cx = bubble.centerX.coerceIn(0f, effWf)
        var cy = bubble.centerY.coerceIn(0f, effHf)

        if (isOversizedBubble(bubble, effectiveW, effectiveH)) {
            val cappedSpan = max(48f, 0.74f * pageMinSide)
            span = min(span, cappedSpan)
            if (tapX.isFinite() && tapY.isFinite()) {
                val clampedTapX = tapX.coerceIn(0f, effWf)
                val clampedTapY = tapY.coerceIn(0f, effHf)
                cx = cx * 0.45f + clampedTapX * 0.55f
                cy = cy * 0.45f + clampedTapY * 0.55f
            }
        }

        val half = span * 0.5f
        return RectF(cx - half, cy - half, cx + half, cy + half)
    }

    /**
     * Unified 384px (or active model grid) tap-centered local neural fallback ROI,
     * 1:1 aligned with Web `BubbleGeometry.ts#computeTapCenteredLocalRoi`:
     * `span = clamp(round(0.45 * min(effectiveW, effectiveH)), min(192, maxSide), min(768, maxSide))`,
     * centered directly on `(tapX, tapY)` so the tap lands dead-center on the neural grid.
     */
    fun computeTapCenteredFallbackRoi(
        tapX: Float,
        tapY: Float,
        effectiveW: Int,
        effectiveH: Int,
    ): RectF? {
        if (effectiveW <= 0 || effectiveH <= 0 || !tapX.isFinite() || !tapY.isFinite()) {
            return null
        }
        val effWf = effectiveW.toFloat()
        val effHf = effectiveH.toFloat()
        val pageMinSide = min(effectiveW, effectiveH).toFloat()
        val pageMaxSide = max(64f, max(effectiveW, effectiveH).toFloat())
        val minSpan = min(192f, pageMaxSide)
        val maxSpan = min(768f, pageMaxSide)
        val span = floor(0.45 * pageMinSide + 0.5).toFloat().coerceIn(minSpan, maxSpan)
        val cx = tapX.coerceIn(0f, effWf)
        val cy = tapY.coerceIn(0f, effHf)
        val half = span * 0.5f
        return RectF(cx - half, cy - half, cx + half, cy + half)
    }

    /**
     * Builds a clamped synthetic seed candidate around `(tapX, tapY)` solely for passing into
     * `openPopup(..., forceTapCenteredRoi = true, requireMicroUNet = true)` before replacing it
     * with the Stage-3 neural `tightEffective` bounds.
     */
    fun buildTapCenteredSyntheticCandidate(
        tapX: Float,
        tapY: Float,
        roiSpan: Float,
        effectiveW: Int,
        effectiveH: Int,
    ): BubbleCandidate? {
        if (effectiveW <= 0 || effectiveH <= 0 || !tapX.isFinite() || !tapY.isFinite() || !roiSpan.isFinite() || roiSpan <= 0f) {
            return null
        }
        val effWf = effectiveW.toFloat()
        val effHf = effectiveH.toFloat()
        val half = roiSpan * 0.25f
        val left = (tapX - half).coerceIn(0f, effWf)
        val top = (tapY - half).coerceIn(0f, effHf)
        val right = (tapX + half).coerceIn(left, effWf)
        val bottom = (tapY + half).coerceIn(top, effHf)
        val w = right - left
        val h = bottom - top
        if (w <= 0f || h <= 0f) return null
        return BubbleCandidate(
            x = left,
            y = top,
            width = w,
            height = h,
            score = 0.50f,
            kind = BubbleKind.NORMAL_LIGHT,
        )
    }

    /**
     * Stage-2 (R6) anchored inner-wall hit expansion: when a mask on grid `[0, modelSize)` touches
     * any inner wall (`minX <= wallMargin`, `maxX >= modelSize - 1 - wallMargin`, etc., where
     * `wallMargin = floor(3 * modelSize / 256 + 0.5)`, i.e. `3@256`, `4@320`, `5@384`) that is NOT
     * flush with a real physical page edge:
     * - Single-wall hit on an axis: anchors the non-hit mask edge at `maskEdge ± 0.14 * oldSpan`
     *   and expands `1.42x` (when neither axis is dual-wall).
     * - Opposite dual-wall hit on the same axis (`(hitLeft && hitRight)` or `(hitTop && hitBottom)`):
     *   expands `1.52x` and pulls that axis's center `40%` toward [bubbleCenterX]/[bubbleCenterY]
     *   (`0.60 * roiCenter + 0.40 * bubbleCenter`, preserving `roiCenter` if not supplied); any
     *   other axis with a single-wall hit still anchors its non-hit mask edge at `± 0.14 * oldSpan`.
     *
     * Returns `null` when no non-physical-edge wall was hit or no meaningful expansion/recenter is possible.
     */
    fun computeExpandedRoiOnWallHit(
        roiEffective: RectF,
        minX: Int,
        minY: Int,
        maxX: Int,
        maxY: Int,
        effectiveW: Int,
        effectiveH: Int,
        bubbleCenterX: Float = Float.NaN,
        bubbleCenterY: Float = Float.NaN,
        modelSize: Int = BubbleDetectorNative.MASK_SIDE,
    ): RectF? {
        if (effectiveW <= 0 || effectiveH <= 0) return null
        val oldSpan = max(roiEffective.width(), roiEffective.height())
        if (!oldSpan.isFinite() || oldSpan <= 0f) return null

        val safeModelSize = if (modelSize > 0) modelSize else BubbleDetectorNative.MASK_SIDE
        val wallMargin = floor(3.0 * safeModelSize / 256.0 + 0.5).toInt()
        val effWf = effectiveW.toFloat()
        val effHf = effectiveH.toFloat()
        val pageEdgeEps = max(4f, 0.015f * min(effectiveW, effectiveH).toFloat())
        val hitLeft = minX <= wallMargin && roiEffective.left > pageEdgeEps
        val hitRight = maxX >= safeModelSize - 1 - wallMargin && roiEffective.right < effWf - pageEdgeEps
        val hitTop = minY <= wallMargin && roiEffective.top > pageEdgeEps
        val hitBottom = maxY >= safeModelSize - 1 - wallMargin && roiEffective.bottom < effHf - pageEdgeEps

        if (!hitLeft && !hitRight && !hitTop && !hitBottom) return null

        val dualX = hitLeft && hitRight
        val dualY = hitTop && hitBottom
        val expandMul = if (dualX || dualY) 1.52f else 1.42f
        val maxPageSpan = max(64f, max(effectiveW, effectiveH).toFloat())
        val newSpan = (oldSpan * expandMul).coerceIn(oldSpan, maxPageSpan)
        val half = newSpan * 0.5f

        val roiCx = roiEffective.centerX()
        val roiCy = roiEffective.centerY()
        val scaleX = roiEffective.width() / safeModelSize.toFloat()
        val scaleY = roiEffective.height() / safeModelSize.toFloat()

        val targetCx = when {
            dualX -> if (bubbleCenterX.isFinite()) {
                0.60f * roiCx + 0.40f * bubbleCenterX.coerceIn(0f, effWf)
            } else {
                roiCx
            }
            hitLeft -> {
                val maskRightEff = roiEffective.left + maxX * scaleX
                (maskRightEff + 0.14f * oldSpan) - half
            }
            hitRight -> {
                val maskLeftEff = roiEffective.left + minX * scaleX
                (maskLeftEff - 0.14f * oldSpan) + half
            }
            else -> roiCx
        }
        val targetCy = when {
            dualY -> if (bubbleCenterY.isFinite()) {
                0.60f * roiCy + 0.40f * bubbleCenterY.coerceIn(0f, effHf)
            } else {
                roiCy
            }
            hitTop -> {
                val maskBottomEff = roiEffective.top + maxY * scaleY
                (maskBottomEff + 0.14f * oldSpan) - half
            }
            hitBottom -> {
                val maskTopEff = roiEffective.top + minY * scaleY
                (maskTopEff - 0.14f * oldSpan) + half
            }
            else -> roiCy
        }

        val newCx = targetCx.coerceIn(0f, effWf)
        val newCy = targetCy.coerceIn(0f, effHf)
        if (newSpan <= oldSpan + 1f && abs(newCx - roiCx) < 1e-3f && abs(newCy - roiCy) < 1e-3f) {
            return null
        }

        return RectF(newCx - half, newCy - half, newCx + half, newCy + half)
    }

    /**
     * Computes in-place die-cut bubble sticker scale and minimal-shift clamped center
     * starting from the tight effective bubble rect `tightRectDp` (origin panel center).
     *
     * - Default magnification (`zoom <= 0f`) uses `1.95x`; double-tap toggles `1.95x <-> 2.5x`.
     * - Target size is strictly clamped inside the safe-area viewport (minus cutouts & margins)
     *   so oversized bubbles never blow out of bounds.
     * - `(clampedCenterXDp, clampedCenterYDp)` equals `(originCenterXDp, originCenterYDp)`
     *   whenever the magnified sticker already fits in place, and shifts by the exact minimum
     *   offset required near viewport/notch edges.
     */
    fun computeInPlaceStickerPlacement(
        tightRectDp: RectF,
        viewportWidthDp: Float,
        viewportHeightDp: Float,
        insetsDp: BubblePopupInsets = BubblePopupInsets.ZERO,
        marginDp: Float = DEFAULT_MARGIN_DP,
        zoom: Float = ReaderBubbleConfig.AUTO_ZOOM,
        density: Float = 1f,
        einkMode: Boolean = false,
        padDpAtTarget: Float = if (einkMode) DEFAULT_STICKER_PAD_EINK_DP else DEFAULT_STICKER_PAD_COLOR_DP,
        maxCanvasLongSidePx: Int = MAX_CANVAS_LONG_SIDE_PX,
        maxCanvasPixels: Int = MAX_CANVAS_PIXELS,
    ): InPlaceStickerPlacement {
        val insets = insetsDp.normalized()
        val margin = max(0f, marginDp)
        val safeLeft = insets.left + margin
        val safeRight = max(safeLeft + 1f, viewportWidthDp - insets.right - margin)
        val safeTop = insets.top + margin
        val safeBottom = max(safeTop + 1f, viewportHeightDp - insets.bottom - margin)
        val safeW = max(1f, safeRight - safeLeft)
        val safeH = max(1f, safeBottom - safeTop)

        val originW = max(1f, tightRectDp.width())
        val originH = max(1f, tightRectDp.height())
        val originCenterX = if (tightRectDp.centerX().isFinite()) tightRectDp.centerX() else (safeLeft + safeRight) * 0.5f
        val originCenterY = if (tightRectDp.centerY().isFinite()) tightRectDp.centerY() else (safeTop + safeBottom) * 0.5f

        val requestedZoom = if (!zoom.isFinite() || zoom <= 0f) {
            DEFAULT_STICKER_ZOOM
        } else {
            zoom.coerceIn(ReaderBubbleConfig.MIN_ZOOM, ReaderBubbleConfig.MAX_ZOOM)
        }

        // Clamp against safe viewport so the visible tight bubble always fits cleanly inside safe bounds.
        val fitScale = min(safeW / originW, safeH / originH)
        var effectiveScale = min(requestedZoom, fitScale)
        if (!effectiveScale.isFinite() || effectiveScale <= 0f) {
            effectiveScale = min(1f, fitScale).coerceAtLeast(0.05f)
        }

        val targetW = max(1f, originW * effectiveScale)
        val targetH = max(1f, originH * effectiveScale)

        val halfW = targetW * 0.5f
        val halfH = targetH * 0.5f
        val clampedCenterX = if (targetW >= safeW) {
            (safeLeft + safeRight) * 0.5f
        } else {
            originCenterX.coerceIn(safeLeft + halfW, safeRight - halfW)
        }
        val clampedCenterY = if (targetH >= safeH) {
            (safeTop + safeBottom) * 0.5f
        } else {
            originCenterY.coerceIn(safeTop + halfH, safeBottom - halfH)
        }

        val padDp = max(4f, padDpAtTarget).coerceAtMost(min(safeW, safeH) * 0.25f)
        val canvasWidthDp = targetW + 2f * padDp
        val canvasHeightDp = targetH + 2f * padDp

        val dpr = (if (density.isFinite()) density else 1f).coerceIn(1f, 3f)
        val maxLongSide = max(8, maxCanvasLongSidePx)
        val maxPixels = max(64, maxCanvasPixels).toLong()

        var canvasW = max(8, (canvasWidthDp * dpr).roundToInt())
        var canvasH = max(8, (canvasHeightDp * dpr).roundToInt())
        val longSide = max(canvasW, canvasH)
        val longSideLimit = if (longSide > maxLongSide) maxLongSide.toDouble() / longSide else 1.0
        val pixelCount = canvasW.toLong() * canvasH.toLong()
        val pixelLimit = if (pixelCount > maxPixels) {
            sqrt(maxPixels.toDouble() / max(1L, pixelCount))
        } else {
            1.0
        }
        val canvasScale = min(1.0, min(longSideLimit, pixelLimit))
        if (canvasScale < 1.0) {
            canvasW = max(8, floor(canvasW * canvasScale).toInt())
            canvasH = max(8, floor(canvasH * canvasScale).toInt())
        }
        val maxSafePadPx = max(2, min(canvasW, canvasH) / 4)
        val padPx = (padDp * dpr * canvasScale).roundToInt().coerceIn(2, maxSafePadPx)

        return InPlaceStickerPlacement(
            originCenterXDp = originCenterX,
            originCenterYDp = originCenterY,
            clampedCenterXDp = clampedCenterX,
            clampedCenterYDp = clampedCenterY,
            originWidthDp = originW,
            originHeightDp = originH,
            targetWidthDp = targetW,
            targetHeightDp = targetH,
            canvasWidthDp = canvasWidthDp,
            canvasHeightDp = canvasHeightDp,
            canvasWidthPx = canvasW,
            canvasHeightPx = canvasH,
            padPx = padPx,
            padDp = padDp,
            scale = effectiveScale,
            density = dpr,
        )
    }

    /**
     * Converts a physical finger border tolerance in dp (default `6dp`) to effective logical pixels.
     */
    fun toleranceDpToEffectivePx(
        toleranceDp: Float,
        contentRectPx: RectF,
        effectiveW: Int,
        effectiveH: Int,
        density: Float,
    ): Float {
        if (effectiveW <= 0 || effectiveH <= 0 || contentRectPx.width() <= 0f || contentRectPx.height() <= 0f) {
            return max(0f, toleranceDp)
        }
        val d = density.takeIf { it.isFinite() && it > 0f } ?: 1f
        val renderedScale = min(contentRectPx.width() / effectiveW, contentRectPx.height() / effectiveH)
            .coerceAtLeast(0.01f)
        return (max(0f, toleranceDp) * d) / renderedScale
    }

    /**
     * Computes a padded crop [Rect] in effective page pixels around [bubble], aligned with
     * `web/reader/host/BubbleGeometry.ts#computeCropRect` (`18%` for dark bubbles, `14%` otherwise).
     */
    fun computeBubbleCropRect(
        bubble: BubbleCandidate,
        effectiveW: Int,
        effectiveH: Int,
        paddingRatio: Float = if (bubble.kind == BubbleKind.INVERTED_DARK) 0.18f else 0.14f,
    ): Rect? {
        if (effectiveW <= 0 || effectiveH <= 0) return null
        val x0 = bubble.x.coerceIn(0f, effectiveW.toFloat())
        val y0 = bubble.y.coerceIn(0f, effectiveH.toFloat())
        val x1 = (bubble.x + bubble.width).coerceIn(x0, effectiveW.toFloat())
        val y1 = (bubble.y + bubble.height).coerceIn(y0, effectiveH.toFloat())
        val w = x1 - x0
        val h = y1 - y0
        if (w <= 0f || h <= 0f) return null

        val maxPad = max(8, min(36, (min(effectiveW, effectiveH) * 0.08f).roundToInt()))
        val padding = (max(w, h) * paddingRatio).roundToInt().coerceIn(8, maxPad)
        val left = floor(x0 - padding).toInt().coerceIn(0, effectiveW - 1)
        val top = floor(y0 - padding).toInt().coerceIn(0, effectiveH - 1)
        val right = max(left + 1, ceil(x1 + padding).toInt().coerceIn(0, effectiveW))
        val bottom = max(top + 1, ceil(y1 + padding).toInt().coerceIn(0, effectiveH))
        return Rect(left, top, right, bottom)
    }

    /**
     * Maps an effective-space crop rectangle into a (possibly downsampled) displayed bitmap's
     * pixel bounds `[0, bitmapW] x [0, bitmapH]`.
     */
    fun effectiveRectToBitmapRect(
        crop: Rect,
        effectiveW: Int,
        effectiveH: Int,
        bitmapW: Int,
        bitmapH: Int,
    ): Rect {
        if (effectiveW <= 0 || effectiveH <= 0 || bitmapW <= 0 || bitmapH <= 0) {
            return Rect(0, 0, 0, 0)
        }
        val left = floor(crop.left.toDouble() * bitmapW / effectiveW).toInt().coerceIn(0, bitmapW - 1)
        val top = floor(crop.top.toDouble() * bitmapH / effectiveH).toInt().coerceIn(0, bitmapH - 1)
        val right = max(left + 1, ceil(crop.right.toDouble() * bitmapW / effectiveW).toInt().coerceIn(0, bitmapW))
        val bottom = max(top + 1, ceil(crop.bottom.toDouble() * bitmapH / effectiveH).toInt().coerceIn(0, bitmapH))
        return Rect(left, top, right, bottom)
    }

    /**
     * Computes the physical page's valid pixel bounds `[left, right) x [top, bottom)` inside a
     * rendered canvas of size `canvasW x canvasH` covering [canvasRectEffective] in effective page
     * coordinates `[0, effectiveW] x [0, effectiveH]`.
     *
     * When [canvasRectEffective] lies completely inside the physical page, returns
     * `Rect(0, 0, canvasW, canvasH)`. Out-of-page padded margins are excluded so neither Stage-3
     * U-Net/classic kernels nor Stage-4 Guided Filter bleed off-page white padding back in.
     */
    fun computeValidRectInCanvas(
        canvasRectEffective: RectF,
        effectiveW: Int,
        effectiveH: Int,
        canvasW: Int,
        canvasH: Int,
    ): Rect {
        val leftD = canvasRectEffective.left.toDouble()
        val topD = canvasRectEffective.top.toDouble()
        val rightD = canvasRectEffective.right.toDouble()
        val bottomD = canvasRectEffective.bottom.toDouble()
        val rwD = rightD - leftD
        val rhD = bottomD - topD
        if (effectiveW <= 0 || effectiveH <= 0 || canvasW <= 0 || canvasH <= 0 ||
            !leftD.isFinite() || !topD.isFinite() || !rightD.isFinite() || !bottomD.isFinite() ||
            !rwD.isFinite() || !rhD.isFinite() || rwD <= 0.0 || rhD <= 0.0
        ) {
            return Rect(0, 0, 0, 0)
        }
        val pageLeft = max(0.0, leftD)
        val pageTop = max(0.0, topD)
        val pageRight = min(effectiveW.toDouble(), rightD)
        val pageBottom = min(effectiveH.toDouble(), bottomD)
        if (pageRight <= pageLeft || pageBottom <= pageTop) {
            return Rect(0, 0, 0, 0)
        }
        // Mirror Web `computeModelValidPageBounds` 1:1: `floor(v + 0.5)` half-up rounding,
        // `[0, size]` clamping, and a minimum 1px valid span whenever page and canvas overlap. INVARIANT(§6.11)
        var validX0 = floor(((pageLeft - leftD) / rwD) * canvasW.toDouble() + 0.5)
            .toInt()
            .coerceIn(0, canvasW)
        var validY0 = floor(((pageTop - topD) / rhD) * canvasH.toDouble() + 0.5)
            .toInt()
            .coerceIn(0, canvasH)
        var validX1 = floor(((pageRight - leftD) / rwD) * canvasW.toDouble() + 0.5)
            .toInt()
            .coerceIn(validX0, canvasW)
        var validY1 = floor(((pageBottom - topD) / rhD) * canvasH.toDouble() + 0.5)
            .toInt()
            .coerceIn(validY0, canvasH)
        if (validX1 <= validX0) {
            if (validX0 < canvasW) validX1 = validX0 + 1 else validX0 = max(0, canvasW - 1)
        }
        if (validY1 <= validY0) {
            if (validY0 < canvasH) validY1 = validY0 + 1 else validY0 = max(0, canvasH - 1)
        }
        return Rect(validX0, validY0, validX1, validY1)
    }

    /**
     * Computes the physical page's valid pixel bounds `[left, right) x [top, bottom)` in the
     * `modelSize x modelSize` adaptive ROI mask space (`[0, 0, modelSize, modelSize]` when [roiRect]
     * does not exceed `[0, effectiveW] x [0, effectiveH]`).
     */
    fun computeValidMaskBounds(
        roiRect: RectF,
        effectiveW: Int,
        effectiveH: Int,
        modelSize: Int = BubbleDetectorNative.MASK_SIDE,
    ): Rect {
        val side = if (modelSize > 0) modelSize else BubbleDetectorNative.MASK_SIDE
        return computeValidRectInCanvas(
            canvasRectEffective = roiRect,
            effectiveW = effectiveW,
            effectiveH = effectiveH,
            canvasW = side,
            canvasH = side,
        )
    }

    /**
     * Backward-compatible 256x256 wrapper delegating to [computeValidMaskBounds].
     */
    fun computeValidMaskBounds256(
        roiRect: RectF,
        effectiveW: Int,
        effectiveH: Int,
    ): Rect = computeValidMaskBounds(
        roiRect = roiRect,
        effectiveW = effectiveW,
        effectiveH = effectiveH,
        modelSize = BubbleDetectorNative.MASK_SIDE,
    )

    /**
     * Computes an edge-clamped local search ROI in bitmap pixel coordinates without truncating
     * the window width near page edges (mirrors `computeLocalBubbleBounds` in C++ / web).
     */
    fun computeLocalSearchRoi(
        tapEffectiveX: Float,
        tapEffectiveY: Float,
        effectiveW: Int,
        effectiveH: Int,
        bitmapW: Int,
        bitmapH: Int,
        minRadius: Int = 280,
        maxRadius: Int = 720,
        ratio: Float = 0.65f,
    ): Rect? {
        if (effectiveW <= 0 || effectiveH <= 0 || bitmapW <= 0 || bitmapH <= 0) return null
        val bx = (tapEffectiveX * bitmapW / effectiveW).coerceIn(0f, bitmapW.toFloat())
        val by = (tapEffectiveY * bitmapH / effectiveH).coerceIn(0f, bitmapH.toFloat())
        val radius = (ratio * min(bitmapW, bitmapH)).roundToInt().coerceIn(minRadius, maxRadius)
        val sw = min(bitmapW, radius * 2)
        val sh = min(bitmapH, radius * 2)
        val sx = floor(bx - sw / 2f).toInt().coerceIn(0, max(0, bitmapW - sw))
        val sy = floor(by - sh / 2f).toInt().coerceIn(0, max(0, bitmapH - sh))
        if (sw <= 0 || sh <= 0) return null
        return Rect(sx, sy, sx + sw, sy + sh)
    }

    /**
     * Hit-tests ([px], [py]) against [bubbles] strictly using shortest Euclidean distance to
     * rectangle borders (NEVER center distance).
     *
     * Priority:
     * 1. Any bubble containing ([px], [py]) (`borderDistanceTo <= 0f`), choosing the smallest-area
     *    inner bubble first (ties broken by higher score).
     * 2. Otherwise the nearest bubble with `borderDistanceTo <= tolerancePx` (ties broken by
     *    smaller area, then higher score).
     */
    fun findBubbleAt(
        bubbles: List<BubbleCandidate>,
        px: Float,
        py: Float,
        tolerancePx: Float,
    ): BubbleCandidate? {
        if (bubbles.isEmpty() || !px.isFinite() || !py.isFinite()) return null
        val tol = if (tolerancePx.isFinite()) max(0f, tolerancePx) else 0f

        var bestInside: BubbleCandidate? = null
        var bestInsideArea = Float.POSITIVE_INFINITY
        var bestOutside: BubbleCandidate? = null
        var bestOutsideDist = Float.POSITIVE_INFINITY

        for (bubble in bubbles) {
            val dist = bubble.borderDistanceTo(px, py)
            if (dist <= 0f) {
                val area = bubble.area
                if (bestInside == null ||
                    area < bestInsideArea - 1e-3f ||
                    (kotlin.math.abs(area - bestInsideArea) <= 1e-3f && bubble.score > bestInside.score)
                ) {
                    bestInside = bubble
                    bestInsideArea = area
                }
            } else if (bestInside == null && dist <= tol) {
                if (bestOutside == null ||
                    dist < bestOutsideDist - 1e-3f ||
                    (kotlin.math.abs(dist - bestOutsideDist) <= 1e-3f && bubble.area < bestOutside.area)
                ) {
                    bestOutside = bubble
                    bestOutsideDist = dist
                }
            }
        }
        return bestInside ?: bestOutside
    }

    /**
     * Computes magnifier card size and capped canvas pixel dimensions.
     *
     * Aligned 1:1 with `web/reader/host/BubbleGeometry.ts#computePopupScale`:
     * - Automatic zoom uses `0.65 * min(viewportW / contentW, viewportH / contentH)` clamped to
     *   `[1.5, 3.0]` and rounded to 2 decimal places (`1.95x` at 3:1 viewport-to-bubble ratio).
     * - Tiny bubbles widen only `cardWidthDp` up to `minCardWidthDp` (`176dp`) without stretching
     *   `contentWidthDp` / `contentHeightDp`.
     * - Canvas pixel memory is hard-capped to long side `<= 1024px` and pixels `<= 786,432`.
     */
    fun computeBubblePopupScale(input: BubblePopupScaleInput): BubblePopupScaleResult {
        val padding = max(0f, input.paddingDp)
        val minCardWidth = max(0f, input.minCardWidthDp)
        val footerHeight = max(0f, input.footerHeightDp)
        val insets = input.insetsDp.normalized()
        val margin = max(0f, input.marginDp)

        val availW = max(1f, input.viewportWidthDp - insets.left - insets.right - margin * 2f)
        val availH = max(1f, input.viewportHeightDp - insets.top - insets.bottom - margin * 2f)
        val innerAvailW = max(1f, availW - 2f * padding)
        val innerAvailH = max(1f, availH - 2f * padding - footerHeight)

        val safeContentScale = if (input.contentScale.isFinite()) max(0.01f, input.contentScale) else 1f
        val contentW = max(1f, input.cropWidth * safeContentScale).toDouble()
        val contentH = max(1f, input.cropHeight * safeContentScale).toDouble()
        val fitScale = min(innerAvailW / contentW, innerAvailH / contentH)

        val requested = if (!input.zoom.isFinite() || input.zoom <= 0f) {
            val ratio = min(input.viewportWidthDp / contentW, input.viewportHeightDp / contentH)
            val clamped = (AUTO_ZOOM_MULTIPLIER * ratio).coerceIn(MIN_ZOOM, MAX_ZOOM)
            (clamped * 100.0).roundToInt() / 100.0
        } else {
            input.zoom.toDouble().coerceIn(MIN_ZOOM, MAX_ZOOM)
        }

        val safeRequested = if (requested.isFinite() && requested > 0.0) requested else MIN_ZOOM
        var scale = min(safeRequested, fitScale)
        if (fitScale < 1.0) scale = fitScale
        if (!scale.isFinite() || scale <= 0.0) scale = min(1.0, fitScale)

        val scaledContentW = max(1.0, contentW * scale).toFloat()
        val scaledContentH = max(1.0, contentH * scale).toFloat()
        val cardWidth = max(scaledContentW + 2f * padding, min(availW, minCardWidth))
        val cardHeight = scaledContentH + 2f * padding + footerHeight

        val dpr = (if (input.density.isFinite()) input.density else 1f).coerceIn(1f, 3f)
        val maxLongSide = max(1, input.maxCanvasLongSidePx)
        val maxPixels = max(1, input.maxCanvasPixels).toLong()

        var canvasW = max(1, (scaledContentW * dpr).roundToInt())
        var canvasH = max(1, (scaledContentH * dpr).roundToInt())
        val longSide = max(canvasW, canvasH)
        val longSideLimit = if (longSide > maxLongSide) maxLongSide.toDouble() / longSide else 1.0
        val pixelCount = canvasW.toLong() * canvasH.toLong()
        val pixelLimit = if (pixelCount > maxPixels) {
            sqrt(maxPixels.toDouble() / max(1L, pixelCount))
        } else {
            1.0
        }
        val canvasScale = min(1.0, min(longSideLimit, pixelLimit))
        if (canvasScale < 1.0) {
            canvasW = max(1, floor(canvasW * canvasScale).toInt())
            canvasH = max(1, floor(canvasH * canvasScale).toInt())
        }

        return BubblePopupScaleResult(
            contentWidthDp = scaledContentW,
            contentHeightDp = scaledContentH,
            cardWidthDp = cardWidth,
            cardHeightDp = cardHeight,
            canvasWidthPx = canvasW,
            canvasHeightPx = canvasH,
            scale = scale.toFloat(),
            density = dpr,
        )
    }

    /**
     * Convenience overload accepting direct named arguments.
     */
    fun computeBubblePopupScale(
        cropWidth: Float,
        cropHeight: Float,
        contentScale: Float,
        viewportWidthDp: Float,
        viewportHeightDp: Float,
        insetsDp: BubblePopupInsets = BubblePopupInsets.ZERO,
        marginDp: Float = DEFAULT_MARGIN_DP,
        zoom: Float = ReaderBubbleConfig.AUTO_ZOOM,
        paddingDp: Float = DEFAULT_PADDING_DP,
        minCardWidthDp: Float = DEFAULT_MIN_CARD_WIDTH_DP,
        footerHeightDp: Float = DEFAULT_FOOTER_HEIGHT_DP,
        density: Float = 1f,
        maxCanvasLongSidePx: Int = MAX_CANVAS_LONG_SIDE_PX,
        maxCanvasPixels: Int = MAX_CANVAS_PIXELS,
    ): BubblePopupScaleResult = computeBubblePopupScale(
        BubblePopupScaleInput(
            cropWidth = cropWidth,
            cropHeight = cropHeight,
            contentScale = contentScale,
            viewportWidthDp = viewportWidthDp,
            viewportHeightDp = viewportHeightDp,
            insetsDp = insetsDp,
            marginDp = marginDp,
            zoom = zoom,
            paddingDp = paddingDp,
            minCardWidthDp = minCardWidthDp,
            footerHeightDp = footerHeightDp,
            density = density,
            maxCanvasLongSidePx = maxCanvasLongSidePx,
            maxCanvasPixels = maxCanvasPixels,
        ),
    )

    /**
     * Places the magnifier card inside the display-cutout-safe viewport while preferring a side
     * that completely avoids covering [sourceDp] (`ABOVE`, `BELOW`, `LEFT`, `RIGHT`).
     *
     * When none of the 4 sides has room to clear [sourceDp], degrades cleanly to `CENTERED`
     * clamped inside `[leftBound, rightBound - cardWidthDp] x [topBound, bottomBound - cardHeightDp]`
     * so the card never overflows the safe viewport.
     */
    fun chooseBubblePopupPlacement(
        sourceDp: RectF,
        cardWidthDp: Float,
        cardHeightDp: Float,
        viewportWidthDp: Float,
        viewportHeightDp: Float,
        insetsDp: BubblePopupInsets = BubblePopupInsets.ZERO,
        gapDp: Float = DEFAULT_GAP_DP,
        marginDp: Float = DEFAULT_MARGIN_DP,
    ): BubblePopupPlacementResult {
        val insets = insetsDp.normalized()
        val gap = max(0f, gapDp)
        val margin = max(0f, marginDp)

        val leftBound = insets.left + margin
        val rightBound = viewportWidthDp - insets.right - margin
        val topBound = insets.top + margin
        val bottomBound = viewportHeightDp - insets.bottom - margin

        val maxX = max(leftBound, rightBound - cardWidthDp)
        val maxY = max(topBound, bottomBound - cardHeightDp)

        val centerX = sourceDp.centerX()
        val centerY = sourceDp.centerY()

        data class CandidateDir(
            val placement: BubblePopupPlacement,
            val space: Float,
            val dimension: Float,
            val x: Float,
            val y: Float,
        )

        val directions = listOf(
            CandidateDir(
                placement = BubblePopupPlacement.ABOVE,
                space = sourceDp.top - gap - topBound,
                dimension = cardHeightDp,
                x = centerX - cardWidthDp / 2f,
                y = sourceDp.top - gap - cardHeightDp,
            ),
            CandidateDir(
                placement = BubblePopupPlacement.BELOW,
                space = bottomBound - (sourceDp.bottom + gap),
                dimension = cardHeightDp,
                x = centerX - cardWidthDp / 2f,
                y = sourceDp.bottom + gap,
            ),
            CandidateDir(
                placement = BubblePopupPlacement.LEFT,
                space = sourceDp.left - gap - leftBound,
                dimension = cardWidthDp,
                x = sourceDp.left - gap - cardWidthDp,
                y = centerY - cardHeightDp / 2f,
            ),
            CandidateDir(
                placement = BubblePopupPlacement.RIGHT,
                space = rightBound - (sourceDp.right + gap),
                dimension = cardWidthDp,
                x = sourceDp.right + gap,
                y = centerY - cardHeightDp / 2f,
            ),
        )

        val fitting = directions.firstOrNull { it.space >= max(1f, it.dimension) - 1e-3f }
        if (fitting != null) {
            return BubblePopupPlacementResult(
                xDp = fitting.x.coerceIn(leftBound, maxX),
                yDp = fitting.y.coerceIn(topBound, maxY),
                placement = fitting.placement,
                fit = 1f,
            )
        }

        val bestPartialFit = directions.maxOf { (it.space / max(1f, it.dimension)).coerceIn(0f, 1f) }
        val safeW = max(0f, rightBound - leftBound)
        val safeH = max(0f, bottomBound - topBound)
        val centeredX = (leftBound + (safeW - cardWidthDp) / 2f).coerceIn(leftBound, maxX)
        val centeredY = (topBound + (safeH - cardHeightDp) / 2f).coerceIn(topBound, maxY)
        return BubblePopupPlacementResult(
            xDp = centeredX,
            yDp = centeredY,
            placement = BubblePopupPlacement.CENTERED,
            fit = bestPartialFit,
        )
    }

    private fun mapSpan(value: Int, fromSpan: Int, toSpan: Int): Int {
        if (fromSpan == toSpan) return value
        return (value.toDouble() * toSpan / fromSpan).roundToInt()
    }
}
