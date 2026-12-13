/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

#ifndef MANGAALPHA_BUBBLE_MICRO_UNET_CORE_H_
#define MANGAALPHA_BUBBLE_MICRO_UNET_CORE_H_

// 100% pure C++17 zero-STL, zero-exception, zero-RTTI, zero-JNI/Android
// BubbleMicroUNet v2 inference core, Stage-3 barrier neck-cut & anti-sieve gate,
// Fast Guided Filter, Stage-4 white-core shave & AA-preserving hole fill,
// contour drop-shadow, e-ink pure B&W moat/outline sticker composer, and
// upgraded classic CV zero-weight fallback mask kernel.

#include "bubble_detector_core.h"

#include <stddef.h>
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

static const size_t BUBBLE_MABM_FILE_BYTES = 221508u;
static const size_t BUBBLE_MABM_HEADER_BYTES = 64u;
static const uint32_t BUBBLE_MABM_VERSION = 2u;
static const uint32_t BUBBLE_MABM_ARCH_ID = 2u;
static const uint32_t BUBBLE_MABM_INPUT_SIZE = 256u;
static const uint32_t BUBBLE_MABM_WEIGHT_COUNT = 106512u;
static const uint32_t BUBBLE_MABM_BIAS_COUNT = 2105u;
static const float BUBBLE_MABM_TAP_SIGMA_NEAR = 14.0f;
static const float BUBBLE_MABM_TAP_SIGMA_FAR = 56.0f;
static const float BUBBLE_MABM_TAP_WEIGHT_NEAR = 0.28f;
static const float BUBBLE_MABM_TAP_WEIGHT_FAR = 0.42f;
static const float BUBBLE_MABM_TAP_WEIGHT_CAV = 0.30f;
static const float BUBBLE_MABM_CAV_PULL_ALPHA = 0.45f;
static const uint8_t BUBBLE_MABM_CAV_WHITE_LUMA_MIN = 192u;

struct BubbleMicroUNetModelC {
    float* weights;  // length BUBBLE_MABM_WEIGHT_COUNT when loaded
    float* biases;   // length BUBBLE_MABM_BIAS_COUNT when loaded
    uint32_t crc32;
    uint8_t loaded;
};

struct BubbleMicroUNetArenaC {
    float* bufSkip;   // 1,736,704 floats (s0+s1+s2+s3, reused for refine_res1 24@256)
    float* workA;     // 1,572,864 floats (24@256 max)
    float* workB;     //   393,216 floats (24@128 max)
    float* upPlane;   //    65,536 floats (single 256x256 upsampled channel)
    float* dwPlane;   //    65,536 floats (single 256x256 depthwise channel)
    uint8_t allocated;
};

struct BubbleMaskBoundsC {
    int32_t minX;
    int32_t minY;
    int32_t maxX;  // exclusive, <= 256
    int32_t maxY;  // exclusive, <= 256
    int32_t area;
    uint8_t isDarkBubble;  // 1 if Stage-3 classified bubble as dark/deep-gray, 0 otherwise
};

/** Standard IEEE 802.3 CRC32 (reflected polynomial 0xEDB88320). */
uint32_t bubbleComputeCrc32(const uint8_t* data, size_t len);

/** Bit-exact software IEEE-754 binary16 -> binary32 unpacker (no ARMv8.2-FP16 dependency). */
float bubbleUnpackFp16ToFloat(uint16_t bits);

/** Zero-initializes model struct (must be called before first load/free). */
void bubbleMicroUNetModelInit(BubbleMicroUNetModelC* model);

/** Frees unpacked weights/biases and resets model to unloaded state. */
void bubbleMicroUNetModelFree(BubbleMicroUNetModelC* model);

/**
 * Validates .mabm v2 binary (exact length 221,508 B, magic "MABM", version 2,
 * arch 2, inputSize 256, weightCount 106,512, biasCount 2,105, CRC32 over
 * bytes[64..221507], finite FP16/FP32 values) and unpacks weights/biases into
 * `model`. On any validation/allocation failure, leaves `model` cleanly unloaded
 * and returns a negative BubbleStatusC.
 */
BubbleStatusC bubbleMicroUNetModelLoad(
    BubbleMicroUNetModelC* model,
    const uint8_t* data,
    size_t sizeBytes);

/** Zero-initializes reusable inference arena. */
void bubbleMicroUNetArenaInit(BubbleMicroUNetArenaC* arena);

/** Releases all heap memory owned by `arena`. */
void bubbleMicroUNetArenaFree(BubbleMicroUNetArenaC* arena);

/** Ensures arena scratch buffers are allocated (idempotent). */
BubbleStatusC bubbleMicroUNetArenaEnsure(BubbleMicroUNetArenaC* arena);

/**
 * Builds the [4, 256, 256] planar CHW float32 input tensor from a 256x256
 * premultiplied RGBA_8888 ROI crop (composited onto white paper) plus the v2.2
 * hybrid cavity-aware tap prior channel:
 *   0.28 * exp(-d2Tap / (2 * 14^2)) +
 *   0.42 * exp(-d2Eff / (2 * 56^2)) +
 *   (cavHint ? 0.30 : 0.0)
 * where `cavHint` is the 5x5-dilated 4-connected cavity over 1px 4-neighbor
 * pre-eroded `whiteCore` (integer luma >= 192) with leak/dark-bubble guards
 * and 0.45 centroid pull `(cxEff, cyEff) = 0.55 * tap + 0.45 * cavityMean`.
 */
BubbleStatusC bubbleBuildMicroUNetInputRgba256(
    const uint8_t* rgba256,
    int32_t strideBytes,
    float tapX256,
    float tapY256,
    uint8_t invertLuma,
    float* outInput4x256x256);

/**
 * Runs a single BubbleMicroUNet v2 DSResBlock(ch, dilation):
 *   y = SiLU(DWConv3x3(x, stride=1, pad=dilation, dilation=dilation))
 *   h = PWConv1x1_Linear(y)
 *   out = SiLU(x + h)
 * Exposed for direct host verification of dilated zero-padding boundary semantics.
 */
BubbleStatusC bubbleMicroUNetRunDSResBlock(
    const float* x,
    int32_t ch,
    int32_t h,
    int32_t w,
    int32_t dilation,
    const float* dwW,
    const float* dwB,
    const float* pwW,
    const float* pwB,
    float* dwPlaneScratch,
    float* out);

/**
 * Runs the exact 10-stage / 33-conv BubbleMicroUNet v2 forward pass:
 *   input4x256x256: [4, 256, 256] float32 in [0, 1]
 *   outProb256x256: [256, 256] float32 probability in [0, 1]
 *
 * `arena` may be NULL (a temporary arena is allocated and freed automatically)
 * or reused across calls to eliminate repeated malloc/free.
 * Polls `cancelFn(cancelCtx)` and/or `*activeEpochPtr != expectedEpoch` at
 * every stage & channel boundary for < 1ms cooperative cancellation.
 */
BubbleStatusC bubbleMicroUNetForward(
    const BubbleMicroUNetModelC* model,
    BubbleMicroUNetArenaC* arena,
    const float* input4x256x256,
    float* outProb256x256,
    BubbleCancelFn cancelFn,
    void* cancelCtx,
    const int32_t* activeEpochPtr,
    int32_t expectedEpoch);

/**
 * Upgraded classic CV zero-weight fallback mask kernel (for e-ink edition,
 * < 1GB Low-RAM mode, or when .mabm is absent/unloaded).
 *
 * Pipeline: 4-connected bright interior flood -> leak check with r=3px narrow-neck
 * distance cutoff / text-cluster rounded-capsule fallback -> outer-frame hole fill
 * (preserving internal text) -> dilate intersect dark_ink -> soft [0..1] mask.
 */
BubbleStatusC predictClassicBubbleMask256(
    const uint8_t* rgba256,
    int32_t strideBytes,
    float tapX256,
    float tapY256,
    uint8_t invertLuma,
    float* outProb256x256,
    BubbleCancelFn cancelFn,
    void* cancelCtx);

/**
 * Physical-page-clipped variant of `predictClassicBubbleMask256`: marks pixels
 * outside `[validX0, validX1) x [validY0, validY1)` as `bright = 0` BEFORE
 * flood-fill / connected-component labeling so e-ink classic fallback never
 * floods out of a bleed bubble into off-page white padding, and strictly zeroes
 * all out-of-page pixels in `outProb256x256`.
 *
 * Coordinates are safely clamped to `0 <= validX0 <= validX1 <= 256` and
 * `0 <= validY0 <= validY1 <= 256`; an empty valid range returns
 * `BUBBLE_STATUS_NOT_FOUND`.
 */
BubbleStatusC predictClassicBubbleMask256Clipped(
    const uint8_t* rgba256,
    int32_t strideBytes,
    float tapX256,
    float tapY256,
    uint8_t invertLuma,
    int32_t validX0,
    int32_t validY0,
    int32_t validX1,
    int32_t validY1,
    float* outProb256x256,
    BubbleCancelFn cancelFn,
    void* cancelCtx);

/**
 * Isolates the foreground bubble component nearest (tapX256, tapY256) in
 * `inOutProb256x256` (enforcing Stage-3 6-rule anti-sieve quality gates and
 * zeroing unrelated distant bubbles when `suppressForeign != 0`) and writes
 * tight bounds [minX, maxX) x [minY, maxY).
 */
BubbleStatusC extractTightBubbleBounds256(
    float* inOutProb256x256,
    float tapX256,
    float tapY256,
    float probThreshold,
    int32_t marginPx,
    uint8_t suppressForeign,
    BubbleMaskBoundsC* outBounds);

/**
 * Stage-3 barrier-aware tight bubble isolation (2A black-line neck cutoff for
 * touching neighbor bubbles while preserving white-merged twin bubbles) +
 * 6-rule anti-sieve false-positive quality gating.
 *
 * - `guideRgba256`: optional 256x256 premultiplied RGBA guide pixels (stride >= 1024).
 * - `isDarkBubble`: 0 = light bubble (enable luma < 142 barrier neck-cut),
 *   1 = dark bubble (bypass light barrier), 2 = auto-detect from `guideRgba256`.
 * - Returns BUBBLE_STATUS_NOT_FOUND if any of the 6 quality gates fails:
 *   preFillSolidity >= 0.68, filledArea >= 320, meanProb >= 0.62,
 *   highConfRatio(>= 0.75) >= 0.40, fillToBox >= 0.34, compactness >= 0.12.
 */
BubbleStatusC extractTightBubbleBoundsWithBarrier256(
    float* inOutProb256x256,
    const uint8_t* guideRgba256,
    int32_t guideStrideBytes,
    uint8_t invertLuma,
    uint8_t isDarkBubble,
    float tapX256,
    float tapY256,
    float probThreshold,
    int32_t marginPx,
    uint8_t suppressForeign,
    BubbleMaskBoundsC* outBounds);

/**
 * Physical-page-clipped variant of `extractTightBubbleBoundsWithBarrier256`:
 * hard-zeroes `inOutProb256x256` outside `[validX0, validX1) x [validY0, validY1)`
 * BEFORE binarization, Stage-3 black-line barrier flooding, and 6-rule quality
 * gating, clamps `outBounds` strictly within the valid rect, and guarantees
 * `inOutProb256x256` remains strictly `0.0f` outside the valid rect.
 *
 * Returns `BUBBLE_STATUS_NOT_FOUND` when the clamped valid range is empty.
 */
BubbleStatusC extractTightBubbleBoundsWithBarrier256Clipped(
    float* inOutProb256x256,
    const uint8_t* guideRgba256,
    int32_t guideStrideBytes,
    uint8_t invertLuma,
    uint8_t isDarkBubble,
    float tapX256,
    float tapY256,
    float probThreshold,
    int32_t marginPx,
    uint8_t suppressForeign,
    int32_t validX0,
    int32_t validY0,
    int32_t validX1,
    int32_t validY1,
    BubbleMaskBoundsC* outBounds);

/**
 * Stage-4 post-guided-filter alpha refinement:
 *   1. White-core distance-anchored shaving of external dark hair/sofa/panel spikes
 *      (strictly bypassed when `isDarkBubble != 0` so bold white text inside dark
 *      thought bubbles never shaves the dark outer rim).
 *   2. Exterior-flood interior hole fill strictly preserving outer 180..254 AA pixels.
 */
BubbleStatusC refineStickerAlphaStage4(
    const float* guideLuma01,
    uint8_t* inOutAlphaU8,
    int32_t width,
    int32_t height,
    uint8_t isDarkBubble,
    BubbleCancelFn cancelFn,
    void* cancelCtx);

/**
 * Fast O(1)-per-pixel separable clamp-to-edge Guided Filter matching
 * `tests/fixtures/manga-bubble-mask-golden.json` (`guidedFilterFixture`):
 *   - guideLuma01: [height, width] float32 uncolored luminance in [0, 1]
 *   - prob:        [height, width] float32 soft probability in [0, 1]
 *   - r:           box filter radius (default 4)
 *   - eps:         regularization (default 1e-3f)
 *   - contrast sharpen: q = clamp((q - 0.38f) * 2.4f, 0.0f, 1.0f)
 *   - outAlphaU8:  uint8_t(floorf(q * 255.0f + 0.5f))
 */
BubbleStatusC guidedFilterSnapMaskToNativeCrop(
    const float* guideLuma01,
    const float* prob,
    int32_t width,
    int32_t height,
    int32_t r,
    float eps,
    uint8_t* outAlphaU8,
    BubbleCancelFn cancelFn,
    void* cancelCtx);

/**
 * Generates an independent pure-black translucent contour drop-shadow RGBA_8888
 * (premultiplied: R=G=B=0, A=shadowAlpha) from `snappedAlpha` with vertical
 * offset and 3-pass separable box blur for Android API 33+ anti-halo rendering.
 */
BubbleStatusC generateStickerShadowRgba(
    const uint8_t* snappedAlpha,
    int32_t width,
    int32_t height,
    int32_t offsetY,
    int32_t blurRadius,
    float maxOpacity,
    uint8_t* outShadowRgba,
    int32_t outStrideBytes,
    BubbleCancelFn cancelFn,
    void* cancelCtx);

/**
 * Composes an e-ink pure B&W relief sticker in-place (0 grayscale levels!):
 *   - Inside bubble (`snappedAlpha >= 128`): binarized pure #FFFFFF / #000000
 *   - Outward white moat (`dist <= moatRadiusPx`): pure #FFFFFF
 *   - Outward contour stroke (`moatRadiusPx < dist <= moatRadiusPx + borderRadiusPx`): pure #000000
 *   - Exterior: fully transparent (0, 0, 0, 0)
 */
BubbleStatusC composeEinkStickerRgba(
    uint8_t* inOutRgba,
    int32_t strideBytes,
    const uint8_t* snappedAlpha,
    int32_t width,
    int32_t height,
    int32_t moatRadiusPx,
    int32_t borderRadiusPx,
    BubbleCancelFn cancelFn,
    void* cancelCtx);

/**
 * Applies `snappedAlpha` to an already color-graded premultiplied RGBA_8888
 * foreground bitmap in-place. Guarantees pixels with `alpha == 0` become
 * strictly (0, 0, 0, 0) so API 33+ AGSL hits `pm.a <= 1e-4` early exit.
 */
BubbleStatusC applyStickerAlphaPremulRgba(
    uint8_t* inOutForegroundRgba,
    int32_t strideBytes,
    const uint8_t* snappedAlpha,
    int32_t width,
    int32_t height);

/**
 * End-to-end native cutout helper on an already-cropped HD uncolored guide
 * bitmap + color-graded foreground bitmap (+ optional shadow bitmap on color
 * screens): resamples `mask256` sub-rect -> computes BT.709 guide luma from
 * uncolored guide -> runs Guided Filter (r=4, eps=1e-3) -> zeroes outer
 * `guardMarginPx` -> writes premultiplied alpha + independent shadow (color)
 * or pure B&W moat+outline relief (einkMode != 0).
 */
BubbleStatusC applyGuidedStickerCutoutRgba(
    const uint8_t* guideUncoloredRgba,
    int32_t guideStrideBytes,
    uint8_t* inOutForegroundRgba,
    int32_t fgStrideBytes,
    uint8_t* outShadowRgbaOrNull,
    int32_t shadowStrideBytes,
    int32_t width,
    int32_t height,
    const float* mask256x256,
    float maskLeft,
    float maskTop,
    float maskRight,
    float maskBottom,
    int32_t guardMarginPx,
    int32_t shadowOffsetY,
    int32_t shadowBlurRadius,
    int32_t einkMoatRadiusPx,
    int32_t einkBorderRadiusPx,
    uint8_t einkMode,
    uint8_t isDarkBubble,
    BubbleCancelFn cancelFn,
    void* cancelCtx);

/**
 * Physical-page-clipped variant of `applyGuidedStickerCutoutRgba`: restricts
 * Guided Filter and Stage-4 alpha refinement to `[validX0, validX1) x [validY0, validY1)`
 * so off-page white padding NEVER bleeds back into the foreground silhouette while
 * still allowing contour drop-shadow / e-ink moat rendering in the outer padding.
 */
BubbleStatusC applyGuidedStickerCutoutRgbaClipped(
    const uint8_t* guideUncoloredRgba,
    int32_t guideStrideBytes,
    uint8_t* inOutForegroundRgba,
    int32_t fgStrideBytes,
    uint8_t* outShadowRgbaOrNull,
    int32_t shadowStrideBytes,
    int32_t width,
    int32_t height,
    const float* mask256x256,
    float maskLeft,
    float maskTop,
    float maskRight,
    float maskBottom,
    int32_t guardMarginPx,
    int32_t shadowOffsetY,
    int32_t shadowBlurRadius,
    int32_t einkMoatRadiusPx,
    int32_t einkBorderRadiusPx,
    uint8_t einkMode,
    uint8_t isDarkBubble,
    int32_t validX0,
    int32_t validY0,
    int32_t validX1,
    int32_t validY1,
    BubbleCancelFn cancelFn,
    void* cancelCtx);

#ifdef __cplusplus
}  // extern "C"
#endif

#endif  // MANGAALPHA_BUBBLE_MICRO_UNET_CORE_H_
