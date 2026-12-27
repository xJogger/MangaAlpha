/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

#ifndef MANGAALPHA_BUBBLE_DETECTOR_CORE_H_
#define MANGAALPHA_BUBBLE_DETECTOR_CORE_H_

#include <stddef.h>
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

/**
 * Cooperative cancellation callback checked at row/component boundaries
 * (at least every 64 rows). Returning true aborts detection immediately and
 * frees all native working buffers.
 */
typedef bool (*BubbleCancelFn)(void* ctx);

enum BubbleKindC {
    BUBBLE_KIND_WHITE = 0,
    BUBBLE_KIND_DARK = 1,
    BUBBLE_KIND_LOCAL = 2,
};

enum BubbleReadingDirectionC {
    BUBBLE_DIR_RTL = 0,
    BUBBLE_DIR_LTR = 1,
    BUBBLE_DIR_VERTICAL = 2,
};

enum BubbleStatusC {
    BUBBLE_STATUS_OK = 0,
    BUBBLE_STATUS_NOT_FOUND = 1,
    BUBBLE_STATUS_CANCELED = -1,
    BUBBLE_STATUS_INVALID_ARG = -2,
    BUBBLE_STATUS_OOM = -3,
};

static const int32_t BUBBLE_MAX_BANDS = 64;

/**
 * Detected bubble candidate expressed in the caller's logical page space
 * (logicalWidth x logicalHeight).
 */
struct BubbleCandidateC {
    float x;
    float y;
    float w;
    float h;
    float score;
    uint8_t kind;
};

/**
 * Planned vertical strip band in source pixel coordinates.
 */
struct BubbleBandC {
    int32_t index;
    int32_t sx;
    int32_t sy;
    int32_t sw;
    int32_t sh;
};

/**
 * Clamped rectangular sub-region in source pixel coordinates.
 */
struct BubbleRegionC {
    int32_t sx;
    int32_t sy;
    int32_t sw;
    int32_t sh;
};

/**
 * Configuration for full-page (or ROI) detection.
 */
struct BubbleDetectConfigC {
    /** Maximum working long side (e.g., 960 / 768 / 256). <= 0 disables downsampling. */
    int32_t maxWorkingSide;
    /** Maximum candidates written to output buffer (default 200). */
    int32_t maxCandidates;
    /** Score threshold override; <= 0 uses channel defaults (0.45 white, 0.50 dark). */
    float scoreThreshold;
    /** BubbleReadingDirectionC (default BUBBLE_DIR_RTL). */
    uint8_t readingDirection;
    /** Non-zero allows silent (text-free, uniform, well-closed) bubbles. */
    uint8_t allowSilent;
    /** Non-zero inverts grayscale polarity (255 - luma) during fused sampling. */
    uint8_t invertLuma;
    /** Non-zero splits tall strips (height / width > 2.2) into overlapping bands. */
    uint8_t enableBanding;
    /** Optional ROI in source pixel coordinates. roiW <= 0 or roiH <= 0 scans full image. */
    int32_t roiX;
    int32_t roiY;
    int32_t roiW;
    int32_t roiH;
    /** Optional external reference page area in source pixel space (> 0 overrides computed ref area). */
    float refPageArea;
    /** Non-zero activates physEdgeMask override (0..0x0F bitmask of physical page borders on source). */
    uint8_t hasPhysEdgeMask;
    /** Optional external physical page-edge bitmask (bit0=L, bit1=R, bit2=T, bit3=B). */
    uint8_t physEdgeMask;
};

/**
 * Configuration for local tap / long-press bubble detection.
 */
struct BubbleLocalConfigC {
    /** Maximum working long side for local crop (e.g., 768 or 256 for <512 KB mode). */
    int32_t maxWorkingSide;
    /** Minimum half-window radius in source pixels (default 280). */
    int32_t minRadius;
    /** Maximum half-window radius in source pixels (default 720). */
    int32_t maxRadius;
    /** Radius fraction of min(srcWidth, srcHeight) before clamping (default 0.65). */
    float radiusRatio;
    /** Score threshold for local pass (<= 0 defaults to 0.28). */
    float scoreThreshold;
    /** BubbleReadingDirectionC (default BUBBLE_DIR_RTL). */
    uint8_t readingDirection;
    /** Non-zero allows silent bubbles inside local window (default 0). */
    uint8_t allowSilent;
    /** Non-zero enables fallback local box when no bubble/text cluster hits (default 0). */
    uint8_t allowFallback;
    /** Non-zero inverts grayscale polarity (255 - luma) during fused sampling. */
    uint8_t invertLuma;
    /** Optional external reference page area in source pixel space (> 0 overrides computed ref area). */
    float refPageArea;
    /** Non-zero activates physEdgeMask override (0..0x0F bitmask of physical page borders on source). */
    uint8_t hasPhysEdgeMask;
    /** Optional external physical page-edge bitmask (bit0=L, bit1=R, bit2=T, bit3=B). */
    uint8_t physEdgeMask;
};

static inline BubbleDetectConfigC bubbleDetectConfigDefault(void) {
    BubbleDetectConfigC cfg;
    cfg.maxWorkingSide = 960;
    cfg.maxCandidates = 200;
    cfg.scoreThreshold = 0.0f;
    cfg.readingDirection = BUBBLE_DIR_RTL;
    cfg.allowSilent = 0;
    cfg.invertLuma = 0;
    cfg.enableBanding = 1;
    cfg.roiX = 0;
    cfg.roiY = 0;
    cfg.roiW = 0;
    cfg.roiH = 0;
    cfg.refPageArea = 0.0f;
    cfg.hasPhysEdgeMask = 0u;
    cfg.physEdgeMask = 0u;
    return cfg;
}

static inline BubbleLocalConfigC bubbleLocalConfigDefault(void) {
    BubbleLocalConfigC cfg;
    cfg.maxWorkingSide = 768;
    cfg.minRadius = 280;
    cfg.maxRadius = 720;
    cfg.radiusRatio = 0.65f;
    cfg.scoreThreshold = 0.28f;
    cfg.readingDirection = BUBBLE_DIR_RTL;
    cfg.allowSilent = 0;
    cfg.allowFallback = 0;
    cfg.invertLuma = 0;
    cfg.refPageArea = 0.0f;
    cfg.hasPhysEdgeMask = 0u;
    cfg.physEdgeMask = 0u;
    return cfg;
}

/**
 * Plans overlapping vertical bands for long-strip pages (<= 64 bands covering
 * the full height). If outBands is NULL or maxBands <= 0, returns the planned
 * band count without writing. Otherwise writes up to maxBands entries and
 * returns the number of entries written.
 */
int32_t planBubbleBands(
    int32_t width,
    int32_t height,
    BubbleBandC* outBands,
    int32_t maxBands);

/**
 * Computes edge-clamped local search bounds without shrinking window width/height
 * near image edges.
 */
BubbleRegionC computeLocalBubbleBounds(
    float pointX,
    float pointY,
    int32_t width,
    int32_t height,
    int32_t minRadius,
    int32_t maxRadius,
    float ratio);

/**
 * Deduplicates overlapping candidates in-place (score descending, IoU > 0.5 or
 * IoU > 0.3 with close centers). Returns the deduplicated count.
 */
int32_t dedupeBubblesC(BubbleCandidateC* bubbles, int32_t count);

/**
 * Sorts candidates in-place according to BubbleReadingDirectionC
 * (RTL / LTR horizontal row bands, or VERTICAL top-to-bottom).
 */
void sortBubblesC(BubbleCandidateC* bubbles, int32_t count, uint8_t readingDirection);

/**
 * Detects speech bubbles and narration boxes directly from premultiplied
 * RGBA_8888 pixel memory with fused strided downsampling, 104-row circular
 * Sauvola integral buffer, and Popoviciu variance short-circuit.
 *
 * Output coordinates are mapped into [0, logicalWidth] x [0, logicalHeight].
 */
BubbleStatusC detectBubblesRgba(
    const uint8_t* rgba,
    int32_t srcWidth,
    int32_t srcHeight,
    int32_t srcStrideBytes,
    float logicalWidth,
    float logicalHeight,
    const BubbleDetectConfigC* config,
    BubbleCandidateC* outCandidates,
    int32_t outCapacity,
    int32_t* outCount,
    BubbleCancelFn cancelFn,
    void* cancelCtx);

/**
 * Runs fast local detection around a logical tap/seed point using edge-clamped
 * window bounds (never truncating crop width near edges).
 *
 * Returns BUBBLE_STATUS_OK when outCandidate is populated,
 * BUBBLE_STATUS_NOT_FOUND when allowFallback == 0 and nothing matched,
 * or negative error/canceled status.
 */
BubbleStatusC detectLocalBubbleRgba(
    const uint8_t* rgba,
    int32_t srcWidth,
    int32_t srcHeight,
    int32_t srcStrideBytes,
    float logicalWidth,
    float logicalHeight,
    float logicalTapX,
    float logicalTapY,
    const BubbleLocalConfigC* config,
    BubbleCandidateC* outCandidate,
    BubbleCancelFn cancelFn,
    void* cancelCtx);

/**
 * Evaluates the Stage-1 white-bubble text & single-centered-symbol admission gate
 * (1:1 parity with Web `BubbleDetectorCore.ts` `detectWhiteBubbles`):
 *   - `silent != 0` passes unconditionally;
 *   - Otherwise a bright white enclosed bubble with a single strictly detached
 *     centered glyph (`meanLuma >= 210.0`, `rawNonInkMean >= 195.0`,
 *     `borderClosure >= (borderTouch != 0 ? 0.72 : 0.65)`) is admitted BEFORE
 *     checking `detachedTotal < 2 || textScore < 0.12`.
 * Exposed for direct host verification of boundary closure and ordering parity.
 */
uint8_t bubbleStage1PassesWhiteTextGate(
    uint8_t borderTouch,
    uint8_t silent,
    int32_t detachedTotal,
    int32_t detachedCentered,
    double textScore,
    double meanLuma,
    double rawNonInkMean,
    double borderClosure);

/**
 * Deterministic 64-bit integer RGBA resampler (0 LSB identical across Native
 * C++17 ARM64/x86_64 and WASM32, zero floating-point variance, zero heap leak):
 *   - Uses exact box/area integration along any axis where dst < src
 *     (matching cv2.INTER_AREA / PIL BOX, preserving 1px manga borders & bridges);
 *   - Uses exact 1:1 identity copy when dst == src;
 *   - Uses exact pixel-center integer bilinear interpolation when dst > src.
 *
 * Supports arbitrary horizontal strips with exact 0-LSB strip invariance:
 * `srcRgba` supplies rows `[srcYOffset, srcYOffset + srcH)` of a `srcW x fullSrcH`
 * image, and `dstRgba` receives output rows `[dstY0, dstY1)` (row `r` at `dstRgba + r * dstStrideBytes`)
 * of the `dstW x fullDstH` target image.
 */
BubbleStatusC bubbleResampleAreaRgbaStrip(
    const uint8_t* srcRgba,
    int32_t srcW,
    int32_t srcH,
    int32_t srcStrideBytes,
    int32_t srcYOffset,
    int32_t fullSrcH,
    int32_t dstW,
    int32_t fullDstH,
    int32_t dstY0,
    int32_t dstY1,
    uint8_t* dstRgba,
    int32_t dstStrideBytes);

/**
 * Deterministic 64-bit integer square-ROI RGBA resampler for Stage-2 neural inputs:
 * maps the virtual square `[roiX, roiX + roiSpan) x [roiY, roiY + roiSpan)` onto
 * `dstSize x dstSize`, sampling in-page pixels `[hdX, hdX + hdW) x [hdY, hdY + hdH)`
 * from `srcRgba` (strip rows `[srcYOffset, srcYOffset + srcH)` of the `hdW x hdH`
 * page crop, where `srcW == hdW`) and filling out-of-page pixels with exact
 * `(padR, padG, padB, 255)` before exact area/identity/bilinear integration.
 *
 * Output rows `[dstY0, dstY1)` are written into `dstRgba` (`row r` = global `dstY0 + r`),
 * preserving exact 0-LSB strip invariance and cross-browser determinism.
 */
BubbleStatusC bubbleResampleAreaRgbaSquareRoi(
    const uint8_t* srcRgba,
    int32_t srcW,
    int32_t srcH,
    int32_t srcStrideBytes,
    int32_t srcYOffset,
    int32_t roiX,
    int32_t roiY,
    int32_t roiSpan,
    int32_t hdX,
    int32_t hdY,
    int32_t hdW,
    int32_t hdH,
    int32_t dstSize,
    int32_t dstY0,
    int32_t dstY1,
    uint8_t padR,
    uint8_t padG,
    uint8_t padB,
    uint8_t* dstRgba,
    int32_t dstStrideBytes);

#ifdef __cplusplus
}  // extern "C"
#endif

#endif  // MANGAALPHA_BUBBLE_DETECTOR_CORE_H_
