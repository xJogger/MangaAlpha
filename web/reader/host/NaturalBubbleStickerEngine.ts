/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import {
    MABM_INPUT_SIZE,
    buildBubbleUnetInputFromRgba,
    computeClassicBubbleFallbackMask,
    guidedFilterSnapMaskToNativeCrop,
    runBubbleMicroUnetForward,
    type MabmModel,
} from './BubbleMicroUnetCore.ts';
import type { BubbleKind, BubbleRect } from './BubbleDetectorTypes.ts';

/**
 * Worker-side natural speech-bubble sticker synthesis engine.
 *
 * Performs the complete pixel pipeline off the main thread:
 *   1. 256x256 BubbleMicroUNet inference (or upgraded classic fallback mask).
 *   2. Tight foreground bounding box `R_tight` extraction.
 *   3. Fast Guided Filter (r=4, eps=1e-3) 1px ink snapping against uncolored HD luma.
 *   4. Optional RGBA paper-tint filter pre-compositing inside the irregular contour.
 *   5. 3-pass O(1) sliding-window box-blur soft contour shadow pre-compositing.
 *   6. Outputs a single zero-copy Transferable RGBA ArrayBuffer whose 4 extreme
 *      corners are strictly transparent (`alpha === 0`).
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
}

export interface NaturalStickerRenderInput {
    /** 256x256x4 RGBA pixels of the framed square ROI. */
    modelRgba: Uint8ClampedArray | Uint8Array;
    /** High-resolution RGBA pixels of the clipped HD crop (`hdPixelWidth x hdPixelHeight`). */
    hdRgba: Uint8ClampedArray | Uint8Array;
    hdPixelWidth: number;
    hdPixelHeight: number;
    roi: NaturalStickerRoi;
    bubbleKind?: BubbleKind;
    rgbaTint?: StickerRgbaTint | null;
    shadowEnabled?: boolean;
    shadowBlurRadius?: number;
    shadowOffsetY?: number;
    shadowOpacity?: number;
    devicePixelRatio?: number;
    /** Optional cached 256x256 probability map from a prior pass on the same ROI. */
    cachedProb256?: Float32Array | null;
    cachedUsedNeural?: boolean;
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

function clamp(value: number, min: number, max: number): number {
    return value < min ? min : value > max ? max : value;
}

/**
 * Computes the square framing ROI (matching BubbleMicroUNet training framing
 * `scaleMul = 1.48`) and the clipped natural-page HD extraction rect.
 */
export function computeNaturalStickerRoi(
    bubbleRect: BubbleRect,
    naturalWidth: number,
    naturalHeight: number,
    tapPoint?: { x: number; y: number } | null,
    scaleMul = 1.48,
): NaturalStickerRoi {
    const cx = bubbleRect.x + bubbleRect.w * 0.5;
    const cy = bubbleRect.y + bubbleRect.h * 0.5;
    const roiSpan = Math.max(64, Math.round(Math.max(bubbleRect.w, bubbleRect.h) * scaleMul));
    const roiX = Math.round(cx - roiSpan * 0.5);
    const roiY = Math.round(cy - roiSpan * 0.5);

    const hdX = Math.max(0, Math.min(naturalWidth - 1, roiX));
    const hdY = Math.max(0, Math.min(naturalHeight - 1, roiY));
    const hdRight = Math.max(hdX + 1, Math.min(naturalWidth, roiX + roiSpan));
    const hdBottom = Math.max(hdY + 1, Math.min(naturalHeight, roiY + roiSpan));
    const hdW = hdRight - hdX;
    const hdH = hdBottom - hdY;

    // Use the explicit tap point only when it lies near the active bubble
    // (when stepping via Next/Prev keyboard shortcuts, tapPoint belongs to the prior bubble).
    let seedX = cx;
    let seedY = cy;
    if (tapPoint) {
        const margin = Math.max(16, Math.min(bubbleRect.w, bubbleRect.h) * 0.2);
        if (
            tapPoint.x >= bubbleRect.x - margin &&
            tapPoint.x <= bubbleRect.x + bubbleRect.w + margin &&
            tapPoint.y >= bubbleRect.y - margin &&
            tapPoint.y <= bubbleRect.y + bubbleRect.h + margin
        ) {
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
    };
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

function isNeuralMaskSane(prob256: Float32Array, tapX: number, tapY: number): boolean {
    const size = MABM_INPUT_SIZE;
    const total = size * size;
    let fgArea = 0;
    for (let i = 0; i < total; i += 1) {
        if (prob256[i] >= 0.5) fgArea += 1;
    }
    if (fgArea < 48 || fgArea > total * 0.94) return false;

    const cx = clamp(Math.round(tapX), 0, size - 1);
    const cy = clamp(Math.round(tapY), 0, size - 1);
    const rad = 24;
    const y0 = Math.max(0, cy - rad);
    const y1 = Math.min(size - 1, cy + rad);
    const x0 = Math.max(0, cx - rad);
    const x1 = Math.min(size - 1, cx + rad);
    let maxNear = 0;
    for (let y = y0; y <= y1; y += 1) {
        const row = y * size;
        for (let x = x0; x <= x1; x += 1) {
            const p = prob256[row + x];
            if (p > maxNear) maxNear = p;
        }
    }
    return maxNear >= 0.35;
}

function findTightBounds256(prob256: Float32Array): {
    minX: number;
    minY: number;
    maxX: number;
    maxY: number;
} {
    const size = MABM_INPUT_SIZE;
    let minX = size;
    let minY = size;
    let maxX = -1;
    let maxY = -1;
    for (let y = 0; y < size; y += 1) {
        const row = y * size;
        for (let x = 0; x < size; x += 1) {
            if (prob256[row + x] >= 0.25) {
                if (x < minX) minX = x;
                if (x > maxX) maxX = x;
                if (y < minY) minY = y;
                if (y > maxY) maxY = y;
            }
        }
    }
    if (maxX < minX || maxY < minY) {
        return { minX: 16, minY: 16, maxX: size - 17, maxY: size - 17 };
    }
    const pad = 2;
    return {
        minX: Math.max(0, minX - pad),
        minY: Math.max(0, minY - pad),
        maxX: Math.min(size - 1, maxX + pad),
        maxY: Math.min(size - 1, maxY + pad),
    };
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

/**
 * Full worker-side natural bubble sticker synthesis pipeline.
 */
export function renderNaturalBubbleSticker(
    input: NaturalStickerRenderInput,
    model: MabmModel | null,
): NaturalStickerRenderOutput {
    const { roi, hdRgba, hdPixelWidth, hdPixelHeight, modelRgba } = input;
    const size = MABM_INPUT_SIZE;

    let prob256: Float32Array;
    let usedNeuralModel = false;

    if (input.cachedProb256 && input.cachedProb256.length === size * size) {
        prob256 = input.cachedProb256;
        usedNeuralModel = Boolean(input.cachedUsedNeural);
    } else {
        let neuralProb: Float32Array | null = null;
        if (model && modelRgba.length >= size * size * 4) {
            const tensor = buildBubbleUnetInputFromRgba(modelRgba, roi.tapModelX, roi.tapModelY);
            const candidate = runBubbleMicroUnetForward(model, tensor);
            if (isNeuralMaskSane(candidate, roi.tapModelX, roi.tapModelY)) {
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
            );
            usedNeuralModel = false;
        }
    }

    // 1. Tight valid bounding box `R_tight` in natural page and HD pixel coordinates.
    const bounds256 = findTightBounds256(prob256);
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

    // 2. Extract tight HD foreground slice, uncolored luma guide, and upsampled probability.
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
            const r = hdRgba[srcP];
            const g = hdRgba[srcP + 1];
            const b = hdRgba[srcP + 2];
            fgRgba[dstP] = r;
            fgRgba[dstP + 1] = g;
            fgRgba[dstP + 2] = b;
            fgRgba[dstP + 3] = 255;
            guideLuma01[dstIdx] = (0.299 * r + 0.587 * g + 0.114 * b) * inv255;

            const natX = roi.hdX + (srcX + 0.5) / pxScaleX;
            const mx = ((natX - roi.roiX) / roi.roiSpan) * size - 0.5;
            upsampledP[dstIdx] = sampleProb256Bilinear(prob256, mx, my);
        }
    }

    // 3. Fast Guided Filter 1px ink snapping (r=4, eps=1e-3).
    const snappedAlpha = guidedFilterSnapMaskToNativeCrop(guideLuma01, upsampledP, tightW, tightH, 4, 1e-3);

    // 4. Optional RGBA paper-tint + 3-pass O(1) box-blur contour shadow pre-compositing.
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
