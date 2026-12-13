/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// 100% pure C++17 zero-STL, zero-exception, zero-RTTI, zero-JNI/Android
// implementation of BubbleMicroUNet v2, Stage-3 barrier neck-cut & anti-sieve gate,
// Fast Guided Filter, Stage-4 white-core shave & AA-preserving hole fill, contour
// shadow, e-ink pure B&W moat/outline sticker composer, and classic CV fallback kernel.
//
// ARMv7 Cortex-A9 safety (§6.12): strictly uses vmulq_f32 + vaddq_f32 (NEVER vfmaq_f32).

#if defined(__clang__)
#pragma clang fp contract(off)
#endif

#include "bubble_micro_unet_core.h"

#include <math.h>
#include <stddef.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

#if defined(__ARM_NEON) || defined(__aarch64__)
#include <arm_neon.h>
#endif

namespace {

constexpr int32_t kInputSize = 256;
constexpr size_t kPlane256 = 256u * 256u;
// s0(16@256=1,048,576) + s1(24@128=393,216) + s2(48@64=196,608) + s3(96@32=98,304) = 1,736,704 floats
constexpr size_t kSkipBufFloats =
    16u * kPlane256 + 24u * 128u * 128u + 48u * 64u * 64u + 96u * 32u * 32u;
constexpr size_t kWorkABufFloats = 24u * kPlane256;      // 1,572,864 floats (6.0 MiB)
constexpr size_t kWorkBBufFloats = 24u * 128u * 128u;    //   393,216 floats (1.5 MiB)
constexpr float kPiF = 3.14159265358979323846f;
constexpr int32_t kMaxGuidedDim = 4096;
constexpr uint64_t kMaxGuidedPixels = 4194304ULL;
constexpr int32_t kMaxGuidedRadius = 64;
constexpr float kEdtInf = 1.0e20f;
constexpr float kEdtFiniteLimit = 1.0e18f;

inline bool mulOverflowSize(size_t a, size_t b, size_t* out) noexcept {
    if (a == 0u || b == 0u) {
        if (out) *out = 0u;
        return false;
    }
    if (a > SIZE_MAX / b) {
        return true;
    }
    if (out) *out = a * b;
    return false;
}

template <typename T>
class OwnedPodBuf {
public:
    OwnedPodBuf() noexcept : ptr_(nullptr), count_(0u) {}
    ~OwnedPodBuf() noexcept { reset(); }

    OwnedPodBuf(const OwnedPodBuf&) = delete;
    OwnedPodBuf& operator=(const OwnedPodBuf&) = delete;

    bool alloc(size_t count) noexcept {
        if (count == 0u) {
            reset();
            return true;
        }
        size_t bytes = 0u;
        if (mulOverflowSize(count, sizeof(T), &bytes)) {
            return false;
        }
        void* raw = malloc(bytes);
        if (!raw) return false;
        reset();
        ptr_ = static_cast<T*>(raw);
        count_ = count;
        return true;
    }

    bool allocZeroed(size_t count) noexcept {
        if (count == 0u) {
            reset();
            return true;
        }
        size_t bytes = 0u;
        if (mulOverflowSize(count, sizeof(T), &bytes)) {
            return false;
        }
        void* raw = calloc(count, sizeof(T));
        if (!raw) return false;
        reset();
        ptr_ = static_cast<T*>(raw);
        count_ = count;
        return true;
    }

    void reset() noexcept {
        if (ptr_) {
            free(ptr_);
            ptr_ = nullptr;
        }
        count_ = 0u;
    }

    T* data() noexcept { return ptr_; }
    const T* data() const noexcept { return ptr_; }
    size_t size() const noexcept { return count_; }
    explicit operator bool() const noexcept { return ptr_ != nullptr; }

private:
    T* ptr_;
    size_t count_;
};

inline int32_t minI32(int32_t a, int32_t b) noexcept { return a < b ? a : b; }
inline int32_t maxI32(int32_t a, int32_t b) noexcept { return a > b ? a : b; }
inline int32_t clampI32(int32_t v, int32_t lo, int32_t hi) noexcept {
    return v < lo ? lo : (v > hi ? hi : v);
}

inline bool clampValidRect(
    int32_t inX0,
    int32_t inY0,
    int32_t inX1,
    int32_t inY1,
    int32_t maxW,
    int32_t maxH,
    int32_t* outX0,
    int32_t* outY0,
    int32_t* outX1,
    int32_t* outY1) noexcept {
    const int32_t x0 = clampI32(inX0, 0, maxW);
    const int32_t y0 = clampI32(inY0, 0, maxH);
    const int32_t x1 = clampI32(inX1, x0, maxW);
    const int32_t y1 = clampI32(inY1, y0, maxH);
    *outX0 = x0;
    *outY0 = y0;
    *outX1 = x1;
    *outY1 = y1;
    return (x1 > x0) && (y1 > y0);
}

static void zeroFloatOutsideRect(
    float* buf,
    int32_t width,
    int32_t height,
    int32_t vx0,
    int32_t vy0,
    int32_t vx1,
    int32_t vy1) noexcept {
    if (vx0 == 0 && vy0 == 0 && vx1 == width && vy1 == height) return;
    const size_t w = static_cast<size_t>(width);
    for (int32_t y = 0; y < height; ++y) {
        float* row = buf + static_cast<size_t>(y) * w;
        if (y < vy0 || y >= vy1) {
            for (int32_t x = 0; x < width; ++x) row[x] = 0.0f;
        } else {
            for (int32_t x = 0; x < vx0; ++x) row[x] = 0.0f;
            for (int32_t x = vx1; x < width; ++x) row[x] = 0.0f;
        }
    }
}

static void zeroU8OutsideRect(
    uint8_t* buf,
    int32_t width,
    int32_t height,
    int32_t vx0,
    int32_t vy0,
    int32_t vx1,
    int32_t vy1) noexcept {
    if (vx0 == 0 && vy0 == 0 && vx1 == width && vy1 == height) return;
    const size_t w = static_cast<size_t>(width);
    for (int32_t y = 0; y < height; ++y) {
        uint8_t* row = buf + static_cast<size_t>(y) * w;
        if (y < vy0 || y >= vy1) {
            memset(row, 0, w);
        } else {
            if (vx0 > 0) memset(row, 0, static_cast<size_t>(vx0));
            if (vx1 < width) memset(row + static_cast<size_t>(vx1), 0, static_cast<size_t>(width - vx1));
        }
    }
}

inline float clampF(float v, float lo, float hi) noexcept {
    if (!(v >= lo)) return lo;
    if (v > hi) return hi;
    return v;
}

inline uint8_t roundClampU8(float v) noexcept {
    if (!(v > 0.0f)) return 0u;
    if (v >= 255.0f) return 255u;
    return static_cast<uint8_t>(floorf(v + 0.5f));
}

inline uint8_t premultiplyU8(uint8_t straight, uint8_t alpha) noexcept {
    if (alpha == 255u) return straight;
    if (alpha == 0u) return 0u;
    const uint32_t prod = static_cast<uint32_t>(straight) * static_cast<uint32_t>(alpha);
    const uint8_t out = static_cast<uint8_t>((prod + 127u) / 255u);
    return out > alpha ? alpha : out;
}

inline uint16_t readU16LE(const uint8_t* p) noexcept {
    return static_cast<uint16_t>(static_cast<uint16_t>(p[0]) | (static_cast<uint16_t>(p[1]) << 8));
}

inline uint32_t readU32LE(const uint8_t* p) noexcept {
    return static_cast<uint32_t>(p[0]) |
           (static_cast<uint32_t>(p[1]) << 8) |
           (static_cast<uint32_t>(p[2]) << 16) |
           (static_cast<uint32_t>(p[3]) << 24);
}

inline float readF32LE(const uint8_t* p) noexcept {
    const uint32_t bits = readU32LE(p);
    float val = 0.0f;
    memcpy(&val, &bits, sizeof(val));
    return val;
}

struct CancelProbe {
    BubbleCancelFn fn;
    void* ctx;
    const int32_t* epochPtr;
    int32_t expectedEpoch;

    bool cancelled() const noexcept {
        if (fn && fn(ctx)) return true;
        if (epochPtr && __atomic_load_n(epochPtr, __ATOMIC_RELAXED) != expectedEpoch) return true;
        return false;
    }
};

inline float siluScalar(float x) noexcept {
    if (!isfinite(x)) return (x > 0.0f) ? 80.0f : 0.0f;
    if (x <= -80.0f) return 0.0f;
    if (x >= 80.0f) return 80.0f;
    return x / (1.0f + expf(-x));
}

inline float sigmoidScalar(float x) noexcept {
    if (!isfinite(x)) return (x > 0.0f) ? 1.0f : 0.0f;
    if (x <= -80.0f) return 0.0f;
    if (x >= 80.0f) return 1.0f;
    return 1.0f / (1.0f + expf(-x));
}

inline void fillPlane(float* dst, size_t n, float val) noexcept {
#if defined(__ARM_NEON) || defined(__aarch64__)
    const float32x4_t vv = vdupq_n_f32(val);
    size_t i = 0u;
    for (; i + 16u <= n; i += 16u) {
        vst1q_f32(dst + i + 0u, vv);
        vst1q_f32(dst + i + 4u, vv);
        vst1q_f32(dst + i + 8u, vv);
        vst1q_f32(dst + i + 12u, vv);
    }
    for (; i + 4u <= n; i += 4u) {
        vst1q_f32(dst + i, vv);
    }
    for (; i < n; ++i) {
        dst[i] = val;
    }
#else
    for (size_t i = 0u; i < n; ++i) {
        dst[i] = val;
    }
#endif
}

// Pointwise multiply-accumulate: dst[i] += weight * src[i]
// Strictly uses vmulq_f32 + vaddq_f32 (NEVER vfmaq_f32 for Cortex-A9 safety).
inline void axpyPlane(float* dst, const float* src, size_t n, float weight) noexcept {
    if (weight == 0.0f) return;
#if defined(__ARM_NEON) || defined(__aarch64__)
    const float32x4_t vw = vdupq_n_f32(weight);
    size_t i = 0u;
    for (; i + 16u <= n; i += 16u) {
        float32x4_t d0 = vld1q_f32(dst + i + 0u);
        float32x4_t s0 = vld1q_f32(src + i + 0u);
        float32x4_t d1 = vld1q_f32(dst + i + 4u);
        float32x4_t s1 = vld1q_f32(src + i + 4u);
        float32x4_t d2 = vld1q_f32(dst + i + 8u);
        float32x4_t s2 = vld1q_f32(src + i + 8u);
        float32x4_t d3 = vld1q_f32(dst + i + 12u);
        float32x4_t s3 = vld1q_f32(src + i + 12u);
        vst1q_f32(dst + i + 0u, vaddq_f32(d0, vmulq_f32(s0, vw)));
        vst1q_f32(dst + i + 4u, vaddq_f32(d1, vmulq_f32(s1, vw)));
        vst1q_f32(dst + i + 8u, vaddq_f32(d2, vmulq_f32(s2, vw)));
        vst1q_f32(dst + i + 12u, vaddq_f32(d3, vmulq_f32(s3, vw)));
    }
    for (; i + 4u <= n; i += 4u) {
        float32x4_t d0 = vld1q_f32(dst + i);
        float32x4_t s0 = vld1q_f32(src + i);
        vst1q_f32(dst + i, vaddq_f32(d0, vmulq_f32(s0, vw)));
    }
    for (; i < n; ++i) {
        dst[i] += src[i] * weight;
    }
#else
    for (size_t i = 0u; i < n; ++i) {
        dst[i] += src[i] * weight;
    }
#endif
}

// Locked 2x bilinear upsampling formula (Redline #3):
//   src = clamp((dst + 0.5f) * 0.5f - 0.5f, 0.0f, float(H - 1))
static void bilinearUp2xPlane(
    const float* src,
    int32_t inH,
    int32_t inW,
    float* dst) noexcept {
    const int32_t outH = inH * 2;
    const int32_t outW = inW * 2;
    const float maxY = static_cast<float>(inH - 1);
    const float maxX = static_cast<float>(inW - 1);

    int32_t x0Tab[256];
    int32_t x1Tab[256];
    float wxTab[256];
    for (int32_t ox = 0; ox < outW; ++ox) {
        const float sx = clampF((static_cast<float>(ox) + 0.5f) * 0.5f - 0.5f, 0.0f, maxX);
        const int32_t x0 = static_cast<int32_t>(floorf(sx));
        const int32_t x1 = minI32(x0 + 1, inW - 1);
        x0Tab[ox] = x0;
        x1Tab[ox] = x1;
        wxTab[ox] = sx - static_cast<float>(x0);
    }

    for (int32_t oy = 0; oy < outH; ++oy) {
        const float sy = clampF((static_cast<float>(oy) + 0.5f) * 0.5f - 0.5f, 0.0f, maxY);
        const int32_t y0 = static_cast<int32_t>(floorf(sy));
        const int32_t y1 = minI32(y0 + 1, inH - 1);
        const float wy = sy - static_cast<float>(y0);
        const float invWy = 1.0f - wy;

        const float* row0 = src + static_cast<size_t>(y0) * static_cast<size_t>(inW);
        const float* row1 = src + static_cast<size_t>(y1) * static_cast<size_t>(inW);
        float* outRow = dst + static_cast<size_t>(oy) * static_cast<size_t>(outW);

        for (int32_t ox = 0; ox < outW; ++ox) {
            const int32_t x0 = x0Tab[ox];
            const int32_t x1 = x1Tab[ox];
            const float wx = wxTab[ox];
            const float invWx = 1.0f - wx;
            const float top = row0[x0] * invWx + row0[x1] * wx;
            const float bot = row1[x0] * invWx + row1[x1] * wx;
            outRow[ox] = top * invWy + bot * wy;
        }
    }
}

// Single-channel 3x3 depthwise convolution (pad=dilation, stride=1 or 2, dilation>=1) + bias + SiLU.
static void dwConv3x3SiluPlane(
    const float* src,
    int32_t inH,
    int32_t inW,
    int32_t stride,
    int32_t dilation,
    const float* k3x3,
    float bias,
    float* dst) noexcept {
    const int32_t outH = (stride == 2) ? (inH / 2) : inH;
    const int32_t outW = (stride == 2) ? (inW / 2) : inW;

    const float k00 = k3x3[0], k01 = k3x3[1], k02 = k3x3[2];
    const float k10 = k3x3[3], k11 = k3x3[4], k12 = k3x3[5];
    const float k20 = k3x3[6], k21 = k3x3[7], k22 = k3x3[8];

    if (stride == 1 && dilation == 1 && outH >= 3 && outW >= 4) {
        // Interior rows (1..outH-2) and interior columns (1..outW-2) vectorized with NEON.
        for (int32_t y = 0; y < outH; ++y) {
            float* outRow = dst + static_cast<size_t>(y) * static_cast<size_t>(outW);
            const bool hasTop = (y > 0);
            const bool hasBot = (y + 1 < inH);
            const float* r0 = hasTop ? (src + static_cast<size_t>(y - 1) * static_cast<size_t>(inW)) : nullptr;
            const float* r1 = src + static_cast<size_t>(y) * static_cast<size_t>(inW);
            const float* r2 = hasBot ? (src + static_cast<size_t>(y + 1) * static_cast<size_t>(inW)) : nullptr;

            // Left border x = 0
            {
                float acc = bias;
                if (hasTop) acc += r0[0] * k01 + r0[1] * k02;
                acc += r1[0] * k11 + r1[1] * k12;
                if (hasBot) acc += r2[0] * k21 + r2[1] * k22;
                outRow[0] = siluScalar(acc);
            }

            if (hasTop && hasBot) {
                int32_t x = 1;
#if defined(__ARM_NEON) || defined(__aarch64__)
                const float32x4_t vb = vdupq_n_f32(bias);
                const float32x4_t vk00 = vdupq_n_f32(k00);
                const float32x4_t vk01 = vdupq_n_f32(k01);
                const float32x4_t vk02 = vdupq_n_f32(k02);
                const float32x4_t vk10 = vdupq_n_f32(k10);
                const float32x4_t vk11 = vdupq_n_f32(k11);
                const float32x4_t vk12 = vdupq_n_f32(k12);
                const float32x4_t vk20 = vdupq_n_f32(k20);
                const float32x4_t vk21 = vdupq_n_f32(k21);
                const float32x4_t vk22 = vdupq_n_f32(k22);

                for (; x + 4 <= outW - 1; x += 4) {
                    float32x4_t acc = vb;
                    acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r0 + x - 1), vk00));
                    acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r0 + x + 0), vk01));
                    acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r0 + x + 1), vk02));
                    acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r1 + x - 1), vk10));
                    acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r1 + x + 0), vk11));
                    acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r1 + x + 1), vk12));
                    acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r2 + x - 1), vk20));
                    acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r2 + x + 0), vk21));
                    acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r2 + x + 1), vk22));
                    float tmp[4];
                    vst1q_f32(tmp, acc);
                    outRow[x + 0] = siluScalar(tmp[0]);
                    outRow[x + 1] = siluScalar(tmp[1]);
                    outRow[x + 2] = siluScalar(tmp[2]);
                    outRow[x + 3] = siluScalar(tmp[3]);
                }
#endif
                for (; x < outW - 1; ++x) {
                    const float acc = bias +
                                      r0[x - 1] * k00 + r0[x] * k01 + r0[x + 1] * k02 +
                                      r1[x - 1] * k10 + r1[x] * k11 + r1[x + 1] * k12 +
                                      r2[x - 1] * k20 + r2[x] * k21 + r2[x + 1] * k22;
                    outRow[x] = siluScalar(acc);
                }
            } else {
                for (int32_t x = 1; x < outW - 1; ++x) {
                    float acc = bias;
                    if (hasTop) acc += r0[x - 1] * k00 + r0[x] * k01 + r0[x + 1] * k02;
                    acc += r1[x - 1] * k10 + r1[x] * k11 + r1[x + 1] * k12;
                    if (hasBot) acc += r2[x - 1] * k20 + r2[x] * k21 + r2[x + 1] * k22;
                    outRow[x] = siluScalar(acc);
                }
            }

            // Right border x = outW - 1
            {
                const int32_t x = outW - 1;
                float acc = bias;
                if (hasTop) acc += r0[x - 1] * k00 + r0[x] * k01;
                acc += r1[x - 1] * k10 + r1[x] * k11;
                if (hasBot) acc += r2[x - 1] * k20 + r2[x] * k21;
                outRow[x] = siluScalar(acc);
            }
        }
        return;
    }

    // General stride / dilation path (stride == 2, dilation == 2, or tiny dimensions).
    // Strictly enforces zero padding whenever iy or ix falls outside [0, inH) x [0, inW).
    const int32_t d = dilation > 1 ? dilation : 1;
    for (int32_t oy = 0; oy < outH; ++oy) {
        const int32_t iyCenter = oy * stride;
        const int32_t iy0 = iyCenter - d;
        const int32_t iy2 = iyCenter + d;
        const bool hasTop = (iy0 >= 0 && iy0 < inH);
        const bool hasMid = (iyCenter >= 0 && iyCenter < inH);
        const bool hasBot = (iy2 >= 0 && iy2 < inH);
        const float* r0 = hasTop ? (src + static_cast<size_t>(iy0) * static_cast<size_t>(inW)) : nullptr;
        const float* r1 = hasMid ? (src + static_cast<size_t>(iyCenter) * static_cast<size_t>(inW)) : nullptr;
        const float* r2 = hasBot ? (src + static_cast<size_t>(iy2) * static_cast<size_t>(inW)) : nullptr;
        float* outRow = dst + static_cast<size_t>(oy) * static_cast<size_t>(outW);

        for (int32_t ox = 0; ox < outW; ++ox) {
            const int32_t ixCenter = ox * stride;
            const int32_t ix0 = ixCenter - d;
            const int32_t ix2 = ixCenter + d;
            const bool hasL = (ix0 >= 0 && ix0 < inW);
            const bool hasM = (ixCenter >= 0 && ixCenter < inW);
            const bool hasR = (ix2 >= 0 && ix2 < inW);

            float acc = bias;
            if (hasTop) {
                if (hasL) acc += r0[ix0] * k00;
                if (hasM) acc += r0[ixCenter] * k01;
                if (hasR) acc += r0[ix2] * k02;
            }
            if (hasMid) {
                if (hasL) acc += r1[ix0] * k10;
                if (hasM) acc += r1[ixCenter] * k11;
                if (hasR) acc += r1[ix2] * k12;
            }
            if (hasBot) {
                if (hasL) acc += r2[ix0] * k20;
                if (hasM) acc += r2[ixCenter] * k21;
                if (hasR) acc += r2[ix2] * k22;
            }
            outRow[ox] = siluScalar(acc);
        }
    }
}

// Stage 1 enc0_conv: Conv3x3(inC=4 -> outC=16, stride=1, pad=1) + bias + SiLU at 256x256.
static BubbleStatusC enc0Conv3x3Silu(
    const float* in4x256,
    const float* weights,
    const float* biases,
    float* out16x256,
    const CancelProbe& cancel) noexcept {
    constexpr int32_t inC = 4;
    constexpr int32_t outC = 16;
    constexpr int32_t H = 256;
    constexpr int32_t W = 256;
    constexpr size_t planeN = static_cast<size_t>(H) * static_cast<size_t>(W);

    for (int32_t oc = 0; oc < outC; ++oc) {
        if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
        float* dst = out16x256 + static_cast<size_t>(oc) * planeN;
        fillPlane(dst, planeN, biases[oc]);

        for (int32_t ic = 0; ic < inC; ++ic) {
            const float* src = in4x256 + static_cast<size_t>(ic) * planeN;
            const float* k = weights + (static_cast<size_t>(oc) * inC + static_cast<size_t>(ic)) * 9u;
            const float k00 = k[0], k01 = k[1], k02 = k[2];
            const float k10 = k[3], k11 = k[4], k12 = k[5];
            const float k20 = k[6], k21 = k[7], k22 = k[8];

            for (int32_t y = 0; y < H; ++y) {
                const bool hasTop = (y > 0);
                const bool hasBot = (y + 1 < H);
                const float* r0 = hasTop ? (src + static_cast<size_t>(y - 1) * W) : nullptr;
                const float* r1 = src + static_cast<size_t>(y) * W;
                const float* r2 = hasBot ? (src + static_cast<size_t>(y + 1) * W) : nullptr;
                float* outRow = dst + static_cast<size_t>(y) * W;

                // Left border x = 0
                {
                    float acc = r1[0] * k11 + r1[1] * k12;
                    if (hasTop) acc += r0[0] * k01 + r0[1] * k02;
                    if (hasBot) acc += r2[0] * k21 + r2[1] * k22;
                    outRow[0] += acc;
                }

                if (hasTop && hasBot) {
                    int32_t x = 1;
#if defined(__ARM_NEON) || defined(__aarch64__)
                    const float32x4_t vk00 = vdupq_n_f32(k00);
                    const float32x4_t vk01 = vdupq_n_f32(k01);
                    const float32x4_t vk02 = vdupq_n_f32(k02);
                    const float32x4_t vk10 = vdupq_n_f32(k10);
                    const float32x4_t vk11 = vdupq_n_f32(k11);
                    const float32x4_t vk12 = vdupq_n_f32(k12);
                    const float32x4_t vk20 = vdupq_n_f32(k20);
                    const float32x4_t vk21 = vdupq_n_f32(k21);
                    const float32x4_t vk22 = vdupq_n_f32(k22);
                    for (; x + 4 <= W - 1; x += 4) {
                        float32x4_t acc = vld1q_f32(outRow + x);
                        acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r0 + x - 1), vk00));
                        acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r0 + x + 0), vk01));
                        acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r0 + x + 1), vk02));
                        acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r1 + x - 1), vk10));
                        acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r1 + x + 0), vk11));
                        acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r1 + x + 1), vk12));
                        acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r2 + x - 1), vk20));
                        acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r2 + x + 0), vk21));
                        acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r2 + x + 1), vk22));
                        vst1q_f32(outRow + x, acc);
                    }
#endif
                    for (; x < W - 1; ++x) {
                        outRow[x] += r0[x - 1] * k00 + r0[x] * k01 + r0[x + 1] * k02 +
                                     r1[x - 1] * k10 + r1[x] * k11 + r1[x + 1] * k12 +
                                     r2[x - 1] * k20 + r2[x] * k21 + r2[x + 1] * k22;
                    }
                } else {
                    for (int32_t x = 1; x < W - 1; ++x) {
                        float acc = r1[x - 1] * k10 + r1[x] * k11 + r1[x + 1] * k12;
                        if (hasTop) acc += r0[x - 1] * k00 + r0[x] * k01 + r0[x + 1] * k02;
                        if (hasBot) acc += r2[x - 1] * k20 + r2[x] * k21 + r2[x + 1] * k22;
                        outRow[x] += acc;
                    }
                }

                // Right border x = W - 1
                {
                    constexpr int32_t x = W - 1;
                    float acc = r1[x - 1] * k10 + r1[x] * k11;
                    if (hasTop) acc += r0[x - 1] * k00 + r0[x] * k01;
                    if (hasBot) acc += r2[x - 1] * k20 + r2[x] * k21;
                    outRow[x] += acc;
                }
            }
        }

        for (size_t i = 0u; i < planeN; ++i) {
            dst[i] = siluScalar(dst[i]);
        }
    }
    return BUBBLE_STATUS_OK;
}

// DSResBlock(ch, dilation):
//   y = SiLU(DWConv3x3(x, s=1, p=dilation, d=dilation))
//   h = PWConv1x1_Linear(y)
//   out = SiLU(x + h)
static BubbleStatusC dsResBlock(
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
    float* out,
    const CancelProbe& cancel) noexcept {
    const size_t planeN = static_cast<size_t>(h) * static_cast<size_t>(w);

    for (int32_t oc = 0; oc < ch; ++oc) {
        fillPlane(out + static_cast<size_t>(oc) * planeN, planeN, pwB[oc]);
    }

    for (int32_t ic = 0; ic < ch; ++ic) {
        if ((ic & 3) == 0 && cancel.cancelled()) {
            return BUBBLE_STATUS_CANCELED;
        }
        dwConv3x3SiluPlane(
            x + static_cast<size_t>(ic) * planeN,
            h,
            w,
            1,
            dilation,
            dwW + static_cast<size_t>(ic) * 9u,
            dwB[ic],
            dwPlaneScratch);

        for (int32_t oc = 0; oc < ch; ++oc) {
            const float wt = pwW[static_cast<size_t>(oc) * static_cast<size_t>(ch) + static_cast<size_t>(ic)];
            axpyPlane(out + static_cast<size_t>(oc) * planeN, dwPlaneScratch, planeN, wt);
        }
    }

    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    for (int32_t oc = 0; oc < ch; ++oc) {
        if ((oc & 3) == 0 && cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
        const float* xPlane = x + static_cast<size_t>(oc) * planeN;
        float* dstPlane = out + static_cast<size_t>(oc) * planeN;
        for (size_t i = 0u; i < planeN; ++i) {
            dstPlane[i] = siluScalar(xPlane[i] + dstPlane[i]);
        }
    }
    return BUBBLE_STATUS_OK;
}

// Stage 9 refine_proj: PWConv1x1(cat(up2x(u1)[24], s0[16], rawX[4])[44] -> 24) + SiLU at 256x256.
static BubbleStatusC refineProj1x1Silu(
    const float* u1_24x128,
    const float* s0_16x256,
    const float* rawX_4x256,
    const float* pwW,
    const float* pwB,
    float* upPlaneScratch,
    float* out24x256,
    const CancelProbe& cancel) noexcept {
    constexpr int32_t cU1 = 24;
    constexpr int32_t cS0 = 16;
    constexpr int32_t cRaw = 4;
    constexpr int32_t inC = cU1 + cS0 + cRaw;  // 44
    constexpr int32_t outC = 24;
    constexpr size_t u1PlaneN = 128u * 128u;
    constexpr size_t planeN = kPlane256;

    for (int32_t oc = 0; oc < outC; ++oc) {
        fillPlane(out24x256 + static_cast<size_t>(oc) * planeN, planeN, pwB[oc]);
    }

    for (int32_t ic = 0; ic < inC; ++ic) {
        if ((ic & 3) == 0 && cancel.cancelled()) {
            return BUBBLE_STATUS_CANCELED;
        }
        const float* srcPlane = nullptr;
        if (ic < cU1) {
            bilinearUp2xPlane(u1_24x128 + static_cast<size_t>(ic) * u1PlaneN, 128, 128, upPlaneScratch);
            srcPlane = upPlaneScratch;
        } else if (ic < cU1 + cS0) {
            srcPlane = s0_16x256 + static_cast<size_t>(ic - cU1) * planeN;
        } else {
            srcPlane = rawX_4x256 + static_cast<size_t>(ic - (cU1 + cS0)) * planeN;
        }

        for (int32_t oc = 0; oc < outC; ++oc) {
            const float wt = pwW[static_cast<size_t>(oc) * static_cast<size_t>(inC) + static_cast<size_t>(ic)];
            axpyPlane(out24x256 + static_cast<size_t>(oc) * planeN, srcPlane, planeN, wt);
        }
    }

    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    for (int32_t oc = 0; oc < outC; ++oc) {
        if ((oc & 3) == 0 && cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
        float* plane = out24x256 + static_cast<size_t>(oc) * planeN;
        for (size_t i = 0u; i < planeN; ++i) {
            plane[i] = siluScalar(plane[i]);
        }
    }
    return BUBBLE_STATUS_OK;
}

// Channel-streaming fused DSConv (DWConv3x3 + SiLU + Conv1x1 + SiLU) with
// optional fused 2x bilinear upsampling + skip concatenation (ZERO concat copy!).
static BubbleStatusC dsConvBlock(
    const float* inA,
    int32_t cA,
    int32_t aH,
    int32_t aW,
    bool upsampleA2x,
    const float* inB,
    int32_t cB,
    int32_t outC,
    int32_t stride,
    const float* dwW,
    const float* dwB,
    const float* pwW,
    const float* pwB,
    float* upPlaneScratch,
    float* dwPlaneScratch,
    float* out,
    const CancelProbe& cancel) noexcept {
    const int32_t inC = cA + cB;
    const int32_t inH = upsampleA2x ? (aH * 2) : aH;
    const int32_t inW = upsampleA2x ? (aW * 2) : aW;
    const int32_t outH = (stride == 2) ? (inH / 2) : inH;
    const int32_t outW = (stride == 2) ? (inW / 2) : inW;
    const size_t aPlaneN = static_cast<size_t>(aH) * static_cast<size_t>(aW);
    const size_t inPlaneN = static_cast<size_t>(inH) * static_cast<size_t>(inW);
    const size_t outPlaneN = static_cast<size_t>(outH) * static_cast<size_t>(outW);

    for (int32_t oc = 0; oc < outC; ++oc) {
        fillPlane(out + static_cast<size_t>(oc) * outPlaneN, outPlaneN, pwB[oc]);
    }

    for (int32_t ic = 0; ic < inC; ++ic) {
        if ((ic & 3) == 0 && cancel.cancelled()) {
            return BUBBLE_STATUS_CANCELED;
        }
        const float* srcPlane = nullptr;
        if (ic < cA) {
            const float* rawA = inA + static_cast<size_t>(ic) * aPlaneN;
            if (upsampleA2x) {
                bilinearUp2xPlane(rawA, aH, aW, upPlaneScratch);
                srcPlane = upPlaneScratch;
            } else {
                srcPlane = rawA;
            }
        } else {
            srcPlane = inB + static_cast<size_t>(ic - cA) * inPlaneN;
        }

        dwConv3x3SiluPlane(
            srcPlane,
            inH,
            inW,
            stride,
            1,
            dwW + static_cast<size_t>(ic) * 9u,
            dwB[ic],
            dwPlaneScratch);

        for (int32_t oc = 0; oc < outC; ++oc) {
            const float w = pwW[static_cast<size_t>(oc) * static_cast<size_t>(inC) + static_cast<size_t>(ic)];
            axpyPlane(out + static_cast<size_t>(oc) * outPlaneN, dwPlaneScratch, outPlaneN, w);
        }
    }

    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    for (int32_t oc = 0; oc < outC; ++oc) {
        if ((oc & 7) == 0 && cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
        float* plane = out + static_cast<size_t>(oc) * outPlaneN;
        for (size_t i = 0u; i < outPlaneN; ++i) {
            plane[i] = siluScalar(plane[i]);
        }
    }
    return BUBBLE_STATUS_OK;
}

// -----------------------------------------------------------------------------
// Fast Separable Clamp-to-Edge Box Filter (bit-exact with Python np.cumsum f64)
// -----------------------------------------------------------------------------

static BubbleStatusC boxFilter2dClampEdge(
    const float* src,
    float* dst,
    int32_t width,
    int32_t height,
    int32_t r,
    double* prefixBuf,
    float* colStripBuf,
    const CancelProbe& cancel) noexcept {
    const size_t n = static_cast<size_t>(width) * static_cast<size_t>(height);
    if (r == 0) {
        if (src != dst) {
            memcpy(dst, src, n * sizeof(float));
        }
        return BUBBLE_STATUS_OK;
    }

    const int32_t win = 2 * r + 1;
    // Match `inv = np.float32(1.0 / (2 * r + 1))` then `* float(inv)` in Python.
    const double inv = static_cast<double>(static_cast<float>(1.0 / static_cast<double>(win)));

    // Pass 1: Horizontal clamp-to-edge box filter (src -> dst).
    const int32_t padW = width + 2 * r;
    for (int32_t y = 0; y < height; ++y) {
        if ((y & 31) == 0 && cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
        const float* inRow = src + static_cast<size_t>(y) * static_cast<size_t>(width);
        float* outRow = dst + static_cast<size_t>(y) * static_cast<size_t>(width);

        double acc = 0.0;
        prefixBuf[0] = 0.0;
        for (int32_t i = 0; i < padW; ++i) {
            const int32_t sx = clampI32(i - r, 0, width - 1);
            acc += static_cast<double>(inRow[sx]);
            prefixBuf[i + 1] = acc;
        }
        for (int32_t x = 0; x < width; ++x) {
            outRow[x] = static_cast<float>((prefixBuf[x + win] - prefixBuf[x]) * inv);
        }
    }

    // Pass 2: Vertical clamp-to-edge box filter in-place on dst using 16-column tiles.
    constexpr int32_t kColTile = 16;
    const int32_t padH = height + 2 * r;
    for (int32_t x0 = 0; x0 < width; x0 += kColTile) {
        if ((x0 & 63) == 0 && cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
        const int32_t cols = minI32(kColTile, width - x0);
        // Copy height x cols strip into contiguous colStripBuf[y * cols + c]
        for (int32_t y = 0; y < height; ++y) {
            const float* row = dst + static_cast<size_t>(y) * static_cast<size_t>(width) + x0;
            memcpy(colStripBuf + static_cast<size_t>(y) * static_cast<size_t>(cols), row,
                   static_cast<size_t>(cols) * sizeof(float));
        }

        for (int32_t c = 0; c < cols; ++c) {
            double acc = 0.0;
            prefixBuf[0] = 0.0;
            for (int32_t i = 0; i < padH; ++i) {
                const int32_t sy = clampI32(i - r, 0, height - 1);
                acc += static_cast<double>(colStripBuf[static_cast<size_t>(sy) * static_cast<size_t>(cols) + c]);
                prefixBuf[i + 1] = acc;
            }
            for (int32_t y = 0; y < height; ++y) {
                dst[static_cast<size_t>(y) * static_cast<size_t>(width) + x0 + c] =
                    static_cast<float>((prefixBuf[y + win] - prefixBuf[y]) * inv);
            }
        }
    }
    return BUBBLE_STATUS_OK;
}

// -----------------------------------------------------------------------------
// Exact O(W*H) 2D Squared Euclidean Distance Transform (Felzenszwalb-Huttenlocher)
// -----------------------------------------------------------------------------

static void edt1d(
    const float* f,
    float* d,
    int32_t n,
    int32_t* v,
    float* z) noexcept {
    int32_t k = -1;
    for (int32_t q = 0; q < n; ++q) {
        if (f[q] >= kEdtFiniteLimit) continue;
        if (k < 0) {
            k = 0;
            v[0] = q;
            z[0] = -kEdtInf;
            z[1] = kEdtInf;
            continue;
        }
        const float fq = f[q];
        const float qf = static_cast<float>(q);
        float s = 0.0f;
        while (true) {
            const int32_t vk = v[k];
            const float vkf = static_cast<float>(vk);
            s = ((fq + qf * qf) - (f[vk] + vkf * vkf)) / (2.0f * (qf - vkf));
            if (s > z[k]) break;
            --k;
            if (k < 0) break;
        }
        ++k;
        v[k] = q;
        z[k] = (k == 0) ? -kEdtInf : s;
        z[k + 1] = kEdtInf;
    }

    if (k < 0) {
        for (int32_t q = 0; q < n; ++q) {
            d[q] = kEdtInf;
        }
        return;
    }

    int32_t idx = 0;
    for (int32_t q = 0; q < n; ++q) {
        const float qf = static_cast<float>(q);
        while (z[idx + 1] < qf) {
            ++idx;
        }
        const float diff = qf - static_cast<float>(v[idx]);
        const float val = diff * diff + f[v[idx]];
        d[q] = val < kEdtInf ? val : kEdtInf;
    }
}

static BubbleStatusC computeSquaredEdt2d(
    const uint8_t* binarySeed,
    int32_t width,
    int32_t height,
    float* outDist2,
    const CancelProbe& cancel) noexcept {
    const int32_t maxDim = maxI32(width, height);
    OwnedPodBuf<float> fBuf;
    OwnedPodBuf<float> dBuf;
    OwnedPodBuf<int32_t> vBuf;
    OwnedPodBuf<float> zBuf;
    if (!fBuf.alloc(static_cast<size_t>(maxDim)) ||
        !dBuf.alloc(static_cast<size_t>(maxDim)) ||
        !vBuf.alloc(static_cast<size_t>(maxDim)) ||
        !zBuf.alloc(static_cast<size_t>(maxDim) + 1u)) {
        return BUBBLE_STATUS_OOM;
    }

    // Pass 1: Along columns
    for (int32_t x = 0; x < width; ++x) {
        if ((x & 63) == 0 && cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
        for (int32_t y = 0; y < height; ++y) {
            const size_t idx = static_cast<size_t>(y) * static_cast<size_t>(width) + static_cast<size_t>(x);
            fBuf.data()[y] = (binarySeed[idx] != 0u) ? 0.0f : kEdtInf;
        }
        edt1d(fBuf.data(), dBuf.data(), height, vBuf.data(), zBuf.data());
        for (int32_t y = 0; y < height; ++y) {
            const size_t idx = static_cast<size_t>(y) * static_cast<size_t>(width) + static_cast<size_t>(x);
            outDist2[idx] = dBuf.data()[y];
        }
    }

    // Pass 2: Along rows
    for (int32_t y = 0; y < height; ++y) {
        if ((y & 31) == 0 && cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
        float* row = outDist2 + static_cast<size_t>(y) * static_cast<size_t>(width);
        memcpy(fBuf.data(), row, static_cast<size_t>(width) * sizeof(float));
        edt1d(fBuf.data(), row, width, vBuf.data(), zBuf.data());
    }
    return BUBBLE_STATUS_OK;
}

// Extract premultiplied RGBA pixel composited over pure white paper -> BT.709 luma [0..255].
inline float premulRgbaToWhiteCompositedLuma(const uint8_t* px) noexcept {
    const uint8_t a = px[3];
    int32_t r = 255;
    int32_t g = 255;
    int32_t b = 255;
    if (a == 255u) {
        r = px[0];
        g = px[1];
        b = px[2];
    } else if (a > 0u) {
        const int32_t invA = 255 - static_cast<int32_t>(a);
        r = minI32(255, static_cast<int32_t>(px[0]) + invA);
        g = minI32(255, static_cast<int32_t>(px[1]) + invA);
        b = minI32(255, static_cast<int32_t>(px[2]) + invA);
    }
    return 0.2126f * static_cast<float>(r) +
           0.7152f * static_cast<float>(g) +
           0.0722f * static_cast<float>(b);
}

// 4-connected BFS flood fill over 256x256 binary mask from a single seed.
static int32_t floodFill4_256(
    const uint8_t* mask,
    int32_t seedX,
    int32_t seedY,
    uint8_t* outRegion,
    int32_t* queueBuf,
    int32_t* outTouchesBorders) noexcept {
    memset(outRegion, 0, kPlane256);
    if (seedX < 0 || seedX >= kInputSize || seedY < 0 || seedY >= kInputSize) {
        if (outTouchesBorders) *outTouchesBorders = 0;
        return 0;
    }
    const int32_t startIdx = seedY * kInputSize + seedX;
    if (mask[startIdx] == 0u) {
        if (outTouchesBorders) *outTouchesBorders = 0;
        return 0;
    }

    int32_t head = 0;
    int32_t tail = 0;
    queueBuf[tail++] = startIdx;
    outRegion[startIdx] = 1u;

    int32_t area = 0;
    uint8_t edgeMask = 0u;
    while (head < tail) {
        const int32_t cur = queueBuf[head++];
        ++area;
        const int32_t cx = cur & 255;
        const int32_t cy = cur >> 8;
        if (cx == 0) edgeMask |= 1u;
        if (cx == 255) edgeMask |= 2u;
        if (cy == 0) edgeMask |= 4u;
        if (cy == 255) edgeMask |= 8u;

        if (cx > 0) {
            const int32_t ni = cur - 1;
            if (mask[ni] && !outRegion[ni]) {
                outRegion[ni] = 1u;
                queueBuf[tail++] = ni;
            }
        }
        if (cx < 255) {
            const int32_t ni = cur + 1;
            if (mask[ni] && !outRegion[ni]) {
                outRegion[ni] = 1u;
                queueBuf[tail++] = ni;
            }
        }
        if (cy > 0) {
            const int32_t ni = cur - kInputSize;
            if (mask[ni] && !outRegion[ni]) {
                outRegion[ni] = 1u;
                queueBuf[tail++] = ni;
            }
        }
        if (cy < 255) {
            const int32_t ni = cur + kInputSize;
            if (mask[ni] && !outRegion[ni]) {
                outRegion[ni] = 1u;
                queueBuf[tail++] = ni;
            }
        }
    }

    if (outTouchesBorders) {
        int32_t count = 0;
        if (edgeMask & 1u) ++count;
        if (edgeMask & 2u) ++count;
        if (edgeMask & 4u) ++count;
        if (edgeMask & 8u) ++count;
        *outTouchesBorders = count;
    }
    return area;
}

static bool findNearestMaskPixel256(
    const uint8_t* mask,
    int32_t cx,
    int32_t cy,
    int32_t maxRadius,
    int32_t* outX,
    int32_t* outY) noexcept {
    cx = clampI32(cx, 0, 255);
    cy = clampI32(cy, 0, 255);
    if (mask[cy * kInputSize + cx]) {
        *outX = cx;
        *outY = cy;
        return true;
    }
    for (int32_t rad = 1; rad <= maxRadius; ++rad) {
        const int32_t y0 = maxI32(0, cy - rad);
        const int32_t y1 = minI32(255, cy + rad);
        const int32_t x0 = maxI32(0, cx - rad);
        const int32_t x1 = minI32(255, cx + rad);
        int32_t bestD2 = INT32_MAX;
        int32_t bx = -1;
        int32_t by = -1;
        for (int32_t y = y0; y <= y1; ++y) {
            for (int32_t x = x0; x <= x1; ++x) {
                if (y != y0 && y != y1 && x != x0 && x != x1) continue;
                if (mask[y * kInputSize + x]) {
                    const int32_t dx = x - cx;
                    const int32_t dy = y - cy;
                    const int32_t d2 = dx * dx + dy * dy;
                    if (d2 < bestD2) {
                        bestD2 = d2;
                        bx = x;
                        by = y;
                    }
                }
            }
        }
        if (bx >= 0) {
            *outX = bx;
            *outY = by;
            return true;
        }
    }
    return false;
}

// Fill internal holes (dark text strokes inside speech bubble) by flooding exterior from all 4 borders.
static void fillHoles256(
    const uint8_t* region,
    uint8_t* outFilled,
    uint8_t* exteriorVisited,
    int32_t* queueBuf) noexcept {
    memset(exteriorVisited, 0, kPlane256);
    int32_t head = 0;
    int32_t tail = 0;

    auto pushBorder = [&](int32_t x, int32_t y) noexcept {
        const int32_t idx = y * kInputSize + x;
        if (!region[idx] && !exteriorVisited[idx]) {
            exteriorVisited[idx] = 1u;
            queueBuf[tail++] = idx;
        }
    };

    for (int32_t x = 0; x < kInputSize; ++x) {
        pushBorder(x, 0);
        pushBorder(x, kInputSize - 1);
    }
    for (int32_t y = 1; y < kInputSize - 1; ++y) {
        pushBorder(0, y);
        pushBorder(kInputSize - 1, y);
    }

    while (head < tail) {
        const int32_t cur = queueBuf[head++];
        const int32_t cx = cur & 255;
        const int32_t cy = cur >> 8;
        if (cx > 0) {
            const int32_t ni = cur - 1;
            if (!region[ni] && !exteriorVisited[ni]) {
                exteriorVisited[ni] = 1u;
                queueBuf[tail++] = ni;
            }
        }
        if (cx < 255) {
            const int32_t ni = cur + 1;
            if (!region[ni] && !exteriorVisited[ni]) {
                exteriorVisited[ni] = 1u;
                queueBuf[tail++] = ni;
            }
        }
        if (cy > 0) {
            const int32_t ni = cur - kInputSize;
            if (!region[ni] && !exteriorVisited[ni]) {
                exteriorVisited[ni] = 1u;
                queueBuf[tail++] = ni;
            }
        }
        if (cy < 255) {
            const int32_t ni = cur + kInputSize;
            if (!region[ni] && !exteriorVisited[ni]) {
                exteriorVisited[ni] = 1u;
                queueBuf[tail++] = ni;
            }
        }
    }

    for (size_t i = 0u; i < kPlane256; ++i) {
        outFilled[i] = exteriorVisited[i] ? 0u : 1u;
    }
}

// Synthesizes a smooth rounded-capsule soft envelope [0..1] over [x0..x1, y0..y1].
static void renderRoundedCapsuleMask256(
    float x0,
    float y0,
    float x1,
    float y1,
    float* outProb256) noexcept {
    const float w = (x1 - x0) > 16.0f ? (x1 - x0) : 16.0f;
    const float h = (y1 - y0) > 16.0f ? (y1 - y0) : 16.0f;
    const float cx = 0.5f * (x0 + x1);
    const float cy = 0.5f * (y0 + y1);
    const float halfW = 0.5f * w;
    const float halfH = 0.5f * h;
    const float cornerR = clampF(0.32f * (w < h ? w : h), 8.0f, 38.0f);
    const float innerW = (halfW - cornerR) > 0.0f ? (halfW - cornerR) : 0.0f;
    const float innerH = (halfH - cornerR) > 0.0f ? (halfH - cornerR) : 0.0f;

    for (int32_t y = 0; y < kInputSize; ++y) {
        const float dy = fabsf(static_cast<float>(y) - cy) - innerH;
        const float qy = dy > 0.0f ? dy : 0.0f;
        float* row = outProb256 + static_cast<size_t>(y) * kInputSize;
        for (int32_t x = 0; x < kInputSize; ++x) {
            const float dx = fabsf(static_cast<float>(x) - cx) - innerW;
            const float qx = dx > 0.0f ? dx : 0.0f;
            const float outside = sqrtf(qx * qx + qy * qy);
            const float inside = (dx > dy ? dx : dy);
            const float signedDist = outside + (inside < 0.0f ? inside : 0.0f) - cornerR;
            // Smooth 4px soft ramp across boundary
            row[x] = clampF(0.5f - signedDist * 0.25f, 0.0f, 1.0f);
        }
    }
}

// 3-pass separable zero-padded box blur (for drop shadow).
static BubbleStatusC boxBlur3PassZeroPad(
    float* data,
    int32_t width,
    int32_t height,
    int32_t radius,
    const CancelProbe& cancel) noexcept {
    if (radius <= 0) return BUBBLE_STATUS_OK;
    const int32_t r = clampI32(radius, 1, 32);
    const int32_t win = 2 * r + 1;
    const float inv = 1.0f / static_cast<float>(win);

    const int32_t maxDim = maxI32(width, height);
    OwnedPodBuf<float> lineBuf;
    if (!lineBuf.alloc(static_cast<size_t>(maxDim))) {
        return BUBBLE_STATUS_OOM;
    }

    for (int32_t pass = 0; pass < 3; ++pass) {
        // Horizontal
        for (int32_t y = 0; y < height; ++y) {
            if ((y & 31) == 0 && cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
            float* row = data + static_cast<size_t>(y) * static_cast<size_t>(width);
            memcpy(lineBuf.data(), row, static_cast<size_t>(width) * sizeof(float));
            double sum = 0.0;
            const int32_t initEnd = minI32(r, width - 1);
            for (int32_t k = 0; k <= initEnd; ++k) {
                sum += static_cast<double>(lineBuf.data()[k]);
            }
            for (int32_t x = 0; x < width; ++x) {
                row[x] = static_cast<float>(sum) * inv;
                const int32_t removeIdx = x - r;
                const int32_t addIdx = x + r + 1;
                if (removeIdx >= 0) sum -= static_cast<double>(lineBuf.data()[removeIdx]);
                if (addIdx < width) sum += static_cast<double>(lineBuf.data()[addIdx]);
            }
        }
        // Vertical
        for (int32_t x = 0; x < width; ++x) {
            if ((x & 63) == 0 && cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
            for (int32_t y = 0; y < height; ++y) {
                lineBuf.data()[y] = data[static_cast<size_t>(y) * static_cast<size_t>(width) + static_cast<size_t>(x)];
            }
            double sum = 0.0;
            const int32_t initEnd = minI32(r, height - 1);
            for (int32_t k = 0; k <= initEnd; ++k) {
                sum += static_cast<double>(lineBuf.data()[k]);
            }
            for (int32_t y = 0; y < height; ++y) {
                data[static_cast<size_t>(y) * static_cast<size_t>(width) + static_cast<size_t>(x)] =
                    static_cast<float>(sum) * inv;
                const int32_t removeIdx = y - r;
                const int32_t addIdx = y + r + 1;
                if (removeIdx >= 0) sum -= static_cast<double>(lineBuf.data()[removeIdx]);
                if (addIdx < height) sum += static_cast<double>(lineBuf.data()[addIdx]);
            }
        }
    }
    return BUBBLE_STATUS_OK;
}

}  // namespace

extern "C" {

uint32_t bubbleComputeCrc32(const uint8_t* data, size_t len) {
    if (!data && len > 0u) return 0u;
    uint32_t crc = 0xFFFFFFFFu;
    for (size_t i = 0u; i < len; ++i) {
        crc ^= static_cast<uint32_t>(data[i]);
        for (int bit = 0; bit < 8; ++bit) {
            const uint32_t mask = static_cast<uint32_t>(-static_cast<int32_t>(crc & 1u));
            crc = (crc >> 1) ^ (0xEDB88320u & mask);
        }
    }
    return crc ^ 0xFFFFFFFFu;
}

float bubbleUnpackFp16ToFloat(uint16_t bits) {
    const uint32_t sign = static_cast<uint32_t>(bits >> 15) & 1u;
    uint32_t exp = static_cast<uint32_t>(bits >> 10) & 0x1Fu;
    uint32_t mant = static_cast<uint32_t>(bits) & 0x3FFu;
    uint32_t outBits = 0u;

    if (exp == 0u) {
        if (mant == 0u) {
            outBits = sign << 31;
        } else {
            // Subnormal half -> normalized float32
            uint32_t e = 113u;  // 127 - 14
            while ((mant & 0x400u) == 0u) {
                mant <<= 1;
                --e;
            }
            mant &= 0x3FFu;
            outBits = (sign << 31) | (e << 23) | (mant << 13);
        }
    } else if (exp == 31u) {
        outBits = (sign << 31) | 0x7F800000u | (mant << 13);
    } else {
        outBits = (sign << 31) | ((exp + 112u) << 23) | (mant << 13);
    }

    float result = 0.0f;
    memcpy(&result, &outBits, sizeof(result));
    return result;
}

void bubbleMicroUNetModelInit(BubbleMicroUNetModelC* model) {
    if (!model) return;
    model->weights = nullptr;
    model->biases = nullptr;
    model->crc32 = 0u;
    model->loaded = 0u;
}

void bubbleMicroUNetModelFree(BubbleMicroUNetModelC* model) {
    if (!model) return;
    free(model->weights);
    free(model->biases);
    model->weights = nullptr;
    model->biases = nullptr;
    model->crc32 = 0u;
    model->loaded = 0u;
}

BubbleStatusC bubbleMicroUNetModelLoad(
    BubbleMicroUNetModelC* model,
    const uint8_t* data,
    size_t sizeBytes) {
    if (!model || !data || sizeBytes != BUBBLE_MABM_FILE_BYTES) {
        if (model) bubbleMicroUNetModelFree(model);
        return BUBBLE_STATUS_INVALID_ARG;
    }

    // Validate 64-byte header (<4sIIIIII36x)
    if (data[0] != 'M' || data[1] != 'A' || data[2] != 'B' || data[3] != 'M') {
        bubbleMicroUNetModelFree(model);
        return BUBBLE_STATUS_INVALID_ARG;
    }
    const uint32_t version = readU32LE(data + 4);
    const uint32_t archId = readU32LE(data + 8);
    const uint32_t inputSize = readU32LE(data + 12);
    const uint32_t weightCount = readU32LE(data + 16);
    const uint32_t biasCount = readU32LE(data + 20);
    const uint32_t expectedCrc = readU32LE(data + 24);

    if (version != BUBBLE_MABM_VERSION ||
        archId != BUBBLE_MABM_ARCH_ID ||
        inputSize != BUBBLE_MABM_INPUT_SIZE ||
        weightCount != BUBBLE_MABM_WEIGHT_COUNT ||
        biasCount != BUBBLE_MABM_BIAS_COUNT) {
        bubbleMicroUNetModelFree(model);
        return BUBBLE_STATUS_INVALID_ARG;
    }

    const uint8_t* payload = data + BUBBLE_MABM_HEADER_BYTES;
    const size_t payloadBytes = sizeBytes - BUBBLE_MABM_HEADER_BYTES;
    const uint32_t actualCrc = bubbleComputeCrc32(payload, payloadBytes);
    if (actualCrc != expectedCrc) {
        bubbleMicroUNetModelFree(model);
        return BUBBLE_STATUS_INVALID_ARG;
    }

    size_t wBytes = 0u;
    size_t bBytes = 0u;
    if (mulOverflowSize(static_cast<size_t>(weightCount), sizeof(float), &wBytes) ||
        mulOverflowSize(static_cast<size_t>(biasCount), sizeof(float), &bBytes)) {
        bubbleMicroUNetModelFree(model);
        return BUBBLE_STATUS_OOM;
    }

    float* weights = static_cast<float*>(malloc(wBytes));
    float* biases = static_cast<float*>(malloc(bBytes));
    if (!weights || !biases) {
        free(weights);
        free(biases);
        bubbleMicroUNetModelFree(model);
        return BUBBLE_STATUS_OOM;
    }

    const uint8_t* wSrc = payload;
    for (uint32_t i = 0u; i < weightCount; ++i) {
        const float v = bubbleUnpackFp16ToFloat(readU16LE(wSrc + static_cast<size_t>(i) * 2u));
        if (!isfinite(v)) {
            free(weights);
            free(biases);
            bubbleMicroUNetModelFree(model);
            return BUBBLE_STATUS_INVALID_ARG;
        }
        weights[i] = v;
    }

    const uint8_t* bSrc = payload + static_cast<size_t>(weightCount) * 2u;
    for (uint32_t i = 0u; i < biasCount; ++i) {
        const float v = readF32LE(bSrc + static_cast<size_t>(i) * 4u);
        if (!isfinite(v)) {
            free(weights);
            free(biases);
            bubbleMicroUNetModelFree(model);
            return BUBBLE_STATUS_INVALID_ARG;
        }
        biases[i] = v;
    }

    bubbleMicroUNetModelFree(model);
    model->weights = weights;
    model->biases = biases;
    model->crc32 = actualCrc;
    model->loaded = 1u;
    return BUBBLE_STATUS_OK;
}

void bubbleMicroUNetArenaInit(BubbleMicroUNetArenaC* arena) {
    if (!arena) return;
    arena->bufSkip = nullptr;
    arena->workA = nullptr;
    arena->workB = nullptr;
    arena->upPlane = nullptr;
    arena->dwPlane = nullptr;
    arena->allocated = 0u;
}

void bubbleMicroUNetArenaFree(BubbleMicroUNetArenaC* arena) {
    if (!arena) return;
    free(arena->bufSkip);
    free(arena->workA);
    free(arena->workB);
    free(arena->upPlane);
    free(arena->dwPlane);
    arena->bufSkip = nullptr;
    arena->workA = nullptr;
    arena->workB = nullptr;
    arena->upPlane = nullptr;
    arena->dwPlane = nullptr;
    arena->allocated = 0u;
}

BubbleStatusC bubbleMicroUNetArenaEnsure(BubbleMicroUNetArenaC* arena) {
    if (!arena) return BUBBLE_STATUS_INVALID_ARG;
    if (arena->allocated && arena->bufSkip && arena->workA && arena->workB &&
        arena->upPlane && arena->dwPlane) {
        return BUBBLE_STATUS_OK;
    }
    bubbleMicroUNetArenaFree(arena);

    size_t skipBytes = 0u, workABytes = 0u, workBBytes = 0u, planeBytes = 0u;
    if (mulOverflowSize(kSkipBufFloats, sizeof(float), &skipBytes) ||
        mulOverflowSize(kWorkABufFloats, sizeof(float), &workABytes) ||
        mulOverflowSize(kWorkBBufFloats, sizeof(float), &workBBytes) ||
        mulOverflowSize(kPlane256, sizeof(float), &planeBytes)) {
        return BUBBLE_STATUS_OOM;
    }

    arena->bufSkip = static_cast<float*>(malloc(skipBytes));
    arena->workA = static_cast<float*>(malloc(workABytes));
    arena->workB = static_cast<float*>(malloc(workBBytes));
    arena->upPlane = static_cast<float*>(malloc(planeBytes));
    arena->dwPlane = static_cast<float*>(malloc(planeBytes));
    if (!arena->bufSkip || !arena->workA || !arena->workB ||
        !arena->upPlane || !arena->dwPlane) {
        bubbleMicroUNetArenaFree(arena);
        return BUBBLE_STATUS_OOM;
    }
    arena->allocated = 1u;
    return BUBBLE_STATUS_OK;
}

BubbleStatusC bubbleBuildMicroUNetInputRgba256(
    const uint8_t* rgba256,
    int32_t strideBytes,
    float tapX256,
    float tapY256,
    uint8_t invertLuma,
    float* outInput4x256x256) {
    if (!rgba256 || !outInput4x256x256 || strideBytes < kInputSize * 4) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    if (!isfinite(tapX256) || !isfinite(tapY256)) {
        tapX256 = 128.0f;
        tapY256 = 128.0f;
    }

    float* chR = outInput4x256x256 + 0u * kPlane256;
    float* chG = outInput4x256x256 + 1u * kPlane256;
    float* chB = outInput4x256x256 + 2u * kPlane256;
    float* chT = outInput4x256x256 + 3u * kPlane256;

    const float inv255 = 1.0f / 255.0f;

    // Temporary cavity buffers via OwnedPodBuf; on OOM safely degrade to validCavity = false.
    OwnedPodBuf<uint8_t> whiteBuf;
    OwnedPodBuf<uint8_t> whiteCoreBuf;
    OwnedPodBuf<uint8_t> compCoreBuf;
    OwnedPodBuf<uint8_t> cavHintBuf;
    OwnedPodBuf<int32_t> queueBuf;
    const bool hasCavityBufs =
        whiteBuf.alloc(kPlane256) &&
        whiteCoreBuf.alloc(kPlane256) &&
        compCoreBuf.allocZeroed(kPlane256) &&
        cavHintBuf.alloc(kPlane256) &&
        queueBuf.alloc(kPlane256);

    uint8_t* white = hasCavityBufs ? whiteBuf.data() : nullptr;

    // 1. Composite onto white paper, apply optional invertLuma, emit planar RGB [0..1].
    // 2. Compute integer luma = (54*r + 183*g + 19*b + 128) >> 8, white = (luma >= 192).
    for (int32_t y = 0; y < kInputSize; ++y) {
        const uint8_t* row = rgba256 + static_cast<size_t>(y) * static_cast<size_t>(strideBytes);
        const size_t rowOff = static_cast<size_t>(y) * kInputSize;

        for (int32_t x = 0; x < kInputSize; ++x) {
            const uint8_t* px = row + static_cast<size_t>(x) * 4u;
            const uint8_t a = px[3];
            int32_t r = 255;
            int32_t g = 255;
            int32_t b = 255;
            if (a == 255u) {
                r = px[0];
                g = px[1];
                b = px[2];
            } else if (a > 0u) {
                const int32_t invA = 255 - static_cast<int32_t>(a);
                r = minI32(255, static_cast<int32_t>(px[0]) + invA);
                g = minI32(255, static_cast<int32_t>(px[1]) + invA);
                b = minI32(255, static_cast<int32_t>(px[2]) + invA);
            }
            if (invertLuma) {
                r = 255 - r;
                g = 255 - g;
                b = 255 - b;
            }
            const size_t idx = rowOff + static_cast<size_t>(x);
            chR[idx] = static_cast<float>(r) * inv255;
            chG[idx] = static_cast<float>(g) * inv255;
            chB[idx] = static_cast<float>(b) * inv255;
            if (white) {
                const int32_t luma = (54 * r + 183 * g + 19 * b + 128) >> 8;
                white[idx] = (luma >= static_cast<int32_t>(BUBBLE_MABM_CAV_WHITE_LUMA_MIN)) ? 1u : 0u;
            }
        }
    }

    bool validCavity = false;
    float cxEff = tapX256;
    float cyEff = tapY256;
    uint8_t* cavHint = nullptr;

    if (hasCavityBufs) {
        // 3. 1px 4-neighbor pre-erosion on interior [1..254] to seal 45-deg AA gray seams;
        //    outer 1px border ring preserves white[].
        uint8_t* whiteCore = whiteCoreBuf.data();
        memcpy(whiteCore, white, kInputSize);
        memcpy(whiteCore + static_cast<size_t>(kInputSize - 1) * kInputSize,
               white + static_cast<size_t>(kInputSize - 1) * kInputSize,
               kInputSize);
        for (int32_t y = 1; y < kInputSize - 1; ++y) {
            const size_t rowOff = static_cast<size_t>(y) * kInputSize;
            whiteCore[rowOff] = white[rowOff];
            whiteCore[rowOff + (kInputSize - 1)] = white[rowOff + (kInputSize - 1)];
            for (int32_t x = 1; x < kInputSize - 1; ++x) {
                const size_t idx = rowOff + static_cast<size_t>(x);
                whiteCore[idx] =
                    (white[idx] && white[idx - 1u] && white[idx + 1u] &&
                     white[idx - kInputSize] && white[idx + kInputSize])
                        ? 1u
                        : 0u;
            }
        }

        // 4. Seed localization (strictly smallest d2 in row-major [-12..+12]) & 4-connected BFS.
        const int32_t itx = clampI32(static_cast<int32_t>(floorf(tapX256 + 0.5f)), 0, 255);
        const int32_t ity = clampI32(static_cast<int32_t>(floorf(tapY256 + 0.5f)), 0, 255);
        bool found = false;
        int32_t sx = itx;
        int32_t sy = ity;
        if (whiteCore[ity * kInputSize + itx] == 1u) {
            found = true;
        } else {
            const int32_t py0 = maxI32(0, ity - 12);
            const int32_t py1 = minI32(255, ity + 12);
            const int32_t px0 = maxI32(0, itx - 12);
            const int32_t px1 = minI32(255, itx + 12);
            int32_t bestD2 = INT32_MAX;
            for (int32_t py = py0; py <= py1; ++py) {
                const size_t rowOff = static_cast<size_t>(py) * kInputSize;
                const int32_t dy = py - ity;
                const int32_t dy2 = dy * dy;
                for (int32_t px = px0; px <= px1; ++px) {
                    if (whiteCore[rowOff + static_cast<size_t>(px)] == 1u) {
                        const int32_t dx = px - itx;
                        const int32_t d2 = dx * dx + dy2;
                        if (d2 < bestD2) {
                            bestD2 = d2;
                            sx = px;
                            sy = py;
                            found = true;
                        }
                    }
                }
            }
        }

        if (found) {
            uint8_t* compCore = compCoreBuf.data();
            int32_t* q = queueBuf.data();
            int32_t head = 0;
            int32_t tail = 0;
            const int32_t startIdx = sy * kInputSize + sx;
            compCore[startIdx] = 1u;
            q[tail++] = startIdx;

            int32_t areaCore = 0;
            int32_t minX = 255;
            int32_t maxX = 0;
            int32_t minY = 255;
            int32_t maxY = 0;
            int64_t sumX = 0;
            int64_t sumY = 0;

            while (head < tail) {
                const int32_t cur = q[head++];
                const int32_t cx = cur & 255;
                const int32_t cy = cur >> 8;
                ++areaCore;
                if (cx < minX) minX = cx;
                if (cx > maxX) maxX = cx;
                if (cy < minY) minY = cy;
                if (cy > maxY) maxY = cy;
                sumX += static_cast<int64_t>(cx);
                sumY += static_cast<int64_t>(cy);

                if (cx > 0) {
                    const int32_t ni = cur - 1;
                    if (whiteCore[ni] && !compCore[ni]) {
                        compCore[ni] = 1u;
                        q[tail++] = ni;
                    }
                }
                if (cx < 255) {
                    const int32_t ni = cur + 1;
                    if (whiteCore[ni] && !compCore[ni]) {
                        compCore[ni] = 1u;
                        q[tail++] = ni;
                    }
                }
                if (cy > 0) {
                    const int32_t ni = cur - kInputSize;
                    if (whiteCore[ni] && !compCore[ni]) {
                        compCore[ni] = 1u;
                        q[tail++] = ni;
                    }
                }
                if (cy < 255) {
                    const int32_t ni = cur + kInputSize;
                    if (whiteCore[ni] && !compCore[ni]) {
                        compCore[ni] = 1u;
                        q[tail++] = ni;
                    }
                }
            }

            // 5. Broken-outline leak guard & dark-bubble guard.
            const bool spansLR = (minX <= 1 && maxX >= 254);
            const bool spansTB = (minY <= 1 && maxY >= 254);
            if (areaCore >= 48 && areaCore <= 44000 && !spansLR && !spansTB) {
                validCavity = true;
                // Must use double FP division (forbids 64-bit soft integer div __aeabi_ldivmod on ARMv7).
                const float meanX = static_cast<float>(static_cast<double>(sumX) / static_cast<double>(areaCore));
                const float meanY = static_cast<float>(static_cast<double>(sumY) / static_cast<double>(areaCore));
                cxEff = (1.0f - BUBBLE_MABM_CAV_PULL_ALPHA) * tapX256 + BUBBLE_MABM_CAV_PULL_ALPHA * meanX;
                cyEff = (1.0f - BUBBLE_MABM_CAV_PULL_ALPHA) * tapY256 + BUBBLE_MABM_CAV_PULL_ALPHA * meanY;

                // Separable 5x5 square dilation (radius 2) of compCore -> cavHint.
                // Reuse whiteBuf as horizontal 1D OR intermediate (white[] no longer needed).
                uint8_t* tmpH = whiteBuf.data();
                for (int32_t y = 0; y < kInputSize; ++y) {
                    const uint8_t* srcRow = compCore + static_cast<size_t>(y) * kInputSize;
                    uint8_t* dstRow = tmpH + static_cast<size_t>(y) * kInputSize;
                    for (int32_t x = 0; x < kInputSize; ++x) {
                        const int32_t x0 = maxI32(0, x - 2);
                        const int32_t x1 = minI32(255, x + 2);
                        uint8_t hit = 0u;
                        for (int32_t kx = x0; kx <= x1; ++kx) {
                            if (srcRow[kx]) {
                                hit = 1u;
                                break;
                            }
                        }
                        dstRow[x] = hit;
                    }
                }
                cavHint = cavHintBuf.data();
                for (int32_t y = 0; y < kInputSize; ++y) {
                    const int32_t y0 = maxI32(0, y - 2);
                    const int32_t y1 = minI32(255, y + 2);
                    uint8_t* dstRow = cavHint + static_cast<size_t>(y) * kInputSize;
                    for (int32_t x = 0; x < kInputSize; ++x) {
                        uint8_t hit = 0u;
                        for (int32_t ky = y0; ky <= y1; ++ky) {
                            if (tmpH[static_cast<size_t>(ky) * kInputSize + static_cast<size_t>(x)]) {
                                hit = 1u;
                                break;
                            }
                        }
                        dstRow[x] = hit;
                    }
                }
            }
        }
    }

    // 6. Synthesize Channel-4 in pure float32 (exact match to Python & Web TS).
    const float denomNear = 2.0f * BUBBLE_MABM_TAP_SIGMA_NEAR * BUBBLE_MABM_TAP_SIGMA_NEAR;
    const float denomFar = 2.0f * BUBBLE_MABM_TAP_SIGMA_FAR * BUBBLE_MABM_TAP_SIGMA_FAR;
    for (int32_t y = 0; y < kInputSize; ++y) {
        const float yf = static_cast<float>(y);
        const float dyTap = yf - tapY256;
        const float dyTap2 = dyTap * dyTap;
        const float dyEff = yf - cyEff;
        const float dyEff2 = dyEff * dyEff;
        const size_t rowOff = static_cast<size_t>(y) * kInputSize;
        for (int32_t x = 0; x < kInputSize; ++x) {
            const float xf = static_cast<float>(x);
            const float dxTap = xf - tapX256;
            const float d2Tap = dxTap * dxTap + dyTap2;
            const float dxEff = xf - cxEff;
            const float d2Eff = dxEff * dxEff + dyEff2;
            const size_t idx = rowOff + static_cast<size_t>(x);
            const float cavAdd =
                (validCavity && cavHint != nullptr && cavHint[idx] != 0u) ? BUBBLE_MABM_TAP_WEIGHT_CAV : 0.0f;
            chT[idx] = BUBBLE_MABM_TAP_WEIGHT_NEAR * expf(-d2Tap / denomNear) +
                       BUBBLE_MABM_TAP_WEIGHT_FAR * expf(-d2Eff / denomFar) +
                       cavAdd;
        }
    }
    return BUBBLE_STATUS_OK;
}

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
    float* out) {
    if (!x || !dwW || !dwB || !pwW || !pwB || !dwPlaneScratch || !out ||
        ch <= 0 || h <= 0 || w <= 0 || dilation < 1) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    const CancelProbe noCancel{nullptr, nullptr, nullptr, 0};
    return dsResBlock(x, ch, h, w, dilation, dwW, dwB, pwW, pwB, dwPlaneScratch, out, noCancel);
}

BubbleStatusC bubbleMicroUNetForward(
    const BubbleMicroUNetModelC* model,
    BubbleMicroUNetArenaC* arena,
    const float* input4x256x256,
    float* outProb256x256,
    BubbleCancelFn cancelFn,
    void* cancelCtx,
    const int32_t* activeEpochPtr,
    int32_t expectedEpoch) {
    if (!model || !model->loaded || !model->weights || !model->biases ||
        !input4x256x256 || !outProb256x256) {
        return BUBBLE_STATUS_INVALID_ARG;
    }

    const CancelProbe cancel{cancelFn, cancelCtx, activeEpochPtr, expectedEpoch};
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    BubbleMicroUNetArenaC localArena;
    bubbleMicroUNetArenaInit(&localArena);
    BubbleMicroUNetArenaC* useArena = arena ? arena : &localArena;
    BubbleStatusC st = bubbleMicroUNetArenaEnsure(useArena);
    if (st != BUBBLE_STATUS_OK) {
        bubbleMicroUNetArenaFree(&localArena);
        return st;
    }

    // Partition bufSkip (1,736,704 floats) across all 4 encoder skips:
    //   s0(16@256 = 1,048,576) + s1(24@128 = 393,216) + s2(48@64 = 196,608) + s3(96@32 = 98,304)
    // Once refine_proj writes r(24@256 = 1,572,864) into workA, s0..s3 are all dead and
    // bufSkip is reused for refine_res1(24@256) ping-pong!
    float* s0 = useArena->bufSkip;                                       // 1,048,576
    float* s1 = s0 + static_cast<size_t>(16u * kPlane256);               //   393,216
    float* s2 = s1 + static_cast<size_t>(24u * 128u * 128u);             //   196,608
    float* s3 = s2 + static_cast<size_t>(48u * 64u * 64u);               //    98,304
    float* workA = useArena->workA;                                      // 1,572,864
    float* workB = useArena->workB;                                      //   393,216
    float* upPlane = useArena->upPlane;                                  //    65,536
    float* dwPlane = useArena->dwPlane;                                  //    65,536

    const float* W = model->weights;
    const float* B = model->biases;
    size_t wi = 0u;
    size_t bi = 0u;

    auto runDs = [&](const float* inA, int32_t cA, int32_t aH, int32_t aW, bool upA,
                     const float* inB, int32_t cB, int32_t outC, int32_t stride,
                     float* dst) noexcept -> BubbleStatusC {
        const int32_t inC = cA + cB;
        const float* dwW = W + wi;
        wi += static_cast<size_t>(inC) * 9u;
        const float* dwB = B + bi;
        bi += static_cast<size_t>(inC);
        const float* pwW = W + wi;
        wi += static_cast<size_t>(outC) * static_cast<size_t>(inC);
        const float* pwB = B + bi;
        bi += static_cast<size_t>(outC);
        return dsConvBlock(inA, cA, aH, aW, upA, inB, cB, outC, stride,
                           dwW, dwB, pwW, pwB, upPlane, dwPlane, dst, cancel);
    };

    auto runRes = [&](const float* src, int32_t ch, int32_t h, int32_t w, int32_t dilation,
                      float* dst) noexcept -> BubbleStatusC {
        const float* dwW = W + wi;
        wi += static_cast<size_t>(ch) * 9u;
        const float* dwB = B + bi;
        bi += static_cast<size_t>(ch);
        const float* pwW = W + wi;
        wi += static_cast<size_t>(ch) * static_cast<size_t>(ch);
        const float* pwB = B + bi;
        bi += static_cast<size_t>(ch);
        return dsResBlock(src, ch, h, w, dilation, dwW, dwB, pwW, pwB, dwPlane, dst, cancel);
    };

    // 1. enc0 (256x256): Conv3x3(4->16, s=1, p=1) + SiLU -> DSResBlock(16, d=1) => s0
    {
        const float* e0w = W + wi;
        wi += 16u * 4u * 9u;
        const float* e0b = B + bi;
        bi += 16u;
        st = enc0Conv3x3Silu(input4x256x256, e0w, e0b, workA, cancel);
        if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
        st = runRes(workA, 16, 256, 256, 1, s0);
        if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
    }

    // 2. enc1 (128x128): DSConv(16->24, s=2) -> DSResBlock(24, d=1) => s1
    st = runDs(s0, 16, 256, 256, false, nullptr, 0, 24, 2, workA);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
    st = runRes(workA, 24, 128, 128, 1, s1);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }

    // 3. enc2 (64x64): DSConv(24->48, s=2) -> DSResBlock(48, d=1) => s2
    st = runDs(s1, 24, 128, 128, false, nullptr, 0, 48, 2, workA);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
    st = runRes(workA, 48, 64, 64, 1, s2);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }

    // 4. enc3 (32x32): DSConv(48->96, s=2) -> DSResBlock(96, d=1) => s3
    st = runDs(s2, 48, 64, 64, false, nullptr, 0, 96, 2, workA);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
    st = runRes(workA, 96, 32, 32, 1, s3);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }

    // 5. bot (16x16): DSConv(96->128, s=2) -> DSResBlock(128, d=2) -> DSResBlock(128, d=4) => workA
    st = runDs(s3, 96, 32, 32, false, nullptr, 0, 128, 2, workA);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
    st = runRes(workA, 128, 16, 16, 2, workB);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
    st = runRes(workB, 128, 16, 16, 4, workA);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }

    // 6. dec3 (32x32): DSConv(cat(up2x(b), s3)[224] -> 96, s=1) => workB (u3)
    st = runDs(workA, 128, 16, 16, true, s3, 96, 96, 1, workB);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }

    // 7. dec2 (64x64): DSConv(cat(up2x(u3), s2)[144] -> 48, s=1) => workA (u2)
    st = runDs(workB, 96, 32, 32, true, s2, 48, 48, 1, workA);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }

    // 8. dec1 (128x128): DSConv(cat(up2x(u2), s1)[72] -> 24, s=1) => workB (u1)
    st = runDs(workA, 48, 64, 64, true, s1, 24, 24, 1, workB);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }

    // 9. refine256 (256x256):
    //    PWConv1x1(cat(up2x(u1)[24], s0[16], raw_x[4])[44] -> 24) + SiLU -> workA
    //    DSResBlock(24, d=1) -> bufSkip (1,572,864 <= 1,736,704 floats; skips dead!)
    //    DSResBlock(24, d=1) -> workA (feat256)
    {
        const float* rpw = W + wi;
        wi += 24u * 44u;
        const float* rpb = B + bi;
        bi += 24u;
        st = refineProj1x1Silu(workB, s0, input4x256x256, rpw, rpb, upPlane, workA, cancel);
        if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
    }
    st = runRes(workA, 24, 256, 256, 1, useArena->bufSkip);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
    st = runRes(useArena->bufSkip, 24, 256, 256, 1, workA);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }

    // 10. head (256x256): Conv1x1(24 -> 1) + bias + Sigmoid => outProb256x256
    if (cancel.cancelled()) { bubbleMicroUNetArenaFree(&localArena); return BUBBLE_STATUS_CANCELED; }
    {
        const float* hw = W + wi;
        wi += 24u;
        const float hb = B[bi];
        bi += 1u;

        fillPlane(outProb256x256, kPlane256, hb);
        for (int32_t ic = 0; ic < 24; ++ic) {
            axpyPlane(outProb256x256, workA + static_cast<size_t>(ic) * kPlane256, kPlane256, hw[ic]);
        }
        for (size_t i = 0u; i < kPlane256; ++i) {
            outProb256x256[i] = sigmoidScalar(outProb256x256[i]);
        }
    }

    bubbleMicroUNetArenaFree(&localArena);
    if (wi != BUBBLE_MABM_WEIGHT_COUNT || bi != BUBBLE_MABM_BIAS_COUNT) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    return BUBBLE_STATUS_OK;
}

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
    void* cancelCtx) {
    if (!rgba256 || !outProb256x256 || strideBytes < kInputSize * 4) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    const CancelProbe cancel{cancelFn, cancelCtx, nullptr, 0};
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    int32_t vx0 = 0, vy0 = 0, vx1 = kInputSize, vy1 = kInputSize;
    if (!clampValidRect(validX0, validY0, validX1, validY1, kInputSize, kInputSize, &vx0, &vy0, &vx1, &vy1)) {
        for (size_t i = 0u; i < kPlane256; ++i) outProb256x256[i] = 0.0f;
        return BUBBLE_STATUS_NOT_FOUND;
    }

    if (!isfinite(tapX256) || !isfinite(tapY256)) {
        tapX256 = 0.5f * static_cast<float>(vx0 + vx1);
        tapY256 = 0.5f * static_cast<float>(vy0 + vy1);
    }
    const int32_t tx = clampI32(static_cast<int32_t>(floorf(tapX256 + 0.5f)), vx0, vx1 - 1);
    const int32_t ty = clampI32(static_cast<int32_t>(floorf(tapY256 + 0.5f)), vy0, vy1 - 1);

    OwnedPodBuf<uint8_t> lumaBuf;
    OwnedPodBuf<uint8_t> brightBuf;
    OwnedPodBuf<uint8_t> regionBuf;
    OwnedPodBuf<uint8_t> filledBuf;
    OwnedPodBuf<uint8_t> scratchMaskBuf;
    OwnedPodBuf<int32_t> queueBuf;
    OwnedPodBuf<float> dist2Buf;
    if (!lumaBuf.alloc(kPlane256) ||
        !brightBuf.alloc(kPlane256) ||
        !regionBuf.alloc(kPlane256) ||
        !filledBuf.alloc(kPlane256) ||
        !scratchMaskBuf.alloc(kPlane256) ||
        !queueBuf.alloc(kPlane256) ||
        !dist2Buf.alloc(kPlane256)) {
        return BUBBLE_STATUS_OOM;
    }

    uint8_t* luma = lumaBuf.data();
    for (int32_t y = 0; y < kInputSize; ++y) {
        const uint8_t* row = rgba256 + static_cast<size_t>(y) * static_cast<size_t>(strideBytes);
        uint8_t* dstRow = luma + static_cast<size_t>(y) * kInputSize;
        for (int32_t x = 0; x < kInputSize; ++x) {
            float l = premulRgbaToWhiteCompositedLuma(row + static_cast<size_t>(x) * 4u);
            if (invertLuma) l = 255.0f - l;
            dstRow[x] = roundClampU8(l);
        }
    }
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    // Detect inverted dark bubble (black interior with bright/white text) inside physical page bounds.
    int32_t darkLocalCount = 0;
    int32_t sampleCount = 0;
    for (int32_t dy = -8; dy <= 8; dy += 2) {
        const int32_t sy = ty + dy;
        if (sy < vy0 || sy >= vy1) continue;
        for (int32_t dx = -8; dx <= 8; dx += 2) {
            const int32_t sx = tx + dx;
            if (sx < vx0 || sx >= vx1) continue;
            if (luma[sy * kInputSize + sx] < 72u) ++darkLocalCount;
            ++sampleCount;
        }
    }
    const bool invertedBubble = (sampleCount > 0 && darkLocalCount * 100 >= sampleCount * 72);
    if (invertedBubble) {
        for (size_t i = 0u; i < kPlane256; ++i) {
            luma[i] = static_cast<uint8_t>(255u - luma[i]);
        }
    }

    // Mark pixels outside [vx0..vx1) x [vy0..vy1) as bright = 0 BEFORE flood-fill so e-ink
    // classic kernel never leaks out of a bleed bubble into off-page white padding.
    uint8_t* bright = brightBuf.data();
    for (int32_t y = 0; y < kInputSize; ++y) {
        const bool yValid = (y >= vy0 && y < vy1);
        const size_t rowOff = static_cast<size_t>(y) * kInputSize;
        for (int32_t x = 0; x < kInputSize; ++x) {
            const size_t i = rowOff + static_cast<size_t>(x);
            bright[i] = (yValid && x >= vx0 && x < vx1 && luma[i] >= 172u) ? 1u : 0u;
        }
    }

    int32_t sx = tx;
    int32_t sy = ty;
    bool foundSeed = findNearestMaskPixel256(bright, tx, ty, 16, &sx, &sy);
    int32_t area = 0;
    int32_t borderHits = 0;
    if (foundSeed) {
        area = floodFill4_256(bright, sx, sy, regionBuf.data(), queueBuf.data(), &borderHits);
    }

    const bool leaked = (!foundSeed) || (area < 48) ||
                        (area > static_cast<int32_t>(kPlane256 * 68u / 100u)) ||
                        (borderHits >= 3) ||
                        (borderHits >= 2 && area > static_cast<int32_t>(kPlane256 * 45u / 100u));

    bool useCapsuleFallback = false;
    if (leaked) {
        if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
        // Narrow-neck distance cutoff (r = 3px): erode bright interior by Euclidean dist >= 3px
        uint8_t* darkBarriers = scratchMaskBuf.data();
        for (size_t i = 0u; i < kPlane256; ++i) {
            darkBarriers[i] = (luma[i] < 152u) ? 1u : 0u;
        }
        BubbleStatusC edtSt = computeSquaredEdt2d(darkBarriers, kInputSize, kInputSize, dist2Buf.data(), cancel);
        if (edtSt != BUBBLE_STATUS_OK) return edtSt;

        // Keep eroded bright core where dist-to-ink >= 3px (dist2 >= 9)
        for (size_t i = 0u; i < kPlane256; ++i) {
            scratchMaskBuf.data()[i] = (bright[i] && dist2Buf.data()[i] >= 9.0f) ? 1u : 0u;
        }
        int32_t esx = tx;
        int32_t esy = ty;
        bool erodedOk = false;
        if (findNearestMaskPixel256(scratchMaskBuf.data(), tx, ty, 24, &esx, &esy)) {
            int32_t eBorders = 0;
            const int32_t eArea = floodFill4_256(
                scratchMaskBuf.data(), esx, esy, regionBuf.data(), queueBuf.data(), &eBorders);
            if (eArea >= 48 && eArea <= static_cast<int32_t>(kPlane256 * 62u / 100u) && eBorders < 3) {
                // Re-dilate eroded core by 3px intersected with original clipped bright mask
                edtSt = computeSquaredEdt2d(regionBuf.data(), kInputSize, kInputSize, dist2Buf.data(), cancel);
                if (edtSt != BUBBLE_STATUS_OK) return edtSt;
                for (size_t i = 0u; i < kPlane256; ++i) {
                    regionBuf.data()[i] = (regionBuf.data()[i] || (bright[i] && dist2Buf.data()[i] <= 9.0f)) ? 1u : 0u;
                }
                erodedOk = true;
            }
        }
        if (!erodedOk) {
            useCapsuleFallback = true;
        }
    }

    if (useCapsuleFallback) {
        if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
        // Text-cluster rounded capsule soft envelope fallback strictly bounded within valid rect
        uint8_t* inkSeed = scratchMaskBuf.data();
        memset(inkSeed, 0, kPlane256);
        const int32_t winX0 = maxI32(maxI32(4, vx0), tx - 96);
        const int32_t winX1 = minI32(minI32(251, vx1 - 1), tx + 96);
        const int32_t winY0 = maxI32(maxI32(4, vy0), ty - 96);
        const int32_t winY1 = minI32(minI32(251, vy1 - 1), ty + 96);
        for (int32_t y = winY0; y <= winY1; ++y) {
            for (int32_t x = winX0; x <= winX1; ++x) {
                if (luma[y * kInputSize + x] < 138u) {
                    inkSeed[y * kInputSize + x] = 1u;
                }
            }
        }
        BubbleStatusC edtSt = computeSquaredEdt2d(inkSeed, kInputSize, kInputSize, dist2Buf.data(), cancel);
        if (edtSt != BUBBLE_STATUS_OK) return edtSt;

        // Dilate strokes by 10px to form contiguous text cluster within valid rect
        for (int32_t y = 0; y < kInputSize; ++y) {
            const bool yValid = (y >= vy0 && y < vy1);
            const size_t rowOff = static_cast<size_t>(y) * kInputSize;
            for (int32_t x = 0; x < kInputSize; ++x) {
                const size_t i = rowOff + static_cast<size_t>(x);
                scratchMaskBuf.data()[i] = (yValid && x >= vx0 && x < vx1 && dist2Buf.data()[i] <= 100.0f) ? 1u : 0u;
            }
        }
        int32_t csx = tx;
        int32_t csy = ty;
        float bx0 = static_cast<float>(maxI32(maxI32(8, vx0), tx - 52));
        float by0 = static_cast<float>(maxI32(maxI32(8, vy0), ty - 60));
        float bx1 = static_cast<float>(minI32(minI32(248, vx1), tx + 52));
        float by1 = static_cast<float>(minI32(minI32(248, vy1), ty + 60));
        if (findNearestMaskPixel256(scratchMaskBuf.data(), tx, ty, 32, &csx, &csy)) {
            int32_t cBorders = 0;
            const int32_t cArea = floodFill4_256(
                scratchMaskBuf.data(), csx, csy, regionBuf.data(), queueBuf.data(), &cBorders);
            if (cArea >= 64 && cArea <= static_cast<int32_t>(kPlane256 * 65u / 100u)) {
                int32_t minX = 255, minY = 255, maxX = 0, maxY = 0;
                for (int32_t y = vy0; y < vy1; ++y) {
                    for (int32_t x = vx0; x < vx1; ++x) {
                        if (regionBuf.data()[y * kInputSize + x]) {
                            if (x < minX) minX = x;
                            if (x > maxX) maxX = x;
                            if (y < minY) minY = y;
                            if (y > maxY) maxY = y;
                        }
                    }
                }
                if (maxX > minX && maxY > minY) {
                    bx0 = static_cast<float>(maxI32(maxI32(4, vx0), minX - 6));
                    by0 = static_cast<float>(maxI32(maxI32(4, vy0), minY - 6));
                    bx1 = static_cast<float>(minI32(minI32(252, vx1), maxX + 7));
                    by1 = static_cast<float>(minI32(minI32(252, vy1), maxY + 7));
                }
            }
        }
        renderRoundedCapsuleMask256(bx0, by0, bx1, by1, outProb256x256);
        zeroFloatOutsideRect(outProb256x256, kInputSize, kInputSize, vx0, vy0, vx1, vy1);
        return BUBBLE_STATUS_OK;
    }

    // Outer-frame hole fill (preserves all dark text strokes inside the speech bubble!)
    fillHoles256(regionBuf.data(), filledBuf.data(), scratchMaskBuf.data(), queueBuf.data());
    zeroU8OutsideRect(filledBuf.data(), kInputSize, kInputSize, vx0, vy0, vx1, vy1);
    int32_t filledArea = 0;
    for (size_t i = 0u; i < kPlane256; ++i) {
        filledArea += filledBuf.data()[i];
    }
    if (filledArea < 32) {
        memcpy(filledBuf.data(), regionBuf.data(), kPlane256);
        zeroU8OutsideRect(filledBuf.data(), kInputSize, kInputSize, vx0, vy0, vx1, vy1);
    }

    // Absorb dark outline via dilate(r=3) intersect dark_ink strictly within valid rect
    BubbleStatusC edtSt = computeSquaredEdt2d(filledBuf.data(), kInputSize, kInputSize, dist2Buf.data(), cancel);
    if (edtSt != BUBBLE_STATUS_OK) return edtSt;

    uint8_t* hard = scratchMaskBuf.data();
    for (int32_t y = 0; y < kInputSize; ++y) {
        const bool yValid = (y >= vy0 && y < vy1);
        const size_t rowOff = static_cast<size_t>(y) * kInputSize;
        for (int32_t x = 0; x < kInputSize; ++x) {
            const size_t i = rowOff + static_cast<size_t>(x);
            if (!yValid || x < vx0 || x >= vx1) {
                hard[i] = 0u;
            } else {
                const bool isDarkInk = (luma[i] < 148u);
                hard[i] = (filledBuf.data()[i] || (isDarkInk && dist2Buf.data()[i] <= 9.0f)) ? 1u : 0u;
            }
        }
    }

    // Soft 3x3 smoothing pass inside [vx0..vx1) x [vy0..vy1), strictly 0.0f outside!
    for (int32_t y = 0; y < kInputSize; ++y) {
        const bool yValid = (y >= vy0 && y < vy1);
        const size_t rowOff = static_cast<size_t>(y) * kInputSize;
        for (int32_t x = 0; x < kInputSize; ++x) {
            if (!yValid || x < vx0 || x >= vx1) {
                outProb256x256[rowOff + static_cast<size_t>(x)] = 0.0f;
                continue;
            }
            int32_t sum = 0;
            for (int32_t dy = -1; dy <= 1; ++dy) {
                const int32_t sy2 = clampI32(y + dy, vy0, vy1 - 1);
                for (int32_t dx = -1; dx <= 1; ++dx) {
                    const int32_t sx2 = clampI32(x + dx, vx0, vx1 - 1);
                    sum += hard[sy2 * kInputSize + sx2];
                }
            }
            outProb256x256[rowOff + static_cast<size_t>(x)] = static_cast<float>(sum) * (1.0f / 9.0f);
        }
    }
    return BUBBLE_STATUS_OK;
}

BubbleStatusC predictClassicBubbleMask256(
    const uint8_t* rgba256,
    int32_t strideBytes,
    float tapX256,
    float tapY256,
    uint8_t invertLuma,
    float* outProb256x256,
    BubbleCancelFn cancelFn,
    void* cancelCtx) {
    return predictClassicBubbleMask256Clipped(
        rgba256,
        strideBytes,
        tapX256,
        tapY256,
        invertLuma,
        0,
        0,
        kInputSize,
        kInputSize,
        outProb256x256,
        cancelFn,
        cancelCtx);
}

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
    BubbleMaskBoundsC* outBounds) {
    if (!inOutProb256x256 || !outBounds) return BUBBLE_STATUS_INVALID_ARG;
    if (guideRgba256 && guideStrideBytes < kInputSize * 4) return BUBBLE_STATUS_INVALID_ARG;
    outBounds->minX = 0;
    outBounds->minY = 0;
    outBounds->maxX = 0;
    outBounds->maxY = 0;
    outBounds->area = 0;
    outBounds->isDarkBubble = 0u;

    int32_t vx0 = 0, vy0 = 0, vx1 = kInputSize, vy1 = kInputSize;
    if (!clampValidRect(validX0, validY0, validX1, validY1, kInputSize, kInputSize, &vx0, &vy0, &vx1, &vy1)) {
        for (size_t i = 0u; i < kPlane256; ++i) inOutProb256x256[i] = 0.0f;
        return BUBBLE_STATUS_NOT_FOUND;
    }

    const float thresh = clampF(probThreshold, 0.05f, 0.95f);
    const int32_t tx = clampI32(
        isfinite(tapX256) ? static_cast<int32_t>(floorf(tapX256 + 0.5f)) : (vx0 + vx1) / 2,
        vx0,
        vx1 - 1);
    const int32_t ty = clampI32(
        isfinite(tapY256) ? static_cast<int32_t>(floorf(tapY256 + 0.5f)) : (vy0 + vy1) / 2,
        vy0,
        vy1 - 1);

    OwnedPodBuf<uint8_t> binBuf;
    OwnedPodBuf<uint8_t> workBufA;
    OwnedPodBuf<uint8_t> workBufB;
    OwnedPodBuf<uint8_t> keepFilledBuf;
    OwnedPodBuf<int32_t> queueBuf;
    if (!binBuf.alloc(kPlane256) || !workBufA.alloc(kPlane256) ||
        !workBufB.alloc(kPlane256) || !keepFilledBuf.alloc(kPlane256) ||
        !queueBuf.alloc(kPlane256)) {
        return BUBBLE_STATUS_OOM;
    }

    // Hard-zero probabilities outside physical page valid bounds BEFORE Stage-3 barrier & 6-rule gates.
    int32_t totalFg = 0;
    for (int32_t y = 0; y < kInputSize; ++y) {
        const bool yValid = (y >= vy0 && y < vy1);
        const size_t rowOff = static_cast<size_t>(y) * kInputSize;
        for (int32_t x = 0; x < kInputSize; ++x) {
            const size_t i = rowOff + static_cast<size_t>(x);
            if (!yValid || x < vx0 || x >= vx1) {
                inOutProb256x256[i] = 0.0f;
                binBuf.data()[i] = 0u;
                continue;
            }
            const float p = clampF(inOutProb256x256[i], 0.0f, 1.0f);
            inOutProb256x256[i] = p;
            if (p >= thresh) {
                binBuf.data()[i] = 1u;
                ++totalFg;
            } else {
                binBuf.data()[i] = 0u;
            }
        }
    }
    if (totalFg < 32) {
        return BUBBLE_STATUS_NOT_FOUND;
    }

    const CancelProbe noCancel{nullptr, nullptr, nullptr, 0};

    // Extract optional 256x256 guide luma for Stage-3 2A black-line barrier neck cutoff.
    OwnedPodBuf<uint8_t> lumaBuf;
    bool useLightBarrier = false;
    bool detectedDarkBubble = (isDarkBubble == 1u);
    if (guideRgba256 != nullptr) {
        if (!lumaBuf.alloc(kPlane256)) return BUBBLE_STATUS_OOM;
        uint8_t* luma = lumaBuf.data();
        for (int32_t y = 0; y < kInputSize; ++y) {
            const uint8_t* row = guideRgba256 + static_cast<size_t>(y) * static_cast<size_t>(guideStrideBytes);
            uint8_t* dstRow = luma + static_cast<size_t>(y) * kInputSize;
            for (int32_t x = 0; x < kInputSize; ++x) {
                float l = premulRgbaToWhiteCompositedLuma(row + static_cast<size_t>(x) * 4u);
                if (invertLuma) l = 255.0f - l;
                dstRow[x] = roundClampU8(l);
            }
        }
        if (isDarkBubble == 0u) {
            detectedDarkBubble = false;
            useLightBarrier = true;
        } else if (isDarkBubble == 1u) {
            detectedDarkBubble = true;
            useLightBarrier = false;
        } else {
            // Auto-detect dark/deep-gray thought bubble vs light bubble over the tap-selected
            // `prob >= 0.5` foreground component (aligned with Web TS: dark luma < 142 ratio >= 55%
            // or mean luma < 120).
            uint8_t* bin50 = workBufB.data();
            for (size_t i = 0u; i < kPlane256; ++i) {
                bin50[i] = (inOutProb256x256[i] >= 0.5f) ? 1u : 0u;
            }
            int32_t seedX = tx;
            int32_t seedY = ty;
            int32_t compPx = 0;
            int32_t darkPx = 0;
            int64_t lumaSum = 0;
            if (findNearestMaskPixel256(bin50, tx, ty, 22, &seedX, &seedY)) {
                compPx = floodFill4_256(bin50, seedX, seedY, workBufA.data(), queueBuf.data(), nullptr);
                for (size_t i = 0u; i < kPlane256; ++i) {
                    if (workBufA.data()[i]) {
                        const uint8_t lv = luma[i];
                        lumaSum += static_cast<int64_t>(lv);
                        if (lv < 142u) ++darkPx;
                    }
                }
            }
            const bool autoDark = (compPx > 0) &&
                (static_cast<int64_t>(darkPx) * 100 >= static_cast<int64_t>(compPx) * 55 ||
                 lumaSum < static_cast<int64_t>(compPx) * 120);
            detectedDarkBubble = autoDark;
            useLightBarrier = !autoDark;
        }
    }

    OwnedPodBuf<float> dist2FloodBuf;
    bool barrierFloodSucceeded = false;

    if (useLightBarrier) {
        if (!dist2FloodBuf.alloc(kPlane256)) return BUBBLE_STATUS_OOM;
        const uint8_t* luma = lumaBuf.data();
        // 1. Mark black outlines (luma < 142) and exterior as barrier; cavity = binBuf && luma >= 142.
        uint8_t* notCavity = workBufA.data();
        for (size_t i = 0u; i < kPlane256; ++i) {
            const bool inCavity = (binBuf.data()[i] != 0u) && (luma[i] >= 142u);
            notCavity[i] = inCavity ? 0u : 1u;
        }
        // 1b. Anti-bleed Patch #3 (R4-hardened): exempt strictly internal floating bold text strokes
        //     inside binBuf (not touching image border or binBuf==0 exterior, area<=420, bbox<=48x48)
        //     so center taps on large bold text traverse cleanly while 100% preserving black borders
        //     and long dividing lines.
        {
            OwnedPodBuf<uint8_t> darkVisitedBuf;
            if (!darkVisitedBuf.allocZeroed(kPlane256)) return BUBBLE_STATUS_OOM;
            uint8_t* darkVisited = darkVisitedBuf.data();
            const uint8_t* bin = binBuf.data();
            int32_t* q = queueBuf.data();

            for (int32_t startIdx = 0; startIdx < static_cast<int32_t>(kPlane256); ++startIdx) {
                if (!bin[startIdx] || luma[startIdx] >= 142u || darkVisited[startIdx]) {
                    continue;
                }
                int32_t head = 0;
                int32_t tail = 0;
                darkVisited[startIdx] = 1u;
                q[tail++] = startIdx;

                int32_t minXComp = 255;
                int32_t maxXComp = 0;
                int32_t minYComp = 255;
                int32_t maxYComp = 0;
                bool touchesBorder = false;
                bool touchesExterior = false;

                while (head < tail) {
                    const int32_t cur = q[head++];
                    const int32_t cx = cur & 255;
                    const int32_t cy = cur >> 8;
                    if (cx < minXComp) minXComp = cx;
                    if (cx > maxXComp) maxXComp = cx;
                    if (cy < minYComp) minYComp = cy;
                    if (cy > maxYComp) maxYComp = cy;

                    if (cx == 0 || cx == kInputSize - 1 || cy == 0 || cy == kInputSize - 1) {
                        touchesBorder = true;
                    }

                    if (cx > 0) {
                        const int32_t ni = cur - 1;
                        if (!bin[ni]) {
                            touchesExterior = true;
                        } else if (luma[ni] < 142u && !darkVisited[ni]) {
                            darkVisited[ni] = 1u;
                            q[tail++] = ni;
                        }
                    }
                    if (cx < kInputSize - 1) {
                        const int32_t ni = cur + 1;
                        if (!bin[ni]) {
                            touchesExterior = true;
                        } else if (luma[ni] < 142u && !darkVisited[ni]) {
                            darkVisited[ni] = 1u;
                            q[tail++] = ni;
                        }
                    }
                    if (cy > 0) {
                        const int32_t ni = cur - kInputSize;
                        if (!bin[ni]) {
                            touchesExterior = true;
                        } else if (luma[ni] < 142u && !darkVisited[ni]) {
                            darkVisited[ni] = 1u;
                            q[tail++] = ni;
                        }
                    }
                    if (cy < kInputSize - 1) {
                        const int32_t ni = cur + kInputSize;
                        if (!bin[ni]) {
                            touchesExterior = true;
                        } else if (luma[ni] < 142u && !darkVisited[ni]) {
                            darkVisited[ni] = 1u;
                            q[tail++] = ni;
                        }
                    }
                }

                const int32_t compArea = tail;
                if (!touchesExterior && !touchesBorder &&
                    compArea <= 420 &&
                    (maxXComp - minXComp + 1) <= 48 &&
                    (maxYComp - minYComp + 1) <= 48) {
                    for (int32_t k = 0; k < tail; ++k) {
                        notCavity[q[k]] = 0u;
                    }
                }
            }
        }
        // 2. Erode interior cavity by 1.12px (dist2 >= 1.25f) to sever 1~2px touching-bubble dividers
        //    while preserving narrow white open necks of conjoined bubbles.
        BubbleStatusC edtSt = computeSquaredEdt2d(notCavity, kInputSize, kInputSize, dist2FloodBuf.data(), noCancel);
        if (edtSt != BUBBLE_STATUS_OK) return edtSt;
        uint8_t* eroded = workBufB.data();
        for (size_t i = 0u; i < kPlane256; ++i) {
            eroded[i] = (!notCavity[i] && dist2FloodBuf.data()[i] >= 1.25f) ? 1u : 0u;
        }

        // 3. Find nearest eroded interior seed within 22px of tap and run 4-connected flood.
        int32_t sx = tx;
        int32_t sy = ty;
        uint8_t* floodCore = workBufA.data();
        int32_t coreArea = 0;
        if (findNearestMaskPixel256(eroded, tx, ty, 22, &sx, &sy)) {
            coreArea = floodFill4_256(eroded, sx, sy, floodCore, queueBuf.data(), nullptr);
        }

        if (coreArea >= 16) {
            // 4. Re-dilate floodCore by 3.20px (dist2 <= 10.24f) for own black outline and 1.70px
            //    (dist2 <= 2.89f) for white rim while staying strictly behind 1~2px dividing walls.
            edtSt = computeSquaredEdt2d(floodCore, kInputSize, kInputSize, dist2FloodBuf.data(), noCancel);
            if (edtSt != BUBBLE_STATUS_OK) return edtSt;
            uint8_t* dilatedCore = workBufB.data();
            for (size_t i = 0u; i < kPlane256; ++i) {
                if (!binBuf.data()[i]) {
                    dilatedCore[i] = 0u;
                    continue;
                }
                const float d2 = dist2FloodBuf.data()[i];
                if (luma[i] < 142u) {
                    // Own black border / internal ink: restore up to 3.20px from floodCore.
                    dilatedCore[i] = (d2 <= 10.24f) ? 1u : 0u;
                } else {
                    // White interior rim: restore up to 1.70px (own eroded 1.12px edge + sharp corners),
                    // strictly staying behind any 1~2px dividing line.
                    dilatedCore[i] = (d2 <= 2.89f) ? 1u : 0u;
                }
            }
            // Fill enclosed internal text holes (e.g. bold thick strokes inside bubble) without merging exterior.
            fillHoles256(dilatedCore, keepFilledBuf.data(), workBufA.data(), queueBuf.data());
            barrierFloodSucceeded = true;
        } else {
            // Screen-tone / gray halftone thought-bubble fallback: when luma < 142 shatters the
            // interior cavity (cavityArea < 16) but the raw model tap-connected foreground has
            // rawPreFillArea >= 320 and high confidence meanProb >= 0.72, smoothly fall back to
            // the raw tap-connected component instead of falsely rejecting as NOT_FOUND.
            int32_t rawSx = tx;
            int32_t rawSy = ty;
            if (!findNearestMaskPixel256(binBuf.data(), tx, ty, 22, &rawSx, &rawSy)) {
                return BUBBLE_STATUS_NOT_FOUND;
            }
            const int32_t rawCompArea = floodFill4_256(
                binBuf.data(), rawSx, rawSy, workBufB.data(), queueBuf.data(), nullptr);
            if (rawCompArea < 320) {
                return BUBBLE_STATUS_NOT_FOUND;
            }
            double rawProbSum = 0.0;
            for (size_t i = 0u; i < kPlane256; ++i) {
                if (workBufB.data()[i]) {
                    rawProbSum += static_cast<double>(inOutProb256x256[i]);
                }
            }
            const float rawMeanProb = static_cast<float>(rawProbSum / static_cast<double>(rawCompArea));
            if (rawMeanProb < 0.72f) {
                return BUBBLE_STATUS_NOT_FOUND;
            }
            fillHoles256(workBufB.data(), keepFilledBuf.data(), workBufA.data(), queueBuf.data());
            barrierFloodSucceeded = false;
        }
    } else {
        int32_t sx = tx;
        int32_t sy = ty;
        const int32_t searchR = (guideRgba256 != nullptr) ? 22 : 64;
        if (!findNearestMaskPixel256(binBuf.data(), tx, ty, searchR, &sx, &sy)) {
            return BUBBLE_STATUS_NOT_FOUND;
        }
        const int32_t compArea = floodFill4_256(binBuf.data(), sx, sy, workBufB.data(), queueBuf.data(), nullptr);
        if (compArea < 16) {
            return BUBBLE_STATUS_NOT_FOUND;
        }
        fillHoles256(workBufB.data(), keepFilledBuf.data(), workBufA.data(), queueBuf.data());
    }

    // Enforce valid physical-page bounds on keepFilled and final output probability map.
    zeroU8OutsideRect(keepFilledBuf.data(), kInputSize, kInputSize, vx0, vy0, vx1, vy1);

    // 5. Stage-3 6-rule anti-sieve false-positive quality gates:
    //    (1) filledArea >= 320
    //    (2) preFillSolidity = rawPreFillArea / filledArea >= 0.68
    //    (3) meanProb >= 0.62
    //    (4) highConfRatio (prob >= 0.75) >= 0.40
    //    (5) fillToBox = filledArea / (boxW * boxH) >= 0.34
    //    (6) isoperimetric compactness = 4 * pi * filledArea / (perim * perim) >= 0.12
    const uint8_t* keepFilled = keepFilledBuf.data();
    int32_t filledArea = 0;
    int32_t rawPreFillArea = 0;
    int32_t highConfArea = 0;
    double probSum = 0.0;
    int32_t minX = 255, minY = 255, maxX = 0, maxY = 0;
    int32_t perim = 0;

    for (int32_t y = 0; y < kInputSize; ++y) {
        const size_t rowOff = static_cast<size_t>(y) * kInputSize;
        for (int32_t x = 0; x < kInputSize; ++x) {
            const size_t idx = rowOff + static_cast<size_t>(x);
            if (!keepFilled[idx]) continue;
            ++filledArea;
            if (binBuf.data()[idx]) ++rawPreFillArea;
            const float p = inOutProb256x256[idx];
            probSum += static_cast<double>(p);
            if (p >= 0.75f) ++highConfArea;
            if (x < minX) minX = x;
            if (x > maxX) maxX = x;
            if (y < minY) minY = y;
            if (y > maxY) maxY = y;

            const bool isBoundary =
                (x == 0 || x == kInputSize - 1 || y == 0 || y == kInputSize - 1) ||
                (!keepFilled[idx - 1u] || !keepFilled[idx + 1u] ||
                 !keepFilled[idx - kInputSize] || !keepFilled[idx + kInputSize]);
            if (isBoundary) ++perim;
        }
    }

    if (filledArea < 320 || maxX < minX || maxY < minY || perim <= 0) {
        return BUBBLE_STATUS_NOT_FOUND;
    }

    const float filledF = static_cast<float>(filledArea);
    const float preFillSolidity = static_cast<float>(rawPreFillArea) / filledF;
    const float meanProb = static_cast<float>(probSum / static_cast<double>(filledArea));
    const float highConfRatio = static_cast<float>(highConfArea) / filledF;
    const float boxArea = static_cast<float>((maxX - minX + 1) * (maxY - minY + 1));
    const float fillToBox = filledF / (boxArea > 1.0f ? boxArea : 1.0f);
    const float perimF = static_cast<float>(perim);
    const float compactness = (4.0f * kPiF * filledF) / (perimF * perimF);

    const float minFillToBox =
        (filledArea >= 2400 && meanProb >= 0.70f && preFillSolidity >= 0.76f) ? 0.24f : 0.34f;

    if (preFillSolidity < 0.68f ||
        meanProb < 0.62f ||
        highConfRatio < 0.40f ||
        fillToBox < minFillToBox) {
        return BUBBLE_STATUS_NOT_FOUND;
    }

    if (compactness < 0.12f) {
        // R5 spiky-burst shaved-core compactness exemption: shave outer r=3px spikes (effD2 < 9.0f)
        // including 1px zero-padded outer image border; admit spiky shout bubbles whose solid torso
        // satisfies shavedArea >= 240 && coreCompactness >= 0.22 while rejecting thin sieve meshes.
        bool spikyBurstPassed = false;
        if (filledArea >= 640 && preFillSolidity >= 0.75f && meanProb >= 0.68f) {
            OwnedPodBuf<uint8_t> extMaskBuf;
            OwnedPodBuf<uint8_t> shavedBuf;
            OwnedPodBuf<float> dist2ExtBuf;
            if (!extMaskBuf.alloc(kPlane256) ||
                !shavedBuf.alloc(kPlane256) ||
                !dist2ExtBuf.alloc(kPlane256)) {
                return BUBBLE_STATUS_OOM;
            }
            uint8_t* extMask = extMaskBuf.data();
            for (size_t i = 0u; i < kPlane256; ++i) {
                extMask[i] = keepFilled[i] ? 0u : 1u;
            }
            const BubbleStatusC edtExtSt =
                computeSquaredEdt2d(extMask, kInputSize, kInputSize, dist2ExtBuf.data(), noCancel);
            if (edtExtSt != BUBBLE_STATUS_OK) return edtExtSt;

            uint8_t* shaved = shavedBuf.data();
            const float* dist2Ext = dist2ExtBuf.data();
            int32_t shavedArea = 0;
            for (int32_t y = 0; y < kInputSize; ++y) {
                const int32_t borderDy = minI32(y + 1, kInputSize - y);
                const size_t rowOff = static_cast<size_t>(y) * kInputSize;
                for (int32_t x = 0; x < kInputSize; ++x) {
                    const size_t idx = rowOff + static_cast<size_t>(x);
                    if (!keepFilled[idx]) {
                        shaved[idx] = 0u;
                        continue;
                    }
                    const int32_t borderD = minI32(minI32(x + 1, kInputSize - x), borderDy);
                    const float borderD2 = static_cast<float>(borderD * borderD);
                    const float effD2 = (dist2Ext[idx] < borderD2) ? dist2Ext[idx] : borderD2;
                    if (effD2 >= 9.0f) {
                        shaved[idx] = 1u;
                        ++shavedArea;
                    } else {
                        shaved[idx] = 0u;
                    }
                }
            }

            if (shavedArea >= 240) {
                int32_t shavedPerim = 0;
                for (int32_t y = 0; y < kInputSize; ++y) {
                    const size_t rowOff = static_cast<size_t>(y) * kInputSize;
                    for (int32_t x = 0; x < kInputSize; ++x) {
                        const size_t idx = rowOff + static_cast<size_t>(x);
                        if (!shaved[idx]) continue;
                        const bool isBoundary =
                            (x == 0 || x == kInputSize - 1 || y == 0 || y == kInputSize - 1) ||
                            (!shaved[idx - 1u] || !shaved[idx + 1u] ||
                             !shaved[idx - kInputSize] || !shaved[idx + kInputSize]);
                        if (isBoundary) ++shavedPerim;
                    }
                }
                if (shavedPerim > 0) {
                    const float shavedF = static_cast<float>(shavedArea);
                    const float shavedPerimF = static_cast<float>(shavedPerim);
                    const float coreCompactness = (4.0f * kPiF * shavedF) / (shavedPerimF * shavedPerimF);
                    if (coreCompactness >= 0.22f) {
                        spikyBurstPassed = true;
                    }
                }
            }
        }
        if (!spikyBurstPassed) {
            return BUBBLE_STATUS_NOT_FOUND;
        }
    }

    if (suppressForeign) {
        OwnedPodBuf<float> dist2Keep;
        if (dist2Keep.alloc(kPlane256)) {
            if (computeSquaredEdt2d(keepFilled, kInputSize, kInputSize, dist2Keep.data(), noCancel) == BUBBLE_STATUS_OK) {
                const uint8_t* luma = barrierFloodSucceeded ? lumaBuf.data() : nullptr;
                const float* d2Flood = barrierFloodSucceeded ? dist2FloodBuf.data() : nullptr;
                for (size_t i = 0u; i < kPlane256; ++i) {
                    if (keepFilled[i]) continue;
                    // Strictly zero any neighbor bubble response > 4px away from selected component,
                    // plus any separated white cavity on the far side of a 1~2px black dividing line.
                    if (dist2Keep.data()[i] > 16.0f ||
                        (luma != nullptr && luma[i] >= 142u && d2Flood[i] > 2.89f)) {
                        inOutProb256x256[i] = 0.0f;
                    }
                }
            }
        }
    }

    zeroFloatOutsideRect(inOutProb256x256, kInputSize, kInputSize, vx0, vy0, vx1, vy1);

    const int32_t pad = clampI32(marginPx, 0, 24);
    outBounds->minX = maxI32(vx0, minX - pad);
    outBounds->minY = maxI32(vy0, minY - pad);
    outBounds->maxX = minI32(vx1, maxX + 1 + pad);
    outBounds->maxY = minI32(vy1, maxY + 1 + pad);
    outBounds->area = filledArea;
    outBounds->isDarkBubble = detectedDarkBubble ? 1u : 0u;
    return BUBBLE_STATUS_OK;
}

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
    BubbleMaskBoundsC* outBounds) {
    return extractTightBubbleBoundsWithBarrier256Clipped(
        inOutProb256x256,
        guideRgba256,
        guideStrideBytes,
        invertLuma,
        isDarkBubble,
        tapX256,
        tapY256,
        probThreshold,
        marginPx,
        suppressForeign,
        0,
        0,
        kInputSize,
        kInputSize,
        outBounds);
}

BubbleStatusC extractTightBubbleBounds256(
    float* inOutProb256x256,
    float tapX256,
    float tapY256,
    float probThreshold,
    int32_t marginPx,
    uint8_t suppressForeign,
    BubbleMaskBoundsC* outBounds) {
    return extractTightBubbleBoundsWithBarrier256(
        inOutProb256x256,
        nullptr,
        0,
        0u,
        1u,
        tapX256,
        tapY256,
        probThreshold,
        marginPx,
        suppressForeign,
        outBounds);
}

BubbleStatusC refineStickerAlphaStage4(
    const float* guideLuma01,
    uint8_t* inOutAlphaU8,
    int32_t width,
    int32_t height,
    uint8_t isDarkBubble,
    BubbleCancelFn cancelFn,
    void* cancelCtx) {
    if (!guideLuma01 || !inOutAlphaU8) return BUBBLE_STATUS_INVALID_ARG;
    if (width <= 0 || height <= 0 || width > kMaxGuidedDim || height > kMaxGuidedDim) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    if (static_cast<uint64_t>(width) * static_cast<uint64_t>(height) > kMaxGuidedPixels) {
        return BUBBLE_STATUS_INVALID_ARG;
    }

    const CancelProbe cancel{cancelFn, cancelCtx, nullptr, 0};
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    size_t n = 0u;
    if (mulOverflowSize(static_cast<size_t>(width), static_cast<size_t>(height), &n)) {
        return BUBBLE_STATUS_OOM;
    }

    // Step 1: White-core distance-anchored shaving of external dark hair / sofa / panel spikes.
    // Strictly bypassed when Stage-3 classified the bubble as dark/deep-gray (isDarkBubble != 0)
    // so bold white text occupying > 28% area inside a dark thought bubble never shaves its
    // dark outer rim!
    if (isDarkBubble == 0u) {
        OwnedPodBuf<uint8_t> whiteCore;
        if (!whiteCore.alloc(n)) return BUBBLE_STATUS_OOM;

        int32_t whiteCoreCount = 0;
        int32_t fgCount = 0;
        for (size_t i = 0u; i < n; ++i) {
            const uint8_t a = inOutAlphaU8[i];
            if (a >= 128u) {
                ++fgCount;
                if (guideLuma01[i] >= 0.60f) {
                    whiteCore.data()[i] = 1u;
                    ++whiteCoreCount;
                    continue;
                }
            }
            whiteCore.data()[i] = 0u;
        }

        if (whiteCoreCount >= 32 && whiteCoreCount * 100 >= fgCount * 28) {
            OwnedPodBuf<float> dist2Buf;
            if (!dist2Buf.alloc(n)) return BUBBLE_STATUS_OOM;
            BubbleStatusC edtSt = computeSquaredEdt2d(whiteCore.data(), width, height, dist2Buf.data(), cancel);
            if (edtSt != BUBBLE_STATUS_OK) return edtSt;

            const float maxRimPx = clampF(0.013f * static_cast<float>(maxI32(width, height)), 4.5f, 8.5f);
            const float featherPx = 2.0f;
            const float hardCutPx = maxRimPx + featherPx;
            const float maxRim2 = maxRimPx * maxRimPx;
            const float hardCut2 = hardCutPx * hardCutPx;

            for (size_t i = 0u; i < n; ++i) {
                const uint8_t a = inOutAlphaU8[i];
                if (a == 0u) continue;
                if (guideLuma01[i] < 0.58f) {
                    const float d2 = dist2Buf.data()[i];
                    if (d2 >= hardCut2) {
                        inOutAlphaU8[i] = 0u;
                    } else if (d2 > maxRim2) {
                        const float dist = sqrtf(d2);
                        const float t = clampF((hardCutPx - dist) * (1.0f / featherPx), 0.0f, 1.0f);
                        inOutAlphaU8[i] = roundClampU8(static_cast<float>(a) * t);
                    }
                }
            }
        }
        whiteCore.reset();
    }

    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    // Step 2: AA-preserving interior hole fill.
    // 4-connected exterior flood from all 4 borders over `alpha < 180`.
    // Upgrade pixel to alpha = 255 ONLY when `!exterior[idx]` AND all 4 cardinal neighbors
    // also satisfy `!exterior[nb]`, preserving outer anti-aliased 180..254 border pixels intact!
    if (width < 3 || height < 3) {
        return BUBBLE_STATUS_OK;
    }

    OwnedPodBuf<uint8_t> exterior;
    OwnedPodBuf<uint32_t> queueBuf;
    if (!exterior.allocZeroed(n) || !queueBuf.alloc(n)) {
        return BUBBLE_STATUS_OOM;
    }

    uint8_t* ext = exterior.data();
    uint32_t* q = queueBuf.data();
    size_t head = 0u;
    size_t tail = 0u;
    const size_t w = static_cast<size_t>(width);

    auto pushBorder = [&](int32_t x, int32_t y) noexcept {
        const size_t idx = static_cast<size_t>(y) * w + static_cast<size_t>(x);
        if (inOutAlphaU8[idx] < 180u && !ext[idx]) {
            ext[idx] = 1u;
            q[tail++] = (static_cast<uint32_t>(y) << 16) | static_cast<uint32_t>(x);
        }
    };

    for (int32_t x = 0; x < width; ++x) {
        pushBorder(x, 0);
        pushBorder(x, height - 1);
    }
    for (int32_t y = 1; y < height - 1; ++y) {
        pushBorder(0, y);
        pushBorder(width - 1, y);
    }

    while (head < tail) {
        if ((head & 4095u) == 0u && cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
        const uint32_t packed = q[head++];
        const int32_t cx = static_cast<int32_t>(packed & 0xFFFFu);
        const int32_t cy = static_cast<int32_t>(packed >> 16);
        const size_t cur = static_cast<size_t>(cy) * w + static_cast<size_t>(cx);

        if (cx > 0) {
            const size_t ni = cur - 1u;
            if (inOutAlphaU8[ni] < 180u && !ext[ni]) {
                ext[ni] = 1u;
                q[tail++] = (static_cast<uint32_t>(cy) << 16) | static_cast<uint32_t>(cx - 1);
            }
        }
        if (cx + 1 < width) {
            const size_t ni = cur + 1u;
            if (inOutAlphaU8[ni] < 180u && !ext[ni]) {
                ext[ni] = 1u;
                q[tail++] = (static_cast<uint32_t>(cy) << 16) | static_cast<uint32_t>(cx + 1);
            }
        }
        if (cy > 0) {
            const size_t ni = cur - w;
            if (inOutAlphaU8[ni] < 180u && !ext[ni]) {
                ext[ni] = 1u;
                q[tail++] = (static_cast<uint32_t>(cy - 1) << 16) | static_cast<uint32_t>(cx);
            }
        }
        if (cy + 1 < height) {
            const size_t ni = cur + w;
            if (inOutAlphaU8[ni] < 180u && !ext[ni]) {
                ext[ni] = 1u;
                q[tail++] = (static_cast<uint32_t>(cy + 1) << 16) | static_cast<uint32_t>(cx);
            }
        }
    }

    for (int32_t y = 1; y < height - 1; ++y) {
        const size_t rowOff = static_cast<size_t>(y) * w;
        for (int32_t x = 1; x < width - 1; ++x) {
            const size_t idx = rowOff + static_cast<size_t>(x);
            if (!ext[idx] &&
                !ext[idx - 1u] &&
                !ext[idx + 1u] &&
                !ext[idx - w] &&
                !ext[idx + w]) {
                inOutAlphaU8[idx] = 255u;
            }
        }
    }
    return BUBBLE_STATUS_OK;
}

BubbleStatusC guidedFilterSnapMaskToNativeCrop(
    const float* guideLuma01,
    const float* prob,
    int32_t width,
    int32_t height,
    int32_t r,
    float eps,
    uint8_t* outAlphaU8,
    BubbleCancelFn cancelFn,
    void* cancelCtx) {
    if (!guideLuma01 || !prob || !outAlphaU8) return BUBBLE_STATUS_INVALID_ARG;
    if (width <= 0 || height <= 0 || width > kMaxGuidedDim || height > kMaxGuidedDim) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    if (static_cast<uint64_t>(width) * static_cast<uint64_t>(height) > kMaxGuidedPixels) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    if (r < 0 || r > kMaxGuidedRadius || !isfinite(eps) || eps <= 0.0f) {
        return BUBBLE_STATUS_INVALID_ARG;
    }

    const CancelProbe cancel{cancelFn, cancelCtx, nullptr, 0};
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    size_t n = 0u;
    if (mulOverflowSize(static_cast<size_t>(width), static_cast<size_t>(height), &n)) {
        return BUBBLE_STATUS_OOM;
    }

    const int32_t maxDim = maxI32(width, height);
    const size_t prefixLen = static_cast<size_t>(maxDim) + static_cast<size_t>(2 * r) + 2u;
    const size_t stripLen = static_cast<size_t>(height) * 16u;

    OwnedPodBuf<float> gClean;
    OwnedPodBuf<float> pClean;
    OwnedPodBuf<float> meanI;
    OwnedPodBuf<float> meanP;
    OwnedPodBuf<float> bufA;
    OwnedPodBuf<float> bufB;
    OwnedPodBuf<double> prefixBuf;
    OwnedPodBuf<float> colStripBuf;

    if (!gClean.alloc(n) || !pClean.alloc(n) ||
        !meanI.alloc(n) || !meanP.alloc(n) ||
        !bufA.alloc(n) || !bufB.alloc(n) ||
        !prefixBuf.alloc(prefixLen) || !colStripBuf.alloc(stripLen)) {
        return BUBBLE_STATUS_OOM;
    }

    for (size_t i = 0u; i < n; ++i) {
        const float g = isfinite(guideLuma01[i]) ? clampF(guideLuma01[i], 0.0f, 1.0f) : 0.0f;
        const float p = isfinite(prob[i]) ? clampF(prob[i], 0.0f, 1.0f) : 0.0f;
        gClean.data()[i] = g;
        pClean.data()[i] = p;
        bufA.data()[i] = g * g;  // will become corr_ii
        bufB.data()[i] = g * p;  // will become corr_ip
    }

    BubbleStatusC st = boxFilter2dClampEdge(
        bufA.data(), bufA.data(), width, height, r, prefixBuf.data(), colStripBuf.data(), cancel);
    if (st != BUBBLE_STATUS_OK) return st;

    st = boxFilter2dClampEdge(
        bufB.data(), bufB.data(), width, height, r, prefixBuf.data(), colStripBuf.data(), cancel);
    if (st != BUBBLE_STATUS_OK) return st;

    st = boxFilter2dClampEdge(
        gClean.data(), meanI.data(), width, height, r, prefixBuf.data(), colStripBuf.data(), cancel);
    if (st != BUBBLE_STATUS_OK) return st;

    st = boxFilter2dClampEdge(
        pClean.data(), meanP.data(), width, height, r, prefixBuf.data(), colStripBuf.data(), cancel);
    if (st != BUBBLE_STATUS_OK) return st;

    // a = cov_ip / (var_i + eps); b = mean_p - a * mean_i
    for (size_t i = 0u; i < n; ++i) {
        const float mi = meanI.data()[i];
        const float mp = meanP.data()[i];
        float varI = bufA.data()[i] - mi * mi;
        if (!(varI > 0.0f)) varI = 0.0f;
        const float covIP = bufB.data()[i] - mi * mp;
        const float a = covIP / (varI + eps);
        const float b = mp - a * mi;
        bufA.data()[i] = a;
        bufB.data()[i] = b;
    }

    st = boxFilter2dClampEdge(
        bufA.data(), bufA.data(), width, height, r, prefixBuf.data(), colStripBuf.data(), cancel);
    if (st != BUBBLE_STATUS_OK) return st;

    st = boxFilter2dClampEdge(
        bufB.data(), bufB.data(), width, height, r, prefixBuf.data(), colStripBuf.data(), cancel);
    if (st != BUBBLE_STATUS_OK) return st;

    // Contrast sharpen & quantize to uint8 matching guidedFilterFixture:
    // q = clamp((mean_a * g + mean_b - 0.38f) * 2.4f, 0.0f, 1.0f)
    // out = floorf(q * 255.0f + 0.5f)
    for (size_t i = 0u; i < n; ++i) {
        const float rawQ = bufA.data()[i] * gClean.data()[i] + bufB.data()[i];
        const float q = clampF((rawQ - 0.38f) * 2.4f, 0.0f, 1.0f);
        outAlphaU8[i] = static_cast<uint8_t>(floorf(q * 255.0f + 0.5f));
    }
    return BUBBLE_STATUS_OK;
}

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
    void* cancelCtx) {
    if (!snappedAlpha || !outShadowRgba) return BUBBLE_STATUS_INVALID_ARG;
    if (width <= 0 || height <= 0 || width > kMaxGuidedDim || height > kMaxGuidedDim) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    if (static_cast<uint64_t>(width) * static_cast<uint64_t>(height) > kMaxGuidedPixels) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    if (outStrideBytes < width * 4) return BUBBLE_STATUS_INVALID_ARG;

    const CancelProbe cancel{cancelFn, cancelCtx, nullptr, 0};
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    size_t n = 0u;
    if (mulOverflowSize(static_cast<size_t>(width), static_cast<size_t>(height), &n)) {
        return BUBBLE_STATUS_OOM;
    }

    OwnedPodBuf<float> blurBuf;
    if (!blurBuf.allocZeroed(n)) return BUBBLE_STATUS_OOM;

    // Shift silhouette vertically by offsetY
    const int32_t shiftY = clampI32(offsetY, -height, height);
    for (int32_t y = 0; y < height; ++y) {
        const int32_t srcY = y - shiftY;
        if (srcY < 0 || srcY >= height) continue;
        const uint8_t* srcRow = snappedAlpha + static_cast<size_t>(srcY) * static_cast<size_t>(width);
        float* dstRow = blurBuf.data() + static_cast<size_t>(y) * static_cast<size_t>(width);
        for (int32_t x = 0; x < width; ++x) {
            dstRow[x] = static_cast<float>(srcRow[x]);
        }
    }

    BubbleStatusC st = boxBlur3PassZeroPad(blurBuf.data(), width, height, blurRadius, cancel);
    if (st != BUBBLE_STATUS_OK) return st;

    const float opacity = clampF(maxOpacity, 0.0f, 1.0f);
    for (int32_t y = 0; y < height; ++y) {
        uint8_t* row = outShadowRgba + static_cast<size_t>(y) * static_cast<size_t>(outStrideBytes);
        const float* srcRow = blurBuf.data() + static_cast<size_t>(y) * static_cast<size_t>(width);
        for (int32_t x = 0; x < width; ++x) {
            uint8_t* px = row + static_cast<size_t>(x) * 4u;
            px[0] = 0u;
            px[1] = 0u;
            px[2] = 0u;
            px[3] = roundClampU8(srcRow[x] * opacity);
        }
    }
    return BUBBLE_STATUS_OK;
}

BubbleStatusC composeEinkStickerRgba(
    uint8_t* inOutRgba,
    int32_t strideBytes,
    const uint8_t* snappedAlpha,
    int32_t width,
    int32_t height,
    int32_t moatRadiusPx,
    int32_t borderRadiusPx,
    BubbleCancelFn cancelFn,
    void* cancelCtx) {
    if (!inOutRgba || !snappedAlpha) return BUBBLE_STATUS_INVALID_ARG;
    if (width <= 0 || height <= 0 || width > kMaxGuidedDim || height > kMaxGuidedDim) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    if (static_cast<uint64_t>(width) * static_cast<uint64_t>(height) > kMaxGuidedPixels) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    if (strideBytes < width * 4) return BUBBLE_STATUS_INVALID_ARG;

    const CancelProbe cancel{cancelFn, cancelCtx, nullptr, 0};
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    size_t n = 0u;
    if (mulOverflowSize(static_cast<size_t>(width), static_cast<size_t>(height), &n)) {
        return BUBBLE_STATUS_OOM;
    }

    OwnedPodBuf<uint8_t> fgBuf;
    OwnedPodBuf<float> dist2Buf;
    if (!fgBuf.alloc(n) || !dist2Buf.alloc(n)) return BUBBLE_STATUS_OOM;

    for (size_t i = 0u; i < n; ++i) {
        fgBuf.data()[i] = (snappedAlpha[i] >= 128u) ? 1u : 0u;
    }

    BubbleStatusC st = computeSquaredEdt2d(fgBuf.data(), width, height, dist2Buf.data(), cancel);
    if (st != BUBBLE_STATUS_OK) return st;

    const int32_t moatR = clampI32(moatRadiusPx, 1, 24);
    const int32_t borderR = clampI32(borderRadiusPx, 1, 16);
    const float moatR2 = static_cast<float>(moatR * moatR);
    const float outerR2 = static_cast<float>((moatR + borderR) * (moatR + borderR));

    // Strictly pure #000000, pure #FFFFFF, or fully transparent (0,0,0,0) — ZERO gray levels!
    for (int32_t y = 0; y < height; ++y) {
        uint8_t* row = inOutRgba + static_cast<size_t>(y) * static_cast<size_t>(strideBytes);
        const size_t rowOff = static_cast<size_t>(y) * static_cast<size_t>(width);
        for (int32_t x = 0; x < width; ++x) {
            const size_t idx = rowOff + static_cast<size_t>(x);
            uint8_t* px = row + static_cast<size_t>(x) * 4u;
            if (fgBuf.data()[idx]) {
                const float luma = premulRgbaToWhiteCompositedLuma(px);
                const uint8_t bw = (luma >= 148.0f) ? 255u : 0u;
                px[0] = bw;
                px[1] = bw;
                px[2] = bw;
                px[3] = 255u;
            } else {
                const float d2 = dist2Buf.data()[idx];
                if (d2 <= moatR2) {
                    px[0] = 255u;
                    px[1] = 255u;
                    px[2] = 255u;
                    px[3] = 255u;
                } else if (d2 <= outerR2) {
                    px[0] = 0u;
                    px[1] = 0u;
                    px[2] = 0u;
                    px[3] = 255u;
                } else {
                    px[0] = 0u;
                    px[1] = 0u;
                    px[2] = 0u;
                    px[3] = 0u;
                }
            }
        }
    }
    return BUBBLE_STATUS_OK;
}

BubbleStatusC applyStickerAlphaPremulRgba(
    uint8_t* inOutForegroundRgba,
    int32_t strideBytes,
    const uint8_t* snappedAlpha,
    int32_t width,
    int32_t height) {
    if (!inOutForegroundRgba || !snappedAlpha) return BUBBLE_STATUS_INVALID_ARG;
    if (width <= 0 || height <= 0 || width > kMaxGuidedDim || height > kMaxGuidedDim ||
        static_cast<uint64_t>(width) * static_cast<uint64_t>(height) > kMaxGuidedPixels) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    if (strideBytes < width * 4) return BUBBLE_STATUS_INVALID_ARG;

    for (int32_t y = 0; y < height; ++y) {
        uint8_t* row = inOutForegroundRgba + static_cast<size_t>(y) * static_cast<size_t>(strideBytes);
        const uint8_t* aRow = snappedAlpha + static_cast<size_t>(y) * static_cast<size_t>(width);
        for (int32_t x = 0; x < width; ++x) {
            uint8_t* px = row + static_cast<size_t>(x) * 4u;
            const uint8_t maskA = aRow[x];
            if (maskA == 0u) {
                px[0] = 0u;
                px[1] = 0u;
                px[2] = 0u;
                px[3] = 0u;
            } else if (maskA < 255u) {
                // Input foreground is premultiplied (typically opaque A=255); scale all 4 channels by maskA/255.
                px[0] = premultiplyU8(px[0], maskA);
                px[1] = premultiplyU8(px[1], maskA);
                px[2] = premultiplyU8(px[2], maskA);
                px[3] = premultiplyU8(px[3], maskA);
            }
        }
    }
    return BUBBLE_STATUS_OK;
}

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
    void* cancelCtx) {
    if (!guideUncoloredRgba || !inOutForegroundRgba || !mask256x256) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    if (width <= 0 || height <= 0 || width > kMaxGuidedDim || height > kMaxGuidedDim) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    if (static_cast<uint64_t>(width) * static_cast<uint64_t>(height) > kMaxGuidedPixels) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    if (guideStrideBytes < width * 4 || fgStrideBytes < width * 4) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    if (outShadowRgbaOrNull && shadowStrideBytes < width * 4) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    if (!isfinite(maskLeft) || !isfinite(maskTop) || !isfinite(maskRight) || !isfinite(maskBottom) ||
        maskRight <= maskLeft || maskBottom <= maskTop) {
        return BUBBLE_STATUS_INVALID_ARG;
    }

    int32_t vx0 = 0, vy0 = 0, vx1 = width, vy1 = height;
    if (!clampValidRect(validX0, validY0, validX1, validY1, width, height, &vx0, &vy0, &vx1, &vy1)) {
        return BUBBLE_STATUS_NOT_FOUND;
    }

    const CancelProbe cancel{cancelFn, cancelCtx, nullptr, 0};
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    size_t n = 0u;
    if (mulOverflowSize(static_cast<size_t>(width), static_cast<size_t>(height), &n)) {
        return BUBBLE_STATUS_OOM;
    }

    OwnedPodBuf<float> guideLuma01;
    OwnedPodBuf<float> probCrop;
    OwnedPodBuf<uint8_t> snappedAlpha;
    if (!guideLuma01.alloc(n) || !probCrop.alloc(n) || !snappedAlpha.alloc(n)) {
        return BUBBLE_STATUS_OOM;
    }

    const float inv255 = 1.0f / 255.0f;
    const float spanX = maskRight - maskLeft;
    const float spanY = maskBottom - maskTop;
    const float invW = 1.0f / static_cast<float>(width);
    const float invH = 1.0f / static_cast<float>(height);

    // 1. Extract uncolored BT.709 guide luma and bilinearly resample mask256 into native crop size.
    for (int32_t y = 0; y < height; ++y) {
        if ((y & 31) == 0 && cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
        const bool yValid = (y >= vy0 && y < vy1);
        const uint8_t* gRow = guideUncoloredRgba + static_cast<size_t>(y) * static_cast<size_t>(guideStrideBytes);
        const size_t rowOff = static_cast<size_t>(y) * static_cast<size_t>(width);
        const float my = maskTop + (static_cast<float>(y) + 0.5f) * invH * spanY - 0.5f;

        for (int32_t x = 0; x < width; ++x) {
            const size_t idx = rowOff + static_cast<size_t>(x);
            guideLuma01.data()[idx] = premulRgbaToWhiteCompositedLuma(gRow + static_cast<size_t>(x) * 4u) * inv255;

            if (!yValid || x < vx0 || x >= vx1) {
                probCrop.data()[idx] = 0.0f;
                continue;
            }
            const float mx = maskLeft + (static_cast<float>(x) + 0.5f) * invW * spanX - 0.5f;
            if (mx < -0.5f || my < -0.5f || mx > 255.5f || my > 255.5f) {
                probCrop.data()[idx] = 0.0f;
            } else {
                const float cmx = clampF(mx, 0.0f, 255.0f);
                const float cmy = clampF(my, 0.0f, 255.0f);
                const int32_t x0 = static_cast<int32_t>(floorf(cmx));
                const int32_t y0 = static_cast<int32_t>(floorf(cmy));
                const int32_t x1 = minI32(x0 + 1, 255);
                const int32_t y1 = minI32(y0 + 1, 255);
                const float wx = cmx - static_cast<float>(x0);
                const float wy = cmy - static_cast<float>(y0);
                const float p00 = mask256x256[y0 * kInputSize + x0];
                const float p10 = mask256x256[y0 * kInputSize + x1];
                const float p01 = mask256x256[y1 * kInputSize + x0];
                const float p11 = mask256x256[y1 * kInputSize + x1];
                const float top = p00 * (1.0f - wx) + p10 * wx;
                const float bot = p01 * (1.0f - wx) + p11 * wx;
                probCrop.data()[idx] = clampF(top * (1.0f - wy) + bot * wy, 0.0f, 1.0f);
            }
        }
    }

    // 2. Run Fast Guided Filter (r=4, eps=1e-3f) using STRICTLY uncolored guide luma inside valid page bounds!
    const bool isClipped = (vx0 > 0 || vy0 > 0 || vx1 < width || vy1 < height);
    BubbleStatusC st = BUBBLE_STATUS_OK;
    if (!isClipped) {
        st = guidedFilterSnapMaskToNativeCrop(
            guideLuma01.data(),
            probCrop.data(),
            width,
            height,
            4,
            1.0e-3f,
            snappedAlpha.data(),
            cancelFn,
            cancelCtx);
    } else {
        memset(snappedAlpha.data(), 0, n);
        const int32_t subW = vx1 - vx0;
        const int32_t subH = vy1 - vy0;
        size_t subN = 0u;
        if (mulOverflowSize(static_cast<size_t>(subW), static_cast<size_t>(subH), &subN)) {
            return BUBBLE_STATUS_OOM;
        }
        OwnedPodBuf<float> subGuide;
        OwnedPodBuf<float> subProb;
        OwnedPodBuf<uint8_t> subAlpha;
        if (!subGuide.alloc(subN) || !subProb.alloc(subN) || !subAlpha.alloc(subN)) {
            return BUBBLE_STATUS_OOM;
        }
        for (int32_t sy = 0; sy < subH; ++sy) {
            const size_t srcOff = static_cast<size_t>(vy0 + sy) * static_cast<size_t>(width) + static_cast<size_t>(vx0);
            const size_t dstOff = static_cast<size_t>(sy) * static_cast<size_t>(subW);
            memcpy(subGuide.data() + dstOff, guideLuma01.data() + srcOff, static_cast<size_t>(subW) * sizeof(float));
            memcpy(subProb.data() + dstOff, probCrop.data() + srcOff, static_cast<size_t>(subW) * sizeof(float));
        }
        st = guidedFilterSnapMaskToNativeCrop(
            subGuide.data(),
            subProb.data(),
            subW,
            subH,
            4,
            1.0e-3f,
            subAlpha.data(),
            cancelFn,
            cancelCtx);
        if (st == BUBBLE_STATUS_OK) {
            for (int32_t sy = 0; sy < subH; ++sy) {
                const size_t dstOff = static_cast<size_t>(vy0 + sy) * static_cast<size_t>(width) + static_cast<size_t>(vx0);
                const size_t srcOff = static_cast<size_t>(sy) * static_cast<size_t>(subW);
                memcpy(snappedAlpha.data() + dstOff, subAlpha.data() + srcOff, static_cast<size_t>(subW));
            }
        }
    }
    if (st != BUBBLE_STATUS_OK) return st;

    // 3. Enforce clean transparent guard border so drop shadow / e-ink moat never clips at canvas edge.
    const int32_t guard = clampI32(guardMarginPx, 0, minI32(width, height) / 3);
    if (guard > 0) {
        for (int32_t y = 0; y < height; ++y) {
            uint8_t* aRow = snappedAlpha.data() + static_cast<size_t>(y) * static_cast<size_t>(width);
            if (y < guard || y >= height - guard) {
                memset(aRow, 0, static_cast<size_t>(width));
            } else {
                memset(aRow, 0, static_cast<size_t>(guard));
                memset(aRow + (width - guard), 0, static_cast<size_t>(guard));
            }
        }
    }

    // 4. Stage-4 white-core distance-anchored dark-spike shaving (skipped for dark bubbles)
    //    + AA-preserving interior hole fill, then re-clamp off-page alpha to 0.
    st = refineStickerAlphaStage4(
        guideLuma01.data(),
        snappedAlpha.data(),
        width,
        height,
        isDarkBubble,
        cancelFn,
        cancelCtx);
    if (st != BUBBLE_STATUS_OK) return st;
    zeroU8OutsideRect(snappedAlpha.data(), width, height, vx0, vy0, vx1, vy1);

    // 5. Final sticker composition: e-ink pure B&W moat+outline vs color premultiplied alpha + shadow.
    if (einkMode) {
        return composeEinkStickerRgba(
            inOutForegroundRgba,
            fgStrideBytes,
            snappedAlpha.data(),
            width,
            height,
            einkMoatRadiusPx > 0 ? einkMoatRadiusPx : 4,
            einkBorderRadiusPx > 0 ? einkBorderRadiusPx : 2,
            cancelFn,
            cancelCtx);
    }

    st = applyStickerAlphaPremulRgba(
        inOutForegroundRgba,
        fgStrideBytes,
        snappedAlpha.data(),
        width,
        height);
    if (st != BUBBLE_STATUS_OK) return st;

    if (outShadowRgbaOrNull) {
        st = generateStickerShadowRgba(
            snappedAlpha.data(),
            width,
            height,
            shadowOffsetY,
            shadowBlurRadius,
            0.40f,
            outShadowRgbaOrNull,
            shadowStrideBytes,
            cancelFn,
            cancelCtx);
        if (st != BUBBLE_STATUS_OK) return st;
    }
    return BUBBLE_STATUS_OK;
}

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
    void* cancelCtx) {
    return applyGuidedStickerCutoutRgbaClipped(
        guideUncoloredRgba,
        guideStrideBytes,
        inOutForegroundRgba,
        fgStrideBytes,
        outShadowRgbaOrNull,
        shadowStrideBytes,
        width,
        height,
        mask256x256,
        maskLeft,
        maskTop,
        maskRight,
        maskBottom,
        guardMarginPx,
        shadowOffsetY,
        shadowBlurRadius,
        einkMoatRadiusPx,
        einkBorderRadiusPx,
        einkMode,
        isDarkBubble,
        0,
        0,
        width,
        height,
        cancelFn,
        cancelCtx);
}

}  // extern "C"
