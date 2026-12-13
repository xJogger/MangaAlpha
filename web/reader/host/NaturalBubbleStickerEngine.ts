/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import {
    MABM_INPUT_SIZE,
    buildMicroUnetInputRgba256,
    buildRoundedCapsuleMask,
    computeClassicBubbleFallbackMask,
    guidedFilterSnapMaskToNativeCrop,
    hasOnlyFiniteValues,
    runBubbleMicroUnetForward,
    type MabmModel,
} from './BubbleMicroUnetCore.ts';
import type { BubbleKind, BubbleRect } from './BubbleDetectorTypes.ts';
import {
    computeLevelCurveLUT,
    sanitizeMangaFilter,
    type ReaderCustomFilterLike,
} from './ReaderFilterTypes.ts';
import {
    applyBasicHueMatrix,
    applyColorSelectPixel,
    applyHsvPixel,
    createColorPipelineContext,
} from './WebGLFilterRenderer.ts';

/**
 * Worker-side natural speech-bubble sticker synthesis engine (v2).
 *
 * Performs the complete pixel pipeline off the main thread on unfiltered pixels:
 *   - Stage-2: Gentle inward seed pull (`0.70/0.30`), giant candidate ROI clamping
 *              (`0.72` / `0.28` -> `0.74`, `0.55` tap pull), and single inner-wall
 *              (`<= 6` / `>= 249`) `1.46x` / opposite-wall `1.65x` auto-expand (`R2/R3`).
 *   - Stage-3: 256x256 BubbleMicroUNet v2.2 inference (with finite check & safe
 *              classic fallback on non-finite output), internal floating bold-text
 *              exemption (`area <= 420 && w/h <= 48`), black-line barrier neck
 *              cutting (`luma < 142`, `1.12px` erosion, 22px seed 4-connected BFS,
 *              `1.70px` white-rim / `3.20px` dark-outline restore, `> 4px` neighbor
 *              hard-zeroing `Rev44-P1-3`), and 6-metric + R5 spiky-burst gate
 *              (returns `null` on fake bubbles).
 *   - Stage-4: BT.709 Fast Guided Filter (r=4, eps=1e-3) 1px ink snapping,
 *              white-core Euclidean distance external dark-spike shaving, and
 *              outer-AA-preserving interior hole closing (`alpha < 180` exterior
 *              BFS, setting strictly interior pixels to `255`).
 *   - Foreground-only color filter (`mangaFilter` / basic `customFilter`) +
 *     optional RGBA paper tint + independent 3-pass O(1) box-blur soft contour
 *     shadow (disabled on invert/reduced-motion), transferred zero-copy.
 *
 * Pure TypeScript with zero DOM/React/network dependencies so it runs
 * identically inside `BubbleDetectorWorker.ts` and Node tests.
 */

export interface StickerRgbaTint {
    enabled: boolean;
    red: number;
    green: number;
    blue: number;
    /** Opacity in 0..100 percentage (matches ReaderCustomFilter.rgba.value.alpha). */
    alpha: number;
    blendMode?: string;
}

export interface NaturalStickerRoi {
    /** Square ROI origin & span in natural page pixel space (padded white outside page). */
    roiX: number;
    roiY: number;
    roiSpan: number;
    /** Intersection of ROI with [0, naturalWidth] x [0, naturalHeight]. */
    hdX: number;
    hdY: number;
    hdW: number;
    hdH: number;
    /** Tap seed mapped into [0, 255] model coordinates. */
    tapModelX: number;
    tapModelY: number;
    /** Natural page dimensions for physical-border vs inner-wall detection (`2A`). */
    pageWidth?: number;
    pageHeight?: number;
    /** Natural-space center of the Stage-1 bubble candidate for R3 opposite-wall re-centering. */
    bubbleCenterX?: number;
    bubbleCenterY?: number;
}

export interface InnerWallHit {
    hit: boolean;
    left: boolean;
    right: boolean;
    top: boolean;
    bottom: boolean;
}

export interface Stage3MaskMetrics {
    rawPreFillArea: number;
    filledArea: number;
    preFillSolidity: number;
    meanProb: number;
    highConfRatio: number;
    fillToBox: number;
    compactness: number;
    perimeter: number;
}

export interface Stage3IsolationResult {
    accepted: boolean;
    rejectReason?: string;
    isDarkBubble: boolean;
    cleanedProb256: Float32Array;
    rawBounds: { minX: number; minY: number; maxX: number; maxY: number };
    tightBounds: { minX: number; minY: number; maxX: number; maxY: number };
    metrics: Stage3MaskMetrics;
}

export interface NaturalStickerRenderInput {
    /** 256x256x4 RGBA pixels of the framed square ROI (unfiltered original). */
    modelRgba: Uint8ClampedArray | Uint8Array;
    /** High-resolution RGBA pixels of the clipped HD crop (`hdPixelWidth x hdPixelHeight`, unfiltered original). */
    hdRgba: Uint8ClampedArray | Uint8Array;
    hdPixelWidth: number;
    hdPixelHeight: number;
    roi: NaturalStickerRoi;
    bubbleKind?: BubbleKind;
    /** Optional color filter applied ONLY to sticker foreground pixels (never shadow). */
    colorFilter?: ReaderCustomFilterLike | null;
    rgbaTint?: StickerRgbaTint | null;
    shadowEnabled?: boolean;
    shadowBlurRadius?: number;
    shadowOffsetY?: number;
    shadowOpacity?: number;
    devicePixelRatio?: number;
    /** Optional cached 256x256 probability map from a prior pass on the same ROI. */
    cachedProb256?: Float32Array | null;
    cachedUsedNeural?: boolean;
    /** When true, inner-wall hit returns `expandRoi` instead of finishing HD render (max 1 pass). */
    allowExpand?: boolean;
    /** Optional Stage-1 bubble center in natural coordinates for R3 opposite-wall re-centering. */
    bubbleCenter?: { x: number; y: number } | null;
    /** True ONLY for explicit manual local loupe (long-press / right-click / hotkey) on non-bubble regions. */
    allowManualFallback?: boolean;
}

export interface NaturalStickerRenderOutput {
    /** Single pre-composited RGBA buffer (`width * height * 4`), Transferable to main thread. */
    rgbaBuffer: ArrayBuffer;
    width: number;
    height: number;
    tightWidth: number;
    tightHeight: number;
    padLeft: number;
    padTop: number;
    padRight: number;
    padBottom: number;
    tightNaturalRect: BubbleRect;
    usedNeuralModel: boolean;
    prob256: Float32Array;
    /** Present only when Pass-1 hit an inner wall and requests a single 1.46x/1.65x expanded Pass-2. */
    expandRoi?: NaturalStickerRoi;
}

export interface BoxShadowCompositeOptions {
    rgbaTint?: StickerRgbaTint | null;
    shadowEnabled?: boolean;
    blurRadius?: number;
    offsetX?: number;
    offsetY?: number;
    shadowOpacity?: number;
}

export interface BoxShadowCompositeResult {
    rgbaBuffer: ArrayBuffer;
    width: number;
    height: number;
    padLeft: number;
    padTop: number;
    padRight: number;
    padBottom: number;
}

const STAGE3_BLACK_BARRIER_LUMA = 142;
const STAGE3_DARK_BUBBLE_RATIO = 0.55;
const STAGE3_DARK_BUBBLE_MEAN_LUMA = 120;
const STAGE3_SEED_SEARCH_RADIUS = 22;
const STAGE3_TEXT_STROKE_MAX_AREA = 420;
const STAGE3_TEXT_STROKE_MAX_SPAN = 48;
const STAGE3_ERODE_RADIUS_SQ = 1.25; // 1.12px Euclidean erosion (preserves thin white necks, still severs 1px black divider)
const STAGE3_WHITE_RIM_KEEP_SQ = 2.89; // <= 1.70px own white rim behind 1~2px black divider
const STAGE3_DARK_OUTLINE_KEEP_SQ = 10.24; // <= 3.20px own black outline / internal ink
const STAGE3_FOREIGN_ZERO_SQ = 16.0; // > 4.0px outside keepFilled hard-zeroed
const STAGE3_SCREENTONE_FALLBACK_MIN_AREA = 320;
const STAGE3_SCREENTONE_FALLBACK_MIN_PROB = 0.72;
const STAGE3_MIN_PREFILL_SOLIDITY = 0.68;
const STAGE3_MIN_FILLED_AREA = 320;
const STAGE3_MIN_MEAN_PROB = 0.62;
const STAGE3_MIN_HIGH_CONF_RATIO = 0.40;
const STAGE3_HIGH_CONF_THRESHOLD = 0.75;
const STAGE3_MIN_FILL_TO_BOX = 0.34;
const STAGE3_LARGE_MULTI_MIN_AREA = 2400;
const STAGE3_LARGE_MULTI_MIN_PROB = 0.70;
const STAGE3_LARGE_MULTI_MIN_SOLIDITY = 0.76;
const STAGE3_LARGE_MULTI_MIN_FILL_TO_BOX = 0.24;
const STAGE3_MIN_COMPACTNESS = 0.12;
const STAGE3_SPIKY_MIN_AREA = 640;
const STAGE3_SPIKY_MIN_SOLIDITY = 0.75;
const STAGE3_SPIKY_MIN_PROB = 0.68;
const STAGE3_SPIKY_SHAVE_RADIUS_SQ = 9.0; // r = 3px Euclidean shave for spiky shout bursts
const STAGE3_SPIKY_MIN_SHAVED_AREA = 240;
const STAGE3_SPIKY_MIN_CORE_COMPACTNESS = 0.22;

const EDT_INF = 1e12;

function clamp(value: number, min: number, max: number): number {
    return value < min ? min : value > max ? max : value;
}

/**
 * Exact O(W * H) 2D squared Euclidean Distance Transform (Felzenszwalb & Huttenlocher).
 * Returns `Float32Array` of squared pixel distances to the nearest `seed[i] !== 0` pixel
 * (or `EDT_INF` if no seed pixels exist).
 */
export function computeSquaredEuclideanDistance(
    seed: Uint8Array,
    width: number,
    height: number,
): Float32Array {
    const n = width * height;
    const distSq = new Float32Array(n);
    if (width <= 0 || height <= 0 || seed.length < n) {
        distSq.fill(EDT_INF);
        return distSq;
    }

    const maxDim = Math.max(width, height);
    const fBuf = new Float64Array(maxDim);
    const outBuf = new Float64Array(maxDim);
    const vBuf = new Int32Array(maxDim);
    const zBuf = new Float64Array(maxDim + 1);

    const edt1d = (len: number) => {
        let first = -1;
        for (let q = 0; q < len; q += 1) {
            if (fBuf[q] < EDT_INF) {
                first = q;
                break;
            }
        }
        if (first < 0) {
            for (let q = 0; q < len; q += 1) outBuf[q] = EDT_INF;
            return;
        }
        let k = 0;
        vBuf[0] = first;
        zBuf[0] = -EDT_INF;
        zBuf[1] = EDT_INF;
        for (let q = first + 1; q < len; q += 1) {
            const fq = fBuf[q];
            if (fq >= EDT_INF) continue;
            let vk = vBuf[k];
            let s = ((fq + q * q) - (fBuf[vk] + vk * vk)) / (2 * q - 2 * vk);
            while (s <= zBuf[k]) {
                k -= 1;
                vk = vBuf[k];
                s = ((fq + q * q) - (fBuf[vk] + vk * vk)) / (2 * q - 2 * vk);
            }
            k += 1;
            vBuf[k] = q;
            zBuf[k] = s;
            zBuf[k + 1] = EDT_INF;
        }
        k = 0;
        for (let q = 0; q < len; q += 1) {
            while (zBuf[k + 1] < q) k += 1;
            const dq = q - vBuf[k];
            outBuf[q] = dq * dq + fBuf[vBuf[k]];
        }
    };

    // Pass 1: Vertical (columns)
    const vertical = new Float64Array(n);
    for (let x = 0; x < width; x += 1) {
        for (let y = 0; y < height; y += 1) {
            fBuf[y] = seed[y * width + x] !== 0 ? 0 : EDT_INF;
        }
        edt1d(height);
        for (let y = 0; y < height; y += 1) {
            vertical[y * width + x] = outBuf[y];
        }
    }

    // Pass 2: Horizontal (rows)
    for (let y = 0; y < height; y += 1) {
        const row = y * width;
        for (let x = 0; x < width; x += 1) {
            fBuf[x] = vertical[row + x];
        }
        edt1d(width);
        for (let x = 0; x < width; x += 1) {
            distSq[row + x] = outBuf[x];
        }
    }

    return distSq;
}

/**
 * Computes the square framing ROI (matching BubbleMicroUNet training framing
 * `scaleMul = 1.48`) with Stage-2 R2-hardening gentle inward seed pull & R3
 * giant candidate clamping/re-centering:
 *   - When `max(w, h) > 0.72 * pageMinSide` or `w * h > 0.28 * pageArea`, caps
 *     `roiSpan` at `0.74 * pageMinSide` and shifts ROI center 55% toward tapPoint.
 *   - When `!isGiantCandidate` and `tapPoint` lies inside `bubbleRect`, gently
 *     pulls the tap seed inward `0.70 * tap + 0.30 * bubbleCenter`.
 */
export function computeNaturalStickerRoi(
    bubbleRect: BubbleRect,
    naturalWidth: number,
    naturalHeight: number,
    tapPoint?: { x: number; y: number } | null,
    scaleMul = 1.48,
): NaturalStickerRoi {
    const safeW = Math.max(1, naturalWidth);
    const safeH = Math.max(1, naturalHeight);
    const pageMinSide = Math.min(safeW, safeH);
    const pageArea = safeW * safeH;
    const candLongSide = Math.max(bubbleRect.w, bubbleRect.h);
    const candArea = bubbleRect.w * bubbleRect.h;

    const bubbleCenterX = bubbleRect.x + bubbleRect.w * 0.5;
    const bubbleCenterY = bubbleRect.y + bubbleRect.h * 0.5;
    let cx = bubbleCenterX;
    let cy = bubbleCenterY;
    let roiSpan = Math.max(64, Math.round(candLongSide * scaleMul));

    const hasValidTap = Boolean(tapPoint && Number.isFinite(tapPoint.x) && Number.isFinite(tapPoint.y));
    const isGiantCandidate = candLongSide > 0.72 * pageMinSide || candArea > 0.28 * pageArea;
    if (isGiantCandidate) {
        const giantCap = Math.max(64, Math.round(0.74 * pageMinSide));
        if (roiSpan > giantCap) {
            roiSpan = giantCap;
        }
        if (hasValidTap && tapPoint) {
            cx = cx * 0.45 + tapPoint.x * 0.55;
            cy = cy * 0.45 + tapPoint.y * 0.55;
        }
    }

    const roiX = Math.round(cx - roiSpan * 0.5);
    const roiY = Math.round(cy - roiSpan * 0.5);

    const hdX = Math.max(0, Math.min(safeW - 1, roiX));
    const hdY = Math.max(0, Math.min(safeH - 1, roiY));
    const hdRight = Math.max(hdX + 1, Math.min(safeW, roiX + roiSpan));
    const hdBottom = Math.max(hdY + 1, Math.min(safeH, roiY + roiSpan));
    const hdW = hdRight - hdX;
    const hdH = hdBottom - hdY;

    // R2-hardening: gently pull taps inside normal bubbles 30% toward bubbleCenter
    // to steer edge taps clear of ink outlines; keep raw tap for margin or giant candidates.
    let seedX = cx;
    let seedY = cy;
    if (hasValidTap && tapPoint) {
        const insideBubble =
            tapPoint.x >= bubbleRect.x &&
            tapPoint.x <= bubbleRect.x + bubbleRect.w &&
            tapPoint.y >= bubbleRect.y &&
            tapPoint.y <= bubbleRect.y + bubbleRect.h;
        const margin = Math.max(16, Math.min(bubbleRect.w, bubbleRect.h) * 0.2);
        const nearBubble =
            tapPoint.x >= bubbleRect.x - margin &&
            tapPoint.x <= bubbleRect.x + bubbleRect.w + margin &&
            tapPoint.y >= bubbleRect.y - margin &&
            tapPoint.y <= bubbleRect.y + bubbleRect.h + margin;
        if (!isGiantCandidate && insideBubble) {
            seedX = 0.70 * tapPoint.x + 0.30 * bubbleCenterX;
            seedY = 0.70 * tapPoint.y + 0.30 * bubbleCenterY;
        } else if (isGiantCandidate || nearBubble) {
            seedX = tapPoint.x;
            seedY = tapPoint.y;
        }
    }

    const tapModelX = clamp(((seedX - roiX) / roiSpan) * MABM_INPUT_SIZE, 0, MABM_INPUT_SIZE - 1);
    const tapModelY = clamp(((seedY - roiY) / roiSpan) * MABM_INPUT_SIZE, 0, MABM_INPUT_SIZE - 1);

    return {
        roiX,
        roiY,
        roiSpan,
        hdX,
        hdY,
        hdW,
        hdH,
        tapModelX,
        tapModelY,
        pageWidth: safeW,
        pageHeight: safeH,
        bubbleCenterX,
        bubbleCenterY,
    };
}

/**
 * Stage-2 (`2A` / `R3`): Detects whether a Pass-1 256x256 mask touches any non-physical
 * inner wall (`minX/Y <= 6` or `maxX/Y >= 249` while the ROI edge does not lie
 * on the physical page border).
 */
export function detectInnerWallHit(
    bounds256: { minX: number; minY: number; maxX: number; maxY: number },
    roi: NaturalStickerRoi,
    pageWidth?: number,
    pageHeight?: number,
): InnerWallHit {
    const pw = pageWidth ?? roi.pageWidth ?? 0;
    const ph = pageHeight ?? roi.pageHeight ?? 0;
    if (!(pw > 0) || !(ph > 0)) {
        return { hit: false, left: false, right: false, top: false, bottom: false };
    }
    const left = bounds256.minX <= 6 && roi.roiX > 2;
    const top = bounds256.minY <= 6 && roi.roiY > 2;
    const right = bounds256.maxX >= 249 && roi.roiX + roi.roiSpan < pw - 2;
    const bottom = bounds256.maxY >= 249 && roi.roiY + roi.roiSpan < ph - 2;
    return { hit: left || right || top || bottom, left, right, top, bottom };
}

/**
 * Stage-2 (`2A` / `R3`): Expands the square ROI span by `1.46x` (single wall,
 * shifting center 18% toward the hit wall) or `1.65x` (opposite-wall hit,
 * re-centering 40% toward `bubbleCenter`) for a single Pass-2 re-run so
 * conjoined multi-chamber or oversized bubbles are captured completely.
 */
export function computeExpandedNaturalStickerRoi(
    roi: NaturalStickerRoi,
    hit: InnerWallHit,
    pageWidth?: number,
    pageHeight?: number,
    bubbleCenter?: { x: number; y: number } | null,
): NaturalStickerRoi {
    const pw = Math.max(1, pageWidth ?? roi.pageWidth ?? roi.hdX + roi.hdW);
    const ph = Math.max(1, pageHeight ?? roi.pageHeight ?? roi.hdY + roi.hdH);
    const oldCx = roi.roiX + roi.roiSpan * 0.5;
    const oldCy = roi.roiY + roi.roiSpan * 0.5;
    const tapNatX = roi.roiX + (roi.tapModelX / MABM_INPUT_SIZE) * roi.roiSpan;
    const tapNatY = roi.roiY + (roi.tapModelY / MABM_INPUT_SIZE) * roi.roiSpan;

    const effectiveCenter =
        bubbleCenter !== undefined
            ? bubbleCenter
            : typeof roi.bubbleCenterX === 'number' &&
                Number.isFinite(roi.bubbleCenterX) &&
                typeof roi.bubbleCenterY === 'number' &&
                Number.isFinite(roi.bubbleCenterY)
              ? { x: roi.bubbleCenterX, y: roi.bubbleCenterY }
              : null;

    const hitBothX = hit.left && hit.right;
    const hitBothY = hit.top && hit.bottom;
    const hitOpposite = hitBothX || hitBothY;
    const expandMul = hitOpposite ? 1.65 : 1.46;

    const dirX = (hit.right ? 1 : 0) - (hit.left ? 1 : 0);
    const dirY = (hit.bottom ? 1 : 0) - (hit.top ? 1 : 0);
    const newCx = hitBothX
        ? effectiveCenter
            ? oldCx * 0.60 + effectiveCenter.x * 0.40
            : oldCx
        : oldCx + dirX * 0.18 * roi.roiSpan;
    const newCy = hitBothY
        ? effectiveCenter
            ? oldCy * 0.60 + effectiveCenter.y * 0.40
            : oldCy
        : oldCy + dirY * 0.18 * roi.roiSpan;

    const maxSpan = Math.max(roi.roiSpan + 1, Math.round(Math.max(pw, ph) * 1.25));
    const newSpan = Math.min(maxSpan, Math.max(roi.roiSpan + 16, Math.round(roi.roiSpan * expandMul)));
    const roiX = Math.round(newCx - newSpan * 0.5);
    const roiY = Math.round(newCy - newSpan * 0.5);

    const hdX = Math.max(0, Math.min(pw - 1, roiX));
    const hdY = Math.max(0, Math.min(ph - 1, roiY));
    const hdRight = Math.max(hdX + 1, Math.min(pw, roiX + newSpan));
    const hdBottom = Math.max(hdY + 1, Math.min(ph, roiY + newSpan));

    return {
        roiX,
        roiY,
        roiSpan: newSpan,
        hdX,
        hdY,
        hdW: hdRight - hdX,
        hdH: hdBottom - hdY,
        tapModelX: clamp(((tapNatX - roiX) / newSpan) * MABM_INPUT_SIZE, 0, MABM_INPUT_SIZE - 1),
        tapModelY: clamp(((tapNatY - roiY) / newSpan) * MABM_INPUT_SIZE, 0, MABM_INPUT_SIZE - 1),
        pageWidth: pw,
        pageHeight: ph,
        bubbleCenterX: effectiveCenter ? effectiveCenter.x : roi.bubbleCenterX,
        bubbleCenterY: effectiveCenter ? effectiveCenter.y : roi.bubbleCenterY,
    };
}

/**
 * Returns true if `colorFilter` activates any pixel-changing color stage
 * (Levels / HSV / ColorSelect / Monochrome / ColorTone / basic CSS adjustments).
 */
export function hasActiveStickerColorFilter(
    filter: ReaderCustomFilterLike | null | undefined,
): boolean {
    if (!filter) return false;
    if (filter.mangaFilter) {
        const mf = sanitizeMangaFilter(filter.mangaFilter);
        if (
            mf.level.enabled ||
            mf.hsv.enabled ||
            mf.colorSelect.enabled ||
            mf.monochrome.enabled ||
            mf.colorTone.enabled
        ) {
            return true;
        }
    }
    if (filter.brightness?.enabled && Number(filter.brightness.value) !== 100) return true;
    if (filter.contrast?.enabled && Number(filter.contrast.value) !== 100) return true;
    if (filter.saturate?.enabled && Number(filter.saturate.value) !== 100) return true;
    if (filter.hue?.enabled && Number(filter.hue.value) !== 0) return true;
    if (filter.sepia === true || filter.grayscale === true || filter.invert === true) return true;
    return false;
}

/**
 * Applies `mangaFilter` + basic `customFilter` ONLY to sticker foreground pixels
 * (`snappedAlpha[i] > 0`), matching `WebGLFilterRenderer` formulas bit-for-bit
 * while leaving the independent shadow layer completely untouched (`Rev44-P1-2`).
 */
export function applyColorFilterToStickerForeground(
    fgRgba: Uint8ClampedArray,
    snappedAlpha: Uint8Array,
    colorFilter: ReaderCustomFilterLike,
): void {
    const mangaFilter = sanitizeMangaFilter(colorFilter.mangaFilter);
    const context = createColorPipelineContext(mangaFilter, colorFilter);
    const levelLut = mangaFilter.level.enabled ? computeLevelCurveLUT(mangaFilter.level, 256) : null;
    const hsvEnabled = mangaFilter.hsv.enabled;
    const selectEnabled = mangaFilter.colorSelect.enabled;
    const monoEnabled = mangaFilter.monochrome.enabled;
    const toneEnabled = mangaFilter.colorTone.enabled;
    const brightnessFactor = context.brightness / 100;
    const contrastFactor = context.contrast / 100;
    const satFactor = context.saturation / 100;
    const hasHue = context.hue !== 0;
    const monoAmount = clamp(mangaFilter.monochrome.intensity / 100, 0, 1);
    const toneAmount = clamp(mangaFilter.colorTone.toneAmount / 100, 0, 1);
    const toneDesat = clamp(mangaFilter.colorTone.desaturation / 100, 0, 1);
    const inv255 = 1 / 255;

    for (let i = 0; i < snappedAlpha.length; i += 1) {
        if (snappedAlpha[i] === 0) continue;
        const p = i * 4;
        let r = levelLut ? levelLut[fgRgba[p]] : fgRgba[p] * inv255;
        let g = levelLut ? levelLut[fgRgba[p + 1]] : fgRgba[p + 1] * inv255;
        let b = levelLut ? levelLut[fgRgba[p + 2]] : fgRgba[p + 2] * inv255;

        if (hsvEnabled) {
            [r, g, b] = applyHsvPixel(r, g, b, mangaFilter.hsv.hue, mangaFilter.hsv.saturation, mangaFilter.hsv.value);
        }
        if (selectEnabled) {
            [r, g, b] = applyColorSelectPixel(
                r,
                g,
                b,
                mangaFilter.colorSelect.hue,
                mangaFilter.colorSelect.range,
                mangaFilter.colorSelect.curve,
            );
        }
        if (monoEnabled) {
            const luma = 0.2126 * r + 0.7152 * g + 0.0722 * b;
            r += (luma * context.monoTint[0] - r) * monoAmount;
            g += (luma * context.monoTint[1] - g) * monoAmount;
            b += (luma * context.monoTint[2] - b) * monoAmount;
        }
        if (toneEnabled) {
            const gray = 0.2126 * r + 0.7152 * g + 0.0722 * b;
            const baseR = r + (gray - r) * toneDesat;
            const baseG = g + (gray - g) * toneDesat;
            const baseB = b + (gray - b) * toneDesat;
            const toneR = context.toneDark[0] + (context.toneLight[0] - context.toneDark[0]) * gray;
            const toneG = context.toneDark[1] + (context.toneLight[1] - context.toneDark[1]) * gray;
            const toneB = context.toneDark[2] + (context.toneLight[2] - context.toneDark[2]) * gray;
            r = baseR + (toneR - baseR) * toneAmount;
            g = baseG + (toneG - baseG) * toneAmount;
            b = baseB + (toneB - baseB) * toneAmount;
        }

        // Basic CSS-equivalent adjustments matching WebGLFilterRenderer.applyBasicPixel.
        r *= brightnessFactor;
        g *= brightnessFactor;
        b *= brightnessFactor;

        r = (r - 0.5) * contrastFactor + 0.5;
        g = (g - 0.5) * contrastFactor + 0.5;
        b = (b - 0.5) * contrastFactor + 0.5;

        if (satFactor !== 1) {
            const gray = 0.2126 * r + 0.7152 * g + 0.0722 * b;
            r = gray + (r - gray) * satFactor;
            g = gray + (g - gray) * satFactor;
            b = gray + (b - gray) * satFactor;
        }
        if (hasHue) {
            [r, g, b] = applyBasicHueMatrix(r, g, b, context.hue);
        }
        if (context.sepia) {
            const sr = 0.393 * r + 0.769 * g + 0.189 * b;
            const sg = 0.349 * r + 0.686 * g + 0.168 * b;
            const sb = 0.272 * r + 0.534 * g + 0.131 * b;
            r = sr;
            g = sg;
            b = sb;
        }
        if (context.grayscale) {
            const gray = 0.2126 * r + 0.7152 * g + 0.0722 * b;
            r = gray;
            g = gray;
            b = gray;
        }
        if (context.invert) {
            r = 1 - r;
            g = 1 - g;
            b = 1 - b;
        }

        fgRgba[p] = Math.round(clamp(r, 0, 1) * 255);
        fgRgba[p + 1] = Math.round(clamp(g, 0, 1) * 255);
        fgRgba[p + 2] = Math.round(clamp(b, 0, 1) * 255);
    }
}

function blendChannel(dst: number, src: number, mode: string): number {
    switch (mode) {
        case 'multiply':
            return dst * src;
        case 'screen':
            return 1 - (1 - dst) * (1 - src);
        case 'overlay':
            return dst < 0.5 ? 2 * dst * src : 1 - 2 * (1 - dst) * (1 - src);
        case 'darken':
            return dst < src ? dst : src;
        case 'lighten':
            return dst > src ? dst : src;
        default:
            return src;
    }
}

function boxBlurAlphaZeroPad(
    src: Float32Array,
    tmp: Float32Array,
    dst: Float32Array,
    width: number,
    height: number,
    radius: number,
): void {
    const r = Math.max(1, Math.floor(radius));
    const inv = 1 / (2 * r + 1);

    // Horizontal O(1) sliding window pass (0 outside bounds)
    for (let y = 0; y < height; y += 1) {
        const row = y * width;
        let sum = 0;
        const initEnd = Math.min(width - 1, r);
        for (let k = 0; k <= initEnd; k += 1) {
            sum += src[row + k];
        }
        tmp[row] = sum > 0 ? sum * inv : 0;
        for (let x = 1; x < width; x += 1) {
            const addX = x + r;
            const subX = x - r - 1;
            if (addX < width) sum += src[row + addX];
            if (subX >= 0) sum -= src[row + subX];
            tmp[row + x] = sum > 0 ? sum * inv : 0;
        }
    }

    // Vertical O(1) sliding window pass (0 outside bounds)
    for (let x = 0; x < width; x += 1) {
        let sum = 0;
        const initEnd = Math.min(height - 1, r);
        for (let k = 0; k <= initEnd; k += 1) {
            sum += tmp[k * width + x];
        }
        dst[x] = sum > 0 ? sum * inv : 0;
        for (let y = 1; y < height; y += 1) {
            const addY = y + r;
            const subY = y - r - 1;
            if (addY < height) sum += tmp[addY * width + x];
            if (subY >= 0) sum -= tmp[subY * width + x];
            dst[y * width + x] = sum > 0 ? sum * inv : 0;
        }
    }
}

/**
 * Pre-composites an irregular bubble foreground (`fgRgba` + `snappedAlpha`)
 * with optional `rgbaTint` paper-color filter and a 3-pass O(1) box-blur
 * soft contour shadow into a single straight-alpha RGBA ArrayBuffer.
 *
 * Guarantees that all 4 extreme corner pixels `(0,0)`, `(w-1,0)`, `(0,h-1)`,
 * `(w-1,h-1)` have `alpha === 0`.
 */
export function compositeStickerWithBoxShadow(
    fgRgba: Uint8ClampedArray | Uint8Array,
    snappedAlpha: Uint8Array,
    fgWidth: number,
    fgHeight: number,
    options: BoxShadowCompositeOptions = {},
): BoxShadowCompositeResult {
    const shadowEnabled = options.shadowEnabled !== false;
    const blurRadius = shadowEnabled ? clamp(Math.round(options.blurRadius ?? 6), 2, 16) : 0;
    const offsetX = shadowEnabled ? clamp(Math.round(options.offsetX ?? 0), -12, 12) : 0;
    const offsetY = shadowEnabled ? clamp(Math.round(options.offsetY ?? 4), -12, 16) : 0;
    const shadowOpacity = shadowEnabled ? clamp(options.shadowOpacity ?? 0.28, 0, 0.85) : 0;

    // 3-pass box blur of radius r spreads by at most 3*r pixels; adding +2 ensures
    // strict zero alpha along the outer perimeter and all 4 extreme corners.
    const spread = blurRadius * 3;
    const padLeft = shadowEnabled ? spread + Math.max(0, -offsetX) + 2 : 2;
    const padRight = shadowEnabled ? spread + Math.max(0, offsetX) + 2 : 2;
    const padTop = shadowEnabled ? spread + Math.max(0, -offsetY) + 2 : 2;
    const padBottom = shadowEnabled ? spread + Math.max(0, offsetY) + 2 : 2;

    const outW = fgWidth + padLeft + padRight;
    const outH = fgHeight + padTop + padBottom;
    const outPixels = outW * outH;
    const rgbaBuffer = new ArrayBuffer(outPixels * 4);
    const out = new Uint8ClampedArray(rgbaBuffer);

    let shadowMask: Float32Array | null = null;
    if (shadowEnabled && shadowOpacity > 0 && blurRadius > 0) {
        const bufA = new Float32Array(outPixels);
        const bufTmp = new Float32Array(outPixels);
        const bufB = new Float32Array(outPixels);
        const inv255 = 1 / 255;

        for (let y = 0; y < fgHeight; y += 1) {
            const dstY = padTop + offsetY + y;
            if (dstY < 0 || dstY >= outH) continue;
            const srcRow = y * fgWidth;
            const dstRow = dstY * outW;
            for (let x = 0; x < fgWidth; x += 1) {
                const a = snappedAlpha[srcRow + x];
                if (a === 0) continue;
                const dstX = padLeft + offsetX + x;
                if (dstX < 0 || dstX >= outW) continue;
                bufA[dstRow + dstX] = a * inv255;
            }
        }

        // 3-pass O(1) separable box blur approximates a smooth Gaussian shadow.
        boxBlurAlphaZeroPad(bufA, bufTmp, bufB, outW, outH, blurRadius);
        boxBlurAlphaZeroPad(bufB, bufTmp, bufA, outW, outH, blurRadius);
        boxBlurAlphaZeroPad(bufA, bufTmp, bufB, outW, outH, blurRadius);
        shadowMask = bufB;

        // Paint pure shadow pixels across the canvas first (RGB = 0,0,0).
        for (let i = 0; i < outPixels; i += 1) {
            const aS = shadowMask[i] * shadowOpacity;
            if (aS > 1e-4) {
                out[i * 4 + 3] = Math.round(aS * 255);
            }
        }
    }

    const tint = options.rgbaTint;
    const useTint = Boolean(tint && tint.enabled && tint.alpha > 0);
    const tintAlpha = useTint ? clamp(tint!.alpha / 100, 0, 1) : 0;
    const tintR = useTint ? clamp(tint!.red, 0, 255) / 255 : 0;
    const tintG = useTint ? clamp(tint!.green, 0, 255) / 255 : 0;
    const tintB = useTint ? clamp(tint!.blue, 0, 255) / 255 : 0;
    const tintMode = (tint?.blendMode || 'normal').toLowerCase();
    const inv255 = 1 / 255;

    // Composite irregular foreground over pre-blurred shadow (Porter-Duff source-over).
    for (let y = 0; y < fgHeight; y += 1) {
        const dstY = padTop + y;
        const srcRow = y * fgWidth;
        const dstRow = dstY * outW;
        for (let x = 0; x < fgWidth; x += 1) {
            const alphaU8 = snappedAlpha[srcRow + x];
            if (alphaU8 === 0) continue;

            const srcP = (srcRow + x) * 4;
            let r = fgRgba[srcP];
            let g = fgRgba[srcP + 1];
            let b = fgRgba[srcP + 2];

            if (useTint) {
                const nr = r * inv255;
                const ng = g * inv255;
                const nb = b * inv255;
                r = Math.round(clamp((1 - tintAlpha) * nr + tintAlpha * blendChannel(nr, tintR, tintMode), 0, 1) * 255);
                g = Math.round(clamp((1 - tintAlpha) * ng + tintAlpha * blendChannel(ng, tintG, tintMode), 0, 1) * 255);
                b = Math.round(clamp((1 - tintAlpha) * nb + tintAlpha * blendChannel(nb, tintB, tintMode), 0, 1) * 255);
            }

            const dstIdx = dstRow + padLeft + x;
            const dstP = dstIdx * 4;

            if (alphaU8 === 255 || !shadowMask) {
                out[dstP] = r;
                out[dstP + 1] = g;
                out[dstP + 2] = b;
                out[dstP + 3] = alphaU8;
            } else {
                const aF = alphaU8 * inv255;
                const aS = shadowMask[dstIdx] * shadowOpacity;
                const outA = aF + aS * (1 - aF);
                if (outA <= 1e-6) {
                    out[dstP] = 0;
                    out[dstP + 1] = 0;
                    out[dstP + 2] = 0;
                    out[dstP + 3] = 0;
                } else {
                    const scale = aF / outA;
                    out[dstP] = Math.round(r * scale);
                    out[dstP + 1] = Math.round(g * scale);
                    out[dstP + 2] = Math.round(b * scale);
                    out[dstP + 3] = Math.round(outA * 255);
                }
            }
        }
    }

    // Strict 4-corner transparency invariant.
    const zeroPixel = (pixelIndex: number) => {
        const p = pixelIndex * 4;
        out[p] = 0;
        out[p + 1] = 0;
        out[p + 2] = 0;
        out[p + 3] = 0;
    };
    zeroPixel(0);
    zeroPixel(outW - 1);
    zeroPixel((outH - 1) * outW);
    zeroPixel(outPixels - 1);

    return {
        rgbaBuffer,
        width: outW,
        height: outH,
        padLeft,
        padTop,
        padRight,
        padBottom,
    };
}

function fillBinaryHoles4(mask: Uint8Array, width: number, height: number): Uint8Array {
    const n = width * height;
    const exterior = new Uint8Array(n);
    const queue = new Int32Array(n);
    let head = 0;
    let tail = 0;

    const push = (idx: number) => {
        if (mask[idx] === 0 && exterior[idx] === 0) {
            exterior[idx] = 1;
            queue[tail++] = idx;
        }
    };

    for (let x = 0; x < width; x += 1) {
        push(x);
        push((height - 1) * width + x);
    }
    for (let y = 1; y < height - 1; y += 1) {
        push(y * width);
        push(y * width + (width - 1));
    }

    while (head < tail) {
        const idx = queue[head++];
        const x = idx % width;
        const y = (idx - x) / width;
        if (x > 0) push(idx - 1);
        if (x + 1 < width) push(idx + 1);
        if (y > 0) push(idx - width);
        if (y + 1 < height) push(idx + width);
    }

    const filled = new Uint8Array(n);
    for (let i = 0; i < n; i += 1) {
        filled[i] = exterior[i] === 0 ? 1 : 0;
    }
    return filled;
}

function findNearestSeedInRadius(
    mask: Uint8Array,
    width: number,
    height: number,
    tapX: number,
    tapY: number,
    radius: number,
): number {
    const cx = clamp(Math.round(tapX), 0, width - 1);
    const cy = clamp(Math.round(tapY), 0, height - 1);
    const initIdx = cy * width + cx;
    if (mask[initIdx] !== 0) return initIdx;

    const rSq = radius * radius;
    const y0 = Math.max(0, cy - radius);
    const y1 = Math.min(height - 1, cy + radius);
    const x0 = Math.max(0, cx - radius);
    const x1 = Math.min(width - 1, cx + radius);
    let bestIdx = -1;
    let bestDistSq = rSq + 1;
    for (let y = y0; y <= y1; y += 1) {
        const dy = y - tapY;
        const dy2 = dy * dy;
        const row = y * width;
        for (let x = x0; x <= x1; x += 1) {
            if (mask[row + x] === 0) continue;
            const dx = x - tapX;
            const d2 = dx * dx + dy2;
            if (d2 <= rSq && d2 < bestDistSq) {
                bestDistSq = d2;
                bestIdx = row + x;
            }
        }
    }
    return bestIdx;
}

function floodFill4(mask: Uint8Array, width: number, height: number, seedIdx: number): Uint8Array {
    const n = width * height;
    const region = new Uint8Array(n);
    const queue = new Int32Array(n);
    let head = 0;
    let tail = 0;
    region[seedIdx] = 1;
    queue[tail++] = seedIdx;
    while (head < tail) {
        const idx = queue[head++];
        const x = idx % width;
        const y = (idx - x) / width;
        if (x > 0 && mask[idx - 1] !== 0 && region[idx - 1] === 0) {
            region[idx - 1] = 1;
            queue[tail++] = idx - 1;
        }
        if (x + 1 < width && mask[idx + 1] !== 0 && region[idx + 1] === 0) {
            region[idx + 1] = 1;
            queue[tail++] = idx + 1;
        }
        if (y > 0 && mask[idx - width] !== 0 && region[idx - width] === 0) {
            region[idx - width] = 1;
            queue[tail++] = idx - width;
        }
        if (y + 1 < height && mask[idx + width] !== 0 && region[idx + width] === 0) {
            region[idx + width] = 1;
            queue[tail++] = idx + width;
        }
    }
    return region;
}

function computeModelLumaBt709(modelRgba: Uint8ClampedArray | Uint8Array, n: number): Uint8Array {
    const luma = new Uint8Array(n);
    for (let i = 0; i < n; i += 1) {
        const p = i * 4;
        const a = modelRgba[p + 3] ?? 255;
        let r = modelRgba[p];
        let g = modelRgba[p + 1];
        let b = modelRgba[p + 2];
        if (a < 255) {
            const invA = 255 - a;
            r = (r * a + 255 * invA) / 255;
            g = (g * a + 255 * invA) / 255;
            b = (b * a + 255 * invA) / 255;
        }
        luma[i] = Math.round(0.2126 * r + 0.7152 * g + 0.0722 * b);
    }
    return luma;
}

/**
 * Stage-3 (`2A` + `Rev44-P1-3`, 1:1 with Android C++17):
 *   1. Finds the tap-connected foreground component (`prob >= 0.5`) within `22px`
 *      and classifies dark/gray-screentone bubbles (`luma < 142` ratio `>= 55%`
 *      or mean luma `< 120`, or explicit `bubbleKind === 'dark'`).
 *   2. For light bubbles, sets `luma < 142` black outlines as barrier, applies
 *      exact `1.5px` Euclidean erosion (`dist2 >= 2.25`), runs 4-connected BFS
 *      from the nearest seed within `22px`, restores only own white rim (`<= 2px`)
 *      and own black outline (`<= 3.5px`), and **hard-zeros all neighbor responses
 *      `> 4px` outside `keepFilled` OR any separated white cavity `> 2px` across
 *      a black dividing line** (`Rev44-P1-3`). If erosion leaves `cavityArea < 16`,
 *      degrades to the tap-connected component ONLY when `rawPreFillArea >= 320
 *      && meanProb >= 0.72` (gray-screentone thought bubble); otherwise rejects.
 *   3. Evaluates all 6 anti-sieve hard gate metrics (`preFillSolidity >= 0.68`,
 *      `filledArea >= 320`, `meanProb >= 0.62`, `highConfRatio(>=0.75) >= 0.40`,
 *      `fillToBox >= 0.34`, isoperimetric compactness `>= 0.12`).
 */
export function isolateAndGateBubbleMask256(
    prob256: Float32Array,
    modelRgba: Uint8ClampedArray | Uint8Array,
    tapModelX: number,
    tapModelY: number,
    bubbleKind?: BubbleKind,
): Stage3IsolationResult {
    const size = MABM_INPUT_SIZE;
    const total = size * size;
    const emptyBounds = { minX: 0, minY: 0, maxX: 0, maxY: 0 };
    const zeroMetrics: Stage3MaskMetrics = {
        rawPreFillArea: 0,
        filledArea: 0,
        preFillSolidity: 0,
        meanProb: 0,
        highConfRatio: 0,
        fillToBox: 0,
        compactness: 0,
        perimeter: 0,
    };

    if (prob256.length < total || modelRgba.length < total * 4 || !hasOnlyFiniteValues(prob256)) {
        return {
            accepted: false,
            rejectReason: 'invalid-or-non-finite',
            isDarkBubble: bubbleKind === 'dark',
            cleanedProb256: new Float32Array(total),
            rawBounds: emptyBounds,
            tightBounds: emptyBounds,
            metrics: zeroMetrics,
        };
    }

    const modelLuma = computeModelLumaBt709(modelRgba, total);
    const clampedProb = new Float32Array(total);
    const rawMask = new Uint8Array(total);
    let rawFgCount = 0;
    for (let i = 0; i < total; i += 1) {
        const p = clamp(prob256[i], 0, 1);
        clampedProb[i] = p;
        if (p >= 0.5) {
            rawMask[i] = 1;
            rawFgCount += 1;
        }
    }

    if (rawFgCount < 48) {
        return {
            accepted: false,
            rejectReason: 'tiny-raw-mask',
            isDarkBubble: bubbleKind === 'dark',
            cleanedProb256: new Float32Array(total),
            rawBounds: emptyBounds,
            tightBounds: emptyBounds,
            metrics: zeroMetrics,
        };
    }

    // Analyze tap-connected raw foreground component (`prob >= 0.5`) for dark/screentone
    // classification and fine-halftone fallback (1:1 with Android C++17).
    const rawTapSeed = findNearestSeedInRadius(rawMask, size, size, tapModelX, tapModelY, STAGE3_SEED_SEARCH_RADIUS);
    if (rawTapSeed < 0) {
        return {
            accepted: false,
            rejectReason: 'no-seed-near-tap',
            isDarkBubble: bubbleKind === 'dark',
            cleanedProb256: new Float32Array(total),
            rawBounds: emptyBounds,
            tightBounds: emptyBounds,
            metrics: zeroMetrics,
        };
    }

    const rawTapComp = floodFill4(rawMask, size, size, rawTapSeed);
    let rawTapCompArea = 0;
    let rawTapDarkCount = 0;
    let rawTapLumaSum = 0;
    let rawTapProbSum = 0;
    for (let i = 0; i < total; i += 1) {
        if (rawTapComp[i] !== 0) {
            rawTapCompArea += 1;
            const l = modelLuma[i];
            rawTapLumaSum += l;
            rawTapProbSum += clampedProb[i];
            if (l < STAGE3_BLACK_BARRIER_LUMA) {
                rawTapDarkCount += 1;
            }
        }
    }
    const rawTapMeanLuma = rawTapCompArea > 0 ? rawTapLumaSum / rawTapCompArea : 255;
    const rawTapMeanProb = rawTapCompArea > 0 ? rawTapProbSum / rawTapCompArea : 0;
    const isDarkDetected =
        rawTapCompArea > 0 &&
        (rawTapDarkCount / rawTapCompArea >= STAGE3_DARK_BUBBLE_RATIO ||
            rawTapMeanLuma < STAGE3_DARK_BUBBLE_MEAN_LUMA);
    const isDarkBubble = bubbleKind === 'dark' ? true : isDarkDetected;

    let keepFilled: Uint8Array;
    let barrierFloodSucceeded = false;
    let dist2Flood: Float32Array | null = null;

    if (!isDarkBubble) {
        // 1. Mark black outlines (luma < 142) and exterior as barrier; cavity = rawMask && luma >= 142.
        const notCavity = new Uint8Array(total);
        for (let i = 0; i < total; i += 1) {
            notCavity[i] = rawMask[i] !== 0 && modelLuma[i] >= STAGE3_BLACK_BARRIER_LUMA ? 0 : 1;
        }
        // 1b. R4-hardening (Anti-Bleed Patch #3): Exempt strictly interior floating bold text strokes
        //     (`rawMask[i] !== 0 && luma < 142`) that never touch exterior (`rawMask === 0`) or border
        //     and satisfy `area <= 420 && w <= 48 && h <= 48`. Shared inter-bubble black dividers always
        //     touch exterior (`rawMask === 0`) at their endpoints and are never exempted.
        const darkVisited = new Uint8Array(total);
        const darkQueue = new Int32Array(total);
        for (let start = 0; start < total; start += 1) {
            if (
                darkVisited[start] !== 0 ||
                rawMask[start] === 0 ||
                modelLuma[start] >= STAGE3_BLACK_BARRIER_LUMA
            ) {
                continue;
            }
            let head = 0;
            let tail = 0;
            darkVisited[start] = 1;
            darkQueue[tail++] = start;
            let minX = start % size;
            let maxX = minX;
            let minY = (start - minX) / size;
            let maxY = minY;
            let touchesBorder = false;
            let touchesExterior = false;

            while (head < tail) {
                const idx = darkQueue[head++];
                const x = idx % size;
                const y = (idx - x) / size;
                if (x < minX) minX = x;
                if (x > maxX) maxX = x;
                if (y < minY) minY = y;
                if (y > maxY) maxY = y;
                if (x === 0 || x === size - 1 || y === 0 || y === size - 1) {
                    touchesBorder = true;
                }
                if (x > 0) {
                    const ni = idx - 1;
                    if (rawMask[ni] === 0) touchesExterior = true;
                    else if (darkVisited[ni] === 0 && modelLuma[ni] < STAGE3_BLACK_BARRIER_LUMA) {
                        darkVisited[ni] = 1;
                        darkQueue[tail++] = ni;
                    }
                }
                if (x + 1 < size) {
                    const ni = idx + 1;
                    if (rawMask[ni] === 0) touchesExterior = true;
                    else if (darkVisited[ni] === 0 && modelLuma[ni] < STAGE3_BLACK_BARRIER_LUMA) {
                        darkVisited[ni] = 1;
                        darkQueue[tail++] = ni;
                    }
                }
                if (y > 0) {
                    const ni = idx - size;
                    if (rawMask[ni] === 0) touchesExterior = true;
                    else if (darkVisited[ni] === 0 && modelLuma[ni] < STAGE3_BLACK_BARRIER_LUMA) {
                        darkVisited[ni] = 1;
                        darkQueue[tail++] = ni;
                    }
                }
                if (y + 1 < size) {
                    const ni = idx + size;
                    if (rawMask[ni] === 0) touchesExterior = true;
                    else if (darkVisited[ni] === 0 && modelLuma[ni] < STAGE3_BLACK_BARRIER_LUMA) {
                        darkVisited[ni] = 1;
                        darkQueue[tail++] = ni;
                    }
                }
            }

            if (
                !touchesExterior &&
                !touchesBorder &&
                tail <= STAGE3_TEXT_STROKE_MAX_AREA &&
                maxX - minX + 1 <= STAGE3_TEXT_STROKE_MAX_SPAN &&
                maxY - minY + 1 <= STAGE3_TEXT_STROKE_MAX_SPAN
            ) {
                for (let k = 0; k < tail; k += 1) {
                    notCavity[darkQueue[k]] = 0;
                }
            }
        }
        // 2. Exact 1.12px Euclidean erosion (dist2 >= 1.25) preserves thin white necks while severing 1~2px black dividers.
        const dist2NotCavity = computeSquaredEuclideanDistance(notCavity, size, size);
        const eroded = new Uint8Array(total);
        for (let i = 0; i < total; i += 1) {
            if (notCavity[i] === 0 && dist2NotCavity[i] >= STAGE3_ERODE_RADIUS_SQ) {
                eroded[i] = 1;
            }
        }
        const erodedSeed = findNearestSeedInRadius(eroded, size, size, tapModelX, tapModelY, STAGE3_SEED_SEARCH_RADIUS);
        let floodCore: Uint8Array | null = null;
        let cavityArea = 0;
        if (erodedSeed >= 0) {
            floodCore = floodFill4(eroded, size, size, erodedSeed);
            for (let i = 0; i < total; i += 1) {
                if (floodCore[i] !== 0) cavityArea += 1;
            }
        }

        if (floodCore && cavityArea >= 16) {
            // 3. Selective re-dilation (R4 + Rev44-P1-3, 1:1 with C++17):
            //    - Own black border / internal ink (luma < 142): restore up to 3.20px (dist2 <= 10.24).
            //    - Own white interior rim (luma >= 142): restore ONLY up to 1.70px (dist2 <= 2.89),
            //      strictly staying behind any 1px shared black line (neighbor white starts at d >= 3px).
            dist2Flood = computeSquaredEuclideanDistance(floodCore, size, size);
            const dilatedCore = new Uint8Array(total);
            for (let i = 0; i < total; i += 1) {
                if (rawMask[i] === 0) continue;
                const d2 = dist2Flood[i];
                if (modelLuma[i] < STAGE3_BLACK_BARRIER_LUMA) {
                    if (d2 <= STAGE3_DARK_OUTLINE_KEEP_SQ) dilatedCore[i] = 1;
                } else if (d2 <= STAGE3_WHITE_RIM_KEEP_SQ) {
                    dilatedCore[i] = 1;
                }
            }
            keepFilled = fillBinaryHoles4(dilatedCore, size, size);
            barrierFloodSucceeded = true;
        } else if (
            rawTapCompArea >= STAGE3_SCREENTONE_FALLBACK_MIN_AREA &&
            rawTapMeanProb >= STAGE3_SCREENTONE_FALLBACK_MIN_PROB
        ) {
            // Gray-screentone thought bubble whose dense halftone dots break 1.5px cavity erosion:
            // degrade safely to tap-connected model foreground (still subject to all 6 anti-sieve gates).
            keepFilled = fillBinaryHoles4(rawTapComp, size, size);
        } else {
            return {
                accepted: false,
                rejectReason: 'no-seed-near-tap',
                isDarkBubble,
                cleanedProb256: new Float32Array(total),
                rawBounds: emptyBounds,
                tightBounds: emptyBounds,
                metrics: zeroMetrics,
            };
        }
    } else {
        if (rawTapCompArea < 16) {
            return {
                accepted: false,
                rejectReason: 'no-seed-near-tap',
                isDarkBubble,
                cleanedProb256: new Float32Array(total),
                rawBounds: emptyBounds,
                tightBounds: emptyBounds,
                metrics: zeroMetrics,
            };
        }
        keepFilled = fillBinaryHoles4(rawTapComp, size, size);
    }

    // Rev44-P1-3: Strictly zero neighbor bubble responses > 4px outside keepFilled,
    // AND strictly zero any separated white cavity > 2px across a black dividing line.
    const dist2Keep = computeSquaredEuclideanDistance(keepFilled, size, size);
    const cleanedProb256 = new Float32Array(total);
    for (let i = 0; i < total; i += 1) {
        if (keepFilled[i] !== 0) {
            cleanedProb256[i] = clampedProb[i];
            continue;
        }
        if (
            dist2Keep[i] > STAGE3_FOREIGN_ZERO_SQ ||
            (barrierFloodSucceeded &&
                dist2Flood !== null &&
                modelLuma[i] >= STAGE3_BLACK_BARRIER_LUMA &&
                dist2Flood[i] > STAGE3_WHITE_RIM_KEEP_SQ)
        ) {
            cleanedProb256[i] = 0;
        } else {
            cleanedProb256[i] = clampedProb[i];
        }
    }

    let filledArea = 0;
    let rawPreFillArea = 0;
    let probSum = 0;
    let highConfCount = 0;
    let perimeter = 0;

    let rawMinX = size;
    let rawMinY = size;
    let rawMaxX = -1;
    let rawMaxY = -1;

    let tightMinX = size;
    let tightMinY = size;
    let tightMaxX = -1;
    let tightMaxY = -1;

    for (let y = 0; y < size; y += 1) {
        const row = y * size;
        for (let x = 0; x < size; x += 1) {
            const idx = row + x;
            const p = cleanedProb256[idx];
            const isFilled = keepFilled[idx] !== 0;
            if (isFilled || p >= 0.25) {
                if (x < tightMinX) tightMinX = x;
                if (x > tightMaxX) tightMaxX = x;
                if (y < tightMinY) tightMinY = y;
                if (y > tightMaxY) tightMaxY = y;
            }
            if (!isFilled) continue;

            filledArea += 1;
            if (rawMask[idx] !== 0) rawPreFillArea += 1;
            probSum += p;
            if (p >= STAGE3_HIGH_CONF_THRESHOLD) highConfCount += 1;

            if (x < rawMinX) rawMinX = x;
            if (x > rawMaxX) rawMaxX = x;
            if (y < rawMinY) rawMinY = y;
            if (y > rawMaxY) rawMaxY = y;

            const isBoundary =
                x === 0 ||
                x === size - 1 ||
                y === 0 ||
                y === size - 1 ||
                keepFilled[idx - 1] === 0 ||
                keepFilled[idx + 1] === 0 ||
                keepFilled[idx - size] === 0 ||
                keepFilled[idx + size] === 0;
            if (isBoundary) perimeter += 1;
        }
    }

    if (filledArea <= 0 || rawMaxX < rawMinX || rawMaxY < rawMinY) {
        return {
            accepted: false,
            rejectReason: 'empty-filled',
            isDarkBubble,
            cleanedProb256,
            rawBounds: emptyBounds,
            tightBounds: emptyBounds,
            metrics: zeroMetrics,
        };
    }

    const boxArea = Math.max(1, (rawMaxX - rawMinX + 1) * (rawMaxY - rawMinY + 1));
    const preFillSolidity = rawPreFillArea / filledArea;
    const meanProb = probSum / filledArea;
    const highConfRatio = highConfCount / filledArea;
    const fillToBox = filledArea / boxArea;
    const compactness = perimeter > 0 ? (4 * Math.PI * filledArea) / (perimeter * perimeter) : 0;

    const metrics: Stage3MaskMetrics = {
        rawPreFillArea,
        filledArea,
        preFillSolidity,
        meanProb,
        highConfRatio,
        fillToBox,
        compactness,
        perimeter,
    };

    const rawBounds = { minX: rawMinX, minY: rawMinY, maxX: rawMaxX, maxY: rawMaxY };
    const pad = 2;
    const tightBounds =
        tightMaxX >= tightMinX && tightMaxY >= tightMinY
            ? {
                  minX: Math.max(0, tightMinX - pad),
                  minY: Math.max(0, tightMinY - pad),
                  maxX: Math.min(size - 1, tightMaxX + pad),
                  maxY: Math.min(size - 1, tightMaxY + pad),
              }
            : {
                  minX: Math.max(0, rawMinX - pad),
                  minY: Math.max(0, rawMinY - pad),
                  maxX: Math.min(size - 1, rawMaxX + pad),
                  maxY: Math.min(size - 1, rawMaxY + pad),
              };

    const minFillToBox =
        filledArea >= STAGE3_LARGE_MULTI_MIN_AREA &&
        meanProb >= STAGE3_LARGE_MULTI_MIN_PROB &&
        preFillSolidity >= STAGE3_LARGE_MULTI_MIN_SOLIDITY
            ? STAGE3_LARGE_MULTI_MIN_FILL_TO_BOX
            : STAGE3_MIN_FILL_TO_BOX;

    let rejectReason: string | undefined;
    if (filledArea < STAGE3_MIN_FILLED_AREA) rejectReason = 'filledArea';
    else if (preFillSolidity < STAGE3_MIN_PREFILL_SOLIDITY) rejectReason = 'preFillSolidity';
    else if (meanProb < STAGE3_MIN_MEAN_PROB) rejectReason = 'meanProb';
    else if (highConfRatio < STAGE3_MIN_HIGH_CONF_RATIO) rejectReason = 'highConfRatio';
    else if (fillToBox < minFillToBox) rejectReason = 'fillToBox';
    else if (compactness < STAGE3_MIN_COMPACTNESS) {
        // R5: Spiky shout-burst r=3 shaved-core compactness exemption (1:1 with Python & C++17).
        let spikyBurstExempt = false;
        if (
            filledArea >= STAGE3_SPIKY_MIN_AREA &&
            preFillSolidity >= STAGE3_SPIKY_MIN_SOLIDITY &&
            meanProb >= STAGE3_SPIKY_MIN_PROB
        ) {
            const invKeep = new Uint8Array(total);
            for (let i = 0; i < total; i += 1) {
                invKeep[i] = keepFilled[i] !== 0 ? 0 : 1;
            }
            const dist2Ext = computeSquaredEuclideanDistance(invKeep, size, size);
            const shaved = new Uint8Array(total);
            let shavedArea = 0;
            for (let y = 0; y < size; y += 1) {
                const row = y * size;
                const borderDy = Math.min(y + 1, size - y);
                for (let x = 0; x < size; x += 1) {
                    const idx = row + x;
                    if (keepFilled[idx] === 0) continue;
                    const borderD = Math.min(x + 1, size - x, borderDy);
                    const effD2 = Math.min(dist2Ext[idx], borderD * borderD);
                    if (effD2 >= STAGE3_SPIKY_SHAVE_RADIUS_SQ) {
                        shaved[idx] = 1;
                        shavedArea += 1;
                    }
                }
            }
            if (shavedArea >= STAGE3_SPIKY_MIN_SHAVED_AREA) {
                let shavedPerim = 0;
                for (let y = 0; y < size; y += 1) {
                    const row = y * size;
                    for (let x = 0; x < size; x += 1) {
                        const idx = row + x;
                        if (shaved[idx] === 0) continue;
                        if (
                            x === 0 ||
                            x === size - 1 ||
                            y === 0 ||
                            y === size - 1 ||
                            shaved[idx - 1] === 0 ||
                            shaved[idx + 1] === 0 ||
                            shaved[idx - size] === 0 ||
                            shaved[idx + size] === 0
                        ) {
                            shavedPerim += 1;
                        }
                    }
                }
                const coreCompactness =
                    shavedPerim > 0 ? (4 * Math.PI * shavedArea) / (shavedPerim * shavedPerim) : 0;
                if (coreCompactness >= STAGE3_SPIKY_MIN_CORE_COMPACTNESS) {
                    spikyBurstExempt = true;
                }
            }
        }
        if (!spikyBurstExempt) {
            rejectReason = 'compactness';
        }
    }

    return {
        accepted: rejectReason === undefined,
        rejectReason,
        isDarkBubble,
        cleanedProb256,
        rawBounds,
        tightBounds,
        metrics,
    };
}

/**
 * Stage-4 Step 1: White-core distance-anchored external dark-spike shaving.
 *
 * Skips dark/gray-screentone bubbles explicitly (`isDarkBubble === true`) and
 * additionally guards light bubbles with `whiteCore >= 32 && whiteCore >= 0.28 * fg`
 * (1:1 with Android C++17). For regular light bubbles, extracts the white-paper core
 * (`alpha >= 128 && guideLuma01 >= 0.60`), computes exact Euclidean distance transform,
 * and shaves external dark hair / black sofa / panel spikes (`guideLuma01 < 0.58`)
 * beyond `maxRimPx = clamp(0.013 * max(W, H), 4.5, 8.5)` (+2px linear feather) to 0.
 */
export function shaveExternalDarkSpikes(
    snappedAlpha: Uint8Array,
    guideLuma01: Float32Array,
    width: number,
    height: number,
    isDarkBubble = false,
): void {
    if (isDarkBubble) return;
    const n = width * height;
    if (width <= 0 || height <= 0 || snappedAlpha.length < n || guideLuma01.length < n) return;

    const whiteCore = new Uint8Array(n);
    let coreCount = 0;
    let fgCount = 0;
    for (let i = 0; i < n; i += 1) {
        if (snappedAlpha[i] >= 128) {
            fgCount += 1;
            if (guideLuma01[i] >= 0.6) {
                whiteCore[i] = 1;
                coreCount += 1;
            }
        }
    }
    if (coreCount < 32 || coreCount * 100 < fgCount * 28) return;

    const distSq = computeSquaredEuclideanDistance(whiteCore, width, height);
    const maxRimPx = clamp(0.013 * Math.max(width, height), 4.5, 8.5);
    const featherPx = 2.0;
    const featherEnd = maxRimPx + featherPx;
    const maxRimSq = maxRimPx * maxRimPx;
    const featherEndSq = featherEnd * featherEnd;

    for (let i = 0; i < n; i += 1) {
        const a = snappedAlpha[i];
        if (a === 0 || guideLuma01[i] >= 0.58) continue;
        const d2 = distSq[i];
        if (d2 >= featherEndSq) {
            snappedAlpha[i] = 0;
        } else if (d2 > maxRimSq) {
            const d = Math.sqrt(d2);
            const keep = clamp((featherEnd - d) / featherPx, 0, 1);
            snappedAlpha[i] = Math.round(a * keep);
        }
    }
}

/**
 * Stage-4 Step 2: Outer-AA-preserving interior hole closing.
 *
 * Flood-fills `alpha < 180` from all 4 canvas borders via 4-connectivity to mark
 * `exterior`. Only pixels with `!exterior[idx]` whose 4 cardinal neighbors ALL
 * satisfy `!exterior[nb]` are promoted to `alpha = 255` — closing dark-text
 * burn-through holes completely while leaving outer `180..254` anti-aliased
 * contour pixels untouched.
 */
export function closeInteriorHolesPreservingAA(
    snappedAlpha: Uint8Array,
    width: number,
    height: number,
): void {
    const n = width * height;
    if (width < 3 || height < 3 || snappedAlpha.length < n) return;

    const exterior = new Uint8Array(n);
    const queue = new Int32Array(n);
    let head = 0;
    let tail = 0;

    const push = (idx: number) => {
        if (exterior[idx] === 0 && snappedAlpha[idx] < 180) {
            exterior[idx] = 1;
            queue[tail++] = idx;
        }
    };

    for (let x = 0; x < width; x += 1) {
        push(x);
        push((height - 1) * width + x);
    }
    for (let y = 1; y < height - 1; y += 1) {
        push(y * width);
        push(y * width + (width - 1));
    }

    while (head < tail) {
        const idx = queue[head++];
        const x = idx % width;
        const y = (idx - x) / width;
        if (x > 0) push(idx - 1);
        if (x + 1 < width) push(idx + 1);
        if (y > 0) push(idx - width);
        if (y + 1 < height) push(idx + width);
    }

    for (let y = 1; y < height - 1; y += 1) {
        const row = y * width;
        for (let x = 1; x < width - 1; x += 1) {
            const idx = row + x;
            if (
                exterior[idx] === 0 &&
                exterior[idx - 1] === 0 &&
                exterior[idx + 1] === 0 &&
                exterior[idx - width] === 0 &&
                exterior[idx + width] === 0
            ) {
                snappedAlpha[idx] = 255;
            }
        }
    }
}

function sampleProb256Bilinear(prob256: Float32Array, mx: number, my: number): number {
    const size = MABM_INPUT_SIZE;
    const clampedX = clamp(mx, 0, size - 1);
    const clampedY = clamp(my, 0, size - 1);
    const x0 = Math.floor(clampedX);
    const y0 = Math.floor(clampedY);
    const x1 = x0 + 1 < size ? x0 + 1 : size - 1;
    const y1 = y0 + 1 < size ? y0 + 1 : size - 1;
    const wx = clampedX - x0;
    const wy = clampedY - y0;
    const r0 = y0 * size;
    const r1 = y1 * size;
    const top = prob256[r0 + x0] * (1 - wx) + prob256[r0 + x1] * wx;
    const bot = prob256[r1 + x0] * (1 - wx) + prob256[r1 + x1] * wx;
    return top * (1 - wy) + bot * wy;
}

export interface ModelValidPageBounds {
    validX0: number;
    validY0: number;
    validX1: number;
    validY1: number;
}

/**
 * Computes the valid in-page pixel rectangle `[validX0..validX1) x [validY0..validY1)`
 * inside the `256x256` model canvas from the square ROI origin/span and the clipped
 * physical HD page crop (`hdX, hdY, hdW, hdH`).
 */
export function computeModelValidPageBounds(
    roi: NaturalStickerRoi,
    size = MABM_INPUT_SIZE,
): ModelValidPageBounds {
    const safeSpan = Math.max(1e-6, roi.roiSpan);
    let validX0 = clamp(Math.floor(((roi.hdX - roi.roiX) / safeSpan) * size + 0.5), 0, size);
    let validY0 = clamp(Math.floor(((roi.hdY - roi.roiY) / safeSpan) * size + 0.5), 0, size);
    let validX1 = clamp(Math.floor(((roi.hdX + roi.hdW - roi.roiX) / safeSpan) * size + 0.5), validX0, size);
    let validY1 = clamp(Math.floor(((roi.hdY + roi.hdH - roi.roiY) / safeSpan) * size + 0.5), validY0, size);
    if (roi.hdW > 0 && validX1 <= validX0) {
        if (validX0 < size) validX1 = validX0 + 1;
        else validX0 = Math.max(0, size - 1);
    }
    if (roi.hdH > 0 && validY1 <= validY0) {
        if (validY0 < size) validY1 = validY0 + 1;
        else validY0 = Math.max(0, size - 1);
    }
    return { validX0, validY0, validX1, validY1 };
}

/**
 * Hard-zeros every pixel outside `[validX0..validX1) x [validY0..validY1)` in a
 * `256x256` probability buffer so out-of-page white padding never leaks into Stage-3
 * gating or final sticker alpha.
 */
export function zeroOutOfPageProb256(
    prob256: Float32Array,
    bounds: ModelValidPageBounds,
    size = MABM_INPUT_SIZE,
): void {
    const { validX0, validY0, validX1, validY1 } = bounds;
    if (validX0 <= 0 && validY0 <= 0 && validX1 >= size && validY1 >= size) return;
    for (let y = 0; y < size; y += 1) {
        const row = y * size;
        if (y < validY0 || y >= validY1) {
            prob256.fill(0, row, row + size);
            continue;
        }
        if (validX0 > 0) prob256.fill(0, row, row + validX0);
        if (validX1 < size) prob256.fill(0, row + validX1, row + size);
    }
}

/**
 * Full worker-side natural bubble sticker synthesis pipeline (v2).
 *
 * Returns `null` when Stage-3 anti-sieve gating rejects a non-bubble fake click
 * (unless `input.allowManualFallback` is explicitly set for manual local loupe).
 */
export function renderNaturalBubbleSticker(
    input: NaturalStickerRenderInput,
    model: MabmModel | null,
): NaturalStickerRenderOutput | null {
    const { roi, hdRgba, hdPixelWidth, hdPixelHeight, modelRgba } = input;
    const size = MABM_INPUT_SIZE;
    if (!(roi.hdW > 0) || !(roi.hdH > 0) || hdPixelWidth <= 0 || hdPixelHeight <= 0) {
        return null;
    }

    const validBounds = computeModelValidPageBounds(roi, size);
    const hasOutOfPagePadding =
        validBounds.validX0 > 0 ||
        validBounds.validY0 > 0 ||
        validBounds.validX1 < size ||
        validBounds.validY1 < size;

    let prob256: Float32Array;
    let usedNeuralModel = false;

    if (input.cachedProb256 && input.cachedProb256.length === size * size && hasOnlyFiniteValues(input.cachedProb256)) {
        prob256 = hasOutOfPagePadding ? new Float32Array(input.cachedProb256) : input.cachedProb256;
        usedNeuralModel = Boolean(input.cachedUsedNeural);
    } else {
        let neuralProb: Float32Array | null = null;
        if (model && modelRgba.length >= size * size * 4) {
            const tensor = buildMicroUnetInputRgba256(modelRgba, roi.tapModelX, roi.tapModelY);
            const candidate = runBubbleMicroUnetForward(model, tensor);
            // Rev44-P2-5: Non-finite neural output falls back safely to classic kernel.
            if (hasOnlyFiniteValues(candidate)) {
                neuralProb = candidate;
            }
        }
        if (neuralProb) {
            prob256 = neuralProb;
            usedNeuralModel = true;
        } else {
            prob256 = computeClassicBubbleFallbackMask(
                modelRgba,
                size,
                size,
                roi.tapModelX,
                roi.tapModelY,
                input.bubbleKind,
                validBounds,
            );
            usedNeuralModel = false;
        }
    }

    // Hard-zero out-of-page white-padded pixels BEFORE Stage-3 so bleed bubbles opening
    // onto a physical page border never spill into out-of-page padding or distort Stage-3 metrics.
    if (hasOutOfPagePadding) {
        zeroOutOfPageProb256(prob256, validBounds, size);
    }

    // Stage-3: Black-line barrier neck cut + neighbor hard zeroing (Rev44-P1-3) + 6-metric gate.
    const stage3 = isolateAndGateBubbleMask256(
        prob256,
        modelRgba,
        roi.tapModelX,
        roi.tapModelY,
        input.bubbleKind,
    );

    // Stage-2 (2A / R3): Pass-1 inner-wall hit triggers at most ONE 1.46x/1.65x expanded re-run.
    if (
        input.allowExpand === true &&
        stage3.metrics.filledArea >= STAGE3_MIN_FILLED_AREA &&
        stage3.metrics.meanProb >= 0.5 &&
        stage3.metrics.preFillSolidity >= 0.5
    ) {
        const wallHit = detectInnerWallHit(stage3.rawBounds, roi, roi.pageWidth, roi.pageHeight);
        if (wallHit.hit) {
            const bubbleCenter =
                input.bubbleCenter !== undefined
                    ? input.bubbleCenter
                    : typeof roi.bubbleCenterX === 'number' &&
                        Number.isFinite(roi.bubbleCenterX) &&
                        typeof roi.bubbleCenterY === 'number' &&
                        Number.isFinite(roi.bubbleCenterY)
                      ? { x: roi.bubbleCenterX, y: roi.bubbleCenterY }
                      : null;
            const expandRoi = computeExpandedNaturalStickerRoi(
                roi,
                wallHit,
                roi.pageWidth,
                roi.pageHeight,
                bubbleCenter,
            );
            return {
                rgbaBuffer: new ArrayBuffer(0),
                width: 0,
                height: 0,
                tightWidth: 0,
                tightHeight: 0,
                padLeft: 0,
                padTop: 0,
                padRight: 0,
                padBottom: 0,
                tightNaturalRect: { x: roi.hdX, y: roi.hdY, w: roi.hdW, h: roi.hdH },
                usedNeuralModel,
                prob256,
                expandRoi,
            };
        }
    }

    let activeProb256: Float32Array;
    let bounds256: { minX: number; minY: number; maxX: number; maxY: number };
    let isDarkBubble = stage3.isDarkBubble;
    let manualCapsuleFallback = false;

    if (stage3.accepted) {
        activeProb256 = stage3.cleanedProb256;
        bounds256 = stage3.tightBounds;
    } else if (input.allowManualFallback === true) {
        // Explicit manual long-press / right-click local loupe on non-bubble artwork:
        // render a clean anti-aliased rounded-capsule cutout (never classic_card rectangle).
        activeProb256 = buildRoundedCapsuleMask(size, size, roi.tapModelX, roi.tapModelY, 92, 92);
        bounds256 = {
            minX: clamp(Math.floor(roi.tapModelX - 96), 0, size - 1),
            minY: clamp(Math.floor(roi.tapModelY - 96), 0, size - 1),
            maxX: clamp(Math.ceil(roi.tapModelX + 96), 0, size - 1),
            maxY: clamp(Math.ceil(roi.tapModelY + 96), 0, size - 1),
        };
        manualCapsuleFallback = true;
    } else {
        // Strict Stage-3 rejection: silence fake popup completely!
        return null;
    }

    // Guarantee out-of-page region stays strictly 0 in active probability & bounds prior to HD alpha generation.
    if (hasOutOfPagePadding) {
        zeroOutOfPageProb256(activeProb256, validBounds, size);
        if (validBounds.validX1 > validBounds.validX0 && validBounds.validY1 > validBounds.validY0) {
            const clampedMinX = clamp(bounds256.minX, validBounds.validX0, validBounds.validX1 - 1);
            const clampedMaxX = clamp(bounds256.maxX, clampedMinX, validBounds.validX1 - 1);
            const clampedMinY = clamp(bounds256.minY, validBounds.validY0, validBounds.validY1 - 1);
            const clampedMaxY = clamp(bounds256.maxY, clampedMinY, validBounds.validY1 - 1);
            bounds256 = { minX: clampedMinX, minY: clampedMinY, maxX: clampedMaxX, maxY: clampedMaxY };
        }
    }

    // 1. Tight valid bounding box `R_tight` in natural page and HD pixel coordinates.
    const natLeft = roi.roiX + (bounds256.minX / size) * roi.roiSpan;
    const natTop = roi.roiY + (bounds256.minY / size) * roi.roiSpan;
    const natRight = roi.roiX + ((bounds256.maxX + 1) / size) * roi.roiSpan;
    const natBottom = roi.roiY + ((bounds256.maxY + 1) / size) * roi.roiSpan;

    const hdRightNat = roi.hdX + roi.hdW;
    const hdBottomNat = roi.hdY + roi.hdH;
    const clampedNatLeft = clamp(natLeft, roi.hdX, hdRightNat - 1);
    const clampedNatTop = clamp(natTop, roi.hdY, hdBottomNat - 1);
    const clampedNatRight = clamp(natRight, clampedNatLeft + 1, hdRightNat);
    const clampedNatBottom = clamp(natBottom, clampedNatTop + 1, hdBottomNat);

    const tightNaturalRect: BubbleRect = {
        x: clampedNatLeft,
        y: clampedNatTop,
        w: clampedNatRight - clampedNatLeft,
        h: clampedNatBottom - clampedNatTop,
    };

    const pxScaleX = hdPixelWidth / Math.max(1, roi.hdW);
    const pxScaleY = hdPixelHeight / Math.max(1, roi.hdH);
    const px0 = clamp(Math.floor((clampedNatLeft - roi.hdX) * pxScaleX), 0, hdPixelWidth - 1);
    const py0 = clamp(Math.floor((clampedNatTop - roi.hdY) * pxScaleY), 0, hdPixelHeight - 1);
    const px1 = clamp(Math.ceil((clampedNatRight - roi.hdX) * pxScaleX), px0 + 1, hdPixelWidth);
    const py1 = clamp(Math.ceil((clampedNatBottom - roi.hdY) * pxScaleY), py0 + 1, hdPixelHeight);

    const tightW = Math.max(1, px1 - px0);
    const tightH = Math.max(1, py1 - py0);
    const tightN = tightW * tightH;

    // 2. Extract tight HD foreground slice, BT.709 uncolored luma guide, and upsampled probability.
    const fgRgba = new Uint8ClampedArray(tightN * 4);
    const guideLuma01 = new Float32Array(tightN);
    const upsampledP = new Float32Array(tightN);
    const inv255 = 1 / 255;

    for (let y = 0; y < tightH; y += 1) {
        const srcY = py0 + y;
        const natY = roi.hdY + (srcY + 0.5) / pxScaleY;
        const my = ((natY - roi.roiY) / roi.roiSpan) * size - 0.5;
        const dstRow = y * tightW;
        const srcRow = srcY * hdPixelWidth;

        for (let x = 0; x < tightW; x += 1) {
            const srcX = px0 + x;
            const srcP = (srcRow + srcX) * 4;
            const dstIdx = dstRow + x;
            const dstP = dstIdx * 4;
            const a = hdRgba[srcP + 3] ?? 255;
            let r = hdRgba[srcP];
            let g = hdRgba[srcP + 1];
            let b = hdRgba[srcP + 2];
            if (a < 255) {
                const invA = 255 - a;
                r = Math.round((r * a + 255 * invA) / 255);
                g = Math.round((g * a + 255 * invA) / 255);
                b = Math.round((b * a + 255 * invA) / 255);
            }
            fgRgba[dstP] = r;
            fgRgba[dstP + 1] = g;
            fgRgba[dstP + 2] = b;
            fgRgba[dstP + 3] = 255;
            // Rev44-P2-5: BT.709 luminance coefficients matching Python & C++17.
            guideLuma01[dstIdx] = (0.2126 * r + 0.7152 * g + 0.0722 * b) * inv255;

            const natX = roi.hdX + (srcX + 0.5) / pxScaleX;
            const mx = ((natX - roi.roiX) / roi.roiSpan) * size - 0.5;
            upsampledP[dstIdx] = sampleProb256Bilinear(activeProb256, mx, my);
        }
    }

    // 3. Stage-4: Fast Guided Filter 1px ink snapping (r=4, eps=1e-3), followed by
    //    white-core external dark-spike shaving and outer-AA-preserving hole closing.
    let snappedAlpha: Uint8Array;
    if (manualCapsuleFallback) {
        snappedAlpha = new Uint8Array(tightN);
        for (let i = 0; i < tightN; i += 1) {
            snappedAlpha[i] = Math.round(clamp(upsampledP[i], 0, 1) * 255);
        }
    } else {
        snappedAlpha = guidedFilterSnapMaskToNativeCrop(guideLuma01, upsampledP, tightW, tightH, 4, 1e-3);
        shaveExternalDarkSpikes(snappedAlpha, guideLuma01, tightW, tightH, isDarkBubble);
        closeInteriorHolesPreservingAA(snappedAlpha, tightW, tightH);
    }

    // 4. Rev44-P1-2: Apply active mangaFilter / customFilter ONLY to foreground pixels,
    //    NEVER to the independent shadow layer.
    if (hasActiveStickerColorFilter(input.colorFilter)) {
        applyColorFilterToStickerForeground(fgRgba, snappedAlpha, input.colorFilter!);
    }

    // 5. Optional RGBA paper-tint + independent 3-pass O(1) box-blur contour shadow.
    const dpr = clamp(input.devicePixelRatio ?? 1, 1, 2.5);
    const defaultBlur = clamp(Math.round(5.5 * dpr), 4, 12);
    const defaultOffsetY = clamp(Math.round(4 * dpr), 2, 10);

    const composited = compositeStickerWithBoxShadow(fgRgba, snappedAlpha, tightW, tightH, {
        rgbaTint: input.rgbaTint,
        shadowEnabled: input.shadowEnabled,
        blurRadius: input.shadowBlurRadius ?? defaultBlur,
        offsetX: 0,
        offsetY: input.shadowOffsetY ?? defaultOffsetY,
        shadowOpacity: input.shadowOpacity ?? 0.28,
    });

    return {
        rgbaBuffer: composited.rgbaBuffer,
        width: composited.width,
        height: composited.height,
        tightWidth: tightW,
        tightHeight: tightH,
        padLeft: composited.padLeft,
        padTop: composited.padTop,
        padRight: composited.padRight,
        padBottom: composited.padBottom,
        tightNaturalRect,
        usedNeuralModel,
        prob256,
    };
}
