/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// INVARIANT(§6.15)

#include "bubble_detector_core.h"

#if defined(__wasm__)
#include <stddef.h>
#include <stdint.h>
extern "C" {
void* malloc(size_t size);
void* calloc(size_t count, size_t size);
void* realloc(void* ptr, size_t size);
void free(void* ptr);
void* memcpy(void* dst, const void* src, size_t n);
void* memmove(void* dst, const void* src, size_t n);
void* memset(void* dst, int c, size_t n);
double log(double x);
float hypotf(float x, float y);
}
[[maybe_unused]] static inline float sqrtf(float x) noexcept { return __builtin_sqrtf(x); }
[[maybe_unused]] static inline double sqrt(double x) noexcept { return __builtin_sqrt(x); }
[[maybe_unused]] static inline float floorf(float x) noexcept { return __builtin_floorf(x); }
[[maybe_unused]] static inline double floor(double x) noexcept { return __builtin_floor(x); }
[[maybe_unused]] static inline float ceilf(float x) noexcept { return __builtin_ceilf(x); }
[[maybe_unused]] static inline double ceil(double x) noexcept { return __builtin_ceil(x); }
[[maybe_unused]] static inline float fabsf(float x) noexcept { return __builtin_fabsf(x); }
[[maybe_unused]] static inline double fabs(double x) noexcept { return __builtin_fabs(x); }
[[maybe_unused]] static inline bool isfinite(float x) noexcept { return __builtin_isfinite(x); }
[[maybe_unused]] static inline bool isfinite(double x) noexcept { return __builtin_isfinite(x); }
#else
#include <math.h>
#include <stddef.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#endif

namespace {

constexpr uint8_t DARK_FLOOR = 64;
constexpr uint8_t DARK_FILL_FLOOR = 96;
constexpr uint8_t BRIGHT_HOLE_FLOOR = 200;

constexpr double COS_16[16] = {
    1.0,
    0.9238795325112867,
    0.7071067811865476,
    0.3826834323650898,
    0.0,
    -0.3826834323650898,
    -0.7071067811865476,
    -0.9238795325112867,
    -1.0,
    -0.9238795325112867,
    -0.7071067811865476,
    -0.3826834323650898,
    0.0,
    0.3826834323650898,
    0.7071067811865476,
    0.9238795325112867,
};

constexpr double SIN_16[16] = {
    0.0,
    0.3826834323650898,
    0.7071067811865476,
    0.9238795325112867,
    1.0,
    0.9238795325112867,
    0.7071067811865476,
    0.3826834323650898,
    0.0,
    -0.3826834323650898,
    -0.7071067811865476,
    -0.9238795325112867,
    -1.0,
    -0.9238795325112867,
    -0.7071067811865476,
    -0.3826834323650898,
};

static inline bool isCanceled(BubbleCancelFn fn, void* ctx) {
    return fn != nullptr && fn(ctx);
}

static inline int32_t minI32(int32_t a, int32_t b) { return a < b ? a : b; }
static inline int32_t maxI32(int32_t a, int32_t b) { return a > b ? a : b; }
static inline int64_t minI64(int64_t a, int64_t b) { return a < b ? a : b; }
static inline int64_t maxI64(int64_t a, int64_t b) { return a > b ? a : b; }
static inline int32_t clampI32(int32_t v, int32_t lo, int32_t hi) {
    return v < lo ? lo : (v > hi ? hi : v);
}
static inline int32_t clampI64ToI32(int64_t v, int32_t lo, int32_t hi) {
    const int64_t lo64 = static_cast<int64_t>(lo);
    const int64_t hi64 = static_cast<int64_t>(hi);
    if (v < lo64) return lo;
    if (v > hi64) return hi;
    return static_cast<int32_t>(v);
}

static inline float minF(float a, float b) { return a < b ? a : b; }
static inline float maxF(float a, float b) { return a > b ? a : b; }
static inline float clampF(float v, float lo, float hi) {
    return v < lo ? lo : (v > hi ? hi : v);
}

static inline double minD(double a, double b) { return a < b ? a : b; }
static inline double maxD(double a, double b) { return a > b ? a : b; }
static inline double clampD(double v, double lo, double hi) {
    return v < lo ? lo : (v > hi ? hi : v);
}

// Matches JS Math.round(x) (round half toward +infinity) for finite numbers, saturating on overflow.
static inline int32_t roundToI32(double x) {
    if (!isfinite(x)) return 0;
    const double r = floor(x + 0.5);
    if (r <= static_cast<double>(INT32_MIN)) return INT32_MIN;
    if (r >= static_cast<double>(INT32_MAX)) return INT32_MAX;
    return static_cast<int32_t>(r);
}

// Self-contained, zero-STL, exception-free RAII heap buffer for POD types.
template <typename T>
class OwnedBuf {
public:
    OwnedBuf() : ptr_(nullptr), count_(0) {}
    ~OwnedBuf() { reset(); }

    OwnedBuf(const OwnedBuf&) = delete;
    OwnedBuf& operator=(const OwnedBuf&) = delete;

    OwnedBuf(OwnedBuf&& other) noexcept : ptr_(other.ptr_), count_(other.count_) {
        other.ptr_ = nullptr;
        other.count_ = 0;
    }

    OwnedBuf& operator=(OwnedBuf&& other) noexcept {
        if (this != &other) {
            reset();
            ptr_ = other.ptr_;
            count_ = other.count_;
            other.ptr_ = nullptr;
            other.count_ = 0;
        }
        return *this;
    }

    bool allocate(size_t count) {
        reset();
        if (count == 0) return true;
        if (count > SIZE_MAX / sizeof(T)) return false;
        void* mem = malloc(count * sizeof(T));
        if (mem == nullptr) return false;
        ptr_ = static_cast<T*>(mem);
        count_ = count;
        return true;
    }

    bool allocateZeroed(size_t count) {
        reset();
        if (count == 0) return true;
        if (count > SIZE_MAX / sizeof(T)) return false;
        void* mem = calloc(count, sizeof(T));
        if (mem == nullptr) return false;
        ptr_ = static_cast<T*>(mem);
        count_ = count;
        return true;
    }

    void reset() {
        if (ptr_ != nullptr) {
            free(ptr_);
            ptr_ = nullptr;
        }
        count_ = 0;
    }

    T* data() { return ptr_; }
    const T* data() const { return ptr_; }
    size_t size() const { return count_; }
    bool empty() const { return count_ == 0; }
    explicit operator bool() const { return ptr_ != nullptr; }
    T& operator[](size_t idx) { return ptr_[idx]; }
    const T& operator[](size_t idx) const { return ptr_[idx]; }

private:
    T* ptr_;
    size_t count_;
};

// Minimal growable POD array backed solely by realloc/free (APP_STL := none safe).
template <typename T>
class PodList {
public:
    PodList() : ptr_(nullptr), size_(0), cap_(0) {}
    ~PodList() { reset(); }

    PodList(const PodList&) = delete;
    PodList& operator=(const PodList&) = delete;

    PodList(PodList&& other) noexcept : ptr_(other.ptr_), size_(other.size_), cap_(other.cap_) {
        other.ptr_ = nullptr;
        other.size_ = 0;
        other.cap_ = 0;
    }

    PodList& operator=(PodList&& other) noexcept {
        if (this != &other) {
            reset();
            ptr_ = other.ptr_;
            size_ = other.size_;
            cap_ = other.cap_;
            other.ptr_ = nullptr;
            other.size_ = 0;
            other.cap_ = 0;
        }
        return *this;
    }

    bool reserve(size_t newCap) {
        if (newCap <= cap_) return true;
        if (newCap > SIZE_MAX / sizeof(T)) return false;
        void* mem = realloc(ptr_, newCap * sizeof(T));
        if (mem == nullptr) return false;
        ptr_ = static_cast<T*>(mem);
        cap_ = newCap;
        return true;
    }

    bool resize(size_t newSize) {
        if (newSize > cap_ && !reserve(newSize)) return false;
        size_ = newSize;
        return true;
    }

    bool push(const T& item) {
        if (size_ == cap_) {
            size_t nextCap = cap_ == 0 ? 32u : (cap_ <= SIZE_MAX / 2u ? cap_ * 2u : SIZE_MAX);
            if (nextCap <= cap_ || !reserve(nextCap)) return false;
        }
        ptr_[size_++] = item;
        return true;
    }

    void clear() { size_ = 0; }

    void reset() {
        if (ptr_ != nullptr) {
            free(ptr_);
            ptr_ = nullptr;
        }
        size_ = 0;
        cap_ = 0;
    }

    T* data() { return ptr_; }
    const T* data() const { return ptr_; }
    size_t size() const { return size_; }
    bool empty() const { return size_ == 0; }
    T& operator[](size_t idx) { return ptr_[idx]; }
    const T& operator[](size_t idx) const { return ptr_[idx]; }

private:
    T* ptr_;
    size_t size_;
    size_t cap_;
};

// Deterministic, zero-STL, iterative stable merge sort (O(N log N) worst-case).
template <typename T, typename Less>
void stableSort(T* data, size_t count, Less less) {
    if (count < 2) return;
    if (count <= 24) {
        for (size_t i = 1; i < count; ++i) {
            T key = data[i];
            size_t j = i;
            while (j > 0 && less(key, data[j - 1])) {
                data[j] = data[j - 1];
                --j;
            }
            data[j] = key;
        }
        return;
    }

    OwnedBuf<T> scratch;
    if (!scratch.allocate(count)) {
        // Fallback under extreme memory pressure: in-place stable insertion sort.
        for (size_t i = 1; i < count; ++i) {
            T key = data[i];
            size_t j = i;
            while (j > 0 && less(key, data[j - 1])) {
                data[j] = data[j - 1];
                --j;
            }
            data[j] = key;
        }
        return;
    }

    const size_t kRun = 16;
    for (size_t start = 0; start < count; start += kRun) {
        size_t end = start + kRun < count ? start + kRun : count;
        for (size_t i = start + 1; i < end; ++i) {
            T key = data[i];
            size_t j = i;
            while (j > start && less(key, data[j - 1])) {
                data[j] = data[j - 1];
                --j;
            }
            data[j] = key;
        }
    }

    T* src = data;
    T* dst = scratch.data();
    for (size_t width = kRun; width < count; width *= 2) {
        for (size_t left = 0; left < count; left += width * 2) {
            size_t mid = left + width < count ? left + width : count;
            size_t right = left + width * 2 < count ? left + width * 2 : count;
            size_t i = left;
            size_t j = mid;
            size_t k = left;
            while (i < mid && j < right) {
                if (less(src[j], src[i])) {
                    dst[k++] = src[j++];
                } else {
                    dst[k++] = src[i++];
                }
            }
            while (i < mid) dst[k++] = src[i++];
            while (j < right) dst[k++] = src[j++];
        }
        T* tmp = src;
        src = dst;
        dst = tmp;
    }
    if (src != data) {
        memcpy(data, src, count * sizeof(T));
    }
}

static double medianInPlace(double* values, size_t count) {
    if (count == 0) return 0.0;
    stableSort(values, count, [](double a, double b) { return a < b; });
    return values[count / 2];
}

struct Component {
    int32_t id;
    int32_t area;
    int32_t x;
    int32_t y;
    int32_t w;
    int32_t h;
    uint8_t borderTouch;
};

struct StrokeBox {
    int32_t x;
    int32_t y;
    int32_t w;
    int32_t h;
    int32_t area;
};

struct TextEvidence {
    int32_t count;
    int32_t rows;
    double density;
    double score;
};

struct InteriorStats {
    double mean;
    double rawNonInkMean;
    double stdDev;
};

struct DetachedStrokeStats {
    int32_t total;
    int32_t centered;
};

struct WhiteCandidate {
    Component comp;
    BubbleCandidateC cand;
};

static inline uint8_t premulRgbaToWhiteBgLuma(uint8_t r, uint8_t g, uint8_t b, uint8_t a) {
    const uint32_t acc = 77u * static_cast<uint32_t>(r) +
                         150u * static_cast<uint32_t>(g) +
                         29u * static_cast<uint32_t>(b) +
                         (255u - static_cast<uint32_t>(a)) * 255u + 128u;
    const uint32_t luma = acc >> 8;
    return static_cast<uint8_t>(luma > 255u ? 255u : luma);
}

/**
 * Optimization #1: Fused strided premultiplied RGBA_8888 -> Gray8 downsampling.
 * Reads directly from the caller's strided RGBA ROI and produces a single Gray8
 * working buffer without allocating an intermediate scaled RGBA bitmap.
 */
static BubbleStatusC fusedSampleRgbaToGray(
    const uint8_t* rgba,
    size_t srcStrideBytes,
    int32_t roiX,
    int32_t roiY,
    int32_t roiW,
    int32_t roiH,
    int32_t workW,
    int32_t workH,
    bool invertLuma,
    uint8_t* outGray,
    BubbleCancelFn cancelFn,
    void* cancelCtx) {
    if (workW == roiW && workH == roiH) {
        const size_t xByteOff = static_cast<size_t>(roiX) * 4u;
        for (int32_t y = 0; y < workH; ++y) {
            if ((y & 63) == 0 && isCanceled(cancelFn, cancelCtx)) {
                return BUBBLE_STATUS_CANCELED;
            }
            const uint8_t* srcRow = rgba + static_cast<size_t>(roiY + y) * srcStrideBytes + xByteOff;
            uint8_t* dstRow = outGray + static_cast<size_t>(y) * static_cast<size_t>(workW);
            if (!invertLuma) {
                for (int32_t x = 0; x < workW; ++x) {
                    const uint8_t* p = srcRow + static_cast<size_t>(x) * 4u;
                    dstRow[x] = premulRgbaToWhiteBgLuma(p[0], p[1], p[2], p[3]);
                }
            } else {
                for (int32_t x = 0; x < workW; ++x) {
                    const uint8_t* p = srcRow + static_cast<size_t>(x) * 4u;
                    dstRow[x] = static_cast<uint8_t>(255u - premulRgbaToWhiteBgLuma(p[0], p[1], p[2], p[3]));
                }
            }
        }
        return BUBBLE_STATUS_OK;
    }

    OwnedBuf<size_t> xOff0;
    OwnedBuf<size_t> xOff1;
    if (!xOff0.allocate(static_cast<size_t>(workW)) ||
        !xOff1.allocate(static_cast<size_t>(workW))) {
        return BUBBLE_STATUS_OOM;
    }

    const int64_t denomX = static_cast<int64_t>(workW) * 4;
    const int64_t denomY = static_cast<int64_t>(workH) * 4;
    const int32_t maxSrcX = roiX + roiW - 1;
    const int32_t maxSrcY = roiY + roiH - 1;

    for (int32_t wx = 0; wx < workW; ++wx) {
        int32_t sx0 = roiX + static_cast<int32_t>((static_cast<int64_t>(4 * wx + 1) * roiW) / denomX);
        int32_t sx1 = roiX + static_cast<int32_t>((static_cast<int64_t>(4 * wx + 3) * roiW) / denomX);
        if (sx0 > maxSrcX) sx0 = maxSrcX;
        if (sx1 > maxSrcX) sx1 = maxSrcX;
        xOff0[static_cast<size_t>(wx)] = static_cast<size_t>(sx0) * 4u;
        xOff1[static_cast<size_t>(wx)] = static_cast<size_t>(sx1) * 4u;
    }

    const size_t* off0 = xOff0.data();
    const size_t* off1 = xOff1.data();

    for (int32_t wy = 0; wy < workH; ++wy) {
        if ((wy & 63) == 0 && isCanceled(cancelFn, cancelCtx)) {
            return BUBBLE_STATUS_CANCELED;
        }
        int32_t sy0 = roiY + static_cast<int32_t>((static_cast<int64_t>(4 * wy + 1) * roiH) / denomY);
        int32_t sy1 = roiY + static_cast<int32_t>((static_cast<int64_t>(4 * wy + 3) * roiH) / denomY);
        if (sy0 > maxSrcY) sy0 = maxSrcY;
        if (sy1 > maxSrcY) sy1 = maxSrcY;

        const uint8_t* r0 = rgba + static_cast<size_t>(sy0) * srcStrideBytes;
        const uint8_t* r1 = rgba + static_cast<size_t>(sy1) * srcStrideBytes;
        uint8_t* dstRow = outGray + static_cast<size_t>(wy) * static_cast<size_t>(workW);

        for (int32_t wx = 0; wx < workW; ++wx) {
            const size_t o0 = off0[wx];
            const size_t o1 = off1[wx];
            const uint8_t* p00 = r0 + o0;
            const uint8_t* p01 = r0 + o1;
            const uint8_t* p10 = r1 + o0;
            const uint8_t* p11 = r1 + o1;

            const uint32_t r = static_cast<uint32_t>(p00[0]) + p01[0] + p10[0] + p11[0];
            const uint32_t g = static_cast<uint32_t>(p00[1]) + p01[1] + p10[1] + p11[1];
            const uint32_t b = static_cast<uint32_t>(p00[2]) + p01[2] + p10[2] + p11[2];
            const uint32_t a = static_cast<uint32_t>(p00[3]) + p01[3] + p10[3] + p11[3];
            const uint32_t acc = 77u * r + 150u * g + 29u * b + (1020u - a) * 255u + 512u;
            uint32_t avg = acc >> 10;
            if (avg > 255u) avg = 255u;
            dstRow[wx] = invertLuma ? static_cast<uint8_t>(255u - avg) : static_cast<uint8_t>(avg);
        }
    }
    return BUBBLE_STATUS_OK;
}

static BubbleStatusC contrastStretchInPlace(
    uint8_t* gray,
    int32_t width,
    int32_t height,
    BubbleCancelFn cancelFn,
    void* cancelCtx) {
    uint32_t histogram[256];
    memset(histogram, 0, sizeof(histogram));
    const size_t w = static_cast<size_t>(width);

    for (int32_t y = 0; y < height; ++y) {
        if ((y & 63) == 0 && isCanceled(cancelFn, cancelCtx)) {
            return BUBBLE_STATUS_CANCELED;
        }
        const uint8_t* row = gray + static_cast<size_t>(y) * w;
        for (int32_t x = 0; x < width; ++x) {
            histogram[row[x]] += 1u;
        }
    }

    const size_t total = static_cast<size_t>(width) * static_cast<size_t>(height);
    size_t target = static_cast<size_t>(floor(static_cast<double>(total) * 0.02));
    if (target < 1u) target = 1u;

    int32_t low = 0;
    int32_t high = 255;
    size_t accum = 0;
    for (int32_t i = 0; i < 256; ++i) {
        accum += histogram[i];
        if (accum >= target) {
            low = i;
            break;
        }
    }
    accum = 0;
    for (int32_t i = 255; i >= 0; --i) {
        accum += histogram[i];
        if (accum >= target) {
            high = i;
            break;
        }
    }
    if (high - low < 24) return BUBBLE_STATUS_OK;

    uint8_t lut[256];
    const double scale = 255.0 / static_cast<double>(high - low);
    for (int32_t v = 0; v < 256; ++v) {
        double mapped = clampD(static_cast<double>(v - low) * scale, 0.0, 255.0);
        lut[v] = static_cast<uint8_t>(roundToI32(mapped));
    }

    for (int32_t y = 0; y < height; ++y) {
        if ((y & 63) == 0 && isCanceled(cancelFn, cancelCtx)) {
            return BUBBLE_STATUS_CANCELED;
        }
        uint8_t* row = gray + static_cast<size_t>(y) * w;
        for (int32_t x = 0; x < width; ++x) {
            row[x] = lut[row[x]];
        }
    }
    return BUBBLE_STATUS_OK;
}

static BubbleStatusC boxBlur3(
    const uint8_t* source,
    int32_t width,
    int32_t height,
    uint8_t* target,
    BubbleCancelFn cancelFn,
    void* cancelCtx) {
    const size_t w = static_cast<size_t>(width);
    for (int32_t y = 0; y < height; ++y) {
        if ((y & 63) == 0 && isCanceled(cancelFn, cancelCtx)) {
            return BUBBLE_STATUS_CANCELED;
        }
        uint8_t* dstRow = target + static_cast<size_t>(y) * w;
        if (y > 0 && y + 1 < height && width >= 3) {
            const uint8_t* rPrev = source + static_cast<size_t>(y - 1) * w;
            const uint8_t* rCurr = source + static_cast<size_t>(y) * w;
            const uint8_t* rNext = source + static_cast<size_t>(y + 1) * w;

            uint32_t col0 = static_cast<uint32_t>(rPrev[0]) + rCurr[0] + rNext[0];
            uint32_t col1 = static_cast<uint32_t>(rPrev[1]) + rCurr[1] + rNext[1];
            dstRow[0] = static_cast<uint8_t>((col0 + col1 + 3u) / 6u);

            for (int32_t x = 1; x + 1 < width; ++x) {
                uint32_t col2 = static_cast<uint32_t>(rPrev[x + 1]) + rCurr[x + 1] + rNext[x + 1];
                dstRow[x] = static_cast<uint8_t>((col0 + col1 + col2 + 4u) / 9u);
                col0 = col1;
                col1 = col2;
            }
            dstRow[width - 1] = static_cast<uint8_t>((col0 + col1 + 3u) / 6u);
        } else {
            const int32_t y0 = y > 0 ? y - 1 : y;
            const int32_t y1 = y + 1 < height ? y + 1 : y;
            for (int32_t x = 0; x < width; ++x) {
                const int32_t x0 = x > 0 ? x - 1 : x;
                const int32_t x1 = x + 1 < width ? x + 1 : x;
                uint32_t sum = 0;
                uint32_t count = 0;
                for (int32_t yy = y0; yy <= y1; ++yy) {
                    const uint8_t* row = source + static_cast<size_t>(yy) * w;
                    for (int32_t xx = x0; xx <= x1; ++xx) {
                        sum += row[xx];
                        count += 1u;
                    }
                }
                dstRow[x] = static_cast<uint8_t>((sum + (count >> 1)) / count);
            }
        }
    }
    return BUBBLE_STATUS_OK;
}

/**
 * Optimizations #2 & #3:
 * - 104-row circular sliding integral buffer (2*radius + 2 <= 102 <= 104 rows)
 *   storing uint32_t sum_ring and uint64_t sum_sq_ring (~1.25 MB at width=1024).
 * - Popoviciu variance upper-bound short-circuit: for [0, 255] luma, std <= 127.5
 *   < 128 implies threshold <= mean, so value < DARK_FLOOR sets ink=1 directly,
 *   value >= mean skips immediately, and exact integer variance < 16 skips sqrtf.
 */
static BubbleStatusC buildInkMaskSauvolaRing(
    const uint8_t* gray,
    int32_t width,
    int32_t height,
    uint8_t* ink,
    BubbleCancelFn cancelFn,
    void* cancelCtx) {
    const int32_t minDim = minI32(width, height);
    const int32_t rawWin = roundToI32(0.03 * static_cast<double>(minDim));
    const int32_t oddWin = (rawWin % 2 == 0) ? (rawWin + 1) : rawWin;
    const int32_t windowSize = clampI32(oddWin, 15, 101);
    const int32_t radius = windowSize / 2;  // 7 .. 50
    const int32_t ringRows = 2 * radius + 2;  // 16 .. 102 (<= 104)
    if (width <= 0 || height <= 0) return BUBBLE_STATUS_INVALID_ARG;
    const uint64_t stride64 = static_cast<uint64_t>(width) + 1ull;
    const uint64_t ringRows64 = static_cast<uint64_t>(ringRows);
    const uint64_t maxRingCells = static_cast<uint64_t>(SIZE_MAX) / sizeof(uint64_t);
    if (stride64 > maxRingCells / ringRows64) {
        return BUBBLE_STATUS_OOM;
    }
    const size_t stride = static_cast<size_t>(stride64);
    const size_t ringCells = static_cast<size_t>(ringRows64 * stride64);

    OwnedBuf<uint32_t> sumRing;
    OwnedBuf<uint64_t> sumSqRing;
    if (!sumRing.allocate(ringCells) || !sumSqRing.allocate(ringCells)) {
        return BUBBLE_STATUS_OOM;
    }

    // Integral row 0 is all zeros.
    memset(sumRing.data(), 0, stride * sizeof(uint32_t));
    memset(sumSqRing.data(), 0, stride * sizeof(uint64_t));

    int32_t filledRow = 0;
    const size_t w = static_cast<size_t>(width);

    for (int32_t y = 0; y < height; ++y) {
        if ((y & 63) == 0 && isCanceled(cancelFn, cancelCtx)) {
            return BUBBLE_STATUS_CANCELED;
        }
        const int32_t y0 = y > radius ? y - radius : 0;
        const int32_t y1 = y + radius < height ? y + radius : height - 1;
        const int32_t needRow = y1 + 1;

        while (filledRow < needRow) {
            const int32_t prevIdx = filledRow % ringRows;
            ++filledRow;
            const int32_t currIdx = filledRow % ringRows;
            const uint32_t* prevSum = sumRing.data() + static_cast<size_t>(prevIdx) * stride;
            uint32_t* currSum = sumRing.data() + static_cast<size_t>(currIdx) * stride;
            const uint64_t* prevSq = sumSqRing.data() + static_cast<size_t>(prevIdx) * stride;
            uint64_t* currSq = sumSqRing.data() + static_cast<size_t>(currIdx) * stride;
            const uint8_t* srcRow = gray + static_cast<size_t>(filledRow - 1) * w;

            currSum[0] = 0u;
            currSq[0] = 0ull;
            uint32_t rowSum = 0u;
            uint64_t rowSq = 0ull;
            for (int32_t x = 0; x < width; ++x) {
                const uint32_t v = srcRow[x];
                rowSum += v;
                rowSq += static_cast<uint64_t>(v) * static_cast<uint64_t>(v);
                currSum[x + 1] = prevSum[x + 1] + rowSum;
                currSq[x + 1] = prevSq[x + 1] + rowSq;
            }
        }

        const uint32_t* topSum = sumRing.data() + static_cast<size_t>(y0 % ringRows) * stride;
        const uint32_t* botSum = sumRing.data() + static_cast<size_t>(needRow % ringRows) * stride;
        const uint64_t* topSq = sumSqRing.data() + static_cast<size_t>(y0 % ringRows) * stride;
        const uint64_t* botSq = sumSqRing.data() + static_cast<size_t>(needRow % ringRows) * stride;
        const uint8_t* grayRow = gray + static_cast<size_t>(y) * w;
        uint8_t* inkRow = ink + static_cast<size_t>(y) * w;
        const uint32_t rowSpan = static_cast<uint32_t>(y1 - y0 + 1);

        for (int32_t x = 0; x < width; ++x) {
            const uint8_t value = grayRow[x];
            if (value < DARK_FLOOR) {
                inkRow[x] = 1u;
                continue;
            }
            const int32_t x0 = x > radius ? x - radius : 0;
            const int32_t x1 = x + radius < width ? x + radius : width - 1;
            const uint32_t count = static_cast<uint32_t>(x1 - x0 + 1) * rowSpan;
            const uint32_t rectSum = botSum[x1 + 1] - topSum[x1 + 1] - botSum[x0] + topSum[x0];

            // Popoviciu short-circuit: threshold <= mean always for [0, 255] luma.
            if (static_cast<uint32_t>(value) * count >= rectSum) {
                inkRow[x] = 0u;
                continue;
            }

            const uint64_t rectSumSq = botSq[x1 + 1] - topSq[x1 + 1] - botSq[x0] + topSq[x0];
            const uint64_t count64 = static_cast<uint64_t>(count);
            const uint64_t countSq = count64 * count64;
            const uint64_t rectSum64 = static_cast<uint64_t>(rectSum);
            const uint64_t term = count64 * rectSumSq;
            const uint64_t sqSum = rectSum64 * rectSum64;
            if (term <= sqSum) {
                inkRow[x] = 0u;
                continue;
            }
            const uint64_t varNum = term - sqSum;
            if (varNum < 16ull * countSq) {
                inkRow[x] = 0u;
                continue;
            }

            const float mean = static_cast<float>(rectSum) / static_cast<float>(count);
            const float stdVal = sqrtf(static_cast<float>(varNum) / static_cast<float>(countSq));
            const float threshold = mean * (1.0f + 0.2f * (stdVal * (1.0f / 128.0f) - 1.0f));
            inkRow[x] = (static_cast<float>(value) < threshold) ? 1u : 0u;
        }
    }
    return BUBBLE_STATUS_OK;
}

static inline int32_t ufFind(int32_t* parent, int32_t x) {
    while (parent[x] != x) {
        parent[x] = parent[parent[x]];
        x = parent[x];
    }
    return x;
}

static inline int32_t ufUnion(int32_t* parent, int32_t a, int32_t b) {
    a = ufFind(parent, a);
    b = ufFind(parent, b);
    if (a == b) return a;
    if (a < b) {
        parent[b] = a;
        return a;
    }
    parent[a] = b;
    return b;
}

/**
 * Two-pass scanline Union-Find connected-component labeling.
 * Foreground predicate is unified as `static_cast<uint8_t>(src[i] - fgLo) <= fgRange`,
 * avoiding extra mask buffers for nonInk / dark / brightHole channels and keeping
 * peak memory strictly free of a W*H DFS stack.
 */
static BubbleStatusC labelComponentsRange(
    const uint8_t* src,
    int32_t width,
    int32_t height,
    uint8_t fgLo,
    uint8_t fgRange,
    bool eightConnected,
    int32_t* labels,
    bool writeFinalLabels,
    PodList<Component>& outComponents,
    BubbleCancelFn cancelFn,
    void* cancelCtx) {
    outComponents.clear();
    PodList<int32_t> parent;
    if (!parent.reserve(1024u) || !parent.push(0)) {
        return BUBBLE_STATUS_OOM;
    }

    int32_t nextLabel = 1;
    const size_t w = static_cast<size_t>(width);

    // Pass 1: provisional scanline labels + equivalence tree.
    for (int32_t y = 0; y < height; ++y) {
        if ((y & 63) == 0 && isCanceled(cancelFn, cancelCtx)) {
            return BUBBLE_STATUS_CANCELED;
        }
        const uint8_t* srcRow = src + static_cast<size_t>(y) * w;
        int32_t* curRow = labels + static_cast<size_t>(y) * w;
        const int32_t* upRow = y > 0 ? (curRow - w) : nullptr;

        if (eightConnected) {
            for (int32_t x = 0; x < width; ++x) {
                if (static_cast<uint8_t>(srcRow[x] - fgLo) > fgRange) {
                    curRow[x] = 0;
                    continue;
                }
                const int32_t lUp = upRow != nullptr ? upRow[x] : 0;
                if (lUp != 0) {
                    curRow[x] = lUp;
                    continue;
                }
                const int32_t lLeft = x > 0 ? curRow[x - 1] : 0;
                int32_t best = lLeft;
                if (best != 0) {
                    if (upRow != nullptr && x + 1 < width) {
                        const int32_t lUR = upRow[x + 1];
                        if (lUR != 0 && lUR != best) {
                            best = ufUnion(parent.data(), best, lUR);
                        }
                    }
                    curRow[x] = best;
                    continue;
                }
                if (upRow != nullptr) {
                    if (x > 0) {
                        const int32_t lUL = upRow[x - 1];
                        if (lUL != 0) best = lUL;
                    }
                    if (x + 1 < width) {
                        const int32_t lUR = upRow[x + 1];
                        if (lUR != 0) {
                            best = (best == 0) ? lUR : ufUnion(parent.data(), best, lUR);
                        }
                    }
                }
                if (best == 0) {
                    if (!parent.push(nextLabel)) return BUBBLE_STATUS_OOM;
                    best = nextLabel++;
                }
                curRow[x] = best;
            }
        } else {
            for (int32_t x = 0; x < width; ++x) {
                if (static_cast<uint8_t>(srcRow[x] - fgLo) > fgRange) {
                    curRow[x] = 0;
                    continue;
                }
                const int32_t lUp = upRow != nullptr ? upRow[x] : 0;
                const int32_t lLeft = x > 0 ? curRow[x - 1] : 0;
                int32_t best = 0;
                if (lUp != 0 && lLeft != 0) {
                    best = (lUp == lLeft) ? lUp : ufUnion(parent.data(), lUp, lLeft);
                } else if (lUp != 0) {
                    best = lUp;
                } else if (lLeft != 0) {
                    best = lLeft;
                } else {
                    if (!parent.push(nextLabel)) return BUBBLE_STATUS_OOM;
                    best = nextLabel++;
                }
                curRow[x] = best;
            }
        }
    }

    // Flatten equivalence tree in-place to contiguous component IDs [0 .. numComponents - 1].
    int32_t numComponents = 0;
    int32_t* pData = parent.data();
    for (int32_t i = 1; i < nextLabel; ++i) {
        if (pData[i] == i) {
            pData[i] = numComponents++;
        } else {
            pData[i] = pData[pData[i]];
        }
    }

    if (numComponents == 0) {
        if (writeFinalLabels) {
            const size_t total = static_cast<size_t>(width) * static_cast<size_t>(height);
            for (size_t i = 0; i < total; ++i) labels[i] = -1;
        }
        return BUBBLE_STATUS_OK;
    }

    if (!outComponents.resize(static_cast<size_t>(numComponents))) {
        return BUBBLE_STATUS_OOM;
    }
    Component* comps = outComponents.data();
    for (int32_t i = 0; i < numComponents; ++i) {
        comps[i].id = i;
        comps[i].area = 0;
        comps[i].x = width;   // minX during accumulation
        comps[i].y = height;  // minY during accumulation
        comps[i].w = -1;      // maxX during accumulation
        comps[i].h = -1;      // maxY during accumulation
        comps[i].borderTouch = 0;
    }

    // Pass 2: finalize labels, bounding boxes, and 4-bit edge-touch mask
    // (bit0=left x==0, bit1=right x==width-1, bit2=top y==0, bit3=bottom y==height-1).
    for (int32_t y = 0; y < height; ++y) {
        if ((y & 63) == 0 && isCanceled(cancelFn, cancelCtx)) {
            return BUBBLE_STATUS_CANCELED;
        }
        int32_t* row = labels + static_cast<size_t>(y) * w;
        uint8_t yEdgeMask = 0u;
        if (y == 0) yEdgeMask |= 4u;
        if (y == height - 1) yEdgeMask |= 8u;
        for (int32_t x = 0; x < width; ++x) {
            const int32_t raw = row[x];
            if (raw == 0) {
                if (writeFinalLabels) row[x] = -1;
                continue;
            }
            const int32_t cid = pData[raw];
            if (writeFinalLabels) row[x] = cid;
            Component& c = comps[cid];
            c.area += 1;
            if (x < c.x) c.x = x;
            if (x > c.w) c.w = x;
            if (y < c.y) c.y = y;
            if (y > c.h) c.h = y;
            if (x == 0) c.borderTouch |= 1u;
            if (x == width - 1) c.borderTouch |= 2u;
            if (yEdgeMask != 0u) c.borderTouch |= yEdgeMask;
        }
    }

    for (int32_t i = 0; i < numComponents; ++i) {
        comps[i].w = comps[i].w - comps[i].x + 1;
        comps[i].h = comps[i].h - comps[i].y + 1;
    }
    return BUBBLE_STATUS_OK;
}

static BubbleStatusC classifyInkInPlace(
    const int32_t* inkLabels,
    const PodList<Component>& inkComponents,
    int32_t width,
    int32_t height,
    uint8_t* barrierOut,
    PodList<StrokeBox>& outStrokes,
    BubbleCancelFn cancelFn,
    void* cancelCtx) {
    outStrokes.clear();
    OwnedBuf<uint8_t> strokeFlags;
    if (!strokeFlags.allocateZeroed(inkComponents.size())) {
        return BUBBLE_STATUS_OOM;
    }

    const int32_t minDim = minI32(width, height);
    const int32_t minStrokeArea = (maxI32(width, height) <= 320) ? 4 : 6;
    const int32_t maxStrokeArea = maxI32(
        2600, roundToI32(0.0012 * static_cast<double>(width) * static_cast<double>(height)));
    const int32_t maxStrokeWidth = maxI32(24, roundToI32(0.08 * static_cast<double>(width)));
    const int32_t maxStrokeHeight = maxI32(20, roundToI32(0.07 * static_cast<double>(minDim)));

    for (size_t i = 0; i < inkComponents.size(); ++i) {
        if ((i & 63u) == 0u && isCanceled(cancelFn, cancelCtx)) {
            return BUBBLE_STATUS_CANCELED;
        }
        const Component& c = inkComponents[i];
        if (c.area >= minStrokeArea && c.area <= maxStrokeArea && c.w <= maxStrokeWidth && c.h <= maxStrokeHeight) {
            strokeFlags[static_cast<size_t>(c.id)] = 1u;
            StrokeBox box;
            box.x = c.x;
            box.y = c.y;
            box.w = c.w;
            box.h = c.h;
            box.area = c.area;
            if (!outStrokes.push(box)) return BUBBLE_STATUS_OOM;
        }
    }

    const size_t w = static_cast<size_t>(width);
    const uint8_t* flags = strokeFlags.data();
    for (int32_t y = 0; y < height; ++y) {
        if ((y & 63) == 0 && isCanceled(cancelFn, cancelCtx)) {
            return BUBBLE_STATUS_CANCELED;
        }
        const int32_t* lRow = inkLabels + static_cast<size_t>(y) * w;
        uint8_t* bRow = barrierOut + static_cast<size_t>(y) * w;
        for (int32_t x = 0; x < width; ++x) {
            const int32_t lbl = lRow[x];
            bRow[x] = (lbl >= 0 && flags[lbl] == 0u) ? 1u : 0u;
        }
    }
    return BUBBLE_STATUS_OK;
}

// Exact separable 3x3 morphological closing (dilate then erode), in-place on `mask`.
static BubbleStatusC closeMaskInPlace(
    uint8_t* mask,
    int32_t width,
    int32_t height,
    int32_t iterations,
    BubbleCancelFn cancelFn,
    void* cancelCtx) {
    if (iterations <= 0) return BUBBLE_STATUS_OK;
    const size_t total = static_cast<size_t>(width) * static_cast<size_t>(height);
    OwnedBuf<uint8_t> tmp;
    if (!tmp.allocate(total)) return BUBBLE_STATUS_OOM;

    uint8_t* scratch = tmp.data();
    const size_t w = static_cast<size_t>(width);

    for (int32_t iter = 0; iter < iterations; ++iter) {
        // Dilate Pass 1: horizontal 1x3 (mask -> scratch).
        for (int32_t y = 0; y < height; ++y) {
            if ((y & 63) == 0 && isCanceled(cancelFn, cancelCtx)) return BUBBLE_STATUS_CANCELED;
            const uint8_t* sRow = mask + static_cast<size_t>(y) * w;
            uint8_t* dRow = scratch + static_cast<size_t>(y) * w;
            if (width == 1) {
                dRow[0] = sRow[0];
            } else {
                dRow[0] = static_cast<uint8_t>(sRow[0] | sRow[1]);
                for (int32_t x = 1; x + 1 < width; ++x) {
                    dRow[x] = static_cast<uint8_t>(sRow[x - 1] | sRow[x] | sRow[x + 1]);
                }
                dRow[width - 1] = static_cast<uint8_t>(sRow[width - 2] | sRow[width - 1]);
            }
        }
        // Dilate Pass 2: vertical 3x1 (scratch -> mask).
        for (int32_t y = 0; y < height; ++y) {
            if ((y & 63) == 0 && isCanceled(cancelFn, cancelCtx)) return BUBBLE_STATUS_CANCELED;
            const uint8_t* r0 = scratch + static_cast<size_t>(y > 0 ? y - 1 : y) * w;
            const uint8_t* r1 = scratch + static_cast<size_t>(y) * w;
            const uint8_t* r2 = scratch + static_cast<size_t>(y + 1 < height ? y + 1 : y) * w;
            uint8_t* dRow = mask + static_cast<size_t>(y) * w;
            for (int32_t x = 0; x < width; ++x) {
                dRow[x] = static_cast<uint8_t>(r0[x] | r1[x] | r2[x]);
            }
        }

        // Erode Pass 1: horizontal 1x3 with clamp-to-edge replication (1B: preserves 1px border ink).
        for (int32_t y = 0; y < height; ++y) {
            if ((y & 63) == 0 && isCanceled(cancelFn, cancelCtx)) return BUBBLE_STATUS_CANCELED;
            const uint8_t* sRow = mask + static_cast<size_t>(y) * w;
            uint8_t* dRow = scratch + static_cast<size_t>(y) * w;
            if (width == 1) {
                dRow[0] = sRow[0];
            } else {
                dRow[0] = static_cast<uint8_t>(sRow[0] & sRow[1]);
                for (int32_t x = 1; x + 1 < width; ++x) {
                    dRow[x] = static_cast<uint8_t>(sRow[x - 1] & sRow[x] & sRow[x + 1]);
                }
                dRow[width - 1] = static_cast<uint8_t>(sRow[width - 2] & sRow[width - 1]);
            }
        }
        // Erode Pass 2: vertical 3x1 with clamp-to-edge replication (scratch -> mask).
        for (int32_t y = 0; y < height; ++y) {
            if ((y & 63) == 0 && isCanceled(cancelFn, cancelCtx)) return BUBBLE_STATUS_CANCELED;
            const uint8_t* r0 = scratch + static_cast<size_t>(y > 0 ? y - 1 : 0) * w;
            const uint8_t* r1 = scratch + static_cast<size_t>(y) * w;
            const uint8_t* r2 = scratch + static_cast<size_t>(y + 1 < height ? y + 1 : height - 1) * w;
            uint8_t* dRow = mask + static_cast<size_t>(y) * w;
            for (int32_t x = 0; x < width; ++x) {
                dRow[x] = static_cast<uint8_t>(r0[x] & r1[x] & r2[x]);
            }
        }
    }
    return BUBBLE_STATUS_OK;
}

static double componentBoundaryClosure(
    const int32_t* labels,
    const Component& c,
    const uint8_t* barrier,
    int32_t width,
    int32_t height) {
    int32_t boundary = 0;
    int32_t covered = 0;
    const int32_t x0 = c.x;
    const int32_t x1 = c.x + c.w;
    const int32_t y0 = c.y;
    const int32_t y1 = c.y + c.h;
    const size_t w = static_cast<size_t>(width);

    const int32_t id = c.id;
    for (int32_t y = y0; y < y1; ++y) {
        const size_t rowBase = static_cast<size_t>(y) * w;
        const bool yInterior = (y > 0 && y + 1 < height);
        for (int32_t x = x0; x < x1; ++x) {
            const size_t idx = rowBase + static_cast<size_t>(x);
            if (labels[idx] != id) continue;
            if (yInterior && x > 0 && x + 1 < width) {
                const size_t up = idx - w;
                const size_t dn = idx + w;
                if (labels[idx - 1] == id && labels[idx + 1] == id &&
                    labels[up] == id && labels[dn] == id &&
                    labels[up - 1] == id && labels[up + 1] == id &&
                    labels[dn - 1] == id && labels[dn + 1] == id) {
                    continue;
                }
                boundary += 1;
                if ((labels[up - 1] != id && barrier[up - 1] == 1u) ||
                    (labels[up] != id && barrier[up] == 1u) ||
                    (labels[up + 1] != id && barrier[up + 1] == 1u) ||
                    (labels[idx - 1] != id && barrier[idx - 1] == 1u) ||
                    (labels[idx + 1] != id && barrier[idx + 1] == 1u) ||
                    (labels[dn - 1] != id && barrier[dn - 1] == 1u) ||
                    (labels[dn] != id && barrier[dn] == 1u) ||
                    (labels[dn + 1] != id && barrier[dn + 1] == 1u)) {
                    covered += 1;
                }
                continue;
            }
            bool isBoundary = false;
            bool isCovered = false;
            for (int32_t dy = -1; dy <= 1; ++dy) {
                const int32_t ny = y + dy;
                if (ny < 0 || ny >= height) continue;
                const size_t nRowBase = static_cast<size_t>(ny) * w;
                for (int32_t dx = -1; dx <= 1; ++dx) {
                    if (dx == 0 && dy == 0) continue;
                    const int32_t nx = x + dx;
                    if (nx < 0 || nx >= width) continue;
                    const size_t next = nRowBase + static_cast<size_t>(nx);
                    if (labels[next] != id) {
                        isBoundary = true;
                        if (barrier[next] == 1u) isCovered = true;
                    }
                }
            }
            if (isBoundary) {
                boundary += 1;
                if (isCovered) covered += 1;
            }
        }
    }
    if (boundary == 0) return 0.0;
    return static_cast<double>(covered) / static_cast<double>(boundary);
}

static InteriorStats computeInteriorStats(
    const int32_t* labels,
    const Component& c,
    const uint8_t* gray,
    const uint8_t* rawGray,
    int32_t width,
    const PodList<StrokeBox>& insideStrokes) {
    double sum = 0.0;
    double sumSq = 0.0;
    double rawSum = 0.0;
    int32_t count = 0;
    double paperSum = 0.0;
    double rawPaperSum = 0.0;
    int32_t paperCount = 0;
    const int32_t x0 = c.x;
    const int32_t x1 = c.x + c.w;
    const int32_t y0 = c.y;
    const int32_t y1 = c.y + c.h;
    const size_t w = static_cast<size_t>(width);
    const StrokeBox* strokes = insideStrokes.data();
    const size_t strokeLen = insideStrokes.size();

    for (int32_t y = y0; y < y1; y += 2) {
        const size_t rowBase = static_cast<size_t>(y) * w;
        for (int32_t x = x0; x < x1; x += 2) {
            const size_t idx = rowBase + static_cast<size_t>(x);
            if (labels[idx] != c.id) continue;
            const double val = static_cast<double>(gray[idx]);
            const double rawVal = rawGray != nullptr ? static_cast<double>(rawGray[idx]) : val;
            sum += val;
            sumSq += val * val;
            rawSum += rawVal;
            count += 1;

            bool inStroke = false;
            for (size_t s = 0; s < strokeLen; ++s) {
                const StrokeBox& sb = strokes[s];
                if (x >= sb.x - 1 && x < sb.x + sb.w + 1 &&
                    y >= sb.y - 1 && y < sb.y + sb.h + 1) {
                    inStroke = true;
                    break;
                }
            }
            if (!inStroke) {
                paperSum += val;
                rawPaperSum += rawVal;
                paperCount += 1;
            }
        }
    }
    if (count == 0) return {0.0, 0.0, 255.0};
    const double allMean = sum / static_cast<double>(count);
    const double allRawMean = rawSum / static_cast<double>(count);
    const double var = sumSq / static_cast<double>(count) - allMean * allMean;
    const bool usePaper = (paperCount > 0 && paperCount * 2 >= count);
    const double paperMean = usePaper ? (paperSum / static_cast<double>(paperCount)) : allMean;
    const double rawNonInkMean = usePaper ? (rawPaperSum / static_cast<double>(paperCount)) : allRawMean;
    return {paperMean, rawNonInkMean, sqrt(var > 0.0 ? var : 0.0)};
}

static bool isTextSizedStroke(
    const StrokeBox& stroke,
    int32_t minDim,
    int32_t maxDim,
    double maxWidth,
    double maxHeight) {
    const int32_t minStrokeH = (maxDim <= 320) ? 2 : 3;
    if (stroke.w < 1 || stroke.h < minStrokeH) return false;
    if (static_cast<double>(stroke.h) > maxHeight || static_cast<double>(stroke.w) > maxWidth) {
        return false;
    }
    const double aspect = static_cast<double>(stroke.w) / static_cast<double>(stroke.h);
    if (aspect < 0.10 || aspect > 8.0) return false;
    const double maxArea = maxD(2600.0, 0.002 * static_cast<double>(minDim) * static_cast<double>(minDim));
    if (static_cast<double>(stroke.area) > maxArea) return false;
    return true;
}

static inline double strokeCenterY(const StrokeBox& s) {
    return static_cast<double>(s.y) + static_cast<double>(s.h) * 0.5;
}

static size_t lowerBoundStrokeCy(const StrokeBox* strokes, size_t count, double minCy) {
    size_t lo = 0;
    size_t hi = count;
    while (lo < hi) {
        size_t mid = lo + (hi - lo) / 2u;
        if (strokeCenterY(strokes[mid]) <= minCy) {
            lo = mid + 1u;
        } else {
            hi = mid;
        }
    }
    return lo;
}

static TextEvidence collectTextEvidence(
    const Component& candidate,
    const StrokeBox* sortedStrokes,
    size_t strokeCount,
    int32_t width,
    int32_t height,
    PodList<StrokeBox>& scratchInside,
    PodList<double>& scratchHeights) {
    const int32_t minDim = minI32(width, height);
    const int32_t maxDim = maxI32(width, height);
    const double maxStrokeHeight = static_cast<double>(maxI32(4, roundToI32(0.08 * static_cast<double>(minDim))));
    const double maxStrokeWidth = static_cast<double>(maxI32(8, roundToI32(0.22 * static_cast<double>(minDim))));

    scratchInside.clear();
    int64_t textArea = 0;

    const double minCx = static_cast<double>(candidate.x) + 1.0;
    const double maxCx = static_cast<double>(candidate.x + candidate.w) - 1.0;
    const double minCy = static_cast<double>(candidate.y) + 1.0;
    const double maxCy = static_cast<double>(candidate.y + candidate.h) - 1.0;

    size_t startIdx = lowerBoundStrokeCy(sortedStrokes, strokeCount, minCy);
    for (size_t i = startIdx; i < strokeCount; ++i) {
        const StrokeBox& stroke = sortedStrokes[i];
        const double cy = strokeCenterY(stroke);
        if (cy >= maxCy) break;
        const double cx = static_cast<double>(stroke.x) + static_cast<double>(stroke.w) * 0.5;
        if (cx <= minCx || cx >= maxCx) continue;
        if (!isTextSizedStroke(stroke, minDim, maxDim, maxStrokeWidth, maxStrokeHeight)) continue;
        if (static_cast<double>(stroke.w) > static_cast<double>(candidate.w) * 0.72 &&
            static_cast<double>(stroke.h) > static_cast<double>(candidate.h) * 0.72) {
            continue;
        }
        if (!scratchInside.push(stroke)) break;
        textArea += stroke.area;
    }

    if (scratchInside.empty()) {
        return {0, 0, 0.0, 0.0};
    }

    scratchHeights.clear();
    if (scratchHeights.reserve(scratchInside.size())) {
        for (size_t i = 0; i < scratchInside.size(); ++i) {
            scratchHeights.push(static_cast<double>(scratchInside[i].h));
        }
    }
    const double medH = scratchHeights.empty()
                            ? static_cast<double>(scratchInside[0].h)
                            : medianInPlace(scratchHeights.data(), scratchHeights.size());
    const double rowTolerance = maxD(2.0, 0.6 * medH);

    // `sortedStrokes` is already sorted by cy ascending, so `scratchInside` is too.
    int32_t rows = 1;
    double rowCenter = strokeCenterY(scratchInside[0]);
    for (size_t i = 1; i < scratchInside.size(); ++i) {
        const double center = strokeCenterY(scratchInside[i]);
        if (fabs(center - rowCenter) > rowTolerance) {
            rows += 1;
            rowCenter = center;
        }
    }

    const double density = static_cast<double>(textArea) / static_cast<double>(maxI32(1, candidate.area));
    const double densityScore = minD(1.0, density / 0.16);
    const double rowScore = minD(1.0, static_cast<double>(rows) / 3.0);
    const double countScore = minD(1.0, static_cast<double>(scratchInside.size()) / 6.0);
    const double candidateAspect =
        static_cast<double>(candidate.w) / static_cast<double>(maxI32(1, candidate.h));

    int32_t minX = scratchInside[0].x;
    int32_t maxX = scratchInside[0].x + scratchInside[0].w;
    int32_t minY = scratchInside[0].y;
    int32_t maxY = scratchInside[0].y + scratchInside[0].h;
    for (size_t i = 1; i < scratchInside.size(); ++i) {
        const StrokeBox& s = scratchInside[i];
        if (s.x < minX) minX = s.x;
        if (s.x + s.w > maxX) maxX = s.x + s.w;
        if (s.y < minY) minY = s.y;
        if (s.y + s.h > maxY) maxY = s.y + s.h;
    }
    const double textAspect =
        static_cast<double>(maxX - minX) / static_cast<double>(maxI32(1, maxY - minY));
    const double textAspectScore =
        clampD(1.0 - fabs(log(maxD(0.2, candidateAspect) / maxD(0.2, textAspect))), 0.0, 1.0);
    const double score =
        0.35 * densityScore + 0.25 * rowScore + 0.2 * countScore + 0.2 * textAspectScore;
    return {static_cast<int32_t>(scratchInside.size()), rows, density, score};
}

static double computeShapeScore(const Component& c, double pageArea) {
    constexpr double kLog5 = 1.6094379124341003746;
    const double aspect = static_cast<double>(c.w) / static_cast<double>(maxI32(1, c.h));
    const double aspectScore = clampD(1.0 - fabs(log(maxD(0.2, aspect))) / kLog5, 0.0, 1.0);
    const double areaFraction = static_cast<double>(c.area) / maxD(1.0, pageArea);
    double areaScore = 1.0;
    if (areaFraction < 0.002) {
        areaScore = clampD(areaFraction / 0.002, 0.0, 1.0);
    } else if (areaFraction > 0.18) {
        areaScore = clampD(1.0 - (areaFraction - 0.18) / 0.2, 0.0, 1.0);
    }
    const double solidity =
        static_cast<double>(c.area) / maxD(1.0, static_cast<double>(c.w) * static_cast<double>(c.h));
    const double solidityScore =
        solidity <= 0.9 ? clampD(solidity / 0.9, 0.0, 1.0) : clampD((1.0 - solidity) / 0.1, 0.0, 1.0);
    const double sizePrior = clampD(static_cast<double>(minI32(c.w, c.h)) / 80.0, 0.0, 1.0);
    return 0.45 * aspectScore + 0.3 * areaScore + 0.15 * solidityScore + 0.1 * sizePrior;
}

// R8-b: 4-way orthogonal pixel-ray topological containment test.
// Returns true ONLY when rays cast Left, Right, Up, and Down from child's center
// all strike `labelsBuf == parent.id` inside parent's bounding box, preventing
// independent small bubbles nestled inside L-shaped / C-shaped merged twin bays
// from being mistakenly counted as enclosed children.
static bool containsCandidateTopology(
    const Component& parent,
    const Component& child,
    const int32_t* labelsBuf,
    int32_t width,
    int32_t height) {
    if (child.id == parent.id || child.area >= parent.area) return false;
    const double cxD = static_cast<double>(child.x) + static_cast<double>(child.w) * 0.5;
    const double cyD = static_cast<double>(child.y) + static_cast<double>(child.h) * 0.5;
    if (cxD <= static_cast<double>(parent.x) ||
        cxD >= static_cast<double>(parent.x + parent.w) ||
        cyD <= static_cast<double>(parent.y) ||
        cyD >= static_cast<double>(parent.y + parent.h)) {
        return false;
    }
    if (labelsBuf == nullptr || width <= 0 || height <= 0) return false;

    const int32_t cx = clampI32(static_cast<int32_t>(floor(cxD)), 0, width - 1);
    const int32_t cy = clampI32(static_cast<int32_t>(floor(cyD)), 0, height - 1);
    const int32_t px0 = maxI32(0, parent.x);
    const int32_t px1 = minI32(width - 1, parent.x + parent.w - 1);
    const int32_t py0 = maxI32(0, parent.y);
    const int32_t py1 = minI32(height - 1, parent.y + parent.h - 1);
    const size_t w = static_cast<size_t>(width);
    const int32_t pid = parent.id;
    const size_t rowBase = static_cast<size_t>(cy) * w;

    bool hitL = false;
    for (int32_t x = cx - 1; x >= px0; --x) {
        if (labelsBuf[rowBase + static_cast<size_t>(x)] == pid) {
            hitL = true;
            break;
        }
    }
    if (!hitL) return false;

    bool hitR = false;
    for (int32_t x = cx + 1; x <= px1; ++x) {
        if (labelsBuf[rowBase + static_cast<size_t>(x)] == pid) {
            hitR = true;
            break;
        }
    }
    if (!hitR) return false;

    bool hitU = false;
    for (int32_t y = cy - 1; y >= py0; --y) {
        if (labelsBuf[static_cast<size_t>(y) * w + static_cast<size_t>(cx)] == pid) {
            hitU = true;
            break;
        }
    }
    if (!hitU) return false;

    bool hitD = false;
    for (int32_t y = cy + 1; y <= py1; ++y) {
        if (labelsBuf[static_cast<size_t>(y) * w + static_cast<size_t>(cx)] == pid) {
            hitD = true;
            break;
        }
    }
    return hitD;
}

// Counts independent text-sized strokes truly inside component `c` that do NOT
// touch or adjoin the outer `barrier` (eliminates collar stripes, eyelashes & screen-tone edges),
// and tracks how many sit cleanly inside the central safe box (for single-symbol bubbles like ♡ / ー / 一).
static DetachedStrokeStats countDetachedTextStrokes(
    const Component& c,
    const PodList<StrokeBox>& insideStrokes,
    const int32_t* labelsBuf,
    const uint8_t* barrier,
    const uint8_t* gray,
    int32_t width,
    int32_t height) {
    DetachedStrokeStats out = {0, 0};
    const size_t w = static_cast<size_t>(width);
    const double insetX = maxD(2.0, 0.10 * static_cast<double>(c.w));
    const double insetY = maxD(2.0, 0.10 * static_cast<double>(c.h));
    const double safeMinX = static_cast<double>(c.x) + insetX;
    const double safeMaxX = static_cast<double>(c.x + c.w) - insetX;
    const double safeMinY = static_cast<double>(c.y) + insetY;
    const double safeMaxY = static_cast<double>(c.y + c.h) - insetY;
    const double centerMinX = static_cast<double>(c.x) + 0.18 * static_cast<double>(c.w);
    const double centerMaxX = static_cast<double>(c.x + c.w) - 0.18 * static_cast<double>(c.w);
    const double centerMinY = static_cast<double>(c.y) + 0.18 * static_cast<double>(c.h);
    const double centerMaxY = static_cast<double>(c.y + c.h) - 0.18 * static_cast<double>(c.h);

    for (size_t i = 0; i < insideStrokes.size(); ++i) {
        const StrokeBox& s = insideStrokes[i];
        const int32_t sx0 = maxI32(0, s.x);
        const int32_t sy0 = maxI32(0, s.y);
        const int32_t sx1 = minI32(width, s.x + s.w);
        const int32_t sy1 = minI32(height, s.y + s.h);
        if (sx1 <= sx0 || sy1 <= sy0) continue;

        int32_t insideCompPx = 0;
        int32_t totalBoxPx = 0;
        int32_t darkInkPx = 0;
        bool attached = false;

        for (int32_t py = sy0; py < sy1 && !attached; ++py) {
            const size_t rowBase = static_cast<size_t>(py) * w;
            for (int32_t px = sx0; px < sx1; ++px) {
                const size_t idx = rowBase + static_cast<size_t>(px);
                ++totalBoxPx;
                if (labelsBuf[idx] == c.id) ++insideCompPx;
                if (gray[idx] < 180u) {
                    ++darkInkPx;
                    if (barrier[idx] != 0u) {
                        attached = true;
                        break;
                    }
                    const int32_t ny0 = py > 0 ? py - 1 : py;
                    const int32_t ny1 = py + 1 < height ? py + 1 : py;
                    const int32_t nx0 = px > 0 ? px - 1 : px;
                    const int32_t nx1 = px + 1 < width ? px + 1 : px;
                    for (int32_t ny = ny0; ny <= ny1 && !attached; ++ny) {
                        const size_t nRow = static_cast<size_t>(ny) * w;
                        for (int32_t nx = nx0; nx <= nx1; ++nx) {
                            if (barrier[nRow + static_cast<size_t>(nx)] != 0u) {
                                attached = true;
                                break;
                            }
                        }
                    }
                    if (attached) break;
                }
            }
        }

        if (!attached && darkInkPx == 0) {
            // Faint thin stroke after 3x3 blur: check entire stroke box 8-neighborhood against barrier.
            for (int32_t py = sy0; py < sy1 && !attached; ++py) {
                const int32_t ny0 = py > 0 ? py - 1 : py;
                const int32_t ny1 = py + 1 < height ? py + 1 : py;
                for (int32_t px = sx0; px < sx1 && !attached; ++px) {
                    const int32_t nx0 = px > 0 ? px - 1 : px;
                    const int32_t nx1 = px + 1 < width ? px + 1 : px;
                    for (int32_t ny = ny0; ny <= ny1 && !attached; ++ny) {
                        const size_t nRow = static_cast<size_t>(ny) * w;
                        for (int32_t nx = nx0; nx <= nx1; ++nx) {
                            if (barrier[nRow + static_cast<size_t>(nx)] != 0u) {
                                attached = true;
                                break;
                            }
                        }
                    }
                }
            }
        }

        if (!attached && insideCompPx > 0 && insideCompPx * 2 >= totalBoxPx) {
            ++out.total;
            const double scx = static_cast<double>(s.x) + static_cast<double>(s.w) * 0.5;
            const double scy = static_cast<double>(s.y) + static_cast<double>(s.h) * 0.5;
            if (static_cast<double>(s.x) >= safeMinX &&
                static_cast<double>(s.x + s.w) <= safeMaxX &&
                static_cast<double>(s.y) >= safeMinY &&
                static_cast<double>(s.y + s.h) <= safeMaxY &&
                scx >= centerMinX && scx <= centerMaxX &&
                scy >= centerMinY && scy <= centerMaxY) {
                ++out.centered;
            }
        }
    }
    return out;
}

// Stage-1 white-bubble text & single-centered-symbol admission gate (1:1 with Web TS):
// bright white bubbles with 1 strictly detached centered glyph (e.g. ♡ / ー / 一) require
// borderClosure >= 0.65 when non-border-touching (>= 0.72 when border-touching) and bypass
// both `detachedTotal < 2` and `textScore < 0.12`.
static inline bool passesWhiteBubbleTextGate(
    uint8_t borderTouch,
    bool silent,
    int32_t detachedTotal,
    int32_t detachedCentered,
    double textScore,
    double meanLuma,
    double rawNonInkMean,
    double borderClosure) {
    if (silent) return true;
    const bool allowSingleCenteredSymbol =
        detachedTotal == 1 &&
        detachedCentered >= 1 &&
        meanLuma >= 210.0 &&
        rawNonInkMean >= 195.0 &&
        borderClosure >= (borderTouch != 0u ? 0.72 : 0.65);
    if (!allowSingleCenteredSymbol && (detachedTotal < 2 || !(textScore >= 0.12))) {
        return false;
    }
    return true;
}

static BubbleStatusC detectWhiteBubbles(
    const uint8_t* gray,
    const uint8_t* rawGray,
    int32_t width,
    int32_t height,
    const uint8_t* barrier,
    const StrokeBox* sortedStrokes,
    size_t strokeCount,
    double scoreThreshold,
    bool allowSilent,
    double refPageAreaIn,
    uint8_t physEdgeMask,
    int32_t* labelsBuf,
    PodList<BubbleCandidateC>& outCandidates,
    BubbleCancelFn cancelFn,
    void* cancelCtx) {
    PodList<Component> nonInkComponents;
    BubbleStatusC st = labelComponentsRange(
        barrier, width, height, 0u, 0u, false, labelsBuf, true, nonInkComponents, cancelFn, cancelCtx);
    if (st != BUBBLE_STATUS_OK) return st;

    const double roiArea = static_cast<double>(width) * static_cast<double>(height);
    const double pageArea = maxD(roiArea, refPageAreaIn);
    PodList<WhiteCandidate> provisional;
    PodList<StrokeBox> scratchInside;
    PodList<double> scratchHeights;

    for (size_t i = 0; i < nonInkComponents.size(); ++i) {
        if ((i & 63u) == 0u && isCanceled(cancelFn, cancelCtx)) {
            return BUBBLE_STATUS_CANCELED;
        }
        const Component& c = nonInkComponents[i];
        const uint8_t bt = c.borderTouch;
        const uint8_t physBt = static_cast<uint8_t>(bt & physEdgeMask);
        const uint8_t innerRoiBt = static_cast<uint8_t>(bt & ~physEdgeMask);
        const double areaFraction = static_cast<double>(c.area) / pageArea;
        if (areaFraction < 0.0002 || areaFraction > 0.35) continue;
        if (c.w < 12 || c.h < 12) continue;
        const double aspect = static_cast<double>(c.w) / static_cast<double>(c.h);
        if (aspect < 0.2 || aspect > 5.0) continue;

        if (physBt != 0u) {
            // 5-rule safety gate for real physical page-edge bleed bubbles (v4.4.1 unchanged)
            // 1) Forbid spanning opposite left+right or top+bottom physical borders.
            if ((physBt & 3u) == 3u || (physBt & 12u) == 12u) continue;
            // 2) Single-edge span caps and tighter area cap (<= 16% reference page area).
            if ((physBt & 3u) != 0u && static_cast<double>(c.h) > 0.62 * static_cast<double>(height)) continue;
            if ((physBt & 12u) != 0u && static_cast<double>(c.w) > 0.62 * static_cast<double>(width)) continue;
            if (areaFraction > 0.16) continue;
            // 3) Solidity gate eliminating L-shaped page-corner margins.
            const double solidity =
                static_cast<double>(c.area) / maxD(1.0, static_cast<double>(c.w) * static_cast<double>(c.h));
            const bool cornerTouch = ((physBt & 3u) != 0u) && ((physBt & 12u) != 0u);
            if (solidity < (cornerTouch ? 0.52 : 0.42)) continue;
        } else if (innerRoiBt != 0u) {
            // R1 relaxed gate for components touching ONLY inner local FastROI cut borders
            // 1) Forbid spanning BOTH left+right AND top+bottom simultaneously.
            const bool spansLR = ((innerRoiBt & 3u) == 3u);
            const bool spansTB = ((innerRoiBt & 12u) == 12u);
            if (spansLR && spansTB) continue;
            // 2) Relaxed single-axis span cap (<= 0.86) and area cap (0.22 axis-spanning / 0.26 single-side).
            if ((innerRoiBt & 3u) != 0u && static_cast<double>(c.h) > 0.86 * static_cast<double>(height)) continue;
            if ((innerRoiBt & 12u) != 0u && static_cast<double>(c.w) > 0.86 * static_cast<double>(width)) continue;
            const double maxInnerAreaFrac = (spansLR || spansTB) ? 0.22 : 0.26;
            if (areaFraction > maxInnerAreaFrac) continue;
            // 3) Solidity floor (>= 0.30).
            const double solidity =
                static_cast<double>(c.area) / maxD(1.0, static_cast<double>(c.w) * static_cast<double>(c.h));
            if (solidity < 0.30) continue;
        }

        // 4) Interior black-outline closure gate: physical bleed >= 0.72, inner ROI cut >= 0.48, interior >= 0.42.
        const double borderClosure = componentBoundaryClosure(labelsBuf, c, barrier, width, height);
        const double minBorderClosure = (physBt != 0u) ? 0.72 : ((innerRoiBt != 0u) ? 0.48 : 0.42);
        if (borderClosure < minBorderClosure) continue;

        const TextEvidence text = collectTextEvidence(
            c, sortedStrokes, strokeCount, width, height, scratchInside, scratchHeights);
        const InteriorStats stats = computeInteriorStats(labelsBuf, c, gray, rawGray, width, scratchInside);
        // Stage-1 white-paper luminance gate (1:1 with Web TS & §6.11): reject gray collars/faces/tones.
        if (stats.mean < 196.0 || stats.rawNonInkMean < 170.0) continue;
        const double shape = computeShapeScore(c, pageArea);
        const double uniformity = clampD(1.0 - stats.stdDev / 48.0, 0.0, 1.0);
        // 5) Border-touching candidates must carry detached dialogue strokes (never silent).
        const bool silent = (bt == 0u) &&
                            allowSilent &&
                            text.score < 0.25 &&
                            areaFraction >= 0.002 &&
                            areaFraction <= 0.08 &&
                            aspect >= 0.5 &&
                            aspect <= 2.5 &&
                            stats.stdDev < 14.0 &&
                            borderClosure > 0.8;
        if (!silent) {
            const DetachedStrokeStats detached = countDetachedTextStrokes(
                c, scratchInside, labelsBuf, barrier, gray, width, height);
            if (physBt == 0u && innerRoiBt != 0u) {
                // R1 strict anti-background / anti-single-symbol gate on inner-only ROI cut edges:
                // bypasses passesWhiteBubbleTextGate's single-centered-symbol shortcut intentionally,
                // while mixed borders (physBt != 0 && innerRoiBt != 0) preserve v4.4.1 physical 5-gate.
                if (detached.total < 2 || !(text.score >= 0.18)) {
                    continue;
                }
            } else if (!passesWhiteBubbleTextGate(
                           bt,
                           false,
                           detached.total,
                           detached.centered,
                           text.score,
                           stats.mean,
                           stats.rawNonInkMean,
                           borderClosure)) {
                continue;
            }
        }
        if (stats.stdDev > 34.0 && text.score < 0.5) continue;

        const double score = 0.35 * text.score +
                             0.25 * shape +
                             0.2 * uniformity +
                             0.1 * clampD(static_cast<double>(minI32(c.w, c.h)) / 80.0, 0.0, 1.0) +
                             0.1 * borderClosure;
        if (!silent && score < scoreThreshold) continue;

        WhiteCandidate wc;
        wc.comp = c;
        wc.cand.x = static_cast<float>(c.x);
        wc.cand.y = static_cast<float>(c.y);
        wc.cand.w = static_cast<float>(c.w);
        wc.cand.h = static_cast<float>(c.h);
        wc.cand.score = static_cast<float>(score);
        wc.cand.kind = BUBBLE_KIND_WHITE;
        if (!provisional.push(wc)) return BUBBLE_STATUS_OOM;
    }

    // Panel/container rejection: drop outer containers wrapping child bubble candidates.
    for (size_t i = 0; i < provisional.size(); ++i) {
        if ((i & 63u) == 0u && isCanceled(cancelFn, cancelCtx)) {
            return BUBBLE_STATUS_CANCELED;
        }
        const Component& c = provisional[i].comp;
        int32_t childCount = 0;
        for (size_t j = 0; j < provisional.size(); ++j) {
            if (i == j) continue;
            if (containsCandidateTopology(c, provisional[j].comp, labelsBuf, width, height)) {
                childCount += 1;
            }
        }
        const double areaFraction = static_cast<double>(c.area) / pageArea;
        if (childCount >= 2) continue;
        if (childCount >= 1 && areaFraction > 0.15) continue;
        if (areaFraction > 0.3) continue;
        const bool nearEdge =
            (((physEdgeMask & 1u) != 0u) && static_cast<double>(c.x) < static_cast<double>(width) * 0.08) ||
            (((physEdgeMask & 4u) != 0u) && static_cast<double>(c.y) < static_cast<double>(height) * 0.08) ||
            (((physEdgeMask & 2u) != 0u) && static_cast<double>(c.x + c.w) > static_cast<double>(width) * 0.92) ||
            (((physEdgeMask & 8u) != 0u) && static_cast<double>(c.y + c.h) > static_cast<double>(height) * 0.92);
        if (nearEdge && areaFraction > 0.18) continue;

        if (!outCandidates.push(provisional[i].cand)) return BUBBLE_STATUS_OOM;
    }
    return BUBBLE_STATUS_OK;
}

static double brightHoleTextScore(const Component& hole, const Component& dark, int32_t minDim) {
    if (hole.area < 3) return 0.0;
    const double minH = maxD(2.0, 0.006 * static_cast<double>(minDim));
    const double maxH = 0.1 * static_cast<double>(minDim);
    if (static_cast<double>(hole.h) < minH || static_cast<double>(hole.h) > maxH) return 0.0;
    if (hole.w < 1 || static_cast<double>(hole.w) > 0.35 * static_cast<double>(dark.w)) return 0.0;
    const double aspect = static_cast<double>(hole.w) / static_cast<double>(maxI32(1, hole.h));
    // Reject razor-thin horizontal specular hair-shine ribbons (aspect > 5.5) and tall needle slits.
    if (aspect < 0.15 || aspect > 5.5) return 0.0;
    return clampD(
        minD(static_cast<double>(hole.area) / 90.0, 1.0) * 0.6 +
            minD(static_cast<double>(hole.w) / 16.0, 1.0) * 0.4,
        0.0,
        1.0);
}

static inline double componentCenterY(const Component& c) {
    return static_cast<double>(c.y) + static_cast<double>(c.h) * 0.5;
}

static size_t lowerBoundCompCy(const Component* comps, size_t count, double minCy) {
    size_t lo = 0;
    size_t hi = count;
    while (lo < hi) {
        size_t mid = lo + (hi - lo) / 2u;
        if (componentCenterY(comps[mid]) <= minCy) {
            lo = mid + 1u;
        } else {
            hi = mid;
        }
    }
    return lo;
}

static BubbleStatusC detectDarkBubbles(
    const uint8_t* gray,
    int32_t width,
    int32_t height,
    double scoreThreshold,
    int32_t* labelsBuf,
    PodList<BubbleCandidateC>& outCandidates,
    BubbleCancelFn cancelFn,
    void* cancelCtx) {
    PodList<Component> darkComponents;
    BubbleStatusC st = labelComponentsRange(
        gray, width, height, 0u, static_cast<uint8_t>(DARK_FILL_FLOOR - 1u),
        true, labelsBuf, false, darkComponents, cancelFn, cancelCtx);
    if (st != BUBBLE_STATUS_OK) return st;

    const double pageArea = static_cast<double>(width) * static_cast<double>(height);
    PodList<Component> eligibleDark;
    for (size_t i = 0; i < darkComponents.size(); ++i) {
        const Component& c = darkComponents[i];
        if (c.borderTouch != 0u) continue;
        const double areaFraction = static_cast<double>(c.area) / pageArea;
        if (areaFraction < 0.0045 || areaFraction > 0.22) continue;
        if (minI32(c.w, c.h) < 26) continue;
        const double aspect = static_cast<double>(c.w) / static_cast<double>(c.h);
        if (aspect < 0.25 || aspect > 4.0) continue;
        const double solidity =
            static_cast<double>(c.area) / maxD(1.0, static_cast<double>(c.w) * static_cast<double>(c.h));
        if (solidity < 0.52) continue;
        if (!eligibleDark.push(c)) return BUBBLE_STATUS_OOM;
    }
    darkComponents.reset();
    if (eligibleDark.empty()) {
        return BUBBLE_STATUS_OK;
    }

    PodList<Component> rawBright;
    st = labelComponentsRange(
        gray, width, height, static_cast<uint8_t>(BRIGHT_HOLE_FLOOR + 1u),
        static_cast<uint8_t>(255u - (BRIGHT_HOLE_FLOOR + 1u)),
        false, labelsBuf, false, rawBright, cancelFn, cancelCtx);
    if (st != BUBBLE_STATUS_OK) return st;

    // Keep only non-border bright holes with area >= 3 and sort by cy for O(log H) lookup.
    PodList<Component> brightHoles;
    for (size_t i = 0; i < rawBright.size(); ++i) {
        if (rawBright[i].borderTouch == 0u && rawBright[i].area >= 3) {
            if (!brightHoles.push(rawBright[i])) return BUBBLE_STATUS_OOM;
        }
    }
    rawBright.reset();
    stableSort(brightHoles.data(), brightHoles.size(), [](const Component& a, const Component& b) {
        return componentCenterY(a) < componentCenterY(b);
    });

    const int32_t minDim = minI32(width, height);
    const size_t w = static_cast<size_t>(width);

    for (size_t i = 0; i < eligibleDark.size(); ++i) {
        if ((i & 63u) == 0u && isCanceled(cancelFn, cancelCtx)) {
            return BUBBLE_STATUS_CANCELED;
        }
        const Component& c = eligibleDark[i];

        int32_t holeCount = 0;
        int64_t holeAreaSum = 0;
        double holeScoreSum = 0.0;
        const double minX = static_cast<double>(c.x);
        const double maxX = static_cast<double>(c.x + c.w);
        const double minY = static_cast<double>(c.y);
        const double maxY = static_cast<double>(c.y + c.h);
        const double insetX = 0.10 * static_cast<double>(c.w);
        const double insetY = 0.10 * static_cast<double>(c.h);
        const double innerMinX = minX + insetX;
        const double innerMaxX = maxX - insetX;
        const double innerMinY = minY + insetY;
        const double innerMaxY = maxY - insetY;
        size_t hIdx = lowerBoundCompCy(brightHoles.data(), brightHoles.size(), minY);
        for (; hIdx < brightHoles.size(); ++hIdx) {
            const Component& hole = brightHoles[hIdx];
            const double cy = componentCenterY(hole);
            if (cy >= maxY) break;
            if (static_cast<double>(hole.x) < innerMinX ||
                static_cast<double>(hole.x + hole.w) > innerMaxX ||
                static_cast<double>(hole.y) < innerMinY ||
                static_cast<double>(hole.y + hole.h) > innerMaxY) {
                continue;
            }
            const int32_t hcx = hole.x + hole.w / 2;
            const int32_t hcy = hole.y + hole.h / 2;
            const int32_t probeX[4] = {hole.x - 2, hole.x + hole.w + 1, hcx, hcx};
            const int32_t probeY[4] = {hcy, hcy, hole.y - 2, hole.y + hole.h + 1};
            int32_t darkCrossHits = 0;
            for (int32_t p = 0; p < 4; ++p) {
                if (probeX[p] >= 0 && probeX[p] < width &&
                    probeY[p] >= 0 && probeY[p] < height &&
                    gray[static_cast<size_t>(probeY[p]) * w + static_cast<size_t>(probeX[p])] < 112u) {
                    ++darkCrossHits;
                }
            }
            if (darkCrossHits < 3) continue;
            const double hs = brightHoleTextScore(hole, c, minDim);
            if (hs > 0.0) {
                holeScoreSum += hs;
                holeAreaSum += static_cast<int64_t>(hole.area);
                holeCount += 1;
            }
        }
        if (holeCount < 3 || holeAreaSum < 18) continue;
        // Reject black hair masses with tiny specular pinpricks (< 0.8% bright text area) and
        // Swiss-cheese foliage canopies (> 45% bright sky holes).
        const double brightAreaRatio =
            static_cast<double>(holeAreaSum) / maxD(1.0, static_cast<double>(c.area));
        if (brightAreaRatio < 0.008 || brightAreaRatio > 0.45) continue;
        const double holeScore = clampD(holeScoreSum / static_cast<double>(maxI32(2, holeCount)), 0.0, 1.0);

        int32_t surroundBright = 0;
        int32_t surroundCount = 0;
        const double centerX = static_cast<double>(c.x) + static_cast<double>(c.w) * 0.5;
        const double centerY = static_cast<double>(c.y) + static_cast<double>(c.h) * 0.5;
        const double rx = static_cast<double>(c.w) * 0.5 + 5.0;
        const double ry = static_cast<double>(c.h) * 0.5 + 5.0;
        for (int32_t k = 0; k < 16; ++k) {
            const int32_t sx = roundToI32(centerX + COS_16[k] * rx);
            const int32_t sy = roundToI32(centerY + SIN_16[k] * ry);
            if (sx < 0 || sy < 0 || sx >= width || sy >= height) continue;
            surroundCount += 1;
            if (gray[static_cast<size_t>(sy) * w + static_cast<size_t>(sx)] > 150u) {
                surroundBright += 1;
            }
        }
        const double surround =
            surroundCount > 0 ? static_cast<double>(surroundBright) / static_cast<double>(surroundCount) : 0.0;
        if (surround < 0.45) continue;

        const double score = 0.45 * holeScore +
                             0.25 * computeShapeScore(c, pageArea) +
                             0.15 * surround +
                             0.15 * clampD(static_cast<double>(holeCount) / 4.0, 0.0, 1.0);
        if (score < scoreThreshold) continue;

        BubbleCandidateC cand;
        cand.x = static_cast<float>(c.x);
        cand.y = static_cast<float>(c.y);
        cand.w = static_cast<float>(c.w);
        cand.h = static_cast<float>(c.h);
        cand.score = static_cast<float>(score);
        cand.kind = BUBBLE_KIND_DARK;
        if (!outCandidates.push(cand)) return BUBBLE_STATUS_OOM;
    }
    return BUBBLE_STATUS_OK;
}

static float rectIou(const BubbleCandidateC& a, const BubbleCandidateC& b) {
    const float left = maxF(a.x, b.x);
    const float top = maxF(a.y, b.y);
    const float right = minF(a.x + a.w, b.x + b.w);
    const float bottom = minF(a.y + a.h, b.y + b.h);
    if (right <= left || bottom <= top) return 0.0f;
    const float inter = (right - left) * (bottom - top);
    const float uni = a.w * a.h + b.w * b.h - inter;
    return uni > 0.0f ? inter / uni : 0.0f;
}

static bool clampCandidateToLogical(BubbleCandidateC& cand, float logicalW, float logicalH) {
    const float x0 = clampF(cand.x, 0.0f, logicalW);
    const float y0 = clampF(cand.y, 0.0f, logicalH);
    const float x1 = clampF(cand.x + cand.w, 0.0f, logicalW);
    const float y1 = clampF(cand.y + cand.h, 0.0f, logicalH);
    const float w = x1 - x0;
    const float h = y1 - y0;
    if (!(w > 0.0f) || !(h > 0.0f)) return false;
    cand.x = x0;
    cand.y = y0;
    cand.w = w;
    cand.h = h;
    return true;
}

static void computeWorkingDimensions(
    int32_t roiW,
    int32_t roiH,
    int32_t maxWorkingSide,
    int32_t& outWorkW,
    int32_t& outWorkH) {
    const int32_t longSide = maxI32(roiW, roiH);
    if (maxWorkingSide <= 0 || longSide <= maxWorkingSide) {
        outWorkW = roiW;
        outWorkH = roiH;
        return;
    }
    const double scale = static_cast<double>(maxWorkingSide) / static_cast<double>(longSide);
    outWorkW = clampI32(roundToI32(static_cast<double>(roiW) * scale), 1, minI32(roiW, maxWorkingSide));
    outWorkH = clampI32(roundToI32(static_cast<double>(roiH) * scale), 1, minI32(roiH, maxWorkingSide));
}

/**
 * Core single-region detection pipeline. Produces candidates in working space
 * [0, outWorkW] x [0, outWorkH] and optionally preserves classified ink strokes
 * for single-pass local floating-text seed fallback.
 */
static BubbleStatusC detectRegionCore(
    const uint8_t* rgba,
    size_t srcStrideBytes,
    int32_t roiX,
    int32_t roiY,
    int32_t roiW,
    int32_t roiH,
    int32_t fullSrcW,
    int32_t fullSrcH,
    float externalRefPageArea,
    bool hasExternalPhysEdgeMask,
    uint8_t externalPhysEdgeMask,
    int32_t maxWorkingSide,
    float scoreThresholdOverride,
    bool allowSilent,
    bool invertLuma,
    uint8_t readingDirection,
    int32_t maxCandidates,
    PodList<BubbleCandidateC>& outWorkBubbles,
    PodList<StrokeBox>* outWorkStrokes,
    OwnedBuf<uint8_t>* outWorkRawGray,
    int32_t& outWorkW,
    int32_t& outWorkH,
    BubbleCancelFn cancelFn,
    void* cancelCtx) {
    outWorkBubbles.clear();
    if (outWorkStrokes != nullptr) outWorkStrokes->clear();
    if (outWorkRawGray != nullptr) outWorkRawGray->reset();

    computeWorkingDimensions(roiW, roiH, maxWorkingSide, outWorkW, outWorkH);
    if (outWorkW <= 0 || outWorkH <= 0) return BUBBLE_STATUS_OK;
    const uint64_t workW64 = static_cast<uint64_t>(outWorkW);
    const uint64_t workH64 = static_cast<uint64_t>(outWorkH);
    const uint64_t maxPixels64 = static_cast<uint64_t>(SIZE_MAX) / sizeof(uint64_t);
    if (workW64 > maxPixels64 / workH64) {
        return BUBBLE_STATUS_OOM;
    }
    const uint64_t pixels64 = workW64 * workH64;
    if (pixels64 == 0ull) return BUBBLE_STATUS_OK;
    if (pixels64 > static_cast<uint64_t>(SIZE_MAX)) {
        return BUBBLE_STATUS_OOM;
    }
    const size_t pixels = static_cast<size_t>(pixels64);

    // Stage 1-3: Fused RGBA -> Gray8, preserve raw unstretched gray for Stage-1 white-paper gate,
    // contrast stretch, 3x3 box blur.
    OwnedBuf<uint8_t> blurred;
    OwnedBuf<uint8_t> rawGrayBuf;
    {
        OwnedBuf<uint8_t> gray;
        if (!gray.allocate(pixels)) return BUBBLE_STATUS_OOM;
        BubbleStatusC st = fusedSampleRgbaToGray(
            rgba, srcStrideBytes, roiX, roiY, roiW, roiH, outWorkW, outWorkH,
            invertLuma, gray.data(), cancelFn, cancelCtx);
        if (st != BUBBLE_STATUS_OK) return st;

        if (!rawGrayBuf.allocate(pixels)) return BUBBLE_STATUS_OOM;
        memcpy(rawGrayBuf.data(), gray.data(), pixels);

        st = contrastStretchInPlace(gray.data(), outWorkW, outWorkH, cancelFn, cancelCtx);
        if (st != BUBBLE_STATUS_OK) return st;

        if (!blurred.allocate(pixels)) return BUBBLE_STATUS_OOM;
        st = boxBlur3(gray.data(), outWorkW, outWorkH, blurred.data(), cancelFn, cancelCtx);
        if (st != BUBBLE_STATUS_OK) return st;
        // `gray` freed here before Sauvola ring allocation.
    }

    // Stage 4: Adaptive Sauvola ink mask via 104-row circular integral buffer.
    OwnedBuf<uint8_t> barrier;
    if (!barrier.allocate(pixels)) return BUBBLE_STATUS_OOM;
    {
        BubbleStatusC st = buildInkMaskSauvolaRing(
            blurred.data(), outWorkW, outWorkH, barrier.data(), cancelFn, cancelCtx);
        if (st != BUBBLE_STATUS_OK) return st;
    }

    // Stage 5: 8-connected ink CCL -> classify into barrier + text strokes.
    PodList<StrokeBox> strokes;
    {
        OwnedBuf<int32_t> inkLabels;
        if (!inkLabels.allocate(pixels)) return BUBBLE_STATUS_OOM;
        PodList<Component> inkComponents;
        BubbleStatusC st = labelComponentsRange(
            barrier.data(), outWorkW, outWorkH, 1u, 254u, true,
            inkLabels.data(), true, inkComponents, cancelFn, cancelCtx);
        if (st != BUBBLE_STATUS_OK) return st;

        st = classifyInkInPlace(
            inkLabels.data(), inkComponents, outWorkW, outWorkH,
            barrier.data(), strokes, cancelFn, cancelCtx);
        if (st != BUBBLE_STATUS_OK) return st;
        // `inkLabels` and `inkComponents` freed before morphological closing.
    }

    // Sort strokes once by cy ascending so collectTextEvidence uses O(log S) lookup
    // and never re-sorts per candidate.
    stableSort(strokes.data(), strokes.size(), [](const StrokeBox& a, const StrokeBox& b) {
        return strokeCenterY(a) < strokeCenterY(b);
    });

    // Stage 6: Morphological closing seals 1-3px outline gaps.
    {
        const int32_t closeIters = minI32(outWorkW, outWorkH) >= 1400 ? 2 : 1;
        BubbleStatusC st = closeMaskInPlace(
            barrier.data(), outWorkW, outWorkH, closeIters, cancelFn, cancelCtx);
        if (st != BUBBLE_STATUS_OK) return st;
    }

    // Stage 7-8: Reuse a single W*H label buffer for white and dark channels.
    OwnedBuf<int32_t> labelsBuf;
    if (!labelsBuf.allocate(pixels)) return BUBBLE_STATUS_OOM;

    const double whiteThreshold = scoreThresholdOverride > 0.0f
                                      ? static_cast<double>(scoreThresholdOverride)
                                      : 0.45;
    const double darkThreshold = scoreThresholdOverride > 0.0f
                                     ? static_cast<double>(scoreThresholdOverride)
                                     : 0.50;

    // Long-strip-safe full-page reference working area (caps effective height to 2 * effFullW so
    // ultra-tall webtoons never inflate areaFraction denominator and kill small bubbles).
    const int64_t effFullW64 = static_cast<int64_t>(maxI32(roiW, fullSrcW));
    const int64_t rawFullH64 = static_cast<int64_t>(maxI32(roiH, fullSrcH));
    const int64_t capFullH64 = maxI64(static_cast<int64_t>(roiH), effFullW64 * 2ll);
    const int64_t effFullH64 = minI64(rawFullH64, capFullH64);
    const double scaleWorkX = static_cast<double>(outWorkW) / static_cast<double>(maxI32(1, roiW));
    const double scaleWorkY = static_cast<double>(outWorkH) / static_cast<double>(maxI32(1, roiH));
    double fullRefWorkArea =
        (static_cast<double>(effFullW64) * scaleWorkX) * (static_cast<double>(effFullH64) * scaleWorkY);
    if (isfinite(externalRefPageArea) && externalRefPageArea > 0.0f) {
        const double scaledExtRefArea =
            static_cast<double>(externalRefPageArea) * scaleWorkX * scaleWorkY;
        if (isfinite(scaledExtRefArea) && scaledExtRefArea > 0.0) {
            fullRefWorkArea = scaledExtRefArea;
        }
    }
    uint8_t physEdgeMask = 0u;
    if (roiX <= 2) physEdgeMask |= 1u;
    if (static_cast<int64_t>(roiX) + static_cast<int64_t>(roiW) >= static_cast<int64_t>(fullSrcW) - 2ll) {
        physEdgeMask |= 2u;
    }
    if (roiY <= 2) physEdgeMask |= 4u;
    if (static_cast<int64_t>(roiY) + static_cast<int64_t>(roiH) >= static_cast<int64_t>(fullSrcH) - 2ll) {
        physEdgeMask |= 8u;
    }
    if (hasExternalPhysEdgeMask) {
        physEdgeMask = static_cast<uint8_t>(physEdgeMask & (externalPhysEdgeMask & 0x0Fu));
    }

    BubbleStatusC st = detectWhiteBubbles(
        blurred.data(), rawGrayBuf.data(), outWorkW, outWorkH, barrier.data(),
        strokes.data(), strokes.size(), whiteThreshold, allowSilent,
        fullRefWorkArea, physEdgeMask,
        labelsBuf.data(), outWorkBubbles, cancelFn, cancelCtx);
    if (st != BUBBLE_STATUS_OK) return st;

    // Free barrier (and rawGray when caller does not need it) before dark channel to keep peak memory bounded.
    barrier.reset();
    if (outWorkRawGray != nullptr) {
        *outWorkRawGray = static_cast<OwnedBuf<uint8_t>&&>(rawGrayBuf);
    } else {
        rawGrayBuf.reset();
    }
    if (outWorkStrokes == nullptr) {
        strokes.reset();
    }

    st = detectDarkBubbles(
        blurred.data(), outWorkW, outWorkH, darkThreshold,
        labelsBuf.data(), outWorkBubbles, cancelFn, cancelCtx);
    if (st != BUBBLE_STATUS_OK) return st;

    if (outWorkStrokes != nullptr) {
        *outWorkStrokes = static_cast<PodList<StrokeBox>&&>(strokes);
    }

    int32_t count = dedupeBubblesC(outWorkBubbles.data(), static_cast<int32_t>(outWorkBubbles.size()));
    sortBubblesC(outWorkBubbles.data(), count, readingDirection);
    if (maxCandidates > 0 && count > maxCandidates) {
        count = maxCandidates;
    }
    outWorkBubbles.resize(static_cast<size_t>(count));
    return BUBBLE_STATUS_OK;
}

static bool validateRgbaInput(
    const uint8_t* rgba,
    int32_t srcWidth,
    int32_t srcHeight,
    int32_t srcStrideBytes) {
    if (rgba == nullptr) return false;
    if (srcWidth <= 0 || srcHeight <= 0) return false;
    if (srcWidth > INT32_MAX / 4) return false;
    if (srcStrideBytes < srcWidth * 4) return false;
    return true;
}

}  // namespace

extern "C" {

int32_t planBubbleBands(
    int32_t width,
    int32_t height,
    BubbleBandC* outBands,
    int32_t maxBands) {
    if (width <= 0 || height <= 0) return 0;

    const double ratio = static_cast<double>(height) / static_cast<double>(width);
    if (ratio <= 2.2) {
        if (outBands != nullptr && maxBands > 0) {
            outBands[0].index = 0;
            outBands[0].sx = 0;
            outBands[0].sy = 0;
            outBands[0].sw = width;
            outBands[0].sh = height;
        }
        return 1;
    }

    const double overlapRatio = ratio > 8.0 ? 0.5 : 0.25;
    int32_t bandHeight = maxI32(1024, minI32(2048, roundToI32(2.5 * static_cast<double>(width))));
    int32_t overlap = roundToI32(overlapRatio * static_cast<double>(bandHeight));
    int32_t step = maxI32(1, bandHeight - overlap);
    int32_t rem = maxI32(0, height - bandHeight);
    int32_t count = maxI32(1, static_cast<int32_t>(ceil(static_cast<double>(rem) / static_cast<double>(step))) + 1);

    if (count > BUBBLE_MAX_BANDS) {
        const double denom = 1.0 + 63.0 * (1.0 - overlapRatio);
        bandHeight = minI32(
            height,
            maxI32(1024, static_cast<int32_t>(ceil(static_cast<double>(height) / denom))));
        overlap = roundToI32(overlapRatio * static_cast<double>(bandHeight));
        rem = maxI32(0, height - bandHeight);
        const int32_t minStepFor64 =
            static_cast<int32_t>(ceil(static_cast<double>(rem) / 63.0));
        step = maxI32(1, maxI32(bandHeight - overlap, minStepFor64));
        count = maxI32(
            1, static_cast<int32_t>(ceil(static_cast<double>(rem) / static_cast<double>(step))) + 1);
        if (count > BUBBLE_MAX_BANDS) count = BUBBLE_MAX_BANDS;
    }

    int32_t planned = 0;
    const int32_t maxSy = maxI32(0, height - bandHeight);
    for (int32_t index = 0; index < count; ++index) {
        const int32_t sy = clampI64ToI32(
            static_cast<int64_t>(index) * static_cast<int64_t>(step), 0, maxSy);
        const int32_t sh = minI32(bandHeight, height - sy);
        if (outBands != nullptr && maxBands > 0) {
            if (planned < maxBands) {
                outBands[planned].index = index;
                outBands[planned].sx = 0;
                outBands[planned].sy = sy;
                outBands[planned].sw = width;
                outBands[planned].sh = sh;
                ++planned;
            }
        } else {
            ++planned;
        }
        if (static_cast<int64_t>(sy) + static_cast<int64_t>(bandHeight) >= static_cast<int64_t>(height)) break;
    }
    return planned;
}

BubbleRegionC computeLocalBubbleBounds(
    float pointX,
    float pointY,
    int32_t width,
    int32_t height,
    int32_t minRadius,
    int32_t maxRadius,
    float ratio) {
    BubbleRegionC out = {0, 0, 0, 0};
    if (width <= 0 || height <= 0) return out;

    const int32_t safeMinR = minRadius > 0 ? minRadius : 280;
    const int32_t safeMaxR = maxRadius >= safeMinR ? maxRadius : safeMinR;
    const double safeRatio = (isfinite(ratio) && ratio > 0.0f) ? static_cast<double>(ratio) : 0.65;
    const int32_t minDim = minI32(width, height);
    const int32_t radius = maxI32(
        safeMinR, minI32(safeMaxR, roundToI32(safeRatio * static_cast<double>(minDim))));
    const int64_t diameter = static_cast<int64_t>(radius) * 2ll;
    const int32_t sw = clampI64ToI32(diameter, 0, width);
    const int32_t sh = clampI64ToI32(diameter, 0, height);
    const double px = isfinite(pointX) ? static_cast<double>(pointX) : static_cast<double>(width) * 0.5;
    const double py = isfinite(pointY) ? static_cast<double>(pointY) : static_cast<double>(height) * 0.5;
    const int32_t maxSx = maxI32(0, width - sw);
    const int32_t maxSy = maxI32(0, height - sh);
    const int32_t sx = static_cast<int32_t>(clampD(floor(px - static_cast<double>(sw) * 0.5), 0.0, static_cast<double>(maxSx)));
    const int32_t sy = static_cast<int32_t>(clampD(floor(py - static_cast<double>(sh) * 0.5), 0.0, static_cast<double>(maxSy)));

    out.sx = sx;
    out.sy = sy;
    out.sw = sw;
    out.sh = sh;
    return out;
}

int32_t dedupeBubblesC(BubbleCandidateC* bubbles, int32_t count) {
    if (bubbles == nullptr || count <= 1) return count > 0 ? count : 0;

    stableSort(bubbles, static_cast<size_t>(count), [](const BubbleCandidateC& a, const BubbleCandidateC& b) {
        return a.score > b.score;
    });

    int32_t kept = 0;
    for (int32_t i = 0; i < count; ++i) {
        const BubbleCandidateC& cand = bubbles[i];
        bool duplicate = false;
        const float candCx = cand.x + cand.w * 0.5f;
        const float candCy = cand.y + cand.h * 0.5f;

        for (int32_t j = 0; j < kept; ++j) {
            const BubbleCandidateC& existing = bubbles[j];
            const float overlap = rectIou(existing, cand);
            if (overlap > 0.5f) {
                duplicate = true;
                break;
            }
            if (overlap > 0.3f) {
                const float exCx = existing.x + existing.w * 0.5f;
                const float exCy = existing.y + existing.h * 0.5f;
                const float dist = hypotf(exCx - candCx, exCy - candCy);
                if (dist < minF(existing.w, existing.h) * 0.5f) {
                    duplicate = true;
                    break;
                }
            }
        }
        if (!duplicate) {
            bubbles[kept++] = cand;
        }
    }
    return kept;
}

void sortBubblesC(BubbleCandidateC* bubbles, int32_t count, uint8_t readingDirection) {
    if (bubbles == nullptr || count < 2) return;
    const size_t n = static_cast<size_t>(count);

    if (readingDirection == BUBBLE_DIR_VERTICAL) {
        stableSort(bubbles, n, [](const BubbleCandidateC& a, const BubbleCandidateC& b) {
            const float acy = a.y + a.h * 0.5f;
            const float bcy = b.y + b.h * 0.5f;
            const float dy = acy - bcy;
            if (fabsf(dy) > 1.0f) return dy < 0.0f;
            const float acx = a.x + a.w * 0.5f;
            const float bcx = b.x + b.w * 0.5f;
            const float dx = acx - bcx;
            if (fabsf(dx) > 1.0f) return dx < 0.0f;
            return a.y < b.y;
        });
        return;
    }

    // Compute horizontal row band tolerance: max(12, 0.6 * median(h)).
    double tolerance = 12.0;
    OwnedBuf<double> heights;
    if (heights.allocate(n)) {
        for (size_t i = 0; i < n; ++i) {
            heights[i] = static_cast<double>(bubbles[i].h);
        }
        tolerance = maxD(12.0, 0.6 * medianInPlace(heights.data(), n));
    }

    // Sort initially by vertical center ascending.
    stableSort(bubbles, n, [](const BubbleCandidateC& a, const BubbleCandidateC& b) {
        return (a.y + a.h * 0.5f) < (b.y + b.h * 0.5f);
    });

    const bool isRtl = (readingDirection != BUBBLE_DIR_LTR);
    auto sortRowBand = [isRtl](BubbleCandidateC* bandStart, size_t bandLen) {
        if (bandLen < 2) return;
        stableSort(bandStart, bandLen, [isRtl](const BubbleCandidateC& a, const BubbleCandidateC& b) {
            const float ax = a.x + a.w * 0.5f;
            const float bx = b.x + b.w * 0.5f;
            const float delta = bx - ax;
            if (fabsf(delta) > 1.0f) {
                return isRtl ? (delta < 0.0f) : (delta > 0.0f);
            }
            return a.y < b.y;
        });
    };

    size_t bandStart = 0;
    double bandCenterSum = static_cast<double>(bubbles[0].y) + static_cast<double>(bubbles[0].h) * 0.5;
    size_t bandLen = 1;

    for (size_t i = 1; i < n; ++i) {
        const double center = static_cast<double>(bubbles[i].y) + static_cast<double>(bubbles[i].h) * 0.5;
        const double currentCenter = bandCenterSum / static_cast<double>(bandLen);
        if (fabs(center - currentCenter) <= tolerance) {
            bandCenterSum += center;
            bandLen += 1;
        } else {
            sortRowBand(bubbles + bandStart, bandLen);
            bandStart = i;
            bandCenterSum = center;
            bandLen = 1;
        }
    }
    sortRowBand(bubbles + bandStart, bandLen);
}

BubbleStatusC detectBubblesRgba(
    const uint8_t* rgba,
    int32_t srcWidth,
    int32_t srcHeight,
    int32_t srcStrideBytes,
    float logicalWidth,
    float logicalHeight,
    const BubbleDetectConfigC* config,
    BubbleCandidateC* outCandidates,
    int32_t outCapacity,
    int32_t* outCount,
    BubbleCancelFn cancelFn,
    void* cancelCtx) {
    if (outCount != nullptr) *outCount = 0;
    if (!validateRgbaInput(rgba, srcWidth, srcHeight, srcStrideBytes) ||
        outCount == nullptr || outCapacity < 0 ||
        (outCapacity > 0 && outCandidates == nullptr)) {
        return BUBBLE_STATUS_INVALID_ARG;
    }

    const BubbleDetectConfigC cfg = config != nullptr ? *config : bubbleDetectConfigDefault();
    if (cfg.roiW < 0 || cfg.roiH < 0) return BUBBLE_STATUS_INVALID_ARG;
    if (isCanceled(cancelFn, cancelCtx)) return BUBBLE_STATUS_CANCELED;

    const float logW = (isfinite(logicalWidth) && logicalWidth > 0.0f)
                           ? logicalWidth
                           : static_cast<float>(srcWidth);
    const float logH = (isfinite(logicalHeight) && logicalHeight > 0.0f)
                           ? logicalHeight
                           : static_cast<float>(srcHeight);
    const float logScaleX = logW / static_cast<float>(srcWidth);
    const float logScaleY = logH / static_cast<float>(srcHeight);

    int32_t roiX = 0;
    int32_t roiY = 0;
    int32_t roiW = srcWidth;
    int32_t roiH = srcHeight;
    if (cfg.roiW > 0 && cfg.roiH > 0) {
        const int32_t x0 = clampI32(cfg.roiX, 0, srcWidth);
        const int32_t y0 = clampI32(cfg.roiY, 0, srcHeight);
        const int64_t rawX1 = static_cast<int64_t>(cfg.roiX) + static_cast<int64_t>(cfg.roiW);
        const int64_t rawY1 = static_cast<int64_t>(cfg.roiY) + static_cast<int64_t>(cfg.roiH);
        const int32_t x1 = clampI64ToI32(rawX1, 0, srcWidth);
        const int32_t y1 = clampI64ToI32(rawY1, 0, srcHeight);
        roiX = x0;
        roiY = y0;
        roiW = x1 - x0;
        roiH = y1 - y0;
        if (roiW <= 0 || roiH <= 0) {
            *outCount = 0;
            return BUBBLE_STATUS_OK;
        }
    }

    const int32_t maxCand = cfg.maxCandidates > 0 ? cfg.maxCandidates : 200;
    const size_t stride = static_cast<size_t>(srcStrideBytes);

    BubbleBandC bands[BUBBLE_MAX_BANDS];
    int32_t bandCount = 1;
    if (cfg.enableBanding != 0u &&
        static_cast<double>(roiH) / static_cast<double>(roiW) > 2.2) {
        bandCount = planBubbleBands(roiW, roiH, bands, BUBBLE_MAX_BANDS);
        if (bandCount <= 0) {
            *outCount = 0;
            return BUBBLE_STATUS_OK;
        }
        for (int32_t b = 0; b < bandCount; ++b) {
            bands[b].sx += roiX;
            bands[b].sy += roiY;
        }
    } else {
        bands[0].index = 0;
        bands[0].sx = roiX;
        bands[0].sy = roiY;
        bands[0].sw = roiW;
        bands[0].sh = roiH;
    }

    PodList<BubbleCandidateC> merged;
    PodList<BubbleCandidateC> bandBubbles;

    for (int32_t b = 0; b < bandCount; ++b) {
        if (isCanceled(cancelFn, cancelCtx)) return BUBBLE_STATUS_CANCELED;
        int32_t workW = 0;
        int32_t workH = 0;
        BubbleStatusC st = detectRegionCore(
            rgba, stride,
            bands[b].sx, bands[b].sy, bands[b].sw, bands[b].sh,
            srcWidth, srcHeight,
            cfg.refPageArea, cfg.hasPhysEdgeMask != 0u, cfg.physEdgeMask,
            cfg.maxWorkingSide, cfg.scoreThreshold,
            cfg.allowSilent != 0u, cfg.invertLuma != 0u,
            cfg.readingDirection, maxCand,
            bandBubbles, nullptr, nullptr, workW, workH,
            cancelFn, cancelCtx);
        if (st != BUBBLE_STATUS_OK) return st;

        const float scaleX = static_cast<float>(bands[b].sw) / static_cast<float>(maxI32(1, workW));
        const float scaleY = static_cast<float>(bands[b].sh) / static_cast<float>(maxI32(1, workH));

        for (size_t i = 0; i < bandBubbles.size(); ++i) {
            BubbleCandidateC mapped = bandBubbles[i];
            mapped.x = (static_cast<float>(bands[b].sx) + mapped.x * scaleX) * logScaleX;
            mapped.y = (static_cast<float>(bands[b].sy) + mapped.y * scaleY) * logScaleY;
            mapped.w = mapped.w * scaleX * logScaleX;
            mapped.h = mapped.h * scaleY * logScaleY;
            if (clampCandidateToLogical(mapped, logW, logH)) {
                if (!merged.push(mapped)) return BUBBLE_STATUS_OOM;
            }
        }
    }

    int32_t finalCount = static_cast<int32_t>(merged.size());
    if (bandCount > 1 && finalCount > 1) {
        finalCount = dedupeBubblesC(merged.data(), finalCount);
        sortBubblesC(merged.data(), finalCount, cfg.readingDirection);
    }
    if (finalCount > maxCand) finalCount = maxCand;

    const int32_t toWrite = minI32(finalCount, outCapacity);
    for (int32_t i = 0; i < toWrite; ++i) {
        outCandidates[i] = merged[static_cast<size_t>(i)];
    }
    *outCount = toWrite;
    return BUBBLE_STATUS_OK;
}

BubbleStatusC detectLocalBubbleRgba(
    const uint8_t* rgba,
    int32_t srcWidth,
    int32_t srcHeight,
    int32_t srcStrideBytes,
    float logicalWidth,
    float logicalHeight,
    float logicalTapX,
    float logicalTapY,
    const BubbleLocalConfigC* config,
    BubbleCandidateC* outCandidate,
    BubbleCancelFn cancelFn,
    void* cancelCtx) {
    if (!validateRgbaInput(rgba, srcWidth, srcHeight, srcStrideBytes) ||
        outCandidate == nullptr || !isfinite(logicalTapX) || !isfinite(logicalTapY)) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    if (isCanceled(cancelFn, cancelCtx)) return BUBBLE_STATUS_CANCELED;

    const BubbleLocalConfigC cfg = config != nullptr ? *config : bubbleLocalConfigDefault();
    const float logW = (isfinite(logicalWidth) && logicalWidth > 0.0f)
                           ? logicalWidth
                           : static_cast<float>(srcWidth);
    const float logH = (isfinite(logicalHeight) && logicalHeight > 0.0f)
                           ? logicalHeight
                           : static_cast<float>(srcHeight);
    const float logScaleX = logW / static_cast<float>(srcWidth);
    const float logScaleY = logH / static_cast<float>(srcHeight);

    const float srcTapX = clampF(logicalTapX / logScaleX, 0.0f, static_cast<float>(srcWidth));
    const float srcTapY = clampF(logicalTapY / logScaleY, 0.0f, static_cast<float>(srcHeight));

    const BubbleRegionC region = computeLocalBubbleBounds(
        srcTapX, srcTapY, srcWidth, srcHeight, cfg.minRadius, cfg.maxRadius, cfg.radiusRatio);
    if (region.sw <= 0 || region.sh <= 0) {
        return BUBBLE_STATUS_NOT_FOUND;
    }

    const float localThreshold = (cfg.scoreThreshold > 0.0f) ? cfg.scoreThreshold : 0.28f;

    PodList<BubbleCandidateC> workBubbles;
    PodList<StrokeBox> workStrokes;
    OwnedBuf<uint8_t> workRawGray;
    int32_t workW = 0;
    int32_t workH = 0;
    BubbleStatusC st = detectRegionCore(
        rgba, static_cast<size_t>(srcStrideBytes),
        region.sx, region.sy, region.sw, region.sh,
        srcWidth, srcHeight,
        cfg.refPageArea, cfg.hasPhysEdgeMask != 0u, cfg.physEdgeMask,
        cfg.maxWorkingSide, localThreshold,
        cfg.allowSilent != 0u, cfg.invertLuma != 0u,
        cfg.readingDirection, 64,
        workBubbles, &workStrokes, &workRawGray, workW, workH,
        cancelFn, cancelCtx);
    if (st != BUBBLE_STATUS_OK) return st;

    const float workScaleX = static_cast<float>(workW) / static_cast<float>(maxI32(1, region.sw));
    const float workScaleY = static_cast<float>(workH) / static_cast<float>(maxI32(1, region.sh));
    const float invWorkScaleX = static_cast<float>(region.sw) / static_cast<float>(maxI32(1, workW));
    const float invWorkScaleY = static_cast<float>(region.sh) / static_cast<float>(maxI32(1, workH));
    const float minWorkScale = minF(workScaleX, workScaleY);
    const float pointX = (srcTapX - static_cast<float>(region.sx)) * workScaleX;
    const float pointY = (srcTapY - static_cast<float>(region.sy)) * workScaleY;

    // Tier 1: Direct bubble hit (inside or within tolerance in working pixels).
    const float centerTol = maxF(16.0f, 48.0f * minWorkScale);
    const float borderTol = maxF(8.0f, 24.0f * minWorkScale);
    int32_t bestIdx = -1;
    float bestDist = 1e30f;

    for (size_t i = 0; i < workBubbles.size(); ++i) {
        const BubbleCandidateC& b = workBubbles[i];
        const bool inside =
            pointX >= b.x && pointX <= b.x + b.w && pointY >= b.y && pointY <= b.y + b.h;
        if (inside) {
            bestIdx = static_cast<int32_t>(i);
            bestDist = 0.0f;
            break;
        }
        const float cx = b.x + b.w * 0.5f;
        const float cy = b.y + b.h * 0.5f;
        const float centerDist = hypotf(pointX - cx, pointY - cy);
        const float dx = maxF(b.x - pointX, maxF(0.0f, pointX - (b.x + b.w)));
        const float dy = maxF(b.y - pointY, maxF(0.0f, pointY - (b.y + b.h)));
        const float borderDist = hypotf(dx, dy);
        if ((centerDist < centerTol || borderDist <= borderTol) && centerDist < bestDist) {
            bestIdx = static_cast<int32_t>(i);
            bestDist = centerDist;
        }
    }

    BubbleCandidateC chosen;
    bool found = false;

    if (bestIdx >= 0) {
        chosen = workBubbles[static_cast<size_t>(bestIdx)];
        chosen.kind = BUBBLE_KIND_LOCAL;
        found = true;
    }

    // Tier 2: Floating text stroke cluster around tap point (reusing strokes from Tier 1).
    // Tightened radius + stroke count + unstretched white-paper brightness & ink-ratio gate.
    if (!found) {
        const int32_t minDim = minI32(workW, workH);
        const int32_t maxDim = maxI32(workW, workH);
        const double maxStrokeW = maxD(8.0, 0.22 * static_cast<double>(minDim));
        const double maxStrokeH = maxD(4.0, 0.08 * static_cast<double>(minDim));
        const float clusterRadius = maxF(36.0f, 84.0f * minWorkScale);

        int32_t left = workW;
        int32_t top = workH;
        int32_t right = 0;
        int32_t bottom = 0;
        int32_t matchedStrokes = 0;
        float minDistToTap = clusterRadius + 1.0f;
        double strokeBoxAreaSum = 0.0;
        PodList<double> matchedHeights;

        for (size_t i = 0; i < workStrokes.size(); ++i) {
            const StrokeBox& s = workStrokes[i];
            if (!isTextSizedStroke(s, minDim, maxDim, maxStrokeW, maxStrokeH)) continue;
            const float cx = static_cast<float>(s.x) + static_cast<float>(s.w) * 0.5f;
            const float cy = static_cast<float>(s.y) + static_cast<float>(s.h) * 0.5f;
            const float dTap = hypotf(cx - pointX, cy - pointY);
            if (dTap <= clusterRadius) {
                if (dTap < minDistToTap) minDistToTap = dTap;
                if (s.x < left) left = s.x;
                if (s.y < top) top = s.y;
                if (s.x + s.w > right) right = s.x + s.w;
                if (s.y + s.h > bottom) bottom = s.y + s.h;
                strokeBoxAreaSum += static_cast<double>(s.w) * static_cast<double>(s.h);
                if (!matchedHeights.push(static_cast<double>(s.h))) return BUBBLE_STATUS_OOM;
                matchedStrokes += 1;
            }
        }

        if (matchedStrokes >= 4 && !workRawGray.empty() && minDistToTap <= 0.60f * clusterRadius) {
            const int32_t span = maxI32(right - left, bottom - top);
            const int32_t pad = maxI32(8, roundToI32(0.18 * static_cast<double>(span)));
            const float rx = clampF(static_cast<float>(left - pad), 0.0f, static_cast<float>(workW));
            const float ry = clampF(static_cast<float>(top - pad), 0.0f, static_cast<float>(workH));
            const float maxW = maxF(1.0f, static_cast<float>(workW) - rx);
            const float maxH = maxF(1.0f, static_cast<float>(workH) - ry);
            const float rw = clampF(static_cast<float>(right + pad) - rx, minF(24.0f, maxW), maxW);
            const float rh = clampF(static_cast<float>(bottom + pad) - ry, minF(24.0f, maxH), maxH);
            const bool tapInsideBox =
                (pointX >= rx && pointX <= rx + rw && pointY >= ry && pointY <= ry + rh);
            const double boxFillRatio = strokeBoxAreaSum / maxD(1.0, static_cast<double>(rw) * static_cast<double>(rh));

            // Require height-consistent dialogue glyphs rather than scattered tree twigs / foliage specks.
            stableSort(matchedHeights.data(), matchedHeights.size(), [](double a, double b) { return a < b; });
            const double medH = matchedHeights[matchedHeights.size() / 2u];
            int32_t consistentHeights = 0;
            for (size_t i = 0; i < matchedHeights.size(); ++i) {
                if (matchedHeights[i] >= 0.40 * medH && matchedHeights[i] <= 2.40 * medH) {
                    ++consistentHeights;
                }
            }
            const bool heightCoherent =
                consistentHeights >= 4 || (matchedStrokes < 6 && consistentHeights >= 3);

            const int32_t bx0 = clampI32(static_cast<int32_t>(floorf(rx)), 0, workW - 1);
            const int32_t by0 = clampI32(static_cast<int32_t>(floorf(ry)), 0, workH - 1);
            const int32_t bx1 = clampI32(static_cast<int32_t>(ceilf(rx + rw)), bx0 + 1, workW);
            const int32_t by1 = clampI32(static_cast<int32_t>(ceilf(ry + rh)), by0 + 1, workH);

            int64_t totalPx = 0;
            int64_t inkPx = 0;
            int64_t paperPx = 0;
            int64_t paperSum = 0;
            const uint8_t* rawGray = workRawGray.data();
            const size_t ww = static_cast<size_t>(workW);
            for (int32_t yy = by0; yy < by1; ++yy) {
                const uint8_t* row = rawGray + static_cast<size_t>(yy) * ww;
                for (int32_t xx = bx0; xx < bx1; ++xx) {
                    const uint8_t v = row[xx];
                    ++totalPx;
                    if (v < 140u) {
                        ++inkPx;
                    } else {
                        ++paperPx;
                        paperSum += static_cast<int64_t>(v);
                    }
                }
            }
            const double paperMean =
                paperPx > 0 ? static_cast<double>(paperSum) / static_cast<double>(paperPx) : 0.0;
            const double inkRatio =
                totalPx > 0 ? static_cast<double>(inkPx) / static_cast<double>(totalPx) : 1.0;

            if (tapInsideBox && heightCoherent && boxFillRatio >= 0.05 &&
                paperMean >= 204.0 && inkRatio >= 0.020 && inkRatio <= 0.34) {
                chosen.x = rx;
                chosen.y = ry;
                chosen.w = rw;
                chosen.h = rh;
                chosen.score = 0.34f;
                chosen.kind = BUBBLE_KIND_LOCAL;
                found = true;
            }
        }
    }

    // Tier 3: Optional fallback local box centered around tap point.
    if (!found) {
        if (cfg.allowFallback == 0u) {
            return BUBBLE_STATUS_NOT_FOUND;
        }
        const float size = clampF(0.35f * static_cast<float>(minI32(workW, workH)), 120.0f, 640.0f);
        const float w = minF(static_cast<float>(workW), size * 1.2f);
        const float h = minF(static_cast<float>(workH), size);
        chosen.x = clampF(pointX - w * 0.5f, 0.0f, maxF(0.0f, static_cast<float>(workW) - w));
        chosen.y = clampF(pointY - h * 0.5f, 0.0f, maxF(0.0f, static_cast<float>(workH) - h));
        chosen.w = w;
        chosen.h = h;
        chosen.score = 0.20f;
        chosen.kind = BUBBLE_KIND_LOCAL;
    }

    chosen.x = (static_cast<float>(region.sx) + chosen.x * invWorkScaleX) * logScaleX;
    chosen.y = (static_cast<float>(region.sy) + chosen.y * invWorkScaleY) * logScaleY;
    chosen.w = chosen.w * invWorkScaleX * logScaleX;
    chosen.h = chosen.h * invWorkScaleY * logScaleY;
    if (!clampCandidateToLogical(chosen, logW, logH)) {
        return BUBBLE_STATUS_NOT_FOUND;
    }

    *outCandidate = chosen;
    return BUBBLE_STATUS_OK;
}

uint8_t bubbleStage1PassesWhiteTextGate(
    uint8_t borderTouch,
    uint8_t silent,
    int32_t detachedTotal,
    int32_t detachedCentered,
    double textScore,
    double meanLuma,
    double rawNonInkMean,
    double borderClosure) {
    return passesWhiteBubbleTextGate(
               borderTouch,
               silent != 0u,
               detachedTotal,
               detachedCentered,
               textScore,
               meanLuma,
               rawNonInkMean,
               borderClosure)
               ? 1u
               : 0u;
}

}  // extern "C"

namespace {

constexpr int32_t kResampleMaxSrcW = 32768;
constexpr int32_t kResampleMaxSrcH = 65536;
constexpr int32_t kResampleMaxDstW = 16384;
constexpr int32_t kResampleMaxDstH = 32768;

inline void resampleAxisNeededSpan(
    int32_t dstIdx,
    int32_t srcDim,
    int32_t dstDim,
    int32_t* outStart,
    int32_t* outEnd) noexcept {
    if (dstDim < srcDim) {
        const int64_t x0 = static_cast<int64_t>(dstIdx) * static_cast<int64_t>(srcDim);
        const int64_t x1 = x0 + static_cast<int64_t>(srcDim);
        *outStart = static_cast<int32_t>(x0 / static_cast<int64_t>(dstDim));
        *outEnd = static_cast<int32_t>((x1 - 1LL) / static_cast<int64_t>(dstDim));
    } else if (dstDim == srcDim) {
        *outStart = dstIdx;
        *outEnd = dstIdx;
    } else {
        const int64_t d2 = 2LL * static_cast<int64_t>(dstDim);
        const int64_t num =
            (2LL * static_cast<int64_t>(dstIdx) + 1LL) * static_cast<int64_t>(srcDim) -
            static_cast<int64_t>(dstDim);
        const int64_t maxNum = static_cast<int64_t>(srcDim - 1) * d2;
        if (num <= 0LL) {
            *outStart = 0;
            *outEnd = 0;
        } else if (num >= maxNum) {
            *outStart = srcDim - 1;
            *outEnd = srcDim - 1;
        } else {
            const int32_t s0 = static_cast<int32_t>(num / d2);
            const int64_t rem = num % d2;
            *outStart = s0;
            *outEnd = (rem == 0LL) ? s0 : (s0 + 1);
        }
    }
}

inline uint64_t resampleAxisDenom(int32_t srcDim, int32_t dstDim) noexcept {
    if (dstDim < srcDim) return static_cast<uint64_t>(srcDim);
    if (dstDim == srcDim) return 1ULL;
    return static_cast<uint64_t>(2LL * static_cast<int64_t>(dstDim));
}

struct ResampleHorizTap {
    int32_t s0;
    int32_t s1;
    uint32_t w0;
    uint32_t w1;
};

inline void buildResampleHorizTaps(
    int32_t virtW,
    int32_t dstW,
    ResampleHorizTap* taps) noexcept {
    if (dstW < virtW) {
        const int64_t virtW64 = static_cast<int64_t>(virtW);
        const int64_t dstW64 = static_cast<int64_t>(dstW);
        for (int32_t dx = 0; dx < dstW; ++dx) {
            const int64_t x0 = static_cast<int64_t>(dx) * virtW64;
            const int64_t x1 = x0 + virtW64;
            const int32_t sxStart = static_cast<int32_t>(x0 / dstW64);
            const int32_t sxEnd = static_cast<int32_t>((x1 - 1LL) / dstW64);
            taps[dx].s0 = sxStart;
            taps[dx].s1 = sxEnd;
            if (sxStart == sxEnd) {
                taps[dx].w0 = static_cast<uint32_t>(virtW);
                taps[dx].w1 = 0u;
            } else {
                taps[dx].w0 = static_cast<uint32_t>((static_cast<int64_t>(sxStart) + 1LL) * dstW64 - x0);
                taps[dx].w1 = static_cast<uint32_t>(x1 - static_cast<int64_t>(sxEnd) * dstW64);
            }
        }
    } else if (dstW == virtW) {
        for (int32_t dx = 0; dx < dstW; ++dx) {
            taps[dx].s0 = dx;
            taps[dx].s1 = dx;
            taps[dx].w0 = 1u;
            taps[dx].w1 = 0u;
        }
    } else {
        const int64_t d2 = 2LL * static_cast<int64_t>(dstW);
        const int64_t maxNum = static_cast<int64_t>(virtW - 1) * d2;
        const uint32_t hDen = static_cast<uint32_t>(d2);
        for (int32_t dx = 0; dx < dstW; ++dx) {
            const int64_t num =
                (2LL * static_cast<int64_t>(dx) + 1LL) * static_cast<int64_t>(virtW) -
                static_cast<int64_t>(dstW);
            if (num <= 0LL) {
                taps[dx].s0 = 0;
                taps[dx].s1 = 0;
                taps[dx].w0 = hDen;
                taps[dx].w1 = 0u;
            } else if (num >= maxNum) {
                taps[dx].s0 = virtW - 1;
                taps[dx].s1 = virtW - 1;
                taps[dx].w0 = hDen;
                taps[dx].w1 = 0u;
            } else {
                const int32_t s0 = static_cast<int32_t>(num / d2);
                const uint32_t w1 = static_cast<uint32_t>(num % d2);
                taps[dx].s0 = s0;
                taps[dx].s1 = (w1 == 0u) ? s0 : (s0 + 1);
                taps[dx].w0 = hDen - w1;
                taps[dx].w1 = w1;
            }
        }
    }
}

template <typename AccT>
inline void resampleHorizontalRowFast(
    const uint8_t* srcRow,
    int32_t srcW,
    int32_t virtW,
    int64_t inX0,
    int32_t visX0,
    int32_t visX1,
    int32_t dstW,
    const ResampleHorizTap* taps,
    uint8_t padR,
    uint8_t padG,
    uint8_t padB,
    AccT* outRow) noexcept {
    const AccT hDen = static_cast<AccT>(resampleAxisDenom(virtW, dstW));
    if (srcRow == nullptr || visX0 >= visX1) {
        const AccT pr = static_cast<AccT>(padR) * hDen;
        const AccT pg = static_cast<AccT>(padG) * hDen;
        const AccT pb = static_cast<AccT>(padB) * hDen;
        const AccT pa = static_cast<AccT>(255u) * hDen;
        for (int32_t dx = 0; dx < dstW; ++dx) {
            AccT* dst = outRow + static_cast<size_t>(dx) * 4u;
            dst[0] = pr;
            dst[1] = pg;
            dst[2] = pb;
            dst[3] = pa;
        }
        return;
    }

    auto readVirtPx = [&](int32_t vx, AccT& r, AccT& g, AccT& b, AccT& a) noexcept {
        if (vx >= visX0 && vx < visX1) {
            const int32_t sx = static_cast<int32_t>(static_cast<int64_t>(vx) - inX0);
            const uint8_t* p = srcRow + static_cast<size_t>(sx) * 4u;
            r = p[0];
            g = p[1];
            b = p[2];
            a = p[3];
        } else {
            r = padR;
            g = padG;
            b = padB;
            a = 255u;
        }
    };

    const bool fullRowInBounds = (visX0 == 0 && visX1 == virtW && inX0 == 0 && srcW == virtW);

    if (dstW < virtW) {
        const AccT dstWAcc = static_cast<AccT>(dstW);
        for (int32_t dx = 0; dx < dstW; ++dx) {
            const int32_t sxStart = taps[dx].s0;
            const int32_t sxEnd = taps[dx].s1;
            const AccT wFirst = static_cast<AccT>(taps[dx].w0);
            const AccT wLast = static_cast<AccT>(taps[dx].w1);
            AccT* dst = outRow + static_cast<size_t>(dx) * 4u;

            if (sxStart == sxEnd) {
                AccT r = 0, g = 0, b = 0, a = 0;
                readVirtPx(sxStart, r, g, b, a);
                dst[0] = r * wFirst;
                dst[1] = g * wFirst;
                dst[2] = b * wFirst;
                dst[3] = a * wFirst;
                continue;
            }

            if (fullRowInBounds || (sxStart >= visX0 && sxEnd < visX1)) {
                const int32_t baseOff = fullRowInBounds ? sxStart : static_cast<int32_t>(static_cast<int64_t>(sxStart) - inX0);
                const uint8_t* pFirst = srcRow + static_cast<size_t>(baseOff) * 4u;
                AccT accR = static_cast<AccT>(pFirst[0]) * wFirst;
                AccT accG = static_cast<AccT>(pFirst[1]) * wFirst;
                AccT accB = static_cast<AccT>(pFirst[2]) * wFirst;
                AccT accA = static_cast<AccT>(pFirst[3]) * wFirst;

                const int32_t midCount = sxEnd - sxStart - 1;
                if (midCount > 0) {
                    uint32_t midR = 0u, midG = 0u, midB = 0u, midA = 0u;
                    const uint8_t* pMid = pFirst + 4u;
                    for (int32_t k = 0; k < midCount; ++k) {
                        midR += pMid[0];
                        midG += pMid[1];
                        midB += pMid[2];
                        midA += pMid[3];
                        pMid += 4u;
                    }
                    accR += static_cast<AccT>(midR) * dstWAcc;
                    accG += static_cast<AccT>(midG) * dstWAcc;
                    accB += static_cast<AccT>(midB) * dstWAcc;
                    accA += static_cast<AccT>(midA) * dstWAcc;
                }

                const uint8_t* pLast = pFirst + static_cast<size_t>(sxEnd - sxStart) * 4u;
                dst[0] = accR + static_cast<AccT>(pLast[0]) * wLast;
                dst[1] = accG + static_cast<AccT>(pLast[1]) * wLast;
                dst[2] = accB + static_cast<AccT>(pLast[2]) * wLast;
                dst[3] = accA + static_cast<AccT>(pLast[3]) * wLast;
            } else {
                AccT r0 = 0, g0 = 0, b0 = 0, a0 = 0;
                readVirtPx(sxStart, r0, g0, b0, a0);
                AccT accR = r0 * wFirst;
                AccT accG = g0 * wFirst;
                AccT accB = b0 * wFirst;
                AccT accA = a0 * wFirst;

                if (sxEnd > sxStart + 1) {
                    uint32_t midR = 0u, midG = 0u, midB = 0u, midA = 0u;
                    for (int32_t vx = sxStart + 1; vx < sxEnd; ++vx) {
                        AccT rm = 0, gm = 0, bm = 0, am = 0;
                        readVirtPx(vx, rm, gm, bm, am);
                        midR += static_cast<uint32_t>(rm);
                        midG += static_cast<uint32_t>(gm);
                        midB += static_cast<uint32_t>(bm);
                        midA += static_cast<uint32_t>(am);
                    }
                    accR += static_cast<AccT>(midR) * dstWAcc;
                    accG += static_cast<AccT>(midG) * dstWAcc;
                    accB += static_cast<AccT>(midB) * dstWAcc;
                    accA += static_cast<AccT>(midA) * dstWAcc;
                }

                AccT r1 = 0, g1 = 0, b1 = 0, a1 = 0;
                readVirtPx(sxEnd, r1, g1, b1, a1);
                dst[0] = accR + r1 * wLast;
                dst[1] = accG + g1 * wLast;
                dst[2] = accB + b1 * wLast;
                dst[3] = accA + a1 * wLast;
            }
        }
    } else if (dstW == virtW) {
        if (fullRowInBounds) {
            for (int32_t dx = 0; dx < dstW; ++dx) {
                const uint8_t* p = srcRow + static_cast<size_t>(dx) * 4u;
                AccT* dst = outRow + static_cast<size_t>(dx) * 4u;
                dst[0] = p[0];
                dst[1] = p[1];
                dst[2] = p[2];
                dst[3] = p[3];
            }
        } else {
            for (int32_t dx = 0; dx < dstW; ++dx) {
                AccT r = 0, g = 0, b = 0, a = 0;
                readVirtPx(dx, r, g, b, a);
                AccT* dst = outRow + static_cast<size_t>(dx) * 4u;
                dst[0] = r;
                dst[1] = g;
                dst[2] = b;
                dst[3] = a;
            }
        }
    } else {
        for (int32_t dx = 0; dx < dstW; ++dx) {
            const int32_t s0 = taps[dx].s0;
            const int32_t s1 = taps[dx].s1;
            const AccT w0 = static_cast<AccT>(taps[dx].w0);
            const AccT w1 = static_cast<AccT>(taps[dx].w1);
            AccT* dst = outRow + static_cast<size_t>(dx) * 4u;
            AccT r0 = 0, g0 = 0, b0 = 0, a0 = 0;
            readVirtPx(s0, r0, g0, b0, a0);
            if (w1 == 0) {
                dst[0] = r0 * hDen;
                dst[1] = g0 * hDen;
                dst[2] = b0 * hDen;
                dst[3] = a0 * hDen;
            } else {
                AccT r1 = 0, g1 = 0, b1 = 0, a1 = 0;
                readVirtPx(s1, r1, g1, b1, a1);
                dst[0] = r0 * w0 + r1 * w1;
                dst[1] = g0 * w0 + g1 * w1;
                dst[2] = b0 * w0 + b1 * w1;
                dst[3] = a0 * w0 + a1 * w1;
            }
        }
    }
}

template <typename AccT>
BubbleStatusC resampleWindowedLoop(
    const uint8_t* srcRgba,
    int32_t srcW,
    int32_t srcStrideBytes,
    int32_t srcYOffset,
    int32_t virtW,
    int32_t virtH,
    int64_t inX0,
    int64_t inY0,
    int32_t visX0,
    int32_t visX1,
    int32_t visY0,
    int32_t visY1,
    int32_t dstW,
    int32_t fullDstH,
    int32_t dstY0,
    int32_t dstY1,
    uint8_t padR,
    uint8_t padG,
    uint8_t padB,
    const ResampleHorizTap* taps,
    uint8_t* dstRgba,
    int32_t dstStrideBytes) noexcept {
    const size_t rowElems = static_cast<size_t>(dstW) * 4u;
    const size_t totalScratchBytes = rowElems * 3u * sizeof(AccT);
    AccT* scratch = static_cast<AccT*>(malloc(totalScratchBytes));
    if (!scratch) {
        return BUBBLE_STATUS_OOM;
    }
    AccT* cacheRows[2] = {scratch, scratch + rowElems};
    AccT* vAcc = scratch + rowElems * 2u;
    int32_t cacheVy[2] = {-1, -1};
    int32_t nextSlot = 0;

    auto getHorizontalRow = [&](int32_t vy) noexcept -> const AccT* {
        if (cacheVy[0] == vy) return cacheRows[0];
        if (cacheVy[1] == vy) return cacheRows[1];
        const int32_t slot = nextSlot;
        nextSlot ^= 1;
        const uint8_t* srcRow = nullptr;
        if (vy >= visY0 && vy < visY1 && visX0 < visX1) {
            const int64_t localSy = (static_cast<int64_t>(vy) - inY0) - static_cast<int64_t>(srcYOffset);
            srcRow = srcRgba + static_cast<size_t>(localSy) * static_cast<size_t>(srcStrideBytes);
        }
        resampleHorizontalRowFast<AccT>(
            srcRow, srcW, virtW, inX0, visX0, visX1, dstW, taps, padR, padG, padB, cacheRows[slot]);
        cacheVy[slot] = vy;
        return cacheRows[slot];
    };

    const AccT hDen = static_cast<AccT>(resampleAxisDenom(virtW, dstW));
    const AccT vDen = static_cast<AccT>(resampleAxisDenom(virtH, fullDstH));
    const AccT totalDen = hDen * vDen;
    const AccT halfDen = totalDen >> 1;

    // Exact division-free reciprocal multiply-shift for totalDen <= 8,388,607 (s <= 22):
    // Since n <= 255.5 * totalDen < 2^(s+9) and M = ceil(2^(32+s) / totalDen),
    // n * M < 2^63 (no overflow) and 0 <= n*M/2^(32+s) - n/totalDen < 2^-23 < 1/totalDen,
    // guaranteeing 0-LSB mathematical identity with `(n) / totalDen`.
    bool useExactRecip = false;
    uint64_t recipMul = 0ULL;
    uint32_t recipShift = 0u;
    if (totalDen > static_cast<AccT>(1) && static_cast<uint64_t>(totalDen) <= 8388607ULL) {
        const uint64_t d64 = static_cast<uint64_t>(totalDen);
        uint32_t s = 0u;
        while ((1ULL << (s + 1u)) <= d64) ++s;
        recipShift = 32u + s;
        recipMul = ((1ULL << recipShift) + d64 - 1ULL) / d64;
        useExactRecip = true;
    }

    auto divRoundToU8 = [&](AccT acc) noexcept -> uint8_t {
        const AccT num = acc + halfDen;
        if (useExactRecip) {
            return static_cast<uint8_t>((static_cast<uint64_t>(num) * recipMul) >> recipShift);
        }
        return static_cast<uint8_t>(num / totalDen);
    };

    for (int32_t dy = dstY0; dy < dstY1; ++dy) {
        uint8_t* outRow = dstRgba + static_cast<size_t>(dy - dstY0) * static_cast<size_t>(dstStrideBytes);

        if (fullDstH < virtH) {
            const int64_t y0 = static_cast<int64_t>(dy) * static_cast<int64_t>(virtH);
            const int64_t y1 = y0 + static_cast<int64_t>(virtH);
            const int32_t syStart = static_cast<int32_t>(y0 / static_cast<int64_t>(fullDstH));
            const int32_t syEnd = static_cast<int32_t>((y1 - 1LL) / static_cast<int64_t>(fullDstH));

            if (syStart == syEnd) {
                const AccT* hRow = getHorizontalRow(syStart);
                const AccT w = static_cast<AccT>(virtH);
                for (size_t i = 0u; i < rowElems; ++i) {
                    outRow[i] = divRoundToU8(hRow[i] * w);
                }
            } else {
                const int64_t fullDstH64 = static_cast<int64_t>(fullDstH);
                const AccT wFirst = static_cast<AccT>((static_cast<int64_t>(syStart) + 1LL) * fullDstH64 - y0);
                const AccT* hFirst = getHorizontalRow(syStart);
                for (size_t i = 0u; i < rowElems; ++i) {
                    vAcc[i] = hFirst[i] * wFirst;
                }
                const AccT wMid = static_cast<AccT>(fullDstH);
                for (int32_t sy = syStart + 1; sy < syEnd; ++sy) {
                    const AccT* hMid = getHorizontalRow(sy);
                    for (size_t i = 0u; i < rowElems; ++i) {
                        vAcc[i] += hMid[i] * wMid;
                    }
                }
                const AccT wLast = static_cast<AccT>(y1 - static_cast<int64_t>(syEnd) * fullDstH64);
                const AccT* hLast = getHorizontalRow(syEnd);
                if (useExactRecip) {
                    for (size_t i = 0u; i < rowElems; ++i) {
                        const uint64_t num = static_cast<uint64_t>(vAcc[i] + hLast[i] * wLast + halfDen);
                        outRow[i] = static_cast<uint8_t>((num * recipMul) >> recipShift);
                    }
                } else {
                    for (size_t i = 0u; i < rowElems; ++i) {
                        outRow[i] = static_cast<uint8_t>((vAcc[i] + hLast[i] * wLast + halfDen) / totalDen);
                    }
                }
            }
        } else if (fullDstH == virtH) {
            const AccT* hRow = getHorizontalRow(dy);
            if (totalDen == static_cast<AccT>(1)) {
                for (size_t i = 0u; i < rowElems; ++i) {
                    outRow[i] = static_cast<uint8_t>(hRow[i]);
                }
            } else {
                for (size_t i = 0u; i < rowElems; ++i) {
                    outRow[i] = divRoundToU8(hRow[i]);
                }
            }
        } else {
            const int64_t d2 = 2LL * static_cast<int64_t>(fullDstH);
            const int64_t num =
                (2LL * static_cast<int64_t>(dy) + 1LL) * static_cast<int64_t>(virtH) -
                static_cast<int64_t>(fullDstH);
            const int64_t maxNum = static_cast<int64_t>(virtH - 1) * d2;
            if (num <= 0LL) {
                const AccT* hRow = getHorizontalRow(0);
                for (size_t i = 0u; i < rowElems; ++i) {
                    outRow[i] = divRoundToU8(hRow[i] * vDen);
                }
            } else if (num >= maxNum) {
                const AccT* hRow = getHorizontalRow(virtH - 1);
                for (size_t i = 0u; i < rowElems; ++i) {
                    outRow[i] = divRoundToU8(hRow[i] * vDen);
                }
            } else {
                const int32_t s0 = static_cast<int32_t>(num / d2);
                const AccT w1 = static_cast<AccT>(num % d2);
                const AccT w0 = vDen - w1;
                const AccT* h0 = getHorizontalRow(s0);
                if (w1 == 0) {
                    for (size_t i = 0u; i < rowElems; ++i) {
                        outRow[i] = divRoundToU8(h0[i] * vDen);
                    }
                } else {
                    const AccT* h1 = getHorizontalRow(s0 + 1);
                    for (size_t i = 0u; i < rowElems; ++i) {
                        outRow[i] = divRoundToU8(h0[i] * w0 + h1[i] * w1);
                    }
                }
            }
        }
    }

    free(scratch);
    return BUBBLE_STATUS_OK;
}

BubbleStatusC resampleWindowedCore(
    const uint8_t* srcRgba,
    int32_t srcW,
    int32_t srcH,
    int32_t srcStrideBytes,
    int32_t srcYOffset,
    int32_t virtW,
    int32_t virtH,
    int64_t inX0,
    int64_t inY0,
    int32_t visX0,
    int32_t visX1,
    int32_t visY0,
    int32_t visY1,
    int32_t dstW,
    int32_t fullDstH,
    int32_t dstY0,
    int32_t dstY1,
    uint8_t padR,
    uint8_t padG,
    uint8_t padB,
    uint8_t* dstRgba,
    int32_t dstStrideBytes) noexcept {
    if (!dstRgba || virtW <= 0 || virtH <= 0 || dstW <= 0 || fullDstH <= 0 ||
        virtW > kResampleMaxSrcW || virtH > kResampleMaxSrcH ||
        dstW > kResampleMaxDstW || fullDstH > kResampleMaxDstH ||
        dstY0 < 0 || dstY1 <= dstY0 || dstY1 > fullDstH ||
        dstStrideBytes <= 0 || static_cast<int64_t>(dstStrideBytes) < static_cast<int64_t>(dstW) * 4LL) {
        return BUBBLE_STATUS_INVALID_ARG;
    }

    int32_t reqVyMin = 0, tmpEnd = 0, tmpStart = 0, reqVyMax = 0;
    resampleAxisNeededSpan(dstY0, virtH, fullDstH, &reqVyMin, &tmpEnd);
    resampleAxisNeededSpan(dstY1 - 1, virtH, fullDstH, &tmpStart, &reqVyMax);

    const bool touchesSource =
        (visX0 < visX1) && (visY0 < visY1) && (reqVyMax >= visY0) && (reqVyMin < visY1);
    if (touchesSource) {
        if (!srcRgba || srcW <= 0 || srcH <= 0 || srcYOffset < 0 ||
            srcW > kResampleMaxSrcW || srcH > kResampleMaxSrcH ||
            srcStrideBytes <= 0 || static_cast<int64_t>(srcStrideBytes) < static_cast<int64_t>(srcW) * 4LL) {
            return BUBBLE_STATUS_INVALID_ARG;
        }
        const int64_t firstVisVy = reqVyMin > visY0 ? static_cast<int64_t>(reqVyMin) : static_cast<int64_t>(visY0);
        const int64_t lastVisVy = reqVyMax < (visY1 - 1) ? static_cast<int64_t>(reqVyMax) : static_cast<int64_t>(visY1 - 1);
        const int64_t needSrcY0 = firstVisVy - inY0;
        const int64_t needSrcY1 = lastVisVy - inY0;
        if (needSrcY0 < static_cast<int64_t>(srcYOffset) ||
            needSrcY1 >= static_cast<int64_t>(srcYOffset) + static_cast<int64_t>(srcH)) {
            return BUBBLE_STATUS_INVALID_ARG;
        }
    }

    ResampleHorizTap* taps = static_cast<ResampleHorizTap*>(
        malloc(static_cast<size_t>(dstW) * sizeof(ResampleHorizTap)));
    if (!taps) {
        return BUBBLE_STATUS_OOM;
    }
    buildResampleHorizTaps(virtW, dstW, taps);

    const uint64_t hDen64 = resampleAxisDenom(virtW, dstW);
    const uint64_t vDen64 = resampleAxisDenom(virtH, fullDstH);
    const uint64_t totalDen64 = hDen64 * vDen64;
    // Exact uint32_t fast path when 255 * totalDen + totalDen/2 < 2^32 (all images up to ~4096x4096).
    const BubbleStatusC st =
        (totalDen64 <= 16777215ULL)
            ? resampleWindowedLoop<uint32_t>(
                  srcRgba, srcW, srcStrideBytes, srcYOffset,
                  virtW, virtH, inX0, inY0, visX0, visX1, visY0, visY1,
                  dstW, fullDstH, dstY0, dstY1, padR, padG, padB, taps, dstRgba, dstStrideBytes)
            : resampleWindowedLoop<uint64_t>(
                  srcRgba, srcW, srcStrideBytes, srcYOffset,
                  virtW, virtH, inX0, inY0, visX0, visX1, visY0, visY1,
                  dstW, fullDstH, dstY0, dstY1, padR, padG, padB, taps, dstRgba, dstStrideBytes);

    free(taps);
    return st;
}

}  // namespace

extern "C" {

BubbleStatusC bubbleResampleAreaRgbaStrip(
    const uint8_t* srcRgba,
    int32_t srcW,
    int32_t srcH,
    int32_t srcStrideBytes,
    int32_t srcYOffset,
    int32_t fullSrcH,
    int32_t dstW,
    int32_t fullDstH,
    int32_t dstY0,
    int32_t dstY1,
    uint8_t* dstRgba,
    int32_t dstStrideBytes) {
    if (!srcRgba || srcW <= 0 || srcH <= 0 || fullSrcH <= 0 ||
        srcYOffset < 0 || static_cast<int64_t>(srcYOffset) + static_cast<int64_t>(srcH) > static_cast<int64_t>(fullSrcH)) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    return resampleWindowedCore(
        srcRgba, srcW, srcH, srcStrideBytes, srcYOffset,
        srcW, fullSrcH,
        /*inX0=*/0LL, /*inY0=*/0LL,
        /*visX0=*/0, /*visX1=*/srcW,
        /*visY0=*/0, /*visY1=*/fullSrcH,
        dstW, fullDstH, dstY0, dstY1,
        255u, 255u, 255u,
        dstRgba, dstStrideBytes);
}

BubbleStatusC bubbleResampleAreaRgbaSquareRoi(
    const uint8_t* srcRgba,
    int32_t srcW,
    int32_t srcH,
    int32_t srcStrideBytes,
    int32_t srcYOffset,
    int32_t roiX,
    int32_t roiY,
    int32_t roiSpan,
    int32_t hdX,
    int32_t hdY,
    int32_t hdW,
    int32_t hdH,
    int32_t dstSize,
    int32_t dstY0,
    int32_t dstY1,
    uint8_t padR,
    uint8_t padG,
    uint8_t padB,
    uint8_t* dstRgba,
    int32_t dstStrideBytes) {
    if (roiSpan <= 0 || roiSpan > kResampleMaxSrcW ||
        dstSize <= 0 || dstSize > kResampleMaxDstW ||
        hdW < 0 || hdH < 0 || hdW > kResampleMaxSrcW || hdH > kResampleMaxSrcH) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    if (hdW > 0 && hdH > 0) {
        if (!srcRgba || srcW != hdW || srcH <= 0 || srcYOffset < 0 ||
            static_cast<int64_t>(srcYOffset) + static_cast<int64_t>(srcH) > static_cast<int64_t>(hdH)) {
            return BUBBLE_STATUS_INVALID_ARG;
        }
    }

    const int64_t inX0 = static_cast<int64_t>(hdX) - static_cast<int64_t>(roiX);
    const int64_t inX1 = inX0 + static_cast<int64_t>(hdW);
    const int64_t inY0 = static_cast<int64_t>(hdY) - static_cast<int64_t>(roiY);
    const int64_t inY1 = inY0 + static_cast<int64_t>(hdH);

    auto clampToSpan = [&](int64_t v) noexcept -> int32_t {
        if (v < 0LL) return 0;
        if (v > static_cast<int64_t>(roiSpan)) return roiSpan;
        return static_cast<int32_t>(v);
    };
    const int32_t visX0 = clampToSpan(inX0);
    const int32_t visX1 = clampToSpan(inX1);
    const int32_t visY0 = clampToSpan(inY0);
    const int32_t visY1 = clampToSpan(inY1);

    return resampleWindowedCore(
        srcRgba, srcW, srcH, srcStrideBytes, srcYOffset,
        roiSpan, roiSpan,
        inX0, inY0,
        visX0, visX1,
        visY0, visY1,
        dstSize, dstSize, dstY0, dstY1,
        padR, padG, padB,
        dstRgba, dstStrideBytes);
}

}  // extern "C"
