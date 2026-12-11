/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

/*
 * libFuzzer + ASan + UBSan harness for `bubble_detector_core.cpp`.
 * Build example:
 *   clang++ -std=c++17 -O1 -g -fsanitize=fuzzer,address,undefined \
 *     -Iandroid/app/src/main/jni \
 *     android/app/src/main/jni/bubble_detector_core.cpp \
 *     android/app/src/main/jni/tests/fuzz_bubble_detector.cpp \
 *     -o /tmp/fuzz_bubble_detector -lm
 */

#include "bubble_detector_core.h"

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

    return 0;
}
