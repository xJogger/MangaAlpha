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
// BubbleMicroUNet v2/v3 (dynamic arch=2 & dual-head arch=3) inference core,
// Stage-3 barrier neck-cut + R7/R9 geodesic extension + Guardrail-A + anti-sieve gate,
// Fast Guided Filter + Stage-4 Guardrail-B dual-head r=1 rescue / fgFloor / R10 spike shave
// & AA-preserving hole fill, contour drop-shadow, e-ink pure B&W moat/outline sticker
// composer, and upgraded classic CV zero-weight fallback mask kernel.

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
static const uint32_t BUBBLE_MABM_ARCH_V3_ID = 3u;
static const uint32_t BUBBLE_MABM_INPUT_SIZE = 256u;
static const uint32_t BUBBLE_MABM_MAX_INPUT_SIZE = 320u;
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
    float* weights;          // length weightCount when loaded
    float* biases;           // length biasCount when loaded
    uint32_t crc32;
    uint32_t archId;         // 2 (v4.4.2 legacy) or 3 (v4.4.3 dynamic dual-head)
    uint32_t inputSize;      // 256 or 320
    uint16_t c0;
    uint16_t c1;
    uint16_t c2;
    uint16_t c3;
    uint16_t cb;
    uint16_t nBot;           // 2 for arch=2; 3 or 4 for arch=3
    uint16_t cr;
    uint16_t outChannels;    // 1 or 2
    uint32_t weightCount;
    uint32_t biasCount;
    uint8_t botDilations[4]; // {2,4,0,0} | {2,4,6,0} | {1,2,4,6}
    uint8_t refineDilation2; // 1 for arch=2; 2 for arch=3
    uint8_t loaded;
};

struct BubbleMicroUNetArenaC {
    float* bufSkip;   // encoder skips (s0+s1+s2+s3), reused for refine_res1
    float* workA;     // primary working feature tensor
    float* workB;     // secondary working feature tensor
    float* upPlane;   // 2x upsample scratch (sized >= S*S, holds up to 4x (S/2)*(S/2) thread slots)
    float* dwPlane;   // multi-channel intermediate DW / up0 buffer for L1-tiled 1x1 conv
    size_t skipCap;
    size_t workACap;
    size_t workBCap;
    size_t upCap;
    size_t dwCap;
    uint8_t allocated;
};

struct BubbleMaskBoundsC {
    int32_t minX;
    int32_t minY;
    int32_t maxX;  // exclusive, <= size
    int32_t maxY;  // exclusive, <= size
    int32_t area;
    uint8_t isDarkBubble;  // 1 if Stage-3 classified bubble as dark/deep-gray, 0 otherwise
};

/** Standard IEEE 802.3 CRC32 (reflected polynomial 0xEDB88320). */
uint32_t bubbleComputeCrc32(const uint8_t* data, size_t len);

/** Bit-exact software IEEE-754 binary16 -> binary32 unpacker (no ARMv8.2-FP16 dependency). */
float bubbleUnpackFp16ToFloat(uint16_t bits);

/**
 * Computes exact dynamic parameter counts and total file size for an arch=3
 * BubbleMicroUNetV3 specification (100% parity with
 * `tools/kaggle_train_bubble_micro_unet.py#compute_arch3_param_counts`).
 * Returns BUBBLE_STATUS_OK on valid spec, BUBBLE_STATUS_INVALID_ARG otherwise.
 */
BubbleStatusC bubbleComputeArch3ParamCounts(
    uint16_t c0,
    uint16_t c1,
    uint16_t c2,
    uint16_t c3,
    uint16_t cb,
    uint16_t nBot,
    uint16_t cr,
    uint16_t outChannels,
    uint32_t* outWeightCount,
    uint32_t* outBiasCount,
    size_t* outFileBytes);

/**
 * Configures worker thread count for the optional pthread pool (Android arm64
 * or host builds with -DBUBBLE_ENABLE_PTHREAD_POOL=1):
 *   numThreads <= 0 : automatic `min(4, max(2, cores / 2))`
 *   numThreads == 1 : force single-threaded execution
 *   numThreads >= 2 : clamp to [2, 4]
 * No-op on WASM / armeabi-v7a builds without pthread pool.
 */
void bubbleMicroUNetSetThreadCount(int32_t numThreads);

/** Zero-initializes model struct (must be called before first load/free). */
void bubbleMicroUNetModelInit(BubbleMicroUNetModelC* model);

/** Frees unpacked weights/biases and resets model to unloaded state. */
void bubbleMicroUNetModelFree(BubbleMicroUNetModelC* model);

/**
 * Validates and loads either:
 *   - Legacy v2/arch=2 .mabm (exact 221,508 B, 256x256, 1-head, 106,512 W / 2,105 B)
 *   - Dynamic v2/arch=3 .mabm (256x256 or 320x320, 1 or 2 heads, 8x uint16 LE spec at
 *     bytes[28..43], 20 strictly zero reserved bytes at bytes[44..63], dynamic param
 *     count & file length check, CRC32 over bytes[64..EOF), finite FP16/FP32 check).
 * On any validation/allocation failure, leaves `model` cleanly unloaded and returns
 * a negative BubbleStatusC.
 */
BubbleStatusC bubbleMicroUNetModelLoad(
    BubbleMicroUNetModelC* model,
    const uint8_t* data,
    size_t sizeBytes);

/** Zero-initializes reusable inference arena. */
void bubbleMicroUNetArenaInit(BubbleMicroUNetArenaC* arena);

/** Releases all heap memory owned by `arena` back to 0 bytes. */
void bubbleMicroUNetArenaFree(BubbleMicroUNetArenaC* arena);

/** Ensures arena scratch buffers are allocated for legacy arch=2 256x256 (idempotent). */
BubbleStatusC bubbleMicroUNetArenaEnsure(BubbleMicroUNetArenaC* arena);

/** Ensures arena scratch buffers are allocated and sized for `model` (idempotent/reallocs if needed). */
BubbleStatusC bubbleMicroUNetArenaEnsureForModel(
    BubbleMicroUNetArenaC* arena,
    const BubbleMicroUNetModelC* model);

/**
 * Builds the resolution-invariant [4, size, size] planar CHW float32 input tensor
 * (size in {256, 320}, sRatio = size / 256.0f) from premultiplied RGBA_8888 ROI crop
 * composited onto white paper plus v3 Channel-4 Hybrid Cavity-Aware Tap Prior:
 *   - 1px 4-neighbor pre-eroded whiteCore (luma >= 192)
 *   - R7: 8-connected cavity tracing (preserves 45-deg narrow necks with 0px black-line leak)
 *   - R8-a: enclosed-kanji parent-cavity escape (回/国/园/因/固/四/口/日/目)
 *   - Half-up scaled radii/areas, 0.45 centroid pull, separable square dilation dilR = roundHalfUp(2*sRatio).
 */
BubbleStatusC bubbleBuildMicroUNetInputRgba(
    const uint8_t* rgba,
    int32_t strideBytes,
    int32_t size,
    float tapX,
    float tapY,
    uint8_t invertLuma,
    float* outInput4xSxS);

/** Legacy 256x256 wrapper forwarding to `bubbleBuildMicroUNetInputRgba(..., 256, ...)`. */
BubbleStatusC bubbleBuildMicroUNetInputRgba256(
    const uint8_t* rgba256,
    int32_t strideBytes,
    float tapX256,
    float tapY256,
    uint8_t invertLuma,
    float* outInput4x256x256);

/**
 * Runs a single BubbleMicroUNet DSResBlock(ch, dilation):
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
 * Runs the dynamic BubbleMicroUNet forward pass (arch=2 or arch=3, 1-head or dual-head):
 *   input4xSxS:        [4, S, S] float32 in [0, 1] where S = model->inputSize
 *   outProbStickerSxS: [S, S] float32 Channel-0 probability in [0, 1] (required)
 *   outProbOwnRimSxS:  optional [S, S] float32 Channel-1 own-rim probability (may be NULL;
 *                      if non-NULL and model->outChannels == 1, zero-filled cleanly).
 */
BubbleStatusC bubbleMicroUNetForwardDual(
    const BubbleMicroUNetModelC* model,
    BubbleMicroUNetArenaC* arena,
    const float* input4xSxS,
    float* outProbStickerSxS,
    float* outProbOwnRimSxS,
    BubbleCancelFn cancelFn,
    void* cancelCtx,
    const int32_t* activeEpochPtr,
    int32_t expectedEpoch);

/** Legacy single-head forward wrapper forwarding to `bubbleMicroUNetForwardDual(..., nullptr, ...)`. */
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
 * Upgraded classic CV zero-weight fallback mask kernel (for e-ink edition or when
 * .mabm is absent/unloaded).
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
 * Physical-page-clipped variant of `predictClassicBubbleMask256`.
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
 * `inOutProb256x256` and writes tight bounds [minX, maxX) x [minY, maxY).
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
 * Stage-3 barrier-aware tight bubble isolation (256x256 unclipped wrapper).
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
 * Physical-page-clipped 256x256 wrapper forwarding to `extractTightBubbleBoundsWithBarrierClipped`.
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
 * Dynamic resolution-invariant Stage-3 isolation & gating (size in {256, 320})
 * with R7 8-connected eroded flood, R9-a/b geodesic dark-spike & black-bg-bristle
 * extension, Guardrail-A (`isBlackSurround` true-black-background ring gating),
 * optional dual-head `probOwnRimOrNull` guidance, neighbor suppression, and
 * physical-page valid-rect clipping.
 *
 * `outCleanedProb` may alias `probSticker`; `outCleanedRimOrNull` may alias
 * `probOwnRimOrNull` or be NULL.
 */
BubbleStatusC extractTightBubbleBoundsWithBarrierClipped(
    const float* probSticker,
    const float* probOwnRimOrNull,
    const uint8_t* guideRgba,
    int32_t guideStrideBytes,
    int32_t size,
    uint8_t invertLuma,
    uint8_t isDarkBubble,
    float tapX,
    float tapY,
    float probThreshold,
    int32_t marginPx,
    uint8_t suppressForeign,
    int32_t validX0,
    int32_t validY0,
    int32_t validX1,
    int32_t validY1,
    float* outCleanedProb,
    float* outCleanedRimOrNull,
    BubbleMaskBoundsC* outBounds);

/**
 * Stage-4 post-guided-filter alpha refinement with optional dual-head
 * Guardrail-B2 equal-luminance rim foreground floor (`fgFloor`) and R10 dynamic
 * probability/rim-protected dark-spike shaving, followed by AA-preserving
 * interior hole fill.
 */
BubbleStatusC refineStickerAlphaStage4Dual(
    const float* guideLuma01,
    const float* upsampledPOrNull,
    const float* upsampledRimOrNull,
    uint8_t* inOutAlphaU8,
    int32_t width,
    int32_t height,
    uint8_t isDarkBubble,
    BubbleCancelFn cancelFn,
    void* cancelCtx);

/** Legacy Stage-4 wrapper forwarding to `refineStickerAlphaStage4Dual(..., nullptr, nullptr, ...)`. */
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
 * `tests/fixtures/manga-bubble-mask-golden.json` (`guidedFilterFixture`).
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
 * Generates an independent pure-black translucent contour drop-shadow RGBA_8888.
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
 * Composes an e-ink pure B&W relief sticker in-place (0 grayscale levels!).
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
 * foreground bitmap in-place.
 */
BubbleStatusC applyStickerAlphaPremulRgba(
    uint8_t* inOutForegroundRgba,
    int32_t strideBytes,
    const uint8_t* snappedAlpha,
    int32_t width,
    int32_t height);

/**
 * Dynamic dual-head physical-page-clipped end-to-end native cutout helper
 * (supports gridSize in {256, 320} and optional second head `probRimGridOrNull`
 * enabling Guardrail B-1 selective r=1 sharp rescue, Guardrail B-2 equal-luma
 * rim fgFloor, and R10 dynamic spike-protected shaving).
 */
BubbleStatusC applyGuidedStickerCutoutRgbaDualClipped(
    const uint8_t* guideUncoloredRgba,
    int32_t guideStrideBytes,
    uint8_t* inOutForegroundRgba,
    int32_t fgStrideBytes,
    uint8_t* outShadowRgbaOrNull,
    int32_t shadowStrideBytes,
    int32_t width,
    int32_t height,
    const float* probStickerGrid,
    const float* probRimGridOrNull,
    int32_t gridSize,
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

/** Legacy 256x256 single-head unclipped wrapper. */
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

/** Legacy 256x256 single-head clipped wrapper. */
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
