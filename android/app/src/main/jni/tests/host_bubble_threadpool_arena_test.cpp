/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// Host bubble test suite: Cooperative cancellation, MABM safety & header validation, Arena zero-leak & WorkB overflow defense, pthread pool determinism/benchmarks, and permanent pool shutdown (runs strictly last).

#include "host_bubble_test_common.h"

namespace bubble_host_test {

namespace {

#if defined(BUBBLE_ENABLE_PTHREAD_POOL)
struct PoolShutdownWorkerCtx {
    const BubbleMicroUNetModelC* model;
    const float* input;
    const float* refSticker;
    size_t nPix;
    int32_t iterations;
    int32_t* startedCount;
    int32_t failed;
};

static void* poolShutdownTestThread(void* raw) {
    PoolShutdownWorkerCtx* ctx = static_cast<PoolShutdownWorkerCtx*>(raw);
    BubbleMicroUNetArenaC arena;
    bubbleMicroUNetArenaInit(&arena);
    float* out = static_cast<float*>(malloc(ctx->nPix * sizeof(float)));
    if (!out || bubbleMicroUNetArenaEnsureForModel(&arena, ctx->model) != BUBBLE_STATUS_OK) {
        ctx->failed = 1;
        free(out);
        bubbleMicroUNetArenaFree(&arena);
        return nullptr;
    }
    for (int32_t iter = 0; iter < ctx->iterations; ++iter) {
        if (iter == 0) {
            __atomic_fetch_add(ctx->startedCount, 1, __ATOMIC_ACQ_REL);
        }
        const BubbleStatusC st = bubbleMicroUNetForwardV4(
            ctx->model, &arena, ctx->input, out, nullptr, nullptr, nullptr, nullptr, nullptr, 0);
        if (st != BUBBLE_STATUS_OK || memcmp(out, ctx->refSticker, ctx->nPix * sizeof(float)) != 0) {
            ctx->failed = 1;
            break;
        }
    }
    free(out);
    bubbleMicroUNetArenaFree(&arena);
    return nullptr;
}
#endif

// 13. Cooperative cancellation latency < 1 ms
static bool testCooperativeCancellation() {
    TestImage page;
    CHECK(page.init(1600, 2400, 245), "init failed");
    page.ellipse(500, 600, 180, 130, 10, 8);
    page.drawText(500, 600, 4, 3, 10, 24, 26, 12, 14);

    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    BubbleCandidateC out[16];
    int32_t count = 99;

    // Immediate cancel
    CancelState immediate = {0, 1, 0.0};
    BubbleStatusC st = detectBubblesRgba(
        page.rgba, page.width, page.height, page.stride,
        1600.0f, 2400.0f, &cfg, out, 16, &count, cancelCallback, &immediate);
    CHECK(st == BUBBLE_STATUS_CANCELED, "expected CANCELED, got %d", st);
    CHECK(count == 0, "canceled outCount must be 0, got %d", count);

    // Mid-flight cancel after 8 checks (deep inside Sauvola/CCL/sampling)
    CancelState mid = {0, 8, 0.0};
    st = detectBubblesRgba(
        page.rgba, page.width, page.height, page.stride,
        1600.0f, 2400.0f, &cfg, out, 16, &count, cancelCallback, &mid);
    const double returnMs = nowMs();
    const double cancelLatencyMs = returnMs - mid.cancelTimestampMs;
    CHECK(st == BUBBLE_STATUS_CANCELED, "mid cancel expected CANCELED, got %d", st);
    CHECK(mid.cancelTimestampMs > 0.0, "cancel callback never triggered");
    CHECK(cancelLatencyMs < 1.0, "cancel latency %.3f ms >= 1.0 ms", cancelLatencyMs);
    printf("  [INFO] mid-flight cancel latency = %.4f ms (triggered at check #%d)\n",
           cancelLatencyMs, mid.calls);
    return true;
}

// 17. Malformed / truncated / CRC-corrupted .mabm safety + FP16 unpack + epoch cancel
static bool testMabmSafetyValidationAndEpochCancel() {
    // IEEE-754 FP16 edge cases
    CHECK(bubbleUnpackFp16ToFloat(0x0000u) == 0.0f, "+0 failed");
    CHECK(signbit(bubbleUnpackFp16ToFloat(0x8000u)) != 0, "-0 sign failed");
    CHECK(bubbleUnpackFp16ToFloat(0x3C00u) == 1.0f, "1.0 failed");
    CHECK(bubbleUnpackFp16ToFloat(0xC000u) == -2.0f, "-2.0 failed");
    CHECK(fabsf(bubbleUnpackFp16ToFloat(0x0001u) - ldexpf(1.0f, -24)) < 1e-12f, "min subnormal failed");
    CHECK(fabsf(bubbleUnpackFp16ToFloat(0x03FFu) - (1023.0f * ldexpf(1.0f, -24))) < 1e-10f, "max subnormal failed");
    CHECK(fabsf(bubbleUnpackFp16ToFloat(0x0400u) - ldexpf(1.0f, -14)) < 1e-10f, "min normal failed");
    CHECK(bubbleUnpackFp16ToFloat(0x7BFFu) == 65504.0f, "max finite failed");

    static const char* kMabmPaths[] = {
        "android/app/src/standard/assets/bubble_micro_unet_v2.mabm",
        "app/src/standard/assets/bubble_micro_unet_v2.mabm",
        "../app/src/standard/assets/bubble_micro_unet_v2.mabm",
        "../../standard/assets/bubble_micro_unet_v2.mabm",
    };
    size_t mabmSize = 0u;
    uint8_t* validBytes = readFileBytes(kMabmPaths, 4, &mabmSize);
    CHECK(validBytes != nullptr && mabmSize >= BUBBLE_MABM_HEADER_BYTES, "load valid .mabm failed");

    BubbleMicroUNetModelC model;
    bubbleMicroUNetModelInit(&model);

    // Null / truncated / oversized rejected safely
    CHECK(bubbleMicroUNetModelLoad(&model, nullptr, mabmSize) == BUBBLE_STATUS_INVALID_ARG, "null rejected");
    CHECK(bubbleMicroUNetModelLoad(&model, validBytes, 64u) == BUBBLE_STATUS_INVALID_ARG, "truncated rejected");
    CHECK(bubbleMicroUNetModelLoad(&model, validBytes, mabmSize - 1u) == BUBBLE_STATUS_INVALID_ARG, "short rejected");
    CHECK(model.loaded == 0u, "model must remain unloaded");

    // Corrupted magic rejected
    uint8_t* badBuf = static_cast<uint8_t*>(malloc(mabmSize));
    CHECK(badBuf != nullptr, "alloc failed");
    memcpy(badBuf, validBytes, mabmSize);
    badBuf[0] = 'X';
    CHECK(bubbleMicroUNetModelLoad(&model, badBuf, mabmSize) == BUBBLE_STATUS_INVALID_ARG, "bad magic rejected");

    // Corrupted payload CRC mismatch rejected
    memcpy(badBuf, validBytes, mabmSize);
    badBuf[mabmSize - 1u] ^= 0x01u;
    CHECK(bubbleMicroUNetModelLoad(&model, badBuf, mabmSize) == BUBBLE_STATUS_INVALID_ARG, "bad crc rejected");
    CHECK(model.loaded == 0u, "model must stay unloaded on bad crc");

    // Valid load then test epoch cooperative cancellation
    CHECK(bubbleMicroUNetModelLoad(&model, validBytes, mabmSize) == BUBBLE_STATUS_OK, "valid load failed");
    const size_t cHw = static_cast<size_t>(model.inputSize) * static_cast<size_t>(model.inputSize);
    float* inp = static_cast<float*>(calloc(static_cast<size_t>(model.inChannels) * cHw, sizeof(float)));
    float* prob = static_cast<float*>(calloc(cHw, sizeof(float)));
    CHECK(inp != nullptr && prob != nullptr, "alloc failed");

    BubbleMicroUNetArenaC arena;
    bubbleMicroUNetArenaInit(&arena);
    CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK, "arena ensure failed");

    int32_t epoch = 42;
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, inp, prob, nullptr, nullptr, nullptr, nullptr, &epoch, 41) == BUBBLE_STATUS_CANCELED,
          "mismatched activeEpoch must immediately cancel");

    CancelState mid = {0, 6, 0.0};
    const BubbleStatusC midSt = bubbleMicroUNetForwardV4(&model, &arena, inp, prob, nullptr, nullptr, cancelCallback, &mid, &epoch, 42);
    const double cancelLatencyMs = nowMs() - mid.cancelTimestampMs;
    printf("  [INFO] UNet mid-flight cancel latency = %.4f ms (triggered at check #%d)\n",
           cancelLatencyMs, mid.calls);
    const double maxCancelLatencyMs =
#if defined(MA_BUBBLE_HAS_ASAN)
        50.0;
#else
        15.0;
#endif
    const bool midOk = (midSt == BUBBLE_STATUS_CANCELED) &&
                       (mid.cancelTimestampMs > 0.0) &&
                       (cancelLatencyMs < maxCancelLatencyMs);

    bubbleMicroUNetArenaFree(&arena);
    free(inp);
    free(prob);
    free(badBuf);
    free(validBytes);
    bubbleMicroUNetModelFree(&model);
    CHECK(midSt == BUBBLE_STATUS_CANCELED, "mid-flight UNet cancel expected CANCELED, got %d", midSt);
    CHECK(midOk, "UNet cancel latency %.3f ms >= %.1f ms", cancelLatencyMs, maxCancelLatencyMs);
    return true;
}

// 24. Arena repeated init -> forward -> free lifecycle (zero leaks, deterministic re-alloc)
static bool testArenaRepeatedInitForwardFreeZeroLeaks() {
    static const char* kMabmPaths[] = {
        "android/app/src/standard/assets/bubble_micro_unet_v2.mabm",
        "app/src/standard/assets/bubble_micro_unet_v2.mabm",
        "../app/src/standard/assets/bubble_micro_unet_v2.mabm",
        "../../standard/assets/bubble_micro_unet_v2.mabm",
    };
    size_t mabmSize = 0u;
    uint8_t* mabmBytes = readFileBytes(kMabmPaths, 4, &mabmSize);
    CHECK(mabmBytes != nullptr && mabmSize >= BUBBLE_MABM_HEADER_BYTES, "load .mabm failed");

    BubbleMicroUNetModelC model;
    bubbleMicroUNetModelInit(&model);
    CHECK(bubbleMicroUNetModelLoad(&model, mabmBytes, mabmSize) == BUBBLE_STATUS_OK, "model load failed");

    const size_t aHw = static_cast<size_t>(model.inputSize) * static_cast<size_t>(model.inputSize);
    float* inp = static_cast<float*>(malloc(static_cast<size_t>(model.inChannels) * aHw * sizeof(float)));
    float* prob0 = static_cast<float*>(malloc(aHw * sizeof(float)));
    float* probCur = static_cast<float*>(malloc(aHw * sizeof(float)));
    CHECK(inp != nullptr && prob0 != nullptr && probCur != nullptr, "alloc failed");
    CHECK(buildAnalyticGoldenInputForModel(model.inputSize, model.inChannels, inp), "buildAnalyticGoldenInputForModel failed");

    BubbleMicroUNetArenaC arena;
    bubbleMicroUNetArenaInit(&arena);
    for (int round = 0; round < 4; ++round) {
        CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK, "round %d arenaEnsure failed", round);
        CHECK(arena.allocated == 1u && arena.bufSkip != nullptr && arena.workA != nullptr && arena.workB != nullptr,
              "round %d arena pointers invalid", round);
        float* dst = (round == 0) ? prob0 : probCur;
        CHECK(bubbleMicroUNetForwardV4(&model, &arena, inp, dst, nullptr, nullptr, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "round %d forward failed", round);
        if (round > 0) {
            CHECK(memcmp(prob0, probCur, aHw * sizeof(float)) == 0,
                  "round %d output drifted after arena free/realloc", round);
        }
        bubbleMicroUNetArenaFree(&arena);
        CHECK(arena.allocated == 0u && arena.bufSkip == nullptr && arena.workA == nullptr && arena.workB == nullptr,
              "round %d arenaFree did not reset heap state to 0", round);
    }

    free(inp);
    free(prob0);
    free(probCur);
    free(mabmBytes);
    bubbleMicroUNetModelFree(&model);
    return true;
}

// 41. (v4.4.3) Dynamic arch=3 header loading (Track-A/B/C exact param counts + strict rejection of non-zero reserved/bad CRC/NaN)
static bool testV443Arch3DynamicHeaderLoadValidation() {
    // Track-A: S=256, (24,32,64,112,160), nBot=3, cr=32, outCh=2 => exact 186,608 W / 2,962 B / 385,128 B
    uint32_t wA = 0u, bA = 0u;
    size_t bytesA = 0u;
    CHECK(bubbleComputeArch3ParamCounts(24, 32, 64, 112, 160, 3, 32, 2, &wA, &bA, &bytesA) == BUBBLE_STATUS_OK,
          "Track-A param count failed");
    CHECK(wA == 186608u && bA == 2962u && bytesA == 385128u,
          "Track-A param count mismatch: W=%u B=%u bytes=%zu", wA, bA, bytesA);

    uint8_t* bufA = nullptr;
    size_t szA = 0u;
    CHECK(buildSyntheticArch3Mabm(256, 24, 32, 64, 112, 160, 3, 32, 2, &bufA, &szA), "build Track-A failed");
    CHECK(szA == 385128u, "Track-A size expected 385128 got %zu", szA);

    BubbleMicroUNetModelC modA;
    bubbleMicroUNetModelInit(&modA);
    CHECK(bubbleMicroUNetModelLoad(&modA, bufA, szA) == BUBBLE_STATUS_OK, "Track-A load failed");
    CHECK(modA.loaded == 1u && modA.archId == 3u && modA.inputSize == 256 && modA.outChannels == 2 &&
          modA.nBot == 3 && modA.botDilations[0] == 2u && modA.botDilations[1] == 4u && modA.botDilations[2] == 6u &&
          modA.refineDilation2 == 2u && modA.weightCount == 186608u && modA.biasCount == 2962u,
          "Track-A parsed header fields unexpected");
    bubbleMicroUNetModelFree(&modA);

    // Reject non-zero reserved byte anywhere in [44..63]
    for (int32_t r = 44; r < 64; ++r) {
        bufA[r] = 1u;
        bubbleMicroUNetModelInit(&modA);
        CHECK(bubbleMicroUNetModelLoad(&modA, bufA, szA) == BUBBLE_STATUS_INVALID_ARG,
              "Non-zero reserved byte at offset %d must be rejected", r);
        bubbleMicroUNetModelFree(&modA);
        bufA[r] = 0u;
    }

    // Reject corrupted CRC32
    bufA[24] ^= 0x01u;
    bubbleMicroUNetModelInit(&modA);
    CHECK(bubbleMicroUNetModelLoad(&modA, bufA, szA) == BUBBLE_STATUS_INVALID_ARG,
          "Corrupted CRC32 must be rejected");
    bubbleMicroUNetModelFree(&modA);
    bufA[24] ^= 0x01u;

    // Reject NaN fp16 weight even with valid recomputed CRC32
    const uint8_t origW0 = bufA[64], origW1 = bufA[65];
    writeLe16Host(bufA + 64, 0x7E00u);  // fp16 NaN
    writeLe32Host(bufA + 24, bubbleComputeCrc32(bufA + 64, szA - 64u));
    bubbleMicroUNetModelInit(&modA);
    CHECK(bubbleMicroUNetModelLoad(&modA, bufA, szA) == BUBBLE_STATUS_INVALID_ARG,
          "fp16 NaN weight must be rejected");
    bubbleMicroUNetModelFree(&modA);
    bufA[64] = origW0;
    bufA[65] = origW1;
    writeLe32Host(bufA + 24, bubbleComputeCrc32(bufA + 64, szA - 64u));
    free(bufA);

    // Track-B: S=320, (32,48,96,176,256), nBot=3, cr=40, outCh=2 (~1 MiB class)
    uint8_t* bufB = nullptr;
    size_t szB = 0u;
    CHECK(buildSyntheticArch3Mabm(256, 32, 48, 96, 176, 256, 3, 40, 2, &bufB, &szB), "build Track-B failed");
    BubbleMicroUNetModelC modB;
    bubbleMicroUNetModelInit(&modB);
    CHECK(bubbleMicroUNetModelLoad(&modB, bufB, szB) == BUBBLE_STATUS_OK, "Track-B load failed");
    CHECK(modB.inputSize == 256 && modB.cb == 256 && modB.outChannels == 2, "Track-B metadata mismatch");
    bubbleMicroUNetModelFree(&modB);
    free(bufB);

    // Track-C: S=320, (32,48,96,176,256), nBot=4 ({1,2,4,6}), cr=40, outCh=2 (~1.06 MiB)
    uint8_t* bufC = nullptr;
    size_t szC = 0u;
    CHECK(buildSyntheticArch3Mabm(320, 32, 48, 96, 176, 256, 4, 40, 2, &bufC, &szC), "build Track-C failed");
    BubbleMicroUNetModelC modC;
    bubbleMicroUNetModelInit(&modC);
    CHECK(bubbleMicroUNetModelLoad(&modC, bufC, szC) == BUBBLE_STATUS_OK, "Track-C load failed");
    CHECK(modC.inputSize == 320 && modC.nBot == 4 &&
          modC.botDilations[0] == 1u && modC.botDilations[1] == 2u &&
          modC.botDilations[2] == 4u && modC.botDilations[3] == 6u &&
          modC.outChannels == 2,
          "Track-C metadata mismatch");
    bubbleMicroUNetModelFree(&modC);
    free(bufC);

    // Single-head arch=3 (outChannels == 1) loads and zeroes outProbOwnRimSxS
    uint8_t* buf1H = nullptr;
    size_t sz1H = 0u;
    CHECK(buildSyntheticArch3Mabm(256, 24, 32, 64, 112, 160, 3, 32, 1, &buf1H, &sz1H), "build 1-head failed");
    BubbleMicroUNetModelC mod1H;
    bubbleMicroUNetModelInit(&mod1H);
    CHECK(bubbleMicroUNetModelLoad(&mod1H, buf1H, sz1H) == BUBBLE_STATUS_OK, "1-head load failed");
    BubbleMicroUNetArenaC arena1H;
    bubbleMicroUNetArenaInit(&arena1H);
    float* in4 = static_cast<float*>(calloc(4u * 256u * 256u, sizeof(float)));
    float* outS = static_cast<float*>(calloc(256u * 256u, sizeof(float)));
    float* outR = static_cast<float*>(malloc(256u * 256u * sizeof(float)));
    CHECK(in4 && outS && outR, "1-head alloc failed");
    for (size_t i = 0u; i < 256u * 256u; ++i) outR[i] = 0.77f;
    CHECK(bubbleMicroUNetForwardDual(&mod1H, &arena1H, in4, outS, outR, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "1-head forward failed");
    for (size_t i = 0u; i < 256u * 256u; ++i) {
        CHECK(outR[i] == 0.0f, "1-head model must zero outProbOwnRim at %zu", i);
    }
    free(in4);
    free(outS);
    free(outR);
    bubbleMicroUNetArenaFree(&arena1H);
    bubbleMicroUNetModelFree(&mod1H);
    free(buf1H);
    return true;
}

// 42. (v4.4.3) Multithreaded pthread pool vs single-thread 0-LSB bit-for-bit determinism + Track-A/B/C timing benchmark
static bool testV443PthreadPoolZeroLsbDeterminismAndBenchmark() {
    struct TrackSpec {
        const char* label;
        uint16_t size;
        uint16_t c0, c1, c2, c3, cb, nBot, cr, outCh;
    };
    const TrackSpec tracks[3] = {
        {"Track-A (256, ~385KB)", 256, 24, 32, 64, 112, 160, 3, 32, 2},
        {"Track-B (256, ~1.0MiB)", 256, 32, 48, 96, 176, 256, 3, 40, 2},
        {"Track-C (320, ~1.06MiB)", 320, 32, 48, 96, 176, 256, 4, 40, 2},
    };

    for (int t = 0; t < 3; ++t) {
        const TrackSpec& spec = tracks[t];
        uint8_t* raw = nullptr;
        size_t rawSize = 0u;
        CHECK(buildSyntheticArch3Mabm(spec.size, spec.c0, spec.c1, spec.c2, spec.c3, spec.cb,
                                      spec.nBot, spec.cr, spec.outCh, &raw, &rawSize),
              "build %s failed", spec.label);

        BubbleMicroUNetModelC model;
        bubbleMicroUNetModelInit(&model);
        CHECK(bubbleMicroUNetModelLoad(&model, raw, rawSize) == BUBBLE_STATUS_OK, "load %s failed", spec.label);
        free(raw);

        BubbleMicroUNetArenaC arena;
        bubbleMicroUNetArenaInit(&arena);
        CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK, "arena %s failed", spec.label);

        const size_t nPix = static_cast<size_t>(spec.size) * static_cast<size_t>(spec.size);
        float* in4 = static_cast<float*>(malloc(4u * nPix * sizeof(float)));
        float* s1 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* r1 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* s4 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* r4 = static_cast<float*>(malloc(nPix * sizeof(float)));
        CHECK(in4 && s1 && r1 && s4 && r4, "alloc %s failed", spec.label);

        for (size_t i = 0u; i < 4u * nPix; ++i) {
            in4[i] = static_cast<float>((i * 37u + 13u) % 251u) / 250.0f;
        }

        // Single-threaded baseline
        bubbleMicroUNetSetThreadCount(1);
        const double t1Start = nowMs();
        CHECK(bubbleMicroUNetForwardDual(&model, &arena, in4, s1, r1, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "%s 1T forward failed", spec.label);
        const double t1Ms = nowMs() - t1Start;

        // 4-thread sleeping pool
        bubbleMicroUNetSetThreadCount(4);
        const double t4Start = nowMs();
        CHECK(bubbleMicroUNetForwardDual(&model, &arena, in4, s4, r4, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "%s 4T forward failed", spec.label);
        const double t4Ms = nowMs() - t4Start;

        int32_t diffS = 0;
        int32_t diffR = 0;
        for (size_t i = 0u; i < nPix; ++i) {
            CHECK(isfinite(s1[i]) && s1[i] >= 0.0f && s1[i] <= 1.0f, "%s invalid s1[%zu]=%f", spec.label, i, s1[i]);
            CHECK(isfinite(r1[i]) && r1[i] >= 0.0f && r1[i] <= 1.0f, "%s invalid r1[%zu]=%f", spec.label, i, r1[i]);
            if (memcmp(&s1[i], &s4[i], sizeof(float)) != 0) ++diffS;
            if (memcmp(&r1[i], &r4[i], sizeof(float)) != 0) ++diffR;
        }
        CHECK(diffS == 0 && diffR == 0,
              "%s 4T vs 1T must be 0-LSB bit-for-bit identical, got diffS=%d diffR=%d",
              spec.label, diffS, diffR);
        printf("    [bench] %s (%zu B): 1T=%.2f ms, 4T=%.2f ms, bit-diff=0 LSB\n",
               spec.label, rawSize, t1Ms, t4Ms);

        free(in4);
        free(s1);
        free(r1);
        free(s4);
        free(r4);
        bubbleMicroUNetArenaFree(&arena);
        bubbleMicroUNetModelFree(&model);
    }

    bubbleMicroUNetSetThreadCount(0);
    return true;
}

// 48. (Wave 2AF P0-1) arch=3 odd nBot=3 with c2*p2 > c1*p1 must size workB >= c2*p2 with zero heap overflow
static bool testV443Arch3OddNbotLargeC2ArenaWorkBNoOverflow() {
    struct CaseSpec {
        const char* label;
        uint16_t size;
        uint16_t c0, c1, c2, c3, cb, nBot, cr, outCh;
    };
    const CaseSpec cases[2] = {
        {"S=256 odd nBot=3 c2=128 > 4*c1", 256, 16, 16, 128, 64, 64, 3, 16, 2},
        {"S=320 odd nBot=3 c2=128 > 4*c1", 320, 16, 16, 128, 64, 64, 3, 16, 2},
    };

    BubbleMicroUNetArenaC arena;
    bubbleMicroUNetArenaInit(&arena);

    for (int ci = 0; ci < 2; ++ci) {
        const CaseSpec& cs = cases[ci];
        uint8_t* raw = nullptr;
        size_t rawSize = 0u;
        CHECK(buildSyntheticArch3Mabm(cs.size, cs.c0, cs.c1, cs.c2, cs.c3, cs.cb,
                                      cs.nBot, cs.cr, cs.outCh, &raw, &rawSize),
              "%s: buildSyntheticArch3Mabm failed", cs.label);

        BubbleMicroUNetModelC model;
        bubbleMicroUNetModelInit(&model);
        CHECK(bubbleMicroUNetModelLoad(&model, raw, rawSize) == BUBBLE_STATUS_OK,
              "%s: model load failed", cs.label);
        free(raw);

        CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK,
              "%s: arena ensure failed", cs.label);
        const size_t s2 = static_cast<size_t>(cs.size) >> 2;
        const size_t minWorkB = static_cast<size_t>(cs.c2) * s2 * s2;
        CHECK(arena.workBCap >= minWorkB,
              "%s: arena.workBCap=%zu must be >= c2*p2=%zu", cs.label, arena.workBCap, minWorkB);

        const size_t nPix = static_cast<size_t>(cs.size) * static_cast<size_t>(cs.size);
        float* in4 = static_cast<float*>(malloc(4u * nPix * sizeof(float)));
        float* s1 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* r1 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* s4 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* r4 = static_cast<float*>(malloc(nPix * sizeof(float)));
        CHECK(in4 && s1 && r1 && s4 && r4, "%s: buffer alloc failed", cs.label);

        for (size_t i = 0u; i < 4u * nPix; ++i) {
            in4[i] = static_cast<float>((i * 29u + 7u) % 251u) / 250.0f;
        }

        bubbleMicroUNetSetThreadCount(1);
        CHECK(bubbleMicroUNetForwardDual(&model, &arena, in4, s1, r1, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "%s: 1T forward failed", cs.label);

        bubbleMicroUNetSetThreadCount(4);
        CHECK(bubbleMicroUNetForwardDual(&model, &arena, in4, s4, r4, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "%s: 4T forward failed", cs.label);

        int32_t diffS = 0;
        int32_t diffR = 0;
        for (size_t i = 0u; i < nPix; ++i) {
            CHECK(isfinite(s1[i]) && s1[i] >= 0.0f && s1[i] <= 1.0f,
                  "%s: invalid s1[%zu]=%f", cs.label, i, s1[i]);
            CHECK(isfinite(r1[i]) && r1[i] >= 0.0f && r1[i] <= 1.0f,
                  "%s: invalid r1[%zu]=%f", cs.label, i, r1[i]);
            if (memcmp(&s1[i], &s4[i], sizeof(float)) != 0) ++diffS;
            if (memcmp(&r1[i], &r4[i], sizeof(float)) != 0) ++diffR;
        }
        CHECK(diffS == 0 && diffR == 0,
              "%s: 4T vs 1T must be 0-LSB identical (diffS=%d diffR=%d)", cs.label, diffS, diffR);

        free(in4);
        free(s1);
        free(r1);
        free(s4);
        free(r4);
        bubbleMicroUNetModelFree(&model);
    }

    bubbleMicroUNetArenaFree(&arena);
    bubbleMicroUNetSetThreadCount(0);
    return true;
}

// 68. Dual-tier v4-Web-Fast (S=320, cb=416) & v4-App-Pro (S=384, cb=624) header/load/arena/forward
//     1T vs 4T 0-LSB parity smoke + native 1T/4T micro-benchmark (including production .mabm when present).
static bool testWaveA1DualTierWebFastAndAppProSmokeAndBench() {
    struct TierSpec {
        const char* name;
        uint32_t S;
        uint16_t c0, c1, c2, c3, cb, nBot, cr, outCh, inCh, dAttn, numHeads, quantMode;
    };
    const TierSpec tiers[2] = {
        {"v4-Web-Fast", 320u, 24u, 36u, 80u, 176u, 416u, 4u, 24u, 3u, 5u, 96u, 4u, 1u},
        {"v4-App-Pro", 384u, 28u, 48u, 112u, 256u, 624u, 4u, 32u, 3u, 5u, 128u, 8u, 1u},
    };

    for (int32_t t = 0; t < 2; ++t) {
        const TierSpec& sp = tiers[t];
        uint8_t* raw = nullptr;
        size_t rawSize = 0u;
        CHECK(buildSyntheticArch4Mabm(sp.S, sp.c0, sp.c1, sp.c2, sp.c3, sp.cb,
                                      sp.nBot, sp.cr, sp.outCh, sp.inCh, sp.dAttn, sp.numHeads,
                                      sp.quantMode, &raw, &rawSize),
              "%s buildSyntheticArch4Mabm failed", sp.name);

        BubbleMicroUNetModelC model;
        bubbleMicroUNetModelInit(&model);
        CHECK(bubbleMicroUNetModelLoad(&model, raw, rawSize) == BUBBLE_STATUS_OK && model.loaded == 1u,
              "%s model load failed", sp.name);
        CHECK(model.weightsPacked4 != nullptr, "%s weightsPacked4 must be allocated on load", sp.name);
        free(raw);

        BubbleMicroUNetArenaC arena;
        bubbleMicroUNetArenaInit(&arena);
        CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK,
              "%s arena ensure failed", sp.name);
        CHECK(arena.stripBuf != nullptr && arena.stripCap > 0u,
              "%s arena stripBuf must be allocated", sp.name);

        TestImage img;
        CHECK(img.init(static_cast<int32_t>(sp.S), static_cast<int32_t>(sp.S), 230), "%s img init failed", sp.name);
        const int32_t mid = static_cast<int32_t>(sp.S) / 2;
        img.ellipse(mid, mid, mid / 2, mid / 2 - 8, 12, 0);
        img.ellipse(mid, mid, mid / 2 - 5, mid / 2 - 13, 252, 0);
        img.drawText(mid, mid, 3, 3, 10, 18);

        const size_t nPix = static_cast<size_t>(sp.S) * static_cast<size_t>(sp.S);
        float* in5 = static_cast<float*>(malloc(5u * nPix * sizeof(float)));
        float* s1 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* r1 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* n1 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* s4 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* r4 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* n4 = static_cast<float*>(malloc(nPix * sizeof(float)));
        CHECK(in5 && s1 && r1 && n1 && s4 && r4 && n4, "%s io alloc failed", sp.name);

        CHECK(bubbleBuildMicroUNetInputRgbaV4(
                  img.rgba, img.stride, static_cast<int32_t>(sp.S), 5,
                  static_cast<float>(mid), static_cast<float>(mid), 0u, in5) == BUBBLE_STATUS_OK,
              "%s input build failed", sp.name);

        bubbleMicroUNetSetThreadCount(1);
        const double t1Start = nowMs();
        CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s1, r1, n1, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "%s 1T forward failed", sp.name);
        const double t1Ms = nowMs() - t1Start;

        bubbleMicroUNetSetThreadCount(4);
        const double t4Start = nowMs();
        CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s4, r4, n4, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "%s 4T forward failed", sp.name);
        const double t4Ms = nowMs() - t4Start;

        CHECK(memcmp(s1, s4, nPix * sizeof(float)) == 0 &&
                  memcmp(r1, r4, nPix * sizeof(float)) == 0 &&
                  memcmp(n1, n4, nPix * sizeof(float)) == 0,
              "%s 1T vs 4T output must be 0-LSB identical", sp.name);
        for (size_t i = 0u; i < nPix; ++i) {
            CHECK(isfinite(s1[i]) && s1[i] >= 0.0f && s1[i] <= 1.0f &&
                      isfinite(r1[i]) && r1[i] >= 0.0f && r1[i] <= 1.0f &&
                      isfinite(n1[i]) && n1[i] >= 0.0f && n1[i] <= 1.0f,
                  "%s non-finite/out-of-range output at %zu", sp.name, i);
        }
        printf("  [TIER-BENCH] %s (S=%u, bytes=%zu, W=%u): 1T=%.2f ms, 4T=%.2f ms\n",
               sp.name, sp.S, rawSize, model.weightCount, t1Ms, t4Ms);

        free(in5);
        free(s1);
        free(r1);
        free(n1);
        free(s4);
        free(r4);
        free(n4);
        bubbleMicroUNetArenaFree(&arena);
        bubbleMicroUNetModelFree(&model);
    }

    // Optional production .mabm dual-tier benchmark & 1T/4T 0-LSB parity when run from repo root.
    const char* prodPaths[2] = {
        "web/reader/public/models/bubble_micro_unet_v2.mabm",
        "android/app/src/standard/assets/bubble_micro_unet_v2.mabm",
    };
    const char* prodLabels[2] = {"prod-web-fast", "prod-app-pro"};
    for (int pi = 0; pi < 2; ++pi) {
        FILE* fp = fopen(prodPaths[pi], "rb");
        if (!fp) {
            continue;
        }
        fseek(fp, 0, SEEK_END);
        const long fsz = ftell(fp);
        fseek(fp, 0, SEEK_SET);
        if (fsz > 64 && fsz < 16 * 1024 * 1024) {
            uint8_t* raw = static_cast<uint8_t*>(malloc(static_cast<size_t>(fsz)));
            if (raw && fread(raw, 1u, static_cast<size_t>(fsz), fp) == static_cast<size_t>(fsz)) {
                BubbleMicroUNetModelC prod;
                bubbleMicroUNetModelInit(&prod);
                CHECK(bubbleMicroUNetModelLoad(&prod, raw, static_cast<size_t>(fsz)) == BUBBLE_STATUS_OK,
                      "production .mabm load failed");
                BubbleMicroUNetArenaC arena;
                bubbleMicroUNetArenaInit(&arena);
                CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &prod) == BUBBLE_STATUS_OK,
                      "production .mabm arena failed");
                const int32_t S = static_cast<int32_t>(prod.inputSize);
                const size_t nPix = static_cast<size_t>(S) * static_cast<size_t>(S);
                TestImage img;
                CHECK(img.init(S, S, 230), "prod img init failed");
                img.ellipse(S / 2, S / 2, S / 4, S / 4, 12, 0);
                img.ellipse(S / 2, S / 2, S / 4 - 4, S / 4 - 4, 252, 0);
                float* inBuf = static_cast<float*>(malloc(static_cast<size_t>(prod.inChannels) * nPix * sizeof(float)));
                float* o1 = static_cast<float*>(malloc(nPix * sizeof(float)));
                float* o4 = static_cast<float*>(malloc(nPix * sizeof(float)));
                CHECK(inBuf && o1 && o4, "prod io alloc failed");
                CHECK(bubbleBuildMicroUNetInputRgbaV4(
                          img.rgba, img.stride, S, static_cast<int32_t>(prod.inChannels),
                          static_cast<float>(S / 2), static_cast<float>(S / 2), 0u, inBuf) == BUBBLE_STATUS_OK,
                      "prod input build failed");

                bubbleMicroUNetSetThreadCount(1);
#if !defined(MA_BUBBLE_HAS_ASAN)
                CHECK(bubbleMicroUNetForwardV4(&prod, &arena, inBuf, o1, nullptr, nullptr, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
                      "prod 1T warmup failed");
#endif
                const double p1Start = nowMs();
                CHECK(bubbleMicroUNetForwardV4(&prod, &arena, inBuf, o1, nullptr, nullptr, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
                      "prod 1T bench failed");
                const double p1Ms = nowMs() - p1Start;

                bubbleMicroUNetSetThreadCount(4);
#if !defined(MA_BUBBLE_HAS_ASAN)
                CHECK(bubbleMicroUNetForwardV4(&prod, &arena, inBuf, o4, nullptr, nullptr, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
                      "prod 4T warmup failed");
#endif
                const double p4Start = nowMs();
                CHECK(bubbleMicroUNetForwardV4(&prod, &arena, inBuf, o4, nullptr, nullptr, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
                      "prod 4T bench failed");
                const double p4Ms = nowMs() - p4Start;

                CHECK(memcmp(o1, o4, nPix * sizeof(float)) == 0, "production .mabm 1T vs 4T must be 0-LSB identical");
                printf("  [TIER-BENCH] %s (S=%d, bytes=%ld, W=%u): 1T=%.2f ms, 4T=%.2f ms\n",
                       prodLabels[pi], S, fsz, prod.weightCount, p1Ms, p4Ms);
                free(inBuf);
                free(o1);
                free(o4);
                bubbleMicroUNetArenaFree(&arena);
                bubbleMicroUNetModelFree(&prod);
            }
            free(raw);
        }
        fclose(fp);
    }

    bubbleMicroUNetSetThreadCount(1);
    return true;
}

// 73. (v5-1) v5-Unified (S=384), v5-Unified-Wide (S=384), & v5-Fast (S=320) W8A8 determinism & C++ bench
static bool testV5Arch5UnifiedS384AndFastS320DeterminismAndBench() {
    struct V5Spec {
        const char* name;
        uint16_t S, c0, c1, c2, c3, cb, nBot, cr, outCh, inCh, dAttn, heads;
    };
    const V5Spec specs[3] = {
        {"v5-Unified-S384", 384u, 20u, 36u, 80u, 176u, 400u, 4u, 24u, 3u, 5u, 96u, 4u},
        {"v5-Unified-Wide-S384", 384u, 24u, 40u, 92u, 208u, 480u, 4u, 24u, 3u, 5u, 96u, 4u},
        {"v5-Fast-S320", 320u, 20u, 32u, 72u, 160u, 400u, 4u, 20u, 3u, 5u, 96u, 4u},
    };

    for (int32_t si = 0; si < 3; ++si) {
        const V5Spec& sp = specs[si];
        uint8_t* raw = nullptr;
        size_t rawSize = 0u;
        CHECK(buildSyntheticArch5Mabm(sp.S, sp.c0, sp.c1, sp.c2, sp.c3, sp.cb,
                                      sp.nBot, sp.cr, sp.outCh, sp.inCh, sp.dAttn, sp.heads, 2u,
                                      &raw, &rawSize),
              "%s buildSyntheticArch5Mabm failed", sp.name);

        BubbleMicroUNetModelC model;
        bubbleMicroUNetModelInit(&model);
        CHECK(bubbleMicroUNetModelLoad(&model, raw, rawSize) == BUBBLE_STATUS_OK && model.loaded == 1u,
              "%s load failed", sp.name);
        free(raw);

        BubbleMicroUNetArenaC arena;
        bubbleMicroUNetArenaInit(&arena);
        CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK &&
                  arena.stripQ8Buf != nullptr && arena.stripQ8Scale != nullptr && arena.stripQ8NonFinite != nullptr,
              "%s arena ensure failed", sp.name);

        TestImage img;
        CHECK(img.init(static_cast<int32_t>(sp.S), static_cast<int32_t>(sp.S), 232), "%s img init failed", sp.name);
        const int32_t mid = static_cast<int32_t>(sp.S) / 2;
        img.ellipse(mid, mid, mid / 2, mid / 2 - 8, 12, 0);
        img.ellipse(mid, mid, mid / 2 - 5, mid / 2 - 13, 252, 0);
        img.drawText(mid, mid, 3, 3, 10, 18);

        const size_t nPix = static_cast<size_t>(sp.S) * static_cast<size_t>(sp.S);
        float* in5 = static_cast<float*>(malloc(5u * nPix * sizeof(float)));
        float* s1 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* r1 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* n1 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* s4 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* r4 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* n4 = static_cast<float*>(malloc(nPix * sizeof(float)));
        CHECK(in5 && s1 && r1 && n1 && s4 && r4 && n4, "%s io alloc failed", sp.name);

        CHECK(bubbleBuildMicroUNetInputRgbaV4(
                  img.rgba, img.stride, static_cast<int32_t>(sp.S), 5,
                  static_cast<float>(mid), static_cast<float>(mid), 0u, in5) == BUBBLE_STATUS_OK,
              "%s input build failed", sp.name);

        bubbleMicroUNetSetThreadCount(1);
        CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s1, r1, n1, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "%s 1T warmup failed", sp.name);
        const double t1Start = nowMs();
        CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s1, r1, n1, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "%s 1T forward failed", sp.name);
        const double t1Ms = nowMs() - t1Start;

        bubbleMicroUNetSetThreadCount(4);
        CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s4, r4, n4, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "%s 4T warmup failed", sp.name);
        const double t4Start = nowMs();
        CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s4, r4, n4, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "%s 4T forward failed", sp.name);
        const double t4Ms = nowMs() - t4Start;

        CHECK(memcmp(s1, s4, nPix * sizeof(float)) == 0 &&
                  memcmp(r1, r4, nPix * sizeof(float)) == 0 &&
                  memcmp(n1, n4, nPix * sizeof(float)) == 0,
              "%s 1T vs 4T output must be 0-LSB identical", sp.name);

        for (size_t i = 0u; i < nPix; ++i) {
            CHECK(isfinite(s1[i]) && s1[i] >= 0.0f && s1[i] <= 1.0f &&
                      isfinite(r1[i]) && r1[i] >= 0.0f && r1[i] <= 1.0f &&
                      isfinite(n1[i]) && n1[i] >= 0.0f && n1[i] <= 1.0f,
                  "%s non-finite/out-of-range output at %zu", sp.name, i);
        }

        const size_t ramBytes = bubbleMicroUNetModelResidentWeightBytes(&model);
        printf("  [V5-BENCH] %s (S=%u, file=%zu B, W=%u, RAM=%zu B): 1T=%.2f ms, 4T=%.2f ms\n",
               sp.name, sp.S, rawSize, model.weightCount, ramBytes, t1Ms, t4Ms);

        // Verify full-model qNaN pass-through on first spec.
        if (si == 0) {
            bubbleMicroUNetSetThreadCount(1);
            in5[0] = NAN;
            CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s1, r1, n1, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
                  "%s qNaN forward failed", sp.name);
            bool foundNan = false;
            for (size_t i = 0u; i < nPix; ++i) {
                if (isnan(s1[i])) {
                    foundNan = true;
                    break;
                }
            }
            CHECK(foundNan, "%s non-finite input must propagate qNaN through arch=5 W8A8 forward", sp.name);
        }

        free(in5);
        free(s1);
        free(r1);
        free(n1);
        free(s4);
        free(r4);
        free(n4);
        bubbleMicroUNetArenaFree(&arena);
        bubbleMicroUNetModelFree(&model);
    }

    bubbleMicroUNetSetThreadCount(1);
    return true;
}

// 71. M2-P1-Quality: 50-round large-image mid-flight cancel + immediate re-entry
//     zero-leak & stable arena capacity probe across Stage-1, MicroUNet v4, and Guided Filter.
static bool testM2Arena50RoundCancelReentryZeroLeak() {
    struct LocalCancelCtx {
        int32_t calls;
        int32_t triggerAt;
    };
    auto cancelFn = [](void* ctx) -> bool {
        LocalCancelCtx* c = static_cast<LocalCancelCtx*>(ctx);
        ++c->calls;
        return c->calls >= c->triggerAt;
    };

    const int32_t pageW = 1200, pageH = 1600;
    TestImage page;
    CHECK(page.init(pageW, pageH, 185), "M2-50R page init failed");
    page.ellipse(350, 420, 120, 140, 12, 0);
    page.ellipse(350, 420, 114, 134, 252, 0);
    page.drawText(350, 420, 4, 4, 14, 14, 14, 7, 7);
    page.ellipse(860, 1100, 130, 150, 12, 0);
    page.ellipse(860, 1100, 124, 144, 252, 0);
    page.drawText(860, 1100, 4, 4, 14, 14, 14, 7, 7);

    // Build compact synthetic arch=4 model (S=256, W8A32, TinyMHSA) for fast 50-round cancel+reentry.
    uint8_t* rawModel = nullptr;
    size_t rawSize = 0u;
    CHECK(buildSyntheticArch4Mabm(256u, 8u, 12u, 16u, 24u, 32u, 2u, 8u, 3u, 5u, 16u, 2u, 1u, &rawModel, &rawSize),
          "M2-50R synthetic arch4 build failed");
    BubbleMicroUNetModelC model;
    bubbleMicroUNetModelInit(&model);
    CHECK(bubbleMicroUNetModelLoad(&model, rawModel, rawSize) == BUBBLE_STATUS_OK, "M2-50R model load failed");
    free(rawModel);

    BubbleMicroUNetArenaC arena;
    bubbleMicroUNetArenaInit(&arena);
    CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK, "M2-50R arena ensure failed");

    const int32_t S = 256;
    const size_t n256 = static_cast<size_t>(S) * static_cast<size_t>(S);
    float* in5 = static_cast<float*>(malloc(5u * n256 * sizeof(float)));
    float* baseS = static_cast<float*>(malloc(n256 * sizeof(float)));
    float* baseR = static_cast<float*>(malloc(n256 * sizeof(float)));
    float* baseN = static_cast<float*>(malloc(n256 * sizeof(float)));
    float* curS = static_cast<float*>(malloc(n256 * sizeof(float)));
    float* curR = static_cast<float*>(malloc(n256 * sizeof(float)));
    float* curN = static_cast<float*>(malloc(n256 * sizeof(float)));

    const int32_t gfW = 320, gfH = 320;
    const size_t gfN = static_cast<size_t>(gfW) * static_cast<size_t>(gfH);
    float* gfGuide = static_cast<float*>(malloc(gfN * sizeof(float)));
    float* gfProb = static_cast<float*>(malloc(gfN * sizeof(float)));
    uint8_t* baseGf = static_cast<uint8_t*>(malloc(gfN));
    uint8_t* curGf = static_cast<uint8_t*>(malloc(gfN));
    CHECK(in5 && baseS && baseR && baseN && curS && curR && curN && gfGuide && gfProb && baseGf && curGf,
          "M2-50R buf alloc failed");

    for (size_t i = 0u; i < 5u * n256; ++i) in5[i] = static_cast<float>((i * 29u) & 255u) / 255.0f;
    for (int32_t y = 0; y < gfH; ++y) {
        for (int32_t x = 0; x < gfW; ++x) {
            const size_t i = static_cast<size_t>(y) * static_cast<size_t>(gfW) + static_cast<size_t>(x);
            const double d = hypot(static_cast<double>(x - 160), static_cast<double>(y - 160));
            gfGuide[i] = (d < 100.0) ? 0.98f : 0.45f;
            gfProb[i] = (d < 104.0) ? 0.92f : 0.05f;
        }
    }

    const BubbleDetectConfigC dCfg = bubbleDetectConfigDefault();
    BubbleCandidateC baseCands[32] = {};
    BubbleCandidateC curCands[32] = {};
    int32_t baseCandCount = 0;
    int32_t curCandCount = 0;

    auto candidatesEqual = [](const BubbleCandidateC* a, const BubbleCandidateC* b, int32_t n) -> bool {
        for (int32_t i = 0; i < n; ++i) {
            if (a[i].x != b[i].x || a[i].y != b[i].y || a[i].w != b[i].w ||
                a[i].h != b[i].h || a[i].score != b[i].score || a[i].kind != b[i].kind) {
                return false;
            }
        }
        return true;
    };

    // Warmup full pass across Stage-1, MicroUNet v4, and Guided Filter before recording baseline bytes.
    bubbleMicroUNetSetThreadCount(1);
    CHECK(detectBubblesRgba(page.rgba, pageW, pageH, page.stride, static_cast<float>(pageW), static_cast<float>(pageH),
                            &dCfg, baseCands, 32, &baseCandCount, nullptr, nullptr) == BUBBLE_STATUS_OK &&
              baseCandCount >= 2,
          "M2-50R warmup Stage-1 failed (count=%d)", baseCandCount);
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, baseS, baseR, baseN, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "M2-50R warmup forward failed");
    CHECK(guidedFilterSnapMaskToNativeCrop(gfGuide, gfProb, gfW, gfH, 4, 1.0e-3f, baseGf, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "M2-50R warmup guided filter failed");

    const size_t initSkipCap = arena.skipCap;
    const size_t initWorkACap = arena.workACap;
    const size_t initWorkBCap = arena.workBCap;
    const size_t initUpCap = arena.upCap;
    const size_t initDwCap = arena.dwCap;
    const size_t initQkvCap = arena.mhsaQkvCap;
    const size_t initStripCap = arena.stripCap;

    fflush(stdout);
    const size_t warmupBytes = queryBubbleAllocatedBytes();
    size_t peakAfter5 = warmupBytes;
    bool ok = true;

    for (int32_t round = 0; round < 50; ++round) {
        // 1. Mid-flight cancel Stage-1 -> immediate re-entry.
        LocalCancelCtx c1{0, 1 + (round % 9)};
        const BubbleStatusC s1c = detectBubblesRgba(
            page.rgba, pageW, pageH, page.stride, static_cast<float>(pageW), static_cast<float>(pageH),
            &dCfg, curCands, 32, &curCandCount, cancelFn, &c1);
        if (s1c != BUBBLE_STATUS_CANCELED) {
            fprintf(stderr, "  [FAIL] M2-50R round %d Stage-1 cancel got %d\n", round, static_cast<int>(s1c));
            ok = false;
            break;
        }
        const BubbleStatusC s1ok = detectBubblesRgba(
            page.rgba, pageW, pageH, page.stride, static_cast<float>(pageW), static_cast<float>(pageH),
            &dCfg, curCands, 32, &curCandCount, nullptr, nullptr);
        if (s1ok != BUBBLE_STATUS_OK || curCandCount != baseCandCount ||
            !candidatesEqual(curCands, baseCands, baseCandCount)) {
            fprintf(stderr, "  [FAIL] M2-50R round %d Stage-1 reentry mismatch\n", round);
            ok = false;
            break;
        }

        // 2. Mid-flight cancel MicroUNet v4 -> immediate re-entry.
        LocalCancelCtx c2{0, 1 + (round % 13)};
        const BubbleStatusC s2c = bubbleMicroUNetForwardV4(
            &model, &arena, in5, curS, curR, curN, cancelFn, &c2, nullptr, 0);
        if (s2c != BUBBLE_STATUS_CANCELED) {
            fprintf(stderr, "  [FAIL] M2-50R round %d MicroUNet cancel got %d\n", round, static_cast<int>(s2c));
            ok = false;
            break;
        }
        const BubbleStatusC s2ok = bubbleMicroUNetForwardV4(
            &model, &arena, in5, curS, curR, curN, nullptr, nullptr, nullptr, 0);
        if (s2ok != BUBBLE_STATUS_OK ||
            memcmp(curS, baseS, n256 * sizeof(float)) != 0 ||
            memcmp(curR, baseR, n256 * sizeof(float)) != 0 ||
            memcmp(curN, baseN, n256 * sizeof(float)) != 0) {
            fprintf(stderr, "  [FAIL] M2-50R round %d MicroUNet reentry mismatch\n", round);
            ok = false;
            break;
        }

        // 3. Mid-flight cancel Guided Filter -> immediate re-entry.
        LocalCancelCtx c3{0, 1 + (round % 5)};
        const BubbleStatusC s3c = guidedFilterSnapMaskToNativeCrop(
            gfGuide, gfProb, gfW, gfH, 4, 1.0e-3f, curGf, cancelFn, &c3);
        if (s3c != BUBBLE_STATUS_CANCELED) {
            fprintf(stderr, "  [FAIL] M2-50R round %d GuidedFilter cancel got %d\n", round, static_cast<int>(s3c));
            ok = false;
            break;
        }
        const BubbleStatusC s3ok = guidedFilterSnapMaskToNativeCrop(
            gfGuide, gfProb, gfW, gfH, 4, 1.0e-3f, curGf, nullptr, nullptr);
        if (s3ok != BUBBLE_STATUS_OK || memcmp(curGf, baseGf, gfN) != 0) {
            fprintf(stderr, "  [FAIL] M2-50R round %d GuidedFilter reentry mismatch\n", round);
            ok = false;
            break;
        }

        // Arena capacities must remain strictly constant across all 50 rounds.
        if (arena.skipCap != initSkipCap || arena.workACap != initWorkACap ||
            arena.workBCap != initWorkBCap || arena.upCap != initUpCap ||
            arena.dwCap != initDwCap || arena.mhsaQkvCap != initQkvCap ||
            arena.stripCap != initStripCap) {
            fprintf(stderr, "  [FAIL] M2-50R round %d arena capacity drifted\n", round);
            ok = false;
            break;
        }

        const size_t liveNow = queryBubbleAllocatedBytes();
        if (round >= 5 && liveNow > peakAfter5) peakAfter5 = liveNow;
    }

    const size_t endBytes = queryBubbleAllocatedBytes();
    if (endBytes != warmupBytes || peakAfter5 != warmupBytes) {
        fprintf(stderr, "  [FAIL] M2-50R leak/growth detected: warmup=%zu end=%zu peak5..50=%zu\n",
                warmupBytes, endBytes, peakAfter5);
        ok = false;
    }
    printf("  [M2-50R] 50-round cancel+reentry zero-leak: warmup=%zu B end=%zu B peak5..50=%zu B delta=%lld B\n",
           warmupBytes, endBytes, peakAfter5,
           static_cast<long long>(endBytes) - static_cast<long long>(warmupBytes));

    free(in5);
    free(baseS);
    free(baseR);
    free(baseN);
    free(curS);
    free(curR);
    free(curN);
    free(gfGuide);
    free(gfProb);
    free(baseGf);
    free(curGf);
    bubbleMicroUNetArenaFree(&arena);
    bubbleMicroUNetModelFree(&model);
    return ok;
}

// 64. (v4.5.2 4-P1-2) Concurrent pthread pool shutdown + re-entrant single-threaded fallback
//     + idempotent second shutdown (MUST run last in main() since shutdown permanently retires pool).
static bool testV452PthreadPoolConcurrentShutdownReentrantSerialAndIdempotent() {
#if !defined(BUBBLE_ENABLE_PTHREAD_POOL)
    bubbleMicroUNetShutdownThreadPool();
    bubbleMicroUNetShutdownThreadPool();
    return true;
#else
    uint8_t* raw = nullptr;
    size_t rawSize = 0u;
    CHECK(buildSyntheticArch4Mabm(256, 8, 12, 16, 24, 32, 1, 12, 1, 5, 16, 4, 0, &raw, &rawSize),
          "build tiny arch=4 failed");

    BubbleMicroUNetModelC model;
    bubbleMicroUNetModelInit(&model);
    CHECK(bubbleMicroUNetModelLoad(&model, raw, rawSize) == BUBBLE_STATUS_OK, "load tiny arch=4 failed");
    free(raw);

    BubbleMicroUNetArenaC arena;
    bubbleMicroUNetArenaInit(&arena);
    CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK, "arena ensure failed");

    TestImage img;
    CHECK(img.init(256, 256, 240), "256x256 test img init failed");
    img.ellipse(128, 128, 60, 48, 15, 0);
    img.ellipse(128, 128, 55, 43, 250, 0);

    const size_t nPix = 256u * 256u;
    float* in5 = static_cast<float*>(malloc(5u * nPix * sizeof(float)));
    float* refOut = static_cast<float*>(malloc(nPix * sizeof(float)));
    float* checkOut = static_cast<float*>(malloc(nPix * sizeof(float)));
    CHECK(in5 && refOut && checkOut, "alloc failed");
    CHECK(bubbleBuildMicroUNetInputRgbaV4(img.rgba, img.stride, 256, 5, 128.0f, 128.0f, 0u, in5) == BUBBLE_STATUS_OK,
          "build 5-ch input failed");

    // 1T reference output.
    bubbleMicroUNetSetThreadCount(1);
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, refOut, nullptr, nullptr, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "1T reference forward failed");

    // Warm up 4T worker pool.
    bubbleMicroUNetSetThreadCount(4);
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, checkOut, nullptr, nullptr, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "4T warmup forward failed");
    CHECK(memcmp(refOut, checkOut, nPix * sizeof(float)) == 0, "4T warmup must match 1T 0-LSB");

    // Race 2 concurrent callers running forward passes against bubbleMicroUNetShutdownThreadPool().
    int32_t startedCount = 0;
    PoolShutdownWorkerCtx wCtx[2] = {
        {&model, in5, refOut, nPix, 5, &startedCount, 0},
        {&model, in5, refOut, nPix, 5, &startedCount, 0},
    };
    pthread_t threads[2];
    CHECK(pthread_create(&threads[0], nullptr, &poolShutdownTestThread, &wCtx[0]) == 0, "create thread 0 failed");
    CHECK(pthread_create(&threads[1], nullptr, &poolShutdownTestThread, &wCtx[1]) == 0, "create thread 1 failed");

    // Wait until at least one caller has started executing before invoking shutdown.
    while (__atomic_load_n(&startedCount, __ATOMIC_ACQUIRE) < 1) {
        struct timespec ts = {0, 500000L};  // 0.5ms
        nanosleep(&ts, nullptr);
    }
    bubbleMicroUNetShutdownThreadPool();

    CHECK(pthread_join(threads[0], nullptr) == 0, "join thread 0 failed");
    CHECK(pthread_join(threads[1], nullptr) == 0, "join thread 1 failed");
    CHECK(wCtx[0].failed == 0 && wCtx[1].failed == 0,
          "concurrent callers must complete with 0-LSB parity across pool shutdown");

    // Post-shutdown re-entrant call with 4T requested must transparently fall back to serial execution.
    memset(checkOut, 0, nPix * sizeof(float));
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, checkOut, nullptr, nullptr, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "post-shutdown re-entrant serial fallback failed");
    CHECK(memcmp(refOut, checkOut, nPix * sizeof(float)) == 0,
          "post-shutdown serial fallback must match 1T reference 0-LSB");

    // Idempotent second shutdown must not double-join, hang, or corrupt state.
    bubbleMicroUNetShutdownThreadPool();
    memset(checkOut, 0, nPix * sizeof(float));
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, checkOut, nullptr, nullptr, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "post-second-shutdown forward failed");
    CHECK(memcmp(refOut, checkOut, nPix * sizeof(float)) == 0,
          "post-second-shutdown forward must match 1T reference 0-LSB");

    free(in5);
    free(refOut);
    free(checkOut);
    bubbleMicroUNetArenaFree(&arena);
    bubbleMicroUNetModelFree(&model);
    return true;
#endif
}

}  // namespace

void runBubbleThreadpoolArenaSuite() {
    runTest("cooperative_cancellation", testCooperativeCancellation);
    runTest("mabm_safety_validation_and_epoch_cancel", testMabmSafetyValidationAndEpochCancel);
    runTest("arena_repeated_init_forward_free_zero_leaks", testArenaRepeatedInitForwardFreeZeroLeaks);
    runTest("v443_arch3_dynamic_header_load_validation", testV443Arch3DynamicHeaderLoadValidation);
    runTest("v443_pthread_pool_zero_lsb_determinism_and_benchmark", testV443PthreadPoolZeroLsbDeterminismAndBenchmark);
    runTest("v443_arch3_odd_nbot_large_c2_arena_workb_no_overflow", testV443Arch3OddNbotLargeC2ArenaWorkBNoOverflow);
    runTest("wave_a1_dual_tier_web_fast_and_app_pro_smoke_and_bench", testWaveA1DualTierWebFastAndAppProSmokeAndBench);
    runTest("v5_arch5_unified_s384_and_fast_s320_determinism_and_bench", testV5Arch5UnifiedS384AndFastS320DeterminismAndBench);
    runTest("m2_arena_50round_cancel_reentry_zero_leak", testM2Arena50RoundCancelReentryZeroLeak);
    // MUST remain last: shuts down process-global pthread pool permanently.
    runTest("v452_pthread_pool_concurrent_shutdown_reentrant_serial_and_idempotent", testV452PthreadPoolConcurrentShutdownReentrantSerialAndIdempotent);
}

}  // namespace bubble_host_test
