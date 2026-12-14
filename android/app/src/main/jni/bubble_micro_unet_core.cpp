/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// 100% pure C++17 zero-STL, zero-exception, zero-RTTI, zero-JNI/Android
// implementation of BubbleMicroUNet v2/v3 (dynamic arch=2 & dual-head arch=3),
// L1-tiled 1x1 pointwise kernels, ARM NEON / WASM SIMD128 / scalar parity,
// sleeping Android arm64 pthread pool (0-LSB deterministic), R6..R11 + Guardrail A/B,
// Fast Guided Filter, contour drop shadow, e-ink pure B&W moat/outline sticker
// composer, and classic CV fallback kernel.
//
// ARMv7 Cortex-A9 safety (§6.12): strictly uses vmulq_f32 + vaddq_f32 (NEVER vfmaq_f32),
// avoids 64-bit integer divisions and runtime integer divisions in hot loops.

#if defined(__clang__)
#pragma clang fp contract(off)
#endif

#include "bubble_micro_unet_core.h"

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
float expf(float x);
}
[[maybe_unused]] static inline float sqrtf(float x) noexcept { return __builtin_sqrtf(x); }
[[maybe_unused]] static inline float floorf(float x) noexcept { return __builtin_floorf(x); }
[[maybe_unused]] static inline float ceilf(float x) noexcept { return __builtin_ceilf(x); }
[[maybe_unused]] static inline float fabsf(float x) noexcept { return __builtin_fabsf(x); }
[[maybe_unused]] static inline bool isfinite(float x) noexcept { return __builtin_isfinite(x); }
#else
#include <math.h>
#include <stddef.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#endif

#if defined(__ARM_NEON) || defined(__aarch64__)
#include <arm_neon.h>
#elif defined(__wasm_simd128__)
#include <wasm_simd128.h>
#endif

#if (defined(__ANDROID__) && defined(__aarch64__)) || defined(BUBBLE_ENABLE_PTHREAD_POOL)
#define BUBBLE_USE_PTHREAD_POOL 1
#include <pthread.h>
#include <unistd.h>
#else
#define BUBBLE_USE_PTHREAD_POOL 0
#endif

namespace {

constexpr int32_t kInputSize256 = 256;
constexpr size_t kPlane256 = 256u * 256u;
constexpr int32_t kMaxModelInputSize = 512;
constexpr int32_t kMaxPoolThreads = 4;
constexpr size_t kPwSpatialTile = 128u;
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
inline size_t maxSize(size_t a, size_t b) noexcept { return a > b ? a : b; }
inline int32_t clampI32(int32_t v, int32_t lo, int32_t hi) noexcept {
    return v < lo ? lo : (v > hi ? hi : v);
}
inline int32_t roundHalfUp(float x) noexcept {
    return static_cast<int32_t>(floorf(x + 0.5f));
}

inline uint32_t packXY(int32_t x, int32_t y) noexcept {
    return (static_cast<uint32_t>(y) << 16) | static_cast<uint32_t>(x & 0xFFFF);
}
inline int32_t unpackX(uint32_t p) noexcept { return static_cast<int32_t>(p & 0xFFFFu); }
inline int32_t unpackY(uint32_t p) noexcept { return static_cast<int32_t>(p >> 16); }

inline bool isSupportedModelSize(int32_t s) noexcept {
    return s == 256 || s == 320;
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

// -----------------------------------------------------------------------------
// Lightweight Sleeping POSIX pthread Pool (Android arm64 & optional host test)
// Zero spin-wait: workers park in pthread_cond_wait immediately after each stage.
// -----------------------------------------------------------------------------

typedef void (*ParallelTaskFn)(void* ctx, int32_t itemIdx, int32_t workerId);

#if BUBBLE_USE_PTHREAD_POOL

static int32_t gRequestedThreadCount = 0;  // 0 = auto, 1 = single-thread, 2..4 = explicit

// Zero-C++-ABI (APP_STL := none safe) static POD sleeping pthread pool:
// avoids function-local static __cxa_guard_acquire/__cxa_guard_release and __cxa_atexit.
struct PoolWorkerArg {
    int32_t tid;
};

static pthread_mutex_t gPoolDispatchMu = PTHREAD_MUTEX_INITIALIZER;
static pthread_mutex_t gPoolMu = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t gPoolCvWork = PTHREAD_COND_INITIALIZER;
static pthread_cond_t gPoolCvDone = PTHREAD_COND_INITIALIZER;
static pthread_t gPoolThreads[kMaxPoolThreads - 1];
static PoolWorkerArg gPoolWorkerArgs[kMaxPoolThreads - 1];
static bool gPoolStarted[kMaxPoolThreads - 1] = {};
static int32_t gPoolHelpersStarted = 0;
static uint64_t gPoolGeneration = 0u;
static bool gPoolShutdown = false;
static ParallelTaskFn gPoolFn = nullptr;
static void* gPoolCtx = nullptr;
static int32_t gPoolTotalItems = 0;
static int32_t gPoolActiveThreads = 1;
static int32_t gPoolRemainingHelpers = 0;
static int32_t gPoolNextItem = 0;

static int32_t poolResolveEffectiveThreads() noexcept {
    const int32_t req = __atomic_load_n(&gRequestedThreadCount, __ATOMIC_RELAXED);
    if (req == 1) return 1;
    if (req >= 2) return minI32(kMaxPoolThreads, req);
    long cores = sysconf(_SC_NPROCESSORS_ONLN);
    if (cores < 1) cores = 2;
    const int32_t half = static_cast<int32_t>(cores / 2);
    return clampI32(half, 2, kMaxPoolThreads);
}

static void poolRunItems(ParallelTaskFn fn, void* ctx, int32_t totalItems, int32_t tid) noexcept {
    while (true) {
        const int32_t item = __atomic_fetch_add(&gPoolNextItem, 1, __ATOMIC_ACQ_REL);
        if (item >= totalItems) break;
        fn(ctx, item, tid);
    }
}

static void* poolWorkerEntry(void* rawArg) noexcept {
    const int32_t tid = static_cast<PoolWorkerArg*>(rawArg)->tid;
    uint64_t seenGen = 0u;
    pthread_mutex_lock(&gPoolMu);
    while (true) {
        while (!gPoolShutdown && gPoolGeneration == seenGen) {
            pthread_cond_wait(&gPoolCvWork, &gPoolMu);
        }
        if (gPoolShutdown) {
            pthread_mutex_unlock(&gPoolMu);
            return nullptr;
        }
        seenGen = gPoolGeneration;
        if (tid >= gPoolActiveThreads) {
            continue;
        }
        ParallelTaskFn localFn = gPoolFn;
        void* localCtx = gPoolCtx;
        const int32_t localTotal = gPoolTotalItems;
        pthread_mutex_unlock(&gPoolMu);

        poolRunItems(localFn, localCtx, localTotal, tid);

        pthread_mutex_lock(&gPoolMu);
        --gPoolRemainingHelpers;
        if (gPoolRemainingHelpers == 0) {
            pthread_cond_signal(&gPoolCvDone);
        }
    }
}

static void poolEnsureHelpersLocked(int32_t needHelpers) noexcept {
    while (gPoolHelpersStarted < needHelpers && gPoolHelpersStarted < (kMaxPoolThreads - 1)) {
        const int32_t idx = gPoolHelpersStarted;
        gPoolWorkerArgs[idx].tid = idx + 1;
        if (pthread_create(&gPoolThreads[idx], nullptr, &poolWorkerEntry, &gPoolWorkerArgs[idx]) != 0) {
            break;
        }
        gPoolStarted[idx] = true;
        ++gPoolHelpersStarted;
    }
}

__attribute__((destructor)) static void poolShutdownOnUnload() noexcept {
    pthread_mutex_lock(&gPoolMu);
    gPoolShutdown = true;
    pthread_cond_broadcast(&gPoolCvWork);
    pthread_mutex_unlock(&gPoolMu);
    for (int32_t i = 0; i < gPoolHelpersStarted; ++i) {
        if (gPoolStarted[i]) {
            pthread_join(gPoolThreads[i], nullptr);
            gPoolStarted[i] = false;
        }
    }
    gPoolHelpersStarted = 0;
}

static void parallelFor(int32_t totalItems, ParallelTaskFn fn, void* ctx) noexcept {
    if (totalItems <= 0 || !fn) return;
    const int32_t effThreads = poolResolveEffectiveThreads();
    if (effThreads <= 1 || totalItems <= 1) {
        for (int32_t i = 0; i < totalItems; ++i) {
            fn(ctx, i, 0);
        }
        return;
    }

    pthread_mutex_lock(&gPoolDispatchMu);
    const int32_t nThreads = minI32(effThreads, totalItems);
    const int32_t needHelpers = nThreads - 1;
    poolEnsureHelpersLocked(needHelpers);

    const int32_t actualHelpers = minI32(needHelpers, gPoolHelpersStarted);
    if (actualHelpers <= 0) {
        pthread_mutex_unlock(&gPoolDispatchMu);
        for (int32_t i = 0; i < totalItems; ++i) {
            fn(ctx, i, 0);
        }
        return;
    }

    pthread_mutex_lock(&gPoolMu);
    gPoolFn = fn;
    gPoolCtx = ctx;
    gPoolTotalItems = totalItems;
    gPoolActiveThreads = actualHelpers + 1;
    gPoolRemainingHelpers = actualHelpers;
    __atomic_store_n(&gPoolNextItem, 0, __ATOMIC_RELEASE);
    ++gPoolGeneration;
    pthread_cond_broadcast(&gPoolCvWork);
    pthread_mutex_unlock(&gPoolMu);

    // Caller thread executes as worker 0.
    poolRunItems(fn, ctx, totalItems, 0);

    pthread_mutex_lock(&gPoolMu);
    while (gPoolRemainingHelpers > 0) {
        pthread_cond_wait(&gPoolCvDone, &gPoolMu);
    }
    pthread_mutex_unlock(&gPoolMu);
    pthread_mutex_unlock(&gPoolDispatchMu);
}

#else

static inline void parallelFor(int32_t totalItems, ParallelTaskFn fn, void* ctx) noexcept {
    for (int32_t i = 0; i < totalItems; ++i) {
        fn(ctx, i, 0);
    }
}

#endif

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
#elif defined(__wasm_simd128__)
    const v128_t vv = wasm_f32x4_splat(val);
    size_t i = 0u;
    for (; i + 16u <= n; i += 16u) {
        wasm_v128_store(dst + i + 0u, vv);
        wasm_v128_store(dst + i + 4u, vv);
        wasm_v128_store(dst + i + 8u, vv);
        wasm_v128_store(dst + i + 12u, vv);
    }
    for (; i + 4u <= n; i += 4u) {
        wasm_v128_store(dst + i, vv);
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
// Strictly uses mul + add (NEVER FMA for Cortex-A9 & 3-backend 0-1 LSB parity).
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
#elif defined(__wasm_simd128__)
    const v128_t vw = wasm_f32x4_splat(weight);
    size_t i = 0u;
    for (; i + 16u <= n; i += 16u) {
        v128_t d0 = wasm_v128_load(dst + i + 0u);
        v128_t s0 = wasm_v128_load(src + i + 0u);
        v128_t d1 = wasm_v128_load(dst + i + 4u);
        v128_t s1 = wasm_v128_load(src + i + 4u);
        v128_t d2 = wasm_v128_load(dst + i + 8u);
        v128_t s2 = wasm_v128_load(src + i + 8u);
        v128_t d3 = wasm_v128_load(dst + i + 12u);
        v128_t s3 = wasm_v128_load(src + i + 12u);
        wasm_v128_store(dst + i + 0u, wasm_f32x4_add(d0, wasm_f32x4_mul(s0, vw)));
        wasm_v128_store(dst + i + 4u, wasm_f32x4_add(d1, wasm_f32x4_mul(s1, vw)));
        wasm_v128_store(dst + i + 8u, wasm_f32x4_add(d2, wasm_f32x4_mul(s2, vw)));
        wasm_v128_store(dst + i + 12u, wasm_f32x4_add(d3, wasm_f32x4_mul(s3, vw)));
    }
    for (; i + 4u <= n; i += 4u) {
        v128_t d0 = wasm_v128_load(dst + i);
        v128_t s0 = wasm_v128_load(src + i);
        wasm_v128_store(dst + i, wasm_f32x4_add(d0, wasm_f32x4_mul(s0, vw)));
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

// 4-output-channel simultaneous L1-tile multiply-accumulate:
//   acc0[k] += src[k] * w0; ...; acc3[k] += src[k] * w3
// Reads each input vector `src[k..k+3]` ONCE for 4 output channels (4x DRAM/L3 bandwidth cut).
inline void axpy4Tile(
    float* acc0,
    float* acc1,
    float* acc2,
    float* acc3,
    const float* src,
    size_t len,
    float w0,
    float w1,
    float w2,
    float w3) noexcept {
#if defined(__ARM_NEON) || defined(__aarch64__)
    const float32x4_t vw0 = vdupq_n_f32(w0);
    const float32x4_t vw1 = vdupq_n_f32(w1);
    const float32x4_t vw2 = vdupq_n_f32(w2);
    const float32x4_t vw3 = vdupq_n_f32(w3);
    size_t k = 0u;
    for (; k + 4u <= len; k += 4u) {
        const float32x4_t vs = vld1q_f32(src + k);
        vst1q_f32(acc0 + k, vaddq_f32(vld1q_f32(acc0 + k), vmulq_f32(vs, vw0)));
        vst1q_f32(acc1 + k, vaddq_f32(vld1q_f32(acc1 + k), vmulq_f32(vs, vw1)));
        vst1q_f32(acc2 + k, vaddq_f32(vld1q_f32(acc2 + k), vmulq_f32(vs, vw2)));
        vst1q_f32(acc3 + k, vaddq_f32(vld1q_f32(acc3 + k), vmulq_f32(vs, vw3)));
    }
    for (; k < len; ++k) {
        const float s = src[k];
        acc0[k] += s * w0;
        acc1[k] += s * w1;
        acc2[k] += s * w2;
        acc3[k] += s * w3;
    }
#elif defined(__wasm_simd128__)
    const v128_t vw0 = wasm_f32x4_splat(w0);
    const v128_t vw1 = wasm_f32x4_splat(w1);
    const v128_t vw2 = wasm_f32x4_splat(w2);
    const v128_t vw3 = wasm_f32x4_splat(w3);
    size_t k = 0u;
    for (; k + 4u <= len; k += 4u) {
        const v128_t vs = wasm_v128_load(src + k);
        wasm_v128_store(acc0 + k, wasm_f32x4_add(wasm_v128_load(acc0 + k), wasm_f32x4_mul(vs, vw0)));
        wasm_v128_store(acc1 + k, wasm_f32x4_add(wasm_v128_load(acc1 + k), wasm_f32x4_mul(vs, vw1)));
        wasm_v128_store(acc2 + k, wasm_f32x4_add(wasm_v128_load(acc2 + k), wasm_f32x4_mul(vs, vw2)));
        wasm_v128_store(acc3 + k, wasm_f32x4_add(wasm_v128_load(acc3 + k), wasm_f32x4_mul(vs, vw3)));
    }
    for (; k < len; ++k) {
        const float s = src[k];
        acc0[k] += s * w0;
        acc1[k] += s * w1;
        acc2[k] += s * w2;
        acc3[k] += s * w3;
    }
#else
    for (size_t k = 0u; k < len; ++k) {
        const float s = src[k];
        acc0[k] += s * w0;
        acc1[k] += s * w1;
        acc2[k] += s * w2;
        acc3[k] += s * w3;
    }
#endif
}

// Locked 2x bilinear upsampling formula:
//   src = clamp((dst + 0.5f) * 0.5f - 0.5f, 0.0f, float(H - 1))
static void bilinearUp2xPlane(
    const float* src,
    int32_t inH,
    int32_t inW,
    float* dst) noexcept {
    const int32_t outH = inH * 2;
    const int32_t outW = inW * 2;
    if (outW <= 0 || outH <= 0 || outW > kMaxModelInputSize) return;
    const float maxY = static_cast<float>(inH - 1);
    const float maxX = static_cast<float>(inW - 1);

    int32_t x0Tab[kMaxModelInputSize];
    int32_t x1Tab[kMaxModelInputSize];
    float wxTab[kMaxModelInputSize];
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
    const int32_t d = dilation > 1 ? dilation : 1;

    const float k00 = k3x3[0], k01 = k3x3[1], k02 = k3x3[2];
    const float k10 = k3x3[3], k11 = k3x3[4], k12 = k3x3[5];
    const float k20 = k3x3[6], k21 = k3x3[7], k22 = k3x3[8];

    if (stride == 1 && outH >= 2 * d + 1 && outW >= 2 * d + 4) {
        // Vectorized stride=1 path supporting ANY dilation >= 1 (d=1, 2, 4, 6).
        for (int32_t y = 0; y < outH; ++y) {
            float* outRow = dst + static_cast<size_t>(y) * static_cast<size_t>(outW);
            const bool hasTop = (y - d >= 0);
            const bool hasBot = (y + d < inH);
            const float* r0 = hasTop ? (src + static_cast<size_t>(y - d) * static_cast<size_t>(inW)) : nullptr;
            const float* r1 = src + static_cast<size_t>(y) * static_cast<size_t>(inW);
            const float* r2 = hasBot ? (src + static_cast<size_t>(y + d) * static_cast<size_t>(inW)) : nullptr;

            // Left border [0 .. d-1]
            for (int32_t x = 0; x < d; ++x) {
                float acc = bias;
                if (hasTop) acc += r0[x] * k01 + r0[x + d] * k02;
                acc += r1[x] * k11 + r1[x + d] * k12;
                if (hasBot) acc += r2[x] * k21 + r2[x + d] * k22;
                outRow[x] = siluScalar(acc);
            }

            if (hasTop && hasBot) {
                int32_t x = d;
                const int32_t xLimit = outW - d;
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

                for (; x + 4 <= xLimit; x += 4) {
                    float32x4_t acc = vb;
                    acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r0 + x - d), vk00));
                    acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r0 + x), vk01));
                    acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r0 + x + d), vk02));
                    acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r1 + x - d), vk10));
                    acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r1 + x), vk11));
                    acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r1 + x + d), vk12));
                    acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r2 + x - d), vk20));
                    acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r2 + x), vk21));
                    acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(r2 + x + d), vk22));
                    float tmp[4];
                    vst1q_f32(tmp, acc);
                    outRow[x + 0] = siluScalar(tmp[0]);
                    outRow[x + 1] = siluScalar(tmp[1]);
                    outRow[x + 2] = siluScalar(tmp[2]);
                    outRow[x + 3] = siluScalar(tmp[3]);
                }
#elif defined(__wasm_simd128__)
                const v128_t vb = wasm_f32x4_splat(bias);
                const v128_t vk00 = wasm_f32x4_splat(k00);
                const v128_t vk01 = wasm_f32x4_splat(k01);
                const v128_t vk02 = wasm_f32x4_splat(k02);
                const v128_t vk10 = wasm_f32x4_splat(k10);
                const v128_t vk11 = wasm_f32x4_splat(k11);
                const v128_t vk12 = wasm_f32x4_splat(k12);
                const v128_t vk20 = wasm_f32x4_splat(k20);
                const v128_t vk21 = wasm_f32x4_splat(k21);
                const v128_t vk22 = wasm_f32x4_splat(k22);

                for (; x + 4 <= xLimit; x += 4) {
                    v128_t acc = vb;
                    acc = wasm_f32x4_add(acc, wasm_f32x4_mul(wasm_v128_load(r0 + x - d), vk00));
                    acc = wasm_f32x4_add(acc, wasm_f32x4_mul(wasm_v128_load(r0 + x), vk01));
                    acc = wasm_f32x4_add(acc, wasm_f32x4_mul(wasm_v128_load(r0 + x + d), vk02));
                    acc = wasm_f32x4_add(acc, wasm_f32x4_mul(wasm_v128_load(r1 + x - d), vk10));
                    acc = wasm_f32x4_add(acc, wasm_f32x4_mul(wasm_v128_load(r1 + x), vk11));
                    acc = wasm_f32x4_add(acc, wasm_f32x4_mul(wasm_v128_load(r1 + x + d), vk12));
                    acc = wasm_f32x4_add(acc, wasm_f32x4_mul(wasm_v128_load(r2 + x - d), vk20));
                    acc = wasm_f32x4_add(acc, wasm_f32x4_mul(wasm_v128_load(r2 + x), vk21));
                    acc = wasm_f32x4_add(acc, wasm_f32x4_mul(wasm_v128_load(r2 + x + d), vk22));
                    float tmp[4];
                    wasm_v128_store(tmp, acc);
                    outRow[x + 0] = siluScalar(tmp[0]);
                    outRow[x + 1] = siluScalar(tmp[1]);
                    outRow[x + 2] = siluScalar(tmp[2]);
                    outRow[x + 3] = siluScalar(tmp[3]);
                }
#endif
                for (; x < xLimit; ++x) {
                    const float acc = bias +
                                      r0[x - d] * k00 + r0[x] * k01 + r0[x + d] * k02 +
                                      r1[x - d] * k10 + r1[x] * k11 + r1[x + d] * k12 +
                                      r2[x - d] * k20 + r2[x] * k21 + r2[x + d] * k22;
                    outRow[x] = siluScalar(acc);
                }
            } else {
                for (int32_t x = d; x < outW - d; ++x) {
                    float acc = bias;
                    if (hasTop) acc += r0[x - d] * k00 + r0[x] * k01 + r0[x + d] * k02;
                    acc += r1[x - d] * k10 + r1[x] * k11 + r1[x + d] * k12;
                    if (hasBot) acc += r2[x - d] * k20 + r2[x] * k21 + r2[x + d] * k22;
                    outRow[x] = siluScalar(acc);
                }
            }

            // Right border [outW - d .. outW - 1]
            for (int32_t x = outW - d; x < outW; ++x) {
                float acc = bias;
                if (hasTop) acc += r0[x - d] * k00 + r0[x] * k01;
                acc += r1[x - d] * k10 + r1[x] * k11;
                if (hasBot) acc += r2[x - d] * k20 + r2[x] * k21;
                outRow[x] = siluScalar(acc);
            }
        }
        return;
    }

    // General stride / dilation path (stride == 2 or tiny dimensions).
    // Strictly enforces zero padding whenever iy or ix falls outside [0, inH) x [0, inW).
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

// Stage 1 enc0_conv: Conv3x3(inC=4 -> outC, stride=1, pad=1) + bias + SiLU at H x W.
struct Enc0TaskCtx {
    const float* in4;
    const float* weights;
    const float* biases;
    float* out;
    int32_t H;
    int32_t W;
    const CancelProbe* cancel;
};

static void enc0Worker(void* rawCtx, int32_t oc, int32_t /*workerId*/) noexcept {
    Enc0TaskCtx* c = static_cast<Enc0TaskCtx*>(rawCtx);
    if (c->cancel->cancelled()) return;
    constexpr int32_t inC = 4;
    const int32_t H = c->H;
    const int32_t W = c->W;
    const size_t planeN = static_cast<size_t>(H) * static_cast<size_t>(W);
    float* dst = c->out + static_cast<size_t>(oc) * planeN;
    fillPlane(dst, planeN, c->biases[oc]);

    for (int32_t ic = 0; ic < inC; ++ic) {
        const float* src = c->in4 + static_cast<size_t>(ic) * planeN;
        const float* k = c->weights + (static_cast<size_t>(oc) * inC + static_cast<size_t>(ic)) * 9u;
        const float k00 = k[0], k01 = k[1], k02 = k[2];
        const float k10 = k[3], k11 = k[4], k12 = k[5];
        const float k20 = k[6], k21 = k[7], k22 = k[8];

        for (int32_t y = 0; y < H; ++y) {
            const bool hasTop = (y > 0);
            const bool hasBot = (y + 1 < H);
            const float* r0 = hasTop ? (src + static_cast<size_t>(y - 1) * static_cast<size_t>(W)) : nullptr;
            const float* r1 = src + static_cast<size_t>(y) * static_cast<size_t>(W);
            const float* r2 = hasBot ? (src + static_cast<size_t>(y + 1) * static_cast<size_t>(W)) : nullptr;
            float* outRow = dst + static_cast<size_t>(y) * static_cast<size_t>(W);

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
#elif defined(__wasm_simd128__)
                const v128_t vk00 = wasm_f32x4_splat(k00);
                const v128_t vk01 = wasm_f32x4_splat(k01);
                const v128_t vk02 = wasm_f32x4_splat(k02);
                const v128_t vk10 = wasm_f32x4_splat(k10);
                const v128_t vk11 = wasm_f32x4_splat(k11);
                const v128_t vk12 = wasm_f32x4_splat(k12);
                const v128_t vk20 = wasm_f32x4_splat(k20);
                const v128_t vk21 = wasm_f32x4_splat(k21);
                const v128_t vk22 = wasm_f32x4_splat(k22);
                for (; x + 4 <= W - 1; x += 4) {
                    v128_t acc = wasm_v128_load(outRow + x);
                    acc = wasm_f32x4_add(acc, wasm_f32x4_mul(wasm_v128_load(r0 + x - 1), vk00));
                    acc = wasm_f32x4_add(acc, wasm_f32x4_mul(wasm_v128_load(r0 + x + 0), vk01));
                    acc = wasm_f32x4_add(acc, wasm_f32x4_mul(wasm_v128_load(r0 + x + 1), vk02));
                    acc = wasm_f32x4_add(acc, wasm_f32x4_mul(wasm_v128_load(r1 + x - 1), vk10));
                    acc = wasm_f32x4_add(acc, wasm_f32x4_mul(wasm_v128_load(r1 + x + 0), vk11));
                    acc = wasm_f32x4_add(acc, wasm_f32x4_mul(wasm_v128_load(r1 + x + 1), vk12));
                    acc = wasm_f32x4_add(acc, wasm_f32x4_mul(wasm_v128_load(r2 + x - 1), vk20));
                    acc = wasm_f32x4_add(acc, wasm_f32x4_mul(wasm_v128_load(r2 + x + 0), vk21));
                    acc = wasm_f32x4_add(acc, wasm_f32x4_mul(wasm_v128_load(r2 + x + 1), vk22));
                    wasm_v128_store(outRow + x, acc);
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
                const int32_t x = W - 1;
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

static BubbleStatusC enc0Conv3x3Silu(
    const float* in4,
    int32_t outC,
    int32_t H,
    int32_t W,
    const float* weights,
    const float* biases,
    float* out,
    const CancelProbe& cancel) noexcept {
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
    Enc0TaskCtx ctx{in4, weights, biases, out, H, W, &cancel};
    parallelFor(outC, &enc0Worker, &ctx);
    return cancel.cancelled() ? BUBBLE_STATUS_CANCELED : BUBBLE_STATUS_OK;
}

// -----------------------------------------------------------------------------
// L1-Tiled 1x1 Pointwise Kernel (TILE = 128 pixels x 4-way output channel unroll)
// Supports single contiguous input OR 3-segment input (refineProj: up0 + s0 + rawX)
// and modes: 0 = SiLU(h), 1 = SiLU(x + h) residual, 2 = Sigmoid(h).
// -----------------------------------------------------------------------------

struct PwTiledCtx {
    const float* inSeg0;
    int32_t cSeg0;
    const float* inSeg1;
    int32_t cSeg1;
    const float* inSeg2;
    int32_t cSeg2;
    const float* residualX;  // non-null when mode == 1
    int32_t inC;
    int32_t outC;
    size_t planeN;
    const float* pwW;
    const float* pwB;
    float* out;
    int32_t mode;  // 0 = SiLU, 1 = Residual SiLU(x+h), 2 = Sigmoid
    const CancelProbe* cancel;
};

static inline const float* pwInputPlaneAt(const PwTiledCtx* c, int32_t ic) noexcept {
    if (ic < c->cSeg0) {
        return c->inSeg0 + static_cast<size_t>(ic) * c->planeN;
    }
    const int32_t ic1 = ic - c->cSeg0;
    if (ic1 < c->cSeg1) {
        return c->inSeg1 + static_cast<size_t>(ic1) * c->planeN;
    }
    return c->inSeg2 + static_cast<size_t>(ic1 - c->cSeg1) * c->planeN;
}

static void pwRunTileRangeForOcGroup(
    const PwTiledCtx* c,
    size_t tileStart,
    size_t tileLen,
    int32_t ocStart,
    int32_t ocEnd) noexcept {
    const int32_t inC = c->inC;
    const size_t planeN = c->planeN;
    const float* pwW = c->pwW;
    const float* pwB = c->pwB;
    float* out = c->out;
    const float* resX = c->residualX;
    const int32_t mode = c->mode;

    alignas(16) float acc0[kPwSpatialTile];
    alignas(16) float acc1[kPwSpatialTile];
    alignas(16) float acc2[kPwSpatialTile];
    alignas(16) float acc3[kPwSpatialTile];

    int32_t oc = ocStart;
    for (; oc + 4 <= ocEnd; oc += 4) {
        fillPlane(acc0, tileLen, pwB[oc + 0]);
        fillPlane(acc1, tileLen, pwB[oc + 1]);
        fillPlane(acc2, tileLen, pwB[oc + 2]);
        fillPlane(acc3, tileLen, pwB[oc + 3]);

        const float* wRow0 = pwW + static_cast<size_t>(oc + 0) * static_cast<size_t>(inC);
        const float* wRow1 = pwW + static_cast<size_t>(oc + 1) * static_cast<size_t>(inC);
        const float* wRow2 = pwW + static_cast<size_t>(oc + 2) * static_cast<size_t>(inC);
        const float* wRow3 = pwW + static_cast<size_t>(oc + 3) * static_cast<size_t>(inC);

        for (int32_t ic = 0; ic < inC; ++ic) {
            const float w0 = wRow0[ic];
            const float w1 = wRow1[ic];
            const float w2 = wRow2[ic];
            const float w3 = wRow3[ic];
            const float* src = pwInputPlaneAt(c, ic) + tileStart;
            axpy4Tile(acc0, acc1, acc2, acc3, src, tileLen, w0, w1, w2, w3);
        }

        float* dst0 = out + static_cast<size_t>(oc + 0) * planeN + tileStart;
        float* dst1 = out + static_cast<size_t>(oc + 1) * planeN + tileStart;
        float* dst2 = out + static_cast<size_t>(oc + 2) * planeN + tileStart;
        float* dst3 = out + static_cast<size_t>(oc + 3) * planeN + tileStart;

        if (mode == 1) {
            const float* x0 = resX + static_cast<size_t>(oc + 0) * planeN + tileStart;
            const float* x1 = resX + static_cast<size_t>(oc + 1) * planeN + tileStart;
            const float* x2 = resX + static_cast<size_t>(oc + 2) * planeN + tileStart;
            const float* x3 = resX + static_cast<size_t>(oc + 3) * planeN + tileStart;
            for (size_t k = 0u; k < tileLen; ++k) {
                dst0[k] = siluScalar(x0[k] + acc0[k]);
                dst1[k] = siluScalar(x1[k] + acc1[k]);
                dst2[k] = siluScalar(x2[k] + acc2[k]);
                dst3[k] = siluScalar(x3[k] + acc3[k]);
            }
        } else if (mode == 2) {
            for (size_t k = 0u; k < tileLen; ++k) {
                dst0[k] = sigmoidScalar(acc0[k]);
                dst1[k] = sigmoidScalar(acc1[k]);
                dst2[k] = sigmoidScalar(acc2[k]);
                dst3[k] = sigmoidScalar(acc3[k]);
            }
        } else {
            for (size_t k = 0u; k < tileLen; ++k) {
                dst0[k] = siluScalar(acc0[k]);
                dst1[k] = siluScalar(acc1[k]);
                dst2[k] = siluScalar(acc2[k]);
                dst3[k] = siluScalar(acc3[k]);
            }
        }
    }

    for (; oc < ocEnd; ++oc) {
        fillPlane(acc0, tileLen, pwB[oc]);
        const float* wRow = pwW + static_cast<size_t>(oc) * static_cast<size_t>(inC);
        for (int32_t ic = 0; ic < inC; ++ic) {
            const float wt = wRow[ic];
            if (wt != 0.0f) {
                axpyPlane(acc0, pwInputPlaneAt(c, ic) + tileStart, tileLen, wt);
            }
        }
        float* dst = out + static_cast<size_t>(oc) * planeN + tileStart;
        if (mode == 1) {
            const float* xPlane = resX + static_cast<size_t>(oc) * planeN + tileStart;
            for (size_t k = 0u; k < tileLen; ++k) {
                dst[k] = siluScalar(xPlane[k] + acc0[k]);
            }
        } else if (mode == 2) {
            for (size_t k = 0u; k < tileLen; ++k) {
                dst[k] = sigmoidScalar(acc0[k]);
            }
        } else {
            for (size_t k = 0u; k < tileLen; ++k) {
                dst[k] = siluScalar(acc0[k]);
            }
        }
    }
}

static void pwWorkerByTile(void* rawCtx, int32_t tileIdx, int32_t /*workerId*/) noexcept {
    const PwTiledCtx* c = static_cast<const PwTiledCtx*>(rawCtx);
    if (c->cancel->cancelled()) return;
    const size_t tileStart = static_cast<size_t>(tileIdx) * kPwSpatialTile;
    if (tileStart >= c->planeN) return;
    const size_t rem = c->planeN - tileStart;
    const size_t tileLen = rem < kPwSpatialTile ? rem : kPwSpatialTile;
    pwRunTileRangeForOcGroup(c, tileStart, tileLen, 0, c->outC);
}

static void pwWorkerByOcGroup(void* rawCtx, int32_t groupIdx, int32_t /*workerId*/) noexcept {
    const PwTiledCtx* c = static_cast<const PwTiledCtx*>(rawCtx);
    if (c->cancel->cancelled()) return;
    const int32_t ocStart = groupIdx * 4;
    if (ocStart >= c->outC) return;
    const int32_t ocEnd = minI32(c->outC, ocStart + 4);
    for (size_t tileStart = 0u; tileStart < c->planeN; tileStart += kPwSpatialTile) {
        const size_t rem = c->planeN - tileStart;
        const size_t tileLen = rem < kPwSpatialTile ? rem : kPwSpatialTile;
        pwRunTileRangeForOcGroup(c, tileStart, tileLen, ocStart, ocEnd);
    }
}

static BubbleStatusC runPwTiled(const PwTiledCtx& ctx) noexcept {
    if (ctx.cancel->cancelled()) return BUBBLE_STATUS_CANCELED;
    const int32_t numTiles = static_cast<int32_t>((ctx.planeN + kPwSpatialTile - 1u) / kPwSpatialTile);
    if (numTiles >= kMaxPoolThreads || ctx.outC < 8) {
        parallelFor(numTiles, &pwWorkerByTile, const_cast<PwTiledCtx*>(&ctx));
    } else {
        const int32_t numGroups = (ctx.outC + 3) / 4;
        parallelFor(numGroups, &pwWorkerByOcGroup, const_cast<PwTiledCtx*>(&ctx));
    }
    return ctx.cancel->cancelled() ? BUBBLE_STATUS_CANCELED : BUBBLE_STATUS_OK;
}

// DSResBlock(ch, dilation):
//   y = SiLU(DWConv3x3(x, s=1, p=dilation, d=dilation))  -> dwBuf[ch, h, w]
//   h = PWConv1x1_Linear(y)
//   out = SiLU(x + h)
struct DsResDwCtx {
    const float* x;
    int32_t h;
    int32_t w;
    int32_t dilation;
    const float* dwW;
    const float* dwB;
    float* dwBuf;
    const CancelProbe* cancel;
};

static void dsResDwWorker(void* rawCtx, int32_t ic, int32_t /*workerId*/) noexcept {
    DsResDwCtx* c = static_cast<DsResDwCtx*>(rawCtx);
    if (c->cancel->cancelled()) return;
    const size_t planeN = static_cast<size_t>(c->h) * static_cast<size_t>(c->w);
    dwConv3x3SiluPlane(
        c->x + static_cast<size_t>(ic) * planeN,
        c->h,
        c->w,
        1,
        c->dilation,
        c->dwW + static_cast<size_t>(ic) * 9u,
        c->dwB[ic],
        c->dwBuf + static_cast<size_t>(ic) * planeN);
}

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
    float* dwBuf,
    float* out,
    const CancelProbe& cancel) noexcept {
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
    const size_t planeN = static_cast<size_t>(h) * static_cast<size_t>(w);

    DsResDwCtx dwCtx{x, h, w, dilation, dwW, dwB, dwBuf, &cancel};
    parallelFor(ch, &dsResDwWorker, &dwCtx);
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    PwTiledCtx pwCtx{
        dwBuf, ch, nullptr, 0, nullptr, 0,
        x, ch, ch, planeN, pwW, pwB, out, 1, &cancel
    };
    return runPwTiled(pwCtx);
}

// Stage 9 refine_proj: PWConv1x1(cat(up2x(u1)[cU1], s0[cS0], rawX[4]) -> outC) + SiLU at S x S.
struct RefineUpCtx {
    const float* u1;
    int32_t halfS;
    float* upBuf;
    const CancelProbe* cancel;
};

static void refineUpWorker(void* rawCtx, int32_t ic, int32_t /*workerId*/) noexcept {
    RefineUpCtx* c = static_cast<RefineUpCtx*>(rawCtx);
    if (c->cancel->cancelled()) return;
    const size_t u1PlaneN = static_cast<size_t>(c->halfS) * static_cast<size_t>(c->halfS);
    const size_t fullPlaneN = static_cast<size_t>(c->halfS * 2) * static_cast<size_t>(c->halfS * 2);
    bilinearUp2xPlane(
        c->u1 + static_cast<size_t>(ic) * u1PlaneN,
        c->halfS,
        c->halfS,
        c->upBuf + static_cast<size_t>(ic) * fullPlaneN);
}

static BubbleStatusC refineProj1x1Silu(
    const float* u1,
    int32_t cU1,
    const float* s0,
    int32_t cS0,
    const float* rawX,
    int32_t outC,
    int32_t S,
    const float* pwW,
    const float* pwB,
    float* upBufScratch,
    float* out,
    const CancelProbe& cancel) noexcept {
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
    const int32_t halfS = S / 2;
    const size_t planeN = static_cast<size_t>(S) * static_cast<size_t>(S);

    RefineUpCtx upCtx{u1, halfS, upBufScratch, &cancel};
    parallelFor(cU1, &refineUpWorker, &upCtx);
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    PwTiledCtx pwCtx{
        upBufScratch, cU1, s0, cS0, rawX, 4,
        nullptr, cU1 + cS0 + 4, outC, planeN, pwW, pwB, out, 0, &cancel
    };
    return runPwTiled(pwCtx);
}

// DSConvBlock: DWConv3x3(cat(up2x?(inA), inB), s=stride) + SiLU -> L1-tiled PWConv1x1 + SiLU.
struct DsConvDwCtx {
    const float* inA;
    int32_t cA;
    int32_t aH;
    int32_t aW;
    bool upsampleA2x;
    const float* inB;
    int32_t inH;
    int32_t inW;
    int32_t stride;
    const float* dwW;
    const float* dwB;
    float* upPlaneSlots;
    size_t upSlotFloats;
    float* dwBuf;
    size_t outPlaneN;
    const CancelProbe* cancel;
};

static void dsConvDwWorker(void* rawCtx, int32_t ic, int32_t workerId) noexcept {
    DsConvDwCtx* c = static_cast<DsConvDwCtx*>(rawCtx);
    if (c->cancel->cancelled()) return;
    const size_t aPlaneN = static_cast<size_t>(c->aH) * static_cast<size_t>(c->aW);
    const size_t inPlaneN = static_cast<size_t>(c->inH) * static_cast<size_t>(c->inW);
    const float* srcPlane = nullptr;
    if (ic < c->cA) {
        const float* rawA = c->inA + static_cast<size_t>(ic) * aPlaneN;
        if (c->upsampleA2x) {
            float* slot = c->upPlaneSlots + static_cast<size_t>(workerId) * c->upSlotFloats;
            bilinearUp2xPlane(rawA, c->aH, c->aW, slot);
            srcPlane = slot;
        } else {
            srcPlane = rawA;
        }
    } else {
        srcPlane = c->inB + static_cast<size_t>(ic - c->cA) * inPlaneN;
    }

    dwConv3x3SiluPlane(
        srcPlane,
        c->inH,
        c->inW,
        c->stride,
        1,
        c->dwW + static_cast<size_t>(ic) * 9u,
        c->dwB[ic],
        c->dwBuf + static_cast<size_t>(ic) * c->outPlaneN);
}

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
    float* upPlaneSlots,
    float* dwBuf,
    float* out,
    const CancelProbe& cancel) noexcept {
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
    const int32_t inC = cA + cB;
    const int32_t inH = upsampleA2x ? (aH * 2) : aH;
    const int32_t inW = upsampleA2x ? (aW * 2) : aW;
    const int32_t outH = (stride == 2) ? (inH / 2) : inH;
    const int32_t outW = (stride == 2) ? (inW / 2) : inW;
    const size_t inPlaneN = static_cast<size_t>(inH) * static_cast<size_t>(inW);
    const size_t outPlaneN = static_cast<size_t>(outH) * static_cast<size_t>(outW);

    DsConvDwCtx dwCtx{
        inA, cA, aH, aW, upsampleA2x, inB, inH, inW, stride,
        dwW, dwB, upPlaneSlots, inPlaneN, dwBuf, outPlaneN, &cancel
    };
    parallelFor(inC, &dsConvDwWorker, &dwCtx);
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    PwTiledCtx pwCtx{
        dwBuf, inC, nullptr, 0, nullptr, 0,
        nullptr, inC, outC, outPlaneN, pwW, pwB, out, 0, &cancel
    };
    return runPwTiled(pwCtx);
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
    const double inv = static_cast<double>(static_cast<float>(1.0 / static_cast<double>(win)));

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

    constexpr int32_t kColTile = 16;
    const int32_t padH = height + 2 * r;
    for (int32_t x0 = 0; x0 < width; x0 += kColTile) {
        if ((x0 & 63) == 0 && cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
        const int32_t cols = minI32(kColTile, width - x0);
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

// Generic 4-connected BFS flood fill over S x S binary mask (packed XY, zero integer division).
static int32_t floodFill4Sq(
    const uint8_t* mask,
    int32_t size,
    int32_t seedX,
    int32_t seedY,
    uint8_t* outRegion,
    uint32_t* queueBuf,
    int32_t* outTouchesBorders) noexcept {
    const size_t planeN = static_cast<size_t>(size) * static_cast<size_t>(size);
    memset(outRegion, 0, planeN);
    if (seedX < 0 || seedX >= size || seedY < 0 || seedY >= size) {
        if (outTouchesBorders) *outTouchesBorders = 0;
        return 0;
    }
    const size_t w = static_cast<size_t>(size);
    const size_t startIdx = static_cast<size_t>(seedY) * w + static_cast<size_t>(seedX);
    if (mask[startIdx] == 0u) {
        if (outTouchesBorders) *outTouchesBorders = 0;
        return 0;
    }

    int32_t head = 0;
    int32_t tail = 0;
    queueBuf[tail++] = packXY(seedX, seedY);
    outRegion[startIdx] = 1u;

    int32_t area = 0;
    uint8_t edgeMask = 0u;
    const int32_t last = size - 1;
    while (head < tail) {
        const uint32_t packed = queueBuf[head++];
        const int32_t cx = unpackX(packed);
        const int32_t cy = unpackY(packed);
        const size_t cur = static_cast<size_t>(cy) * w + static_cast<size_t>(cx);
        ++area;
        if (cx == 0) edgeMask |= 1u;
        if (cx == last) edgeMask |= 2u;
        if (cy == 0) edgeMask |= 4u;
        if (cy == last) edgeMask |= 8u;

        if (cx > 0 && mask[cur - 1u] && !outRegion[cur - 1u]) {
            outRegion[cur - 1u] = 1u;
            queueBuf[tail++] = packXY(cx - 1, cy);
        }
        if (cx < last && mask[cur + 1u] && !outRegion[cur + 1u]) {
            outRegion[cur + 1u] = 1u;
            queueBuf[tail++] = packXY(cx + 1, cy);
        }
        if (cy > 0 && mask[cur - w] && !outRegion[cur - w]) {
            outRegion[cur - w] = 1u;
            queueBuf[tail++] = packXY(cx, cy - 1);
        }
        if (cy < last && mask[cur + w] && !outRegion[cur + w]) {
            outRegion[cur + w] = 1u;
            queueBuf[tail++] = packXY(cx, cy + 1);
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

// Generic 8-connected BFS flood fill over S x S binary mask (R7: preserves 45-deg narrow necks).
static int32_t floodFill8Sq(
    const uint8_t* mask,
    int32_t size,
    int32_t seedX,
    int32_t seedY,
    uint8_t* outRegion,
    uint32_t* queueBuf) noexcept {
    const size_t planeN = static_cast<size_t>(size) * static_cast<size_t>(size);
    memset(outRegion, 0, planeN);
    if (seedX < 0 || seedX >= size || seedY < 0 || seedY >= size) {
        return 0;
    }
    const size_t w = static_cast<size_t>(size);
    const size_t startIdx = static_cast<size_t>(seedY) * w + static_cast<size_t>(seedX);
    if (mask[startIdx] == 0u) return 0;

    int32_t head = 0;
    int32_t tail = 0;
    queueBuf[tail++] = packXY(seedX, seedY);
    outRegion[startIdx] = 1u;
    const int32_t last = size - 1;
    int32_t area = 0;

    while (head < tail) {
        const uint32_t packed = queueBuf[head++];
        const int32_t cx = unpackX(packed);
        const int32_t cy = unpackY(packed);
        ++area;

        const int32_t ny0 = cy > 0 ? cy - 1 : 0;
        const int32_t ny1 = cy < last ? cy + 1 : last;
        const int32_t nx0 = cx > 0 ? cx - 1 : 0;
        const int32_t nx1 = cx < last ? cx + 1 : last;
        for (int32_t ny = ny0; ny <= ny1; ++ny) {
            const size_t rowOff = static_cast<size_t>(ny) * w;
            for (int32_t nx = nx0; nx <= nx1; ++nx) {
                const size_t ni = rowOff + static_cast<size_t>(nx);
                if (mask[ni] && !outRegion[ni]) {
                    outRegion[ni] = 1u;
                    queueBuf[tail++] = packXY(nx, ny);
                }
            }
        }
    }
    return area;
}

static bool findNearestMaskPixelSq(
    const uint8_t* mask,
    int32_t size,
    int32_t cx,
    int32_t cy,
    int32_t maxRadius,
    int32_t* outX,
    int32_t* outY) noexcept {
    const int32_t last = size - 1;
    cx = clampI32(cx, 0, last);
    cy = clampI32(cy, 0, last);
    const size_t w = static_cast<size_t>(size);
    if (mask[static_cast<size_t>(cy) * w + static_cast<size_t>(cx)]) {
        *outX = cx;
        *outY = cy;
        return true;
    }
    for (int32_t rad = 1; rad <= maxRadius; ++rad) {
        const int32_t y0 = maxI32(0, cy - rad);
        const int32_t y1 = minI32(last, cy + rad);
        const int32_t x0 = maxI32(0, cx - rad);
        const int32_t x1 = minI32(last, cx + rad);
        int32_t bestD2 = INT32_MAX;
        int32_t bx = -1;
        int32_t by = -1;
        for (int32_t y = y0; y <= y1; ++y) {
            const size_t rowOff = static_cast<size_t>(y) * w;
            for (int32_t x = x0; x <= x1; ++x) {
                if (y != y0 && y != y1 && x != x0 && x != x1) continue;
                if (mask[rowOff + static_cast<size_t>(x)]) {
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
static void fillHolesSq(
    const uint8_t* region,
    int32_t size,
    uint8_t* outFilled,
    uint8_t* exteriorVisited,
    uint32_t* queueBuf) noexcept {
    const size_t w = static_cast<size_t>(size);
    const size_t planeN = w * w;
    memset(exteriorVisited, 0, planeN);
    int32_t head = 0;
    int32_t tail = 0;
    const int32_t last = size - 1;

    auto pushBorder = [&](int32_t x, int32_t y) noexcept {
        const size_t idx = static_cast<size_t>(y) * w + static_cast<size_t>(x);
        if (!region[idx] && !exteriorVisited[idx]) {
            exteriorVisited[idx] = 1u;
            queueBuf[tail++] = packXY(x, y);
        }
    };

    for (int32_t x = 0; x < size; ++x) {
        pushBorder(x, 0);
        pushBorder(x, last);
    }
    for (int32_t y = 1; y < last; ++y) {
        pushBorder(0, y);
        pushBorder(last, y);
    }

    while (head < tail) {
        const uint32_t packed = queueBuf[head++];
        const int32_t cx = unpackX(packed);
        const int32_t cy = unpackY(packed);
        const size_t cur = static_cast<size_t>(cy) * w + static_cast<size_t>(cx);
        if (cx > 0 && !region[cur - 1u] && !exteriorVisited[cur - 1u]) {
            exteriorVisited[cur - 1u] = 1u;
            queueBuf[tail++] = packXY(cx - 1, cy);
        }
        if (cx < last && !region[cur + 1u] && !exteriorVisited[cur + 1u]) {
            exteriorVisited[cur + 1u] = 1u;
            queueBuf[tail++] = packXY(cx + 1, cy);
        }
        if (cy > 0 && !region[cur - w] && !exteriorVisited[cur - w]) {
            exteriorVisited[cur - w] = 1u;
            queueBuf[tail++] = packXY(cx, cy - 1);
        }
        if (cy < last && !region[cur + w] && !exteriorVisited[cur + w]) {
            exteriorVisited[cur + w] = 1u;
            queueBuf[tail++] = packXY(cx, cy + 1);
        }
    }

    for (size_t i = 0u; i < planeN; ++i) {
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

    for (int32_t y = 0; y < kInputSize256; ++y) {
        const float dy = fabsf(static_cast<float>(y) - cy) - innerH;
        const float qy = dy > 0.0f ? dy : 0.0f;
        float* row = outProb256 + static_cast<size_t>(y) * kInputSize256;
        for (int32_t x = 0; x < kInputSize256; ++x) {
            const float dx = fabsf(static_cast<float>(x) - cx) - innerW;
            const float qx = dx > 0.0f ? dx : 0.0f;
            const float outside = sqrtf(qx * qx + qy * qy);
            const float inside = (dx > dy ? dx : dy);
            const float signedDist = outside + (inside < 0.0f ? inside : 0.0f) - cornerR;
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

static bool computeArenaRequirements(
    uint32_t inputSize,
    uint16_t c0,
    uint16_t c1,
    uint16_t c2,
    uint16_t c3,
    uint16_t cb,
    uint16_t cr,
    size_t* outSkip,
    size_t* outWorkA,
    size_t* outWorkB,
    size_t* outUp,
    size_t* outDw) noexcept {
    if (!isSupportedModelSize(static_cast<int32_t>(inputSize))) return false;
    const size_t s0 = static_cast<size_t>(inputSize);
    const size_t s1 = s0 >> 1;
    const size_t s2 = s0 >> 2;
    const size_t s3 = s0 >> 3;
    const size_t s4 = s0 >> 4;
    const size_t p0 = s0 * s0;
    const size_t p1 = s1 * s1;
    const size_t p2 = s2 * s2;
    const size_t p3 = s3 * s3;
    const size_t p4 = s4 * s4;

    const size_t skipEnc =
        static_cast<size_t>(c0) * p0 +
        static_cast<size_t>(c1) * p1 +
        static_cast<size_t>(c2) * p2 +
        static_cast<size_t>(c3) * p3;
    const size_t needSkip = maxSize(skipEnc, static_cast<size_t>(cr) * p0);

    size_t needWorkA = static_cast<size_t>(c0) * p0;
    needWorkA = maxSize(needWorkA, static_cast<size_t>(c1) * p1);
    needWorkA = maxSize(needWorkA, static_cast<size_t>(c2) * p2);
    needWorkA = maxSize(needWorkA, static_cast<size_t>(c3) * p3);
    needWorkA = maxSize(needWorkA, static_cast<size_t>(cb) * p4);
    needWorkA = maxSize(needWorkA, static_cast<size_t>(cr) * p0);

    size_t needWorkB = static_cast<size_t>(c1) * p1;
    needWorkB = maxSize(needWorkB, static_cast<size_t>(c2) * p2);
    needWorkB = maxSize(needWorkB, static_cast<size_t>(c3) * p3);
    needWorkB = maxSize(needWorkB, static_cast<size_t>(cb) * p4);

    // upPlane needs >= p0 (note: 4 * (S/2)*(S/2) == S*S == p0, so 4 threads fit inside p0!).
    const size_t needUp = maxSize(p0, static_cast<size_t>(kMaxPoolThreads) * p1);

    // dwPlane stores intermediate depthwise planes or upsampled u1 for refineProj.
    size_t needDw = static_cast<size_t>(c0) * p0;
    needDw = maxSize(needDw, static_cast<size_t>(c1) * p0);
    needDw = maxSize(needDw, static_cast<size_t>(cr) * p0);
    needDw = maxSize(needDw, static_cast<size_t>(c2 + c1) * p1);
    needDw = maxSize(needDw, static_cast<size_t>(c3 + c2) * p2);
    needDw = maxSize(needDw, static_cast<size_t>(cb + c3) * p3);
    needDw = maxSize(needDw, static_cast<size_t>(cb) * p4);

    *outSkip = needSkip;
    *outWorkA = needWorkA;
    *outWorkB = needWorkB;
    *outUp = needUp;
    *outDw = needDw;
    return true;
}

static BubbleStatusC arenaEnsureCapacities(
    BubbleMicroUNetArenaC* arena,
    size_t needSkip,
    size_t needWorkA,
    size_t needWorkB,
    size_t needUp,
    size_t needDw) noexcept {
    if (!arena) return BUBBLE_STATUS_INVALID_ARG;
    if (arena->allocated &&
        arena->bufSkip && arena->workA && arena->workB && arena->upPlane && arena->dwPlane &&
        arena->skipCap >= needSkip &&
        arena->workACap >= needWorkA &&
        arena->workBCap >= needWorkB &&
        arena->upCap >= needUp &&
        arena->dwCap >= needDw) {
        return BUBBLE_STATUS_OK;
    }
    bubbleMicroUNetArenaFree(arena);

    size_t skipBytes = 0u, workABytes = 0u, workBBytes = 0u, upBytes = 0u, dwBytes = 0u;
    if (mulOverflowSize(needSkip, sizeof(float), &skipBytes) ||
        mulOverflowSize(needWorkA, sizeof(float), &workABytes) ||
        mulOverflowSize(needWorkB, sizeof(float), &workBBytes) ||
        mulOverflowSize(needUp, sizeof(float), &upBytes) ||
        mulOverflowSize(needDw, sizeof(float), &dwBytes)) {
        return BUBBLE_STATUS_OOM;
    }

    arena->bufSkip = static_cast<float*>(malloc(skipBytes));
    arena->workA = static_cast<float*>(malloc(workABytes));
    arena->workB = static_cast<float*>(malloc(workBBytes));
    arena->upPlane = static_cast<float*>(malloc(upBytes));
    arena->dwPlane = static_cast<float*>(malloc(dwBytes));
    if (!arena->bufSkip || !arena->workA || !arena->workB ||
        !arena->upPlane || !arena->dwPlane) {
        bubbleMicroUNetArenaFree(arena);
        return BUBBLE_STATUS_OOM;
    }
    arena->skipCap = needSkip;
    arena->workACap = needWorkA;
    arena->workBCap = needWorkB;
    arena->upCap = needUp;
    arena->dwCap = needDw;
    arena->allocated = 1u;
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
            uint32_t e = 113u;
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
    size_t* outFileBytes) {
    const uint16_t chs[6] = {c0, c1, c2, c3, cb, cr};
    for (int i = 0; i < 6; ++i) {
        if (chs[i] == 0u || (chs[i] & 1u) != 0u || chs[i] > 1024u) {
            return BUBBLE_STATUS_INVALID_ARG;
        }
    }
    if (nBot != 3u && nBot != 4u) return BUBBLE_STATUS_INVALID_ARG;
    if (outChannels != 1u && outChannels != 2u) return BUBBLE_STATUS_INVALID_ARG;

    auto dsConvWB = [](uint64_t ic, uint64_t oc, uint64_t& w, uint64_t& b) noexcept {
        w += ic * (9u + oc);
        b += ic + oc;
    };
    auto dsResWB = [](uint64_t ch, uint64_t& w, uint64_t& b) noexcept {
        w += ch * (9u + ch);
        b += 2u * ch;
    };

    uint64_t w = 4u * static_cast<uint64_t>(c0) * 9u;
    uint64_t b = static_cast<uint64_t>(c0);
    dsResWB(c0, w, b);

    dsConvWB(c0, c1, w, b);
    dsResWB(c1, w, b);
    dsConvWB(c1, c2, w, b);
    dsResWB(c2, w, b);
    dsConvWB(c2, c3, w, b);
    dsResWB(c3, w, b);

    dsConvWB(c3, cb, w, b);
    for (uint16_t k = 0u; k < nBot; ++k) {
        dsResWB(cb, w, b);
    }

    dsConvWB(static_cast<uint64_t>(cb) + c3, c3, w, b);
    dsConvWB(static_cast<uint64_t>(c3) + c2, c2, w, b);
    dsConvWB(static_cast<uint64_t>(c2) + c1, c1, w, b);

    w += (static_cast<uint64_t>(c1) + c0 + 4u) * static_cast<uint64_t>(cr);
    b += static_cast<uint64_t>(cr);
    dsResWB(cr, w, b);
    dsResWB(cr, w, b);

    w += static_cast<uint64_t>(cr) * static_cast<uint64_t>(outChannels);
    b += static_cast<uint64_t>(outChannels);

    const uint64_t fileBytes = 64u + w * 2u + b * 4u;
    if (w > 0xFFFFFFFFu || b > 0xFFFFFFFFu || fileBytes > static_cast<uint64_t>(SIZE_MAX)) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    if (outWeightCount) *outWeightCount = static_cast<uint32_t>(w);
    if (outBiasCount) *outBiasCount = static_cast<uint32_t>(b);
    if (outFileBytes) *outFileBytes = static_cast<size_t>(fileBytes);
    return BUBBLE_STATUS_OK;
}

void bubbleMicroUNetSetThreadCount(int32_t numThreads) {
#if BUBBLE_USE_PTHREAD_POOL
    const int32_t clamped = (numThreads <= 0) ? 0 : clampI32(numThreads, 1, kMaxPoolThreads);
    __atomic_store_n(&gRequestedThreadCount, clamped, __ATOMIC_RELAXED);
#else
    (void)numThreads;
#endif
}

void bubbleMicroUNetModelInit(BubbleMicroUNetModelC* model) {
    if (!model) return;
    memset(model, 0, sizeof(*model));
}

void bubbleMicroUNetModelFree(BubbleMicroUNetModelC* model) {
    if (!model) return;
    free(model->weights);
    free(model->biases);
    memset(model, 0, sizeof(*model));
}

BubbleStatusC bubbleMicroUNetModelLoad(
    BubbleMicroUNetModelC* model,
    const uint8_t* data,
    size_t sizeBytes) {
    if (!model || !data || sizeBytes < BUBBLE_MABM_HEADER_BYTES) {
        if (model) bubbleMicroUNetModelFree(model);
        return BUBBLE_STATUS_INVALID_ARG;
    }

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

    if (version != BUBBLE_MABM_VERSION) {
        bubbleMicroUNetModelFree(model);
        return BUBBLE_STATUS_INVALID_ARG;
    }

    uint16_t c0 = 0u, c1 = 0u, c2 = 0u, c3 = 0u, cb = 0u, nBot = 0u, cr = 0u, outChannels = 0u;
    uint8_t botDilations[4] = {0u, 0u, 0u, 0u};
    uint8_t refineDilation2 = 1u;
    size_t expectedFileBytes = 0u;

    if (archId == BUBBLE_MABM_ARCH_ID) {
        if (inputSize != BUBBLE_MABM_INPUT_SIZE ||
            weightCount != BUBBLE_MABM_WEIGHT_COUNT ||
            biasCount != BUBBLE_MABM_BIAS_COUNT ||
            sizeBytes != BUBBLE_MABM_FILE_BYTES) {
            bubbleMicroUNetModelFree(model);
            return BUBBLE_STATUS_INVALID_ARG;
        }
        c0 = 16u;
        c1 = 24u;
        c2 = 48u;
        c3 = 96u;
        cb = 128u;
        nBot = 2u;
        cr = 24u;
        outChannels = 1u;
        botDilations[0] = 2u;
        botDilations[1] = 4u;
        refineDilation2 = 1u;
        expectedFileBytes = BUBBLE_MABM_FILE_BYTES;
    } else if (archId == BUBBLE_MABM_ARCH_V3_ID) {
        if (!isSupportedModelSize(static_cast<int32_t>(inputSize)) || (inputSize & 15u) != 0u) {
            bubbleMicroUNetModelFree(model);
            return BUBBLE_STATUS_INVALID_ARG;
        }
        c0 = readU16LE(data + 28);
        c1 = readU16LE(data + 30);
        c2 = readU16LE(data + 32);
        c3 = readU16LE(data + 34);
        cb = readU16LE(data + 36);
        nBot = readU16LE(data + 38);
        cr = readU16LE(data + 40);
        outChannels = readU16LE(data + 42);

        // Reserved bytes [44..63] MUST be strictly all zero.
        for (size_t i = 44u; i < BUBBLE_MABM_HEADER_BYTES; ++i) {
            if (data[i] != 0u) {
                bubbleMicroUNetModelFree(model);
                return BUBBLE_STATUS_INVALID_ARG;
            }
        }

        uint32_t expW = 0u;
        uint32_t expB = 0u;
        if (bubbleComputeArch3ParamCounts(c0, c1, c2, c3, cb, nBot, cr, outChannels,
                                          &expW, &expB, &expectedFileBytes) != BUBBLE_STATUS_OK) {
            bubbleMicroUNetModelFree(model);
            return BUBBLE_STATUS_INVALID_ARG;
        }
        if (weightCount != expW || biasCount != expB || sizeBytes != expectedFileBytes) {
            bubbleMicroUNetModelFree(model);
            return BUBBLE_STATUS_INVALID_ARG;
        }
        if (nBot == 3u) {
            botDilations[0] = 2u;
            botDilations[1] = 4u;
            botDilations[2] = 6u;
        } else {
            botDilations[0] = 1u;
            botDilations[1] = 2u;
            botDilations[2] = 4u;
            botDilations[3] = 6u;
        }
        refineDilation2 = 2u;
    } else {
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
    model->archId = archId;
    model->inputSize = inputSize;
    model->c0 = c0;
    model->c1 = c1;
    model->c2 = c2;
    model->c3 = c3;
    model->cb = cb;
    model->nBot = nBot;
    model->cr = cr;
    model->outChannels = outChannels;
    model->weightCount = weightCount;
    model->biasCount = biasCount;
    model->botDilations[0] = botDilations[0];
    model->botDilations[1] = botDilations[1];
    model->botDilations[2] = botDilations[2];
    model->botDilations[3] = botDilations[3];
    model->refineDilation2 = refineDilation2;
    model->loaded = 1u;
    return BUBBLE_STATUS_OK;
}

void bubbleMicroUNetArenaInit(BubbleMicroUNetArenaC* arena) {
    if (!arena) return;
    memset(arena, 0, sizeof(*arena));
}

void bubbleMicroUNetArenaFree(BubbleMicroUNetArenaC* arena) {
    if (!arena) return;
    free(arena->bufSkip);
    free(arena->workA);
    free(arena->workB);
    free(arena->upPlane);
    free(arena->dwPlane);
    memset(arena, 0, sizeof(*arena));
}

BubbleStatusC bubbleMicroUNetArenaEnsure(BubbleMicroUNetArenaC* arena) {
    size_t needSkip = 0u, needWorkA = 0u, needWorkB = 0u, needUp = 0u, needDw = 0u;
    if (!computeArenaRequirements(256u, 16u, 24u, 48u, 96u, 128u, 24u,
                                  &needSkip, &needWorkA, &needWorkB, &needUp, &needDw)) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    return arenaEnsureCapacities(arena, needSkip, needWorkA, needWorkB, needUp, needDw);
}

BubbleStatusC bubbleMicroUNetArenaEnsureForModel(
    BubbleMicroUNetArenaC* arena,
    const BubbleMicroUNetModelC* model) {
    if (!arena || !model || !model->loaded) return BUBBLE_STATUS_INVALID_ARG;
    size_t needSkip = 0u, needWorkA = 0u, needWorkB = 0u, needUp = 0u, needDw = 0u;
    if (!computeArenaRequirements(model->inputSize, model->c0, model->c1, model->c2,
                                  model->c3, model->cb, model->cr,
                                  &needSkip, &needWorkA, &needWorkB, &needUp, &needDw)) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    return arenaEnsureCapacities(arena, needSkip, needWorkA, needWorkB, needUp, needDw);
}

BubbleStatusC bubbleBuildMicroUNetInputRgba(
    const uint8_t* rgba,
    int32_t strideBytes,
    int32_t size,
    float tapX,
    float tapY,
    uint8_t invertLuma,
    float* outInput4xSxS) {
    if (!rgba || !outInput4xSxS || !isSupportedModelSize(size) || strideBytes < size * 4) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    const float halfS = 0.5f * static_cast<float>(size);
    if (!isfinite(tapX) || !isfinite(tapY)) {
        tapX = halfS;
        tapY = halfS;
    }

    const size_t w = static_cast<size_t>(size);
    const size_t planeN = w * w;
    const float sRatio = static_cast<float>(size) * (1.0f / 256.0f);
    const float sRatio2 = sRatio * sRatio;
    const int32_t last = size - 1;

    float* chR = outInput4xSxS + 0u * planeN;
    float* chG = outInput4xSxS + 1u * planeN;
    float* chB = outInput4xSxS + 2u * planeN;
    float* chT = outInput4xSxS + 3u * planeN;

    const float inv255 = 1.0f / 255.0f;

    OwnedPodBuf<uint8_t> whiteBuf;
    OwnedPodBuf<uint8_t> whiteCoreBuf;
    OwnedPodBuf<uint8_t> compCoreBuf;
    OwnedPodBuf<uint8_t> cavHintBuf;
    OwnedPodBuf<uint32_t> queueBuf;
    const bool hasCavityBufs =
        whiteBuf.alloc(planeN) &&
        whiteCoreBuf.alloc(planeN) &&
        compCoreBuf.allocZeroed(planeN) &&
        cavHintBuf.alloc(planeN) &&
        queueBuf.alloc(planeN);

    uint8_t* white = hasCavityBufs ? whiteBuf.data() : nullptr;

    // 1. Composite premultiplied RGBA onto white paper, apply optional invertLuma, emit planar RGB [0..1].
    // 2. Integer luma = (54*r + 183*g + 19*b + 128) >> 8, white = (luma >= 192).
    for (int32_t y = 0; y < size; ++y) {
        const uint8_t* row = rgba + static_cast<size_t>(y) * static_cast<size_t>(strideBytes);
        const size_t rowOff = static_cast<size_t>(y) * w;

        for (int32_t x = 0; x < size; ++x) {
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
    float cxEff = tapX;
    float cyEff = tapY;
    uint8_t* cavHint = nullptr;

    const int32_t seedR = roundHalfUp(12.0f * sRatio);
    const int32_t minValidArea = roundHalfUp(48.0f * sRatio2);
    const int32_t maxValidArea = roundHalfUp(44000.0f * sRatio2);
    const int32_t maxEnclosedArea = roundHalfUp(1024.0f * sRatio2);
    const int32_t maxEnclosedDim = roundHalfUp(56.0f * sRatio);
    const int32_t minParentArea = roundHalfUp(96.0f * sRatio2);
    const int32_t escapePad = roundHalfUp(5.0f * sRatio);
    const int32_t dilR = roundHalfUp(2.0f * sRatio);

    if (hasCavityBufs) {
        // 3. 1px 4-neighbor pre-erosion on interior [1..S-2] to seal 45-deg AA black-line seams;
        //    outer 1px border ring preserves white[].
        uint8_t* whiteCore = whiteCoreBuf.data();
        memcpy(whiteCore, white, w);
        memcpy(whiteCore + static_cast<size_t>(last) * w, white + static_cast<size_t>(last) * w, w);
        for (int32_t y = 1; y < last; ++y) {
            const size_t rowOff = static_cast<size_t>(y) * w;
            whiteCore[rowOff] = white[rowOff];
            whiteCore[rowOff + static_cast<size_t>(last)] = white[rowOff + static_cast<size_t>(last)];
            for (int32_t x = 1; x < last; ++x) {
                const size_t idx = rowOff + static_cast<size_t>(x);
                whiteCore[idx] =
                    (white[idx] && white[idx - 1u] && white[idx + 1u] &&
                     white[idx - w] && white[idx + w])
                        ? 1u
                        : 0u;
            }
        }

        // 4. Seed localization (strictly smallest d2 in row-major [-seedR..+seedR]).
        const int32_t itx = clampI32(roundHalfUp(tapX), 0, last);
        const int32_t ity = clampI32(roundHalfUp(tapY), 0, last);
        bool found = false;
        int32_t sx = itx;
        int32_t sy = ity;
        if (whiteCore[static_cast<size_t>(ity) * w + static_cast<size_t>(itx)] == 1u) {
            found = true;
        } else {
            const int32_t py0 = maxI32(0, ity - seedR);
            const int32_t py1 = minI32(last, ity + seedR);
            const int32_t px0 = maxI32(0, itx - seedR);
            const int32_t px1 = minI32(last, itx + seedR);
            int32_t bestD2 = INT32_MAX;
            for (int32_t py = py0; py <= py1; ++py) {
                const size_t rowOff = static_cast<size_t>(py) * w;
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
            uint32_t* q = queueBuf.data();

            auto runBfs8Stats = [&](int32_t seedX, int32_t seedY, uint8_t* markBuf,
                                    int32_t* outArea, int32_t* outMinX, int32_t* outMaxX,
                                    int32_t* outMinY, int32_t* outMaxY,
                                    int64_t* outSumX, int64_t* outSumY) noexcept {
                int32_t head = 0;
                int32_t tail = 0;
                const size_t sIdx = static_cast<size_t>(seedY) * w + static_cast<size_t>(seedX);
                markBuf[sIdx] = 1u;
                q[tail++] = packXY(seedX, seedY);

                int32_t area = 0;
                int32_t bMinX = last, bMaxX = 0, bMinY = last, bMaxY = 0;
                int64_t sX = 0, sY = 0;
                while (head < tail) {
                    const uint32_t packed = q[head++];
                    const int32_t cx = unpackX(packed);
                    const int32_t cy = unpackY(packed);
                    ++area;
                    if (cx < bMinX) bMinX = cx;
                    if (cx > bMaxX) bMaxX = cx;
                    if (cy < bMinY) bMinY = cy;
                    if (cy > bMaxY) bMaxY = cy;
                    sX += static_cast<int64_t>(cx);
                    sY += static_cast<int64_t>(cy);

                    const int32_t ny0 = cy > 0 ? cy - 1 : 0;
                    const int32_t ny1 = cy < last ? cy + 1 : last;
                    const int32_t nx0 = cx > 0 ? cx - 1 : 0;
                    const int32_t nx1 = cx < last ? cx + 1 : last;
                    for (int32_t ny = ny0; ny <= ny1; ++ny) {
                        const size_t rowOff = static_cast<size_t>(ny) * w;
                        for (int32_t nx = nx0; nx <= nx1; ++nx) {
                            const size_t ni = rowOff + static_cast<size_t>(nx);
                            if (whiteCore[ni] && !markBuf[ni]) {
                                markBuf[ni] = 1u;
                                q[tail++] = packXY(nx, ny);
                            }
                        }
                    }
                }
                *outArea = area;
                *outMinX = bMinX;
                *outMaxX = bMaxX;
                *outMinY = bMinY;
                *outMaxY = bMaxY;
                *outSumX = sX;
                *outSumY = sY;
            };

            // R7: 8-connected cavity tracing on 1px 4-neighbor pre-eroded whiteCore.
            int32_t areaCore = 0;
            int32_t minX = last, maxX = 0, minY = last, maxY = 0;
            int64_t sumX = 0, sumY = 0;
            runBfs8Stats(sx, sy, compCore, &areaCore, &minX, &maxX, &minY, &maxY, &sumX, &sumY);

            // R8-a: Enclosed-kanji parent-cavity escape (回/国/园/因/固/四/口/日/目).
            const int32_t boxW = maxX - minX + 1;
            const int32_t boxH = maxY - minY + 1;
            if (areaCore >= 1 && areaCore <= maxEnclosedArea &&
                boxW <= maxEnclosedDim && boxH <= maxEnclosedDim) {
                OwnedPodBuf<uint8_t> seenBuf;
                if (seenBuf.alloc(planeN)) {
                    uint8_t* seen = seenBuf.data();
                    memcpy(seen, compCore, planeN);
                    const int32_t wx0 = maxI32(0, minX - escapePad);
                    const int32_t wx1 = minI32(last, maxX + escapePad);
                    const int32_t wy0 = maxI32(0, minY - escapePad);
                    const int32_t wy1 = minI32(last, maxY + escapePad);

                    int32_t bestParentArea = 0;
                    int32_t bestParentSx = -1;
                    int32_t bestParentSy = -1;
                    for (int32_t py = wy0; py <= wy1; ++py) {
                        const size_t rowOff = static_cast<size_t>(py) * w;
                        for (int32_t px = wx0; px <= wx1; ++px) {
                            const size_t idx = rowOff + static_cast<size_t>(px);
                            if (!whiteCore[idx] || seen[idx]) continue;
                            int32_t pArea = 0;
                            int32_t pMinX = last, pMaxX = 0, pMinY = last, pMaxY = 0;
                            int64_t pSumX = 0, pSumY = 0;
                            runBfs8Stats(px, py, seen, &pArea, &pMinX, &pMaxX, &pMinY, &pMaxY, &pSumX, &pSumY);
                            if (pArea <= areaCore * 2) continue;
                            if (pArea < minParentArea || pArea > maxValidArea) continue;
                            const bool pSpansLR = (pMinX <= 1 && pMaxX >= size - 2);
                            const bool pSpansTB = (pMinY <= 1 && pMaxY >= size - 2);
                            if (pSpansLR || pSpansTB) continue;
                            const int32_t sides =
                                (pMinX < minX ? 1 : 0) +
                                (pMaxX > maxX ? 1 : 0) +
                                (pMinY < minY ? 1 : 0) +
                                (pMaxY > maxY ? 1 : 0);
                            if (sides >= 3 && pArea > bestParentArea) {
                                bestParentArea = pArea;
                                bestParentSx = px;
                                bestParentSy = py;
                            }
                        }
                    }

                    if (bestParentArea > 0 && bestParentSx >= 0) {
                        memset(compCore, 0, planeN);
                        runBfs8Stats(bestParentSx, bestParentSy, compCore,
                                     &areaCore, &minX, &maxX, &minY, &maxY, &sumX, &sumY);
                    }
                }
            }

            // 5. Broken-outline leak guard & dark-bubble guard.
            const bool spansLR = (minX <= 1 && maxX >= size - 2);
            const bool spansTB = (minY <= 1 && maxY >= size - 2);
            if (areaCore >= minValidArea && areaCore <= maxValidArea && !spansLR && !spansTB) {
                validCavity = true;
                // Must use double FP division (forbids 64-bit soft integer div __aeabi_ldivmod on ARMv7).
                const float meanX = static_cast<float>(static_cast<double>(sumX) / static_cast<double>(areaCore));
                const float meanY = static_cast<float>(static_cast<double>(sumY) / static_cast<double>(areaCore));
                cxEff = (1.0f - BUBBLE_MABM_CAV_PULL_ALPHA) * tapX + BUBBLE_MABM_CAV_PULL_ALPHA * meanX;
                cyEff = (1.0f - BUBBLE_MABM_CAV_PULL_ALPHA) * tapY + BUBBLE_MABM_CAV_PULL_ALPHA * meanY;

                // Separable square dilation of radius dilR (256->2 [5x5], 320->3 [7x7]).
                uint8_t* tmpH = whiteBuf.data();
                for (int32_t y = 0; y < size; ++y) {
                    const uint8_t* srcRow = compCore + static_cast<size_t>(y) * w;
                    uint8_t* dstRow = tmpH + static_cast<size_t>(y) * w;
                    for (int32_t x = 0; x < size; ++x) {
                        const int32_t x0 = maxI32(0, x - dilR);
                        const int32_t x1 = minI32(last, x + dilR);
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
                for (int32_t y = 0; y < size; ++y) {
                    const int32_t y0 = maxI32(0, y - dilR);
                    const int32_t y1 = minI32(last, y + dilR);
                    uint8_t* dstRow = cavHint + static_cast<size_t>(y) * w;
                    for (int32_t x = 0; x < size; ++x) {
                        uint8_t hit = 0u;
                        for (int32_t ky = y0; ky <= y1; ++ky) {
                            if (tmpH[static_cast<size_t>(ky) * w + static_cast<size_t>(x)]) {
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

    // 6. Synthesize Channel-4 in pure float32 (exact match to Python v3 & Web TS).
    const float sigmaNear = BUBBLE_MABM_TAP_SIGMA_NEAR * sRatio;
    const float sigmaFar = BUBBLE_MABM_TAP_SIGMA_FAR * sRatio;
    const float denomNear = 2.0f * sigmaNear * sigmaNear;
    const float denomFar = 2.0f * sigmaFar * sigmaFar;
    for (int32_t y = 0; y < size; ++y) {
        const float yf = static_cast<float>(y);
        const float dyTap = yf - tapY;
        const float dyTap2 = dyTap * dyTap;
        const float dyEff = yf - cyEff;
        const float dyEff2 = dyEff * dyEff;
        const size_t rowOff = static_cast<size_t>(y) * w;
        for (int32_t x = 0; x < size; ++x) {
            const float xf = static_cast<float>(x);
            const float dxTap = xf - tapX;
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

BubbleStatusC bubbleBuildMicroUNetInputRgba256(
    const uint8_t* rgba256,
    int32_t strideBytes,
    float tapX256,
    float tapY256,
    uint8_t invertLuma,
    float* outInput4x256x256) {
    return bubbleBuildMicroUNetInputRgba(
        rgba256, strideBytes, kInputSize256, tapX256, tapY256, invertLuma, outInput4x256x256);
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
    size_t totalFloats = 0u;
    size_t planeN = 0u;
    if (mulOverflowSize(static_cast<size_t>(h), static_cast<size_t>(w), &planeN) ||
        mulOverflowSize(static_cast<size_t>(ch), planeN, &totalFloats)) {
        return BUBBLE_STATUS_OOM;
    }
    OwnedPodBuf<float> dwBuf;
    if (!dwBuf.alloc(totalFloats)) return BUBBLE_STATUS_OOM;
    const CancelProbe noCancel{nullptr, nullptr, nullptr, 0};
    return dsResBlock(x, ch, h, w, dilation, dwW, dwB, pwW, pwB, dwBuf.data(), out, noCancel);
}

BubbleStatusC bubbleMicroUNetForwardDual(
    const BubbleMicroUNetModelC* model,
    BubbleMicroUNetArenaC* arena,
    const float* input4xSxS,
    float* outProbStickerSxS,
    float* outProbOwnRimSxS,
    BubbleCancelFn cancelFn,
    void* cancelCtx,
    const int32_t* activeEpochPtr,
    int32_t expectedEpoch) {
    if (!model || !model->loaded || !model->weights || !model->biases ||
        !input4xSxS || !outProbStickerSxS) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    const int32_t S = static_cast<int32_t>(model->inputSize);
    if (!isSupportedModelSize(S)) return BUBBLE_STATUS_INVALID_ARG;

    const CancelProbe cancel{cancelFn, cancelCtx, activeEpochPtr, expectedEpoch};
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    BubbleMicroUNetArenaC localArena;
    bubbleMicroUNetArenaInit(&localArena);
    BubbleMicroUNetArenaC* useArena = arena ? arena : &localArena;
    BubbleStatusC st = bubbleMicroUNetArenaEnsureForModel(useArena, model);
    if (st != BUBBLE_STATUS_OK) {
        bubbleMicroUNetArenaFree(&localArena);
        return st;
    }

    const int32_t S1 = S >> 1;
    const int32_t S2 = S >> 2;
    const int32_t S3 = S >> 3;
    const int32_t S4 = S >> 4;
    const size_t P0 = static_cast<size_t>(S) * static_cast<size_t>(S);
    const size_t P1 = static_cast<size_t>(S1) * static_cast<size_t>(S1);
    const size_t P2 = static_cast<size_t>(S2) * static_cast<size_t>(S2);

    const int32_t c0 = static_cast<int32_t>(model->c0);
    const int32_t c1 = static_cast<int32_t>(model->c1);
    const int32_t c2 = static_cast<int32_t>(model->c2);
    const int32_t c3 = static_cast<int32_t>(model->c3);
    const int32_t cb = static_cast<int32_t>(model->cb);
    const int32_t nBot = static_cast<int32_t>(model->nBot);
    const int32_t cr = static_cast<int32_t>(model->cr);
    const int32_t outCh = static_cast<int32_t>(model->outChannels);

    float* s0 = useArena->bufSkip;
    float* s1 = s0 + static_cast<size_t>(c0) * P0;
    float* s2 = s1 + static_cast<size_t>(c1) * P1;
    float* s3 = s2 + static_cast<size_t>(c2) * P2;
    float* workA = useArena->workA;
    float* workB = useArena->workB;
    float* upPlane = useArena->upPlane;
    float* dwBuf = useArena->dwPlane;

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
                           dwW, dwB, pwW, pwB, upPlane, dwBuf, dst, cancel);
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
        return dsResBlock(src, ch, h, w, dilation, dwW, dwB, pwW, pwB, dwBuf, dst, cancel);
    };

    // 1. enc0 (S x S): Conv3x3(4 -> c0, s=1, p=1) + SiLU -> DSResBlock(c0, d=1) => s0
    {
        const float* e0w = W + wi;
        wi += static_cast<size_t>(c0) * 4u * 9u;
        const float* e0b = B + bi;
        bi += static_cast<size_t>(c0);
        st = enc0Conv3x3Silu(input4xSxS, c0, S, S, e0w, e0b, workA, cancel);
        if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
        st = runRes(workA, c0, S, S, 1, s0);
        if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
    }

    // 2. enc1 (S/2): DSConv(c0->c1, s=2) -> DSResBlock(c1, d=1) => s1
    st = runDs(s0, c0, S, S, false, nullptr, 0, c1, 2, workA);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
    st = runRes(workA, c1, S1, S1, 1, s1);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }

    // 3. enc2 (S/4): DSConv(c1->c2, s=2) -> DSResBlock(c2, d=1) => s2
    st = runDs(s1, c1, S1, S1, false, nullptr, 0, c2, 2, workA);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
    st = runRes(workA, c2, S2, S2, 1, s2);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }

    // 4. enc3 (S/8): DSConv(c2->c3, s=2) -> DSResBlock(c3, d=1) => s3
    st = runDs(s2, c2, S2, S2, false, nullptr, 0, c3, 2, workA);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
    st = runRes(workA, c3, S3, S3, 1, s3);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }

    // 5. bot (S/16): DSConv(c3->cb, s=2) -> nBot * DSResBlock(cb, d=botDilations[k])
    st = runDs(s3, c3, S3, S3, false, nullptr, 0, cb, 2, workA);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
    float* botCur = workA;
    float* botOther = workB;
    for (int32_t k = 0; k < nBot; ++k) {
        const int32_t d = static_cast<int32_t>(model->botDilations[k]);
        st = runRes(botCur, cb, S4, S4, d, botOther);
        if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
        float* tmp = botCur;
        botCur = botOther;
        botOther = tmp;
    }

    // 6. dec3 (S/8): DSConv(cat(up2x(botCur), s3)[cb+c3] -> c3, s=1) => botOther (u3)
    st = runDs(botCur, cb, S4, S4, true, s3, c3, c3, 1, botOther);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
    float* u3 = botOther;
    float* u2 = botCur;

    // 7. dec2 (S/4): DSConv(cat(up2x(u3), s2)[c3+c2] -> c2, s=1) => u2
    st = runDs(u3, c3, S3, S3, true, s2, c2, c2, 1, u2);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }

    // 8. dec1 (S/2): DSConv(cat(up2x(u2), s1)[c2+c1] -> c1, s=1) => u1 (u3 buffer)
    float* u1 = u3;
    st = runDs(u2, c2, S2, S2, true, s1, c1, c1, 1, u1);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }

    // 9. refine (S x S):
    //    Note: workA is large enough for cr@S; ensure refineProj writes to workA (not workB!)
    //    If u1 happens to be workA (when nBot is odd!), copy u1 into workB first so workA is free.
    if (u1 == workA) {
        memcpy(workB, workA, static_cast<size_t>(c1) * P1 * sizeof(float));
        u1 = workB;
    }
    {
        const int32_t rInC = c1 + c0 + 4;
        const float* rpw = W + wi;
        wi += static_cast<size_t>(cr) * static_cast<size_t>(rInC);
        const float* rpb = B + bi;
        bi += static_cast<size_t>(cr);
        st = refineProj1x1Silu(u1, c1, s0, c0, input4xSxS, cr, S, rpw, rpb, dwBuf, workA, cancel);
        if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
    }
    // Skips s0..s3 are dead now; reuse useArena->bufSkip for refine_res1 ping-pong!
    st = runRes(workA, cr, S, S, 1, useArena->bufSkip);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
    st = runRes(useArena->bufSkip, cr, S, S, static_cast<int32_t>(model->refineDilation2), workA);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }

    // 10. head (S x S): Conv1x1(cr -> outCh) + bias + Sigmoid
    if (cancel.cancelled()) { bubbleMicroUNetArenaFree(&localArena); return BUBBLE_STATUS_CANCELED; }
    {
        const float* hw = W + wi;
        wi += static_cast<size_t>(cr) * static_cast<size_t>(outCh);
        const float* hb = B + bi;
        bi += static_cast<size_t>(outCh);

        // Channel 0: sticker probability
        {
            PwTiledCtx head0{
                workA, cr, nullptr, 0, nullptr, 0,
                nullptr, cr, 1, P0, hw, hb, outProbStickerSxS, 2, &cancel
            };
            st = runPwTiled(head0);
            if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
        }

        // Optional Channel 1: own-rim probability
        if (outProbOwnRimSxS != nullptr) {
            if (outCh >= 2) {
                PwTiledCtx head1{
                    workA, cr, nullptr, 0, nullptr, 0,
                    nullptr, cr, 1, P0, hw + static_cast<size_t>(cr), hb + 1, outProbOwnRimSxS, 2, &cancel
                };
                st = runPwTiled(head1);
                if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
            } else {
                fillPlane(outProbOwnRimSxS, P0, 0.0f);
            }
        }
    }

    bubbleMicroUNetArenaFree(&localArena);
    if (wi != static_cast<size_t>(model->weightCount) || bi != static_cast<size_t>(model->biasCount)) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    return BUBBLE_STATUS_OK;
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
    return bubbleMicroUNetForwardDual(
        model, arena, input4x256x256, outProb256x256, nullptr,
        cancelFn, cancelCtx, activeEpochPtr, expectedEpoch);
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
    if (!rgba256 || !outProb256x256 || strideBytes < kInputSize256 * 4) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    const CancelProbe cancel{cancelFn, cancelCtx, nullptr, 0};
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    int32_t vx0 = 0, vy0 = 0, vx1 = kInputSize256, vy1 = kInputSize256;
    if (!clampValidRect(validX0, validY0, validX1, validY1, kInputSize256, kInputSize256, &vx0, &vy0, &vx1, &vy1)) {
        for (size_t i = 0u; i < kPlane256; ++i) outProb256x256[i] = 0.0f;
        return BUBBLE_STATUS_NOT_FOUND;
    }

    if (!isfinite(tapX256) || !isfinite(tapY256)) {
        tapX256 = 0.5f * static_cast<float>(vx0 + vx1);
        tapY256 = 0.5f * static_cast<float>(vy0 + vy1);
    }
    const int32_t tx = clampI32(roundHalfUp(tapX256), vx0, vx1 - 1);
    const int32_t ty = clampI32(roundHalfUp(tapY256), vy0, vy1 - 1);

    OwnedPodBuf<uint8_t> lumaBuf;
    OwnedPodBuf<uint8_t> brightBuf;
    OwnedPodBuf<uint8_t> regionBuf;
    OwnedPodBuf<uint8_t> filledBuf;
    OwnedPodBuf<uint8_t> scratchMaskBuf;
    OwnedPodBuf<uint32_t> queueBuf;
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
    for (int32_t y = 0; y < kInputSize256; ++y) {
        const uint8_t* row = rgba256 + static_cast<size_t>(y) * static_cast<size_t>(strideBytes);
        uint8_t* dstRow = luma + static_cast<size_t>(y) * kInputSize256;
        for (int32_t x = 0; x < kInputSize256; ++x) {
            float l = premulRgbaToWhiteCompositedLuma(row + static_cast<size_t>(x) * 4u);
            if (invertLuma) l = 255.0f - l;
            dstRow[x] = roundClampU8(l);
        }
    }
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    int32_t darkLocalCount = 0;
    int32_t sampleCount = 0;
    for (int32_t dy = -8; dy <= 8; dy += 2) {
        const int32_t sy = ty + dy;
        if (sy < vy0 || sy >= vy1) continue;
        for (int32_t dx = -8; dx <= 8; dx += 2) {
            const int32_t sx = tx + dx;
            if (sx < vx0 || sx >= vx1) continue;
            if (luma[sy * kInputSize256 + sx] < 72u) ++darkLocalCount;
            ++sampleCount;
        }
    }
    const bool invertedBubble = (sampleCount > 0 && darkLocalCount * 100 >= sampleCount * 72);
    if (invertedBubble) {
        for (size_t i = 0u; i < kPlane256; ++i) {
            luma[i] = static_cast<uint8_t>(255u - luma[i]);
        }
    }

    uint8_t* bright = brightBuf.data();
    for (int32_t y = 0; y < kInputSize256; ++y) {
        const bool yValid = (y >= vy0 && y < vy1);
        const size_t rowOff = static_cast<size_t>(y) * kInputSize256;
        for (int32_t x = 0; x < kInputSize256; ++x) {
            const size_t i = rowOff + static_cast<size_t>(x);
            bright[i] = (yValid && x >= vx0 && x < vx1 && luma[i] >= 172u) ? 1u : 0u;
        }
    }

    int32_t sx = tx;
    int32_t sy = ty;
    bool foundSeed = findNearestMaskPixelSq(bright, kInputSize256, tx, ty, 16, &sx, &sy);
    int32_t area = 0;
    int32_t borderHits = 0;
    if (foundSeed) {
        area = floodFill4Sq(bright, kInputSize256, sx, sy, regionBuf.data(), queueBuf.data(), &borderHits);
    }

    const bool leaked = (!foundSeed) || (area < 48) ||
                        (area > static_cast<int32_t>(kPlane256 * 68u / 100u)) ||
                        (borderHits >= 3) ||
                        (borderHits >= 2 && area > static_cast<int32_t>(kPlane256 * 45u / 100u));

    bool useCapsuleFallback = false;
    if (leaked) {
        if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
        uint8_t* darkBarriers = scratchMaskBuf.data();
        for (size_t i = 0u; i < kPlane256; ++i) {
            darkBarriers[i] = (luma[i] < 152u) ? 1u : 0u;
        }
        BubbleStatusC edtSt = computeSquaredEdt2d(darkBarriers, kInputSize256, kInputSize256, dist2Buf.data(), cancel);
        if (edtSt != BUBBLE_STATUS_OK) return edtSt;

        for (size_t i = 0u; i < kPlane256; ++i) {
            scratchMaskBuf.data()[i] = (bright[i] && dist2Buf.data()[i] >= 9.0f) ? 1u : 0u;
        }
        int32_t esx = tx;
        int32_t esy = ty;
        bool erodedOk = false;
        if (findNearestMaskPixelSq(scratchMaskBuf.data(), kInputSize256, tx, ty, 24, &esx, &esy)) {
            int32_t eBorders = 0;
            const int32_t eArea = floodFill4Sq(
                scratchMaskBuf.data(), kInputSize256, esx, esy, regionBuf.data(), queueBuf.data(), &eBorders);
            if (eArea >= 48 && eArea <= static_cast<int32_t>(kPlane256 * 62u / 100u) && eBorders < 3) {
                edtSt = computeSquaredEdt2d(regionBuf.data(), kInputSize256, kInputSize256, dist2Buf.data(), cancel);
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
        uint8_t* inkSeed = scratchMaskBuf.data();
        memset(inkSeed, 0, kPlane256);
        const int32_t winX0 = maxI32(maxI32(4, vx0), tx - 96);
        const int32_t winX1 = minI32(minI32(251, vx1 - 1), tx + 96);
        const int32_t winY0 = maxI32(maxI32(4, vy0), ty - 96);
        const int32_t winY1 = minI32(minI32(251, vy1 - 1), ty + 96);
        for (int32_t y = winY0; y <= winY1; ++y) {
            for (int32_t x = winX0; x <= winX1; ++x) {
                if (luma[y * kInputSize256 + x] < 138u) {
                    inkSeed[y * kInputSize256 + x] = 1u;
                }
            }
        }
        BubbleStatusC edtSt = computeSquaredEdt2d(inkSeed, kInputSize256, kInputSize256, dist2Buf.data(), cancel);
        if (edtSt != BUBBLE_STATUS_OK) return edtSt;

        for (int32_t y = 0; y < kInputSize256; ++y) {
            const bool yValid = (y >= vy0 && y < vy1);
            const size_t rowOff = static_cast<size_t>(y) * kInputSize256;
            for (int32_t x = 0; x < kInputSize256; ++x) {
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
        if (findNearestMaskPixelSq(scratchMaskBuf.data(), kInputSize256, tx, ty, 32, &csx, &csy)) {
            int32_t cBorders = 0;
            const int32_t cArea = floodFill4Sq(
                scratchMaskBuf.data(), kInputSize256, csx, csy, regionBuf.data(), queueBuf.data(), &cBorders);
            if (cArea >= 64 && cArea <= static_cast<int32_t>(kPlane256 * 65u / 100u)) {
                int32_t minX = 255, minY = 255, maxX = 0, maxY = 0;
                for (int32_t y = vy0; y < vy1; ++y) {
                    for (int32_t x = vx0; x < vx1; ++x) {
                        if (regionBuf.data()[y * kInputSize256 + x]) {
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
        zeroFloatOutsideRect(outProb256x256, kInputSize256, kInputSize256, vx0, vy0, vx1, vy1);
        return BUBBLE_STATUS_OK;
    }

    fillHolesSq(regionBuf.data(), kInputSize256, filledBuf.data(), scratchMaskBuf.data(), queueBuf.data());
    zeroU8OutsideRect(filledBuf.data(), kInputSize256, kInputSize256, vx0, vy0, vx1, vy1);
    int32_t filledArea = 0;
    for (size_t i = 0u; i < kPlane256; ++i) {
        filledArea += filledBuf.data()[i];
    }
    if (filledArea < 32) {
        memcpy(filledBuf.data(), regionBuf.data(), kPlane256);
        zeroU8OutsideRect(filledBuf.data(), kInputSize256, kInputSize256, vx0, vy0, vx1, vy1);
    }

    BubbleStatusC edtSt = computeSquaredEdt2d(filledBuf.data(), kInputSize256, kInputSize256, dist2Buf.data(), cancel);
    if (edtSt != BUBBLE_STATUS_OK) return edtSt;

    uint8_t* hard = scratchMaskBuf.data();
    for (int32_t y = 0; y < kInputSize256; ++y) {
        const bool yValid = (y >= vy0 && y < vy1);
        const size_t rowOff = static_cast<size_t>(y) * kInputSize256;
        for (int32_t x = 0; x < kInputSize256; ++x) {
            const size_t i = rowOff + static_cast<size_t>(x);
            if (!yValid || x < vx0 || x >= vx1) {
                hard[i] = 0u;
            } else {
                const bool isDarkInk = (luma[i] < 148u);
                hard[i] = (filledBuf.data()[i] || (isDarkInk && dist2Buf.data()[i] <= 9.0f)) ? 1u : 0u;
            }
        }
    }

    for (int32_t y = 0; y < kInputSize256; ++y) {
        const bool yValid = (y >= vy0 && y < vy1);
        const size_t rowOff = static_cast<size_t>(y) * kInputSize256;
        for (int32_t x = 0; x < kInputSize256; ++x) {
            if (!yValid || x < vx0 || x >= vx1) {
                outProb256x256[rowOff + static_cast<size_t>(x)] = 0.0f;
                continue;
            }
            int32_t sum = 0;
            for (int32_t dy = -1; dy <= 1; ++dy) {
                const int32_t sy2 = clampI32(y + dy, vy0, vy1 - 1);
                for (int32_t dx = -1; dx <= 1; ++dx) {
                    const int32_t sx2 = clampI32(x + dx, vx0, vx1 - 1);
                    sum += hard[sy2 * kInputSize256 + sx2];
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
        rgba256, strideBytes, tapX256, tapY256, invertLuma,
        0, 0, kInputSize256, kInputSize256,
        outProb256x256, cancelFn, cancelCtx);
}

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
    BubbleMaskBoundsC* outBounds) {
    if (!probSticker || !outCleanedProb || !outBounds || !isSupportedModelSize(size)) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    if (guideRgba && guideStrideBytes < size * 4) return BUBBLE_STATUS_INVALID_ARG;
    outBounds->minX = 0;
    outBounds->minY = 0;
    outBounds->maxX = 0;
    outBounds->maxY = 0;
    outBounds->area = 0;
    outBounds->isDarkBubble = 0u;

    const size_t w = static_cast<size_t>(size);
    const size_t planeN = w * w;
    const int32_t last = size - 1;
    const float sRatio = static_cast<float>(size) * (1.0f / 256.0f);
    const float sRatio2 = sRatio * sRatio;

    int32_t vx0 = 0, vy0 = 0, vx1 = size, vy1 = size;
    if (!clampValidRect(validX0, validY0, validX1, validY1, size, size, &vx0, &vy0, &vx1, &vy1)) {
        for (size_t i = 0u; i < planeN; ++i) outCleanedProb[i] = 0.0f;
        if (outCleanedRimOrNull) {
            for (size_t i = 0u; i < planeN; ++i) outCleanedRimOrNull[i] = 0.0f;
        }
        return BUBBLE_STATUS_NOT_FOUND;
    }

    const float thresh = clampF(probThreshold, 0.05f, 0.95f);
    const int32_t tx = clampI32(
        isfinite(tapX) ? roundHalfUp(tapX) : (vx0 + vx1) / 2,
        vx0,
        vx1 - 1);
    const int32_t ty = clampI32(
        isfinite(tapY) ? roundHalfUp(tapY) : (vy0 + vy1) / 2,
        vy0,
        vy1 - 1);

    OwnedPodBuf<uint8_t> binBuf;
    OwnedPodBuf<uint8_t> workBufA;
    OwnedPodBuf<uint8_t> workBufB;
    OwnedPodBuf<uint8_t> keepFilledBuf;
    OwnedPodBuf<uint32_t> queueBuf;
    if (!binBuf.alloc(planeN) || !workBufA.alloc(planeN) ||
        !workBufB.alloc(planeN) || !keepFilledBuf.alloc(planeN) ||
        !queueBuf.alloc(planeN)) {
        return BUBBLE_STATUS_OOM;
    }

    const bool hasRimHead = (probOwnRimOrNull != nullptr);
    OwnedPodBuf<float> rimTempBuf;
    float* rimClean = outCleanedRimOrNull;
    if (hasRimHead && !rimClean) {
        if (!rimTempBuf.alloc(planeN)) return BUBBLE_STATUS_OOM;
        rimClean = rimTempBuf.data();
    } else if (!hasRimHead && outCleanedRimOrNull) {
        for (size_t i = 0u; i < planeN; ++i) outCleanedRimOrNull[i] = 0.0f;
    }

    // Hard-zero probabilities outside physical page valid bounds BEFORE Stage-3 barrier & quality gates.
    int32_t totalFg = 0;
    for (int32_t y = 0; y < size; ++y) {
        const bool yValid = (y >= vy0 && y < vy1);
        const size_t rowOff = static_cast<size_t>(y) * w;
        for (int32_t x = 0; x < size; ++x) {
            const size_t i = rowOff + static_cast<size_t>(x);
            if (!yValid || x < vx0 || x >= vx1) {
                outCleanedProb[i] = 0.0f;
                if (hasRimHead) rimClean[i] = 0.0f;
                binBuf.data()[i] = 0u;
                continue;
            }
            const float p = clampF(probSticker[i], 0.0f, 1.0f);
            outCleanedProb[i] = p;
            if (hasRimHead) {
                rimClean[i] = clampF(probOwnRimOrNull[i], 0.0f, 1.0f);
            }
            if (p >= thresh) {
                binBuf.data()[i] = 1u;
                ++totalFg;
            } else {
                binBuf.data()[i] = 0u;
            }
        }
    }

    const int32_t minTotalFg = roundHalfUp(32.0f * sRatio2);
    if (totalFg < minTotalFg) {
        return BUBBLE_STATUS_NOT_FOUND;
    }

    const CancelProbe noCancel{nullptr, nullptr, nullptr, 0};
    const int32_t seedSearchR = roundHalfUp(22.0f * sRatio);
    const int32_t minCoreArea = roundHalfUp(16.0f * sRatio2);
    const int32_t minRawFallbackArea = roundHalfUp(320.0f * sRatio2);

    // Scaled R7/R9/R4/R5 thresholds (exact v4.4.2 constants at size==256).
    const float erodeRSq = (size == 256) ? 1.25f : (1.12f * sRatio) * (1.12f * sRatio);
    const float whiteRimKeepSq = (size == 256) ? 2.89f : (1.70f * sRatio) * (1.70f * sRatio);
    const float blackRimKeepSq = (size == 256) ? 10.24f : (3.20f * sRatio) * (3.20f * sRatio);
    const float darkSpikeReachSq = (16.0f * sRatio) * (16.0f * sRatio);
    const float nonSpikeMaxSq = (6.0f * sRatio) * (6.0f * sRatio);
    const float bristleReachSq = (44.0f * sRatio) * (44.0f * sRatio);
    const float foreignGuardSq = (5.0f * sRatio) * (5.0f * sRatio);
    const float bristleEdgeDistSq = (2.5f * sRatio) * (2.5f * sRatio);
    const float ringInnerSq = (4.0f * sRatio) * (4.0f * sRatio);
    const float ringOuterSq = (14.0f * sRatio) * (14.0f * sRatio);
    const float foreignKeepMaxDistSq = (4.0f * sRatio) * (4.0f * sRatio);
    const float bristleHaloDistSq = (1.5f * sRatio) * (1.5f * sRatio);

    OwnedPodBuf<uint8_t> lumaBuf;
    bool useLightBarrier = false;
    bool detectedDarkBubble = (isDarkBubble == 1u);
    if (guideRgba != nullptr) {
        if (!lumaBuf.alloc(planeN)) return BUBBLE_STATUS_OOM;
        uint8_t* luma = lumaBuf.data();
        for (int32_t y = 0; y < size; ++y) {
            const uint8_t* row = guideRgba + static_cast<size_t>(y) * static_cast<size_t>(guideStrideBytes);
            uint8_t* dstRow = luma + static_cast<size_t>(y) * w;
            for (int32_t x = 0; x < size; ++x) {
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
            uint8_t* bin50 = workBufB.data();
            for (size_t i = 0u; i < planeN; ++i) {
                bin50[i] = (outCleanedProb[i] >= 0.5f) ? 1u : 0u;
            }
            int32_t seedX = tx;
            int32_t seedY = ty;
            int32_t compPx = 0;
            int32_t darkPx = 0;
            int64_t lumaSum = 0;
            if (findNearestMaskPixelSq(bin50, size, tx, ty, seedSearchR, &seedX, &seedY)) {
                compPx = floodFill4Sq(bin50, size, seedX, seedY, workBufA.data(), queueBuf.data(), nullptr);
                for (size_t i = 0u; i < planeN; ++i) {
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
    OwnedPodBuf<float> dist2FwcBuf;
    bool barrierFloodSucceeded = false;

    if (useLightBarrier) {
        if (!dist2FloodBuf.alloc(planeN) || !dist2FwcBuf.alloc(planeN)) return BUBBLE_STATUS_OOM;
        const uint8_t* luma = lumaBuf.data();
        const uint8_t* bin = binBuf.data();

        // 1. Mark black outlines (luma < 142) and exterior as barrier; cavity = bin && luma >= 142.
        uint8_t* notCavity = workBufA.data();
        for (size_t i = 0u; i < planeN; ++i) {
            const bool inCavity = (bin[i] != 0u) && (luma[i] >= 142u);
            notCavity[i] = inCavity ? 0u : 1u;
        }

        // 1b. Anti-bleed Patch #3 (R4-hardened): exempt strictly internal floating bold text strokes
        //     inside bin (not touching image border or bin==0 exterior, scaled area & bbox).
        {
            const int32_t maxGlyphArea = roundHalfUp(420.0f * sRatio2);
            const int32_t maxGlyphDim = roundHalfUp(48.0f * sRatio);
            OwnedPodBuf<uint8_t> darkVisitedBuf;
            if (!darkVisitedBuf.allocZeroed(planeN)) return BUBBLE_STATUS_OOM;
            uint8_t* darkVisited = darkVisitedBuf.data();
            uint32_t* q = queueBuf.data();

            for (int32_t sy = 0; sy < size; ++sy) {
                const size_t sRow = static_cast<size_t>(sy) * w;
                for (int32_t sx = 0; sx < size; ++sx) {
                    const size_t startIdx = sRow + static_cast<size_t>(sx);
                    if (!bin[startIdx] || luma[startIdx] >= 142u || darkVisited[startIdx]) {
                        continue;
                    }
                    int32_t head = 0;
                    int32_t tail = 0;
                    darkVisited[startIdx] = 1u;
                    q[tail++] = packXY(sx, sy);

                    int32_t minXComp = last, maxXComp = 0, minYComp = last, maxYComp = 0;
                    bool touchesBorder = false;
                    bool touchesExterior = false;

                    while (head < tail) {
                        const uint32_t packed = q[head++];
                        const int32_t cx = unpackX(packed);
                        const int32_t cy = unpackY(packed);
                        const size_t cur = static_cast<size_t>(cy) * w + static_cast<size_t>(cx);
                        if (cx < minXComp) minXComp = cx;
                        if (cx > maxXComp) maxXComp = cx;
                        if (cy < minYComp) minYComp = cy;
                        if (cy > maxYComp) maxYComp = cy;
                        if (cx == 0 || cx == last || cy == 0 || cy == last) {
                            touchesBorder = true;
                        }
                        if (cx > 0) {
                            const size_t ni = cur - 1u;
                            if (!bin[ni]) touchesExterior = true;
                            else if (luma[ni] < 142u && !darkVisited[ni]) {
                                darkVisited[ni] = 1u;
                                q[tail++] = packXY(cx - 1, cy);
                            }
                        }
                        if (cx < last) {
                            const size_t ni = cur + 1u;
                            if (!bin[ni]) touchesExterior = true;
                            else if (luma[ni] < 142u && !darkVisited[ni]) {
                                darkVisited[ni] = 1u;
                                q[tail++] = packXY(cx + 1, cy);
                            }
                        }
                        if (cy > 0) {
                            const size_t ni = cur - w;
                            if (!bin[ni]) touchesExterior = true;
                            else if (luma[ni] < 142u && !darkVisited[ni]) {
                                darkVisited[ni] = 1u;
                                q[tail++] = packXY(cx, cy - 1);
                            }
                        }
                        if (cy < last) {
                            const size_t ni = cur + w;
                            if (!bin[ni]) touchesExterior = true;
                            else if (luma[ni] < 142u && !darkVisited[ni]) {
                                darkVisited[ni] = 1u;
                                q[tail++] = packXY(cx, cy + 1);
                            }
                        }
                    }

                    const int32_t compArea = tail;
                    if (!touchesExterior && !touchesBorder &&
                        compArea <= maxGlyphArea &&
                        (maxXComp - minXComp + 1) <= maxGlyphDim &&
                        (maxYComp - minYComp + 1) <= maxGlyphDim) {
                        for (int32_t k = 0; k < tail; ++k) {
                            const uint32_t p = q[k];
                            notCavity[static_cast<size_t>(unpackY(p)) * w + static_cast<size_t>(unpackX(p))] = 0u;
                        }
                    }
                }
            }
        }

        // 2. Erode interior cavity by 1.12 * sRatio px to sever 1~2px touching-bubble dividers.
        BubbleStatusC edtSt = computeSquaredEdt2d(notCavity, size, size, dist2FloodBuf.data(), noCancel);
        if (edtSt != BUBBLE_STATUS_OK) return edtSt;
        uint8_t* eroded = workBufB.data();
        for (size_t i = 0u; i < planeN; ++i) {
            eroded[i] = (!notCavity[i] && dist2FloodBuf.data()[i] >= erodeRSq) ? 1u : 0u;
        }

        // 3. [R7] Nearest eroded interior seed within 22*sRatio + 8-connected flood!
        int32_t sx = tx;
        int32_t sy = ty;
        uint8_t* floodCore = workBufA.data();
        int32_t coreArea = 0;
        if (findNearestMaskPixelSq(eroded, size, tx, ty, seedSearchR, &sx, &sy)) {
            coreArea = floodFill8Sq(eroded, size, sx, sy, floodCore, queueBuf.data());
        }

        if (coreArea >= minCoreArea) {
            // 4. Base re-dilation of floodCore: 3.20*sRatio for own black rim, 1.70*sRatio for white rim.
            edtSt = computeSquaredEdt2d(floodCore, size, size, dist2FloodBuf.data(), noCancel);
            if (edtSt != BUBBLE_STATUS_OK) return edtSt;
            const float* d2F = dist2FloodBuf.data();

            uint8_t* dilatedCore = workBufB.data();
            for (size_t i = 0u; i < planeN; ++i) {
                if (!bin[i]) {
                    dilatedCore[i] = 0u;
                    continue;
                }
                const float d2 = d2F[i];
                if (luma[i] < 142u) {
                    dilatedCore[i] = (d2 <= blackRimKeepSq) ? 1u : 0u;
                } else {
                    dilatedCore[i] = (d2 <= whiteRimKeepSq) ? 1u : 0u;
                }
            }

            // 4b. Build full-image allWhiteEroded -> ownWhiteCore -> foreignWhiteCore -> d2Fwc,
            //     plus d2Dark, d2Bright72, d2NonSpike, and Guardrail-A isBlackSurround ring check.
            OwnedPodBuf<uint8_t> auxMaskA;
            OwnedPodBuf<uint8_t> auxMaskB;
            OwnedPodBuf<uint8_t> foreignWhiteBuf;
            OwnedPodBuf<float> dist2AuxA;
            OwnedPodBuf<float> dist2AuxB;
            OwnedPodBuf<float> dist2AuxC;
            if (!auxMaskA.alloc(planeN) || !auxMaskB.alloc(planeN) ||
                !foreignWhiteBuf.alloc(planeN) ||
                !dist2AuxA.alloc(planeN) || !dist2AuxB.alloc(planeN) || !dist2AuxC.alloc(planeN)) {
                return BUBBLE_STATUS_OOM;
            }

            // allWhiteEroded: full-image white (luma >= 142 inside valid rect) eroded by erodeRSq
            uint8_t* notAllWhite = auxMaskA.data();
            for (int32_t y = 0; y < size; ++y) {
                const bool yValid = (y >= vy0 && y < vy1);
                const size_t rowOff = static_cast<size_t>(y) * w;
                for (int32_t x = 0; x < size; ++x) {
                    const size_t i = rowOff + static_cast<size_t>(x);
                    notAllWhite[i] = (yValid && x >= vx0 && x < vx1 && luma[i] >= 142u) ? 0u : 1u;
                }
            }
            edtSt = computeSquaredEdt2d(notAllWhite, size, size, dist2AuxA.data(), noCancel);
            if (edtSt != BUBBLE_STATUS_OK) return edtSt;
            uint8_t* allWhiteEroded = auxMaskB.data();
            for (size_t i = 0u; i < planeN; ++i) {
                allWhiteEroded[i] = (!notAllWhite[i] && dist2AuxA.data()[i] >= erodeRSq) ? 1u : 0u;
            }

            // ownWhiteCore: multi-source 8-connected flood of allWhiteEroded seeded from floodCore
            uint8_t* ownWhiteCore = auxMaskA.data();
            memset(ownWhiteCore, 0, planeN);
            {
                uint32_t* q = queueBuf.data();
                int32_t head = 0;
                int32_t tail = 0;
                for (int32_t y = vy0; y < vy1; ++y) {
                    const size_t rowOff = static_cast<size_t>(y) * w;
                    for (int32_t x = vx0; x < vx1; ++x) {
                        const size_t i = rowOff + static_cast<size_t>(x);
                        if (floodCore[i] && allWhiteEroded[i] && !ownWhiteCore[i]) {
                            ownWhiteCore[i] = 1u;
                            q[tail++] = packXY(x, y);
                        }
                    }
                }
                while (head < tail) {
                    const uint32_t packed = q[head++];
                    const int32_t cx = unpackX(packed);
                    const int32_t cy = unpackY(packed);
                    const int32_t ny0 = cy > 0 ? cy - 1 : 0;
                    const int32_t ny1 = cy < last ? cy + 1 : last;
                    const int32_t nx0 = cx > 0 ? cx - 1 : 0;
                    const int32_t nx1 = cx < last ? cx + 1 : last;
                    for (int32_t ny = ny0; ny <= ny1; ++ny) {
                        const size_t rOff = static_cast<size_t>(ny) * w;
                        for (int32_t nx = nx0; nx <= nx1; ++nx) {
                            const size_t ni = rOff + static_cast<size_t>(nx);
                            if (allWhiteEroded[ni] && !ownWhiteCore[ni]) {
                                ownWhiteCore[ni] = 1u;
                                q[tail++] = packXY(nx, ny);
                            }
                        }
                    }
                }
            }

            uint8_t* foreignWhiteCore = foreignWhiteBuf.data();
            uint8_t* neighborBinWhite = auxMaskA.data();  // reuse auxMaskA
            for (size_t i = 0u; i < planeN; ++i) {
                const uint8_t fwc = (allWhiteEroded[i] && !ownWhiteCore[i]) ? 1u : 0u;
                foreignWhiteCore[i] = fwc;
                neighborBinWhite[i] = (fwc && bin[i]) ? 1u : 0u;
            }
            edtSt = computeSquaredEdt2d(foreignWhiteCore, size, size, dist2FwcBuf.data(), noCancel);
            if (edtSt != BUBBLE_STATUS_OK) return edtSt;
            const float* d2Fwc = dist2FwcBuf.data();

            // Distance to neighbor bubble cavities that model activated on (blocks allowDarkSpike from crawling onto neighbor bubble outline)
            OwnedPodBuf<float> dist2NbrBinWhite;
            if (!dist2NbrBinWhite.alloc(planeN)) return BUBBLE_STATUS_OOM;
            edtSt = computeSquaredEdt2d(neighborBinWhite, size, size, dist2NbrBinWhite.data(), noCancel);
            if (edtSt != BUBBLE_STATUS_OK) return edtSt;

            // Guardrail A: Measure dark ratio (luma < 68) in [4*sRatio .. 14*sRatio] ring around base dilatedCore,
            // excluding neighbor bubble cavities (foreignWhiteCore && bin) while keeping open page/panel background!
            edtSt = computeSquaredEdt2d(dilatedCore, size, size, dist2AuxA.data(), noCancel);
            if (edtSt != BUBBLE_STATUS_OK) return edtSt;
            int32_t ringTotal = 0;
            int32_t ringBlack = 0;
            for (int32_t y = vy0; y < vy1; ++y) {
                const size_t rowOff = static_cast<size_t>(y) * w;
                for (int32_t x = vx0; x < vx1; ++x) {
                    const size_t i = rowOff + static_cast<size_t>(x);
                    const float d2 = dist2AuxA.data()[i];
                    if (d2 >= ringInnerSq && d2 <= ringOuterSq) {
                        if (foreignWhiteCore[i] && bin[i]) continue;
                        ++ringTotal;
                        if (luma[i] < 68u) ++ringBlack;
                    }
                }
            }
            const bool isBlackSurround =
                (ringTotal >= 16) && (static_cast<int64_t>(ringBlack) * 100 >= static_cast<int64_t>(ringTotal) * 45);

            // Compute d2Dark (luma < 142), d2Bright72 (luma >= 72), and d2NonSpike (luma >= 142 || !bin).
            uint8_t* tmpSeed = auxMaskA.data();
            for (int32_t y = 0; y < size; ++y) {
                const bool yValid = (y >= vy0 && y < vy1);
                const size_t rowOff = static_cast<size_t>(y) * w;
                for (int32_t x = 0; x < size; ++x) {
                    const size_t i = rowOff + static_cast<size_t>(x);
                    tmpSeed[i] = (yValid && x >= vx0 && x < vx1 && luma[i] < 142u) ? 1u : 0u;
                }
            }
            edtSt = computeSquaredEdt2d(tmpSeed, size, size, dist2AuxA.data(), noCancel);  // d2Dark
            if (edtSt != BUBBLE_STATUS_OK) return edtSt;

            for (int32_t y = 0; y < size; ++y) {
                const bool yValid = (y >= vy0 && y < vy1);
                const size_t rowOff = static_cast<size_t>(y) * w;
                for (int32_t x = 0; x < size; ++x) {
                    const size_t i = rowOff + static_cast<size_t>(x);
                    tmpSeed[i] = (yValid && x >= vx0 && x < vx1 && luma[i] >= 72u) ? 1u : 0u;
                }
            }
            edtSt = computeSquaredEdt2d(tmpSeed, size, size, dist2AuxB.data(), noCancel);  // d2Bright72
            if (edtSt != BUBBLE_STATUS_OK) return edtSt;

            for (int32_t y = 0; y < size; ++y) {
                const bool yValid = (y >= vy0 && y < vy1);
                const size_t rowOff = static_cast<size_t>(y) * w;
                for (int32_t x = 0; x < size; ++x) {
                    const size_t i = rowOff + static_cast<size_t>(x);
                    tmpSeed[i] = (yValid && x >= vx0 && x < vx1 && (luma[i] >= 142u || !bin[i])) ? 1u : 0u;
                }
            }
            edtSt = computeSquaredEdt2d(tmpSeed, size, size, dist2AuxC.data(), noCancel);  // d2NonSpike
            if (edtSt != BUBBLE_STATUS_OK) return edtSt;

            const float* d2Dark = dist2AuxA.data();
            const float* d2Bright72 = dist2AuxB.data();
            const float* d2NonSpike = dist2AuxC.data();
            const float* d2Nbr = dist2NbrBinWhite.data();

            // 4c. Build geodesic extendable mask (allowDarkSpike || allowBlackBgBristle) and run 4-neighbor BFS from dilatedCore.
            uint8_t* extendable = auxMaskB.data();
            memset(extendable, 0, planeN);
            uint32_t* q = queueBuf.data();
            int32_t head = 0;
            int32_t tail = 0;

            for (int32_t y = vy0; y < vy1; ++y) {
                const size_t rowOff = static_cast<size_t>(y) * w;
                for (int32_t x = vx0; x < vx1; ++x) {
                    const size_t i = rowOff + static_cast<size_t>(x);
                    if (dilatedCore[i]) {
                        q[tail++] = packXY(x, y);
                        continue;
                    }
                    const float pS = outCleanedProb[i];
                    if (pS < 0.55f) continue;
                    const float pR = hasRimHead ? rimClean[i] : 0.0f;

                    const bool notNeighborOutline = !(d2Nbr[i] <= blackRimKeepSq && d2Nbr[i] < d2F[i]);
                    const bool allowDarkSpike =
                        (!hasRimHead || pR >= 0.35f) &&
                        (luma[i] < 142u) &&
                        (d2F[i] <= darkSpikeReachSq) &&
                        (d2NonSpike[i] <= nonSpikeMaxSq) &&
                        notNeighborOutline;

                    const bool bristleGate = isBlackSurround || (hasRimHead && pR >= 0.55f);
                    const bool allowBlackBgBristle =
                        bristleGate &&
                        (d2F[i] <= bristleReachSq) &&
                        (d2Fwc[i] > foreignGuardSq) &&
                        ((luma[i] >= 142u && d2Dark[i] <= bristleEdgeDistSq) ||
                         (luma[i] < 142u && d2Bright72[i] <= bristleEdgeDistSq));

                    if (allowDarkSpike || allowBlackBgBristle) {
                        extendable[i] = 1u;
                    }
                }
            }

            while (head < tail) {
                const uint32_t packed = q[head++];
                const int32_t cx = unpackX(packed);
                const int32_t cy = unpackY(packed);
                const size_t cur = static_cast<size_t>(cy) * w + static_cast<size_t>(cx);
                if (cx > vx0 && !dilatedCore[cur - 1u] && extendable[cur - 1u]) {
                    dilatedCore[cur - 1u] = 1u;
                    q[tail++] = packXY(cx - 1, cy);
                }
                if (cx + 1 < vx1 && !dilatedCore[cur + 1u] && extendable[cur + 1u]) {
                    dilatedCore[cur + 1u] = 1u;
                    q[tail++] = packXY(cx + 1, cy);
                }
                if (cy > vy0 && !dilatedCore[cur - w] && extendable[cur - w]) {
                    dilatedCore[cur - w] = 1u;
                    q[tail++] = packXY(cx, cy - 1);
                }
                if (cy + 1 < vy1 && !dilatedCore[cur + w] && extendable[cur + w]) {
                    dilatedCore[cur + w] = 1u;
                    q[tail++] = packXY(cx, cy + 1);
                }
            }

            // Fill enclosed internal text holes without merging exterior.
            fillHolesSq(dilatedCore, size, keepFilledBuf.data(), workBufA.data(), queueBuf.data());
            barrierFloodSucceeded = true;
        } else {
            // Screen-tone / gray halftone thought-bubble fallback.
            int32_t rawSx = tx;
            int32_t rawSy = ty;
            if (!findNearestMaskPixelSq(binBuf.data(), size, tx, ty, seedSearchR, &rawSx, &rawSy)) {
                return BUBBLE_STATUS_NOT_FOUND;
            }
            const int32_t rawCompArea = floodFill4Sq(
                binBuf.data(), size, rawSx, rawSy, workBufB.data(), queueBuf.data(), nullptr);
            if (rawCompArea < minRawFallbackArea) {
                return BUBBLE_STATUS_NOT_FOUND;
            }
            double rawProbSum = 0.0;
            for (size_t i = 0u; i < planeN; ++i) {
                if (workBufB.data()[i]) {
                    rawProbSum += static_cast<double>(outCleanedProb[i]);
                }
            }
            const float rawMeanProb = static_cast<float>(rawProbSum / static_cast<double>(rawCompArea));
            if (rawMeanProb < 0.72f) {
                return BUBBLE_STATUS_NOT_FOUND;
            }
            fillHolesSq(workBufB.data(), size, keepFilledBuf.data(), workBufA.data(), queueBuf.data());
            barrierFloodSucceeded = false;
        }
    } else {
        int32_t sx = tx;
        int32_t sy = ty;
        const int32_t searchR = (guideRgba != nullptr) ? seedSearchR : roundHalfUp(64.0f * sRatio);
        if (!findNearestMaskPixelSq(binBuf.data(), size, tx, ty, searchR, &sx, &sy)) {
            return BUBBLE_STATUS_NOT_FOUND;
        }
        const int32_t compArea = floodFill4Sq(binBuf.data(), size, sx, sy, workBufB.data(), queueBuf.data(), nullptr);
        if (compArea < minCoreArea) {
            return BUBBLE_STATUS_NOT_FOUND;
        }
        fillHolesSq(workBufB.data(), size, keepFilledBuf.data(), workBufA.data(), queueBuf.data());
    }

    zeroU8OutsideRect(keepFilledBuf.data(), size, size, vx0, vy0, vx1, vy1);

    // 5. Stage-3 6-rule + R5 anti-sieve false-positive quality gates (resolution-scaled).
    const uint8_t* keepFilled = keepFilledBuf.data();
    int32_t filledArea = 0;
    int32_t rawPreFillArea = 0;
    int32_t highConfArea = 0;
    double probSum = 0.0;
    int32_t minX = last, minY = last, maxX = 0, maxY = 0;
    int32_t perim = 0;

    for (int32_t y = 0; y < size; ++y) {
        const size_t rowOff = static_cast<size_t>(y) * w;
        for (int32_t x = 0; x < size; ++x) {
            const size_t idx = rowOff + static_cast<size_t>(x);
            if (!keepFilled[idx]) continue;
            ++filledArea;
            if (binBuf.data()[idx]) ++rawPreFillArea;
            const float p = outCleanedProb[idx];
            probSum += static_cast<double>(p);
            if (p >= 0.75f) ++highConfArea;
            if (x < minX) minX = x;
            if (x > maxX) maxX = x;
            if (y < minY) minY = y;
            if (y > maxY) maxY = y;

            const bool isBoundary =
                (x == 0 || x == last || y == 0 || y == last) ||
                (!keepFilled[idx - 1u] || !keepFilled[idx + 1u] ||
                 !keepFilled[idx - w] || !keepFilled[idx + w]);
            if (isBoundary) ++perim;
        }
    }

    const int32_t minFilledArea = roundHalfUp(320.0f * sRatio2);
    if (filledArea < minFilledArea || maxX < minX || maxY < minY || perim <= 0) {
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

    const int32_t minLargeArea = roundHalfUp(2400.0f * sRatio2);
    const float minFillToBox =
        (filledArea >= minLargeArea && meanProb >= 0.70f && preFillSolidity >= 0.76f) ? 0.24f : 0.34f;

    if (preFillSolidity < 0.68f ||
        meanProb < 0.62f ||
        highConfRatio < 0.40f ||
        fillToBox < minFillToBox) {
        return BUBBLE_STATUS_NOT_FOUND;
    }

    if (compactness < 0.12f) {
        // R5 spiky-burst shaved-core compactness exemption (shaveR = roundHalfUp(3 * sRatio)).
        const int32_t minSpikyArea = roundHalfUp(640.0f * sRatio2);
        const int32_t minShavedArea = roundHalfUp(240.0f * sRatio2);
        const int32_t shaveR = roundHalfUp(3.0f * sRatio);
        const float shaveRSq = static_cast<float>(shaveR * shaveR);
        bool spikyBurstPassed = false;
        if (filledArea >= minSpikyArea && preFillSolidity >= 0.75f && meanProb >= 0.68f) {
            OwnedPodBuf<uint8_t> extMaskBuf;
            OwnedPodBuf<uint8_t> shavedBuf;
            OwnedPodBuf<float> dist2ExtBuf;
            if (!extMaskBuf.alloc(planeN) ||
                !shavedBuf.alloc(planeN) ||
                !dist2ExtBuf.alloc(planeN)) {
                return BUBBLE_STATUS_OOM;
            }
            uint8_t* extMask = extMaskBuf.data();
            for (size_t i = 0u; i < planeN; ++i) {
                extMask[i] = keepFilled[i] ? 0u : 1u;
            }
            const BubbleStatusC edtExtSt =
                computeSquaredEdt2d(extMask, size, size, dist2ExtBuf.data(), noCancel);
            if (edtExtSt != BUBBLE_STATUS_OK) return edtExtSt;

            uint8_t* shaved = shavedBuf.data();
            const float* dist2Ext = dist2ExtBuf.data();
            int32_t shavedArea = 0;
            for (int32_t y = 0; y < size; ++y) {
                const int32_t borderDy = minI32(y + 1, size - y);
                const size_t rowOff = static_cast<size_t>(y) * w;
                for (int32_t x = 0; x < size; ++x) {
                    const size_t idx = rowOff + static_cast<size_t>(x);
                    if (!keepFilled[idx]) {
                        shaved[idx] = 0u;
                        continue;
                    }
                    const int32_t borderD = minI32(minI32(x + 1, size - x), borderDy);
                    const float borderD2 = static_cast<float>(borderD * borderD);
                    const float effD2 = (dist2Ext[idx] < borderD2) ? dist2Ext[idx] : borderD2;
                    if (effD2 >= shaveRSq) {
                        shaved[idx] = 1u;
                        ++shavedArea;
                    } else {
                        shaved[idx] = 0u;
                    }
                }
            }

            if (shavedArea >= minShavedArea) {
                int32_t shavedPerim = 0;
                for (int32_t y = 0; y < size; ++y) {
                    const size_t rowOff = static_cast<size_t>(y) * w;
                    for (int32_t x = 0; x < size; ++x) {
                        const size_t idx = rowOff + static_cast<size_t>(x);
                        if (!shaved[idx]) continue;
                        const bool isBoundary =
                            (x == 0 || x == last || y == 0 || y == last) ||
                            (!shaved[idx - 1u] || !shaved[idx + 1u] ||
                             !shaved[idx - w] || !shaved[idx + w]);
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

    // 6. Foreign neighbor suppression (cleanedProb + synchronized cleanedRim).
    if (suppressForeign) {
        OwnedPodBuf<float> dist2Keep;
        if (!dist2Keep.alloc(planeN)) {
            return BUBBLE_STATUS_OOM;
        }
        const BubbleStatusC edtKeepSt =
            computeSquaredEdt2d(keepFilled, size, size, dist2Keep.data(), noCancel);
        if (edtKeepSt != BUBBLE_STATUS_OK) {
            return edtKeepSt;
        }
        const uint8_t* luma = barrierFloodSucceeded ? lumaBuf.data() : nullptr;
        const float* d2Flood = barrierFloodSucceeded ? dist2FloodBuf.data() : nullptr;
        const float* d2Fwc = barrierFloodSucceeded ? dist2FwcBuf.data() : nullptr;
        const float rimAttenSq = (2.0f * sRatio) * (2.0f * sRatio);
        for (size_t i = 0u; i < planeN; ++i) {
            if (keepFilled[i]) continue;
            const float d2k = dist2Keep.data()[i];
            const bool suppressWhite =
                (luma != nullptr && luma[i] >= 142u &&
                 (d2Fwc[i] <= foreignGuardSq ? (d2Flood[i] > whiteRimKeepSq) : (d2k > bristleHaloDistSq)));
            if (d2k > foreignKeepMaxDistSq || suppressWhite) {
                outCleanedProb[i] = 0.0f;
                if (outCleanedRimOrNull) outCleanedRimOrNull[i] = 0.0f;
            } else if (outCleanedRimOrNull && d2k > rimAttenSq) {
                outCleanedRimOrNull[i] = 0.0f;
            }
        }
    }

    zeroFloatOutsideRect(outCleanedProb, size, size, vx0, vy0, vx1, vy1);
    if (outCleanedRimOrNull) {
        zeroFloatOutsideRect(outCleanedRimOrNull, size, size, vx0, vy0, vx1, vy1);
    }

    const int32_t pad = clampI32(marginPx, 0, roundHalfUp(24.0f * sRatio));
    outBounds->minX = maxI32(vx0, minX - pad);
    outBounds->minY = maxI32(vy0, minY - pad);
    outBounds->maxX = minI32(vx1, maxX + 1 + pad);
    outBounds->maxY = minI32(vy1, maxY + 1 + pad);
    outBounds->area = filledArea;
    outBounds->isDarkBubble = detectedDarkBubble ? 1u : 0u;
    return BUBBLE_STATUS_OK;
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
    return extractTightBubbleBoundsWithBarrierClipped(
        inOutProb256x256,
        nullptr,
        guideRgba256,
        guideStrideBytes,
        kInputSize256,
        invertLuma,
        isDarkBubble,
        tapX256,
        tapY256,
        probThreshold,
        marginPx,
        suppressForeign,
        validX0,
        validY0,
        validX1,
        validY1,
        inOutProb256x256,
        nullptr,
        outBounds);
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
        kInputSize256,
        kInputSize256,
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

BubbleStatusC refineStickerAlphaStage4Dual(
    const float* guideLuma01,
    const float* upsampledPOrNull,
    const float* upsampledRimOrNull,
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

    if (isDarkBubble == 0u) {
        const float maxDim = static_cast<float>(maxI32(width, height));
        const float maxHalfThick = clampF(0.022f * maxDim, 7.0f, 16.0f);
        const float maxHalfThickSq = maxHalfThick * maxHalfThick;

        // Compute d2NonDark when upsampled probability guidance is supplied (for Guardrail B-2 & R10).
        OwnedPodBuf<float> dist2NonDarkBuf;
        const float* d2NonDark = nullptr;
        if (upsampledPOrNull != nullptr) {
            OwnedPodBuf<uint8_t> nonDarkMask;
            if (!nonDarkMask.alloc(n) || !dist2NonDarkBuf.alloc(n)) return BUBBLE_STATUS_OOM;
            for (size_t i = 0u; i < n; ++i) {
                nonDarkMask.data()[i] = (guideLuma01[i] >= 0.58f) ? 1u : 0u;
            }
            BubbleStatusC edtSt = computeSquaredEdt2d(nonDarkMask.data(), width, height, dist2NonDarkBuf.data(), cancel);
            if (edtSt != BUBBLE_STATUS_OK) return edtSt;
            d2NonDark = dist2NonDarkBuf.data();

            // Guardrail B-2: Dual-head equal-luminance black-background rim foreground floor (`fgFloor`)
            // injected BEFORE shaveExternalDarkSpikes so black-on-black bubble rims never wash out.
            if (upsampledRimOrNull != nullptr) {
                for (size_t i = 0u; i < n; ++i) {
                    if (upsampledPOrNull[i] >= 0.56f &&
                        upsampledRimOrNull[i] >= 0.45f &&
                        d2NonDark[i] <= maxHalfThickSq) {
                        const float t = clampF((upsampledPOrNull[i] - 0.56f) * 3.2f, 0.0f, 1.0f);
                        const uint8_t fgFloor = roundClampU8(t * 255.0f);
                        if (fgFloor > inOutAlphaU8[i]) {
                            inOutAlphaU8[i] = fgFloor;
                        }
                    }
                }
            }
        }

        // Step 1 (R10): White-core distance-anchored shaving of external dark hair/sofa/panel spikes,
        // dynamically protecting thin high-confidence bubble spikes up to maxSpikePx while keeping
        // thick/foreign dark hair shaved tightly to maxRimBase.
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

            const float maxRimBase = clampF(0.013f * maxDim, 4.5f, 8.5f);
            const float maxSpikePx = clampF(0.070f * maxDim, 18.0f, 48.0f);
            const float featherPx = 2.0f;

            for (size_t i = 0u; i < n; ++i) {
                const uint8_t a = inOutAlphaU8[i];
                if (a == 0u) continue;
                if (guideLuma01[i] < 0.58f) {
                    float effMaxRim = maxRimBase;
                    if (upsampledPOrNull != nullptr &&
                        d2NonDark != nullptr &&
                        d2NonDark[i] <= maxHalfThickSq &&
                        upsampledPOrNull[i] >= 0.58f &&
                        (upsampledRimOrNull == nullptr || upsampledRimOrNull[i] >= 0.35f)) {
                        const float tProb = clampF((upsampledPOrNull[i] - 0.58f) * (1.0f / 0.32f), 0.0f, 1.0f);
                        effMaxRim = maxRimBase + (maxSpikePx - maxRimBase) * tProb;
                    }
                    const float hardCutPx = effMaxRim + featherPx;
                    const float d2 = dist2Buf.data()[i];
                    if (d2 >= hardCutPx * hardCutPx) {
                        inOutAlphaU8[i] = 0u;
                    } else if (d2 > effMaxRim * effMaxRim) {
                        const float dist = sqrtf(d2);
                        const float t = clampF((hardCutPx - dist) * (1.0f / featherPx), 0.0f, 1.0f);
                        inOutAlphaU8[i] = roundClampU8(static_cast<float>(a) * t);
                    }
                }
            }
        }
    }

    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    // Step 2: AA-preserving interior hole fill.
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
            q[tail++] = packXY(x, y);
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
        const int32_t cx = unpackX(packed);
        const int32_t cy = unpackY(packed);
        const size_t cur = static_cast<size_t>(cy) * w + static_cast<size_t>(cx);

        if (cx > 0 && inOutAlphaU8[cur - 1u] < 180u && !ext[cur - 1u]) {
            ext[cur - 1u] = 1u;
            q[tail++] = packXY(cx - 1, cy);
        }
        if (cx + 1 < width && inOutAlphaU8[cur + 1u] < 180u && !ext[cur + 1u]) {
            ext[cur + 1u] = 1u;
            q[tail++] = packXY(cx + 1, cy);
        }
        if (cy > 0 && inOutAlphaU8[cur - w] < 180u && !ext[cur - w]) {
            ext[cur - w] = 1u;
            q[tail++] = packXY(cx, cy - 1);
        }
        if (cy + 1 < height && inOutAlphaU8[cur + w] < 180u && !ext[cur + w]) {
            ext[cur + w] = 1u;
            q[tail++] = packXY(cx, cy + 1);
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

BubbleStatusC refineStickerAlphaStage4(
    const float* guideLuma01,
    uint8_t* inOutAlphaU8,
    int32_t width,
    int32_t height,
    uint8_t isDarkBubble,
    BubbleCancelFn cancelFn,
    void* cancelCtx) {
    return refineStickerAlphaStage4Dual(
        guideLuma01, nullptr, nullptr, inOutAlphaU8, width, height, isDarkBubble, cancelFn, cancelCtx);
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
        bufA.data()[i] = g * g;
        bufB.data()[i] = g * p;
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
                px[0] = premultiplyU8(px[0], maskA);
                px[1] = premultiplyU8(px[1], maskA);
                px[2] = premultiplyU8(px[2], maskA);
                px[3] = premultiplyU8(px[3], maskA);
            }
        }
    }
    return BUBBLE_STATUS_OK;
}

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
    void* cancelCtx) {
    if (!guideUncoloredRgba || !inOutForegroundRgba || !probStickerGrid || !isSupportedModelSize(gridSize)) {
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

    const bool hasRim = (probRimGridOrNull != nullptr);
    OwnedPodBuf<float> guideLuma01;
    OwnedPodBuf<float> probCrop;
    OwnedPodBuf<float> rimCrop;
    OwnedPodBuf<uint8_t> snappedAlpha;
    if (!guideLuma01.alloc(n) || !probCrop.alloc(n) || !snappedAlpha.alloc(n)) {
        return BUBBLE_STATUS_OOM;
    }
    if (hasRim && !rimCrop.alloc(n)) {
        return BUBBLE_STATUS_OOM;
    }

    const float inv255 = 1.0f / 255.0f;
    const float spanX = maskRight - maskLeft;
    const float spanY = maskBottom - maskTop;
    const float invW = 1.0f / static_cast<float>(width);
    const float invH = 1.0f / static_cast<float>(height);
    const int32_t gLast = gridSize - 1;
    const float gMaxF = static_cast<float>(gLast);
    const size_t gW = static_cast<size_t>(gridSize);

    // 1. Extract uncolored BT.709 guide luma and bilinearly resample probSticker (and optional probRim).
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
                if (hasRim) rimCrop.data()[idx] = 0.0f;
                continue;
            }
            const float mx = maskLeft + (static_cast<float>(x) + 0.5f) * invW * spanX - 0.5f;
            if (mx < -0.5f || my < -0.5f || mx > gMaxF + 0.5f || my > gMaxF + 0.5f) {
                probCrop.data()[idx] = 0.0f;
                if (hasRim) rimCrop.data()[idx] = 0.0f;
            } else {
                const float cmx = clampF(mx, 0.0f, gMaxF);
                const float cmy = clampF(my, 0.0f, gMaxF);
                const int32_t x0 = static_cast<int32_t>(floorf(cmx));
                const int32_t y0 = static_cast<int32_t>(floorf(cmy));
                const int32_t x1 = minI32(x0 + 1, gLast);
                const int32_t y1 = minI32(y0 + 1, gLast);
                const float wx = cmx - static_cast<float>(x0);
                const float wy = cmy - static_cast<float>(y0);
                const size_t row0 = static_cast<size_t>(y0) * gW;
                const size_t row1 = static_cast<size_t>(y1) * gW;
                const float p00 = probStickerGrid[row0 + static_cast<size_t>(x0)];
                const float p10 = probStickerGrid[row0 + static_cast<size_t>(x1)];
                const float p01 = probStickerGrid[row1 + static_cast<size_t>(x0)];
                const float p11 = probStickerGrid[row1 + static_cast<size_t>(x1)];
                const float top = p00 * (1.0f - wx) + p10 * wx;
                const float bot = p01 * (1.0f - wx) + p11 * wx;
                probCrop.data()[idx] = clampF(top * (1.0f - wy) + bot * wy, 0.0f, 1.0f);

                if (hasRim) {
                    const float r00 = probRimGridOrNull[row0 + static_cast<size_t>(x0)];
                    const float r10 = probRimGridOrNull[row0 + static_cast<size_t>(x1)];
                    const float r01 = probRimGridOrNull[row1 + static_cast<size_t>(x0)];
                    const float r11 = probRimGridOrNull[row1 + static_cast<size_t>(x1)];
                    const float rTop = r00 * (1.0f - wx) + r10 * wx;
                    const float rBot = r01 * (1.0f - wx) + r11 * wx;
                    rimCrop.data()[idx] = clampF(rTop * (1.0f - wy) + rBot * wy, 0.0f, 1.0f);
                }
            }
        }
    }

    auto runClippedGuidedFilter = [&](int32_t radius, uint8_t* outAlpha) noexcept -> BubbleStatusC {
        const bool isClipped = (vx0 > 0 || vy0 > 0 || vx1 < width || vy1 < height);
        if (!isClipped) {
            return guidedFilterSnapMaskToNativeCrop(
                guideLuma01.data(), probCrop.data(), width, height, radius, 1.0e-3f,
                outAlpha, cancelFn, cancelCtx);
        }
        memset(outAlpha, 0, n);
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
        BubbleStatusC stLocal = guidedFilterSnapMaskToNativeCrop(
            subGuide.data(), subProb.data(), subW, subH, radius, 1.0e-3f,
            subAlpha.data(), cancelFn, cancelCtx);
        if (stLocal == BUBBLE_STATUS_OK) {
            for (int32_t sy = 0; sy < subH; ++sy) {
                const size_t dstOff = static_cast<size_t>(vy0 + sy) * static_cast<size_t>(width) + static_cast<size_t>(vx0);
                const size_t srcOff = static_cast<size_t>(sy) * static_cast<size_t>(subW);
                memcpy(outAlpha + dstOff, subAlpha.data() + srcOff, static_cast<size_t>(subW));
            }
        }
        return stLocal;
    };

    // 2. Primary Fast Guided Filter (r=4, eps=1e-3f) using strictly uncolored guide luma.
    BubbleStatusC st = runClippedGuidedFilter(4, snappedAlpha.data());
    if (st != BUBBLE_STATUS_OK) return st;

    // 2b. Guardrail B-1: Dual-head selective sharp r=1 rescue ONLY on high-confidence dark rim/spike pixels!
    if (isDarkBubble == 0u && hasRim) {
        OwnedPodBuf<uint8_t> alphaSharp;
        if (!alphaSharp.alloc(n)) return BUBBLE_STATUS_OOM;
        st = runClippedGuidedFilter(1, alphaSharp.data());
        if (st != BUBBLE_STATUS_OK) return st;
        const float* pCrop = probCrop.data();
        const float* rCrop = rimCrop.data();
        const float* gLuma = guideLuma01.data();
        uint8_t* alphaOut = snappedAlpha.data();
        for (int32_t y = vy0; y < vy1; ++y) {
            const size_t rowOff = static_cast<size_t>(y) * static_cast<size_t>(width);
            for (int32_t x = vx0; x < vx1; ++x) {
                const size_t i = rowOff + static_cast<size_t>(x);
                if (pCrop[i] >= 0.58f && rCrop[i] >= 0.42f && gLuma[i] < 0.52f) {
                    if (alphaSharp.data()[i] > alphaOut[i]) {
                        alphaOut[i] = alphaSharp.data()[i];
                    }
                }
            }
        }
    }

    // 3. Enforce clean transparent guard border so drop shadow / e-ink moat never clips at canvas edge.
    const int32_t guard = clampI32(guardMarginPx, 0, minI32(width, height) / 3);
    auto enforceGuardMargin = [&]() noexcept {
        if (guard <= 0) return;
        for (int32_t y = 0; y < height; ++y) {
            uint8_t* aRow = snappedAlpha.data() + static_cast<size_t>(y) * static_cast<size_t>(width);
            if (y < guard || y >= height - guard) {
                memset(aRow, 0, static_cast<size_t>(width));
            } else {
                memset(aRow, 0, static_cast<size_t>(guard));
                memset(aRow + (width - guard), 0, static_cast<size_t>(guard));
            }
        }
    };
    enforceGuardMargin();

    // 4. Stage-4 (Guardrail B-2 fgFloor + R10 dynamic spike-protected dark shave + AA-preserving hole fill),
    //    then re-clamp guard margin and off-page alpha to 0.
    st = refineStickerAlphaStage4Dual(
        guideLuma01.data(),
        probCrop.data(),
        hasRim ? rimCrop.data() : nullptr,
        snappedAlpha.data(),
        width,
        height,
        isDarkBubble,
        cancelFn,
        cancelCtx);
    if (st != BUBBLE_STATUS_OK) return st;
    enforceGuardMargin();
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
    return applyGuidedStickerCutoutRgbaDualClipped(
        guideUncoloredRgba,
        guideStrideBytes,
        inOutForegroundRgba,
        fgStrideBytes,
        outShadowRgbaOrNull,
        shadowStrideBytes,
        width,
        height,
        mask256x256,
        nullptr,
        kInputSize256,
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
        validX0,
        validY0,
        validX1,
        validY1,
        cancelFn,
        cancelCtx);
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
