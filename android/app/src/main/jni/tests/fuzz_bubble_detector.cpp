/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

/*
 * libFuzzer + ASan + UBSan harness for `bubble_detector_core.cpp` and `bubble_micro_unet_core.cpp`.
 * Build example:
 *   clang++ -std=c++17 -O1 -g -fsanitize=fuzzer,address,undefined \
 *     -Iandroid/app/src/main/jni \
 *     android/app/src/main/jni/bubble_detector_core.cpp \
 *     android/app/src/main/jni/bubble_micro_unet_core.cpp \
 *     android/app/src/main/jni/tests/fuzz_bubble_detector.cpp \
 *     -o /tmp/fuzz_bubble_detector -lm
 */

#include "bubble_detector_core.h"
#include "bubble_micro_unet_core.h"

#include <cmath>
#include <cstddef>
#include <cstdint>
#include <cstdlib>
#include <cstring>
#include <vector>

namespace {

struct ByteCursor {
    const uint8_t* data;
    size_t size;
    size_t pos;

    uint8_t u8() {
        if (pos >= size) return 0u;
        return data[pos++];
    }

    uint16_t u16() {
        uint16_t lo = u8();
        uint16_t hi = u8();
        return static_cast<uint16_t>(lo | (hi << 8));
    }

    int32_t i32() {
        uint32_t v = 0;
        for (int i = 0; i < 4; ++i) {
            v |= static_cast<uint32_t>(u8()) << (i * 8);
        }
        int32_t out = 0;
        std::memcpy(&out, &v, sizeof(out));
        return out;
    }

    float f32() {
        uint32_t v = 0;
        for (int i = 0; i < 4; ++i) {
            v |= static_cast<uint32_t>(u8()) << (i * 8);
        }
        float out = 0.0f;
        std::memcpy(&out, &v, sizeof(out));
        return out;
    }
};

struct CancelBudget {
    int32_t remaining;
};

bool cancelAfterBudget(void* ctx) {
    auto* b = static_cast<CancelBudget*>(ctx);
    if (!b || b->remaining < 0) return false;
    if (b->remaining == 0) return true;
    --b->remaining;
    return false;
}

void assertValidCandidate(const BubbleCandidateC& c) {
    if (!std::isfinite(c.x) || !std::isfinite(c.y) ||
        !std::isfinite(c.w) || !std::isfinite(c.h) ||
        !std::isfinite(c.score)) {
        std::abort();
    }
    if (c.w <= 0.0f || c.h <= 0.0f) {
        std::abort();
    }
}

int32_t pickDimension(uint16_t raw, uint8_t mode) {
    switch (mode & 0x07u) {
        case 0:
            return 0;
        case 1:
            return 1;
        case 2:
            return -1;
        case 3:
            // Odd small dimension (3..65)
            return static_cast<int32_t>((raw % 32u) * 2u + 3u);
        case 4:
            // Narrow or wide edge up to 1024
            return static_cast<int32_t>((raw % 1024u) + 1u);
        default:
            return static_cast<int32_t>((raw % 192u) + 1u);
    }
}

}  // namespace

extern "C" int LLVMFuzzerTestOneInput(const uint8_t* data, size_t size) {
    if (!data || size < 16 || size > (2u << 20)) {
        return 0;
    }

    ByteCursor cur{data, size, 0};
    const uint8_t geomMode = cur.u8();
    const uint8_t strideMode = cur.u8();
    const uint8_t flags = cur.u8();
    const uint8_t cancelMode = cur.u8();

    int32_t width = pickDimension(cur.u16(), geomMode);
    int32_t height = pickDimension(cur.u16(), geomMode >> 3);

    // Keep total pixel budget bounded (<= 65536 pixels, while allowing up to 1024 on either axis)
    // to sustain high fuzzing throughput under ASan/UBSan.
    constexpr int64_t kMaxFuzzPixels = 65536;
    if (width > 1024) width = 1024;
    if (height > 1024) height = 1024;
    if (width > 0 && height > 0 &&
        static_cast<int64_t>(width) * static_cast<int64_t>(height) > kMaxFuzzPixels) {
        if ((geomMode & 0x40u) != 0u) {
            height = static_cast<int32_t>(kMaxFuzzPixels / width);
            if (height < 1) height = 1;
        } else {
            width = static_cast<int32_t>(kMaxFuzzPixels / height);
            if (width < 1) width = 1;
        }

    }

    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    const uint16_t rawWorkSide = cur.u16();
    cfg.maxWorkingSide = (flags & 0x01u) ? static_cast<int32_t>(rawWorkSide % 320u) : 0;
    cfg.maxCandidates = static_cast<int32_t>(cur.u8() % 64u);
    cfg.scoreThreshold = (flags & 0x02u) ? cur.f32() : (static_cast<float>(cur.u8()) / 255.0f);
    cfg.readingDirection = cur.u8() % 4u;  // Includes invalid enum value 3.
    cfg.allowSilent = (flags >> 2) & 1u;
    cfg.invertLuma = (flags >> 3) & 1u;
    cfg.enableBanding = (flags >> 4) & 1u;

    if ((flags & 0x20u) != 0u) {
        cfg.roiX = static_cast<int32_t>(cur.u16()) - 32;
        cfg.roiY = static_cast<int32_t>(cur.u16()) - 32;
        cfg.roiW = static_cast<int32_t>(cur.u16()) - 16;
        cfg.roiH = static_cast<int32_t>(cur.u16()) - 16;
    }

    const float logicalW = (flags & 0x40u) ? cur.f32() : static_cast<float>(width > 0 ? width : 100);
    const float logicalH = (flags & 0x40u) ? cur.f32() : static_cast<float>(height > 0 ? height : 100);
    const float tapX = (flags & 0x80u) ? cur.f32() : static_cast<float>(cur.u16() % 1024u);
    const float tapY = (flags & 0x80u) ? cur.f32() : static_cast<float>(cur.u16() % 1024u);

    // 1. Exercise band planner and local window calculator directly.
    BubbleBandC bands[BUBBLE_MAX_BANDS];
    const int32_t planned = planBubbleBands(width, height, bands, BUBBLE_MAX_BANDS);
    if (planned > BUBBLE_MAX_BANDS || planned < 0) {
        std::abort();
    }
    (void)planBubbleBands(width, height, nullptr, 0);

    BubbleLocalConfigC localCfg = bubbleLocalConfigDefault();
    localCfg.maxWorkingSide = (cfg.maxWorkingSide > 0) ? cfg.maxWorkingSide : 192;
    localCfg.minRadius = static_cast<int32_t>(cur.u8()) - 16;
    localCfg.maxRadius = static_cast<int32_t>(cur.u16() % 512u) - 16;
    localCfg.radiusRatio = static_cast<float>(cur.u8()) / 255.0f;
    localCfg.scoreThreshold = cfg.scoreThreshold;
    localCfg.readingDirection = cfg.readingDirection;
    localCfg.allowSilent = cfg.allowSilent;
    localCfg.allowFallback = cur.u8() & 1u;
    localCfg.invertLuma = cfg.invertLuma;

    (void)computeLocalBubbleBounds(
        tapX, tapY, width, height,
        localCfg.minRadius, localCfg.maxRadius, localCfg.radiusRatio);

    // 2. Test invalid-arg defense paths (width/height <= 0 or stride < width * 4).
    const bool injectBadStride = (strideMode & 0x07u) == 0u;
    const bool injectNullPtr = (strideMode & 0x0Fu) == 1u;
    const int32_t minStride = (width > 0) ? (width * 4) : 0;
    int32_t strideBytes = 0;
    if (injectBadStride) {
        // Deliberately smaller than width * 4 (including negative or zero).
        strideBytes = minStride - static_cast<int32_t>((strideMode >> 3) + 1);
    } else {
        const int32_t extraPad = static_cast<int32_t>((strideMode >> 3) * 3u);  // Covers unaligned + aligned padding.
        strideBytes = minStride + extraPad;
    }

    BubbleCandidateC outCandidates[256];
    int32_t outCount = -1;
    BubbleCandidateC localCandidate{};

    if (injectNullPtr || width <= 0 || height <= 0 || strideBytes < minStride) {
        uint8_t dummy[16]{};
        const uint8_t* ptr = injectNullPtr ? nullptr : dummy;
        const BubbleStatusC st1 = detectBubblesRgba(
            ptr, width, height, strideBytes, logicalW, logicalH,
            &cfg, outCandidates, 256, &outCount, nullptr, nullptr);
        if (st1 != BUBBLE_STATUS_INVALID_ARG) {
            std::abort();
        }
        const BubbleStatusC st2 = detectLocalBubbleRgba(
            ptr, width, height, strideBytes, logicalW, logicalH,
            tapX, tapY, &localCfg, &localCandidate, nullptr, nullptr);
        if (st2 != BUBBLE_STATUS_INVALID_ARG) {
            std::abort();
        }
        return 0;
    }

    // 3. Allocate exact RGBA buffer with stride padding filled with poison byte 0xA5.
    const size_t totalBytes = static_cast<size_t>(strideBytes) * static_cast<size_t>(height);
    std::vector<uint8_t> rgba(totalBytes, 0xA5u);

    const uint8_t* payload = data + cur.pos;
    const size_t payloadLen = size - cur.pos;
    const bool grayMode = (strideMode & 0x80u) != 0u;
    size_t pIdx = 0;
    for (int32_t y = 0; y < height; ++y) {
        uint8_t* row = rgba.data() + static_cast<size_t>(y) * static_cast<size_t>(strideBytes);
        for (int32_t x = 0; x < width; ++x) {
            uint8_t* px = row + static_cast<size_t>(x) * 4u;
            if (payloadLen == 0) {
                px[0] = px[1] = px[2] = 240u;
                px[3] = 255u;
            } else if (grayMode) {
                const uint8_t v = payload[pIdx++ % payloadLen];
                px[0] = v;
                px[1] = v;
                px[2] = v;
                px[3] = 255u;
            } else {
                const uint8_t r = payload[pIdx++ % payloadLen];
                const uint8_t g = payload[pIdx++ % payloadLen];
                const uint8_t b = payload[pIdx++ % payloadLen];
                const uint8_t a = payload[pIdx++ % payloadLen];
                // Keep premultiplied RGBA invariant: R,G,B <= A.
                px[0] = r > a ? a : r;
                px[1] = g > a ? a : g;
                px[2] = b > a ? a : b;
                px[3] = a;
            }
        }

    }

    CancelBudget budget{(cancelMode & 0x03u) == 0u ? static_cast<int32_t>(cancelMode >> 2) : -1};
    BubbleCancelFn cancelFn = (budget.remaining >= 0) ? cancelAfterBudget : nullptr;

    // 4. Full-page / ROI / banded detection.
    const int32_t capacity = (cancelMode & 0x80u) ? 0 : 256;
    const BubbleStatusC fullSt = detectBubblesRgba(
        rgba.data(), width, height, strideBytes, logicalW, logicalH,
        &cfg, capacity > 0 ? outCandidates : nullptr, capacity, &outCount,
        cancelFn, &budget);
    if (fullSt == BUBBLE_STATUS_OK) {
        if (outCount < 0 || outCount > capacity) {
            std::abort();
        }
        for (int32_t i = 0; i < outCount; ++i) {
            assertValidCandidate(outCandidates[i]);
        }
        if (outCount > 1) {
            const int32_t deduped = dedupeBubblesC(outCandidates, outCount);
            if (deduped < 0 || deduped > outCount) {
                std::abort();
            }
            sortBubblesC(outCandidates, deduped, cfg.readingDirection);
            for (int32_t i = 0; i < deduped; ++i) {
                assertValidCandidate(outCandidates[i]);
            }
        }

    }

    // 5. Local tap detection.
    CancelBudget localBudget{(cancelMode & 0x0Cu) == 0x04u ? static_cast<int32_t>(cancelMode >> 4) : -1};
    BubbleCancelFn localCancelFn = (localBudget.remaining >= 0) ? cancelAfterBudget : nullptr;
    const BubbleStatusC localSt = detectLocalBubbleRgba(
        rgba.data(), width, height, strideBytes, logicalW, logicalH,
        tapX, tapY, &localCfg, &localCandidate, localCancelFn, &localBudget);
    if (localSt == BUBBLE_STATUS_OK) {
        assertValidCandidate(localCandidate);
    }

    // 6. Fuzz .mabm v2 binary loader (raw fuzz stream + synthesized arch=2/3/4 header edge cases).
    {
        BubbleMicroUNetModelC model;
        bubbleMicroUNetModelInit(&model);
        (void)bubbleMicroUNetModelLoad(&model, data, size);
        bubbleMicroUNetModelFree(&model);

        if ((flags & 0x03u) == 0u) {
            // Exercise header parsing with corrupted/fuzzed header + exact length 221,508.
            std::vector<uint8_t> synth(BUBBLE_MABM_FILE_BYTES, 0u);
            const size_t copyLen = size < synth.size() ? size : synth.size();
            std::memcpy(synth.data(), data, copyLen);
            if ((flags & 0x04u) != 0u) {
                synth[0] = 'M';
                synth[1] = 'A';
                synth[2] = 'B';
                synth[3] = 'M';
            }
            (void)bubbleMicroUNetModelLoad(&model, synth.data(), synth.size());
            bubbleMicroUNetModelFree(&model);
        }

        // Fuzz arch=4 parameter calculator & header parser directly (FP16 & W8A32 modes).
        uint32_t fW = 0u, fB = 0u, fSc = 0u;
        size_t fBytes = 0u;
        const uint16_t fc0 = cur.u16();
        const uint16_t fc1 = cur.u16();
        const uint16_t fc2 = cur.u16();
        const uint16_t fc3 = cur.u16();
        const uint16_t fcb = cur.u16();
        const uint16_t fnBot = cur.u16();
        const uint16_t fcr = cur.u16();
        const uint16_t fOutCh = cur.u16();
        const uint16_t fInCh = cur.u16();
        const uint16_t fdAttn = cur.u16();
        const uint16_t fHeads = cur.u16();
        const uint16_t fQuant = cur.u16();
        (void)bubbleComputeArch4ParamCounts(
            fc0, fc1, fc2, fc3, fcb, fnBot, fcr, fOutCh, fInCh, fdAttn, fHeads, fQuant,
            &fW, &fB, &fSc, &fBytes);
        (void)bubbleComputeArch5ParamCounts(
            fc0, fc1, fc2, fc3, fcb, fnBot, fcr, fOutCh, fInCh, fdAttn, fHeads, fQuant,
            &fW, &fB, &fSc, &fBytes);

        if ((flags & 0x03u) == 1u && size >= BUBBLE_MABM_HEADER_BYTES) {
            // Craft a minimal valid-size or mutated arch=4/5 header (c=8..16) to exercise FP16/W8A32/W8A8 unpack paths.
            const bool fuzzArch5 = (flags & 0x40u) != 0u;
            const uint16_t sQ = fuzzArch5 ? ((flags & 0x04u) ? 2u : 1u) : ((flags & 0x04u) ? 1u : 0u);
            const uint16_t sDAttn = (flags & 0x08u) ? 16u : 0u;
            const uint16_t sHeads = (sDAttn > 0u) ? 4u : 0u;
            const uint16_t sOut = static_cast<uint16_t>((geomMode % 3u) + 1u);
            uint32_t a4W = 0u, a4B = 0u, a4S = 0u;
            size_t a4Bytes = 0u;
            const BubbleStatusC paramSt =
                fuzzArch5
                    ? bubbleComputeArch5ParamCounts(8u, 8u, 8u, 8u, 8u, 1u, 8u, sOut, 5u, sDAttn, sHeads, sQ,
                                                    &a4W, &a4B, &a4S, &a4Bytes)
                    : bubbleComputeArch4ParamCounts(8u, 8u, 8u, 8u, 8u, 1u, 8u, sOut, 5u, sDAttn, sHeads, sQ,
                                                    &a4W, &a4B, &a4S, &a4Bytes);
            if (paramSt == BUBBLE_STATUS_OK && a4Bytes <= (256u << 10)) {
                std::vector<uint8_t> a4Buf(a4Bytes, 0u);
                for (size_t i = 64u; i < a4Bytes; ++i) {
                    a4Buf[i] = payloadLen > 0 ? payload[i % payloadLen] : 0u;
                }
                a4Buf[0] = 'M';
                a4Buf[1] = 'A';
                a4Buf[2] = 'B';
                a4Buf[3] = 'M';
                auto put32 = [&](size_t off, uint32_t v) {
                    a4Buf[off + 0] = static_cast<uint8_t>(v & 0xFFu);
                    a4Buf[off + 1] = static_cast<uint8_t>((v >> 8) & 0xFFu);
                    a4Buf[off + 2] = static_cast<uint8_t>((v >> 16) & 0xFFu);
                    a4Buf[off + 3] = static_cast<uint8_t>((v >> 24) & 0xFFu);
                };
                auto put16 = [&](size_t off, uint16_t v) {
                    a4Buf[off + 0] = static_cast<uint8_t>(v & 0xFFu);
                    a4Buf[off + 1] = static_cast<uint8_t>((v >> 8) & 0xFFu);
                };
                static const uint32_t kArch4Sizes[3] = {256u, 320u, 384u};
                put32(4u, 2u);
                put32(8u, fuzzArch5 ? BUBBLE_MABM_ARCH_V5_ID : BUBBLE_MABM_ARCH_V4_ID);
                put32(12u, kArch4Sizes[strideMode % 3u]);
                put32(16u, a4W);
                put32(20u, a4B);
                put16(28u, 8u);
                put16(30u, 8u);
                put16(32u, 8u);
                put16(34u, 8u);
                put16(36u, 8u);
                put16(38u, 1u);
                put16(40u, 8u);
                put16(42u, sOut);
                put16(44u, 5u);
                put16(46u, sDAttn);
                put16(48u, sHeads);
                put16(50u, sQ);
                put32(52u, a4S);
                if ((flags & 0x10u) != 0u) {
                    a4Buf[56u + (geomMode & 7u)] = cur.u8();  // occasionally fuzz reserved bytes
                }
                put32(24u, bubbleComputeCrc32(a4Buf.data() + 64u, a4Bytes - 64u));
                (void)bubbleMicroUNetModelLoad(&model, a4Buf.data(), a4Buf.size());
                bubbleMicroUNetModelFree(&model);
            }
        }
    }

    // 6b. Fuzz v4 ch4 corner-safe geodesic distance map directly on arbitrary luma & coordinates.
    {
        const uint32_t gSide = static_cast<uint32_t>((geomMode % 64u) + 1u);
        const size_t gN = static_cast<size_t>(gSide) * static_cast<size_t>(gSide);
        std::vector<uint8_t> gLuma(gN, 200u);
        std::vector<uint8_t> gDil(gN, 0u);
        std::vector<uint8_t> gClosed(gN, 0u);
        std::vector<float> gDist(gN, 0.0f);
        for (size_t i = 0u; i < gN; ++i) {
            gLuma[i] = payloadLen > 0 ? payload[i % payloadLen] : 200u;
        }
        const int32_t gTapX = static_cast<int32_t>(cur.u16()) - 64;
        const int32_t gTapY = static_cast<int32_t>(cur.u16()) - 64;
        bubbleComputeCornerSafeGeodesicCh4(
            gLuma.data(), gDil.data(), gClosed.data(), gDist.data(), gSide, gTapX, gTapY);
        for (size_t i = 0u; i < gN; ++i) {
            if (!std::isfinite(gDist[i]) || !(gDist[i] > 0.0f) || gDist[i] > 1.0f) {
                std::abort();
            }
        }
    }

    // 7. Fuzz Fast Guided Filter, contour drop shadow, premul alpha cutout, and e-ink pure B&W moat composer.
    {
        // Guard against signed int32 `width * 4` overflow and oversized dimension/pixel budgets.
        uint8_t tinyRgba[4] = {255u, 255u, 255u, 255u};
        const uint8_t tinyAlpha[1] = {128u};
        if (applyStickerAlphaPremulRgba(tinyRgba, 4, tinyAlpha, 0x20000001, 1) != BUBBLE_STATUS_INVALID_ARG ||
            applyStickerAlphaPremulRgba(tinyRgba, 16388, tinyAlpha, 4097, 1) != BUBBLE_STATUS_INVALID_ARG ||
            applyStickerAlphaPremulRgba(tinyRgba, 4096 * 4, tinyAlpha, 4096, 1025) != BUBBLE_STATUS_INVALID_ARG) {
            std::abort();
        }

        const int32_t gfW = width > 128 ? 128 : width;
        const int32_t gfH = height > 128 ? 128 : height;
        const size_t gfN = static_cast<size_t>(gfW) * static_cast<size_t>(gfH);
        std::vector<float> guide(gfN);
        std::vector<float> prob(gfN);
        std::vector<uint8_t> snapped(gfN, 0u);
        for (size_t i = 0u; i < gfN; ++i) {
            const uint8_t b0 = payloadLen > 0 ? payload[i % payloadLen] : 128u;
            const uint8_t b1 = payloadLen > 0 ? payload[(i * 3u + 1u) % payloadLen] : 200u;
            guide[i] = (i == 0u && (flags & 0x08u)) ? NAN : (static_cast<float>(b0) / 255.0f);
            prob[i] = (i == 1u && (flags & 0x10u)) ? INFINITY : (static_cast<float>(b1) / 255.0f);
        }
        const int32_t gfR = static_cast<int32_t>(geomMode % 12u) - 1;  // includes invalid -1
        const float gfEps = (flags & 0x20u) ? 0.0f : (1.0e-4f * static_cast<float>((strideMode & 0x0Fu) + 1u));
        CancelBudget gfBudget{(cancelMode & 0x30u) == 0x10u ? static_cast<int32_t>(cancelMode & 0x0Fu) : -1};
        BubbleCancelFn gfCancelFn = (gfBudget.remaining >= 0) ? cancelAfterBudget : nullptr;
        const BubbleStatusC gfSt = guidedFilterSnapMaskToNativeCrop(
            guide.data(), prob.data(), gfW, gfH, gfR, gfEps, snapped.data(), gfCancelFn, &gfBudget);
        if (gfSt == BUBBLE_STATUS_OK && gfW >= 4 && gfH >= 4) {
            const int32_t sStride = gfW * 4;
            const uint8_t fuzzDark = (flags >> 6) & 1u;
            (void)refineStickerAlphaStage4Dual(
                guide.data(), prob.data(), (flags & 0x02u) ? prob.data() : nullptr,
                snapped.data(), gfW, gfH, fuzzDark, nullptr, nullptr);

            std::vector<uint8_t> shadowOut(static_cast<size_t>(sStride) * static_cast<size_t>(gfH), 0xCCu);
            (void)generateStickerShadowRgba(
                snapped.data(), gfW, gfH, 4, 3, 0.40f, shadowOut.data(), sStride, nullptr, nullptr);

            std::vector<uint8_t> fgOut(static_cast<size_t>(sStride) * static_cast<size_t>(gfH), 200u);
            const BubbleStatusC alphaSt = applyStickerAlphaPremulRgba(
                fgOut.data(), sStride, snapped.data(), gfW, gfH);
            if (alphaSt != BUBBLE_STATUS_OK) {
                std::abort();
            }
            for (size_t i = 0u; i < gfN; ++i) {
                if (snapped[i] == 0u) {
                    const uint8_t* px = fgOut.data() + i * 4u;
                    if (px[0] != 0u || px[1] != 0u || px[2] != 0u || px[3] != 0u) {
                        std::abort();
                    }
                }
            }

            std::vector<uint8_t> einkOut(static_cast<size_t>(sStride) * static_cast<size_t>(gfH), 180u);
            const BubbleStatusC einkSt = composeEinkStickerRgba(
                einkOut.data(), sStride, snapped.data(), gfW, gfH, 3, 2, nullptr, nullptr);
            if (einkSt == BUBBLE_STATUS_OK) {
                for (size_t i = 0u; i < gfN; ++i) {
                    const uint8_t* px = einkOut.data() + i * 4u;
                    const bool ok = (px[3] == 0u && px[0] == 0u && px[1] == 0u && px[2] == 0u) ||
                                    (px[3] == 255u && px[0] == 255u && px[1] == 255u && px[2] == 255u) ||
                                    (px[3] == 255u && px[0] == 0u && px[1] == 0u && px[2] == 0u);
                    if (!ok) std::abort();
                }
            }
        }
    }

    // 8. Fuzz dynamic Stage-3 (256, 320, or 384; dual/tri-head with probNeckWall) & Stage-4 cutout.
    if ((flags & 0x07u) == 0u) {
        static const int32_t kGridSizes[3] = {256, 320, 384};
        const int32_t gSize = kGridSizes[(flags >> 3) % 3u];
        const size_t gN = static_cast<size_t>(gSize) * static_cast<size_t>(gSize);
        std::vector<float> probGrid(gN, 0.0f);
        std::vector<float> rimGrid(gN, 0.0f);
        std::vector<float> neckGrid(gN, 0.0f);
        std::vector<uint8_t> rgbaGrid(gN * 4u, 255u);
        for (size_t i = 0u; i < gN; ++i) {
            const uint8_t b0 = payloadLen > 0 ? payload[i % payloadLen] : 200u;
            const uint8_t b1 = payloadLen > 0 ? payload[(i * 5u + 3u) % payloadLen] : 180u;
            const uint8_t b2 = payloadLen > 0 ? payload[(i * 7u + 1u) % payloadLen] : 120u;
            const uint8_t b3 = payloadLen > 0 ? payload[(i * 11u + 5u) % payloadLen] : 60u;
            probGrid[i] = static_cast<float>(b0) / 255.0f;
            rimGrid[i] = static_cast<float>(b2) / 255.0f;
            neckGrid[i] = static_cast<float>(b3) / 255.0f;
            rgbaGrid[i * 4u + 0u] = b1;
            rgbaGrid[i * 4u + 1u] = b1;
            rgbaGrid[i * 4u + 2u] = b1;
            rgbaGrid[i * 4u + 3u] = 255u;
        }
        const bool useRim = (flags & 0x10u) != 0u;
        const bool useNeck = (flags & 0x20u) != 0u;
        const int32_t vx0 = static_cast<int32_t>(cur.u8() % 32u);
        const int32_t vy0 = static_cast<int32_t>(cur.u8() % 32u);
        const int32_t vx1 = gSize - static_cast<int32_t>(cur.u8() % 32u);
        const int32_t vy1 = gSize - static_cast<int32_t>(cur.u8() % 32u);
        BubbleMaskBoundsC bnd{};
        (void)extractTightBubbleBoundsWithBarrierV4(
            probGrid.data(), useRim ? rimGrid.data() : nullptr,
            useNeck ? neckGrid.data() : nullptr,
            rgbaGrid.data(), gSize * 4, gSize, cfg.invertLuma, 2u,
            tapX, tapY, 0.45f, 3, 1u, vx0, vy0, vx1, vy1,
            probGrid.data(), useRim ? rimGrid.data() : nullptr, &bnd);

        const int32_t cropW = 48;
        const int32_t cropH = 48;
        std::vector<uint8_t> cropGuide(static_cast<size_t>(cropW * cropH) * 4u, 220u);
        std::vector<uint8_t> cropFg(static_cast<size_t>(cropW * cropH) * 4u, 220u);
        std::vector<uint8_t> cropShadow(static_cast<size_t>(cropW * cropH) * 4u, 0u);
        (void)applyGuidedStickerCutoutRgbaDualClipped(
            cropGuide.data(), cropW * 4, cropFg.data(), cropW * 4,
            cropShadow.data(), cropW * 4, cropW, cropH,
            probGrid.data(), useRim ? rimGrid.data() : nullptr, gSize,
            0.0f, 0.0f, static_cast<float>(gSize), static_cast<float>(gSize),
            4, 3, 3, 3, 2, (flags & 0x20u) ? 1u : 0u, (flags & 0x40u) ? 1u : 0u,
            0, 0, cropW, cropH, nullptr, nullptr);
    }

    // 9. Fuzz deterministic 64-bit integer RGBA strip & square-ROI area resamplers.
    {
        const int32_t rDstW = static_cast<int32_t>((cur.u8() % 96u) + 1u);
        const int32_t rDstH = static_cast<int32_t>((cur.u8() % 96u) + 1u);
        const int32_t rDy0 = static_cast<int32_t>(cur.u8() % static_cast<uint32_t>(rDstH));
        const int32_t rDy1 = rDy0 + static_cast<int32_t>((cur.u8() % static_cast<uint32_t>(rDstH - rDy0)) + 1u);
        std::vector<uint8_t> rOut(static_cast<size_t>(rDstW) * static_cast<size_t>(rDy1 - rDy0) * 4u, 0xEEu);
        const int32_t rSrcOff = (flags & 0x01u) ? static_cast<int32_t>(cur.u8() % 16u) : 0;
        const int32_t rFullSrcH = height + rSrcOff;
        (void)bubbleResampleAreaRgbaStrip(
            rgba.data(), width, height, strideBytes, rSrcOff, rFullSrcH,
            rDstW, rDstH, rDy0, rDy1, rOut.data(), rDstW * 4);

        const int32_t sqSize = static_cast<int32_t>((cur.u8() % 64u) + 1u);
        const int32_t sqDy0 = static_cast<int32_t>(cur.u8() % static_cast<uint32_t>(sqSize));
        const int32_t sqDy1 = sqDy0 + static_cast<int32_t>((cur.u8() % static_cast<uint32_t>(sqSize - sqDy0)) + 1u);
        const int32_t sqSpan = static_cast<int32_t>((cur.u16() % 256u) + 1u);
        const int32_t sqRoiX = static_cast<int32_t>(cur.u8()) - 128;
        const int32_t sqRoiY = static_cast<int32_t>(cur.u8()) - 128;
        std::vector<uint8_t> sqOut(static_cast<size_t>(sqSize) * static_cast<size_t>(sqDy1 - sqDy0) * 4u, 0xDDu);
        (void)bubbleResampleAreaRgbaSquareRoi(
            rgba.data(), width, height, strideBytes, rSrcOff,
            sqRoiX, sqRoiY, sqSpan, 0, 0, width, rFullSrcH,
            sqSize, sqDy0, sqDy1, cur.u8(), cur.u8(), cur.u8(),
            sqOut.data(), sqSize * 4);
    }

    return 0;
}
