/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// Host bubble test suite: MicroUNet v2/v4/v5 inference, golden parity, DSResBlock dilation, W8A32/W8A8 & TinyMHSA determinism, qNaN propagation, dotPlane, L1-Strip PW 1x1, and StripDW 15x1/1x15.

#include "host_bubble_test_common.h"

namespace bubble_host_test {

namespace {

static bool parseJsonIntAfterKey(const char* json, const char* key, int32_t* outVal) {
    const char* p = strstr(json, key);
    if (!p) return false;
    p += strlen(key);
    while (*p && (*p == ' ' || *p == '\t' || *p == '\n' || *p == '\r' || *p == ':')) ++p;
    char* end = nullptr;
    long v = strtol(p, &end, 10);
    if (end == p) return false;
    *outVal = static_cast<int32_t>(v);
    return true;
}

static bool parseJson2DGridU8(const char* json, const char* key, int32_t rows, int32_t cols, uint8_t* outGrid) {
    const char* p = strstr(json, key);
    if (!p) return false;
    p = strchr(p, '[');
    if (!p) return false;
    int32_t count = 0;
    const int32_t total = rows * cols;
    while (*p && count < total) {
        if (*p >= '0' && *p <= '9') {
            char* end = nullptr;
            long v = strtol(p, &end, 10);
            if (end == p || v < 0 || v > 255) return false;
            outGrid[count++] = static_cast<uint8_t>(v);
            p = end;
        } else {
            ++p;
        }
    }
    return count == total;
}

static bool parseJsonHexU32AfterKey(const char* json, const char* key, uint32_t* outVal) {
    const char* p = strstr(json, key);
    if (!p) return false;
    p += strlen(key);
    while (*p && (*p == ' ' || *p == '\t' || *p == '\n' || *p == '\r' || *p == ':' || *p == '"')) ++p;
    char* end = nullptr;
    unsigned long v = strtoul(p, &end, 16);
    if (end == p) return false;
    *outVal = static_cast<uint32_t>(v);
    return true;
}

static float refSilu(float x) {
    if (x < -80.0f) x = -80.0f;
    if (x > 80.0f) x = 80.0f;
    return x / (1.0f + expf(-x));
}

static inline float refExpfCw6Host(float x) {
    constexpr float kInvLn2 = 1.4426950408889634f;
    constexpr float kLn2Hi = 0.693145751953125f;
    constexpr float kLn2Lo = 1.4286068203094172e-6f;
    const float kf = floorf(x * kInvLn2 + 0.5f);
    const float r = (x - kf * kLn2Hi) - kf * kLn2Lo;
    const float r2 = r * r;
    const float p01 = 1.0f + r;
    const float p23 = 0.5f + 0.166664720f * r;
    const float p45 = 0.0416666418f + 0.0083755255f * r;
    const float p456 = p45 + 0.0013888949f * r2;
    const float p = p01 + r2 * (p23 + r2 * p456);
    const uint32_t scaleBits = static_cast<uint32_t>(static_cast<int32_t>(kf) + 127) << 23;
    float scale = 0.0f;
    memcpy(&scale, &scaleBits, sizeof(scale));
    return p * scale;
}

static inline float refSiluHost(float x) {
    if (!isfinite(x)) return NAN;
    if (x <= -80.0f) return 0.0f;
    if (x >= 80.0f) return 80.0f;
    return x / (1.0f + refExpfCw6Host(-x));
}

static inline float refSigmoidHost(float x) {
    if (!isfinite(x)) return NAN;
    if (x <= -80.0f) return 0.0f;
    if (x >= 80.0f) return 1.0f;
    return 1.0f / (1.0f + refExpfCw6Host(-x));
}

static uint32_t floatUlpDiffHost(float a, float b) {
    uint32_t ua = 0u, ub = 0u;
    memcpy(&ua, &a, sizeof(ua));
    memcpy(&ub, &b, sizeof(ub));
    if (ua == ub) return 0u;
    const uint32_t ia = (ua & 0x80000000u) ? (0x80000000u - ua) : (ua + 0x80000000u);
    const uint32_t ib = (ub & 0x80000000u) ? (0x80000000u - ub) : (ub + 0x80000000u);
    return (ia > ib) ? (ia - ib) : (ib - ia);
}

// 16. BubbleMicroUNet .mabm v2/v3/v4 golden parity (all 3 heads <= 1 LSB) + Guided Filter golden parity (0 LSB)
static bool testMicroUNetAndGuidedFilterGoldenParity() {
    static const char* kMabmPaths[] = {
        "android/app/src/standard/assets/bubble_micro_unet_v2.mabm",
        "app/src/standard/assets/bubble_micro_unet_v2.mabm",
        "../app/src/standard/assets/bubble_micro_unet_v2.mabm",
        "../../standard/assets/bubble_micro_unet_v2.mabm",
    };
    static const char* kGoldenPaths[] = {
        "tests/fixtures/manga-bubble-mask-golden.json",
        "../tests/fixtures/manga-bubble-mask-golden.json",
        "../../tests/fixtures/manga-bubble-mask-golden.json",
        "../../../../../tests/fixtures/manga-bubble-mask-golden.json",
    };

    size_t mabmSize = 0u;
    uint8_t* mabmBytes = readFileBytes(kMabmPaths, 4, &mabmSize);
    CHECK(mabmBytes != nullptr, "unable to locate bubble_micro_unet_v2.mabm");
    CHECK(mabmSize >= BUBBLE_MABM_HEADER_BYTES, "unexpected .mabm size %zu", mabmSize);

    size_t goldenSize = 0u;
    uint8_t* goldenBytes = readFileBytes(kGoldenPaths, 4, &goldenSize);
    CHECK(goldenBytes != nullptr, "unable to locate tests/fixtures/manga-bubble-mask-golden.json");
    const char* goldenJson = reinterpret_cast<const char*>(goldenBytes);

    int32_t schemaVersion = 0;
    int32_t modelBytesJson = 0;
    uint32_t expectedCrc32 = 0u;
    uint8_t expectedGrid16[256];
    uint8_t expectedRimGrid16[256];
    uint8_t expectedNeckGrid16[256];
    uint8_t expectedGf8[64];
    int32_t expectedFgArea = 0;
    int32_t expectedRimArea = 0;
    int32_t expectedNeckArea = 0;
    CHECK(parseJsonIntAfterKey(goldenJson, "\"schemaVersion\"", &schemaVersion) && schemaVersion == 2,
          "expected schemaVersion == 2, got %d", schemaVersion);
    CHECK(parseJsonIntAfterKey(goldenJson, "\"modelBytes\"", &modelBytesJson) &&
              modelBytesJson == static_cast<int32_t>(mabmSize),
          "expected modelBytes == %zu, got %d", mabmSize, modelBytesJson);
    CHECK(parseJsonHexU32AfterKey(goldenJson, "\"crc32Hex\"", &expectedCrc32),
          "failed to parse crc32Hex");
    CHECK(parseJson2DGridU8(goldenJson, "\"expectedGrid16x16U8\"", 16, 16, expectedGrid16),
          "failed to parse expectedGrid16x16U8");
    CHECK(parseJsonIntAfterKey(goldenJson, "\"expectedForegroundArea\"", &expectedFgArea),
          "failed to parse expectedForegroundArea");
    CHECK(parseJson2DGridU8(goldenJson, "\"expectedGrid8x8U8\"", 8, 8, expectedGf8),
          "failed to parse expectedGrid8x8U8");

    const bool isV4Golden = (strstr(goldenJson, "\"analytic_oval_strokes_v4\"") != nullptr);
    const bool isV3Golden = (strstr(goldenJson, "\"analytic_oval_strokes_v3\"") != nullptr);
    const bool isV22Golden = (strstr(goldenJson, "\"analytic_oval_strokes_v2_2\"") != nullptr);
    CHECK(isV4Golden || isV3Golden || isV22Golden,
          "expected analytic_oval_strokes_v4/v3/v2_2 golden fixture");

    BubbleMicroUNetModelC model;
    bubbleMicroUNetModelInit(&model);
    BubbleMicroUNetArenaC arena;
    bubbleMicroUNetArenaInit(&arena);

    const BubbleStatusC loadSt = bubbleMicroUNetModelLoad(&model, mabmBytes, mabmSize);
    CHECK(loadSt == BUBBLE_STATUS_OK, "model load failed: %d", loadSt);
    CHECK(model.loaded == 1u && model.crc32 == expectedCrc32,
          "unexpected CRC32 0x%08x (expected 0x%08x)", model.crc32, expectedCrc32);
    const uint32_t S = model.inputSize;
    const size_t hw = static_cast<size_t>(S) * static_cast<size_t>(S);
    const uint32_t inCh = model.inChannels;
    CHECK(S == 256u || S == 320u || S == 384u, "unexpected golden inputSize %u", S);
    const bool expectDualRim = (model.outChannels >= 2u);
    const bool expectTripleNeck = (model.outChannels >= 3u);
    if (expectDualRim) {
        CHECK(parseJson2DGridU8(goldenJson, "\"expectedRimGrid16x16U8\"", 16, 16, expectedRimGrid16),
              "failed to parse expectedRimGrid16x16U8 for multi-head model");
        CHECK(parseJsonIntAfterKey(goldenJson, "\"expectedRimArea\"", &expectedRimArea),
              "failed to parse expectedRimArea for multi-head model");
    }
    if (expectTripleNeck) {
        CHECK(parseJson2DGridU8(goldenJson, "\"expectedNeckGrid16x16U8\"", 16, 16, expectedNeckGrid16),
              "failed to parse expectedNeckGrid16x16U8 for 3-head model");
        CHECK(parseJsonIntAfterKey(goldenJson, "\"expectedNeckArea\"", &expectedNeckArea),
              "failed to parse expectedNeckArea for 3-head model");
    }

    float* inp = static_cast<float*>(malloc(static_cast<size_t>(inCh) * hw * sizeof(float)));
    float* prob = static_cast<float*>(malloc(hw * sizeof(float)));
    float* rimProb = static_cast<float*>(malloc(hw * sizeof(float)));
    float* neckProb = static_cast<float*>(malloc(hw * sizeof(float)));
    CHECK(inp != nullptr && prob != nullptr && rimProb != nullptr && neckProb != nullptr, "alloc failed");

    CHECK(buildAnalyticGoldenInputForModel(S, inCh, inp), "buildAnalyticGoldenInputForModel failed");
    const float* chT = inp + 3u * hw;
    const int32_t cxI = static_cast<int32_t>(floorf(128.0f * (static_cast<float>(S) / 256.0f) + 0.5f));
    const int32_t cyI = static_cast<int32_t>(floorf(124.0f * (static_cast<float>(S) / 256.0f) + 0.5f));
    CHECK(chT[static_cast<size_t>(cyI) * S + static_cast<size_t>(cxI)] >= 0.99f,
          "Ch3 center tap should include cavHint (~1.0), got %.4f",
          chT[static_cast<size_t>(cyI) * S + static_cast<size_t>(cxI)]);
    CHECK(chT[8u * S + 8u] < 0.15f, "Ch3 outer corner should not receive cavHint, got %.4f",
          chT[8u * S + 8u]);
    if (inCh == 5u) {
        const float* ch4 = inp + 4u * hw;
        CHECK(ch4[static_cast<size_t>(cyI) * S + static_cast<size_t>(cxI)] >= 0.999f,
              "Ch4 geodesic at tap must equal 1.0, got %.4f",
              ch4[static_cast<size_t>(cyI) * S + static_cast<size_t>(cxI)]);
        CHECK(ch4[8u * S + 8u] < 0.25f, "Ch4 geodesic outside oval border must decay strongly, got %.4f",
              ch4[8u * S + 8u]);
    }

    const double t0 = nowMs();
    const BubbleStatusC fwdSt = bubbleMicroUNetForwardV4(
        &model, &arena, inp, prob,
        expectDualRim ? rimProb : nullptr,
        expectTripleNeck ? neckProb : nullptr,
        nullptr, nullptr, nullptr, 0);
    const double dtMs = nowMs() - t0;
    CHECK(fwdSt == BUBBLE_STATUS_OK, "forward pass failed: %d", fwdSt);

    for (size_t i = 0u; i < hw; ++i) {
        CHECK(isfinite(prob[i]) && prob[i] >= 0.0f && prob[i] <= 1.0f,
              "non-finite or out-of-range forward output at %zu: %.6f", i, prob[i]);
        if (expectDualRim) {
            CHECK(isfinite(rimProb[i]) && rimProb[i] >= 0.0f && rimProb[i] <= 1.0f,
                  "non-finite or out-of-range rim output at %zu: %.6f", i, rimProb[i]);
        }
        if (expectTripleNeck) {
            CHECK(isfinite(neckProb[i]) && neckProb[i] >= 0.0f && neckProb[i] <= 1.0f,
                  "non-finite or out-of-range neck output at %zu: %.6f", i, neckProb[i]);
        }
    }

    {
        const int32_t stride16 = static_cast<int32_t>(S / 16u);
        const int32_t off16 = stride16 / 2;
        int32_t maxAbsDiff = 0;
        int32_t inter16 = 0;
        int32_t union16 = 0;
        for (int32_t r = 0; r < 16; ++r) {
            for (int32_t c = 0; c < 16; ++c) {
                const float p = prob[static_cast<size_t>(off16 + r * stride16) * S + static_cast<size_t>(off16 + c * stride16)];
                const int32_t actualU8 = static_cast<int32_t>(floorf(p * 255.0f + 0.5f));
                const int32_t expU8 = static_cast<int32_t>(expectedGrid16[r * 16 + c]);
                const int32_t diff = abs(actualU8 - expU8);
                if (diff > maxAbsDiff) maxAbsDiff = diff;
                const bool aBin = actualU8 >= 128;
                const bool eBin = expU8 >= 128;
                if (aBin && eBin) ++inter16;
                if (aBin || eBin) ++union16;
            }
        }
        const double gridIou = union16 > 0 ? static_cast<double>(inter16) / static_cast<double>(union16) : 0.0;

        int32_t fgArea = 0;
        for (size_t i = 0u; i < hw; ++i) {
            if (prob[i] >= 0.5f) ++fgArea;
        }
        const int32_t areaDelta = abs(fgArea - expectedFgArea);
        const double areaRatio = expectedFgArea > 0 ? (1.0 - static_cast<double>(areaDelta) / static_cast<double>(expectedFgArea)) : 1.0;

        printf("  [GOLDEN] BubbleMicroUNet arch=%u S=%u inCh=%u outCh=%u quant=%u: maxAbsErr=%d LSB, grid16_IoU=%.6f, fgArea=%d (expected=%d, match=%.6f), time=%.2f ms\n",
               model.archId, S, inCh, model.outChannels, model.quantMode, maxAbsDiff, gridIou, fgArea, expectedFgArea, areaRatio, dtMs);

        CHECK(maxAbsDiff <= 1, "BubbleMicroUNet sticker maxAbsDiff=%d > 1 LSB", maxAbsDiff);
        CHECK(gridIou >= 0.999, "BubbleMicroUNet sticker binary IoU=%.6f < 0.999", gridIou);
        CHECK(areaDelta <= 4, "BubbleMicroUNet fgArea drift=%d > 4 (got %d vs expected %d)", areaDelta, fgArea, expectedFgArea);

        if (expectDualRim) {
            int32_t rimMaxAbsDiff = 0;
            int32_t rimArea = 0;
            for (int32_t r = 0; r < 16; ++r) {
                for (int32_t c = 0; c < 16; ++c) {
                    const float p = rimProb[static_cast<size_t>(off16 + r * stride16) * S + static_cast<size_t>(off16 + c * stride16)];
                    const int32_t actualU8 = static_cast<int32_t>(floorf(p * 255.0f + 0.5f));
                    const int32_t expU8 = static_cast<int32_t>(expectedRimGrid16[r * 16 + c]);
                    const int32_t diff = abs(actualU8 - expU8);
                    if (diff > rimMaxAbsDiff) rimMaxAbsDiff = diff;
                }
            }
            for (size_t i = 0u; i < hw; ++i) {
                if (rimProb[i] >= 0.5f) ++rimArea;
            }
            const int32_t rimAreaDelta = abs(rimArea - expectedRimArea);
            printf("  [GOLDEN] BubbleMicroUNet Ch1 own_rim: maxAbsErr=%d LSB, rimArea=%d (expected=%d)\n",
                   rimMaxAbsDiff, rimArea, expectedRimArea);
            CHECK(rimMaxAbsDiff <= 1, "BubbleMicroUNet own_rim maxAbsDiff=%d > 1 LSB", rimMaxAbsDiff);
            CHECK(rimAreaDelta <= 4, "BubbleMicroUNet rimArea drift=%d > 4 (got %d vs expected %d)",
                  rimAreaDelta, rimArea, expectedRimArea);
        }
        if (expectTripleNeck) {
            int32_t neckMaxAbsDiff = 0;
            int32_t neckArea = 0;
            for (int32_t r = 0; r < 16; ++r) {
                for (int32_t c = 0; c < 16; ++c) {
                    const float p = neckProb[static_cast<size_t>(off16 + r * stride16) * S + static_cast<size_t>(off16 + c * stride16)];
                    const int32_t actualU8 = static_cast<int32_t>(floorf(p * 255.0f + 0.5f));
                    const int32_t expU8 = static_cast<int32_t>(expectedNeckGrid16[r * 16 + c]);
                    const int32_t diff = abs(actualU8 - expU8);
                    if (diff > neckMaxAbsDiff) neckMaxAbsDiff = diff;
                }
            }
            for (size_t i = 0u; i < hw; ++i) {
                if (neckProb[i] >= 0.5f) ++neckArea;
            }
            const int32_t neckAreaDelta = abs(neckArea - expectedNeckArea);
            printf("  [GOLDEN] BubbleMicroUNet Ch2 neck_wall: maxAbsErr=%d LSB, neckArea=%d (expected=%d)\n",
                   neckMaxAbsDiff, neckArea, expectedNeckArea);
            CHECK(neckMaxAbsDiff <= 1, "BubbleMicroUNet neck_wall maxAbsDiff=%d > 1 LSB", neckMaxAbsDiff);
            CHECK(neckAreaDelta <= 4, "BubbleMicroUNet neckArea drift=%d > 4 (got %d vs expected %d)",
                  neckAreaDelta, neckArea, expectedNeckArea);
        }
    }
    free(neckProb);

    // Fast Guided Filter golden fixture (64x64, r=4, eps=1e-3 -> 8x8 checkpoints)
    float gfGuide[64 * 64];
    float gfProb[64 * 64];
    uint8_t gfOut[64 * 64];
    for (int32_t y = 0; y < 64; ++y) {
        const float dy = (static_cast<float>(y) - 32.0f) / 22.0f;
        for (int32_t x = 0; x < 64; ++x) {
            const float dx = (static_cast<float>(x) - 32.0f) / 18.0f;
            const float d2 = dx * dx + dy * dy;
            const int32_t idx = y * 64 + x;
            gfGuide[idx] = (d2 >= 0.85f && d2 <= 1.15f) ? 0.05f : 0.96f;
            float p = 1.0f - (d2 - 0.75f) * 1.1f;
            if (p < 0.0f) p = 0.0f;
            if (p > 1.0f) p = 1.0f;
            gfProb[idx] = p;
        }
    }
    const BubbleStatusC gfSt = guidedFilterSnapMaskToNativeCrop(
        gfGuide, gfProb, 64, 64, 4, 1.0e-3f, gfOut, nullptr, nullptr);
    CHECK(gfSt == BUBBLE_STATUS_OK, "guidedFilter failed: %d", gfSt);

    int32_t gfMaxErr = 0;
    for (int32_t r = 0; r < 8; ++r) {
        for (int32_t c = 0; c < 8; ++c) {
            const int32_t act = static_cast<int32_t>(gfOut[(4 + r * 8) * 64 + (4 + c * 8)]);
            const int32_t exp = static_cast<int32_t>(expectedGf8[r * 8 + c]);
            const int32_t diff = abs(act - exp);
            if (diff > gfMaxErr) gfMaxErr = diff;
        }
    }
    printf("  [GOLDEN] GuidedFilter 64x64->8x8: maxAbsErr=%d LSB\n", gfMaxErr);
    CHECK(gfMaxErr <= 1, "GuidedFilter maxAbsErr=%d > 1 LSB", gfMaxErr);

    free(inp);
    free(prob);
    free(rimProb);
    free(mabmBytes);
    free(goldenBytes);
    bubbleMicroUNetArenaFree(&arena);
    bubbleMicroUNetModelFree(&model);
    return true;
}

// 19. DSResBlock(dilation=2) exact zero-padding boundary & residual SiLU(x + h) parity
static bool testDSResBlockDilation2Boundary() {
    constexpr int32_t C = 2;
    constexpr int32_t H = 8;
    constexpr int32_t W = 8;
    constexpr size_t P = static_cast<size_t>(H) * static_cast<size_t>(W);

    float inp[C * H * W];
    for (int32_t c = 0; c < C; ++c) {
        for (int32_t y = 0; y < H; ++y) {
            for (int32_t x = 0; x < W; ++x) {
                inp[c * P + y * W + x] = 0.1f * static_cast<float>((c + 1) * (y + 1) + x) - 0.5f;
            }
        }
    }

    float dwW[C * 9];
    for (int32_t i = 0; i < C * 9; ++i) {
        dwW[i] = 0.08f * static_cast<float>((i % 5) - 2);
    }
    const float dwB[C] = {0.15f, -0.10f};
    const float pwW[C * C] = {0.6f, -0.25f, 0.35f, 0.5f};
    const float pwB[C] = {0.05f, -0.08f};

    float actual[C * H * W];
    float dwScratch[H * W];
    const BubbleStatusC st = bubbleMicroUNetRunDSResBlock(
        inp, C, H, W, 2, dwW, dwB, pwW, pwB, dwScratch, actual);
    CHECK(st == BUBBLE_STATUS_OK, "bubbleMicroUNetRunDSResBlock failed: %d", st);

    // Exact naive reference with dilation=2 zero padding: iy = y + (ky - 1) * 2, ix = x + (kx - 1) * 2
    float dwRef[C * H * W];
    for (int32_t c = 0; c < C; ++c) {
        const float* kw = dwW + c * 9;
        for (int32_t y = 0; y < H; ++y) {
            for (int32_t x = 0; x < W; ++x) {
                float acc = dwB[c];
                for (int32_t ky = 0; ky < 3; ++ky) {
                    const int32_t iy = y + (ky - 1) * 2;
                    if (iy < 0 || iy >= H) continue;
                    for (int32_t kx = 0; kx < 3; ++kx) {
                        const int32_t ix = x + (kx - 1) * 2;
                        if (ix < 0 || ix >= W) continue;
                        acc += inp[c * P + iy * W + ix] * kw[ky * 3 + kx];
                    }
                }
                dwRef[c * P + y * W + x] = refSilu(acc);
            }
        }
    }

    float maxErr = 0.0f;
    for (int32_t oc = 0; oc < C; ++oc) {
        for (int32_t y = 0; y < H; ++y) {
            for (int32_t x = 0; x < W; ++x) {
                const size_t idx = static_cast<size_t>(oc) * P + static_cast<size_t>(y) * W + static_cast<size_t>(x);
                float h = pwB[oc];
                for (int32_t ic = 0; ic < C; ++ic) {
                    h += pwW[oc * C + ic] * dwRef[ic * P + y * W + x];
                }
                const float expected = refSilu(inp[idx] + h);
                const float err = fabsf(actual[idx] - expected);
                if (err > maxErr) maxErr = err;
            }
        }
    }
    CHECK(maxErr < 1e-5f, "DSResBlock(d=2) maxErr=%.7f >= 1e-5", maxErr);

    // Also verify v2.2 bottleneck dilation=4 on 16x16 feature map with strict zero-padding under ASan/UBSan.
    {
        constexpr int32_t C4 = 2;
        constexpr int32_t H4 = 16;
        constexpr int32_t W4 = 16;
        constexpr size_t P4 = static_cast<size_t>(H4) * static_cast<size_t>(W4);
        float inp4[C4 * H4 * W4];
        for (int32_t c = 0; c < C4; ++c) {
            for (int32_t y = 0; y < H4; ++y) {
                for (int32_t x = 0; x < W4; ++x) {
                    inp4[c * P4 + y * W4 + x] = 0.05f * static_cast<float>((c + 1) * (y - 7) + (x - 8));
                }
            }
        }
        float actual4[C4 * H4 * W4];
        float dwScratch4[H4 * W4];
        CHECK(bubbleMicroUNetRunDSResBlock(
                  inp4, C4, H4, W4, 4, dwW, dwB, pwW, pwB, dwScratch4, actual4) == BUBBLE_STATUS_OK,
              "bubbleMicroUNetRunDSResBlock(d=4, 16x16) failed");

        float dwRef4[C4 * H4 * W4];
        for (int32_t c = 0; c < C4; ++c) {
            const float* kw = dwW + c * 9;
            for (int32_t y = 0; y < H4; ++y) {
                for (int32_t x = 0; x < W4; ++x) {
                    float acc = dwB[c];
                    for (int32_t ky = 0; ky < 3; ++ky) {
                        const int32_t iy = y + (ky - 1) * 4;
                        if (iy < 0 || iy >= H4) continue;
                        for (int32_t kx = 0; kx < 3; ++kx) {
                            const int32_t ix = x + (kx - 1) * 4;
                            if (ix < 0 || ix >= W4) continue;
                            acc += inp4[c * P4 + iy * W4 + ix] * kw[ky * 3 + kx];
                        }
                    }
                    dwRef4[c * P4 + y * W4 + x] = refSilu(acc);
                }
            }
        }
        float maxErr4 = 0.0f;
        for (int32_t oc = 0; oc < C4; ++oc) {
            for (int32_t y = 0; y < H4; ++y) {
                for (int32_t x = 0; x < W4; ++x) {
                    const size_t idx = static_cast<size_t>(oc) * P4 + static_cast<size_t>(y) * W4 + static_cast<size_t>(x);
                    float h = pwB[oc];
                    for (int32_t ic = 0; ic < C4; ++ic) {
                        h += pwW[oc * C4 + ic] * dwRef4[ic * P4 + y * W4 + x];
                    }
                    const float expected = refSilu(inp4[idx] + h);
                    const float err = fabsf(actual4[idx] - expected);
                    if (err > maxErr4) maxErr4 = err;
                }
            }
        }
        CHECK(maxErr4 < 1e-5f, "DSResBlock(d=4, 16x16) maxErr=%.7f >= 1e-5", maxErr4);
    }
    return true;
}

// 49. (v4.5.0 Wave v4-2A) arch=4 param counts, W8A32 exact dequant roundtrip, & malformed header rejection
static bool testV450Arch4ParamCountsW8A32AndMalformedHeaders() {
    // 1. Default arch=4 W8A32 spec: S=384, (20,32,64,128,320), nBot=3, cr=24, inCh=5, outCh=3, dAttn=64, numHeads=4, quantMode=1
    uint32_t wDef = 0u, bDef = 0u, sDef = 0u;
    size_t bytesDef = 0u;
    CHECK(bubbleComputeArch4ParamCounts(20, 32, 64, 128, 320, 3, 24, 3, 5, 64, 4, 1,
                                        &wDef, &bDef, &sDef, &bytesDef) == BUBBLE_STATUS_OK,
          "default arch=4 param counts failed");
    CHECK(wDef == 559148u && bDef == 4811u && sDef == 4811u && bytesDef == 588078u,
          "default arch=4 param counts mismatch: W=%u B=%u S=%u bytes=%zu", wDef, bDef, sDef, bytesDef);

    // 2. dAttn=0 (35-layer) FP16 mode: W = 559148 - (192*320 + 320*64) = 477228, B = 4811 - 512 = 4299
    uint32_t wNoAttn = 0u, bNoAttn = 0u, sNoAttn = 0u;
    size_t bytesNoAttn = 0u;
    CHECK(bubbleComputeArch4ParamCounts(20, 32, 64, 128, 320, 3, 24, 3, 5, 0, 0, 0,
                                        &wNoAttn, &bNoAttn, &sNoAttn, &bytesNoAttn) == BUBBLE_STATUS_OK,
          "dAttn=0 arch=4 param counts failed");
    CHECK(wNoAttn == 477228u && bNoAttn == 4299u && sNoAttn == 0u && bytesNoAttn == 971716u,
          "dAttn=0 arch=4 mismatch: W=%u B=%u S=%u bytes=%zu", wNoAttn, bNoAttn, sNoAttn, bytesNoAttn);

    // 3. Synthetic arch=4 W8A32 load & exact per-output-channel dequant verification
    uint8_t* raw = nullptr;
    size_t rawSize = 0u;
    CHECK(buildSyntheticArch4Mabm(384, 20, 32, 64, 128, 320, 3, 24, 3, 5, 64, 4, 1, &raw, &rawSize),
          "buildSyntheticArch4Mabm default failed");
    CHECK(rawSize == 588078u, "default arch=4 size expected 588078 got %zu", rawSize);

    BubbleMicroUNetModelC mod;
    bubbleMicroUNetModelInit(&mod);
    CHECK(bubbleMicroUNetModelLoad(&mod, raw, rawSize) == BUBBLE_STATUS_OK, "default arch=4 load failed");
    CHECK(mod.loaded == 1u && mod.archId == 4u && mod.inputSize == 384u &&
          mod.inChannels == 5u && mod.outChannels == 3u && mod.nBot == 3u &&
          mod.dAttn == 64u && mod.numHeads == 4u && mod.quantMode == 1u &&
          mod.weightCount == 559148u && mod.biasCount == 4811u && mod.scaleCount == 4811u &&
          mod.botDilations[0] == 1u && mod.botDilations[1] == 2u && mod.botDilations[2] == 4u &&
          mod.refineDilation2 == 2u,
          "arch=4 parsed header fields mismatch");

    // Verify exact bit-for-bit W8A32 dequant on enc0_conv (layer 0: 20 outCh x 45 elems) and head (last layer: 3 outCh x 24 elems)
    const uint8_t* sPtr = raw + 64u;
    const uint8_t* qPtr = sPtr + static_cast<size_t>(mod.scaleCount) * 2u;
    for (uint32_t oc = 0u; oc < 20u; ++oc) {
        const uint16_t sBits = static_cast<uint16_t>(sPtr[oc * 2u] | (static_cast<uint16_t>(sPtr[oc * 2u + 1u]) << 8));
        const float sc = bubbleUnpackFp16ToFloat(sBits);
        for (uint32_t e = 0u; e < 45u; ++e) {
            const size_t idx = static_cast<size_t>(oc) * 45u + static_cast<size_t>(e);
            const float expected = static_cast<float>(static_cast<int8_t>(qPtr[idx])) * sc;
            CHECK(memcmp(&mod.weights[idx], &expected, sizeof(float)) == 0,
                  "W8A32 enc0_conv weight mismatch at idx=%zu", idx);
        }
    }
    const size_t headWOff = static_cast<size_t>(mod.weightCount) - 3u * 24u;
    const size_t headSOff = static_cast<size_t>(mod.scaleCount) - 3u;
    for (uint32_t oc = 0u; oc < 3u; ++oc) {
        const size_t si = headSOff + oc;
        const uint16_t sBits = static_cast<uint16_t>(sPtr[si * 2u] | (static_cast<uint16_t>(sPtr[si * 2u + 1u]) << 8));
        const float sc = bubbleUnpackFp16ToFloat(sBits);
        for (uint32_t e = 0u; e < 24u; ++e) {
            const size_t idx = headWOff + static_cast<size_t>(oc) * 24u + static_cast<size_t>(e);
            const float expected = static_cast<float>(static_cast<int8_t>(qPtr[idx])) * sc;
            CHECK(memcmp(&mod.weights[idx], &expected, sizeof(float)) == 0,
                  "W8A32 head weight mismatch at idx=%zu", idx);
        }
    }
    bubbleMicroUNetModelFree(&mod);

    // 4. Strict rejection of malformed arch=4 headers & corrupted W8A32 scales
    auto expectReject = [&](const uint8_t* buf, size_t sz, const char* reason) -> bool {
        BubbleMicroUNetModelC tmp;
        bubbleMicroUNetModelInit(&tmp);
        const BubbleStatusC st = bubbleMicroUNetModelLoad(&tmp, buf, sz);
        const bool ok = (st == BUBBLE_STATUS_INVALID_ARG && tmp.loaded == 0u);
        bubbleMicroUNetModelFree(&tmp);
        if (!ok) {
            fprintf(stderr, "  Expected INVALID_ARG for %s, got status=%d loaded=%u\n", reason, static_cast<int>(st), tmp.loaded);
        }
        return ok;
    };

    // 4a. Non-zero reserved bytes [56..63]
    for (int32_t r = 56; r < 64; ++r) {
        raw[r] = 1u;
        CHECK(expectReject(raw, rawSize, "non-zero reserved byte [56..63]"), "reserved[%d] accepted", r);
        raw[r] = 0u;
    }

    // 4b. Bad CRC32
    raw[24] ^= 0x80u;
    CHECK(expectReject(raw, rawSize, "bad CRC32"), "bad CRC32 accepted");
    raw[24] ^= 0x80u;

    // 4c. Bad inChannels (4 instead of 5)
    writeLe16Host(raw + 44, 4u);
    CHECK(expectReject(raw, rawSize, "arch=4 inChannels=4"), "inChannels=4 accepted");
    writeLe16Host(raw + 44, 5u);

    // 4d. Bad inputSize (512)
    writeLe32Host(raw + 12, 512u);
    CHECK(expectReject(raw, rawSize, "arch=4 inputSize=512"), "inputSize=512 accepted");
    writeLe32Host(raw + 12, 384u);

    // 4e. Bad dAttn / numHeads combinations
    writeLe16Host(raw + 46, 0u);  // dAttn=0 with numHeads=4
    CHECK(expectReject(raw, rawSize, "dAttn=0 numHeads=4"), "dAttn=0 numHeads=4 accepted");
    writeLe16Host(raw + 46, 64u);
    writeLe16Host(raw + 48, 3u);  // numHeads=3 not in {1,2,4,8}
    CHECK(expectReject(raw, rawSize, "numHeads=3"), "numHeads=3 accepted");
    writeLe16Host(raw + 48, 4u);

    // 4f. Bad quantMode (2) & mismatched scaleCount
    writeLe16Host(raw + 50, 2u);
    CHECK(expectReject(raw, rawSize, "quantMode=2"), "quantMode=2 accepted");
    writeLe16Host(raw + 50, 1u);
    writeLe32Host(raw + 52, 0u);  // scaleCount=0 for quantMode=1
    CHECK(expectReject(raw, rawSize, "scaleCount=0 for W8A32"), "scaleCount=0 accepted");
    writeLe32Host(raw + 52, 4811u);

    // 4g. Negative FP16 scale (-1.0f = 0xBC00) with valid recomputed CRC32
    const uint8_t origS0 = raw[64], origS1 = raw[65];
    writeLe16Host(raw + 64, 0xBC00u);
    writeLe32Host(raw + 24, bubbleComputeCrc32(raw + 64u, rawSize - 64u));
    CHECK(expectReject(raw, rawSize, "negative W8A32 scale"), "negative W8A32 scale accepted");

    // 4h. NaN FP16 scale (0x7E00), +Inf (0x7C00), and zero scales (+0.0f = 0x0000, -0.0f = 0x8000) with valid CRC32
    writeLe16Host(raw + 64, 0x7E00u);
    writeLe32Host(raw + 24, bubbleComputeCrc32(raw + 64u, rawSize - 64u));
    CHECK(expectReject(raw, rawSize, "NaN W8A32 scale"), "NaN W8A32 scale accepted");

    writeLe16Host(raw + 64, 0x7C00u);
    writeLe32Host(raw + 24, bubbleComputeCrc32(raw + 64u, rawSize - 64u));
    CHECK(expectReject(raw, rawSize, "+Inf W8A32 scale"), "+Inf W8A32 scale accepted");

    writeLe16Host(raw + 64, 0x0000u);
    writeLe32Host(raw + 24, bubbleComputeCrc32(raw + 64u, rawSize - 64u));
    CHECK(expectReject(raw, rawSize, "+0.0f W8A32 scale at idx 0"), "+0.0f W8A32 scale at idx 0 accepted");

    writeLe16Host(raw + 64, 0x8000u);
    writeLe32Host(raw + 24, bubbleComputeCrc32(raw + 64u, rawSize - 64u));
    CHECK(expectReject(raw, rawSize, "-0.0f W8A32 scale at idx 0"), "-0.0f W8A32 scale at idx 0 accepted");

    raw[64] = origS0;
    raw[65] = origS1;
    // Also verify zero scale at an interior channel index (idx=42) is strictly rejected.
    const size_t midScaleOff = 64u + 42u * 2u;
    const uint8_t origMid0 = raw[midScaleOff];
    const uint8_t origMid1 = raw[midScaleOff + 1u];
    writeLe16Host(raw + midScaleOff, 0x0000u);
    writeLe32Host(raw + 24, bubbleComputeCrc32(raw + 64u, rawSize - 64u));
    CHECK(expectReject(raw, rawSize, "+0.0f W8A32 scale at interior idx 42"),
          "+0.0f W8A32 scale at interior idx 42 accepted");

    // Smallest positive FP16 subnormal (0x0001 > 0.0f) must still load cleanly.
    writeLe16Host(raw + midScaleOff, 0x0001u);
    writeLe32Host(raw + 24, bubbleComputeCrc32(raw + 64u, rawSize - 64u));
    {
        BubbleMicroUNetModelC subMod;
        bubbleMicroUNetModelInit(&subMod);
        CHECK(bubbleMicroUNetModelLoad(&subMod, raw, rawSize) == BUBBLE_STATUS_OK && subMod.loaded == 1u,
              "positive subnormal W8A32 scale (0x0001) should be accepted");
        bubbleMicroUNetModelFree(&subMod);
    }
    raw[midScaleOff] = origMid0;
    raw[midScaleOff + 1u] = origMid1;
    writeLe32Host(raw + 24, bubbleComputeCrc32(raw + 64u, rawSize - 64u));
    free(raw);

    // 4i. Verify arch=4 channel cap (<= 768) accepts v4-App-Pro (cb=624) and rejects > 768,
    //     and verify arch=3 still strictly rejects S=384.
    CHECK(bubbleComputeArch4ParamCounts(4, 32, 64, 128, 320, 3, 24, 3, 5, 64, 4, 1, nullptr, nullptr, nullptr, nullptr) == BUBBLE_STATUS_INVALID_ARG,
          "c0=4 (<8) must fail");
    CHECK(bubbleComputeArch4ParamCounts(22, 32, 64, 128, 320, 3, 24, 3, 5, 64, 4, 1, nullptr, nullptr, nullptr, nullptr) == BUBBLE_STATUS_INVALID_ARG,
          "c0=22 (mod 4 != 0) must fail");
    CHECK(bubbleComputeArch4ParamCounts(28, 48, 112, 256, 624, 4, 32, 3, 5, 128, 8, 1, nullptr, nullptr, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "v4-App-Pro (cb=624 <= 768) must succeed");
    CHECK(bubbleComputeArch4ParamCounts(20, 32, 64, 128, 772, 3, 24, 3, 5, 64, 4, 1, nullptr, nullptr, nullptr, nullptr) == BUBBLE_STATUS_INVALID_ARG,
          "cb=772 (>768) must fail");
    CHECK(bubbleComputeArch4ParamCounts(20, 32, 64, 128, 320, 0, 24, 3, 5, 64, 4, 1, nullptr, nullptr, nullptr, nullptr) == BUBBLE_STATUS_INVALID_ARG,
          "nBot=0 must fail");
    CHECK(bubbleComputeArch4ParamCounts(20, 32, 64, 128, 320, 3, 132, 3, 5, 64, 4, 1, nullptr, nullptr, nullptr, nullptr) == BUBBLE_STATUS_INVALID_ARG,
          "cr=132 (>128) must fail");
    CHECK(bubbleComputeArch4ParamCounts(20, 32, 64, 128, 320, 3, 24, 4, 5, 64, 4, 1, nullptr, nullptr, nullptr, nullptr) == BUBBLE_STATUS_INVALID_ARG,
          "outCh=4 must fail");

    uint8_t* rawArch3 = nullptr;
    size_t szArch3 = 0u;
    CHECK(buildSyntheticArch3Mabm(320, 24, 32, 64, 112, 160, 3, 32, 2, &rawArch3, &szArch3), "build arch=3 failed");
    writeLe32Host(rawArch3 + 12, 384u);
    CHECK(expectReject(rawArch3, szArch3, "arch=3 inputSize=384"), "arch=3 inputSize=384 must be rejected");
    free(rawArch3);
    return true;
}

// 50. (v4.5.0 Wave v4-2A) arch=4 W8A32 + TinyMHSA forward (1T vs 4T 0-LSB determinism, 5-ch input, & dAttn=0)
static bool testV450Arch4W8A32AndTinyMhsaForwardZeroLsbDeterminism() {
    // Part A: Full default S=384 W8A32 3-head + TinyMHSA (dAttn=64, numHeads=4)
    uint8_t* raw = nullptr;
    size_t rawSize = 0u;
    CHECK(buildSyntheticArch4Mabm(384, 20, 32, 64, 128, 320, 3, 24, 3, 5, 64, 4, 1, &raw, &rawSize),
          "build default arch=4 failed");

    BubbleMicroUNetModelC model;
    bubbleMicroUNetModelInit(&model);
    CHECK(bubbleMicroUNetModelLoad(&model, raw, rawSize) == BUBBLE_STATUS_OK, "load default arch=4 failed");
    free(raw);

    BubbleMicroUNetArenaC arena;
    bubbleMicroUNetArenaInit(&arena);
    CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK, "arena ensure arch=4 failed");
    CHECK(arena.mhsaQkv != nullptr && arena.mhsaOut != nullptr && arena.mhsaScores != nullptr,
          "MHSA arena buffers must be allocated when dAttn > 0");

    TestImage img;
    CHECK(img.init(384, 384, 230), "384x384 test img init failed");
    img.ellipse(192, 192, 96, 84, 12, 0);
    img.ellipse(192, 192, 90, 78, 252, 0);
    img.drawText(192, 192, 3, 4, 10, 22);

    const size_t nPix = 384u * 384u;
    float* in4 = static_cast<float*>(malloc(4u * nPix * sizeof(float)));
    float* in5 = static_cast<float*>(malloc(5u * nPix * sizeof(float)));
    float* s1 = static_cast<float*>(malloc(nPix * sizeof(float)));
    float* r1 = static_cast<float*>(malloc(nPix * sizeof(float)));
    float* n1 = static_cast<float*>(malloc(nPix * sizeof(float)));
    float* s4 = static_cast<float*>(malloc(nPix * sizeof(float)));
    float* r4 = static_cast<float*>(malloc(nPix * sizeof(float)));
    float* n4 = static_cast<float*>(malloc(nPix * sizeof(float)));
    CHECK(in4 && in5 && s1 && r1 && n1 && s4 && r4 && n4, "arch=4 forward alloc failed");

    CHECK(bubbleBuildMicroUNetInputRgba(img.rgba, img.stride, 384, 192.0f, 192.0f, 0u, in4) == BUBBLE_STATUS_OK,
          "build 4-ch input failed");
    CHECK(bubbleBuildMicroUNetInputRgbaV4(img.rgba, img.stride, 384, 5, 192.0f, 192.0f, 0u, in5) == BUBBLE_STATUS_OK,
          "build 5-ch input failed");
    // Channels 0..3 of 5-ch input must be 0-LSB identical to 4-ch input!
    CHECK(memcmp(in4, in5, 4u * nPix * sizeof(float)) == 0,
          "bubbleBuildMicroUNetInputRgbaV4 ch0..3 must be 0-LSB identical to 4-ch builder");
    for (size_t i = 0u; i < nPix; ++i) {
        const float v = in5[4u * nPix + i];
        CHECK(isfinite(v) && v > 0.0f && v <= 1.0f, "invalid ch4[%zu]=%f", i, v);
    }

    bubbleMicroUNetSetThreadCount(1);
    const double t1Start = nowMs();
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s1, r1, n1, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "arch=4 1T forward failed");
    const double t1Ms = nowMs() - t1Start;

    bubbleMicroUNetSetThreadCount(4);
    const double t4Start = nowMs();
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s4, r4, n4, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "arch=4 4T forward failed");
    const double t4Ms = nowMs() - t4Start;

    int32_t diffS = 0, diffR = 0, diffN = 0;
    for (size_t i = 0u; i < nPix; ++i) {
        CHECK(isfinite(s1[i]) && s1[i] >= 0.0f && s1[i] <= 1.0f, "invalid s1[%zu]=%f", i, s1[i]);
        CHECK(isfinite(r1[i]) && r1[i] >= 0.0f && r1[i] <= 1.0f, "invalid r1[%zu]=%f", i, r1[i]);
        CHECK(isfinite(n1[i]) && n1[i] >= 0.0f && n1[i] <= 1.0f, "invalid n1[%zu]=%f", i, n1[i]);
        if (memcmp(&s1[i], &s4[i], sizeof(float)) != 0) ++diffS;
        if (memcmp(&r1[i], &r4[i], sizeof(float)) != 0) ++diffR;
        if (memcmp(&n1[i], &n4[i], sizeof(float)) != 0) ++diffN;
    }
    CHECK(diffS == 0 && diffR == 0 && diffN == 0,
          "arch=4 4T vs 1T must be 0-LSB identical (diffS=%d diffR=%d diffN=%d)", diffS, diffR, diffN);
    printf("    [bench] arch=4 default (384, W8A32, TinyMHSA 4H, 588078 B): 1T=%.2f ms, 4T=%.2f ms, bit-diff=0 LSB\n",
           t1Ms, t4Ms);

    // Verify TinyMHSA actively contributes (perturb Q and V biases in mhsa_qkv -> tests Q@K^T, softmax, V@attn, projW, residual).
    // Offset of mhsa_qkv biases: sum of outCh before mhsa_qkv
    // enc0(20)+enc0_res(40)+down1(52)+enc1_res(64)+down2(96)+enc2_res(128)+down3(192)+enc3_res(256)+down4(448)
    // + 3*bot(1920) = 3216. Q=[3216..3279], K=[3280..3343], V=[3344..3407].
    for (size_t k = 0u; k < 64u; ++k) {
        model.biases[3216u + k] += ((k & 1u) != 0u) ? 4.0f : -4.0f;  // Q bias
        model.biases[3344u + k] += 12.0f;                              // V bias
    }
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s4, r4, n4, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "arch=4 perturbed MHSA forward failed");
    int32_t changed = 0;
    float maxDelta = 0.0f;
    for (size_t i = 0u; i < nPix; ++i) {
        CHECK(isfinite(s4[i]), "perturbed s4[%zu] non-finite", i);
        const float d = fabsf(s4[i] - s1[i]);
        if (d > maxDelta) maxDelta = d;
        if (d > 1e-4f) ++changed;
    }
    CHECK(changed > 10000 && maxDelta > 1e-4f,
          "TinyMHSA perturbation must measurably affect output (changed=%d maxDelta=%.6f)",
          changed, maxDelta);

    free(in4);
    free(in5);
    free(s1);
    free(r1);
    free(n1);
    free(s4);
    free(r4);
    free(n4);
    bubbleMicroUNetArenaFree(&arena);
    bubbleMicroUNetModelFree(&model);

    // Part B: arch=4 FP16 without MHSA (dAttn=0, outCh=2) zeroes outProbNeckWall cleanly
    uint8_t* rawNoAttn = nullptr;
    size_t szNoAttn = 0u;
    CHECK(buildSyntheticArch4Mabm(256, 16, 24, 48, 64, 96, 2, 16, 2, 5, 0, 0, 0, &rawNoAttn, &szNoAttn),
          "build dAttn=0 arch=4 failed");
    bubbleMicroUNetModelInit(&model);
    CHECK(bubbleMicroUNetModelLoad(&model, rawNoAttn, szNoAttn) == BUBBLE_STATUS_OK, "load dAttn=0 arch=4 failed");
    free(rawNoAttn);

    bubbleMicroUNetArenaInit(&arena);
    CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK, "arena dAttn=0 failed");
    CHECK(arena.mhsaQkv == nullptr && arena.mhsaOut == nullptr && arena.mhsaScores == nullptr,
          "dAttn=0 must not allocate MHSA arena buffers");

    const size_t n256 = 256u * 256u;
    float* in256 = static_cast<float*>(calloc(5u * n256, sizeof(float)));
    float* outS = static_cast<float*>(calloc(n256, sizeof(float)));
    float* outR = static_cast<float*>(calloc(n256, sizeof(float)));
    float* outN = static_cast<float*>(malloc(n256 * sizeof(float)));
    CHECK(in256 && outS && outR && outN, "dAttn=0 alloc failed");
    for (size_t i = 0u; i < n256; ++i) outN[i] = 0.88f;
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in256, outS, outR, outN, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "dAttn=0 forward failed");
    for (size_t i = 0u; i < n256; ++i) {
        CHECK(isfinite(outS[i]) && isfinite(outR[i]) && outN[i] == 0.0f,
              "outCh=2 arch=4 must zero outProbNeckWall at %zu", i);
    }
    free(in256);
    free(outS);
    free(outR);
    free(outN);
    bubbleMicroUNetArenaFree(&arena);
    bubbleMicroUNetModelFree(&model);

    // Part C: arch=4 numHeads=1 and numHeads=8 determinism check (S=256)
    const uint16_t headCounts[2] = {1u, 8u};
    for (int hi = 0; hi < 2; ++hi) {
        uint8_t* hBuf = nullptr;
        size_t hSz = 0u;
        CHECK(buildSyntheticArch4Mabm(256, 16, 24, 32, 48, 64, 1, 16, 3, 5, 32, headCounts[hi], 1, &hBuf, &hSz),
              "build numHeads=%u failed", headCounts[hi]);
        bubbleMicroUNetModelInit(&model);
        CHECK(bubbleMicroUNetModelLoad(&model, hBuf, hSz) == BUBBLE_STATUS_OK, "load numHeads=%u failed", headCounts[hi]);
        free(hBuf);
        bubbleMicroUNetArenaInit(&arena);
        float* hiIn = static_cast<float*>(malloc(5u * n256 * sizeof(float)));
        float* hS1 = static_cast<float*>(malloc(n256 * sizeof(float)));
        float* hS4 = static_cast<float*>(malloc(n256 * sizeof(float)));
        CHECK(hiIn && hS1 && hS4, "heads alloc failed");
        for (size_t i = 0u; i < 5u * n256; ++i) hiIn[i] = static_cast<float>((i * 19u + 3u) % 251u) / 250.0f;
        bubbleMicroUNetSetThreadCount(1);
        CHECK(bubbleMicroUNetForwardV4(&model, &arena, hiIn, hS1, nullptr, nullptr, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "numHeads=%u 1T failed", headCounts[hi]);
        bubbleMicroUNetSetThreadCount(4);
        CHECK(bubbleMicroUNetForwardV4(&model, &arena, hiIn, hS4, nullptr, nullptr, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "numHeads=%u 4T failed", headCounts[hi]);
        CHECK(memcmp(hS1, hS4, n256 * sizeof(float)) == 0,
              "numHeads=%u 1T vs 4T must be 0-LSB identical", headCounts[hi]);
        free(hiIn);
        free(hS1);
        free(hS4);
        bubbleMicroUNetArenaFree(&arena);
        bubbleMicroUNetModelFree(&model);
    }

    bubbleMicroUNetSetThreadCount(0);
    return true;
}

// 62. (v4.5.2 4-P1-3) Non-finite input (NaN / ±Inf) & MHSA Softmax overflow propagate explicit qNaN
//     while keeping normal finite weights strictly 0-LSB deterministic.
static bool testV452NonFiniteInputAndMhsaOverflowPropagatesQnan() {
    uint8_t* raw = nullptr;
    size_t rawSize = 0u;
    CHECK(buildSyntheticArch4Mabm(256, 8, 12, 16, 24, 32, 1, 12, 3, 5, 16, 4, 0, &raw, &rawSize),
          "build tiny arch=4 failed");

    BubbleMicroUNetModelC model;
    bubbleMicroUNetModelInit(&model);
    CHECK(bubbleMicroUNetModelLoad(&model, raw, rawSize) == BUBBLE_STATUS_OK, "load tiny arch=4 failed");
    free(raw);

    BubbleMicroUNetArenaC arena;
    bubbleMicroUNetArenaInit(&arena);
    CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK, "arena ensure failed");

    TestImage img;
    CHECK(img.init(256, 256, 235), "256x256 test img init failed");
    img.ellipse(128, 128, 64, 52, 12, 0);
    img.ellipse(128, 128, 59, 47, 252, 0);
    img.drawText(128, 128, 3, 2, 10, 14);

    const size_t nPix = 256u * 256u;
    float* in5 = static_cast<float*>(malloc(5u * nPix * sizeof(float)));
    float* inBad = static_cast<float*>(malloc(5u * nPix * sizeof(float)));
    float* s1 = static_cast<float*>(malloc(nPix * sizeof(float)));
    float* r1 = static_cast<float*>(malloc(nPix * sizeof(float)));
    float* n1 = static_cast<float*>(malloc(nPix * sizeof(float)));
    float* s4 = static_cast<float*>(malloc(nPix * sizeof(float)));
    float* r4 = static_cast<float*>(malloc(nPix * sizeof(float)));
    float* n4 = static_cast<float*>(malloc(nPix * sizeof(float)));
    CHECK(in5 && inBad && s1 && r1 && n1 && s4 && r4 && n4, "alloc failed");

    CHECK(bubbleBuildMicroUNetInputRgbaV4(img.rgba, img.stride, 256, 5, 128.0f, 128.0f, 0u, in5) == BUBBLE_STATUS_OK,
          "build 5-ch input failed");

    // 1. Normal finite weights: 1T vs 4T strictly 0-LSB identical and all outputs finite in [0, 1].
    bubbleMicroUNetSetThreadCount(1);
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s1, r1, n1, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "normal 1T forward failed");
    bubbleMicroUNetSetThreadCount(4);
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s4, r4, n4, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "normal 4T forward failed");
    CHECK(memcmp(s1, s4, nPix * sizeof(float)) == 0 &&
          memcmp(r1, r4, nPix * sizeof(float)) == 0 &&
          memcmp(n1, n4, nPix * sizeof(float)) == 0,
          "normal arch=4 1T vs 4T must be 0-LSB identical");
    for (size_t i = 0u; i < nPix; ++i) {
        CHECK(isfinite(s1[i]) && s1[i] >= 0.0f && s1[i] <= 1.0f, "normal s1[%zu]=%f invalid", i, s1[i]);
        CHECK(isfinite(r1[i]) && r1[i] >= 0.0f && r1[i] <= 1.0f, "normal r1[%zu]=%f invalid", i, r1[i]);
        CHECK(isfinite(n1[i]) && n1[i] >= 0.0f && n1[i] <= 1.0f, "normal n1[%zu]=%f invalid", i, n1[i]);
    }

    // 2. Non-finite inputs (qNaN, +Inf, -Inf) must propagate NaN through siluScalar/sigmoidScalar
    //    (Architect refinement #5: never silently washed to finite 0.0f / 1.0f / 80.0f).
    const float badInputs[3] = {
        __builtin_nanf(""),
        __builtin_inff(),
        -__builtin_inff(),
    };
    for (int bi = 0; bi < 3; ++bi) {
        memcpy(inBad, in5, 5u * nPix * sizeof(float));
        inBad[0] = badInputs[bi];
        CHECK(bubbleMicroUNetForwardV4(&model, &arena, inBad, s4, r4, n4, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "badInput[%d] forward must still return OK", bi);
        bool sawNan = false;
        for (size_t i = 0u; i < nPix; ++i) {
            if (isnan(s4[i])) {
                sawNan = true;
                break;
            }
        }
        CHECK(sawNan, "badInput[%d] must propagate explicit NaN to output sticker map", bi);
    }

    // 3. MHSA Softmax overflow (Q*K -> +Inf) must set nonFiniteDetected, return BUBBLE_STATUS_OK,
    //    and poison outProbSticker[0], ownRim[0], neckWall[0] with explicit qNaN.
    //    Bias offset of mhsa_qkv for (8, 12, 16, 24, 32, nBot=1):
    //      enc0(8)+res0(16)+down1(20)+res1(24)+down2(28)+res2(32)+down3(40)+res3(48)+down4(56)+bot0(64) = 336.
    const size_t qBiasOff = 336u;
    const size_t kBiasOff = 336u + 16u;
    for (size_t k = 0u; k < 16u; ++k) {
        model.biases[qBiasOff + k] = 1.0e20f;
        model.biases[kBiasOff + k] = 1.0e20f;
    }
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s4, r4, n4, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "MHSA overflow forward must return BUBBLE_STATUS_OK");
    CHECK(isnan(s4[0]) && isnan(r4[0]) && isnan(n4[0]),
          "MHSA overflow must write qNaN to sticker[0]/ownRim[0]/neckWall[0]");

    free(in5);
    free(inBad);
    free(s1);
    free(r1);
    free(n1);
    free(s4);
    free(r4);
    free(n4);
    bubbleMicroUNetArenaFree(&arena);
    bubbleMicroUNetModelFree(&model);
    return true;
}

// 63. (v4.5.2 4-P2-3) dotPlane 8-way + 4-way + tail reduction exact 0-LSB parity across
//     aligned and non-aligned vector lengths and pointer offsets.
static bool testV452DotPlaneNonAlignedZeroLsbParity() {
    constexpr size_t kMaxLen = 140u;
    float a[kMaxLen + 4u];
    float b[kMaxLen + 4u];
    uint32_t rng = 0x13579BDFu;
    for (size_t i = 0u; i < kMaxLen + 4u; ++i) {
        rng = rng * 1664525u + 1013904223u;
        a[i] = (static_cast<float>((rng >> 8) & 0xFFFFu) / 32768.0f) - 1.0f;
        rng = rng * 1664525u + 1013904223u;
        b[i] = (static_cast<float>((rng >> 8) & 0xFFFFu) / 32768.0f) - 1.0f;
    }

    auto refDot8Way = [](const float* pa, const float* pb, size_t n) -> float {
        float acc0[4] = {0.0f, 0.0f, 0.0f, 0.0f};
        float acc1[4] = {0.0f, 0.0f, 0.0f, 0.0f};
        size_t i = 0u;
        for (; i + 8u <= n; i += 8u) {
            for (size_t lane = 0u; lane < 4u; ++lane) {
                const float p0 = pa[i + lane] * pb[i + lane];
                const float p1 = pa[i + 4u + lane] * pb[i + 4u + lane];
                acc0[lane] = acc0[lane] + p0;
                acc1[lane] = acc1[lane] + p1;
            }
        }
        for (; i + 4u <= n; i += 4u) {
            for (size_t lane = 0u; lane < 4u; ++lane) {
                const float p0 = pa[i + lane] * pb[i + lane];
                acc0[lane] = acc0[lane] + p0;
            }
        }
        const float t0 = acc0[0] + acc1[0];
        const float t1 = acc0[1] + acc1[1];
        const float t2 = acc0[2] + acc1[2];
        const float t3 = acc0[3] + acc1[3];
        float sum = (t0 + t1) + (t2 + t3);
        for (; i < n; ++i) {
            const float p = pa[i] * pb[i];
            sum = sum + p;
        }
        return sum;
    };

    const size_t lengths[] = {0u, 1u, 2u, 3u, 4u, 5u, 6u, 7u, 8u, 9u, 11u, 12u, 13u, 15u, 16u, 17u, 23u, 31u, 37u, 64u, 129u, 133u};
    for (size_t li = 0u; li < sizeof(lengths) / sizeof(lengths[0]); ++li) {
        const size_t n = lengths[li];
        for (size_t offA = 0u; offA < 4u; ++offA) {
            for (size_t offB = 0u; offB < 4u; ++offB) {
                const float got = bubbleMicroUNetDotPlaneForTest(a + offA, b + offB, n);
                const float ref = refDot8Way(a + offA, b + offB, n);
                uint32_t gotBits = 0u, refBits = 0u;
                memcpy(&gotBits, &got, sizeof(gotBits));
                memcpy(&refBits, &ref, sizeof(refBits));
                CHECK(gotBits == refBits,
                      "dotPlane 0-LSB mismatch at n=%zu offA=%zu offB=%zu: got=0x%08X (%.8g) ref=0x%08X (%.8g)",
                      n, offA, offB, gotBits, got, refBits, ref);
            }
        }
    }
    return true;
}

// 67. 1x1 pointwise L1-Strip + 4ocx8px register microkernel 0-ULP bitwise parity vs naive scalar reference
//     across odd/even inC, oc%4 & planeN%8 & planeN%48 tails, large-weight loop order, segmented inputs,
//     packed/unpacked weights, 1T/4T, and all 5 activation modes (0..4).
static bool testWaveA1Pw1x1L1StripReg4x8ZeroUlpParity() {
    struct PwCase {
        int32_t c0;
        int32_t c1;
        int32_t c2;
        int32_t outC;
        size_t planeN;
        int32_t mode;
    };
    const PwCase cases[] = {
        {1, 0, 0, 3, 17u, 0},
        {5, 0, 0, 3, 64u, 2},
        {13, 0, 0, 4, 48u, 3},
        {13, 0, 0, 7, 100u, 1},
        {32, 0, 0, 20, 144u, 4},
        {57, 0, 0, 24, 576u, 0},
        {24, 20, 5, 24, 144u, 0},
        {16, 11, 5, 32, 97u, 1},
        {32, 0, 0, 64, 64u, 3},
        {256, 0, 0, 261, 55u, 4},  // Exercises largeWeights (oc*inC > 65536) + oc%4 & planeN%8 tails
    };

    uint32_t rng = 0x51A7F00Du;
    auto nextRandF = [&]() -> float {
        rng = rng * 1664525u + 1013904223u;
        return (static_cast<float>((rng >> 8) & 0xFFFFFFu) / 16777215.0f - 0.5f) * 0.75f;
    };

    for (size_t ci = 0u; ci < sizeof(cases) / sizeof(cases[0]); ++ci) {
        const PwCase& tc = cases[ci];
        const int32_t inC = tc.c0 + tc.c1 + tc.c2;
        const size_t planeN = tc.planeN;
        const bool needRes = (tc.mode == 1 || tc.mode == 4);

        float* seg0 = static_cast<float*>(malloc(static_cast<size_t>(tc.c0) * planeN * sizeof(float)));
        float* seg1 = (tc.c1 > 0) ? static_cast<float*>(malloc(static_cast<size_t>(tc.c1) * planeN * sizeof(float))) : nullptr;
        float* seg2 = (tc.c2 > 0) ? static_cast<float*>(malloc(static_cast<size_t>(tc.c2) * planeN * sizeof(float))) : nullptr;
        float* resX = needRes ? static_cast<float*>(malloc(static_cast<size_t>(tc.outC) * planeN * sizeof(float))) : nullptr;
        float* pwW = static_cast<float*>(malloc(static_cast<size_t>(tc.outC) * static_cast<size_t>(inC) * sizeof(float)));
        float* pwB = static_cast<float*>(malloc(static_cast<size_t>(tc.outC) * sizeof(float)));
        float* refOut = static_cast<float*>(malloc(static_cast<size_t>(tc.outC) * planeN * sizeof(float)));
        float* gotOut = static_cast<float*>(malloc(static_cast<size_t>(tc.outC) * planeN * sizeof(float)));
        CHECK(seg0 && (tc.c1 == 0 || seg1) && (tc.c2 == 0 || seg2) &&
                  (!needRes || resX) && pwW && pwB && refOut && gotOut,
              "pw case %zu alloc failed", ci);

        for (size_t i = 0u; i < static_cast<size_t>(tc.c0) * planeN; ++i) seg0[i] = nextRandF();
        for (size_t i = 0u; i < static_cast<size_t>(tc.c1) * planeN; ++i) seg1[i] = nextRandF();
        for (size_t i = 0u; i < static_cast<size_t>(tc.c2) * planeN; ++i) seg2[i] = nextRandF();
        if (needRes) {
            for (size_t i = 0u; i < static_cast<size_t>(tc.outC) * planeN; ++i) resX[i] = nextRandF();
        }
        for (size_t i = 0u; i < static_cast<size_t>(tc.outC) * static_cast<size_t>(inC); ++i) pwW[i] = nextRandF();
        for (int32_t oc = 0; oc < tc.outC; ++oc) pwB[oc] = nextRandF();

        // Exact naive scalar reference in strict ic = 0..inC-1 non-FMA order.
        for (int32_t oc = 0; oc < tc.outC; ++oc) {
            const float* wRow = pwW + static_cast<size_t>(oc) * static_cast<size_t>(inC);
            float* rDst = refOut + static_cast<size_t>(oc) * planeN;
            const float* rRes = needRes ? (resX + static_cast<size_t>(oc) * planeN) : nullptr;
            const float bias = pwB[oc];
            for (size_t p = 0u; p < planeN; ++p) {
                float acc = bias;
                for (int32_t ic = 0; ic < inC; ++ic) {
                    float sVal = 0.0f;
                    if (ic < tc.c0) {
                        sVal = seg0[static_cast<size_t>(ic) * planeN + p];
                    } else if (ic < tc.c0 + tc.c1) {
                        sVal = seg1[static_cast<size_t>(ic - tc.c0) * planeN + p];
                    } else {
                        sVal = seg2[static_cast<size_t>(ic - tc.c0 - tc.c1) * planeN + p];
                    }
                    const float prod = sVal * wRow[ic];
                    acc = acc + prod;
                }
                if (tc.mode == 1) {
                    rDst[p] = refSiluHost(rRes[p] + acc);
                } else if (tc.mode == 2) {
                    rDst[p] = refSigmoidHost(acc);
                } else if (tc.mode == 3) {
                    rDst[p] = acc;
                } else if (tc.mode == 4) {
                    rDst[p] = rRes[p] + acc;
                } else {
                    rDst[p] = refSiluHost(acc);
                }
            }
        }

        const int32_t threadCounts[2] = {1, 4};
        for (int32_t ti = 0; ti < 2; ++ti) {
            bubbleMicroUNetSetThreadCount(threadCounts[ti]);
            for (uint8_t packed = 0u; packed <= 1u; ++packed) {
                memset(gotOut, 0xCC, static_cast<size_t>(tc.outC) * planeN * sizeof(float));
                const BubbleStatusC st = bubbleMicroUNetRunPw1x1ForTest(
                    seg0, tc.c0, seg1, tc.c1, seg2, tc.c2, resX,
                    tc.outC, planeN, pwW, pwB, tc.mode, packed, gotOut);
                CHECK(st == BUBBLE_STATUS_OK,
                      "pw case %zu (T=%d packed=%u) failed: st=%d",
                      ci, threadCounts[ti], static_cast<unsigned>(packed), static_cast<int>(st));
                uint32_t maxUlp = 0u;
                size_t firstBad = 0u;
                const size_t total = static_cast<size_t>(tc.outC) * planeN;
                for (size_t i = 0u; i < total; ++i) {
                    const uint32_t u = floatUlpDiffHost(gotOut[i], refOut[i]);
                    if (u > maxUlp) {
                        maxUlp = u;
                        firstBad = i;
                    }
                }
                CHECK(maxUlp == 0u,
                      "pw case %zu (inC=%d outC=%d hw=%zu mode=%d T=%d packed=%u) ULP mismatch=%u at %zu (got=%.9g ref=%.9g)",
                      ci, inC, tc.outC, planeN, tc.mode, threadCounts[ti],
                      static_cast<unsigned>(packed), maxUlp, firstBad, gotOut[firstBad], refOut[firstBad]);
            }
        }

        free(seg0);
        free(seg1);
        free(seg2);
        free(resX);
        free(pwW);
        free(pwB);
        free(refOut);
        free(gotOut);
    }

    bubbleMicroUNetSetThreadCount(1);
    return true;
}

// 70. (v5-1) arch=5 param counts, W8A8 header validation, strict -128 rejection, & >=70% RAM reduction
static bool testV5Arch5ParamCountsW8A8HeaderAndMinus128Reject() {
    // 1. Validate param counts & alias parity for v5-Unified (22,40,92,208,480, nBot=4, cr=24, dAttn=96/4h).
    uint32_t w5 = 0u, b5 = 0u, s5 = 0u;
    size_t bytes5 = 0u;
    CHECK(bubbleComputeArch5ParamCounts(22, 40, 92, 208, 480, 4, 24, 3, 5, 96, 4, 2,
                                        &w5, &b5, &s5, &bytes5) == BUBBLE_STATUS_OK,
          "v5-Unified (22,40,92,208,480) param counts failed");
    uint32_t wAlias = 0u, bAlias = 0u, sAlias = 0u;
    size_t bytesAlias = 0u;
    CHECK(bubbleMicroUNetComputeArch5ParamCounts(22, 40, 92, 208, 480, 4, 24, 3, 5, 96, 4, 2,
                                                 &wAlias, &bAlias, &sAlias, &bytesAlias) == BUBBLE_STATUS_OK &&
              wAlias == w5 && bAlias == b5 && sAlias == s5 && bytesAlias == bytes5,
          "bubbleMicroUNetComputeArch5ParamCounts alias mismatch");

    // Verify exact delta over arch=4 for a mod-4 config: +30*(c1+c2) weights, +2*(c1+c2) biases/scales.
    uint32_t w4 = 0u, b4 = 0u, s4 = 0u, w5m4 = 0u, b5m4 = 0u, s5m4 = 0u;
    size_t bytes4 = 0u, bytes5m4 = 0u;
    CHECK(bubbleComputeArch4ParamCounts(24, 40, 92, 208, 480, 4, 24, 3, 5, 96, 4, 1,
                                        &w4, &b4, &s4, &bytes4) == BUBBLE_STATUS_OK,
          "arch4 baseline param counts failed");
    CHECK(bubbleComputeArch5ParamCounts(24, 40, 92, 208, 480, 4, 24, 3, 5, 96, 4, 2,
                                        &w5m4, &b5m4, &s5m4, &bytes5m4) == BUBBLE_STATUS_OK,
          "arch5 wide param counts failed");
    const uint32_t stripW = 30u * (40u + 92u);
    const uint32_t stripB = 2u * (40u + 92u);
    CHECK(w5m4 == w4 + stripW && b5m4 == b4 + stripB && s5m4 == s4 + stripB,
          "arch5 delta vs arch4 mismatch: dW=%u (exp %u), dB=%u (exp %u)",
          w5m4 - w4, stripW, b5m4 - b4, stripB);

    // Reject invalid quantMode (0 or 3), odd channels, >768 channels, invalid dAttn/heads.
    CHECK(bubbleComputeArch5ParamCounts(24, 40, 92, 208, 480, 4, 24, 3, 5, 96, 4, 0,
                                        &w5, &b5, &s5, &bytes5) == BUBBLE_STATUS_INVALID_ARG,
          "arch=5 must reject quantMode=0");
    CHECK(bubbleComputeArch5ParamCounts(24, 40, 92, 208, 480, 4, 24, 3, 5, 96, 4, 3,
                                        &w5, &b5, &s5, &bytes5) == BUBBLE_STATUS_INVALID_ARG,
          "arch=5 must reject quantMode=3");
    CHECK(bubbleComputeArch5ParamCounts(21, 40, 92, 208, 480, 4, 24, 3, 5, 96, 4, 2,
                                        &w5, &b5, &s5, &bytes5) == BUBBLE_STATUS_INVALID_ARG,
          "arch=5 must reject odd c0=21");
    CHECK(bubbleComputeArch5ParamCounts(24, 40, 92, 208, 770, 4, 24, 3, 5, 96, 4, 2,
                                        &w5, &b5, &s5, &bytes5) == BUBBLE_STATUS_INVALID_ARG,
          "arch=5 must reject cb=770 (>768)");

    // 2. Load v5-Unified (22,40,92,208,480) in quantMode=2 (W8A8) vs quantMode=1 (W8A32 double-unpacked)
    //    and verify resident weight memory drops by >= 70%!
    uint8_t* rawQ2 = nullptr;
    size_t szQ2 = 0u;
    CHECK(buildSyntheticArch5Mabm(384, 22, 40, 92, 208, 480, 4, 24, 3, 5, 96, 4, 2, &rawQ2, &szQ2),
          "buildSyntheticArch5Mabm quantMode=2 failed");

    BubbleMicroUNetModelC modQ2;
    bubbleMicroUNetModelInit(&modQ2);
    CHECK(bubbleMicroUNetModelLoad(&modQ2, rawQ2, szQ2) == BUBBLE_STATUS_OK &&
              modQ2.loaded == 1u && modQ2.archId == BUBBLE_MABM_ARCH_V5_ID && modQ2.quantMode == 2u &&
              modQ2.weightsPacked4 == nullptr && modQ2.pwWeightsQ8 != nullptr && modQ2.pwScales != nullptr,
          "arch=5 quantMode=2 load or zero-bloat invariants failed");

    uint8_t* rawQ1 = nullptr;
    size_t szQ1 = 0u;
    CHECK(buildSyntheticArch5Mabm(384, 22, 40, 92, 208, 480, 4, 24, 3, 5, 96, 4, 1, &rawQ1, &szQ1),
          "buildSyntheticArch5Mabm quantMode=1 failed");
    BubbleMicroUNetModelC modQ1;
    bubbleMicroUNetModelInit(&modQ1);
    CHECK(bubbleMicroUNetModelLoad(&modQ1, rawQ1, szQ1) == BUBBLE_STATUS_OK &&
              modQ1.loaded == 1u && modQ1.weightsPacked4 != nullptr && modQ1.pwWeightsQ8 == nullptr,
          "arch=5 quantMode=1 load failed");

    const size_t ramQ1 = bubbleMicroUNetModelResidentWeightBytes(&modQ1);
    const size_t ramQ2 = bubbleMicroUNetModelResidentWeightBytes(&modQ2);
    const double savingsPct = (1.0 - static_cast<double>(ramQ2) / static_cast<double>(ramQ1)) * 100.0;
    printf("  [V5-RAM] (22,40,92,208,480): W8A32(double-FP32)=%zu B -> W8A8=%zu B (savings=%.1f%%)\n",
           ramQ1, ramQ2, savingsPct);
    CHECK(savingsPct >= 70.0,
          "arch=5 W8A8 resident weight RAM savings must be >= 70%%, got %.2f%% (Q1=%zu Q2=%zu)",
          savingsPct, ramQ1, ramQ2);

    // 3. Strictly reject INT8_MIN (-128 / 0x80) in BOTH FP32 non-PW layers and W8A8 PW layers!
    const size_t wDataStart = 64u + static_cast<size_t>(modQ2.scaleCount) * 2u;
    const size_t probeOffsets[4] = {
        0u,                                 // enc0_conv (FP32 non-PW layer)
        22u * 45u + 22u * 9u + 7u,          // enc0_res.pw (W8A8 PW layer)
        static_cast<size_t>(modQ2.weightCount) / 2u,  // bottleneck W8A8 PW layer
        static_cast<size_t>(modQ2.weightCount) - 1u,  // head (FP32 last layer)
    };
    for (size_t pi = 0u; pi < 4u; ++pi) {
        uint8_t* bad = static_cast<uint8_t*>(malloc(szQ2));
        CHECK(bad != nullptr, "bad alloc failed");
        memcpy(bad, rawQ2, szQ2);
        bad[wDataStart + probeOffsets[pi]] = 0x80u;  // -128
        writeLe32Host(bad + 24, bubbleComputeCrc32(bad + 64u, szQ2 - 64u));
        BubbleMicroUNetModelC badMod;
        bubbleMicroUNetModelInit(&badMod);
        CHECK(bubbleMicroUNetModelLoad(&badMod, bad, szQ2) == BUBBLE_STATUS_INVALID_ARG && badMod.loaded == 0u,
              "arch=5 quantMode=2 must strictly reject -128 byte at weight offset %zu", probeOffsets[pi]);
        bubbleMicroUNetModelFree(&badMod);
        free(bad);
    }

    // 4. Reject non-zero reserved byte [56..63].
    {
        uint8_t* badRes = static_cast<uint8_t*>(malloc(szQ2));
        CHECK(badRes != nullptr, "badRes alloc failed");
        memcpy(badRes, rawQ2, szQ2);
        badRes[60] = 1u;
        BubbleMicroUNetModelC badMod;
        bubbleMicroUNetModelInit(&badMod);
        CHECK(bubbleMicroUNetModelLoad(&badMod, badRes, szQ2) == BUBBLE_STATUS_INVALID_ARG,
              "arch=5 must reject non-zero reserved header byte");
        bubbleMicroUNetModelFree(&badMod);
        free(badRes);
    }

    bubbleMicroUNetModelFree(&modQ2);
    bubbleMicroUNetModelFree(&modQ1);
    free(rawQ2);
    free(rawQ1);
    return true;
}

// 71. (v5-1) W8A8 PW1x1 microkernel 0-ULP bitwise parity vs pure scalar int32 reference + qNaN pass-through
static bool testV5W8A8Pw1x1ZeroLsbAndQnanPassthrough() {
    struct Case {
        int32_t c0, c1, c2, outC;
        size_t planeN;
        int32_t mode;
    };
    const Case cases[] = {
        {8, 0, 0, 8, 17u, 0},
        {13, 0, 0, 7, 55u, 1},       // odd inC (<16), odd outC, non-4 & non-48 planeN
        {16, 0, 0, 16, 48u, 2},
        {22, 0, 0, 22, 100u, 3},
        {40, 22, 5, 24, 145u, 0},    // 3-segment refine_proj shape (inC=67, non-mult-16)
        {92, 0, 0, 41, 97u, 4},      // odd outC + residual linear
        {480, 0, 0, 64, 53u, 1},     // bottleneck width
    };

    uint32_t rng = 0x9E3779B9u;
    auto nextRandF = [&]() -> float {
        rng = rng * 1664525u + 1013904223u;
        return (static_cast<float>((rng >> 8) & 0xFFFFFFu) / 16777215.0f - 0.5f) * 2.5f;
    };
    auto nextRandQ8 = [&]() -> int8_t {
        rng = rng * 1664525u + 1013904223u;
        return static_cast<int8_t>(static_cast<int32_t>((rng >> 24) % 255u) - 127);
    };

    for (size_t ci = 0u; ci < sizeof(cases) / sizeof(cases[0]); ++ci) {
        const Case& tc = cases[ci];
        const int32_t inC = tc.c0 + tc.c1 + tc.c2;
        const size_t planeN = tc.planeN;
        const bool needRes = (tc.mode == 1 || tc.mode == 4);

        float* seg0 = static_cast<float*>(malloc(static_cast<size_t>(tc.c0) * planeN * sizeof(float)));
        float* seg1 = (tc.c1 > 0) ? static_cast<float*>(malloc(static_cast<size_t>(tc.c1) * planeN * sizeof(float))) : nullptr;
        float* seg2 = (tc.c2 > 0) ? static_cast<float*>(malloc(static_cast<size_t>(tc.c2) * planeN * sizeof(float))) : nullptr;
        float* resX = needRes ? static_cast<float*>(malloc(static_cast<size_t>(tc.outC) * planeN * sizeof(float))) : nullptr;
        int8_t* pwQ8 = static_cast<int8_t*>(malloc(static_cast<size_t>(tc.outC) * static_cast<size_t>(inC)));
        float* pwSc = static_cast<float*>(malloc(static_cast<size_t>(tc.outC) * sizeof(float)));
        float* pwB = static_cast<float*>(malloc(static_cast<size_t>(tc.outC) * sizeof(float)));
        float* refOut = static_cast<float*>(malloc(static_cast<size_t>(tc.outC) * planeN * sizeof(float)));
        float* gotOut = static_cast<float*>(malloc(static_cast<size_t>(tc.outC) * planeN * sizeof(float)));
        CHECK(seg0 && (tc.c1 == 0 || seg1) && (tc.c2 == 0 || seg2) &&
                  (!needRes || resX) && pwQ8 && pwSc && pwB && refOut && gotOut,
              "w8a8 case %zu alloc failed", ci);

        for (size_t i = 0u; i < static_cast<size_t>(tc.c0) * planeN; ++i) seg0[i] = nextRandF();
        for (size_t i = 0u; i < static_cast<size_t>(tc.c1) * planeN; ++i) seg1[i] = nextRandF();
        for (size_t i = 0u; i < static_cast<size_t>(tc.c2) * planeN; ++i) seg2[i] = nextRandF();
        if (needRes) {
            for (size_t i = 0u; i < static_cast<size_t>(tc.outC) * planeN; ++i) resX[i] = nextRandF();
        }
        // Exercise exact zero pixel & subnormal pixel edge cases at p=0 and p=1.
        for (int32_t ic = 0; ic < tc.c0; ++ic) {
            seg0[static_cast<size_t>(ic) * planeN + 0u] = 0.0f;
            if (planeN > 1u) seg0[static_cast<size_t>(ic) * planeN + 1u] = 1.0e-42f;
        }
        for (int32_t ic = 0; ic < tc.c1; ++ic) {
            seg1[static_cast<size_t>(ic) * planeN + 0u] = 0.0f;
            if (planeN > 1u) seg1[static_cast<size_t>(ic) * planeN + 1u] = 0.0f;
        }
        for (int32_t ic = 0; ic < tc.c2; ++ic) {
            seg2[static_cast<size_t>(ic) * planeN + 0u] = 0.0f;
            if (planeN > 1u) seg2[static_cast<size_t>(ic) * planeN + 1u] = 0.0f;
        }
        for (size_t i = 0u; i < static_cast<size_t>(tc.outC) * static_cast<size_t>(inC); ++i) pwQ8[i] = nextRandQ8();
        for (int32_t oc = 0; oc < tc.outC; ++oc) {
            pwSc[oc] = 0.001f + fabsf(nextRandF()) * 0.01f;
            pwB[oc] = nextRandF() * 0.25f;
        }

        auto readIn = [&](int32_t ic, size_t p) -> float {
            if (ic < tc.c0) return seg0[static_cast<size_t>(ic) * planeN + p];
            if (ic < tc.c0 + tc.c1) return seg1[static_cast<size_t>(ic - tc.c0) * planeN + p];
            return seg2[static_cast<size_t>(ic - tc.c0 - tc.c1) * planeN + p];
        };

        // Pure scalar int32 reference.
        int8_t* qCol = static_cast<int8_t*>(malloc(static_cast<size_t>(inC)));
        CHECK(qCol != nullptr, "qCol alloc failed");
        for (size_t p = 0u; p < planeN; ++p) {
            float maxAbs = 0.0f;
            bool nf = false;
            for (int32_t ic = 0; ic < inC; ++ic) {
                const float v = readIn(ic, p);
                if (!isfinite(v)) {
                    nf = true;
                } else {
                    const float a = fabsf(v);
                    if (a > maxAbs) maxAbs = a;
                }
            }
            float xScale = 0.0f;
            float invScale = 0.0f;
            if (!nf && maxAbs > 0.0f) {
                const float invS = 127.0f / maxAbs;
                if (isfinite(invS)) {
                    xScale = maxAbs / 127.0f;
                    invScale = invS;
                }
            }
            for (int32_t ic = 0; ic < inC; ++ic) {
                if (nf || invScale == 0.0f) {
                    qCol[ic] = 0;
                } else {
                    const float sc = readIn(ic, p) * invScale;
                    int32_t q = static_cast<int32_t>(sc >= 0.0f ? (sc + 0.5f) : (sc - 0.5f));
                    if (q > 127) q = 127;
                    if (q < -127) q = -127;
                    qCol[ic] = static_cast<int8_t>(q);
                }
            }
            for (int32_t oc = 0; oc < tc.outC; ++oc) {
                const int8_t* wRow = pwQ8 + static_cast<size_t>(oc) * static_cast<size_t>(inC);
                int32_t dot = 0;
                for (int32_t ic = 0; ic < inC; ++ic) {
                    dot += static_cast<int32_t>(qCol[ic]) * static_cast<int32_t>(wRow[ic]);
                }
                const float val = nf ? NAN : (pwB[oc] + static_cast<float>(dot) * (xScale * pwSc[oc]));
                float outV = 0.0f;
                const float rx = needRes ? resX[static_cast<size_t>(oc) * planeN + p] : 0.0f;
                if (tc.mode == 1) outV = refSiluHost(rx + val);
                else if (tc.mode == 2) outV = refSigmoidHost(val);
                else if (tc.mode == 3) outV = val;
                else if (tc.mode == 4) outV = rx + val;
                else outV = refSiluHost(val);
                refOut[static_cast<size_t>(oc) * planeN + p] = outV;
            }
        }
        free(qCol);

        const int32_t tCounts[2] = {1, 4};
        for (int32_t ti = 0; ti < 2; ++ti) {
            bubbleMicroUNetSetThreadCount(tCounts[ti]);
            memset(gotOut, 0xCC, static_cast<size_t>(tc.outC) * planeN * sizeof(float));
            CHECK(bubbleMicroUNetRunPw1x1W8A8ForTest(
                      seg0, tc.c0, seg1, tc.c1, seg2, tc.c2, resX,
                      tc.outC, planeN, pwQ8, pwSc, pwB, tc.mode, gotOut) == BUBBLE_STATUS_OK,
                  "w8a8 case %zu T=%d failed", ci, tCounts[ti]);
            const size_t total = static_cast<size_t>(tc.outC) * planeN;
            for (size_t i = 0u; i < total; ++i) {
                const uint32_t u = floatUlpDiffHost(gotOut[i], refOut[i]);
                CHECK(u == 0u,
                      "w8a8 case %zu (inC=%d outC=%d hw=%zu mode=%d T=%d) ULP=%u at %zu (got=%.9g ref=%.9g)",
                      ci, inC, tc.outC, planeN, tc.mode, tCounts[ti], u, i, gotOut[i], refOut[i]);
            }
        }

        // Verify qNaN / +Inf pass-through on pixel p=3 (and untouched neighbors!).
        if (planeN > 5u) {
            const float saved3 = seg0[3u];
            const float saved5 = seg0[5u];
            seg0[3u] = NAN;
            seg0[5u] = INFINITY;
            CHECK(bubbleMicroUNetRunPw1x1W8A8ForTest(
                      seg0, tc.c0, seg1, tc.c1, seg2, tc.c2, resX,
                      tc.outC, planeN, pwQ8, pwSc, pwB, tc.mode, gotOut) == BUBBLE_STATUS_OK,
                  "w8a8 qNaN case %zu failed", ci);
            for (int32_t oc = 0; oc < tc.outC; ++oc) {
                const float v3 = gotOut[static_cast<size_t>(oc) * planeN + 3u];
                const float v5 = gotOut[static_cast<size_t>(oc) * planeN + 5u];
                const float v4 = gotOut[static_cast<size_t>(oc) * planeN + 4u];
                CHECK(isnan(v3) && isnan(v5),
                      "w8a8 case %zu oc=%d must propagate qNaN on NaN/Inf input (v3=%.9g v5=%.9g)", ci, oc, v3, v5);
                CHECK(floatUlpDiffHost(v4, refOut[static_cast<size_t>(oc) * planeN + 4u]) == 0u,
                      "w8a8 case %zu oc=%d neighbor finite pixel must stay bit-exact", ci, oc);
            }
            seg0[3u] = saved3;
            seg0[5u] = saved5;
        }

        // Verify -128 weight rejection in test helper.
        pwQ8[0] = static_cast<int8_t>(-128);
        CHECK(bubbleMicroUNetRunPw1x1W8A8ForTest(
                  seg0, tc.c0, seg1, tc.c1, seg2, tc.c2, resX,
                  tc.outC, planeN, pwQ8, pwSc, pwB, tc.mode, gotOut) == BUBBLE_STATUS_INVALID_ARG,
              "w8a8 test helper must reject -128 weight");

        free(seg0);
        free(seg1);
        free(seg2);
        free(resX);
        free(pwQ8);
        free(pwSc);
        free(pwB);
        free(refOut);
        free(gotOut);
    }

    bubbleMicroUNetSetThreadCount(1);
    return true;
}

// 72. (v5-1) Vectorized 15x1 + 1x15 StripDW 0-ULP parity vs naive scalar reference + arch=4 zero-strip equivalence
static bool testV5StripDw15x1And1x15ZeroUlpParity() {
    struct DimCase {
        int32_t ch, h, w;
    };
    const DimCase dims[] = {
        {3, 5, 7},      // < 15 on both axes (border fallback)
        {4, 15, 15},    // exact 15x15 boundary
        {5, 19, 23},    // odd non-4-aligned dims
        {4, 96, 96},    // enc2 S=384 scale
        {2, 192, 192},  // enc1 S=384 scale
    };

    uint32_t rng = 0x31415926u;
    auto nextRandF = [&]() -> float {
        rng = rng * 1664525u + 1013904223u;
        return (static_cast<float>((rng >> 8) & 0xFFFFFFu) / 16777215.0f - 0.5f) * 1.25f;
    };

    for (size_t di = 0u; di < sizeof(dims) / sizeof(dims[0]); ++di) {
        const int32_t ch = dims[di].ch;
        const int32_t H = dims[di].h;
        const int32_t W = dims[di].w;
        const size_t planeN = static_cast<size_t>(H) * static_cast<size_t>(W);
        const size_t total = static_cast<size_t>(ch) * planeN;

        float* src = static_cast<float*>(malloc(total * sizeof(float)));
        float* initDst = static_cast<float*>(malloc(total * sizeof(float)));
        float* gotDst = static_cast<float*>(malloc(total * sizeof(float)));
        float* refDst = static_cast<float*>(malloc(total * sizeof(float)));
        float* svW = static_cast<float*>(malloc(static_cast<size_t>(ch) * 15u * sizeof(float)));
        float* svB = static_cast<float*>(malloc(static_cast<size_t>(ch) * sizeof(float)));
        float* shW = static_cast<float*>(malloc(static_cast<size_t>(ch) * 15u * sizeof(float)));
        float* shB = static_cast<float*>(malloc(static_cast<size_t>(ch) * sizeof(float)));
        CHECK(src && initDst && gotDst && refDst && svW && svB && shW && shB, "strip test alloc failed");

        for (size_t i = 0u; i < total; ++i) {
            src[i] = nextRandF();
            initDst[i] = nextRandF();
        }
        for (size_t i = 0u; i < static_cast<size_t>(ch) * 15u; ++i) {
            svW[i] = nextRandF();
            shW[i] = nextRandF();
        }
        for (int32_t c = 0; c < ch; ++c) {
            svB[c] = nextRandF();
            shB[c] = nextRandF();
        }

        memcpy(gotDst, initDst, total * sizeof(float));
        memcpy(refDst, initDst, total * sizeof(float));

        CHECK(bubbleMicroUNetRunStripDwForTest(src, ch, H, W, svW, svB, shW, shB, gotDst) == BUBBLE_STATUS_OK,
              "strip case %zu failed", di);

        // Exact scalar reference: dst += stripV(src), then dst += stripH(src), strictly in k = -7..+7 order.
        for (int32_t c = 0; c < ch; ++c) {
            const float* sPlane = src + static_cast<size_t>(c) * planeN;
            float* rPlane = refDst + static_cast<size_t>(c) * planeN;
            const float* kv = svW + static_cast<size_t>(c) * 15u;
            const float* kh = shW + static_cast<size_t>(c) * 15u;
            for (int32_t y = 0; y < H; ++y) {
                for (int32_t x = 0; x < W; ++x) {
                    float accV = svB[c];
                    for (int32_t ky = -7; ky <= 7; ++ky) {
                        const int32_t ry = y + ky;
                        if (ry >= 0 && ry < H) {
                            accV += sPlane[static_cast<size_t>(ry) * static_cast<size_t>(W) + static_cast<size_t>(x)] * kv[ky + 7];
                        }
                    }
                    rPlane[static_cast<size_t>(y) * static_cast<size_t>(W) + static_cast<size_t>(x)] += accV;
                }
            }
            for (int32_t y = 0; y < H; ++y) {
                for (int32_t x = 0; x < W; ++x) {
                    float accH = shB[c];
                    for (int32_t kx = -7; kx <= 7; ++kx) {
                        const int32_t rx = x + kx;
                        if (rx >= 0 && rx < W) {
                            accH += sPlane[static_cast<size_t>(y) * static_cast<size_t>(W) + static_cast<size_t>(rx)] * kh[kx + 7];
                        }
                    }
                    rPlane[static_cast<size_t>(y) * static_cast<size_t>(W) + static_cast<size_t>(x)] += accH;
                }
            }
        }

        for (size_t i = 0u; i < total; ++i) {
            const uint32_t u = floatUlpDiffHost(gotDst[i], refDst[i]);
            CHECK(u == 0u,
                  "strip case %zu (%dx%dx%d) ULP=%u at %zu (got=%.9g ref=%.9g)",
                  di, ch, H, W, u, i, gotDst[i], refDst[i]);
        }

        free(src);
        free(initDst);
        free(gotDst);
        free(refDst);
        free(svW);
        free(svB);
        free(shW);
        free(shB);
    }

    // Also verify arch=5 quantMode=1 with zero StripDW weights & biases produces 0-LSB identical
    // output to arch=4 quantMode=1 with identical shared weights (end-to-end layer order parity proof!).
    {
        const uint16_t S = 256u, c0 = 8u, c1 = 12u, c2 = 16u, c3 = 20u, cb = 24u, nBot = 2u, cr = 12u;
        const uint16_t outCh = 3u, inCh = 5u, dAttn = 16u, heads = 4u;
        uint8_t* raw4 = nullptr;
        size_t sz4 = 0u;
        CHECK(buildSyntheticArch4Mabm(S, c0, c1, c2, c3, cb, nBot, cr, outCh, inCh, dAttn, heads, 1u, &raw4, &sz4),
              "zero-strip arch4 build failed");

        uint32_t w4 = 0u, b4 = 0u, s4 = 0u, w5 = 0u, b5 = 0u, s5 = 0u;
        size_t f4 = 0u, f5 = 0u;
        CHECK(bubbleComputeArch4ParamCounts(c0, c1, c2, c3, cb, nBot, cr, outCh, inCh, dAttn, heads, 1u,
                                            &w4, &b4, &s4, &f4) == BUBBLE_STATUS_OK &&
                  bubbleComputeArch5ParamCounts(c0, c1, c2, c3, cb, nBot, cr, outCh, inCh, dAttn, heads, 1u,
                                                &w5, &b5, &s5, &f5) == BUBBLE_STATUS_OK,
              "zero-strip param counts failed");

        // Splice 0-valued StripDW layers right after enc1_res.dw and enc2_res.dw into an arch=5 W8A32 file.
        uint8_t* raw5 = static_cast<uint8_t*>(calloc(f5, 1u));
        CHECK(raw5 != nullptr, "raw5 alloc failed");
        memcpy(raw5, raw4, 64u);
        writeLe32Host(raw5 + 8, BUBBLE_MABM_ARCH_V5_ID);
        writeLe32Host(raw5 + 16, w5);
        writeLe32Host(raw5 + 20, b5);
        writeLe32Host(raw5 + 52, s5);

        // Compute exact bias & weight split points in arch=4 right after enc1_res.dw and enc2_res.dw:
        // enc0_conv(c0, 45) + enc0_res(c0 dw + c0 pw) + down1(c0 dw + c1 pw) + enc1_res.dw(c1, 9)
        const size_t bSplit1 = c0 + (c0 + c0) + (c0 + c1) + c1;
        const size_t wSplit1 = static_cast<size_t>(c0) * 45u + c0 * 9u + c0 * c0 + c0 * 9u + c1 * c0 + c1 * 9u;
        // + enc1_res.pw(c1, c1) + down2(c1 dw + c2 pw) + enc2_res.dw(c2, 9)
        const size_t bSplit2 = bSplit1 + c1 + (c1 + c2) + c2;
        const size_t wSplit2 = wSplit1 + static_cast<size_t>(c1) * c1 + c1 * 9u + c2 * c1 + c2 * 9u;

        const uint8_t* s4Ptr = raw4 + 64u;
        const uint8_t* w4Ptr = s4Ptr + static_cast<size_t>(s4) * 2u;
        const uint8_t* b4Ptr = w4Ptr + static_cast<size_t>(w4);
        uint8_t* s5Ptr = raw5 + 64u;
        uint8_t* w5Ptr = s5Ptr + static_cast<size_t>(s5) * 2u;
        uint8_t* b5Ptr = w5Ptr + static_cast<size_t>(w5);

        const uint16_t oneScaleFp16 = f32ToF16Host(0.001f);
        auto fillScale = [&](uint8_t* dst, size_t count) {
            for (size_t i = 0u; i < count; ++i) writeLe16Host(dst + i * 2u, oneScaleFp16);
        };

        // Scales (2 bytes each)
        memcpy(s5Ptr, s4Ptr, bSplit1 * 2u);
        fillScale(s5Ptr + bSplit1 * 2u, 2u * c1);
        memcpy(s5Ptr + (bSplit1 + 2u * c1) * 2u, s4Ptr + bSplit1 * 2u, (bSplit2 - bSplit1) * 2u);
        fillScale(s5Ptr + (bSplit2 + 2u * c1) * 2u, 2u * c2);
        memcpy(s5Ptr + (bSplit2 + 2u * c1 + 2u * c2) * 2u, s4Ptr + bSplit2 * 2u, (b4 - bSplit2) * 2u);

        // Weights (1 byte each; StripDW entries stay 0 from calloc)
        memcpy(w5Ptr, w4Ptr, wSplit1);
        memcpy(w5Ptr + wSplit1 + 30u * c1, w4Ptr + wSplit1, wSplit2 - wSplit1);
        memcpy(w5Ptr + wSplit2 + 30u * c1 + 30u * c2, w4Ptr + wSplit2, w4 - wSplit2);

        // Biases (4 bytes each; StripDW entries stay +0.0f from calloc)
        memcpy(b5Ptr, b4Ptr, bSplit1 * 4u);
        memcpy(b5Ptr + (bSplit1 + 2u * c1) * 4u, b4Ptr + bSplit1 * 4u, (bSplit2 - bSplit1) * 4u);
        memcpy(b5Ptr + (bSplit2 + 2u * c1 + 2u * c2) * 4u, b4Ptr + bSplit2 * 4u, (b4 - bSplit2) * 4u);

        writeLe32Host(raw5 + 24, bubbleComputeCrc32(raw5 + 64u, f5 - 64u));

        BubbleMicroUNetModelC m4, m5;
        bubbleMicroUNetModelInit(&m4);
        bubbleMicroUNetModelInit(&m5);
        CHECK(bubbleMicroUNetModelLoad(&m4, raw4, sz4) == BUBBLE_STATUS_OK &&
                  bubbleMicroUNetModelLoad(&m5, raw5, f5) == BUBBLE_STATUS_OK,
              "zero-strip arch4/arch5 load failed");

        const size_t nPix = static_cast<size_t>(S) * static_cast<size_t>(S);
        float* inp = static_cast<float*>(malloc(5u * nPix * sizeof(float)));
        float* o4s = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* o4r = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* o4n = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* o5s = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* o5r = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* o5n = static_cast<float*>(malloc(nPix * sizeof(float)));
        CHECK(inp && o4s && o4r && o4n && o5s && o5r && o5n, "zero-strip io alloc failed");
        for (size_t i = 0u; i < 5u * nPix; ++i) inp[i] = 0.5f + nextRandF() * 0.3f;

        bubbleMicroUNetSetThreadCount(1);
        CHECK(bubbleMicroUNetForwardV4(&m4, nullptr, inp, o4s, o4r, o4n, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK &&
                  bubbleMicroUNetForwardV4(&m5, nullptr, inp, o5s, o5r, o5n, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "zero-strip arch4/arch5 forward failed");
        CHECK(memcmp(o4s, o5s, nPix * sizeof(float)) == 0 &&
                  memcmp(o4r, o5r, nPix * sizeof(float)) == 0 &&
                  memcmp(o4n, o5n, nPix * sizeof(float)) == 0,
              "arch=5 with zero StripDW weights must be 0-LSB identical to arch=4");

        free(inp);
        free(o4s);
        free(o4r);
        free(o4n);
        free(o5s);
        free(o5r);
        free(o5n);
        bubbleMicroUNetModelFree(&m4);
        bubbleMicroUNetModelFree(&m5);
        free(raw4);
        free(raw5);
    }
    return true;
}

}  // namespace

void runBubbleUnetInferSuite() {
    runTest("micro_unet_and_guided_filter_golden_parity", testMicroUNetAndGuidedFilterGoldenParity);
    runTest("ds_res_block_dilation2_boundary", testDSResBlockDilation2Boundary);
    runTest("v450_arch4_param_counts_w8a32_and_malformed_headers", testV450Arch4ParamCountsW8A32AndMalformedHeaders);
    runTest("v450_arch4_w8a32_and_tinymhsa_forward_zero_lsb_determinism", testV450Arch4W8A32AndTinyMhsaForwardZeroLsbDeterminism);
    runTest("v452_non_finite_input_and_mhsa_overflow_propagates_qnan", testV452NonFiniteInputAndMhsaOverflowPropagatesQnan);
    runTest("v452_dot_plane_non_aligned_zero_lsb_parity", testV452DotPlaneNonAlignedZeroLsbParity);
    runTest("wave_a1_pw1x1_l1_strip_reg4x8_zero_ulp_parity", testWaveA1Pw1x1L1StripReg4x8ZeroUlpParity);
    runTest("v5_arch5_param_counts_w8a8_header_and_minus128_reject", testV5Arch5ParamCountsW8A8HeaderAndMinus128Reject);
    runTest("v5_w8a8_pw1x1_zero_lsb_and_qnan_passthrough", testV5W8A8Pw1x1ZeroLsbAndQnanPassthrough);
    runTest("v5_strip_dw_15x1_1x15_zero_ulp_parity", testV5StripDw15x1And1x15ZeroUlpParity);
}

}  // namespace bubble_host_test
