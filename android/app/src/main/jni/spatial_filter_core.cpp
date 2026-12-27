#include "spatial_filter_core.h"

#if defined(__aarch64__) || defined(__ARM_NEON)
#include <arm_neon.h>
#endif

namespace manga_filter {

namespace {

constexpr int32_t kMaxTaps = 24;
constexpr int32_t kMaxTapWindow = kMaxTaps * 2; // >= 2 * (kMaxTaps - 1) + 1 = 47
constexpr int32_t kMaxDescreenRadius = 10;
constexpr int32_t kMaxDescreenWindow = kMaxDescreenRadius * 2 + 1; // 21
constexpr int32_t kMaxUsmRadius = 6;
constexpr int32_t kMaxUsmWindow = kMaxUsmRadius * 2 + 1; // 13
constexpr int32_t kCancelRowMask = 15; // Check cancel callback every 16 rows.
constexpr float kAlphaEps255 = 1.0e-5f * 255.0f;

inline bool isFiniteF(float v) noexcept {
    return isfinite(v) != 0;
}

inline bool isFiniteD(double v) noexcept {
    return isfinite(v) != 0;
}

inline double poly3(double x, double c0, double c1, double c2, double c3) noexcept {
    return c0 + x * (c1 + x * (c2 + x * c3));
}

inline double evalAxisWeight(
    double center,
    double srcCoord,
    double scale,
    double ratio,
    ResizeKernel kernel) noexcept {
    if (kernel == KERNEL_AREA) {
        const double radius = (scale + 1.0) * 0.5;
        const double dist = fabs(center - srcCoord);
        const double w = minVal(minVal(scale, 1.0), radius - dist);
        return w > 0.0 ? w : 0.0;
    }
    return evaluateResizeKernel((center - srcCoord) / ratio, kernel);
}

inline int32_t computeAxisRadius(double scale, ResizeKernel kernel) noexcept {
    const double safeScale = (isFiniteD(scale) && scale > 0.0) ? scale : 1.0;
    const double maxRadiusD = static_cast<double>(kMaxTaps - 1);
    if (kernel == KERNEL_AREA) {
        const double r = clampD(ceil((safeScale + 1.0) * 0.5), 1.0, maxRadiusD);
        return static_cast<int32_t>(r);
    }
    const double ratio = maxVal(1.0, safeScale);
    const double r = clampD(floor(resizeKernelSupport(kernel) * ratio + 0.5), 1.0, maxRadiusD);
    return static_cast<int32_t>(r);
}

inline int32_t computeDescreenKernel(double sigma, float outKernel[kMaxDescreenWindow]) noexcept {
    const double safeSigma = maxVal(0.3, sigma);
    const int32_t radius = clampVal(static_cast<int32_t>(ceil(safeSigma * 2.5)), 1, kMaxDescreenRadius);
    const double invTwoSigma2 = 1.0 / (2.0 * safeSigma * safeSigma);
    double sum = 0.0;
    double tmp[kMaxDescreenWindow];
    for (int32_t k = -radius; k <= radius; ++k) {
        const double w = exp(-(static_cast<double>(k * k)) * invTwoSigma2);
        tmp[k + radius] = w;
        sum += w;
    }
    const double invSum = sum > 1.0e-12 ? (1.0 / sum) : 1.0;
    for (int32_t i = 0; i < radius * 2 + 1; ++i) {
        outKernel[i] = static_cast<float>(tmp[i] * invSum);
    }
    return radius;
}

inline int32_t computeUsmKernel(float usmRadius, float outKernel[kMaxUsmWindow]) noexcept {
    const double sigma = maxVal(0.5, static_cast<double>(usmRadius));
    const int32_t radius = clampVal(static_cast<int32_t>(ceil(sigma * 2.0)), 1, kMaxUsmRadius);
    const double invTwoSigma2 = 1.0 / (2.0 * sigma * sigma);
    double sum = 0.0;
    double tmp[kMaxUsmWindow];
    for (int32_t k = -radius; k <= radius; ++k) {
        const double w = exp(-(static_cast<double>(k * k)) * invTwoSigma2);
        tmp[k + radius] = w;
        sum += w;
    }
    const double invSum = sum > 1.0e-12 ? (1.0 / sum) : 1.0;
    for (int32_t i = 0; i < radius * 2 + 1; ++i) {
        outKernel[i] = static_cast<float>(tmp[i] * invSum);
    }
    return radius;
}

struct HorizTap {
    int32_t startLocal;
    int32_t count;
    int32_t weightOffset;
};

struct PipelinePlan {
    bool valid = false;
    bool fastCopy = false;

    bool hasDescreen = false;
    bool hasUsm = false;
    bool identityX = false;
    bool identityY = false;
    bool pointX = false;
    bool pointY = false;

    double top = 0.0;
    double bottom = 0.0;
    double scaleX = 1.0;
    double scaleY = 1.0;
    double effDescreenSigma = 0.0;
    float effSharpenAmount = 0.0f;

    int32_t dRadius = 0;
    int32_t dWindow = 0;
    int32_t resRadiusX = 0;
    int32_t resRadiusY = 0;
    int32_t resWindowY = 1;
    int32_t uRadius = 0;
    int32_t uWindow = 0;

    int32_t tileDstW = 0;
    int32_t maxUsmW = 0;
    int32_t maxSrcBandW = 0;
    size_t scratchBytes = 0;

    SpatialFilterParams sanitized{};
};

inline bool resolveSubrect(
    int32_t srcH,
    double inTop,
    double inBottom,
    double* outTop,
    double* outBottom) noexcept {
    if (!isFiniteD(inTop) || !isFiniteD(inBottom)) return false;
    double top = inTop;
    double bottom = inBottom;
    if (top == 0.0 && bottom == 0.0) {
        bottom = static_cast<double>(srcH);
    }
    if (top < 0.0 || bottom <= top || bottom > static_cast<double>(srcH) + 1.0e-6) {
        return false;
    }
    if (bottom > static_cast<double>(srcH)) {
        bottom = static_cast<double>(srcH);
    }
    *outTop = top;
    *outBottom = bottom;
    return true;
}

inline size_t computeScratchBytesForTile(
    int32_t tileDstW,
    int32_t srcW,
    int32_t dstW,
    const PipelinePlan& plan,
    int32_t* outMaxUsmW,
    int32_t* outMaxSrcBandW) noexcept {
    const int32_t maxUsmW = minVal(dstW, tileDstW + 2 * plan.uRadius);
    int32_t maxSrcBandW = 0;
    if (plan.identityX) {
        maxSrcBandW = maxUsmW;
    } else {
        const double centerSpan = maxUsmW > 1 ? static_cast<double>(maxUsmW - 1) * plan.scaleX : 0.0;
        const int64_t span = static_cast<int64_t>(ceil(centerSpan)) +
                             static_cast<int64_t>(2 * plan.resRadiusX) + 2;
        maxSrcBandW = static_cast<int32_t>(minVal<int64_t>(static_cast<int64_t>(srcW), maxVal<int64_t>(1, span)));
    }

    if (outMaxUsmW) *outMaxUsmW = maxUsmW;
    if (outMaxSrcBandW) *outMaxSrcBandW = maxSrcBandW;

    size_t total = 0;
    auto addBytes = [&](size_t a, size_t b, size_t c) noexcept -> bool {
        size_t prod = 0;
        if (mul3OverflowSize(a, b, c, &prod)) return false;
        if (total > SIZE_MAX - prod) return false;
        total += prod;
        return true;
    };

    // Stage 1: Descreen Q8.8 ring buffer.
    if (plan.hasDescreen) {
        if (!addBytes(static_cast<size_t>(plan.dWindow), static_cast<size_t>(maxSrcBandW), 4u * sizeof(uint16_t))) {
            return SIZE_MAX;
        }
    }

    // Shared source float row (used when descreen or horizontal/vertical resample runs).
    const bool needSrcFloatRow = plan.hasDescreen || !plan.pointX || !plan.pointY;
    if (needSrcFloatRow) {
        if (!addBytes(static_cast<size_t>(maxSrcBandW), 4u, sizeof(float))) {
            return SIZE_MAX;
        }
    }

    // Stage 2: Horizontal tap table + weights + vertical resample ring buffer.
    if (!plan.pointX) {
        if (!addBytes(static_cast<size_t>(maxUsmW), 1u, sizeof(HorizTap))) {
            return SIZE_MAX;
        }
        const size_t maxTapsPerPix = static_cast<size_t>(plan.resRadiusX * 2 + 1);
        if (!addBytes(static_cast<size_t>(maxUsmW), maxTapsPerPix, sizeof(float))) {
            return SIZE_MAX;
        }
    }

    const bool needResampleRing = !plan.pointY || !plan.pointX;
    if (needResampleRing) {
        if (!addBytes(static_cast<size_t>(plan.resWindowY), static_cast<size_t>(maxUsmW), 4u * sizeof(float))) {
            return SIZE_MAX;
        }
    }

    // Stage 3: USM luma ring + center pixel ring + temporary stage2 row & luma row.
    if (plan.hasUsm) {
        if (!addBytes(static_cast<size_t>(plan.uWindow), static_cast<size_t>(tileDstW), sizeof(float))) {
            return SIZE_MAX;
        }
        if (!addBytes(static_cast<size_t>(plan.uRadius + 1), static_cast<size_t>(tileDstW), 4u * sizeof(uint8_t))) {
            return SIZE_MAX;
        }
        if (!addBytes(static_cast<size_t>(maxUsmW), 4u, sizeof(uint8_t))) {
            return SIZE_MAX;
        }
        if (!addBytes(static_cast<size_t>(maxUsmW), 1u, sizeof(float))) {
            return SIZE_MAX;
        }
    }

    return total;
}

inline PipelinePlan buildPipelinePlan(
    int32_t srcW,
    int32_t srcH,
    int32_t dstW,
    int32_t dstH,
    const SpatialFilterParams& rawParams) noexcept {
    PipelinePlan plan{};
    if (srcW <= 0 || srcH <= 0 || dstW <= 0 || dstH <= 0) {
        return plan;
    }
    if (srcW > INT32_MAX / 4 || dstW > INT32_MAX / 4) {
        return plan;
    }
    const int32_t kInt = static_cast<int32_t>(rawParams.kernel);
    if (kInt < static_cast<int32_t>(KERNEL_LANCZOS3) || kInt > static_cast<int32_t>(KERNEL_AREA)) {
        return plan;
    }
    if (!resolveSubrect(srcH, rawParams.subrectTop, rawParams.subrectBottom, &plan.top, &plan.bottom)) {
        return plan;
    }

    plan.sanitized = sanitizeSpatialFilterParams(rawParams);
    plan.sanitized.subrectTop = plan.top;
    plan.sanitized.subrectBottom = plan.bottom;

    const double subH = plan.bottom - plan.top;
    plan.scaleX = static_cast<double>(srcW) / static_cast<double>(dstW);
    plan.scaleY = subH / static_cast<double>(dstH);

    const ScaleAdaptiveSpatialResult adaptive =
        resolveScaleAdaptiveSpatial(srcW, subH, dstW, dstH, plan.sanitized);
    plan.hasDescreen = adaptive.hasDescreen;
    plan.effDescreenSigma = adaptive.effSigma;
    plan.hasUsm = adaptive.hasUsm;
    plan.effSharpenAmount = adaptive.effUsmAmount;

    plan.identityX = (srcW == dstW);
    plan.identityY = (fabs(plan.top - floor(plan.top)) < 1.0e-9) &&
                     (fabs(subH - static_cast<double>(dstH)) < 1.0e-9);
    plan.pointX = plan.identityX || (plan.sanitized.dotKeep && plan.scaleX < 1.0);
    plan.pointY = plan.identityY || (plan.sanitized.dotKeep && plan.scaleY < 1.0);

    if (!plan.hasDescreen && plan.identityX && plan.identityY && !plan.hasUsm) {
        plan.fastCopy = true;
        plan.tileDstW = dstW;
        plan.scratchBytes = 0;
        plan.valid = true;
        return plan;
    }

    if (plan.hasDescreen) {
        plan.dRadius = clampVal(static_cast<int32_t>(ceil(plan.effDescreenSigma * 2.5)), 1, kMaxDescreenRadius);
        plan.dWindow = plan.dRadius * 2 + 1;
    }
    if (plan.hasUsm) {
        const double uSigma = maxVal(0.5, static_cast<double>(plan.sanitized.sharpenRadius));
        plan.uRadius = clampVal(static_cast<int32_t>(ceil(uSigma * 2.0)), 1, kMaxUsmRadius);
        plan.uWindow = plan.uRadius * 2 + 1;
    }

    plan.resRadiusX = plan.pointX ? 0 : computeAxisRadius(plan.scaleX, plan.sanitized.kernel);
    plan.resRadiusY = plan.pointY ? 0 : computeAxisRadius(plan.scaleY, plan.sanitized.kernel);
    plan.resWindowY = plan.pointY ? 1 : (plan.resRadiusY * 2 + 1);

    // Choose the largest column tile width whose total scratch heap stays strictly <= kSpatialMaxScratchBytes (< 2 MB).
    int32_t tileDstW = dstW;
    int32_t maxUsmW = 0;
    int32_t maxSrcBandW = 0;
    size_t bytes = computeScratchBytesForTile(tileDstW, srcW, dstW, plan, &maxUsmW, &maxSrcBandW);
    if (bytes > kSpatialMaxScratchBytes) {
        // Binary search for the largest tile width fitting strictly within budget.
        int32_t lo = 1;
        int32_t hi = dstW - 1;
        int32_t bestW = 1;
        size_t bestBytes = computeScratchBytesForTile(1, srcW, dstW, plan, &maxUsmW, &maxSrcBandW);
        int32_t bestUsmW = maxUsmW;
        int32_t bestSrcW = maxSrcBandW;
        while (lo <= hi) {
            const int32_t mid = lo + (hi - lo) / 2;
            int32_t candUsmW = 0;
            int32_t candSrcW = 0;
            const size_t candBytes = computeScratchBytesForTile(mid, srcW, dstW, plan, &candUsmW, &candSrcW);
            if (candBytes <= kSpatialMaxScratchBytes) {
                bestW = mid;
                bestBytes = candBytes;
                bestUsmW = candUsmW;
                bestSrcW = candSrcW;
                lo = mid + 1;
            } else {
                hi = mid - 1;
            }
        }
        tileDstW = bestW;
        bytes = bestBytes;
        maxUsmW = bestUsmW;
        maxSrcBandW = bestSrcW;
    }

    plan.tileDstW = tileDstW;
    plan.maxUsmW = maxUsmW;
    plan.maxSrcBandW = maxSrcBandW;
    plan.scratchBytes = bytes;
    plan.valid = true;
    return plan;
}

inline void quantizePremulFloatRowToU8(const float* inRow, uint8_t* outRow, int32_t count) noexcept {
    for (int32_t i = 0; i < count; ++i) {
        const float* p = inRow + static_cast<size_t>(i) * 4u;
        uint8_t* dst = outRow + static_cast<size_t>(i) * 4u;
        float a = p[3];
        if (a <= kAlphaEps255) {
            dst[0] = 0u;
            dst[1] = 0u;
            dst[2] = 0u;
            dst[3] = 0u;
            continue;
        }
        float r = p[0];
        float g = p[1];
        float b = p[2];
        if (a > 255.0f) {
            const float inv = 255.0f / a;
            r *= inv;
            g *= inv;
            b *= inv;
            a = 255.0f;
        }
        const uint8_t aByte = roundClampU8F(a);
        if (aByte == 0u) {
            dst[0] = 0u;
            dst[1] = 0u;
            dst[2] = 0u;
            dst[3] = 0u;
        } else {
            const uint8_t rByte = roundClampU8F(clampF(r, 0.0f, a));
            const uint8_t gByte = roundClampU8F(clampF(g, 0.0f, a));
            const uint8_t bByte = roundClampU8F(clampF(b, 0.0f, a));
            dst[0] = rByte > aByte ? aByte : rByte;
            dst[1] = gByte > aByte ? aByte : gByte;
            dst[2] = bByte > aByte ? aByte : bByte;
            dst[3] = aByte;
        }
    }
}

inline void unpackPremulU8SliceToFloat(
    const uint8_t* srcRow,
    int32_t srcBandX0,
    int32_t srcBandW,
    float* outFloat) noexcept {
    const uint8_t* sp = srcRow + static_cast<size_t>(srcBandX0) * 4u;
    for (int32_t i = 0; i < srcBandW; ++i) {
        const uint8_t a = sp[3];
        const uint8_t r = sp[0] > a ? a : sp[0];
        const uint8_t g = sp[1] > a ? a : sp[1];
        const uint8_t b = sp[2] > a ? a : sp[2];
        outFloat[0] = static_cast<float>(r);
        outFloat[1] = static_cast<float>(g);
        outFloat[2] = static_cast<float>(b);
        outFloat[3] = static_cast<float>(a);
        sp += 4;
        outFloat += 4;
    }
}

struct StreamingState {
    const uint8_t* src = nullptr;
    int32_t srcW = 0;
    int32_t srcH = 0;
    int32_t srcStride = 0;
    int32_t dstW = 0;
    int32_t dstH = 0;

    PipelinePlan plan{};
    float dKernel[kMaxDescreenWindow]{};
    float uKernel[kMaxUsmWindow]{};

    // Active column tile geometry.
    int32_t x0 = 0;
    int32_t tileW = 0;
    int32_t usmX0 = 0;
    int32_t usmW = 0;
    int32_t srcBandX0 = 0;
    int32_t srcBandW = 0;

    // Stage 1 (Descreen) ring state.
    UniqueBuf<uint16_t> descreenRing;
    int32_t descreenRingRow[kMaxDescreenWindow]{};

    // Shared source float row [srcBandW * 4].
    UniqueBuf<float> srcFloatRow;

    // Stage 2 (Resample) tap table & ring state.
    UniqueBuf<HorizTap> horizTaps;
    UniqueBuf<float> horizWeights;
    UniqueBuf<float> resampleRing;
    int32_t resampleRingRow[kMaxTapWindow]{};

    // Stage 3 (USM) ring state.
    UniqueBuf<float> usmLumaRing;
    UniqueBuf<uint8_t> usmPixRing;
    UniqueBuf<uint8_t> usmStage2Row;
    UniqueBuf<float> usmStage2Luma;
    int32_t usmLumaRingOy[kMaxUsmWindow]{};
    int32_t usmMinOy = 0;
    int32_t usmMaxOy = 0;

    void resetTileRings() noexcept {
        for (int32_t i = 0; i < kMaxDescreenWindow; ++i) descreenRingRow[i] = -1;
        for (int32_t i = 0; i < kMaxTapWindow; ++i) resampleRingRow[i] = -1;
        for (int32_t i = 0; i < kMaxUsmWindow; ++i) usmLumaRingOy[i] = INT32_MIN;
    }

    const uint16_t* ensureDescreenHorizRow(int32_t rawY) noexcept {
        rawY = clampVal(rawY, 0, srcH - 1);
        const int32_t slot = rawY % plan.dWindow;
        uint16_t* dstRow = descreenRing.data() +
                           static_cast<size_t>(slot) * static_cast<size_t>(plan.maxSrcBandW) * 4u;
        if (descreenRingRow[slot] == rawY) {
            return dstRow;
        }

        const uint8_t* sRow = src + static_cast<size_t>(rawY) * static_cast<size_t>(srcStride);
        const int32_t rad = plan.dRadius;
        for (int32_t lx = 0; lx < srcBandW; ++lx) {
            const int32_t gx = srcBandX0 + lx;
            float accR = 0.0f;
            float accG = 0.0f;
            float accB = 0.0f;
            float accA = 0.0f;
            for (int32_t k = -rad; k <= rad; ++k) {
                const int32_t sx = clampVal(gx + k, 0, srcW - 1);
                const uint8_t* sp = sRow + static_cast<size_t>(sx) * 4u;
                const uint8_t a = sp[3];
                const float w = dKernel[k + rad];
                if (a > 0u) {
                    const uint8_t r = sp[0] > a ? a : sp[0];
                    const uint8_t g = sp[1] > a ? a : sp[1];
                    const uint8_t b = sp[2] > a ? a : sp[2];
                    accR += static_cast<float>(r) * w;
                    accG += static_cast<float>(g) * w;
                    accB += static_cast<float>(b) * w;
                    accA += static_cast<float>(a) * w;
                }
            }
            uint16_t* dp = dstRow + static_cast<size_t>(lx) * 4u;
            if (accA <= kAlphaEps255) {
                dp[0] = 0u;
                dp[1] = 0u;
                dp[2] = 0u;
                dp[3] = 0u;
            } else {
                const uint16_t aQ = roundClampU16F(accA * 256.0f);
                const uint16_t rQ = roundClampU16F(accR * 256.0f);
                const uint16_t gQ = roundClampU16F(accG * 256.0f);
                const uint16_t bQ = roundClampU16F(accB * 256.0f);
                dp[0] = rQ > aQ ? aQ : rQ;
                dp[1] = gQ > aQ ? aQ : gQ;
                dp[2] = bQ > aQ ? aQ : bQ;
                dp[3] = aQ;
            }
        }
        descreenRingRow[slot] = rawY;
        return dstRow;
    }

    void fetchSourceFloatRow(int32_t sy, float* outRow) noexcept {
        sy = clampVal(sy, 0, srcH - 1);
        if (!plan.hasDescreen) {
            const uint8_t* sRow = src + static_cast<size_t>(sy) * static_cast<size_t>(srcStride);
            unpackPremulU8SliceToFloat(sRow, srcBandX0, srcBandW, outRow);
            return;
        }

        const int32_t rad = plan.dRadius;
        const uint16_t* rowPtrs[kMaxDescreenWindow];
        for (int32_t k = -rad; k <= rad; ++k) {
            rowPtrs[k + rad] = ensureDescreenHorizRow(clampVal(sy + k, 0, srcH - 1));
        }

        memset(outRow, 0, static_cast<size_t>(srcBandW) * 4u * sizeof(float));
        const int32_t taps = plan.dWindow;
        for (int32_t t = 0; t < taps; ++t) {
            const uint16_t* tapRow = rowPtrs[t];
            const float w = dKernel[t] * (1.0f / 256.0f);
#if defined(__aarch64__) || defined(__ARM_NEON)
            for (int32_t lx = 0; lx < srcBandW; ++lx) {
                const size_t o = static_cast<size_t>(lx) * 4u;
                uint16x4_t u16 = vld1_u16(tapRow + o);
                float32x4_t f32 = vcvtq_f32_u32(vmovl_u16(u16));
                float32x4_t acc = vld1q_f32(outRow + o);
                acc = vaddq_f32(acc, vmulq_n_f32(f32, w));
                vst1q_f32(outRow + o, acc);
            }
#else
            for (int32_t lx = 0; lx < srcBandW; ++lx) {
                const size_t o = static_cast<size_t>(lx) * 4u;
                outRow[o + 0] += static_cast<float>(tapRow[o + 0]) * w;
                outRow[o + 1] += static_cast<float>(tapRow[o + 1]) * w;
                outRow[o + 2] += static_cast<float>(tapRow[o + 2]) * w;
                outRow[o + 3] += static_cast<float>(tapRow[o + 3]) * w;
            }
#endif
        }

        for (int32_t lx = 0; lx < srcBandW; ++lx) {
            float* p = outRow + static_cast<size_t>(lx) * 4u;
            if (p[3] <= kAlphaEps255) {
                p[0] = 0.0f;
                p[1] = 0.0f;
                p[2] = 0.0f;
                p[3] = 0.0f;
            } else {
                // Match WebGL2 RGBA8 FBO & reference pipeline inter-pass quantization so
                // downstream USM hard-threshold pixels never drift across the step boundary. INVARIANT(§6.10)
                const float a = clampF(p[3], 0.0f, 255.0f);
                const uint8_t aByte = roundClampU8F(a);
                if (aByte == 0u) {
                    p[0] = 0.0f;
                    p[1] = 0.0f;
                    p[2] = 0.0f;
                    p[3] = 0.0f;
                } else {
                    const uint8_t rByte = minVal(roundClampU8F(clampF(p[0], 0.0f, a)), aByte);
                    const uint8_t gByte = minVal(roundClampU8F(clampF(p[1], 0.0f, a)), aByte);
                    const uint8_t bByte = minVal(roundClampU8F(clampF(p[2], 0.0f, a)), aByte);
                    p[0] = static_cast<float>(rByte);
                    p[1] = static_cast<float>(gByte);
                    p[2] = static_cast<float>(bByte);
                    p[3] = static_cast<float>(aByte);
                }
            }
        }
    }

    void buildHorizTapsForTile() noexcept {
        if (plan.pointX) return;
        const double ratioX = maxVal(1.0, plan.scaleX);
        const int32_t rad = plan.resRadiusX;
        const ResizeKernel kernel = plan.sanitized.kernel;
        HorizTap* tapsOut = horizTaps.data();
        float* weightsOut = horizWeights.data();
        int32_t writePos = 0;

        for (int32_t lx = 0; lx < usmW; ++lx) {
            const int32_t ox = usmX0 + lx;
            const double srcX = (static_cast<double>(ox) + 0.5) * plan.scaleX;
            const int32_t baseIdx = static_cast<int32_t>(floor(srcX));
            const double base = static_cast<double>(baseIdx) + 0.5;
            const int32_t minSx = clampVal(baseIdx - rad, 0, srcW - 1);
            const int32_t maxSx = clampVal(baseIdx + rad, 0, srcW - 1);
            const int32_t span = maxSx - minSx + 1;

            double merged[kMaxTapWindow];
            for (int32_t i = 0; i < span; ++i) merged[i] = 0.0;

            double weightSum = 0.0;
            for (int32_t k = -rad; k <= rad; ++k) {
                const double center = base + static_cast<double>(k);
                const double w = evalAxisWeight(center, srcX, plan.scaleX, ratioX, kernel);
                if (fabs(w) < 1.0e-7) continue;
                const int32_t sx = clampVal(baseIdx + k, 0, srcW - 1);
                merged[sx - minSx] += w;
                weightSum += w;
            }

            if (fabs(weightSum) > 1.0e-6) {
                int32_t firstNonZero = 0;
                while (firstNonZero < span && fabs(merged[firstNonZero]) < 1.0e-12) ++firstNonZero;
                int32_t lastNonZero = span - 1;
                while (lastNonZero > firstNonZero && fabs(merged[lastNonZero]) < 1.0e-12) --lastNonZero;
                const int32_t count = lastNonZero - firstNonZero + 1;
                const double invSum = 1.0 / weightSum;
                tapsOut[lx].startLocal = (minSx + firstNonZero) - srcBandX0;
                tapsOut[lx].count = count;
                tapsOut[lx].weightOffset = writePos;
                for (int32_t i = 0; i < count; ++i) {
                    weightsOut[writePos + i] = static_cast<float>(merged[firstNonZero + i] * invSum);
                }
                writePos += count;
            } else {
                const int32_t fallbackSx = clampVal(baseIdx, 0, srcW - 1);
                tapsOut[lx].startLocal = fallbackSx - srcBandX0;
                tapsOut[lx].count = 1;
                tapsOut[lx].weightOffset = writePos;
                weightsOut[writePos] = 1.0f;
                writePos += 1;
            }
        }
    }

    const float* ensureResampleRingRow(int32_t sy) noexcept {
        sy = clampVal(sy, 0, srcH - 1);
        const int32_t slot = sy % plan.resWindowY;
        float* dstRow = resampleRing.data() +
                        static_cast<size_t>(slot) * static_cast<size_t>(plan.maxUsmW) * 4u;
        if (resampleRingRow[slot] == sy) {
            return dstRow;
        }

        float* sRow = srcFloatRow.data();
        fetchSourceFloatRow(sy, sRow);

        if (plan.identityX) {
            memcpy(dstRow, sRow, static_cast<size_t>(usmW) * 4u * sizeof(float));
        } else if (plan.pointX) {
            for (int32_t lx = 0; lx < usmW; ++lx) {
                const int32_t ox = usmX0 + lx;
                const int32_t sx = clampVal(
                    static_cast<int32_t>(floor((static_cast<double>(ox) + 0.5) * plan.scaleX)),
                    0,
                    srcW - 1);
                const float* sp = sRow + static_cast<size_t>(sx - srcBandX0) * 4u;
                float* dp = dstRow + static_cast<size_t>(lx) * 4u;
                dp[0] = sp[0];
                dp[1] = sp[1];
                dp[2] = sp[2];
                dp[3] = sp[3];
            }
        } else {
            const HorizTap* taps = horizTaps.data();
            const float* weights = horizWeights.data();
            for (int32_t lx = 0; lx < usmW; ++lx) {
                const HorizTap& tap = taps[lx];
                const float* sp = sRow + static_cast<size_t>(tap.startLocal) * 4u;
                const float* wp = weights + tap.weightOffset;
#if defined(__aarch64__) || defined(__ARM_NEON)
                float32x4_t acc = vdupq_n_f32(0.0f);
                for (int32_t t = 0; t < tap.count; ++t) {
                    acc = vaddq_f32(acc, vmulq_n_f32(vld1q_f32(sp + static_cast<size_t>(t) * 4u), wp[t]));
                }
                float pix[4];
                vst1q_f32(pix, acc);
#else
                float pix[4] = {0.0f, 0.0f, 0.0f, 0.0f};
                for (int32_t t = 0; t < tap.count; ++t) {
                    const float w = wp[t];
                    const float* p = sp + static_cast<size_t>(t) * 4u;
                    pix[0] += p[0] * w;
                    pix[1] += p[1] * w;
                    pix[2] += p[2] * w;
                    pix[3] += p[3] * w;
                }
#endif
                float* dp = dstRow + static_cast<size_t>(lx) * 4u;
                if (pix[3] <= kAlphaEps255) {
                    dp[0] = 0.0f;
                    dp[1] = 0.0f;
                    dp[2] = 0.0f;
                    dp[3] = 0.0f;
                } else {
                    dp[0] = pix[0];
                    dp[1] = pix[1];
                    dp[2] = pix[2];
                    dp[3] = pix[3];
                }
            }
        }

        resampleRingRow[slot] = sy;
        return dstRow;
    }

    void produceStage2RowU8(int32_t oy, uint8_t* outRow) noexcept {
        if (plan.pointY) {
            const int32_t sy = clampVal(
                plan.identityY
                    ? (static_cast<int32_t>(floor(plan.top + 0.5)) + oy)
                    : static_cast<int32_t>(floor(plan.top + (static_cast<double>(oy) + 0.5) * plan.scaleY)),
                0,
                srcH - 1);

            if (plan.pointX && !plan.hasDescreen) {
                const uint8_t* sRow = src + static_cast<size_t>(sy) * static_cast<size_t>(srcStride);
                if (plan.identityX) {
                    const uint8_t* sp = sRow + static_cast<size_t>(usmX0) * 4u;
                    for (int32_t lx = 0; lx < usmW; ++lx) {
                        const uint8_t a = sp[3];
                        outRow[0] = sp[0] > a ? a : sp[0];
                        outRow[1] = sp[1] > a ? a : sp[1];
                        outRow[2] = sp[2] > a ? a : sp[2];
                        outRow[3] = a;
                        sp += 4;
                        outRow += 4;
                    }
                } else {
                    for (int32_t lx = 0; lx < usmW; ++lx) {
                        const int32_t ox = usmX0 + lx;
                        const int32_t sx = clampVal(
                            static_cast<int32_t>(floor((static_cast<double>(ox) + 0.5) * plan.scaleX)),
                            0,
                            srcW - 1);
                        const uint8_t* sp = sRow + static_cast<size_t>(sx) * 4u;
                        const uint8_t a = sp[3];
                        outRow[0] = sp[0] > a ? a : sp[0];
                        outRow[1] = sp[1] > a ? a : sp[1];
                        outRow[2] = sp[2] > a ? a : sp[2];
                        outRow[3] = a;
                        outRow += 4;
                    }
                }
                return;
            }

            if (plan.pointX && plan.hasDescreen) {
                float* sRow = srcFloatRow.data();
                fetchSourceFloatRow(sy, sRow);
                if (plan.identityX) {
                    quantizePremulFloatRowToU8(sRow, outRow, usmW);
                } else {
                    for (int32_t lx = 0; lx < usmW; ++lx) {
                        const int32_t ox = usmX0 + lx;
                        const int32_t sx = clampVal(
                            static_cast<int32_t>(floor((static_cast<double>(ox) + 0.5) * plan.scaleX)),
                            0,
                            srcW - 1);
                        const float* sp = sRow + static_cast<size_t>(sx - srcBandX0) * 4u;
                        quantizePremulFloatRowToU8(sp, outRow + static_cast<size_t>(lx) * 4u, 1);
                    }
                }
                return;
            }

            const float* row = ensureResampleRingRow(sy);
            quantizePremulFloatRowToU8(row, outRow, usmW);
            return;
        }

        // General separable vertical resample.
        const double srcY = plan.top + (static_cast<double>(oy) + 0.5) * plan.scaleY;
        const int32_t baseIdx = static_cast<int32_t>(floor(srcY));
        const double base = static_cast<double>(baseIdx) + 0.5;
        const double ratioY = maxVal(1.0, plan.scaleY);
        const int32_t rad = plan.resRadiusY;
        const ResizeKernel kernel = plan.sanitized.kernel;

        const int32_t minSy = clampVal(baseIdx - rad, 0, srcH - 1);
        const int32_t maxSy = clampVal(baseIdx + rad, 0, srcH - 1);
        const int32_t span = maxSy - minSy + 1;

        double merged[kMaxTapWindow];
        for (int32_t i = 0; i < span; ++i) merged[i] = 0.0;

        double weightSum = 0.0;
        for (int32_t k = -rad; k <= rad; ++k) {
            const double center = base + static_cast<double>(k);
            const double w = evalAxisWeight(center, srcY, plan.scaleY, ratioY, kernel);
            if (fabs(w) < 1.0e-7) continue;
            const int32_t sy = clampVal(baseIdx + k, 0, srcH - 1);
            merged[sy - minSy] += w;
            weightSum += w;
        }

        int32_t tapSy[kMaxTapWindow];
        float tapW[kMaxTapWindow];
        int32_t numTaps = 0;

        if (fabs(weightSum) > 1.0e-6) {
            const double invSum = 1.0 / weightSum;
            for (int32_t i = 0; i < span; ++i) {
                if (fabs(merged[i]) < 1.0e-12) continue;
                tapSy[numTaps] = minSy + i;
                tapW[numTaps] = static_cast<float>(merged[i] * invSum);
                ++numTaps;
            }
        }
        if (numTaps == 0) {
            tapSy[0] = clampVal(baseIdx, 0, srcH - 1);
            tapW[0] = 1.0f;
            numTaps = 1;
        }

        const float* rowPtrs[kMaxTapWindow];
        for (int32_t t = 0; t < numTaps; ++t) {
            rowPtrs[t] = ensureResampleRingRow(tapSy[t]);
        }

        constexpr int32_t kChunkPixels = 64;
        float chunk[kChunkPixels * 4];
        for (int32_t startX = 0; startX < usmW; startX += kChunkPixels) {
            const int32_t chunkW = minVal(kChunkPixels, usmW - startX);
            const int32_t chunkFloats = chunkW * 4;
            memset(chunk, 0, static_cast<size_t>(chunkFloats) * sizeof(float));

            for (int32_t t = 0; t < numTaps; ++t) {
                const float* tapRow = rowPtrs[t] + static_cast<size_t>(startX) * 4u;
                const float w = tapW[t];
#if defined(__aarch64__) || defined(__ARM_NEON)
                for (int32_t j = 0; j < chunkFloats; j += 4) {
                    float32x4_t acc = vld1q_f32(chunk + j);
                    acc = vaddq_f32(acc, vmulq_n_f32(vld1q_f32(tapRow + j), w));
                    vst1q_f32(chunk + j, acc);
                }
#else
                for (int32_t j = 0; j < chunkFloats; ++j) {
                    chunk[j] += tapRow[j] * w;
                }
#endif
            }

            quantizePremulFloatRowToU8(chunk, outRow + static_cast<size_t>(startX) * 4u, chunkW);
        }
    }

    const float* ensureUsmLumaRow(int32_t ry) noexcept {
        ry = clampVal(ry, usmMinOy, usmMaxOy);
        const int32_t uWin = plan.uWindow;
        const int32_t lSlot = ((ry % uWin) + uWin) % uWin;
        float* lumaDst = usmLumaRing.data() + static_cast<size_t>(lSlot) * static_cast<size_t>(plan.tileDstW);
        if (usmLumaRingOy[lSlot] == ry) {
            return lumaDst;
        }

        uint8_t* stage2Row = usmStage2Row.data();
        produceStage2RowU8(ry, stage2Row);

        // Save active center output rows for final sharpening without re-running Stage 2.
        if (ry >= 0 && ry < dstH) {
            const int32_t pixSlots = plan.uRadius + 1;
            const int32_t pSlot = ry % pixSlots;
            uint8_t* pixDst = usmPixRing.data() +
                              static_cast<size_t>(pSlot) * static_cast<size_t>(plan.tileDstW) * 4u;
            const int32_t centerOffset = x0 - usmX0;
            memcpy(
                pixDst,
                stage2Row + static_cast<size_t>(centerOffset) * 4u,
                static_cast<size_t>(tileW) * 4u);
        }

        // Compute premultiplied BT.709 luma across [usmX0, usmX0 + usmW).
        float* lumaTmp = usmStage2Luma.data();
        for (int32_t lx = 0; lx < usmW; ++lx) {
            const uint8_t* p = stage2Row + static_cast<size_t>(lx) * 4u;
            lumaTmp[lx] = lumaBt709F(
                static_cast<float>(p[0]),
                static_cast<float>(p[1]),
                static_cast<float>(p[2]));
        }

        // 1D horizontal Gaussian blur into lumaRing slot for [x0, x0 + tileW).
        const int32_t rad = plan.uRadius;
        for (int32_t dx = 0; dx < tileW; ++dx) {
            const int32_t gx = x0 + dx;
            float sum = 0.0f;
            for (int32_t k = -rad; k <= rad; ++k) {
                const int32_t sx = clampVal(gx + k, 0, dstW - 1) - usmX0;
                sum += lumaTmp[sx] * uKernel[k + rad];
            }
            lumaDst[dx] = sum;
        }

        usmLumaRingOy[lSlot] = ry;
        return lumaDst;
    }
};

} // namespace

SpatialFilterParams sanitizeSpatialFilterParams(const SpatialFilterParams& in) noexcept {
    SpatialFilterParams out = in;
    out.descreen = isFiniteF(in.descreen) ? clampF(in.descreen, 0.0f, 100.0f) : 0.0f;
    const int32_t kInt = static_cast<int32_t>(in.kernel);
    if (kInt < static_cast<int32_t>(KERNEL_LANCZOS3) || kInt > static_cast<int32_t>(KERNEL_AREA)) {
        out.kernel = KERNEL_LANCZOS3;
    }
    out.sharpenAmount = isFiniteF(in.sharpenAmount) ? clampF(in.sharpenAmount, 0.0f, 200.0f) : 0.0f;
    out.sharpenRadius = isFiniteF(in.sharpenRadius) ? clampF(in.sharpenRadius, 0.3f, 3.0f) : 1.2f;
    out.sharpenThreshold = isFiniteF(in.sharpenThreshold) ? clampF(in.sharpenThreshold, 0.0f, 20.0f) : 4.0f;
    out.overrideScaleRatio =
        (isFiniteD(in.overrideScaleRatio) && in.overrideScaleRatio > 0.0) ? in.overrideScaleRatio : 0.0;
    return out;
}

ScaleAdaptiveSpatialResult resolveScaleAdaptiveSpatial(
    int32_t srcW,
    double subH,
    int32_t dstW,
    int32_t dstH,
    const SpatialFilterParams& params) noexcept {
    const SpatialFilterParams sp = sanitizeSpatialFilterParams(params);
    double r = 1.0;
    if (sp.overrideScaleRatio > 0.0) {
        r = sp.overrideScaleRatio;
    } else {
        const double rx = (srcW > 0 && dstW > 0) ? (static_cast<double>(dstW) / static_cast<double>(srcW)) : 1.0;
        const double ry = (subH > 0.0 && dstH > 0) ? (static_cast<double>(dstH) / subH) : 1.0;
        r = minVal(rx, ry);
    }

    ScaleAdaptiveSpatialResult out{};
    out.scaleRatio = r;

    if (!sp.scaleAdaptive) {
        out.alpha = 1.0;
        if (sp.descreen > 0.0f) {
            out.effSigma = maxVal(0.3, 0.3 + (static_cast<double>(sp.descreen) / 100.0) * 2.4);
            out.hasDescreen = true;
        }
        if (sp.sharpenEnabled && sp.sharpenAmount > 0.0f) {
            out.effUsmAmount = sp.sharpenAmount;
            out.hasUsm = true;
        }
        return out;
    }

    double alpha = 0.0;
    if (r >= 0.85) {
        alpha = 0.0;
    } else if (r <= 0.55) {
        alpha = 1.0;
    } else {
        alpha = (0.85 - r) / 0.30;
    }
    out.alpha = alpha;

    if (sp.descreen > 0.0f && alpha > 0.0) {
        const double sigmaBase = 0.3 + (static_cast<double>(sp.descreen) / 100.0) * 2.4;
        const double sigmaDstCap = 0.42 * (sigmaBase / 0.90);
        const double effSigma = minVal(sigmaBase, (sigmaDstCap * alpha) / maxVal(r, 1.0e-4));
        if (effSigma >= 0.30) {
            out.effSigma = effSigma;
            out.hasDescreen = true;
        }
    }

    if (sp.sharpenEnabled && sp.sharpenAmount > 0.0f && alpha > 0.0) {
        const double rounded = floor(static_cast<double>(sp.sharpenAmount) * alpha + 0.5);
        if (rounded > 0.0) {
            out.effUsmAmount = static_cast<float>(rounded);
            out.hasUsm = true;
        }
    }

    return out;
}

double evaluateResizeKernel(double x, ResizeKernel kernel) noexcept {
    const double ax = fabs(x);
    switch (kernel) {
        case KERNEL_LANCZOS3: {
            if (ax >= 3.0) return 0.0;
            if (ax < 1.0e-6) return 1.0;
            const double a = kPi * ax;
            return (sin(a) / a) * (sin(a / 3.0) / (a / 3.0));
        }
        case KERNEL_SPLINE36: {
            if (ax < 1.0) return poly3(ax, 1.0, -3.0 / 209.0, -453.0 / 209.0, 13.0 / 11.0);
            if (ax < 2.0) return poly3(ax - 1.0, 0.0, -156.0 / 209.0, 270.0 / 209.0, -6.0 / 11.0);
            if (ax < 3.0) return poly3(ax - 2.0, 0.0, 26.0 / 209.0, -45.0 / 209.0, 1.0 / 11.0);
            return 0.0;
        }
        case KERNEL_MITCHELL: {
            if (ax < 1.0) return (7.0 * ax * ax * ax - 12.0 * ax * ax + 16.0 / 3.0) / 6.0;
            if (ax < 2.0) {
                return ((-7.0 / 3.0) * ax * ax * ax + 12.0 * ax * ax - 20.0 * ax + 32.0 / 3.0) / 6.0;
            }
            return 0.0;
        }
        case KERNEL_BICUBIC: {
            // Catmull-Rom (B = 0, C = 0.5).
            if (ax < 1.0) return (9.0 * ax * ax * ax - 15.0 * ax * ax + 6.0) / 6.0;
            if (ax < 2.0) return (-3.0 * ax * ax * ax + 15.0 * ax * ax - 24.0 * ax + 12.0) / 6.0;
            return 0.0;
        }
        case KERNEL_AREA:
            return ax < 0.5 ? 1.0 : 0.0;
        case KERNEL_BILINEAR:
        default:
            return ax < 1.0 ? 1.0 - ax : 0.0;
    }
}

double resizeKernelSupport(ResizeKernel kernel) noexcept {
    switch (kernel) {
        case KERNEL_BILINEAR:
        case KERNEL_AREA:
            return 1.0;
        case KERNEL_MITCHELL:
        case KERNEL_BICUBIC:
            return 2.0;
        case KERNEL_LANCZOS3:
        case KERNEL_SPLINE36:
        default:
            return 3.0;
    }
}

void computeEffectiveTargetSize(
    int32_t srcW,
    int32_t srcH,
    double subrectTop,
    double subrectBottom,
    int32_t reqDstW,
    int32_t reqDstH,
    bool dotKeep,
    int32_t* outDstW,
    int32_t* outDstH) noexcept {
    int32_t effW = maxVal<int32_t>(1, reqDstW);
    int32_t effH = maxVal<int32_t>(1, reqDstH);
    if (dotKeep && srcW > 0 && srcH > 0) {
        double top = 0.0;
        double bottom = static_cast<double>(srcH);
        (void)resolveSubrect(srcH, subrectTop, subrectBottom, &top, &bottom);
        const int32_t subH = maxVal<int32_t>(1, static_cast<int32_t>(floor((bottom - top) + 0.5)));
        if (effW > srcW) effW = srcW;
        if (effH > subH) effH = subH;
    }
    if (outDstW) *outDstW = effW;
    if (outDstH) *outDstH = effH;
}

int32_t computeDescreenHaloRows(float descreen) noexcept {
    const float clamped = isFiniteF(descreen) ? clampF(descreen, 0.0f, 100.0f) : 0.0f;
    if (clamped <= 0.0f) return 0;
    const double sigma = maxVal(0.3, 0.3 + (static_cast<double>(clamped) / 100.0) * 2.4);
    return maxVal<int32_t>(1, static_cast<int32_t>(ceil(3.0 * sigma)));
}

int32_t computeUsmHaloRows(bool sharpenEnabled, float sharpenAmount, float sharpenRadius) noexcept {
    if (!sharpenEnabled || !(sharpenAmount > 0.0f)) return 0;
    const float r = isFiniteF(sharpenRadius) ? clampF(sharpenRadius, 0.3f, 3.0f) : 1.2f;
    return maxVal<int32_t>(1, static_cast<int32_t>(ceil(3.0 * static_cast<double>(r))));
}

size_t estimateSpatialScratchBytes(
    int32_t srcW,
    int32_t srcH,
    int32_t dstW,
    int32_t dstH,
    const SpatialFilterParams& params) noexcept {
    const PipelinePlan plan = buildPipelinePlan(srcW, srcH, dstW, dstH, params);
    return plan.valid ? plan.scratchBytes : 0u;
}

FilterStatus runSpatialFilter(
    const uint8_t* src,
    int32_t srcW,
    int32_t srcH,
    int32_t srcStride,
    uint8_t* dst,
    int32_t dstW,
    int32_t dstH,
    int32_t dstStride,
    const SpatialFilterParams& params,
    CancelCheckFn cancelFn,
    void* cancelCtx) noexcept {
    if (!src || !dst || srcW <= 0 || srcH <= 0 || dstW <= 0 || dstH <= 0) {
        return FILTER_ERR_INVALID_ARG;
    }
    if (srcW > INT32_MAX / 4 || dstW > INT32_MAX / 4) {
        return FILTER_ERR_INVALID_ARG;
    }
    if (srcStride < srcW * 4 || dstStride < dstW * 4) {
        return FILTER_ERR_INVALID_ARG;
    }

    const PipelinePlan plan = buildPipelinePlan(srcW, srcH, dstW, dstH, params);
    if (!plan.valid) {
        return FILTER_ERR_INVALID_ARG;
    }

    // Fast path: identity copy with zero scratch allocation.
    if (plan.fastCopy) {
        const int32_t startRow = static_cast<int32_t>(floor(plan.top + 0.5));
        if (src == dst && srcStride == dstStride && startRow == 0) {
            return FILTER_OK;
        }
        for (int32_t oy = 0; oy < dstH; ++oy) {
            if ((oy & kCancelRowMask) == 0 && checkCancelled(cancelFn, cancelCtx)) {
                return FILTER_ERR_CANCELLED;
            }
            const int32_t sy = clampVal(startRow + oy, 0, srcH - 1);
            const uint8_t* sRow = src + static_cast<size_t>(sy) * static_cast<size_t>(srcStride);
            uint8_t* dRow = dst + static_cast<size_t>(oy) * static_cast<size_t>(dstStride);
            for (int32_t x = 0; x < dstW; ++x) {
                const uint8_t* sp = sRow + static_cast<size_t>(x) * 4u;
                uint8_t* dp = dRow + static_cast<size_t>(x) * 4u;
                const uint8_t a = sp[3];
                dp[0] = sp[0] > a ? a : sp[0];
                dp[1] = sp[1] > a ? a : sp[1];
                dp[2] = sp[2] > a ? a : sp[2];
                dp[3] = a;
            }
        }
        return FILTER_OK;
    }

    // Streaming filter cannot safely run in-place over aliased buffers.
    if (src == dst) {
        return FILTER_ERR_INVALID_ARG;
    }

    StreamingState st{};
    st.src = src;
    st.srcW = srcW;
    st.srcH = srcH;
    st.srcStride = srcStride;
    st.dstW = dstW;
    st.dstH = dstH;
    st.plan = plan;

    if (plan.hasDescreen) {
        (void)computeDescreenKernel(plan.effDescreenSigma, st.dKernel);
    }
    if (plan.hasUsm) {
        (void)computeUsmKernel(plan.sanitized.sharpenRadius, st.uKernel);
        const double maxHaloD = static_cast<double>(plan.uRadius);
        int32_t availTopHalo = 0;
        if (plan.top > 0.0 && plan.scaleY > 0.0) {
            const double rawTop = plan.top / plan.scaleY + 1.0e-9;
            const double clampedTop = isFiniteD(rawTop)
                ? clampD(floor(rawTop), 0.0, maxHaloD)
                : (rawTop > 0.0 ? maxHaloD : 0.0);
            availTopHalo = static_cast<int32_t>(clampedTop);
        }
        int32_t availBotHalo = 0;
        if (plan.bottom < static_cast<double>(srcH) && plan.scaleY > 0.0) {
            const double rawBot = (static_cast<double>(srcH) - plan.bottom) / plan.scaleY + 1.0e-9;
            const double clampedBot = isFiniteD(rawBot)
                ? clampD(floor(rawBot), 0.0, maxHaloD)
                : (rawBot > 0.0 ? maxHaloD : 0.0);
            availBotHalo = static_cast<int32_t>(clampedBot);
        }
        st.usmMinOy = -availTopHalo;
        st.usmMaxOy = dstH - 1 + availBotHalo;
    }

    // Allocate all ring buffers ONCE for the planned column tile size (guaranteed <= kSpatialMaxScratchBytes).
    if (plan.hasDescreen) {
        size_t count = 0;
        if (mul3OverflowSize(static_cast<size_t>(plan.dWindow), static_cast<size_t>(plan.maxSrcBandW), 4u, &count) ||
            !st.descreenRing.alloc(count)) {
            return FILTER_ERR_OOM;
        }
    }
    if (plan.hasDescreen || !plan.pointX || !plan.pointY) {
        size_t count = 0;
        if (mulOverflowSize(static_cast<size_t>(plan.maxSrcBandW), 4u, &count) ||
            !st.srcFloatRow.alloc(count)) {
            return FILTER_ERR_OOM;
        }
    }
    if (!plan.pointX) {
        if (!st.horizTaps.alloc(static_cast<size_t>(plan.maxUsmW))) {
            return FILTER_ERR_OOM;
        }
        size_t wCount = 0;
        const size_t maxTapsPerPix = static_cast<size_t>(plan.resRadiusX * 2 + 1);
        if (mulOverflowSize(static_cast<size_t>(plan.maxUsmW), maxTapsPerPix, &wCount) ||
            !st.horizWeights.alloc(wCount)) {
            return FILTER_ERR_OOM;
        }
    }
    if (!plan.pointY || !plan.pointX) {
        size_t count = 0;
        if (mul3OverflowSize(static_cast<size_t>(plan.resWindowY), static_cast<size_t>(plan.maxUsmW), 4u, &count) ||
            !st.resampleRing.alloc(count)) {
            return FILTER_ERR_OOM;
        }
    }
    if (plan.hasUsm) {
        size_t lumaRingCount = 0;
        size_t pixRingCount = 0;
        size_t stage2RowCount = 0;
        if (mulOverflowSize(static_cast<size_t>(plan.uWindow), static_cast<size_t>(plan.tileDstW), &lumaRingCount) ||
            mul3OverflowSize(static_cast<size_t>(plan.uRadius + 1), static_cast<size_t>(plan.tileDstW), 4u, &pixRingCount) ||
            mulOverflowSize(static_cast<size_t>(plan.maxUsmW), 4u, &stage2RowCount) ||
            !st.usmLumaRing.alloc(lumaRingCount) ||
            !st.usmPixRing.alloc(pixRingCount) ||
            !st.usmStage2Row.alloc(stage2RowCount) ||
            !st.usmStage2Luma.alloc(static_cast<size_t>(plan.maxUsmW))) {
            return FILTER_ERR_OOM;
        }
    }

    const float usmGain = plan.effSharpenAmount / 100.0f;
    const float usmCutoff = plan.sanitized.sharpenThreshold;

    // Stream column tiles (single tile for all normal widths; multiple seamless tiles for ultra-wide images).
    for (int32_t x0 = 0; x0 < dstW; x0 += plan.tileDstW) {
        if (checkCancelled(cancelFn, cancelCtx)) {
            return FILTER_ERR_CANCELLED;
        }

        const int32_t tileW = minVal(plan.tileDstW, dstW - x0);
        const int32_t usmX0 = maxVal<int32_t>(0, x0 - plan.uRadius);
        const int32_t usmX1 = minVal<int32_t>(dstW, x0 + tileW + plan.uRadius);
        const int32_t usmW = usmX1 - usmX0;

        int32_t srcBandX0 = 0;
        int32_t srcBandX1 = srcW;
        if (plan.identityX) {
            srcBandX0 = usmX0;
            srcBandX1 = usmX1;
        } else {
            const int32_t minBase = static_cast<int32_t>(floor((static_cast<double>(usmX0) + 0.5) * plan.scaleX));
            const int32_t maxBase = static_cast<int32_t>(floor((static_cast<double>(usmX1 - 1) + 0.5) * plan.scaleX));
            srcBandX0 = clampVal(minBase - plan.resRadiusX, 0, srcW - 1);
            srcBandX1 = clampVal(maxBase + plan.resRadiusX, 0, srcW - 1) + 1;
        }

        st.x0 = x0;
        st.tileW = tileW;
        st.usmX0 = usmX0;
        st.usmW = usmW;
        st.srcBandX0 = srcBandX0;
        st.srcBandW = srcBandX1 - srcBandX0;
        st.resetTileRings();
        st.buildHorizTapsForTile();

        if (!plan.hasUsm) {
            for (int32_t oy = 0; oy < dstH; ++oy) {
                if ((oy & kCancelRowMask) == 0 && checkCancelled(cancelFn, cancelCtx)) {
                    return FILTER_ERR_CANCELLED;
                }
                uint8_t* dstRow = dst + static_cast<size_t>(oy) * static_cast<size_t>(dstStride) +
                                  static_cast<size_t>(x0) * 4u;
                st.produceStage2RowU8(oy, dstRow);
            }
        } else {
            const int32_t uRad = plan.uRadius;
            const int32_t uWin = plan.uWindow;
            const int32_t pixSlots = uRad + 1;
            const float* lumaRowPtrs[kMaxUsmWindow];

            for (int32_t oy = 0; oy < dstH; ++oy) {
                if ((oy & kCancelRowMask) == 0 && checkCancelled(cancelFn, cancelCtx)) {
                    return FILTER_ERR_CANCELLED;
                }

                for (int32_t dy = -uRad; dy <= uRad; ++dy) {
                    lumaRowPtrs[dy + uRad] = st.ensureUsmLumaRow(oy + dy);
                }

                const uint8_t* centerRow =
                    st.usmPixRing.data() +
                    static_cast<size_t>(oy % pixSlots) * static_cast<size_t>(plan.tileDstW) * 4u;
                uint8_t* dstRow = dst + static_cast<size_t>(oy) * static_cast<size_t>(dstStride) +
                                  static_cast<size_t>(x0) * 4u;

                constexpr int32_t kBlurChunk = 64;
                float blurChunk[kBlurChunk];
                for (int32_t startX = 0; startX < tileW; startX += kBlurChunk) {
                    const int32_t chunkW = minVal(kBlurChunk, tileW - startX);
                    memset(blurChunk, 0, static_cast<size_t>(chunkW) * sizeof(float));

                    for (int32_t t = 0; t < uWin; ++t) {
                        const float* lRow = lumaRowPtrs[t] + startX;
                        const float w = st.uKernel[t];
                        int32_t j = 0;
#if defined(__aarch64__) || defined(__ARM_NEON)
                        for (; j + 4 <= chunkW; j += 4) {
                            float32x4_t acc = vld1q_f32(blurChunk + j);
                            acc = vaddq_f32(acc, vmulq_n_f32(vld1q_f32(lRow + j), w));
                            vst1q_f32(blurChunk + j, acc);
                        }
#endif
                        for (; j < chunkW; ++j) {
                            blurChunk[j] += lRow[j] * w;
                        }
                    }

                    for (int32_t j = 0; j < chunkW; ++j) {
                        const uint8_t* sp = centerRow + static_cast<size_t>(startX + j) * 4u;
                        uint8_t* dp = dstRow + static_cast<size_t>(startX + j) * 4u;
                        const uint8_t aByte = sp[3];
                        if (aByte == 0u) {
                            dp[0] = 0u;
                            dp[1] = 0u;
                            dp[2] = 0u;
                            dp[3] = 0u;
                            continue;
                        }
                        float pmR = static_cast<float>(sp[0]);
                        float pmG = static_cast<float>(sp[1]);
                        float pmB = static_cast<float>(sp[2]);
                        const float aF = static_cast<float>(aByte);
                        const float lumaPm = lumaBt709F(pmR, pmG, pmB);
                        const float delta = lumaPm - blurChunk[j];
                        if (fabsf(delta) > usmCutoff) {
                            const float adj = delta * usmGain;
                            pmR = clampF(pmR + adj, 0.0f, aF);
                            pmG = clampF(pmG + adj, 0.0f, aF);
                            pmB = clampF(pmB + adj, 0.0f, aF);
                        }
                        const uint8_t rOut = roundClampU8F(pmR);
                        const uint8_t gOut = roundClampU8F(pmG);
                        const uint8_t bOut = roundClampU8F(pmB);
                        dp[0] = rOut > aByte ? aByte : rOut;
                        dp[1] = gOut > aByte ? aByte : gOut;
                        dp[2] = bOut > aByte ? aByte : bOut;
                        dp[3] = aByte;
                    }
                }
            }
        }
    }

    return FILTER_OK;
}

} // namespace manga_filter
