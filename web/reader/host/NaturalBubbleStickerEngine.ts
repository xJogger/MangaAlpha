/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import { hasOnlyFiniteValues, type BubbleCoreWasm } from './BubbleCoreWasm.ts';
import { MABM_INPUT_SIZE, type BubbleKind, type BubbleRect } from './BubbleDetectorTypes.ts';
import { computeLevelCurveLUT, sanitizeMangaFilter, type ReaderCustomFilterLike } from './ReaderFilterTypes.ts';
import { applyBasicHueMatrix, applyColorSelectPixel, applyHsvPixel, createColorPipelineContext } from './WebGLFilterRenderer.ts';

/** Thin geometric coordinator for natural speech-bubble sticker synthesis (all pixel algorithms run in `bubble_core.wasm`). */

export interface StickerRgbaTint {
    enabled: boolean; red: number; green: number; blue: number; alpha: number; blendMode?: string;
}

export interface NaturalStickerRoi {
    roiX: number; roiY: number; roiSpan: number;
    hdX: number; hdY: number; hdW: number; hdH: number;
    tapModelX: number; tapModelY: number;
    rawTapModelX?: number; rawTapModelY?: number;
    modelSize?: number;
    pageWidth?: number; pageHeight?: number;
    bubbleCenterX?: number; bubbleCenterY?: number;
}

export interface InnerWallHit { hit: boolean; left: boolean; right: boolean; top: boolean; bottom: boolean; }

export interface ModelValidPageBounds { validX0: number; validY0: number; validX1: number; validY1: number; }

export interface NaturalStickerRenderInput {
    /** `gridSize x gridSize x 4` RGBA pixels of the framed square ROI (unfiltered original). */
    modelRgba: Uint8ClampedArray | Uint8Array;
    /** High-resolution RGBA pixels of the clipped HD crop (`hdPixelWidth x hdPixelHeight`, unfiltered original). Optional when `stage3Only` is true. */
    hdRgba?: Uint8ClampedArray | Uint8Array | null;
    hdPixelWidth?: number;
    hdPixelHeight?: number;
    roi: NaturalStickerRoi;
    bubbleKind?: BubbleKind;
    /** Optional color filter applied ONLY to sticker foreground pixels (`Rev44-P1-2`). */
    colorFilter?: ReaderCustomFilterLike | null;
    rgbaTint?: StickerRgbaTint | null;
    shadowEnabled?: boolean;
    /** Optional cached probability maps from a prior pass on the same ROI. */
    cachedProbSticker?: Float32Array | null;
    cachedProbRim?: Float32Array | null;
    cachedProbNeckWall?: Float32Array | null;
    cachedGridSize?: number;
    cachedUsedNeural?: boolean;
    /** When true, inner-wall hit returns `expandRoi` instead of finishing HD render (max 2 hops). */
    allowExpand?: boolean;
    /** Optional Stage-1 bubble center in natural coordinates for R6 opposite-wall re-centering. */
    bubbleCenter?: { x: number; y: number } | null;
    /** True ONLY for explicit manual local loupe (long-press / right-click / hotkey) on non-bubble regions. */
    allowManualFallback?: boolean;
    /** True when the input ROI pixels are still baked-inverted (uninvert luma for detection/cutout). */
    invertLuma?: boolean;
    /** When true, stops right after Stage-3 mask validity & tight bounds, skipping Stage-4 HD Guided Filter synthesis. */
    stage3Only?: boolean;
}

export interface NaturalStickerRenderOutput {
    /** Single straight-alpha RGBA buffer (`width * height * 4`), Transferable to main thread. */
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
    gridSize: number;
    probSticker: Float32Array;
    probRim: Float32Array | null;
    probNeckWall?: Float32Array | null;
    /** Stage-3 cleaned probability map (out-of-page & foreign neighbors zeroed). */
    cleanedSticker?: Float32Array;
    /** Stage-3 physical effective mask area (natural px^2) for R6 area-growth breaker. */
    stage3EffArea?: number;
    /** Stage-3 physical tight bounding-box aspect ratio (`max(w/h, h/w)`) for R6 Hop-2 gate. */
    stage3Aspect?: number;
    /** Present only when Stage-2 R6 detects an inner-wall hit and requests an expanded ROI hop. */
    expandRoi?: NaturalStickerRoi;
}

/** Max inner-wall expansion hops (`hop < 2`, 1:1 with Android `BubbleDetectionCoordinator`). */
export const MAX_WALL_HIT_EXPANSION_HOPS = 2;

const WASM_SHADOW_PAD_X = 18;
const WASM_SHADOW_PAD_TOP = 18;
const WASM_SHADOW_PAD_BOTTOM = 22;
const NO_SHADOW_PAD = 2;

function clamp(value: number, min: number, max: number): number {
    return value < min ? min : value > max ? max : value;
}

function normalizeModelSize(size: number | undefined): number {
    return size === 384 ? 384 : size === 320 ? 320 : MABM_INPUT_SIZE;
}

export interface Stage1BoxSanityInput {
    rect: BubbleRect; pageWidth: number; pageHeight: number; tapX: number; tapY: number; strokeFillRatio?: number;
}

export interface Stage1BoxSanityResult {
    isBloated: boolean; effectiveRect: BubbleRect; lockSeedToExactTap: boolean;
}

export const STAGE1_BLOATED_MAX_W_RATIO = 0.42;
export const STAGE1_BLOATED_MAX_H_RATIO = 0.36;
export const STAGE1_BLOATED_MAX_AREA_RATIO = 0.14;
export const STAGE1_SPARSE_MIN_AREA_RATIO = 0.055;
export const STAGE1_SPARSE_MAX_STROKE_FILL_RATIO = 0.14;
export const STAGE1_OFFCENTER_MIN_AREA_RATIO = 0.09;
export const STAGE1_OFFCENTER_MAX_OFFSET_RATIO = 0.30;
export const STAGE1_LOCAL_WINDOW_MIN_SIDE = 240;
export const STAGE1_LOCAL_WINDOW_MAX_SIDE = 520;
export const STAGE1_LOCAL_WINDOW_PAGE_RATIO = 0.28;
export const STAGE1_EFFECTIVE_MIN_SIDE = 64;

/** Pure box-geometry sanity clamp for panel-bloated Stage-1 candidates (1:1 parity with Android). */
export function sanitizeStage1CandidateForTapRoi(input: Stage1BoxSanityInput): Stage1BoxSanityResult {
    const { rect, pageWidth, pageHeight, tapX, tapY, strokeFillRatio } = input;
    if (
        !(pageWidth > 0) || !(pageHeight > 0) ||
        !Number.isFinite(tapX) || !Number.isFinite(tapY) ||
        !Number.isFinite(rect.x) || !Number.isFinite(rect.y) ||
        !Number.isFinite(rect.w) || !Number.isFinite(rect.h)
    ) {
        return { isBloated: false, effectiveRect: rect, lockSeedToExactTap: false };
    }
    const safeW = Math.max(1, pageWidth);
    const safeH = Math.max(1, pageHeight);
    const bw = Math.max(0, rect.w);
    const bh = Math.max(0, rect.h);
    const areaRatio = (bw * bh) / (safeW * safeH);
    const tapOffsetRatio = Math.max(Math.abs(tapX - (rect.x + bw * 0.5)) / Math.max(1, bw), Math.abs(tapY - (rect.y + bh * 0.5)) / Math.max(1, bh));
    const isBloated =
        bw > STAGE1_BLOATED_MAX_W_RATIO * safeW ||
        bh > STAGE1_BLOATED_MAX_H_RATIO * safeH ||
        areaRatio > STAGE1_BLOATED_MAX_AREA_RATIO ||
        (areaRatio > STAGE1_OFFCENTER_MIN_AREA_RATIO && Math.min(bw, bh) > STAGE1_LOCAL_WINDOW_MAX_SIDE && tapOffsetRatio > STAGE1_OFFCENTER_MAX_OFFSET_RATIO) ||
        (typeof strokeFillRatio === 'number' && Number.isFinite(strokeFillRatio) && areaRatio > STAGE1_SPARSE_MIN_AREA_RATIO && strokeFillRatio < STAGE1_SPARSE_MAX_STROKE_FILL_RATIO);
    if (!isBloated) {
        return { isBloated: false, effectiveRect: rect, lockSeedToExactTap: false };
    }

    const localSide = Math.min(
        Math.max(STAGE1_LOCAL_WINDOW_MIN_SIDE, Math.min(safeW, safeH) * STAGE1_LOCAL_WINDOW_PAGE_RATIO),
        STAGE1_LOCAL_WINDOW_MAX_SIDE,
    );
    const half = localSide * 0.5;
    const clampedTapX = clamp(tapX, 0, safeW);
    const clampedTapY = clamp(tapY, 0, safeH);
    const winX0 = clamp(clampedTapX - half, 0, safeW);
    const winY0 = clamp(clampedTapY - half, 0, safeH);
    const winX1 = clamp(clampedTapX + half, 0, safeW);
    const winY1 = clamp(clampedTapY + half, 0, safeH);
    const rectX0 = clamp(rect.x, 0, safeW);
    const rectY0 = clamp(rect.y, 0, safeH);
    const rectX1 = clamp(rect.x + bw, rectX0, safeW);
    const rectY1 = clamp(rect.y + bh, rectY0, safeH);

    let ix0 = Math.max(winX0, rectX0);
    let iy0 = Math.max(winY0, rectY0);
    let ix1 = Math.min(winX1, rectX1);
    let iy1 = Math.min(winY1, rectY1);
    const minW = Math.min(STAGE1_EFFECTIVE_MIN_SIDE, safeW);
    const minH = Math.min(STAGE1_EFFECTIVE_MIN_SIDE, safeH);
    if (ix1 - ix0 < minW) {
        const cx = ix1 > ix0 ? (ix0 + ix1) * 0.5 : clampedTapX;
        ix0 = clamp(cx - minW * 0.5, 0, Math.max(0, safeW - minW));
        ix1 = Math.min(safeW, ix0 + minW);
    }
    if (iy1 - iy0 < minH) {
        const cy = iy1 > iy0 ? (iy0 + iy1) * 0.5 : clampedTapY;
        iy0 = clamp(cy - minH * 0.5, 0, Math.max(0, safeH - minH));
        iy1 = Math.min(safeH, iy0 + minH);
    }
    return {
        isBloated: true,
        effectiveRect: { x: ix0, y: iy0, w: ix1 - ix0, h: iy1 - iy0 },
        lockSeedToExactTap: true,
    };
}

export const STAGE1_MULTILOBE_REFINE_MIN_PAGE_LONG_SIDE = 1200;
export const STAGE1_MULTILOBE_REFINE_MIN_AREA_RATIO = 0.040;
export const STAGE1_MULTILOBE_REFINE_MIN_SIDE_RATIO = 0.15;
export const STAGE1_MULTILOBE_REFINE_MIN_TAP_OFFSET_RATIO = 0.16;
export const STAGE1_MULTILOBE_REFINED_MAX_AREA_SHRINK_RATIO = 0.82;

/** Returns true when an off-center large Stage-1 tap box on a downsampled page may have bridged a narrow gap. */
export function shouldRefineOffCenterMultiLobeStage1TapBox(input: Stage1BoxSanityInput): boolean {
    const { rect, pageWidth, pageHeight, tapX, tapY } = input;
    if (
        !Number.isFinite(pageWidth) || !Number.isFinite(pageHeight) ||
        !(pageWidth > 0) || !(pageHeight > 0) ||
        Math.max(pageWidth, pageHeight) <= STAGE1_MULTILOBE_REFINE_MIN_PAGE_LONG_SIDE
    ) return false;
    if (
        !Number.isFinite(tapX) || !Number.isFinite(tapY) ||
        !Number.isFinite(rect.x) || !Number.isFinite(rect.y) ||
        !Number.isFinite(rect.w) || !Number.isFinite(rect.h) || !(rect.w > 0) || !(rect.h > 0)
    ) return false;
    if (sanitizeStage1CandidateForTapRoi(input).isBloated) return false;
    const margin = Math.max(16, Math.min(rect.w, rect.h) * 0.2);
    if (tapX < rect.x - margin || tapX > rect.x + rect.w + margin || tapY < rect.y - margin || tapY > rect.y + rect.h + margin) return false;
    const safeW = Math.max(1, pageWidth);
    const safeH = Math.max(1, pageHeight);
    const areaRatio = (rect.w * rect.h) / (safeW * safeH);
    const tapOffsetRatio = Math.max(Math.abs(tapX - (rect.x + rect.w * 0.5)) / Math.max(1, rect.w), Math.abs(tapY - (rect.y + rect.h * 0.5)) / Math.max(1, rect.h));
    return (
        areaRatio >= STAGE1_MULTILOBE_REFINE_MIN_AREA_RATIO &&
        Math.min(rect.w, rect.h) >= STAGE1_MULTILOBE_REFINE_MIN_SIDE_RATIO * Math.min(safeW, safeH) &&
        tapOffsetRatio >= STAGE1_MULTILOBE_REFINE_MIN_TAP_OFFSET_RATIO
    );
}

/** Adopts a higher-res local seed box only when it cleanly decouples a bridged neighbor while preserving the tap. */
export function selectRefinedStage1TapBox(
    origRect: BubbleRect,
    localSeedRect: BubbleRect | null | undefined,
    tapPoint: { x: number; y: number } | null | undefined,
): BubbleRect {
    if (!localSeedRect || !tapPoint || !Number.isFinite(localSeedRect.w) || !Number.isFinite(localSeedRect.h) || !(localSeedRect.w > 0) || !(localSeedRect.h > 0)) return origRect;
    if (!Number.isFinite(localSeedRect.x) || !Number.isFinite(localSeedRect.y) || !Number.isFinite(tapPoint.x) || !Number.isFinite(tapPoint.y)) return origRect;
    const margin = Math.max(16, Math.min(localSeedRect.w, localSeedRect.h) * 0.2);
    if (
        tapPoint.x < localSeedRect.x - margin || tapPoint.x > localSeedRect.x + localSeedRect.w + margin ||
        tapPoint.y < localSeedRect.y - margin || tapPoint.y > localSeedRect.y + localSeedRect.h + margin
    ) return origRect;
    const origArea = origRect.w * origRect.h;
    const seedArea = localSeedRect.w * localSeedRect.h;
    if (
        origArea > 0 &&
        seedArea <= STAGE1_MULTILOBE_REFINED_MAX_AREA_SHRINK_RATIO * origArea &&
        localSeedRect.w <= origRect.w + 8 &&
        localSeedRect.h <= origRect.h + 8
    ) return localSeedRect;
    return origRect;
}

/**
 * Computes square framing ROI (`scaleMul = 1.48`, `modelSize in {256, 320, 384}`) with
 * Stage-2 R2/R3 rules, bloated Stage-1 box clamping, and `Rev441-P1-3` stale-tap guard.
 */
export function computeNaturalStickerRoi(
    bubbleRect: BubbleRect,
    naturalWidth: number,
    naturalHeight: number,
    tapPoint?: { x: number; y: number } | null,
    scaleMul = 1.48,
    modelSize = MABM_INPUT_SIZE,
    strokeFillRatio?: number,
): NaturalStickerRoi {
    const safeW = Math.max(1, naturalWidth);
    const safeH = Math.max(1, naturalHeight);
    const gridSize = normalizeModelSize(modelSize);
    const pageMinSide = Math.min(safeW, safeH);
    const pageArea = safeW * safeH;

    const hasValidTap = Boolean(tapPoint && Number.isFinite(tapPoint.x) && Number.isFinite(tapPoint.y));
    const margin = Math.max(16, Math.min(bubbleRect.w, bubbleRect.h) * 0.2);
    const insideBubble = Boolean(
        hasValidTap && tapPoint &&
        tapPoint.x >= bubbleRect.x && tapPoint.x <= bubbleRect.x + bubbleRect.w &&
        tapPoint.y >= bubbleRect.y && tapPoint.y <= bubbleRect.y + bubbleRect.h,
    );
    const nearBubble = Boolean(
        hasValidTap && tapPoint &&
        tapPoint.x >= bubbleRect.x - margin && tapPoint.x <= bubbleRect.x + bubbleRect.w + margin &&
        tapPoint.y >= bubbleRect.y - margin && tapPoint.y <= bubbleRect.y + bubbleRect.h + margin,
    );

    const sanity = nearBubble && tapPoint
        ? sanitizeStage1CandidateForTapRoi({
              rect: bubbleRect,
              pageWidth: safeW,
              pageHeight: safeH,
              tapX: tapPoint.x,
              tapY: tapPoint.y,
              strokeFillRatio,
          })
        : { isBloated: false, effectiveRect: bubbleRect, lockSeedToExactTap: false };
    const effectiveRect = sanity.effectiveRect;
    const candLongSide = Math.max(effectiveRect.w, effectiveRect.h);
    const candArea = effectiveRect.w * effectiveRect.h;

    const bubbleCenterX = effectiveRect.x + effectiveRect.w * 0.5;
    const bubbleCenterY = effectiveRect.y + effectiveRect.h * 0.5;
    let cx = sanity.lockSeedToExactTap && tapPoint ? tapPoint.x : bubbleCenterX;
    let cy = sanity.lockSeedToExactTap && tapPoint ? tapPoint.y : bubbleCenterY;
    let roiSpan = Math.max(64, Math.round(candLongSide * scaleMul));
    // Align v4 neural (320/384) Stage-1 tap span floor with tap-centered LP framing (0.45*minSide, cap 768).
    if (gridSize >= 320 && nearBubble) {
        const neuralMinSpan = Math.min(Math.round(0.42 * pageMinSide), Math.min(768, Math.max(64, Math.max(safeW, safeH))));
        if (roiSpan < neuralMinSpan) roiSpan = neuralMinSpan;
    }

    const isGiantCandidate = candLongSide > 0.72 * pageMinSide || candArea > 0.28 * pageArea;
    if (isGiantCandidate) {
        const giantCap = Math.max(64, Math.round(0.74 * pageMinSide));
        if (roiSpan > giantCap) roiSpan = giantCap;
        // Rev441-P1-3: Only pull giant-box center toward tapPoint when tapPoint lies within bubbleRect+margin.
        if (nearBubble && tapPoint) {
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

    let seedX = bubbleCenterX;
    let seedY = bubbleCenterY;
    if (nearBubble && tapPoint) {
        if (!sanity.lockSeedToExactTap && !isGiantCandidate && insideBubble) {
            seedX = 0.70 * tapPoint.x + 0.30 * bubbleCenterX;
            seedY = 0.70 * tapPoint.y + 0.30 * bubbleCenterY;
        } else {
            seedX = tapPoint.x;
            seedY = tapPoint.y;
        }
    }

    return {
        roiX, roiY, roiSpan,
        hdX, hdY, hdW: hdRight - hdX, hdH: hdBottom - hdY,
        tapModelX: clamp(((seedX - roiX) / roiSpan) * gridSize, 0, gridSize - 1),
        tapModelY: clamp(((seedY - roiY) / roiSpan) * gridSize, 0, gridSize - 1),
        ...(hasValidTap && tapPoint ? {
            rawTapModelX: clamp(((tapPoint.x - roiX) / roiSpan) * gridSize, 0, gridSize - 1),
            rawTapModelY: clamp(((tapPoint.y - roiY) / roiSpan) * gridSize, 0, gridSize - 1),
        } : {}),
        modelSize: gridSize,
        pageWidth: safeW,
        pageHeight: safeH,
        bubbleCenterX,
        bubbleCenterY,
    };
}

/** Valid in-page rect `[validX0..validX1) x [validY0..validY1)` inside `256`/`320`/`384` grid. */
export function computeModelValidPageBounds(
    roi: NaturalStickerRoi,
    size = roi.modelSize ?? MABM_INPUT_SIZE,
): ModelValidPageBounds {
    const gridSize = normalizeModelSize(size);
    const safeSpan = Math.max(1e-6, roi.roiSpan);
    let validX0 = clamp(Math.floor(((roi.hdX - roi.roiX) / safeSpan) * gridSize + 0.5), 0, gridSize);
    let validY0 = clamp(Math.floor(((roi.hdY - roi.roiY) / safeSpan) * gridSize + 0.5), 0, gridSize);
    let validX1 = clamp(Math.floor(((roi.hdX + roi.hdW - roi.roiX) / safeSpan) * gridSize + 0.5), validX0, gridSize);
    let validY1 = clamp(Math.floor(((roi.hdY + roi.hdH - roi.roiY) / safeSpan) * gridSize + 0.5), validY0, gridSize);
    if (roi.hdW > 0 && validX1 <= validX0) {
        if (validX0 < gridSize) validX1 = validX0 + 1;
        else validX0 = Math.max(0, gridSize - 1);
    }
    if (roi.hdH > 0 && validY1 <= validY0) {
        if (validY0 < gridSize) validY1 = validY0 + 1;
        else validY0 = Math.max(0, gridSize - 1);
    }
    return { validX0, validY0, validX1, validY1 };
}

export const computeValidMaskBounds = computeModelValidPageBounds;

/**
 * Stage-2 (`R6`): Detects whether a mask on grid `[0, modelSize)` touches any non-physical
 * inner wall (`wallMargin = floor(3 * modelSize / 256 + 0.5)`, i.e. `3@256`, `4@320`, `5@384`).
 */
export function detectInnerWallHit(
    bounds: { minX: number; minY: number; maxX: number; maxY: number },
    roi: NaturalStickerRoi,
    pageWidth?: number,
    pageHeight?: number,
    modelSize = roi.modelSize ?? MABM_INPUT_SIZE,
): InnerWallHit {
    const pw = pageWidth ?? roi.pageWidth ?? 0;
    const ph = pageHeight ?? roi.pageHeight ?? 0;
    if (!(pw > 0) || !(ph > 0)) {
        return { hit: false, left: false, right: false, top: false, bottom: false };
    }
    const gridSize = normalizeModelSize(modelSize);
    const wallMargin = Math.floor((3 * gridSize) / 256 + 0.5);
    const pageEdgeEps = Math.max(4, 0.015 * Math.min(pw, ph));
    const left = bounds.minX <= wallMargin && roi.roiX > pageEdgeEps;
    const top = bounds.minY <= wallMargin && roi.roiY > pageEdgeEps;
    const right = bounds.maxX >= gridSize - 1 - wallMargin && roi.roiX + roi.roiSpan < pw - pageEdgeEps;
    const bottom = bounds.maxY >= gridSize - 1 - wallMargin && roi.roiY + roi.roiSpan < ph - pageEdgeEps;
    return { hit: left || right || top || bottom, left, right, top, bottom };
}

/**
 * Stage-2 (`R6`): Anchored inner-wall expansion (`modelSize in {256, 320, 384}`):
 * single-wall `1.42x` anchored at `±0.14 * oldSpan`; dual-wall `1.52x` + `40%` center pull.
 */
export function computeExpandedNaturalStickerRoi(
    roi: NaturalStickerRoi,
    bounds: { minX: number; minY: number; maxX: number; maxY: number },
    pageWidth?: number,
    pageHeight?: number,
    bubbleCenter?: { x: number; y: number } | null,
    modelSize = roi.modelSize ?? MABM_INPUT_SIZE,
): NaturalStickerRoi | null {
    const pw = Math.max(1, pageWidth ?? roi.pageWidth ?? roi.hdX + roi.hdW);
    const ph = Math.max(1, pageHeight ?? roi.pageHeight ?? roi.hdY + roi.hdH);
    const gridSize = normalizeModelSize(modelSize);
    const oldSpan = roi.roiSpan;
    if (!Number.isFinite(oldSpan) || oldSpan <= 0) return null;

    const hit = detectInnerWallHit(bounds, roi, pw, ph, gridSize);
    if (!hit.hit) return null;

    const roiCx = roi.roiX + oldSpan * 0.5;
    const roiCy = roi.roiY + oldSpan * 0.5;
    const tapNatX = roi.roiX + (roi.tapModelX / gridSize) * oldSpan;
    const tapNatY = roi.roiY + (roi.tapModelY / gridSize) * oldSpan;

    const effectiveCenter =
        bubbleCenter !== undefined
            ? bubbleCenter
            : typeof roi.bubbleCenterX === 'number' && Number.isFinite(roi.bubbleCenterX) &&
                typeof roi.bubbleCenterY === 'number' && Number.isFinite(roi.bubbleCenterY)
              ? { x: roi.bubbleCenterX, y: roi.bubbleCenterY }
              : null;

    const dualX = hit.left && hit.right;
    const dualY = hit.top && hit.bottom;
    const expandMul = dualX || dualY ? 1.52 : 1.42;
    const maxPageSpan = Math.max(64, Math.max(pw, ph));
    const newSpan = clamp(Math.round(oldSpan * expandMul), oldSpan, Math.max(oldSpan, maxPageSpan));
    const half = newSpan * 0.5;
    const scale = oldSpan / gridSize;

    let targetCx = roiCx;
    if (dualX) {
        targetCx = effectiveCenter ? 0.60 * roiCx + 0.40 * clamp(effectiveCenter.x, 0, pw) : roiCx;
    } else if (hit.left) {
        const maskRightNat = roi.roiX + bounds.maxX * scale;
        targetCx = maskRightNat + 0.14 * oldSpan - half;
    } else if (hit.right) {
        const maskLeftNat = roi.roiX + bounds.minX * scale;
        targetCx = maskLeftNat - 0.14 * oldSpan + half;
    }

    let targetCy = roiCy;
    if (dualY) {
        targetCy = effectiveCenter ? 0.60 * roiCy + 0.40 * clamp(effectiveCenter.y, 0, ph) : roiCy;
    } else if (hit.top) {
        const maskBottomNat = roi.roiY + bounds.maxY * scale;
        targetCy = maskBottomNat + 0.14 * oldSpan - half;
    } else if (hit.bottom) {
        const maskTopNat = roi.roiY + bounds.minY * scale;
        targetCy = maskTopNat - 0.14 * oldSpan + half;
    }

    const newCx = clamp(targetCx, 0, pw);
    const newCy = clamp(targetCy, 0, ph);
    if (newSpan <= oldSpan + 1 && Math.abs(newCx - roiCx) < 1e-3 && Math.abs(newCy - roiCy) < 1e-3) {
        return null;
    }

    const roiX = Math.round(newCx - half);
    const roiY = Math.round(newCy - half);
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
        tapModelX: clamp(((tapNatX - roiX) / newSpan) * gridSize, 0, gridSize - 1),
        tapModelY: clamp(((tapNatY - roiY) / newSpan) * gridSize, 0, gridSize - 1),
        modelSize: gridSize,
        pageWidth: pw,
        pageHeight: ph,
        bubbleCenterX: effectiveCenter ? effectiveCenter.x : roi.bubbleCenterX,
        bubbleCenterY: effectiveCenter ? effectiveCenter.y : roi.bubbleCenterY,
    };
}

/** Returns true if `colorFilter` activates any pixel-changing color stage. */
export function hasActiveStickerColorFilter(filter: ReaderCustomFilterLike | null | undefined): boolean {
    if (!filter) return false;
    if (filter.mangaFilter) {
        const mf = sanitizeMangaFilter(filter.mangaFilter);
        if (mf.level.enabled || mf.hsv.enabled || mf.colorSelect.enabled || mf.monochrome.enabled || mf.colorTone.enabled) return true;
    }
    if (filter.brightness?.enabled && Number(filter.brightness.value) !== 100) return true;
    if (filter.contrast?.enabled && Number(filter.contrast.value) !== 100) return true;
    if (filter.saturate?.enabled && Number(filter.saturate.value) !== 100) return true;
    if (filter.hue?.enabled && Number(filter.hue.value) !== 0) return true;
    return filter.sepia === true || filter.grayscale === true || filter.invert === true;
}

/**
 * Applies `mangaFilter` + basic `customFilter` ONLY to sticker foreground pixels
 * (`snappedAlpha[i] > 0`), matching `WebGLFilterRenderer` formulas bit-for-bit
 * while leaving the independent shadow layer untouched (`Rev44-P1-2`).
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

        if (hsvEnabled) [r, g, b] = applyHsvPixel(r, g, b, mangaFilter.hsv.hue, mangaFilter.hsv.saturation, mangaFilter.hsv.value);
        if (selectEnabled) {
            [r, g, b] = applyColorSelectPixel(r, g, b, mangaFilter.colorSelect.hue, mangaFilter.colorSelect.range, mangaFilter.colorSelect.curve);
        }
        if (monoEnabled) {
            const luma = 0.2126 * r + 0.7152 * g + 0.0722 * b;
            r += (luma * context.monoTint[0] - r) * monoAmount;
            g += (luma * context.monoTint[1] - g) * monoAmount;
            b += (luma * context.monoTint[2] - b) * monoAmount;
        }
        if (toneEnabled) {
            const gray = 0.2126 * r + 0.7152 * g + 0.0722 * b;
            const baseR = r + (gray - r) * toneDesat, baseG = g + (gray - g) * toneDesat, baseB = b + (gray - b) * toneDesat;
            const toneR = context.toneDark[0] + (context.toneLight[0] - context.toneDark[0]) * gray;
            const toneG = context.toneDark[1] + (context.toneLight[1] - context.toneDark[1]) * gray;
            const toneB = context.toneDark[2] + (context.toneLight[2] - context.toneDark[2]) * gray;
            r = baseR + (toneR - baseR) * toneAmount;
            g = baseG + (toneG - baseG) * toneAmount;
            b = baseB + (toneB - baseB) * toneAmount;
        }

        r = (r * brightnessFactor - 0.5) * contrastFactor + 0.5;
        g = (g * brightnessFactor - 0.5) * contrastFactor + 0.5;
        b = (b * brightnessFactor - 0.5) * contrastFactor + 0.5;

        if (satFactor !== 1) {
            const gray = 0.2126 * r + 0.7152 * g + 0.0722 * b;
            r = gray + (r - gray) * satFactor;
            g = gray + (g - gray) * satFactor;
            b = gray + (b - gray) * satFactor;
        }
        if (hasHue) [r, g, b] = applyBasicHueMatrix(r, g, b, context.hue);
        if (context.sepia) {
            const sr = 0.393 * r + 0.769 * g + 0.189 * b;
            const sg = 0.349 * r + 0.686 * g + 0.168 * b;
            const sb = 0.272 * r + 0.534 * g + 0.131 * b;
            r = sr; g = sg; b = sb;
        }
        if (context.grayscale) {
            const gray = 0.2126 * r + 0.7152 * g + 0.0722 * b;
            r = gray; g = gray; b = gray;
        }
        if (context.invert) { r = 1 - r; g = 1 - g; b = 1 - b; }

        fgRgba[p] = Math.round(clamp(r, 0, 1) * 255);
        fgRgba[p + 1] = Math.round(clamp(g, 0, 1) * 255);
        fgRgba[p + 2] = Math.round(clamp(b, 0, 1) * 255);
    }
}

function blendChannel(dst: number, src: number, mode: string): number {
    switch (mode) {
        case 'multiply': return dst * src;
        case 'screen': return 1 - (1 - dst) * (1 - src);
        case 'overlay': return dst < 0.5 ? 2 * dst * src : 1 - 2 * (1 - dst) * (1 - src);
        case 'darken': return dst < src ? dst : src;
        case 'lighten': return dst > src ? dst : src;
        default: return src;
    }
}

function applyRgbaTintToForeground(
    fgRgba: Uint8ClampedArray,
    fgAlpha: Uint8Array,
    tint: StickerRgbaTint,
): void {
    const tintAlpha = clamp(tint.alpha / 100, 0, 1);
    const tintR = clamp(tint.red, 0, 255) / 255;
    const tintG = clamp(tint.green, 0, 255) / 255;
    const tintB = clamp(tint.blue, 0, 255) / 255;
    const tintMode = (tint.blendMode || 'normal').toLowerCase();
    const inv255 = 1 / 255;

    for (let i = 0; i < fgAlpha.length; i += 1) {
        if (fgAlpha[i] === 0) continue;
        const p = i * 4;
        const nr = fgRgba[p] * inv255;
        const ng = fgRgba[p + 1] * inv255;
        const nb = fgRgba[p + 2] * inv255;
        fgRgba[p] = Math.round(clamp((1 - tintAlpha) * nr + tintAlpha * blendChannel(nr, tintR, tintMode), 0, 1) * 255);
        fgRgba[p + 1] = Math.round(clamp((1 - tintAlpha) * ng + tintAlpha * blendChannel(ng, tintG, tintMode), 0, 1) * 255);
        fgRgba[p + 2] = Math.round(clamp((1 - tintAlpha) * nb + tintAlpha * blendChannel(nb, tintB, tintMode), 0, 1) * 255);
    }
}

function zeroFourCorners(rgba: Uint8ClampedArray, width: number, height: number): void {
    if (width <= 0 || height <= 0) return;
    const zeroAt = (idx: number) => {
        const p = idx * 4;
        rgba[p] = rgba[p + 1] = rgba[p + 2] = rgba[p + 3] = 0;
    };
    zeroAt(0);
    zeroAt(width - 1);
    zeroAt((height - 1) * width);
    zeroAt(width * height - 1);
}

/** Bilinear pixel-center downsampler for `320`/`384 -> 256` classic WASM fallback. */
export function downsampleSquareRgba(
    src: Uint8ClampedArray | Uint8Array,
    srcSize: number,
    dstSize: number,
): Uint8ClampedArray {
    const out = new Uint8ClampedArray(dstSize * dstSize * 4);
    if (srcSize <= 0 || dstSize <= 0 || src.byteLength < srcSize * srcSize * 4) {
        return out;
    }
    if (srcSize === dstSize) {
        out.set(src.subarray(0, dstSize * dstSize * 4));
        return out;
    }
    const maxSrc = srcSize - 1;
    const scale = srcSize / dstSize;
    for (let dy = 0; dy < dstSize; dy += 1) {
        const sy = clamp((dy + 0.5) * scale - 0.5, 0, maxSrc);
        const y0 = Math.floor(sy);
        const y1 = y0 < maxSrc ? y0 + 1 : maxSrc;
        const fy = sy - y0;
        const wy0 = 1 - fy;
        const row0 = y0 * srcSize;
        const row1 = y1 * srcSize;
        const dstRow = dy * dstSize;
        for (let dx = 0; dx < dstSize; dx += 1) {
            const sx = clamp((dx + 0.5) * scale - 0.5, 0, maxSrc);
            const x0 = Math.floor(sx);
            const x1 = x0 < maxSrc ? x0 + 1 : maxSrc;
            const fx = sx - x0;
            const wx0 = 1 - fx;
            const w00 = wx0 * wy0;
            const w10 = fx * wy0;
            const w01 = wx0 * fy;
            const w11 = fx * fy;
            const p00 = (row0 + x0) * 4;
            const p10 = (row0 + x1) * 4;
            const p01 = (row1 + x0) * 4;
            const p11 = (row1 + x1) * 4;
            const dp = (dstRow + dx) * 4;
            out[dp] = Math.round(src[p00] * w00 + src[p10] * w10 + src[p01] * w01 + src[p11] * w11);
            out[dp + 1] = Math.round(src[p00 + 1] * w00 + src[p10 + 1] * w10 + src[p01 + 1] * w01 + src[p11 + 1] * w11);
            out[dp + 2] = Math.round(src[p00 + 2] * w00 + src[p10 + 2] * w10 + src[p01 + 2] * w01 + src[p11 + 2] * w11);
            out[dp + 3] = Math.round(src[p00 + 3] * w00 + src[p10 + 3] * w10 + src[p01 + 3] * w01 + src[p11 + 3] * w11);
        }
    }
    return out;
}

function copyCropWindowStraight(
    srcRgba: Uint8ClampedArray | Uint8Array,
    srcW: number,
    srcH: number,
    cropX: number,
    cropY: number,
    cropW: number,
    cropH: number,
): Uint8ClampedArray {
    const out = new Uint8ClampedArray(cropW * cropH * 4);
    for (let y = 0; y < cropH; y += 1) {
        const sy = cropY + y;
        const dstRow = y * cropW;
        for (let x = 0; x < cropW; x += 1) {
            const sx = cropX + x;
            const dstP = (dstRow + x) * 4;
            if (sx >= 0 && sx < srcW && sy >= 0 && sy < srcH) {
                const srcP = (sy * srcW + sx) * 4;
                const a = srcRgba[srcP + 3] ?? 255;
                if (a >= 255) {
                    out[dstP] = srcRgba[srcP];
                    out[dstP + 1] = srcRgba[srcP + 1];
                    out[dstP + 2] = srcRgba[srcP + 2];
                } else {
                    const invA = 255 - a;
                    out[dstP] = Math.round((srcRgba[srcP] * a + 255 * invA) / 255);
                    out[dstP + 1] = Math.round((srcRgba[srcP + 1] * a + 255 * invA) / 255);
                    out[dstP + 2] = Math.round((srcRgba[srcP + 2] * a + 255 * invA) / 255);
                }
                out[dstP + 3] = 255;
            } else {
                out[dstP] = out[dstP + 1] = out[dstP + 2] = out[dstP + 3] = 255;
            }
        }
    }
    return out;
}

/** Manual long-press / right-click local loupe rounded-capsule fallback for blank artwork regions. */
function renderManualRoundedCapsuleSticker(
    input: NaturalStickerRenderInput,
    gridSize: number,
    validBounds: ModelValidPageBounds,
    usedNeuralModel: boolean,
    probSticker: Float32Array,
    probRim: Float32Array | null,
    probNeckWall: Float32Array | null,
): NaturalStickerRenderOutput | null {
    const { roi, hdRgba, hdPixelWidth, hdPixelHeight } = input;
    if (!hdRgba || !hdPixelWidth || !hdPixelHeight || hdPixelWidth <= 0 || hdPixelHeight <= 0) {
        return null;
    }
    const halfSpan = Math.round((92 * gridSize) / 256);
    const minX = clamp(Math.floor(roi.tapModelX - halfSpan), validBounds.validX0, Math.max(validBounds.validX0, validBounds.validX1 - 1));
    const minY = clamp(Math.floor(roi.tapModelY - halfSpan), validBounds.validY0, Math.max(validBounds.validY0, validBounds.validY1 - 1));
    const maxX = clamp(Math.ceil(roi.tapModelX + halfSpan), minX + 1, validBounds.validX1);
    const maxY = clamp(Math.ceil(roi.tapModelY + halfSpan), minY + 1, validBounds.validY1);

    const natLeft = clamp(roi.roiX + (minX / gridSize) * roi.roiSpan, roi.hdX, roi.hdX + roi.hdW - 1);
    const natTop = clamp(roi.roiY + (minY / gridSize) * roi.roiSpan, roi.hdY, roi.hdY + roi.hdH - 1);
    const natRight = clamp(roi.roiX + (maxX / gridSize) * roi.roiSpan, natLeft + 1, roi.hdX + roi.hdW);
    const natBottom = clamp(roi.roiY + (maxY / gridSize) * roi.roiSpan, natTop + 1, roi.hdY + roi.hdH);
    const tightNaturalRect: BubbleRect = { x: natLeft, y: natTop, w: natRight - natLeft, h: natBottom - natTop };

    const pxScaleX = hdPixelWidth / Math.max(1, roi.hdW);
    const pxScaleY = hdPixelHeight / Math.max(1, roi.hdH);
    const px0 = clamp(Math.floor((natLeft - roi.hdX) * pxScaleX), 0, hdPixelWidth - 1);
    const py0 = clamp(Math.floor((natTop - roi.hdY) * pxScaleY), 0, hdPixelHeight - 1);
    const px1 = clamp(Math.ceil((natRight - roi.hdX) * pxScaleX), px0 + 1, hdPixelWidth);
    const py1 = clamp(Math.ceil((natBottom - roi.hdY) * pxScaleY), py0 + 1, hdPixelHeight);
    const tightW = Math.max(1, px1 - px0);
    const tightH = Math.max(1, py1 - py0);
    const pad = NO_SHADOW_PAD;
    const outW = tightW + pad * 2;
    const outH = tightH + pad * 2;
    const fgRgba = copyCropWindowStraight(hdRgba, hdPixelWidth, hdPixelHeight, px0 - pad, py0 - pad, outW, outH);
    const alpha = new Uint8Array(outW * outH);

    const rx = Math.max(4, tightW * 0.5 - 2);
    const ry = Math.max(4, tightH * 0.5 - 2);
    const cornerR = Math.min(rx, ry) * 0.42;
    const innerX = Math.max(0, rx - cornerR);
    const innerY = Math.max(0, ry - cornerR);
    const cx = pad + tightW * 0.5;
    const cy = pad + tightH * 0.5;

    for (let y = 0; y < outH; y += 1) {
        const dy = Math.abs(y + 0.5 - cy);
        const qy = Math.max(0, dy - innerY);
        const row = y * outW;
        for (let x = 0; x < outW; x += 1) {
            const dx = Math.abs(x + 0.5 - cx);
            const qx = Math.max(0, dx - innerX);
            const dist = Math.hypot(qx, qy) - cornerR;
            const a = clamp(0.5 - dist * 0.5, 0, 1);
            alpha[row + x] = Math.round(a * 255);
        }
    }

    if (hasActiveStickerColorFilter(input.colorFilter)) {
        applyColorFilterToStickerForeground(fgRgba, alpha, input.colorFilter!);
    }
    if (input.rgbaTint && input.rgbaTint.enabled && input.rgbaTint.alpha > 0) {
        applyRgbaTintToForeground(fgRgba, alpha, input.rgbaTint);
    }
    for (let i = 0; i < alpha.length; i += 1) {
        const p = i * 4;
        const a = alpha[i];
        fgRgba[p + 3] = a;
        if (a === 0) fgRgba[p] = fgRgba[p + 1] = fgRgba[p + 2] = 0;
    }
    zeroFourCorners(fgRgba, outW, outH);

    return {
        rgbaBuffer: fgRgba.buffer as ArrayBuffer,
        width: outW, height: outH, tightWidth: tightW, tightHeight: tightH,
        padLeft: pad, padTop: pad, padRight: pad, padBottom: pad,
        tightNaturalRect, usedNeuralModel, gridSize, probSticker, probRim, probNeckWall,
    };
}

/**
 * Full worker-side natural bubble sticker synthesis pipeline delegating 100% of
 * neural inference, Stage-3 barrier/gating, Stage-4 dual-head guided cutout, and
 * 3-pass O(1) drop-shadow math to `bubble_core.wasm`.
 */
export function renderNaturalBubbleSticker(
    input: NaturalStickerRenderInput,
    wasm: BubbleCoreWasm | null,
): NaturalStickerRenderOutput | null {
    const { roi, hdRgba, hdPixelWidth, hdPixelHeight, modelRgba } = input;
    const stage3Only = input.stage3Only === true;
    if (!wasm || !(roi.hdW > 0) || !(roi.hdH > 0)) {
        return null;
    }
    if (!stage3Only && (!hdRgba || !(hdPixelWidth && hdPixelWidth > 0) || !(hdPixelHeight && hdPixelHeight > 0))) {
        return null;
    }

    const inputGridSize =
        roi.modelSize === 384 || (roi.modelSize === undefined && modelRgba.byteLength === 384 * 384 * 4)
            ? 384
            : roi.modelSize === 320 || (roi.modelSize === undefined && modelRgba.byteLength === 320 * 320 * 4)
              ? 320
              : MABM_INPUT_SIZE;
    if (modelRgba.byteLength < inputGridSize * inputGridSize * 4) {
        return null;
    }

    const loadedGrid = wasm.modelInputSize();
    const loadedInChannels = wasm.modelInChannels();
    const loadedArchId = wasm.modelArchId();
    const hasUsableNeuralModel =
        (loadedGrid === 256 || loadedGrid === 320 || loadedGrid === 384) &&
        loadedGrid === inputGridSize &&
        (loadedInChannels === 4 || loadedInChannels === 5);

    let gridSize = inputGridSize;
    let activeModelRgba: Uint8ClampedArray | Uint8Array = modelRgba;
    let activeTapX = roi.tapModelX;
    let activeTapY = roi.tapModelY;
    let activeRoi: NaturalStickerRoi = roi;

    const switchToClassic256Grid = (): ModelValidPageBounds => {
        if (gridSize !== MABM_INPUT_SIZE) {
            const scale = MABM_INPUT_SIZE / gridSize;
            activeModelRgba = downsampleSquareRgba(modelRgba, gridSize, MABM_INPUT_SIZE);
            activeTapX = clamp(roi.tapModelX * scale, 0, MABM_INPUT_SIZE - 1);
            activeTapY = clamp(roi.tapModelY * scale, 0, MABM_INPUT_SIZE - 1);
            gridSize = MABM_INPUT_SIZE;
            activeRoi = { ...roi, modelSize: MABM_INPUT_SIZE, tapModelX: activeTapX, tapModelY: activeTapY };
        }
        return computeModelValidPageBounds(activeRoi, MABM_INPUT_SIZE);
    };

    const invertLuma = input.invertLuma === true;
    let probSticker: Float32Array;
    let probRim: Float32Array | null = null;
    let probNeckWall: Float32Array | null = null;
    let usedNeuralModel = false;
    const runClassicFallback = (): Float32Array => {
        const classicValid = switchToClassic256Grid();
        probRim = null;
        probNeckWall = null;
        usedNeuralModel = false;
        return wasm.classicFallbackMaskClipped(activeModelRgba, activeTapX, activeTapY, classicValid, invertLuma);
    };

    if (
        input.cachedProbSticker &&
        input.cachedGridSize === gridSize &&
        input.cachedProbSticker.length === gridSize * gridSize &&
        hasOnlyFiniteValues(input.cachedProbSticker)
    ) {
        const planeN = gridSize * gridSize;
        probSticker = input.cachedProbSticker;
        probRim = input.cachedProbRim?.length === planeN && hasOnlyFiniteValues(input.cachedProbRim) ? input.cachedProbRim : null;
        probNeckWall = input.cachedProbNeckWall?.length === planeN && hasOnlyFiniteValues(input.cachedProbNeckWall) ? input.cachedProbNeckWall : null;
        usedNeuralModel = Boolean(input.cachedUsedNeural);
    } else if (
        !hasUsableNeuralModel &&
        input.cachedProbSticker &&
        input.cachedGridSize === MABM_INPUT_SIZE &&
        input.cachedProbSticker.length === MABM_INPUT_SIZE * MABM_INPUT_SIZE &&
        hasOnlyFiniteValues(input.cachedProbSticker)
    ) {
        switchToClassic256Grid();
        probSticker = input.cachedProbSticker;
        probRim = input.cachedProbRim?.length === MABM_INPUT_SIZE * MABM_INPUT_SIZE && hasOnlyFiniteValues(input.cachedProbRim) ? input.cachedProbRim : null;
        usedNeuralModel = Boolean(input.cachedUsedNeural);
    } else if (hasUsableNeuralModel) {
        if (loadedInChannels === 5 || loadedArchId >= 4) {
            const tensor = wasm.buildMicroUNetInputRgbaV4(activeModelRgba, gridSize, loadedInChannels, activeTapX, activeTapY, invertLuma);
            const v4 = wasm.forwardV4(tensor);
            if (
                hasOnlyFiniteValues(v4.sticker) &&
                (!v4.ownRim || hasOnlyFiniteValues(v4.ownRim)) &&
                (!v4.neckWall || hasOnlyFiniteValues(v4.neckWall))
            ) {
                probSticker = v4.sticker;
                probRim = v4.ownRim;
                probNeckWall = v4.neckWall;
                usedNeuralModel = true;
            } else {
                probSticker = runClassicFallback();
            }
        } else {
            const tensor = wasm.buildMicroUNetInputRgba(activeModelRgba, gridSize, activeTapX, activeTapY, invertLuma);
            const dual = wasm.forwardDual(tensor);
            if (hasOnlyFiniteValues(dual.sticker) && (!dual.ownRim || hasOnlyFiniteValues(dual.ownRim))) {
                probSticker = dual.sticker;
                probRim = dual.ownRim;
                usedNeuralModel = true;
            } else {
                probSticker = runClassicFallback();
            }
        }
    } else {
        probSticker = runClassicFallback();
    }

    const stage3Valid = computeModelValidPageBounds(activeRoi, gridSize);
    const stage3Margin = Math.max(2, Math.round((3 * gridSize) / 256));
    const stage3Params = {
        probSticker, probRim, probOwnRim: probRim, probNeckWall,
        guideRgba: activeModelRgba, size: gridSize, invertLuma,
        isDarkBubble: (input.bubbleKind === 'dark' ? 1 : 2) as 1 | 2,
        tapX: activeTapX, tapY: activeTapY, probThreshold: 0.45, marginPx: stage3Margin, suppressForeign: true,
        validX0: stage3Valid.validX0, validY0: stage3Valid.validY0, validX1: stage3Valid.validX1, validY1: stage3Valid.validY1,
    };
    const stage3 =
        probNeckWall !== null || (usedNeuralModel && (loadedArchId >= 4 || loadedInChannels === 5))
            ? wasm.extractTightBoundsV4(stage3Params)
            : wasm.extractTightBubbleBoundsClipped(stage3Params);

    const minArea = Math.floor(24 * (gridSize / 256) * (gridSize / 256) + 0.5);
    let stage3Accepted = Boolean(
        stage3 && stage3.area >= minArea && stage3.maxX > stage3.minX && stage3.maxY > stage3.minY,
    );
    // Reject bbox-corner false pops when center-pull shifted the seed away from raw user tap and raw tap sits outside mask.
    if (stage3Accepted && stage3 && typeof roi.rawTapModelX === 'number' && typeof roi.rawTapModelY === 'number') {
        const rx = clamp(roi.rawTapModelX * (gridSize / inputGridSize), 0, gridSize - 1);
        const ry = clamp(roi.rawTapModelY * (gridSize / inputGridSize), 0, gridSize - 1);
        if (Math.hypot(rx - activeTapX, ry - activeTapY) > 4) {
            const cx = Math.round(rx), cy = Math.round(ry), rTap = Math.max(3, Math.round((4 * gridSize) / 320));
            let maxRawP = 0;
            for (let y = Math.max(0, cy - rTap); y <= Math.min(gridSize - 1, cy + rTap); y += 1)
                for (let x = Math.max(0, cx - rTap); x <= Math.min(gridSize - 1, cx + rTap); x += 1)
                    if (stage3.cleanedSticker[y * gridSize + x] > maxRawP) maxRawP = stage3.cleanedSticker[y * gridSize + x];
            if (maxRawP < 0.25) stage3Accepted = false;
        }
    }

    if (!stage3Accepted || !stage3) {
        if (input.allowManualFallback === true) {
            return renderManualRoundedCapsuleSticker(
                activeRoi === roi ? input : { ...input, roi: activeRoi },
                gridSize,
                stage3Valid,
                usedNeuralModel,
                probSticker,
                probRim,
                probNeckWall,
            );
        }
        return null;
    }

    // Map Stage-3 exclusive bounds [minX, maxX) x [minY, maxY) into natural coords & R6 metrics.
    const scale = activeRoi.roiSpan / gridSize;
    const natLeft = clamp(activeRoi.roiX + stage3.minX * scale, activeRoi.hdX, activeRoi.hdX + activeRoi.hdW - 1);
    const natTop = clamp(activeRoi.roiY + stage3.minY * scale, activeRoi.hdY, activeRoi.hdY + activeRoi.hdH - 1);
    const natRight = clamp(activeRoi.roiX + stage3.maxX * scale, natLeft + 1, activeRoi.hdX + activeRoi.hdW);
    const natBottom = clamp(activeRoi.roiY + stage3.maxY * scale, natTop + 1, activeRoi.hdY + activeRoi.hdH);
    const tightNaturalRect: BubbleRect = { x: natLeft, y: natTop, w: natRight - natLeft, h: natBottom - natTop };
    const stage3TightW = Math.max(1, stage3.maxX - stage3.minX) * scale;
    const stage3TightH = Math.max(1, stage3.maxY - stage3.minY) * scale;
    const stage3EffArea = stage3.area * scale * scale;
    const stage3Aspect = Math.max(stage3TightW / stage3TightH, stage3TightH / stage3TightW);

    if (stage3Only) {
        return {
            rgbaBuffer: new ArrayBuffer(0),
            width: 0, height: 0, tightWidth: 0, tightHeight: 0,
            padLeft: 0, padTop: 0, padRight: 0, padBottom: 0,
            tightNaturalRect, usedNeuralModel, gridSize, probSticker, probRim, probNeckWall,
            stage3EffArea, stage3Aspect,
        };
    }

    // Stage-2 (R6): Anchored inner-wall expansion (coordinated up to MAX_WALL_HIT_EXPANSION_HOPS = 2).
    if (input.allowExpand === true) {
        const bubbleCenter =
            input.bubbleCenter !== undefined
                ? input.bubbleCenter
                : typeof activeRoi.bubbleCenterX === 'number' && Number.isFinite(activeRoi.bubbleCenterX) &&
                    typeof activeRoi.bubbleCenterY === 'number' && Number.isFinite(activeRoi.bubbleCenterY)
                  ? { x: activeRoi.bubbleCenterX, y: activeRoi.bubbleCenterY }
                  : null;
        const expandRoi = computeExpandedNaturalStickerRoi(activeRoi, stage3, activeRoi.pageWidth, activeRoi.pageHeight, bubbleCenter, gridSize);
        if (expandRoi) {
            return {
                rgbaBuffer: new ArrayBuffer(0),
                width: 0, height: 0, tightWidth: 0, tightHeight: 0,
                padLeft: 0, padTop: 0, padRight: 0, padBottom: 0,
                tightNaturalRect, usedNeuralModel, gridSize, probSticker, probRim, probNeckWall,
                stage3EffArea, stage3Aspect, expandRoi,
            };
        }
    }

    if (!hdRgba || !(hdPixelWidth && hdPixelWidth > 0) || !(hdPixelHeight && hdPixelHeight > 0)) {
        return null;
    }
    const pxScaleX = hdPixelWidth / Math.max(1, roi.hdW);
    const pxScaleY = hdPixelHeight / Math.max(1, roi.hdH);
    const px0 = clamp(Math.floor((natLeft - roi.hdX) * pxScaleX), 0, hdPixelWidth - 1);
    const py0 = clamp(Math.floor((natTop - roi.hdY) * pxScaleY), 0, hdPixelHeight - 1);
    const px1 = clamp(Math.ceil((natRight - roi.hdX) * pxScaleX), px0 + 1, hdPixelWidth);
    const py1 = clamp(Math.ceil((natBottom - roi.hdY) * pxScaleY), py0 + 1, hdPixelHeight);
    const tightW = Math.max(1, px1 - px0);
    const tightH = Math.max(1, py1 - py0);

    const shadowEnabled = input.shadowEnabled !== false;
    const padLeft = shadowEnabled ? WASM_SHADOW_PAD_X : NO_SHADOW_PAD;
    const padRight = shadowEnabled ? WASM_SHADOW_PAD_X : NO_SHADOW_PAD;
    const padTop = shadowEnabled ? WASM_SHADOW_PAD_TOP : NO_SHADOW_PAD;
    const padBottom = shadowEnabled ? WASM_SHADOW_PAD_BOTTOM : NO_SHADOW_PAD;
    const cropX = px0 - padLeft;
    const cropY = py0 - padTop;
    const cropW = tightW + padLeft + padRight;
    const cropH = tightH + padTop + padBottom;

    const roiXhd = (roi.roiX - roi.hdX) * pxScaleX;
    const roiYhd = (roi.roiY - roi.hdY) * pxScaleY;
    const roiSpanHd = roi.roiSpan * ((pxScaleX + pxScaleY) * 0.5);
    const isDarkBubble = stage3.isDarkBubble || input.bubbleKind === 'dark';

    const useColorFilter = hasActiveStickerColorFilter(input.colorFilter);
    const useTint = Boolean(input.rgbaTint && input.rgbaTint.enabled && input.rgbaTint.alpha > 0);

    const baseCutoutParams = {
        srcRgba: hdRgba, srcW: hdPixelWidth, srcH: hdPixelHeight,
        probSticker: stage3.cleanedSticker, probRim: stage3.cleanedRim, gridSize,
        roiX: roiXhd, roiY: roiYhd, roiSpan: roiSpanHd,
        cropX, cropY, cropW, cropH, validW: hdPixelWidth, validH: hdPixelHeight,
        isDarkBubble, invertLuma,
    };

    let outRgba: Uint8ClampedArray;
    if (!useColorFilter && !useTint) {
        // Fast path: single C++17 WASM Stage-4 + drop-shadow pass (returns straight-alpha RGBA with 4 cleared corners).
        outRgba = wasm.applyGuidedStickerCutoutDualClipped({
            ...baseCutoutParams,
            dropShadow: shadowEnabled,
        });
    } else {
        // Rev44-P1-2: Compute uncolored Stage-4 foreground alpha (and optional C++ shadow alpha)
        // in WASM, then apply colorFilter / rgbaTint strictly to foreground pixels (never shadow). INVARIANT(§6.9)
        const fgCutout = wasm.applyGuidedStickerCutoutDualClipped({
            ...baseCutoutParams,
            dropShadow: false,
        });
        const pixelCount = cropW * cropH;
        const fgAlpha = new Uint8Array(pixelCount);
        for (let i = 0; i < pixelCount; i += 1) {
            fgAlpha[i] = fgCutout[i * 4 + 3];
        }

        const withShadow = shadowEnabled
            ? wasm.applyGuidedStickerCutoutDualClipped({
                  ...baseCutoutParams,
                  dropShadow: true,
              })
            : null;

        outRgba = copyCropWindowStraight(hdRgba, hdPixelWidth, hdPixelHeight, cropX, cropY, cropW, cropH);
        if (useColorFilter) {
            applyColorFilterToStickerForeground(outRgba, fgAlpha, input.colorFilter!);
        }
        if (useTint && input.rgbaTint) {
            applyRgbaTintToForeground(outRgba, fgAlpha, input.rgbaTint);
        }

        for (let i = 0; i < pixelCount; i += 1) {
            const p = i * 4;
            const aF = fgAlpha[i];
            const outA = withShadow ? withShadow[p + 3] : aF;
            if (outA === 0) {
                outRgba[p] = outRgba[p + 1] = outRgba[p + 2] = outRgba[p + 3] = 0;
            } else if (aF === 0) {
                // Pure shadow pixel: RGB=(0,0,0), strictly untouched by foreground colorFilter/tint.
                outRgba[p] = outRgba[p + 1] = outRgba[p + 2] = 0;
                outRgba[p + 3] = outA;
            } else if (aF >= outA) {
                outRgba[p + 3] = outA;
            } else {
                // Straight-alpha Porter-Duff fg OVER pure-black shadow: outC = fgC * (aF / outA).
                const ratio = aF / outA;
                outRgba[p] = Math.round(outRgba[p] * ratio);
                outRgba[p + 1] = Math.round(outRgba[p + 1] * ratio);
                outRgba[p + 2] = Math.round(outRgba[p + 2] * ratio);
                outRgba[p + 3] = outA;
            }
        }
        zeroFourCorners(outRgba, cropW, cropH);
    }

    return {
        rgbaBuffer: outRgba.buffer as ArrayBuffer,
        width: cropW, height: cropH, tightWidth: tightW, tightHeight: tightH,
        padLeft, padTop, padRight, padBottom,
        tightNaturalRect, usedNeuralModel, gridSize, probSticker, probRim, probNeckWall,
        cleanedSticker: stage3.cleanedSticker, stage3EffArea, stage3Aspect,
    };
}
