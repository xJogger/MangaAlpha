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
// BubbleMicroUNet v1 inference core, Fast Guided Filter, contour drop-shadow,
// e-ink pure B&W moat/outline sticker composer, and upgraded classic CV
// zero-weight fallback mask kernel.

#include "bubble_detector_core.h"

#include <stddef.h>
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

static const size_t BUBBLE_MABM_FILE_BYTES = 215772u;
static const size_t BUBBLE_MABM_HEADER_BYTES = 64u;
static const uint32_t BUBBLE_MABM_VERSION = 1u;
static const uint32_t BUBBLE_MABM_ARCH_ID = 1u;
static const uint32_t BUBBLE_MABM_INPUT_SIZE = 256u;
static const uint32_t BUBBLE_MABM_WEIGHT_COUNT = 103924u;
static const uint32_t BUBBLE_MABM_BIAS_COUNT = 1965u;
static const float BUBBLE_MABM_TAP_SIGMA = 28.0f;

struct BubbleMicroUNetModelC {
    float* weights;  // length BUBBLE_MABM_WEIGHT_COUNT when loaded
    float* biases;   // length BUBBLE_MABM_BIAS_COUNT when loaded
    uint32_t crc32;
    uint8_t loaded;
};

struct BubbleMicroUNetArenaC {
    float* bufSkip;   // 1,048,576 floats (shared s1+s2+s3, reused for refine 16@256)
    float* workA;     // 393,216 floats
    float* workB;     // 393,216 floats
    float* upPlane;   // 65,536 floats (single 256x256 upsampled channel)
    float* dwPlane;   // 65,536 floats (single 256x256 depthwise channel)
    uint8_t allocated;
};

struct BubbleMaskBoundsC {
    int32_t minX;
    int32_t minY;
    int32_t maxX;  // exclusive, <= 256
    int32_t maxY;  // exclusive, <= 256
    int32_t area;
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
 * Validates .mabm v1 binary (exact length 215,772 B, magic "MABM", version 1,
 * arch 1, inputSize 256, weightCount 103,924, biasCount 1,965, CRC32 over
 * bytes[64..215771], finite FP16/FP32 values) and unpacks weights/biases into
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
 * premultiplied RGBA_8888 ROI crop (unpremultiplied onto white paper) plus
 * Gaussian tap channel exp(-((x-tx)^2+(y-ty)^2)/(2*28^2)).
 */
BubbleStatusC bubbleBuildMicroUNetInputRgba256(
    const uint8_t* rgba256,
    int32_t strideBytes,
    float tapX256,
    float tapY256,
    uint8_t invertLuma,
    float* outInput4x256x256);

/**
 * Runs the exact 14-stage BubbleMicroUNet forward pass:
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
 * Isolates the foreground bubble component nearest (tapX256, tapY256) in
 * `inOutProb256x256` (zeroing unrelated distant bubbles inside the same ROI
 * when `suppressForeign != 0`) and writes tight bounds [minX, maxX) x [minY, maxY).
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
    BubbleCancelFn cancelFn,
    void* cancelCtx);

#ifdef __cplusplus
}  // extern "C"
#endif

#endif  // MANGAALPHA_BUBBLE_MICRO_UNET_CORE_H_
