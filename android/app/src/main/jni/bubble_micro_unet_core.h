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
// BubbleMicroUNet v2/v3/v4/v5 (dynamic arch=2, dual-head arch=3, 5-ch/3-head+TinyMHSA+W8A32 arch=4,
// and 5-ch/3-head+TinyMHSA+StripDW15x1/1x15+W8A8 zero-bloat arch=5)
// inference core, ch4 corner-safe geodesic distance prior, Stage-3 barrier + semantic neck-wall
// cut + R7/R9 geodesic extension + Guardrail-A + anti-sieve gate, Fast Guided Filter + Stage-4
// Guardrail-B dual-head r=1 rescue / fgFloor / R10 spike shave & AA-preserving hole fill,
// contour drop-shadow, e-ink pure B&W moat/outline sticker composer, and upgraded classic CV
// zero-weight fallback mask kernel.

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
static const uint32_t BUBBLE_MABM_ARCH_V4_ID = 4u;
static const uint32_t BUBBLE_MABM_ARCH_V5_ID = 5u;
static const uint32_t BUBBLE_MABM_ARCH_V5_MAX_LAYERS = 48u;
static const uint32_t BUBBLE_MABM_INPUT_SIZE = 256u;
static const uint32_t BUBBLE_MABM_MAX_INPUT_SIZE = 384u;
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
    float* weights;          // length weightCount (quantMode 0/1) or fp32WeightsCount (quantMode 2)
    float* weightsPacked4;   // length weightCount (quantMode 0/1, PW 1x1 pre-packed [outC/4, inC, 4]); NULL when quantMode == 2
    float* biases;           // length biasCount when loaded
    int8_t* pwWeightsQ8;     // non-NULL only when quantMode == 2: packed W8A8 PW layers [ceil(outC/2), ceil(inC/8), blkOC, 8]
    float* pwScales;         // non-NULL only when quantMode == 2: per-out-channel FP32 scales for W8A8 PW layers
    size_t pwWeightsQ8Bytes; // allocated bytes in pwWeightsQ8 (0 when quantMode != 2)
    size_t pwScalesCount;    // allocated float count in pwScales (0 when quantMode != 2)
    size_t fp32WeightsCount; // allocated float count in weights (weightCount when quantMode != 2)
    size_t pwLayerOffset[48];      // byte offset into pwWeightsQ8 per arch=5 layer (SIZE_MAX if FP32 layer)
    size_t pwLayerScaleOffset[48]; // float offset into pwScales per arch=5 layer (SIZE_MAX if FP32 layer)
    size_t fp32LayerOffset[48];    // float offset into weights per arch=5 layer (SIZE_MAX if W8A8 layer)
    uint32_t crc32;
    uint32_t archId;         // 2 (legacy), 3 (dual-head), 4 (5-ch+MHSA+W8A32), or 5 (5-ch+MHSA+StripDW+W8A8/W8A32)
    uint32_t inputSize;      // 256, 320, or 384
    uint16_t c0;
    uint16_t c1;
    uint16_t c2;
    uint16_t c3;
    uint16_t cb;
    uint16_t nBot;           // 2 for arch=2; 3 or 4 for arch=3; 1..4 for arch=4/5
    uint16_t cr;
    uint16_t outChannels;    // 1..3
    uint16_t inChannels;     // 4 for arch=2/3; 5 for arch=4/5
    uint16_t dAttn;          // 0 for arch=2/3; 0 or [16..128] (% 4 == 0) for arch=4/5
    uint16_t numHeads;       // 0 if dAttn==0; {1,2,4,8} for arch=4/5
    uint16_t quantMode;      // 0 = FP16 weights, 1 = W8A32 per-out-ch int8 + fp16 scales, 2 = W8A8 symmetric [-127,127] PW + W8A32 non-PW
    uint32_t weightCount;
    uint32_t biasCount;
    uint32_t scaleCount;     // 0 when quantMode==0; biasCount when quantMode==1 or quantMode==2
    uint8_t botDilations[4]; // arch=2:{2,4}, arch=3:{2,4,6}|{1,2,4,6}, arch=4/5:{1,2,4,6}[:nBot]
    uint8_t refineDilation2; // 1 for arch=2; 2 for arch=3/4/5
    uint8_t loaded;
};

struct BubbleMicroUNetArenaC {
    float* bufSkip;            // encoder skips (s0+s1+s2+s3), reused for refine_res1
    float* workA;              // primary working feature tensor
    float* workB;              // secondary working feature tensor
    float* upPlane;            // 2x upsample scratch (sized >= S*S, holds up to 4x (S/2)*(S/2) thread slots)
    float* dwPlane;            // multi-channel intermediate DW / up0 buffer for L1-tiled 1x1 conv
    float* mhsaQkv;            // [3 * dAttn, (S/16)^2] QKV buffer (allocated only when dAttn > 0)
    float* mhsaOut;            // [dAttn, (S/16)^2] attention output buffer (allocated only when dAttn > 0)
    float* mhsaScores;         // [kMaxPoolThreads, (S/16)^2] per-worker softmax scratch (allocated only when dAttn > 0)
    float* stripBuf;           // [kMaxPoolThreads, 48, maxPwInC] per-worker L1-strip packed input scratch
    int8_t* stripQ8Buf;        // [kMaxPoolThreads, 48, maxPwInCPad16] per-worker W8A8 packed int8 strip (quantMode==2)
    float* stripQ8Scale;       // [kMaxPoolThreads, 48] per-worker W8A8 per-pixel activation scale (quantMode==2)
    uint8_t* stripQ8NonFinite; // [kMaxPoolThreads, 48] per-worker W8A8 non-finite flag (quantMode==2)
    size_t skipCap;
    size_t workACap;
    size_t workBCap;
    size_t upCap;
    size_t dwCap;
    size_t mhsaQkvCap;
    size_t mhsaOutCap;
    size_t mhsaScoresCap;
    size_t stripCap;
    size_t stripQ8Cap;
    size_t stripQ8ScaleCap;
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
 * Computes exact dynamic parameter counts, scale count, and total file size for an
 * arch=4 BubbleMicroUNetV4 specification (37 layers when dAttn > 0 and nBot == 3,
 * 35 when dAttn == 0 and nBot == 3; quantMode 0=FP16, 1=W8A32 per-out-ch int8 + fp16 scales).
 * Returns BUBBLE_STATUS_OK on valid spec, BUBBLE_STATUS_INVALID_ARG otherwise.
 */
BubbleStatusC bubbleComputeArch4ParamCounts(
    uint16_t c0,
    uint16_t c1,
    uint16_t c2,
    uint16_t c3,
    uint16_t cb,
    uint16_t nBot,
    uint16_t cr,
    uint16_t outChannels,
    uint16_t inChannels,
    uint16_t dAttn,
    uint16_t numHeads,
    uint16_t quantMode,
    uint32_t* outWeightCount,
    uint32_t* outBiasCount,
    uint32_t* outScaleCount,
    size_t* outFileBytes);

/**
 * Computes exact dynamic parameter counts, scale count, and total file size for an
 * arch=5 BubbleMicroUNetV5 specification:
 *   - Identical layer sequence to arch=4 PLUS 4 anisotropic StripDW layers appended
 *     immediately after `enc1_res`'s 3x3 DWConv and `enc2_res`'s 3x3 DWConv:
 *       1. `enc1_strip_v` (c1, 15): 15x1 vertical DWConv (zero-padded padY=7)
 *       2. `enc1_strip_h` (c1, 15): 1x15 horizontal DWConv (zero-padded padX=7)
 *       3. `enc2_strip_v` (c2, 15): 15x1 vertical DWConv (zero-padded padY=7)
 *       4. `enc2_strip_h` (c2, 15): 1x15 horizontal DWConv (zero-padded padX=7)
 *   - Exact forward equation for `enc1_res` & `enc2_res` depthwise stage:
 *       dwPreAct[c,y,x] = (dw3x3(x) + stripV(x)) + stripH(x)
 *       dwPlane[c,y,x]  = SiLU(dwPreAct[c,y,x])
 *       out[c,y,x]      = SiLU(x[c,y,x] + pw1x1(dwPlane)[c,y,x])
 *     where each of dw3x3, stripV, stripH includes its own per-channel bias.
 *   - quantMode == 1: W8A32 (all layers unpacked to FP32).
 *   - quantMode == 2: W8A8 symmetric [-127, 127] (INT8_MIN=-128 strictly rejected on load):
 *       * FP32 (dequantized W8A32): `enc0_conv`, all 3x3 DWConv & StripDW layers,
 *         `mhsa_qkv`, `mhsa_proj`, and final `head` (`cr -> outChannels`).
 *       * W8A8 INT8 zero-bloat (`pwWeightsQ8`): all heavy intermediate 1x1 PWConv layers
 *         (`enc0_res.pw`, `down1.pw`, `enc1_res.pw`, `down2.pw`, `enc2_res.pw`, `down3.pw`,
 *          `enc3_res.pw`, `down4.pw`, `bot[0..nBot-1].pw`, `dec3.pw`, `dec2.pw`, `dec1.pw`,
 *          `refine_proj`, `refine_res1.pw`, `refine_res2.pw`).
 * Returns BUBBLE_STATUS_OK on valid spec, BUBBLE_STATUS_INVALID_ARG otherwise.
 */
BubbleStatusC bubbleComputeArch5ParamCounts(
    uint16_t c0,
    uint16_t c1,
    uint16_t c2,
    uint16_t c3,
    uint16_t cb,
    uint16_t nBot,
    uint16_t cr,
    uint16_t outChannels,
    uint16_t inChannels,
    uint16_t dAttn,
    uint16_t numHeads,
    uint16_t quantMode,
    uint32_t* outWeightCount,
    uint32_t* outBiasCount,
    uint32_t* outScaleCount,
    size_t* outFileBytes);

/** Alias forwarding to `bubbleComputeArch5ParamCounts`. */
BubbleStatusC bubbleMicroUNetComputeArch5ParamCounts(
    uint16_t c0,
    uint16_t c1,
    uint16_t c2,
    uint16_t c3,
    uint16_t cb,
    uint16_t nBot,
    uint16_t cr,
    uint16_t outChannels,
    uint16_t inChannels,
    uint16_t dAttn,
    uint16_t numHeads,
    uint16_t quantMode,
    uint32_t* outWeightCount,
    uint32_t* outBiasCount,
    uint32_t* outScaleCount,
    size_t* outFileBytes);

/** Returns total resident heap bytes owned by a loaded model's weight/scale/bias buffers. */
size_t bubbleMicroUNetModelResidentWeightBytes(const BubbleMicroUNetModelC* model);

/**
 * Computes the v4 5th input channel (`ch4`): corner-safe geodesic proximity map
 * from BT.709 uint8 luma with 3x3 morphological dark closing, 2 bidirectional
 * raster passes blocking 45-deg 1px diagonal black walls, and rational decay.
 * Caller supplies dedicated `uint8_t` scratch buffers `dilBuf` and `closedDark`
 * (each S*S bytes) and output `distBuf` (S*S floats).
 */
#ifdef __cplusplus
void bubbleComputeCornerSafeGeodesicCh4(
    const uint8_t* luma,
    uint8_t* dilBuf,
    uint8_t* closedDark,
    float* distBuf,
    uint32_t S,
    int32_t tapX,
    int32_t tapY) noexcept;
#else
void bubbleComputeCornerSafeGeodesicCh4(
    const uint8_t* luma,
    uint8_t* dilBuf,
    uint8_t* closedDark,
    float* distBuf,
    uint32_t S,
    int32_t tapX,
    int32_t tapY);
#endif

/**
 * Configures worker thread count for the optional pthread pool (Android arm64
 * or host builds with -DBUBBLE_ENABLE_PTHREAD_POOL=1):
 *   numThreads <= 0 : automatic `min(4, max(2, cores / 2))`
 *   numThreads == 1 : force single-threaded execution
 *   numThreads >= 2 : clamp to [2, 4]
 * No-op on WASM / armeabi-v7a builds without pthread pool.
 */
void bubbleMicroUNetSetThreadCount(int32_t numThreads);

/**
 * Cleanly shuts down the optional pthread worker pool (idempotent; no-op when
 * BUBBLE_USE_PTHREAD_POOL == 0). Subsequent parallelFor calls fall back to
 * synchronous single-threaded execution on the caller thread.
 */
#ifdef __cplusplus
void bubbleMicroUNetShutdownThreadPool(void) noexcept;
float bubbleMicroUNetDotPlaneForTest(const float* a, const float* b, size_t n) noexcept;
BubbleStatusC bubbleMicroUNetRunPw1x1ForTest(
    const float* inSeg0,
    int32_t cSeg0,
    const float* inSeg1,
    int32_t cSeg1,
    const float* inSeg2,
    int32_t cSeg2,
    const float* residualX,
    int32_t outC,
    size_t planeN,
    const float* pwW,
    const float* pwB,
    int32_t mode,
    uint8_t usePackedWeights,
    float* out) noexcept;
BubbleStatusC bubbleMicroUNetRunPw1x1W8A8ForTest(
    const float* inSeg0,
    int32_t cSeg0,
    const float* inSeg1,
    int32_t cSeg1,
    const float* inSeg2,
    int32_t cSeg2,
    const float* residualX,
    int32_t outC,
    size_t planeN,
    const int8_t* pwQ8RowMajor,
    const float* pwScales,
    const float* pwB,
    int32_t mode,
    float* out) noexcept;
BubbleStatusC bubbleMicroUNetRunStripDwForTest(
    const float* src,
    int32_t ch,
    int32_t h,
    int32_t w,
    const float* stripVW,
    const float* stripVB,
    const float* stripHW,
    const float* stripHB,
    float* inOutDst) noexcept;
#else
void bubbleMicroUNetShutdownThreadPool(void);
float bubbleMicroUNetDotPlaneForTest(const float* a, const float* b, size_t n);
BubbleStatusC bubbleMicroUNetRunPw1x1ForTest(
    const float* inSeg0,
    int32_t cSeg0,
    const float* inSeg1,
    int32_t cSeg1,
    const float* inSeg2,
    int32_t cSeg2,
    const float* residualX,
    int32_t outC,
    size_t planeN,
    const float* pwW,
    const float* pwB,
    int32_t mode,
    uint8_t usePackedWeights,
    float* out);
BubbleStatusC bubbleMicroUNetRunPw1x1W8A8ForTest(
    const float* inSeg0,
    int32_t cSeg0,
    const float* inSeg1,
    int32_t cSeg1,
    const float* inSeg2,
    int32_t cSeg2,
    const float* residualX,
    int32_t outC,
    size_t planeN,
    const int8_t* pwQ8RowMajor,
    const float* pwScales,
    const float* pwB,
    int32_t mode,
    float* out);
BubbleStatusC bubbleMicroUNetRunStripDwForTest(
    const float* src,
    int32_t ch,
    int32_t h,
    int32_t w,
    const float* stripVW,
    const float* stripVB,
    const float* stripHW,
    const float* stripHB,
    float* inOutDst);
#endif

/** Zero-initializes model struct (must be called before first load/free). */
void bubbleMicroUNetModelInit(BubbleMicroUNetModelC* model);

/** Frees unpacked weights/biases and resets model to unloaded state. */
void bubbleMicroUNetModelFree(BubbleMicroUNetModelC* model);

/**
 * Validates and loads any supported .mabm v2 architecture:
 *   - Legacy v2/arch=2 .mabm (exact 221,508 B, 256x256, 4-in/1-out, 106,512 W / 2,105 B)
 *   - Dynamic v2/arch=3 .mabm (256|320, 4-in/1..2-out, 8x u16 at [28..43], 20 zero bytes [44..63])
 *   - Dynamic v2/arch=4 .mabm (256|320|384, 5-in/1..3-out, optional TinyMHSA, quantMode 0=FP16|1=W8A32,
 *     scaleCount at [52..55], 8 zero bytes [56..63], IEEE CRC32 over bytes[64..EOF), finite check).
 *   - Dynamic v2/arch=5 .mabm (256|320|384, 5-in/1..3-out, optional TinyMHSA, enc1/enc2 15x1+1x15 StripDW,
 *     quantMode 1=W8A32|2=W8A8 symmetric [-127,127] rejecting -128, scaleCount at [52..55],
 *     8 zero bytes [56..63], IEEE CRC32 over bytes[64..EOF), finite check).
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
 * Builds the resolution-invariant [inChannels, size, size] planar CHW float32 input tensor
 * (size in {256, 320, 384}, inChannels in {4, 5}) from premultiplied RGBA_8888 ROI crop
 * composited onto white paper:
 *   - ch0..2: RGB in [0, 1] (inverted when invertLuma != 0)
 *   - ch3   : v3 Hybrid Cavity-Aware Tap Prior (1px pre-eroded whiteCore, R7 8-conn, R8-a kanji escape;
 *             color pages P95(cMag) >= 28 add local (Y, Co, Cg) similarity & chroma-wall awareness)
 *   - ch4   : (when inChannels == 5) Corner-Safe Geodesic Distance prior via `bubbleComputeCornerSafeGeodesicCh4`
 *             (bit-exact B&W path when P95(cMag) < 28; chroma-gradient wall fused when P95(cMag) >= 28).
 */
BubbleStatusC bubbleBuildMicroUNetInputRgbaV4(
    const uint8_t* rgba,
    int32_t strideBytes,
    int32_t size,
    int32_t inChannels,
    float tapX,
    float tapY,
    uint8_t invertLuma,
    float* outInput);

/** 4-channel v2/v3 wrapper forwarding to `bubbleBuildMicroUNetInputRgbaV4(..., 4, ...)`. */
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
 * Runs the dynamic BubbleMicroUNet forward pass (arch=2, arch=3, arch=4, or arch=5):
 *   inputSxS:           [inChannels, S, S] float32 in [0, 1] where S = model->inputSize
 *   outProbStickerSxS:  [S, S] float32 Channel-0 probability in [0, 1] (required)
 *   outProbOwnRimSxS:   optional [S, S] float32 Channel-1 own-rim probability (may be NULL;
 *                       if non-NULL and model->outChannels < 2, zero-filled cleanly)
 *   outProbNeckWallSxS: optional [S, S] float32 Channel-2 semantic neck-wall probability (may be NULL;
 *                       if non-NULL and model->outChannels < 3, zero-filled cleanly).
 */
BubbleStatusC bubbleMicroUNetForwardV4(
    const BubbleMicroUNetModelC* model,
    BubbleMicroUNetArenaC* arena,
    const float* inputSxS,
    float* outProbStickerSxS,
    float* outProbOwnRimSxS,
    float* outProbNeckWallSxS,
    BubbleCancelFn cancelFn,
    void* cancelCtx,
    const int32_t* activeEpochPtr,
    int32_t expectedEpoch);

/** Dual-head wrapper forwarding to `bubbleMicroUNetForwardV4(..., nullptr, ...)`. */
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
 * Bilinearly downsamples a tightly packed srcSize x srcSize premultiplied RGBA_8888
 * buffer (srcSize in [1..512], typically 320 or 384) to 256 x 256 while enforcing
 * premultiplied alpha invariants (r/g/b <= a) without stride skew.
 */
BubbleStatusC bubbleDownsampleSquareRgbaTo256(
    const uint8_t* src,
    int32_t srcSize,
    uint8_t* dst256);

/**
 * Prepares the 256x256 guide RGBA buffer, scaled tap coordinates, and scaled
 * physical-page valid rect [outVx0, outVy0, outVx1, outVy1) when falling back from
 * a larger model grid (e.g. 320 or 384) to `predictClassicBubbleMask256Clipped`.
 */
BubbleStatusC bubblePrepareClassicFallback256(
    const uint8_t* srcRgba,
    int32_t srcSize,
    float tapX,
    float tapY,
    int32_t vx0,
    int32_t vy0,
    int32_t vx1,
    int32_t vy1,
    uint8_t* dstRgba256,
    float* outTapX256,
    float* outTapY256,
    int32_t* outVx0,
    int32_t* outVy0,
    int32_t* outVx1,
    int32_t* outVy1);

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
 * Dynamic resolution-invariant Stage-3 isolation & gating (size in {256, 320, 384})
 * with optional v4 semantic neck-wall barrier (`probNeckWallOrNull`: outside r<=3px of tap,
 * pixels with probNeckWall >= 0.45f are unioned into hard barrier and attenuate prob by
 * `1 - probNeckWall` before connected-component flood), R7 8-connected eroded flood,
 * R9-a/b geodesic dark-spike & black-bg-bristle extension, Guardrail-A (`isBlackSurround`),
 * optional dual-head `probOwnRimOrNull` guidance, neighbor suppression, and valid-rect clipping.
 *
 * `outCleanedProb` may alias `probSticker`; `outCleanedRimOrNull` may alias
 * `probOwnRimOrNull` or be NULL.
 */
BubbleStatusC extractTightBubbleBoundsWithBarrierV4(
    const float* probSticker,
    const float* probOwnRimOrNull,
    const float* probNeckWallOrNull,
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

/** v3 dual-head Stage-3 wrapper forwarding to `extractTightBubbleBoundsWithBarrierV4(..., nullptr, ...)`. */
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
