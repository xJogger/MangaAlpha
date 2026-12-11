/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

/*
 * libFuzzer + ASan + UBSan harness for `spatial_filter_core.cpp` + `color_lut_core.cpp`.
 * Build example:
 *   clang++ -std=c++17 -O1 -g -fsanitize=fuzzer,address,undefined \
 *     -Iandroid/app/src/main/jni \
 *     android/app/src/main/jni/spatial_filter_core.cpp \
 *     android/app/src/main/jni/color_lut_core.cpp \
 *     android/app/src/main/jni/tests/fuzz_spatial_color_filter.cpp \
 *     -o /tmp/fuzz_spatial_color_filter -lm
 */

#include "color_lut_core.h"
#include "spatial_filter_core.h"

#include <cmath>
#include <cstddef>
#include <cstdint>
#include <cstdlib>
#include <cstring>
#include <vector>

using namespace manga_filter;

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

    uint32_t u32() {
        uint32_t v = 0;
        for (int i = 0; i < 4; ++i) {
            v |= static_cast<uint32_t>(u8()) << (i * 8);
        }
        return v;
    }

    float f32() {
        const uint32_t v = u32();
        float out = 0.0f;
        std::memcpy(&out, &v, sizeof(out));
        return out;
    }

    float fuzzParamFloat(float lo, float hi) {
        const uint8_t sel = u8();
        switch (sel & 0x0Fu) {
            case 0:
                return std::nanf("");
            case 1:
                return INFINITY;
            case 2:
                return -INFINITY;
            case 3:
                return lo - 1000.0f;
            case 4:
                return hi + 1000.0f;
            case 5:
                return 0.0f;
            default: {
                const float t = static_cast<float>(u16()) / 65535.0f;
                return lo + (hi - lo) * t;
            }
        }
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

int32_t pickDim(uint16_t raw, uint8_t mode) {
    switch (mode & 0x07u) {
        case 0:
            return 0;
        case 1:
            return 1;
        case 2:
            return -1;
        case 3:
            // Narrow strip edge (2..15)
            return static_cast<int32_t>((raw % 14u) + 2u);
        case 4:
            // Tall/wide webtoon strip edge (64..512)
            return static_cast<int32_t>((raw % 449u) + 64u);
        default:
            return static_cast<int32_t>((raw % 96u) + 1u);
    }
}

void capPixels(int32_t& w, int32_t& h, int64_t maxPixels, bool preferWide) {
    if (w > 512) w = 512;
    if (h > 512) h = 512;
    if (w > 0 && h > 0 && static_cast<int64_t>(w) * static_cast<int64_t>(h) > maxPixels) {
        if (preferWide) {
            h = static_cast<int32_t>(maxPixels / w);
            if (h < 1) h = 1;
        } else {
            w = static_cast<int32_t>(maxPixels / h);
            if (w < 1) w = 1;
        }
    }
}

void assertUnitRgb(float r, float g, float b) {
    if (!std::isfinite(r) || !std::isfinite(g) || !std::isfinite(b)) {
        std::abort();
    }
    if (r < -1e-4f || r > 1.0001f || g < -1e-4f || g > 1.0001f || b < -1e-4f || b > 1.0001f) {
        std::abort();
    }
}

void checkPaddingAndPremul(
    const std::vector<uint8_t>& buf,
    int32_t w,
    int32_t h,
    int32_t stride,
    uint8_t padPoison,
    bool checkPremul) {
    const int32_t rowBytes = w * 4;
    for (int32_t y = 0; y < h; ++y) {
        const uint8_t* row = buf.data() + static_cast<size_t>(y) * static_cast<size_t>(stride);
        for (int32_t b = rowBytes; b < stride; ++b) {
            if (row[b] != padPoison) {
                std::abort();
            }
        }
        if (checkPremul) {
            for (int32_t x = 0; x < w; ++x) {
                const uint8_t* px = row + static_cast<size_t>(x) * 4u;
                if (px[0] > px[3] || px[1] > px[3] || px[2] > px[3]) {
                    std::abort();
                }
            }
        }
    }
}

}  // namespace

extern "C" int LLVMFuzzerTestOneInput(const uint8_t* data, size_t size) {
    if (!data || size < 32 || size > (2u << 20)) {
        return 0;
    }

    ByteCursor cur{data, size, 0};
    const uint8_t geomMode = cur.u8();
    const uint8_t strideMode = cur.u8();
    const uint8_t spatialFlags = cur.u8();
    const uint8_t colorFlags = cur.u8();
    const uint8_t colorFlags2 = cur.u8();

    int32_t srcW = pickDim(cur.u16(), geomMode);
    int32_t srcH = pickDim(cur.u16(), geomMode >> 3);
    int32_t dstW = pickDim(cur.u16(), strideMode);
    int32_t dstH = pickDim(cur.u16(), strideMode >> 3);

    constexpr int64_t kMaxFuzzPixels = 16384;
    capPixels(srcW, srcH, kMaxFuzzPixels, (geomMode & 0x40u) != 0u);
    capPixels(dstW, dstH, kMaxFuzzPixels, (geomMode & 0x80u) != 0u);

    // 1. Build fuzzed SpatialFilterParams (covering NaN, Inf, negatives, out-of-range kernels).
    SpatialFilterParams sp{};
    sp.descreen = (spatialFlags & 0x01u) ? cur.fuzzParamFloat(0.0f, 100.0f) : 0.0f;
    sp.kernel = static_cast<ResizeKernel>(static_cast<int32_t>(cur.u8() % 9u) - 1);
    sp.dotKeep = (spatialFlags & 0x02u) != 0u;
    if ((spatialFlags & 0x04u) != 0u) {
        sp.subrectTop = static_cast<double>(cur.fuzzParamFloat(-8.0f, static_cast<float>(srcH > 0 ? srcH : 32)));
        sp.subrectBottom = static_cast<double>(cur.fuzzParamFloat(-8.0f, static_cast<float>(srcH > 0 ? srcH + 8 : 40)));
    }
    sp.sharpenEnabled = (spatialFlags & 0x08u) != 0u;
    sp.sharpenAmount = cur.fuzzParamFloat(0.0f, 200.0f);
    sp.sharpenRadius = cur.fuzzParamFloat(0.3f, 3.0f);
    sp.sharpenThreshold = cur.fuzzParamFloat(0.0f, 20.0f);

    (void)sanitizeSpatialFilterParams(sp);
    (void)evaluateResizeKernel(static_cast<double>(cur.f32()), sp.kernel);
    (void)resizeKernelSupport(sp.kernel);
    (void)computeDescreenHaloRows(sp.descreen);
    (void)computeUsmHaloRows(sp.sharpenEnabled, sp.sharpenAmount, sp.sharpenRadius);

    int32_t effW = 0;
    int32_t effH = 0;
    computeEffectiveTargetSize(srcW, srcH, sp.subrectTop, sp.subrectBottom, dstW, dstH, sp.dotKeep, &effW, &effH);

    const size_t estBytes = estimateSpatialScratchBytes(srcW, srcH, dstW, dstH, sp);
    if (estBytes > kSpatialMaxScratchBytes) {
        std::abort();
    }

    // 2. Build fuzzed NeeView + basic ColorFilterParams.
    ColorFilterParams cp{};
    cp.levelEnabled = (colorFlags & 0x01u) != 0u;
    cp.levelBlack = cur.fuzzParamFloat(0.0f, 95.0f);
    cp.levelWhite = cur.fuzzParamFloat(5.0f, 100.0f);
    cp.levelCenter = cur.fuzzParamFloat(5.0f, 95.0f);
    cp.levelMinimum = cur.fuzzParamFloat(0.0f, 95.0f);
    cp.levelMaximum = cur.fuzzParamFloat(5.0f, 100.0f);

    cp.hsvEnabled = (colorFlags & 0x02u) != 0u;
    cp.hsvHue = cur.fuzzParamFloat(-180.0f, 180.0f);
    cp.hsvSaturation = cur.fuzzParamFloat(-100.0f, 100.0f);
    cp.hsvValue = cur.fuzzParamFloat(-100.0f, 100.0f);

    cp.colorSelectEnabled = (colorFlags & 0x04u) != 0u;
    cp.colorSelectHue = cur.fuzzParamFloat(0.0f, 360.0f);
    cp.colorSelectRange = cur.fuzzParamFloat(0.0f, 100.0f);
    cp.colorSelectCurve = cur.fuzzParamFloat(1.0f, 20.0f);

    cp.monochromeEnabled = (colorFlags & 0x08u) != 0u;
    cp.monochromeIntensity = cur.fuzzParamFloat(0.0f, 100.0f);
    cp.monochromeTintRgb = cur.u32() & 0x00FFFFFFu;

    cp.colorToneEnabled = (colorFlags & 0x10u) != 0u;
    cp.colorToneDarkRgb = cur.u32() & 0x00FFFFFFu;
    cp.colorToneLightRgb = cur.u32() & 0x00FFFFFFu;
    cp.colorToneAmount = cur.fuzzParamFloat(0.0f, 100.0f);
    cp.colorToneDesaturation = cur.fuzzParamFloat(0.0f, 100.0f);

    if ((colorFlags & 0x20u) != 0u) {
        cp.brightness = cur.fuzzParamFloat(0.0f, 200.0f);
        cp.contrast = cur.fuzzParamFloat(0.0f, 200.0f);
        cp.saturation = cur.fuzzParamFloat(0.0f, 200.0f);
        cp.hueRotate = cur.fuzzParamFloat(-180.0f, 180.0f);
    }
    cp.sepia = (colorFlags & 0x40u) != 0u;
    cp.grayscale = (colorFlags & 0x80u) != 0u;
    cp.invert = (colorFlags2 & 0x01u) != 0u;

    uint8_t levelLut[256];
    computeLevelCurveLut256(cp, levelLut);
    (void)hasActiveColorFilter(cp);

    // Build precomputed LUT (Identity, 1D LUT, or 33^3 tetrahedral 3D LUT).
    PrecomputedColorLut lut;
    const FilterStatus lutSt = buildPrecomputedColorLut(cp, &lut);
    if (lutSt != FILTER_OK) {
        return 0;
    }

    // Exercise scalar evaluation & tetrahedral sampling across boundary + fuzz RGBs.
    const float sampleR = cur.fuzzParamFloat(0.0f, 1.0f);
    const float sampleG = cur.fuzzParamFloat(0.0f, 1.0f);
    const float sampleB = cur.fuzzParamFloat(0.0f, 1.0f);
    float outR = 0.0f, outG = 0.0f, outB = 0.0f;
    evaluateNeeViewColor(sampleR, sampleG, sampleB, cp, &outR, &outG, &outB);
    assertUnitRgb(outR, outG, outB);
    sampleColorLutUnit(lut, sampleR, sampleG, sampleB, &outR, &outG, &outB);
    assertUnitRgb(outR, outG, outB);

    // 3. Validate invalid-arg defenses (zero/negative dims or stride < width*4).
    const bool badSrcStride = (colorFlags2 & 0x02u) != 0u;
    const bool badDstStride = (colorFlags2 & 0x04u) != 0u;
    const int32_t minSrcStride = srcW > 0 ? srcW * 4 : 0;
    const int32_t minDstStride = dstW > 0 ? dstW * 4 : 0;
    const int32_t srcStride = badSrcStride
                                  ? (minSrcStride - static_cast<int32_t>((cur.u8() % 16u) + 1u))
                                  : (minSrcStride + static_cast<int32_t>((cur.u8() % 16u) * 4u));
    const int32_t dstStride = badDstStride
                                  ? (minDstStride - static_cast<int32_t>((cur.u8() % 16u) + 1u))
                                  : (minDstStride + static_cast<int32_t>((cur.u8() % 16u) * 4u));

    if (srcW <= 0 || srcH <= 0 || dstW <= 0 || dstH <= 0 ||
        srcStride < minSrcStride || dstStride < minDstStride) {
        uint8_t dummySrc[16]{};
        uint8_t dummyDst[16]{};
        const FilterStatus stSpatial = runSpatialFilter(
            dummySrc, srcW, srcH, srcStride,
            dummyDst, dstW, dstH, dstStride,
            sp, nullptr, nullptr);
        if (stSpatial != FILTER_ERR_INVALID_ARG) {
            std::abort();
        }
        const int32_t badColorDstStride = (srcW > 0 && srcH > 0 && srcStride >= minSrcStride)
                                              ? (minSrcStride - 1)
                                              : dstStride;
        const FilterStatus stColor = applyColorLut(
            dummySrc, dummyDst, srcW, srcH, srcStride, badColorDstStride,
            lut, nullptr, nullptr);
        if (stColor != FILTER_ERR_INVALID_ARG) {
            std::abort();
        }
        return 0;
    }

    // 4. Allocate premultiplied RGBA src and poisoned dst buffers.
    constexpr uint8_t kPadPoison = 0xCCu;
    std::vector<uint8_t> src(static_cast<size_t>(srcStride) * static_cast<size_t>(srcH), 0xAAu);
    std::vector<uint8_t> dst(static_cast<size_t>(dstStride) * static_cast<size_t>(dstH), kPadPoison);

    const uint8_t* payload = data + cur.pos;
    const size_t payloadLen = size - cur.pos;
    const bool enforcePremulInput = (colorFlags2 & 0x08u) == 0u;
    size_t pIdx = 0;
    for (int32_t y = 0; y < srcH; ++y) {
        uint8_t* row = src.data() + static_cast<size_t>(y) * static_cast<size_t>(srcStride);
        for (int32_t x = 0; x < srcW; ++x) {
            uint8_t* px = row + static_cast<size_t>(x) * 4u;
            if (payloadLen == 0) {
                px[0] = 128u;
                px[1] = 128u;
                px[2] = 128u;
                px[3] = 255u;
            } else {
                const uint8_t r = payload[pIdx++ % payloadLen];
                const uint8_t g = payload[pIdx++ % payloadLen];
                const uint8_t b = payload[pIdx++ % payloadLen];
                const uint8_t a = payload[pIdx++ % payloadLen];
                if (enforcePremulInput) {
                    px[0] = r > a ? a : r;
                    px[1] = g > a ? a : g;
                    px[2] = b > a ? a : b;
                    px[3] = a;
                } else {
                    px[0] = r;
                    px[1] = g;
                    px[2] = b;
                    px[3] = a;
                }
            }
        }
    }

    // 5. Run 3-pass spatial anti-moire filter pipeline.
    CancelBudget spatialBudget{(colorFlags2 & 0x10u) != 0u ? static_cast<int32_t>(cur.u8() % 8u) : -1};
    CancelCheckFn spatialCancel = (spatialBudget.remaining >= 0) ? cancelAfterBudget : nullptr;
    const FilterStatus spatialSt = runSpatialFilter(
        src.data(), srcW, srcH, srcStride,
        dst.data(), dstW, dstH, dstStride,
        sp, spatialCancel, &spatialBudget);
    if (spatialSt == FILTER_OK) {
        checkPaddingAndPremul(dst, dstW, dstH, dstStride, kPadPoison, true);
    }

    // 6. Run color LUT (both out-of-place and in-place).
    const bool inPlace = (colorFlags2 & 0x20u) != 0u;
    if (inPlace) {
        const FilterStatus colorSt = applyColorLut(
            dst.data(), dst.data(), dstW, dstH, dstStride, dstStride, lut, nullptr, nullptr);
        if (colorSt == FILTER_OK) {
            // If spatial filter succeeded, dst had premultiplied pixels; verify LUT preserves both padding and premul.
            checkPaddingAndPremul(dst, dstW, dstH, dstStride, kPadPoison, spatialSt == FILTER_OK);
        }
    } else {
        std::vector<uint8_t> colorDst(static_cast<size_t>(srcStride) * static_cast<size_t>(srcH), kPadPoison);
        CancelBudget colorBudget{(colorFlags2 & 0x40u) != 0u ? static_cast<int32_t>(cur.u8() % 8u) : -1};
        CancelCheckFn colorCancel = (colorBudget.remaining >= 0) ? cancelAfterBudget : nullptr;
        const FilterStatus colorSt = applyColorLut(
            src.data(), colorDst.data(), srcW, srcH, srcStride, srcStride, lut, colorCancel, &colorBudget);
        if (colorSt == FILTER_OK) {
            const bool expectPremul = enforcePremulInput || (lut.mode != MODE_IDENTITY);
            checkPaddingAndPremul(colorDst, srcW, srcH, srcStride, kPadPoison, expectPremul);
        }
    }

    return 0;
}
