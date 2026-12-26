/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// 100% pure C++17 zero-STL, zero-exception, zero-RTTI, zero-JNI/Android
// implementation of BubbleMicroUNet v2/v3/v4/v5 (dynamic arch=2, dual-head arch=3,
// 5-ch+MHSA+W8A32 arch=4, and 5-ch+MHSA+StripDW15x1/1x15+W8A8 zero-bloat arch=5),
// L1-tiled 1x1 FP32 & symmetric W8A8 pointwise kernels, ARM NEON / WASM SIMD128 / SSE / scalar parity,
// sleeping Android arm64 pthread pool (0-LSB deterministic), R6..R11 + Guardrail A/B,
// Fast Guided Filter, contour drop shadow, e-ink pure B&W moat/outline sticker
// composer, and classic CV fallback kernel.
//
// ARMv7 Cortex-A9 safety —: strictly uses vmulq_f32 + vaddq_f32 (NEVER vfmaq_f32),
// avoids 64-bit integer divisions and runtime integer divisions in hot loops.

// INVARIANT(§6.12, §6.15)

#if defined(__clang__)
#pragma clang fp contract(off)
#elif defined(__GNUC__)
#pragma GCC optimize("fp-contract=off")
#else
#pragma STDC FP_CONTRACT OFF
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
[[maybe_unused]] static inline double floorD(double x) noexcept { return __builtin_floor(x); }
[[maybe_unused]] static inline float ceilf(float x) noexcept { return __builtin_ceilf(x); }
[[maybe_unused]] static inline float fabsf(float x) noexcept { return __builtin_fabsf(x); }
[[maybe_unused]] static inline bool isfinite(float x) noexcept { return __builtin_isfinite(x); }
#else
#include <math.h>
#include <stddef.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
[[maybe_unused]] static inline double floorD(double x) noexcept { return floor(x); }
#endif

#if defined(__ARM_NEON) || defined(__aarch64__)
#include <arm_neon.h>
#elif defined(__wasm_simd128__)
#include <wasm_simd128.h>
#elif defined(__SSE4_1__)
#include <smmintrin.h>
#elif defined(__SSE2__)
#include <emmintrin.h>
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
constexpr size_t kPwStripPx = 48u;  // 6 x 8px L1-strip for register-resident 4ocx8px PW1x1 microkernel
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

inline bool addOverflowSize(size_t a, size_t b, size_t* out) noexcept {
    if (a > SIZE_MAX - b) {
        return true;
    }
    if (out) *out = a + b;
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

    T* release() noexcept {
        T* out = ptr_;
        ptr_ = nullptr;
        count_ = 0u;
        return out;
    }

private:
    T* ptr_;
    size_t count_;
};

inline int32_t minI32(int32_t a, int32_t b) noexcept { return a < b ? a : b; }
inline int32_t maxI32(int32_t a, int32_t b) noexcept { return a > b ? a : b; }
inline int32_t absI32(int32_t a) noexcept { return a < 0 ? -a : a; }
inline size_t maxSize(size_t a, size_t b) noexcept { return a > b ? a : b; }
inline int32_t clampI32(int32_t v, int32_t lo, int32_t hi) noexcept {
    return v < lo ? lo : (v > hi ? hi : v);
}
inline int32_t roundHalfUp(float x) noexcept {
    if (!isfinite(x)) return 0;
    if (x <= -2147483520.0f) return INT32_MIN;
    if (x >= 2147483520.0f) return INT32_MAX;
    return static_cast<int32_t>(floorf(x + 0.5f));
}

inline uint32_t packXY(int32_t x, int32_t y) noexcept {
    return (static_cast<uint32_t>(y) << 16) | static_cast<uint32_t>(x & 0xFFFF);
}
inline int32_t unpackX(uint32_t p) noexcept { return static_cast<int32_t>(p & 0xFFFFu); }
inline int32_t unpackY(uint32_t p) noexcept { return static_cast<int32_t>(p >> 16); }

inline bool isSupportedArch3Size(int32_t s) noexcept {
    return s == 256 || s == 320;
}

inline bool isSupportedModelSize(int32_t s) noexcept {
    return s == 256 || s == 320 || s == 384;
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

inline float maxF(float a, float b) noexcept { return a > b ? a : b; }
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
    bubbleMicroUNetShutdownThreadPool();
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
    pthread_mutex_lock(&gPoolMu);
    const bool poolShutDown = gPoolShutdown;
    pthread_mutex_unlock(&gPoolMu);
    if (poolShutDown) {
        pthread_mutex_unlock(&gPoolDispatchMu);
        for (int32_t i = 0; i < totalItems; ++i) {
            fn(ctx, i, 0);
        }
        return;
    }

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

inline float quietNanF() noexcept {
    return __builtin_nanf("");
}

#if defined(__wasm_simd128__)
// Scalar twin of expf4Wasm (exact same 2-step Cody-Waite f32 Estrin op sequence)
// so WASM border/tail lanes match interior SIMD128 lanes to 0 ULP.
static inline float expfFastCw6WasmScalar(float x) noexcept {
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
#endif

inline float siluScalar(float x) noexcept {
    if (!isfinite(x)) return quietNanF();
    if (x <= -80.0f) return 0.0f;
    if (x >= 80.0f) return 80.0f;
#if defined(__wasm_simd128__)
    return x / (1.0f + expfFastCw6WasmScalar(-x));
#else
    return x / (1.0f + expf(-x));
#endif
}

inline float sigmoidScalar(float x) noexcept {
    if (!isfinite(x)) return quietNanF();
    if (x <= -80.0f) return 0.0f;
    if (x >= 80.0f) return 1.0f;
#if defined(__wasm_simd128__)
    return 1.0f / (1.0f + expfFastCw6WasmScalar(-x));
#else
    return 1.0f / (1.0f + expf(-x));
#endif
}

#if defined(__wasm_simd128__)
// High-throughput f32x4 2-step Cody-Waite expf (<= 1 ULP vs scalar expf for |x| < 80, zero FMA).
// Uses exact 13-bit ln2Hi (k * ln2Hi exact in float32 for |k| <= 127) + ln2Lo remainder +
// degree-6 Remez minimax polynomial evaluated in Estrin form for high ILP on V8/JSC WASM SIMD128.
static inline v128_t expf4Wasm(v128_t x) noexcept {
    const v128_t vInvLn2 = wasm_f32x4_splat(1.4426950408889634f);
    const v128_t vLn2Hi = wasm_f32x4_splat(0.693145751953125f);      // 0x3f317200 (exact 13-bit mantissa)
    const v128_t vLn2Lo = wasm_f32x4_splat(1.4286068203094172e-6f);  // 0x35bfbe8e
    const v128_t vHalf = wasm_f32x4_splat(0.5f);
    const v128_t vOne = wasm_f32x4_splat(1.0f);

    const v128_t kf = wasm_f32x4_floor(wasm_f32x4_add(wasm_f32x4_mul(x, vInvLn2), vHalf));
    const v128_t r = wasm_f32x4_sub(
        wasm_f32x4_sub(x, wasm_f32x4_mul(kf, vLn2Hi)),
        wasm_f32x4_mul(kf, vLn2Lo));

    const v128_t r2 = wasm_f32x4_mul(r, r);
    const v128_t p01 = wasm_f32x4_add(vOne, r);
    const v128_t p23 = wasm_f32x4_add(vHalf, wasm_f32x4_mul(wasm_f32x4_splat(0.166664720f), r));
    const v128_t p45 = wasm_f32x4_add(
        wasm_f32x4_splat(0.0416666418f),
        wasm_f32x4_mul(wasm_f32x4_splat(0.0083755255f), r));
    const v128_t p456 = wasm_f32x4_add(p45, wasm_f32x4_mul(wasm_f32x4_splat(0.0013888949f), r2));
    const v128_t p = wasm_f32x4_add(
        p01,
        wasm_f32x4_mul(r2, wasm_f32x4_add(p23, wasm_f32x4_mul(r2, p456))));

    const v128_t ki = wasm_i32x4_trunc_sat_f32x4(kf);
    const v128_t scale = wasm_i32x4_shl(wasm_i32x4_add(ki, wasm_i32x4_splat(127)), 23u);
    return wasm_f32x4_mul(p, scale);
}

static inline v128_t silu4Wasm(v128_t x) noexcept {
    const v128_t inRange = wasm_v128_and(
        wasm_f32x4_gt(x, wasm_f32x4_splat(-80.0f)),
        wasm_f32x4_lt(x, wasm_f32x4_splat(80.0f)));
    if (__builtin_expect(wasm_i32x4_bitmask(inRange) != 0xF, 0)) {
        alignas(16) float tmp[4];
        wasm_v128_store(tmp, x);
        tmp[0] = siluScalar(tmp[0]);
        tmp[1] = siluScalar(tmp[1]);
        tmp[2] = siluScalar(tmp[2]);
        tmp[3] = siluScalar(tmp[3]);
        return wasm_v128_load(tmp);
    }
    const v128_t e4 = expf4Wasm(wasm_f32x4_neg(x));
    return wasm_f32x4_div(x, wasm_f32x4_add(wasm_f32x4_splat(1.0f), e4));
}

static inline v128_t sigmoid4Wasm(v128_t x) noexcept {
    const v128_t inRange = wasm_v128_and(
        wasm_f32x4_gt(x, wasm_f32x4_splat(-80.0f)),
        wasm_f32x4_lt(x, wasm_f32x4_splat(80.0f)));
    if (__builtin_expect(wasm_i32x4_bitmask(inRange) != 0xF, 0)) {
        alignas(16) float tmp[4];
        wasm_v128_store(tmp, x);
        tmp[0] = sigmoidScalar(tmp[0]);
        tmp[1] = sigmoidScalar(tmp[1]);
        tmp[2] = sigmoidScalar(tmp[2]);
        tmp[3] = sigmoidScalar(tmp[3]);
        return wasm_v128_load(tmp);
    }
    const v128_t e4 = expf4Wasm(wasm_f32x4_neg(x));
    const v128_t vOne = wasm_f32x4_splat(1.0f);
    return wasm_f32x4_div(vOne, wasm_f32x4_add(vOne, e4));
}

static inline void storePwBlock8WasmFull(
    float* dst,
    const float* resX,
    v128_t a0,
    v128_t a1,
    int32_t mode) noexcept {
    if (mode == 1) {
        a0 = silu4Wasm(wasm_f32x4_add(wasm_v128_load(resX + 0u), a0));
        a1 = silu4Wasm(wasm_f32x4_add(wasm_v128_load(resX + 4u), a1));
    } else if (mode == 2) {
        a0 = sigmoid4Wasm(a0);
        a1 = sigmoid4Wasm(a1);
    } else if (mode == 4) {
        a0 = wasm_f32x4_add(wasm_v128_load(resX + 0u), a0);
        a1 = wasm_f32x4_add(wasm_v128_load(resX + 4u), a1);
    } else if (mode != 3) {
        a0 = silu4Wasm(a0);
        a1 = silu4Wasm(a1);
    }
    wasm_v128_store(dst + 0u, a0);
    wasm_v128_store(dst + 4u, a1);
}

static inline void storePwBlock4WasmFull(
    float* dst,
    const float* resX,
    v128_t a0,
    int32_t mode) noexcept {
    if (mode == 1) {
        a0 = silu4Wasm(wasm_f32x4_add(wasm_v128_load(resX), a0));
    } else if (mode == 2) {
        a0 = sigmoid4Wasm(a0);
    } else if (mode == 4) {
        a0 = wasm_f32x4_add(wasm_v128_load(resX), a0);
    } else if (mode != 3) {
        a0 = silu4Wasm(a0);
    }
    wasm_v128_store(dst, a0);
}
#endif

// Deterministic pure-C++17 sin/cos via f64 quadrant reduction + degree-9/10 Horner polynomial.
// Guarantees <= 1 ULP accuracy across PosEmbed domain with ZERO libm sinf/cosf WASM imports.
static inline void maSinCos(float x, float* outSin, float* outCos) noexcept {
    if (!isfinite(x)) {
        *outSin = 0.0f;
        *outCos = 1.0f;
        return;
    }
    constexpr double kInvHalfPi = 0.636619772367581343075535053490057448;
    constexpr double kHalfPiHi = 1.570796326794896557998981734272092581;
    constexpr double kHalfPiLo = 6.123233995736766035868820147291983023e-17;

    const double xd = static_cast<double>(x);
    const double kd = floorD(xd * kInvHalfPi + 0.5);
    const double r = (xd - kd * kHalfPiHi) - kd * kHalfPiLo;
    const double r2 = r * r;

    // Degree-9 odd polynomial for sin(r) on |r| <= pi/4 (max err < 2e-9 in f64).
    double sp = 1.0 / 362880.0;
    sp = sp * r2 - 1.0 / 5040.0;
    sp = sp * r2 + 1.0 / 120.0;
    sp = sp * r2 - 1.0 / 6.0;
    sp = sp * r2 + 1.0;
    const double s = r * sp;

    // Degree-10 even polynomial for cos(r) on |r| <= pi/4 (max err < 2e-10 in f64).
    double c = -1.0 / 3628800.0;
    c = c * r2 + 1.0 / 40320.0;
    c = c * r2 - 1.0 / 720.0;
    c = c * r2 + 1.0 / 24.0;
    c = c * r2 - 0.5;
    c = c * r2 + 1.0;

    const double qWrap = kd - floorD(kd * 0.25) * 4.0;
    const int32_t q = static_cast<int32_t>(qWrap) & 3;
    double resS = 0.0;
    double resC = 0.0;
    switch (q) {
        case 0:
            resS = s;
            resC = c;
            break;
        case 1:
            resS = c;
            resC = -s;
            break;
        case 2:
            resS = -s;
            resC = -c;
            break;
        default:
            resS = -c;
            resC = s;
            break;
    }
    *outSin = static_cast<float>(resS);
    *outCos = static_cast<float>(resC);
}

// Contiguous dot product strictly using mul + add (NEVER FMA for Cortex-A9 & 3-backend parity).
inline float dotPlane(const float* a, const float* b, size_t n) noexcept {
#if defined(__ARM_NEON) || defined(__aarch64__)
    float32x4_t acc0 = vdupq_n_f32(0.0f);
    float32x4_t acc1 = vdupq_n_f32(0.0f);
    size_t i = 0u;
    for (; i + 8u <= n; i += 8u) {
        acc0 = vaddq_f32(acc0, vmulq_f32(vld1q_f32(a + i), vld1q_f32(b + i)));
        acc1 = vaddq_f32(acc1, vmulq_f32(vld1q_f32(a + i + 4u), vld1q_f32(b + i + 4u)));
    }
    for (; i + 4u <= n; i += 4u) {
        acc0 = vaddq_f32(acc0, vmulq_f32(vld1q_f32(a + i), vld1q_f32(b + i)));
    }
    const float32x4_t acc = vaddq_f32(acc0, acc1);
    float tmp[4];
    vst1q_f32(tmp, acc);
    float sum = (tmp[0] + tmp[1]) + (tmp[2] + tmp[3]);
    for (; i < n; ++i) {
        sum += a[i] * b[i];
    }
    return sum;
#elif defined(__wasm_simd128__)
    v128_t acc0 = wasm_f32x4_splat(0.0f);
    v128_t acc1 = wasm_f32x4_splat(0.0f);
    size_t i = 0u;
    for (; i + 8u <= n; i += 8u) {
        acc0 = wasm_f32x4_add(acc0, wasm_f32x4_mul(wasm_v128_load(a + i), wasm_v128_load(b + i)));
        acc1 = wasm_f32x4_add(acc1, wasm_f32x4_mul(wasm_v128_load(a + i + 4u), wasm_v128_load(b + i + 4u)));
    }
    for (; i + 4u <= n; i += 4u) {
        acc0 = wasm_f32x4_add(acc0, wasm_f32x4_mul(wasm_v128_load(a + i), wasm_v128_load(b + i)));
    }
    const v128_t acc = wasm_f32x4_add(acc0, acc1);
    float tmp[4];
    wasm_v128_store(tmp, acc);
    float sum = (tmp[0] + tmp[1]) + (tmp[2] + tmp[3]);
    for (; i < n; ++i) {
        sum += a[i] * b[i];
    }
    return sum;
#else
    float acc0[4] = {0.0f, 0.0f, 0.0f, 0.0f};
    float acc1[4] = {0.0f, 0.0f, 0.0f, 0.0f};
    size_t i = 0u;
    for (; i + 8u <= n; i += 8u) {
        acc0[0] += a[i + 0u] * b[i + 0u];
        acc0[1] += a[i + 1u] * b[i + 1u];
        acc0[2] += a[i + 2u] * b[i + 2u];
        acc0[3] += a[i + 3u] * b[i + 3u];
        acc1[0] += a[i + 4u] * b[i + 4u];
        acc1[1] += a[i + 5u] * b[i + 5u];
        acc1[2] += a[i + 6u] * b[i + 6u];
        acc1[3] += a[i + 7u] * b[i + 7u];
    }
    for (; i + 4u <= n; i += 4u) {
        acc0[0] += a[i + 0u] * b[i + 0u];
        acc0[1] += a[i + 1u] * b[i + 1u];
        acc0[2] += a[i + 2u] * b[i + 2u];
        acc0[3] += a[i + 3u] * b[i + 3u];
    }
    const float tmp[4] = {
        acc0[0] + acc1[0],
        acc0[1] + acc1[1],
        acc0[2] + acc1[2],
        acc0[3] + acc1[3],
    };
    float sum = (tmp[0] + tmp[1]) + (tmp[2] + tmp[3]);
    for (; i < n; ++i) {
        sum += a[i] * b[i];
    }
    return sum;
#endif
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

// Single-channel 3x3 depthwise convolution (pad=dilation, stride=1 or 2, dilation>=1) + bias (+ optional SiLU).
template <bool kApplySilu>
static void dwConv3x3Plane(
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

    auto finishVal = [](float v) noexcept -> float {
        return kApplySilu ? siluScalar(v) : v;
    };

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
                outRow[x] = finishVal(acc);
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
                    if (kApplySilu) {
                        float tmp[4];
                        vst1q_f32(tmp, acc);
                        outRow[x + 0] = siluScalar(tmp[0]);
                        outRow[x + 1] = siluScalar(tmp[1]);
                        outRow[x + 2] = siluScalar(tmp[2]);
                        outRow[x + 3] = siluScalar(tmp[3]);
                    } else {
                        vst1q_f32(outRow + x, acc);
                    }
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
                    wasm_v128_store(outRow + x, kApplySilu ? silu4Wasm(acc) : acc);
                }
#endif
                for (; x < xLimit; ++x) {
                    const float acc = bias +
                                      r0[x - d] * k00 + r0[x] * k01 + r0[x + d] * k02 +
                                      r1[x - d] * k10 + r1[x] * k11 + r1[x + d] * k12 +
                                      r2[x - d] * k20 + r2[x] * k21 + r2[x + d] * k22;
                    outRow[x] = finishVal(acc);
                }
            } else {
                for (int32_t x = d; x < outW - d; ++x) {
                    float acc = bias;
                    if (hasTop) acc += r0[x - d] * k00 + r0[x] * k01 + r0[x + d] * k02;
                    acc += r1[x - d] * k10 + r1[x] * k11 + r1[x + d] * k12;
                    if (hasBot) acc += r2[x - d] * k20 + r2[x] * k21 + r2[x + d] * k22;
                    outRow[x] = finishVal(acc);
                }
            }

            // Right border [outW - d .. outW - 1]
            for (int32_t x = outW - d; x < outW; ++x) {
                float acc = bias;
                if (hasTop) acc += r0[x - d] * k00 + r0[x] * k01;
                acc += r1[x - d] * k10 + r1[x] * k11;
                if (hasBot) acc += r2[x - d] * k20 + r2[x] * k21;
                outRow[x] = finishVal(acc);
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
            outRow[ox] = finishVal(acc);
        }
    }
}

static inline void dwConv3x3SiluPlane(
    const float* src,
    int32_t inH,
    int32_t inW,
    int32_t stride,
    int32_t dilation,
    const float* k3x3,
    float bias,
    float* dst) noexcept {
    dwConv3x3Plane<true>(src, inH, inW, stride, dilation, k3x3, bias, dst);
}

static inline void dwConv3x3LinearPlane(
    const float* src,
    int32_t inH,
    int32_t inW,
    int32_t stride,
    int32_t dilation,
    const float* k3x3,
    float bias,
    float* dst) noexcept {
    dwConv3x3Plane<false>(src, inH, inW, stride, dilation, k3x3, bias, dst);
}

// Single-channel 15x1 vertical StripDW residual add (zero-padded padY = 7):
//   inOutDst[y, x] += bias + sum_{ky=-7..+7, 0<=y+ky<H} src[y+ky, x] * k15[ky+7]
// Strictly evaluates non-fused mul-then-add in ky = -7..+7 order for 0 ULP parity
// across scalar, ARM NEON, and WASM SIMD128.
static void stripDw15x1AddPlane(
    const float* src,
    int32_t H,
    int32_t W,
    const float* k15,
    float bias,
    float* inOutDst) noexcept {
    for (int32_t y = 0; y < H; ++y) {
        const float* rowPtrs[15];
        float rowWeights[15];
        int32_t validTaps = 0;
        for (int32_t ky = -7; ky <= 7; ++ky) {
            const int32_t ry = y + ky;
            if (ry >= 0 && ry < H) {
                rowPtrs[validTaps] = src + static_cast<size_t>(ry) * static_cast<size_t>(W);
                rowWeights[validTaps] = k15[ky + 7];
                ++validTaps;
            }
        }

        float* dstRow = inOutDst + static_cast<size_t>(y) * static_cast<size_t>(W);
        int32_t x = 0;
#if defined(__ARM_NEON) || defined(__aarch64__)
        const float32x4_t vb = vdupq_n_f32(bias);
        float32x4_t vw[15];
        for (int32_t t = 0; t < validTaps; ++t) {
            vw[t] = vdupq_n_f32(rowWeights[t]);
        }
        for (; x + 4 <= W; x += 4) {
            float32x4_t acc = vb;
            for (int32_t t = 0; t < validTaps; ++t) {
                acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(rowPtrs[t] + x), vw[t]));
            }
            vst1q_f32(dstRow + x, vaddq_f32(vld1q_f32(dstRow + x), acc));
        }
#elif defined(__wasm_simd128__)
        const v128_t vb = wasm_f32x4_splat(bias);
        v128_t vw[15];
        for (int32_t t = 0; t < validTaps; ++t) {
            vw[t] = wasm_f32x4_splat(rowWeights[t]);
        }
        for (; x + 4 <= W; x += 4) {
            v128_t acc = vb;
            for (int32_t t = 0; t < validTaps; ++t) {
                acc = wasm_f32x4_add(acc, wasm_f32x4_mul(wasm_v128_load(rowPtrs[t] + x), vw[t]));
            }
            wasm_v128_store(dstRow + x, wasm_f32x4_add(wasm_v128_load(dstRow + x), acc));
        }
#endif
        for (; x < W; ++x) {
            float acc = bias;
            for (int32_t t = 0; t < validTaps; ++t) {
                acc += rowPtrs[t][x] * rowWeights[t];
            }
            dstRow[x] += acc;
        }
    }
}

// Single-channel 1x15 horizontal StripDW residual add (zero-padded padX = 7):
//   inOutDst[y, x] += bias + sum_{kx=-7..+7, 0<=x+kx<W} src[y, x+kx] * k15[kx+7]
// Strictly evaluates non-fused mul-then-add in kx = -7..+7 order for 0 ULP parity
// across scalar, ARM NEON, and WASM SIMD128.
static void stripDw1x15AddPlane(
    const float* src,
    int32_t H,
    int32_t W,
    const float* k15,
    float bias,
    float* inOutDst) noexcept {
    if (W < 15) {
        for (int32_t y = 0; y < H; ++y) {
            const float* srcRow = src + static_cast<size_t>(y) * static_cast<size_t>(W);
            float* dstRow = inOutDst + static_cast<size_t>(y) * static_cast<size_t>(W);
            for (int32_t x = 0; x < W; ++x) {
                float acc = bias;
                for (int32_t kx = -7; kx <= 7; ++kx) {
                    const int32_t rx = x + kx;
                    if (rx >= 0 && rx < W) {
                        acc += srcRow[rx] * k15[kx + 7];
                    }
                }
                dstRow[x] += acc;
            }
        }
        return;
    }

#if defined(__ARM_NEON) || defined(__aarch64__)
    const float32x4_t vb = vdupq_n_f32(bias);
    float32x4_t vw[15];
    for (int32_t t = 0; t < 15; ++t) vw[t] = vdupq_n_f32(k15[t]);
#elif defined(__wasm_simd128__)
    const v128_t vb = wasm_f32x4_splat(bias);
    v128_t vw[15];
    for (int32_t t = 0; t < 15; ++t) vw[t] = wasm_f32x4_splat(k15[t]);
#endif

    const int32_t xLimit = W - 7;
    for (int32_t y = 0; y < H; ++y) {
        const float* srcRow = src + static_cast<size_t>(y) * static_cast<size_t>(W);
        float* dstRow = inOutDst + static_cast<size_t>(y) * static_cast<size_t>(W);

        // Left border [0..6]
        for (int32_t x = 0; x < 7; ++x) {
            float acc = bias;
            for (int32_t kx = -x; kx <= 7; ++kx) {
                acc += srcRow[x + kx] * k15[kx + 7];
            }
            dstRow[x] += acc;
        }

        // Interior [7 .. W - 8] (all 15 horizontal taps guaranteed in-bounds)
        int32_t x = 7;
#if defined(__ARM_NEON) || defined(__aarch64__)
        for (; x + 4 <= xLimit; x += 4) {
            float32x4_t acc = vb;
            for (int32_t kx = -7; kx <= 7; ++kx) {
                acc = vaddq_f32(acc, vmulq_f32(vld1q_f32(srcRow + x + kx), vw[kx + 7]));
            }
            vst1q_f32(dstRow + x, vaddq_f32(vld1q_f32(dstRow + x), acc));
        }
#elif defined(__wasm_simd128__)
        for (; x + 4 <= xLimit; x += 4) {
            v128_t acc = vb;
            for (int32_t kx = -7; kx <= 7; ++kx) {
                acc = wasm_f32x4_add(acc, wasm_f32x4_mul(wasm_v128_load(srcRow + x + kx), vw[kx + 7]));
            }
            wasm_v128_store(dstRow + x, wasm_f32x4_add(wasm_v128_load(dstRow + x), acc));
        }
#endif
        for (; x < xLimit; ++x) {
            float acc = bias;
            for (int32_t kx = -7; kx <= 7; ++kx) {
                acc += srcRow[x + kx] * k15[kx + 7];
            }
            dstRow[x] += acc;
        }

        // Right border [W - 7 .. W - 1]
        for (int32_t rx = xLimit; rx < W; ++rx) {
            float acc = bias;
            const int32_t maxKx = (W - 1) - rx;
            for (int32_t kx = -7; kx <= maxKx; ++kx) {
                acc += srcRow[rx + kx] * k15[kx + 7];
            }
            dstRow[rx] += acc;
        }
    }
}

static void applySiluPlane(float* data, size_t n) noexcept {
    size_t i = 0u;
#if defined(__wasm_simd128__)
    for (; i + 4u <= n; i += 4u) {
        wasm_v128_store(data + i, silu4Wasm(wasm_v128_load(data + i)));
    }
#endif
    for (; i < n; ++i) {
        data[i] = siluScalar(data[i]);
    }
}

// Stage 1 enc0_conv: Conv3x3(inC=4|5 -> outC, stride=1, pad=1) + bias + SiLU at H x W.
struct Enc0TaskCtx {
    const float* inData;
    int32_t inC;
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
    const int32_t inC = c->inC;
    const int32_t H = c->H;
    const int32_t W = c->W;
    const size_t planeN = static_cast<size_t>(H) * static_cast<size_t>(W);
    float* dst = c->out + static_cast<size_t>(oc) * planeN;
    fillPlane(dst, planeN, c->biases[oc]);

    for (int32_t ic = 0; ic < inC; ++ic) {
        const float* src = c->inData + static_cast<size_t>(ic) * planeN;
        const float* k = c->weights + (static_cast<size_t>(oc) * static_cast<size_t>(inC) + static_cast<size_t>(ic)) * 9u;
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
                    outRow[x] = outRow[x] +
                                r0[x - 1] * k00 + r0[x] * k01 + r0[x + 1] * k02 +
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

    applySiluPlane(dst, planeN);
}

static BubbleStatusC enc0Conv3x3Silu(
    const float* inData,
    int32_t inC,
    int32_t outC,
    int32_t H,
    int32_t W,
    const float* weights,
    const float* biases,
    float* out,
    const CancelProbe& cancel) noexcept {
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
    Enc0TaskCtx ctx{inData, inC, weights, biases, out, H, W, &cancel};
    parallelFor(outC, &enc0Worker, &ctx);
    return cancel.cancelled() ? BUBBLE_STATUS_CANCELED : BUBBLE_STATUS_OK;
}

// -----------------------------------------------------------------------------
// L1-Strip (48px) + Register-Resident 4ocx8px 1x1 Pointwise Microkernel (0 ULP)
// Supports single contiguous input OR 3-segment input (refineProj: up0 + s0 + rawX),
// pre-packed [outC/4, inC, 4] weights (or raw [outC, inC] fallback), and all 5 modes:
//   0 = SiLU(h), 1 = SiLU(x + h), 2 = Sigmoid(h), 3 = Linear(h), 4 = Linear(x + h).
// Strictly iterates ic = 0..inC-1 using non-fused mul then add for 0 ULP parity across
// x86_64 scalar, ARMv7/ARM64 NEON, and WebAssembly SIMD128.
// -----------------------------------------------------------------------------

struct PwTiledCtx {
    const float* inSeg0;
    int32_t cSeg0;
    const float* inSeg1;
    int32_t cSeg1;
    const float* inSeg2;
    int32_t cSeg2;
    const float* residualX;  // non-null when mode == 1 or mode == 4
    int32_t inC;
    int32_t outC;
    size_t planeN;
    const float* pwW;
    const float* pwWPacked4;  // optional [outC/4, inC, 4] mirror for full 4-oc groups
    const float* pwB;
    float* stripBufPool;      // [kMaxPoolThreads, stripStrideFloats] per-worker L1 strip scratch
    size_t stripStrideFloats; // >= kPwStripPx * inC
    float* out;
    int32_t mode;  // 0 = SiLU, 1 = Residual SiLU(x+h), 2 = Sigmoid, 3 = Linear(h), 4 = Linear Residual(x+h)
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

// Packs planar CHW input slice [stripStart .. stripStart + plen) (1 <= plen <= kPwStripPx)
// into contiguous [nBlocks8, inC, 8] layout in `dstStrip`, where nBlocks8 = (plen + 7) / 8 <= 6.
static void packChwStrip8(
    const PwTiledCtx* c,
    size_t stripStart,
    size_t plen,
    float* dstStrip) noexcept {
    const int32_t inC = c->inC;
    const size_t uInC = static_cast<size_t>(inC);
    const size_t nFull8 = plen >> 3;
    const size_t rem = plen & 7u;

    for (int32_t ic = 0; ic < inC; ++ic) {
        const float* src = pwInputPlaneAt(c, ic) + stripStart;
        const size_t icOff = static_cast<size_t>(ic) * 8u;
        for (size_t b = 0u; b < nFull8; ++b) {
            float* d = dstStrip + (b * uInC) * 8u + icOff;
            const float* s = src + b * 8u;
#if defined(__ARM_NEON) || defined(__aarch64__)
            vst1q_f32(d + 0u, vld1q_f32(s + 0u));
            vst1q_f32(d + 4u, vld1q_f32(s + 4u));
#elif defined(__wasm_simd128__)
            wasm_v128_store(d + 0u, wasm_v128_load(s + 0u));
            wasm_v128_store(d + 4u, wasm_v128_load(s + 4u));
#else
            memcpy(d, s, 8u * sizeof(float));
#endif
        }
        if (rem > 0u) {
            float* d = dstStrip + (nFull8 * uInC) * 8u + icOff;
            const float* s = src + nFull8 * 8u;
            for (size_t k = 0u; k < rem; ++k) {
                d[k] = s[k];
            }
            for (size_t k = rem; k < 8u; ++k) {
                d[k] = 0.0f;
            }
        }
    }
}

static inline void storePwBlock8(
    float* dst,
    const float* resX,
    const float* acc8,
    size_t blkPx,
    int32_t mode) noexcept {
    if (mode == 1) {
        for (size_t k = 0u; k < blkPx; ++k) {
            dst[k] = siluScalar(resX[k] + acc8[k]);
        }
    } else if (mode == 2) {
        for (size_t k = 0u; k < blkPx; ++k) {
            dst[k] = sigmoidScalar(acc8[k]);
        }
    } else if (mode == 3) {
        memcpy(dst, acc8, blkPx * sizeof(float));
    } else if (mode == 4) {
        for (size_t k = 0u; k < blkPx; ++k) {
            dst[k] = resX[k] + acc8[k];
        }
    } else {
        for (size_t k = 0u; k < blkPx; ++k) {
            dst[k] = siluScalar(acc8[k]);
        }
    }
}

// Register-resident 4oc x 8px microkernel on one packed [inC, 8] block.
// Holds 8 SIMD accumulators (c00..c31) + 2 source vectors (s0, s1) + 1 weight vector = 11 v128 regs
// (<= 14 V8 WASM XMM regs, zero stack spills). Strictly mul then add in ic = 0..inC-1 order (0 ULP).
static inline void runPw4OcBlock8(
    const PwTiledCtx* c,
    const float* sBlock,
    size_t blkStart,
    size_t blkPx,
    int32_t oc) noexcept {
    const int32_t inC = c->inC;
    const size_t uInC = static_cast<size_t>(inC);
    const size_t planeN = c->planeN;
    const float* pwB = c->pwB;
    const float* pwWPacked4 = c->pwWPacked4;
    const float* pwW = c->pwW;
    float* out = c->out;
    const float* resX = c->residualX;
    const int32_t mode = c->mode;

    const float* wPackedGroup = pwWPacked4 ? (pwWPacked4 + static_cast<size_t>(oc) * uInC) : nullptr;
    const float* wRow0 = pwW + static_cast<size_t>(oc + 0) * uInC;
    const float* wRow1 = pwW + static_cast<size_t>(oc + 1) * uInC;
    const float* wRow2 = pwW + static_cast<size_t>(oc + 2) * uInC;
    const float* wRow3 = pwW + static_cast<size_t>(oc + 3) * uInC;

    alignas(16) float tmp0[8];
    alignas(16) float tmp1[8];
    alignas(16) float tmp2[8];
    alignas(16) float tmp3[8];
    const float* sPtr = sBlock;

#if defined(__aarch64__)
    float32x4_t c00 = vdupq_n_f32(pwB[oc + 0]);
    float32x4_t c01 = c00;
    float32x4_t c10 = vdupq_n_f32(pwB[oc + 1]);
    float32x4_t c11 = c10;
    float32x4_t c20 = vdupq_n_f32(pwB[oc + 2]);
    float32x4_t c21 = c20;
    float32x4_t c30 = vdupq_n_f32(pwB[oc + 3]);
    float32x4_t c31 = c30;

    if (wPackedGroup != nullptr) {
        const float* wp = wPackedGroup;
        for (int32_t ic = 0; ic < inC; ++ic) {
            const float32x4_t s0 = vld1q_f32(sPtr + 0u);
            const float32x4_t s1 = vld1q_f32(sPtr + 4u);
            sPtr += 8u;
            const float32x4_t wv = vld1q_f32(wp);
            wp += 4u;
            c00 = vaddq_f32(c00, vmulq_laneq_f32(s0, wv, 0));
            c01 = vaddq_f32(c01, vmulq_laneq_f32(s1, wv, 0));
            c10 = vaddq_f32(c10, vmulq_laneq_f32(s0, wv, 1));
            c11 = vaddq_f32(c11, vmulq_laneq_f32(s1, wv, 1));
            c20 = vaddq_f32(c20, vmulq_laneq_f32(s0, wv, 2));
            c21 = vaddq_f32(c21, vmulq_laneq_f32(s1, wv, 2));
            c30 = vaddq_f32(c30, vmulq_laneq_f32(s0, wv, 3));
            c31 = vaddq_f32(c31, vmulq_laneq_f32(s1, wv, 3));
        }
    } else {
        for (int32_t ic = 0; ic < inC; ++ic) {
            const float32x4_t s0 = vld1q_f32(sPtr + 0u);
            const float32x4_t s1 = vld1q_f32(sPtr + 4u);
            sPtr += 8u;
            const float32x4_t w0 = vdupq_n_f32(wRow0[ic]);
            const float32x4_t w1 = vdupq_n_f32(wRow1[ic]);
            const float32x4_t w2 = vdupq_n_f32(wRow2[ic]);
            const float32x4_t w3 = vdupq_n_f32(wRow3[ic]);
            c00 = vaddq_f32(c00, vmulq_f32(s0, w0));
            c01 = vaddq_f32(c01, vmulq_f32(s1, w0));
            c10 = vaddq_f32(c10, vmulq_f32(s0, w1));
            c11 = vaddq_f32(c11, vmulq_f32(s1, w1));
            c20 = vaddq_f32(c20, vmulq_f32(s0, w2));
            c21 = vaddq_f32(c21, vmulq_f32(s1, w2));
            c30 = vaddq_f32(c30, vmulq_f32(s0, w3));
            c31 = vaddq_f32(c31, vmulq_f32(s1, w3));
        }
    }
    vst1q_f32(tmp0 + 0u, c00);
    vst1q_f32(tmp0 + 4u, c01);
    vst1q_f32(tmp1 + 0u, c10);
    vst1q_f32(tmp1 + 4u, c11);
    vst1q_f32(tmp2 + 0u, c20);
    vst1q_f32(tmp2 + 4u, c21);
    vst1q_f32(tmp3 + 0u, c30);
    vst1q_f32(tmp3 + 4u, c31);
#elif defined(__ARM_NEON)
    float32x4_t c00 = vdupq_n_f32(pwB[oc + 0]);
    float32x4_t c01 = c00;
    float32x4_t c10 = vdupq_n_f32(pwB[oc + 1]);
    float32x4_t c11 = c10;
    float32x4_t c20 = vdupq_n_f32(pwB[oc + 2]);
    float32x4_t c21 = c20;
    float32x4_t c30 = vdupq_n_f32(pwB[oc + 3]);
    float32x4_t c31 = c30;

    if (wPackedGroup != nullptr) {
        const float* wp = wPackedGroup;
        for (int32_t ic = 0; ic < inC; ++ic) {
            const float32x4_t s0 = vld1q_f32(sPtr + 0u);
            const float32x4_t s1 = vld1q_f32(sPtr + 4u);
            sPtr += 8u;
            const float32x4_t wv = vld1q_f32(wp);
            wp += 4u;
            const float32x2_t wLo = vget_low_f32(wv);
            const float32x2_t wHi = vget_high_f32(wv);
            c00 = vaddq_f32(c00, vmulq_lane_f32(s0, wLo, 0));
            c01 = vaddq_f32(c01, vmulq_lane_f32(s1, wLo, 0));
            c10 = vaddq_f32(c10, vmulq_lane_f32(s0, wLo, 1));
            c11 = vaddq_f32(c11, vmulq_lane_f32(s1, wLo, 1));
            c20 = vaddq_f32(c20, vmulq_lane_f32(s0, wHi, 0));
            c21 = vaddq_f32(c21, vmulq_lane_f32(s1, wHi, 0));
            c30 = vaddq_f32(c30, vmulq_lane_f32(s0, wHi, 1));
            c31 = vaddq_f32(c31, vmulq_lane_f32(s1, wHi, 1));
        }
    } else {
        for (int32_t ic = 0; ic < inC; ++ic) {
            const float32x4_t s0 = vld1q_f32(sPtr + 0u);
            const float32x4_t s1 = vld1q_f32(sPtr + 4u);
            sPtr += 8u;
            const float32x4_t w0 = vdupq_n_f32(wRow0[ic]);
            const float32x4_t w1 = vdupq_n_f32(wRow1[ic]);
            const float32x4_t w2 = vdupq_n_f32(wRow2[ic]);
            const float32x4_t w3 = vdupq_n_f32(wRow3[ic]);
            c00 = vaddq_f32(c00, vmulq_f32(s0, w0));
            c01 = vaddq_f32(c01, vmulq_f32(s1, w0));
            c10 = vaddq_f32(c10, vmulq_f32(s0, w1));
            c11 = vaddq_f32(c11, vmulq_f32(s1, w1));
            c20 = vaddq_f32(c20, vmulq_f32(s0, w2));
            c21 = vaddq_f32(c21, vmulq_f32(s1, w2));
            c30 = vaddq_f32(c30, vmulq_f32(s0, w3));
            c31 = vaddq_f32(c31, vmulq_f32(s1, w3));
        }
    }
    vst1q_f32(tmp0 + 0u, c00);
    vst1q_f32(tmp0 + 4u, c01);
    vst1q_f32(tmp1 + 0u, c10);
    vst1q_f32(tmp1 + 4u, c11);
    vst1q_f32(tmp2 + 0u, c20);
    vst1q_f32(tmp2 + 4u, c21);
    vst1q_f32(tmp3 + 0u, c30);
    vst1q_f32(tmp3 + 4u, c31);
#elif defined(__wasm_simd128__)
    v128_t c00 = wasm_f32x4_splat(pwB[oc + 0]);
    v128_t c01 = c00;
    v128_t c10 = wasm_f32x4_splat(pwB[oc + 1]);
    v128_t c11 = c10;
    v128_t c20 = wasm_f32x4_splat(pwB[oc + 2]);
    v128_t c21 = c20;
    v128_t c30 = wasm_f32x4_splat(pwB[oc + 3]);
    v128_t c31 = c30;

    if (wPackedGroup != nullptr) {
        const float* wp = wPackedGroup;
        for (int32_t ic = 0; ic < inC; ++ic) {
            const v128_t s0 = wasm_v128_load(sPtr + 0u);
            const v128_t s1 = wasm_v128_load(sPtr + 4u);
            sPtr += 8u;
            const v128_t wv = wasm_v128_load(wp);
            wp += 4u;
            const v128_t w0 = wasm_i32x4_shuffle(wv, wv, 0, 0, 0, 0);
            c00 = wasm_f32x4_add(c00, wasm_f32x4_mul(s0, w0));
            c01 = wasm_f32x4_add(c01, wasm_f32x4_mul(s1, w0));
            const v128_t w1 = wasm_i32x4_shuffle(wv, wv, 1, 1, 1, 1);
            c10 = wasm_f32x4_add(c10, wasm_f32x4_mul(s0, w1));
            c11 = wasm_f32x4_add(c11, wasm_f32x4_mul(s1, w1));
            const v128_t w2 = wasm_i32x4_shuffle(wv, wv, 2, 2, 2, 2);
            c20 = wasm_f32x4_add(c20, wasm_f32x4_mul(s0, w2));
            c21 = wasm_f32x4_add(c21, wasm_f32x4_mul(s1, w2));
            const v128_t w3 = wasm_i32x4_shuffle(wv, wv, 3, 3, 3, 3);
            c30 = wasm_f32x4_add(c30, wasm_f32x4_mul(s0, w3));
            c31 = wasm_f32x4_add(c31, wasm_f32x4_mul(s1, w3));
        }
    } else {
        for (int32_t ic = 0; ic < inC; ++ic) {
            const v128_t s0 = wasm_v128_load(sPtr + 0u);
            const v128_t s1 = wasm_v128_load(sPtr + 4u);
            sPtr += 8u;
            const v128_t w0 = wasm_v128_load32_splat(wRow0 + ic);
            c00 = wasm_f32x4_add(c00, wasm_f32x4_mul(s0, w0));
            c01 = wasm_f32x4_add(c01, wasm_f32x4_mul(s1, w0));
            const v128_t w1 = wasm_v128_load32_splat(wRow1 + ic);
            c10 = wasm_f32x4_add(c10, wasm_f32x4_mul(s0, w1));
            c11 = wasm_f32x4_add(c11, wasm_f32x4_mul(s1, w1));
            const v128_t w2 = wasm_v128_load32_splat(wRow2 + ic);
            c20 = wasm_f32x4_add(c20, wasm_f32x4_mul(s0, w2));
            c21 = wasm_f32x4_add(c21, wasm_f32x4_mul(s1, w2));
            const v128_t w3 = wasm_v128_load32_splat(wRow3 + ic);
            c30 = wasm_f32x4_add(c30, wasm_f32x4_mul(s0, w3));
            c31 = wasm_f32x4_add(c31, wasm_f32x4_mul(s1, w3));
        }
    }
    if (__builtin_expect(blkPx == 8u, 1)) {
        const size_t off0 = static_cast<size_t>(oc + 0) * planeN + blkStart;
        const size_t off1 = static_cast<size_t>(oc + 1) * planeN + blkStart;
        const size_t off2 = static_cast<size_t>(oc + 2) * planeN + blkStart;
        const size_t off3 = static_cast<size_t>(oc + 3) * planeN + blkStart;
        storePwBlock8WasmFull(out + off0, resX ? (resX + off0) : nullptr, c00, c01, mode);
        storePwBlock8WasmFull(out + off1, resX ? (resX + off1) : nullptr, c10, c11, mode);
        storePwBlock8WasmFull(out + off2, resX ? (resX + off2) : nullptr, c20, c21, mode);
        storePwBlock8WasmFull(out + off3, resX ? (resX + off3) : nullptr, c30, c31, mode);
        return;
    }
    wasm_v128_store(tmp0 + 0u, c00);
    wasm_v128_store(tmp0 + 4u, c01);
    wasm_v128_store(tmp1 + 0u, c10);
    wasm_v128_store(tmp1 + 4u, c11);
    wasm_v128_store(tmp2 + 0u, c20);
    wasm_v128_store(tmp2 + 4u, c21);
    wasm_v128_store(tmp3 + 0u, c30);
    wasm_v128_store(tmp3 + 4u, c31);
#else
    const float b0 = pwB[oc + 0];
    const float b1 = pwB[oc + 1];
    const float b2 = pwB[oc + 2];
    const float b3 = pwB[oc + 3];
    for (size_t k = 0u; k < 8u; ++k) {
        tmp0[k] = b0;
        tmp1[k] = b1;
        tmp2[k] = b2;
        tmp3[k] = b3;
    }
    if (wPackedGroup != nullptr) {
        const float* wp = wPackedGroup;
        for (int32_t ic = 0; ic < inC; ++ic) {
            const float w0 = wp[0];
            const float w1 = wp[1];
            const float w2 = wp[2];
            const float w3 = wp[3];
            wp += 4u;
            for (size_t k = 0u; k < 8u; ++k) {
                const float s = sPtr[k];
                tmp0[k] += s * w0;
                tmp1[k] += s * w1;
                tmp2[k] += s * w2;
                tmp3[k] += s * w3;
            }
            sPtr += 8u;
        }
    } else {
        for (int32_t ic = 0; ic < inC; ++ic) {
            const float w0 = wRow0[ic];
            const float w1 = wRow1[ic];
            const float w2 = wRow2[ic];
            const float w3 = wRow3[ic];
            for (size_t k = 0u; k < 8u; ++k) {
                const float s = sPtr[k];
                tmp0[k] += s * w0;
                tmp1[k] += s * w1;
                tmp2[k] += s * w2;
                tmp3[k] += s * w3;
            }
            sPtr += 8u;
        }
    }
#endif

    const size_t off0 = static_cast<size_t>(oc + 0) * planeN + blkStart;
    const size_t off1 = static_cast<size_t>(oc + 1) * planeN + blkStart;
    const size_t off2 = static_cast<size_t>(oc + 2) * planeN + blkStart;
    const size_t off3 = static_cast<size_t>(oc + 3) * planeN + blkStart;
    storePwBlock8(out + off0, resX ? (resX + off0) : nullptr, tmp0, blkPx, mode);
    storePwBlock8(out + off1, resX ? (resX + off1) : nullptr, tmp1, blkPx, mode);
    storePwBlock8(out + off2, resX ? (resX + off2) : nullptr, tmp2, blkPx, mode);
    storePwBlock8(out + off3, resX ? (resX + off3) : nullptr, tmp3, blkPx, mode);
}

// Tail 1oc x 8px register-resident microkernel for oc % 4 remainder channels (e.g., head outCh=1..3).
static inline void runPw1OcBlock8(
    const PwTiledCtx* c,
    const float* sBlock,
    size_t blkStart,
    size_t blkPx,
    int32_t oc) noexcept {
    const int32_t inC = c->inC;
    const size_t uInC = static_cast<size_t>(inC);
    const size_t planeN = c->planeN;
    const float* wRow = c->pwW + static_cast<size_t>(oc) * uInC;
    const float bias = c->pwB[oc];
    const float* sPtr = sBlock;

    alignas(16) float tmp0[8];
#if defined(__ARM_NEON) || defined(__aarch64__)
    float32x4_t c00 = vdupq_n_f32(bias);
    float32x4_t c01 = c00;
    for (int32_t ic = 0; ic < inC; ++ic) {
        const float32x4_t s0 = vld1q_f32(sPtr + 0u);
        const float32x4_t s1 = vld1q_f32(sPtr + 4u);
        sPtr += 8u;
        const float32x4_t w0 = vdupq_n_f32(wRow[ic]);
        c00 = vaddq_f32(c00, vmulq_f32(s0, w0));
        c01 = vaddq_f32(c01, vmulq_f32(s1, w0));
    }
    vst1q_f32(tmp0 + 0u, c00);
    vst1q_f32(tmp0 + 4u, c01);
#elif defined(__wasm_simd128__)
    v128_t c00 = wasm_f32x4_splat(bias);
    v128_t c01 = c00;
    for (int32_t ic = 0; ic < inC; ++ic) {
        const v128_t s0 = wasm_v128_load(sPtr + 0u);
        const v128_t s1 = wasm_v128_load(sPtr + 4u);
        sPtr += 8u;
        const v128_t w0 = wasm_v128_load32_splat(wRow + ic);
        c00 = wasm_f32x4_add(c00, wasm_f32x4_mul(s0, w0));
        c01 = wasm_f32x4_add(c01, wasm_f32x4_mul(s1, w0));
    }
    if (__builtin_expect(blkPx == 8u, 1)) {
        const size_t off = static_cast<size_t>(oc) * planeN + blkStart;
        storePwBlock8WasmFull(c->out + off, c->residualX ? (c->residualX + off) : nullptr, c00, c01, c->mode);
        return;
    }
    wasm_v128_store(tmp0 + 0u, c00);
    wasm_v128_store(tmp0 + 4u, c01);
#else
    for (size_t k = 0u; k < 8u; ++k) {
        tmp0[k] = bias;
    }
    for (int32_t ic = 0; ic < inC; ++ic) {
        const float w0 = wRow[ic];
        for (size_t k = 0u; k < 8u; ++k) {
            tmp0[k] += sPtr[k] * w0;
        }
        sPtr += 8u;
    }
#endif

    const size_t off = static_cast<size_t>(oc) * planeN + blkStart;
    storePwBlock8(c->out + off, c->residualX ? (c->residualX + off) : nullptr, tmp0, blkPx, c->mode);
}

static void pointwiseConv1x1Reg4x8(
    const PwTiledCtx* c,
    const float* stripBuf,
    size_t stripStart,
    size_t plen,
    int32_t ocStart,
    int32_t ocEnd) noexcept {
    const size_t uInC = static_cast<size_t>(c->inC);
    const size_t nBlocks8 = (plen + 7u) >> 3;
    const size_t ocSpan = static_cast<size_t>(ocEnd - ocStart);
    const bool largeWeights = (ocSpan * uInC) > 65536u;

    if (largeWeights) {
        // Large weight matrix (> 256 KiB, e.g. cb=624 bottleneck): keep 4-oc weight slice L1-hot
        // across all 6 blocks of the 48px strip while stripBuf stays L2-resident.
        int32_t oc = ocStart;
        for (; oc + 4 <= ocEnd; oc += 4) {
            for (size_t b = 0u; b < nBlocks8; ++b) {
                const size_t blkOff = b * 8u;
                const size_t rem = plen - blkOff;
                const size_t blkPx = rem < 8u ? rem : 8u;
                runPw4OcBlock8(c, stripBuf + (b * uInC) * 8u, stripStart + blkOff, blkPx, oc);
            }
        }
        for (; oc < ocEnd; ++oc) {
            for (size_t b = 0u; b < nBlocks8; ++b) {
                const size_t blkOff = b * 8u;
                const size_t rem = plen - blkOff;
                const size_t blkPx = rem < 8u ? rem : 8u;
                runPw1OcBlock8(c, stripBuf + (b * uInC) * 8u, stripStart + blkOff, blkPx, oc);
            }
        }
    } else {
        // Compact/medium weight matrix (<= 256 KiB): keep single 8px [inC, 8] input block L1-hot
        // across all output channel groups while pre-packed weights stream sequentially from L1/L2.
        for (size_t b = 0u; b < nBlocks8; ++b) {
            const size_t blkOff = b * 8u;
            const size_t rem = plen - blkOff;
            const size_t blkPx = rem < 8u ? rem : 8u;
            const float* sBlock = stripBuf + (b * uInC) * 8u;
            int32_t oc = ocStart;
            for (; oc + 4 <= ocEnd; oc += 4) {
                runPw4OcBlock8(c, sBlock, stripStart + blkOff, blkPx, oc);
            }
            for (; oc < ocEnd; ++oc) {
                runPw1OcBlock8(c, sBlock, stripStart + blkOff, blkPx, oc);
            }
        }
    }
}

static void pwWorkerByTile(void* rawCtx, int32_t stripIdx, int32_t workerId) noexcept {
    const PwTiledCtx* c = static_cast<const PwTiledCtx*>(rawCtx);
    if (c->cancel->cancelled()) return;
    const size_t stripStart = static_cast<size_t>(stripIdx) * kPwStripPx;
    if (stripStart >= c->planeN) return;
    const size_t rem = c->planeN - stripStart;
    const size_t plen = rem < kPwStripPx ? rem : kPwStripPx;
    float* workerStrip = c->stripBufPool + static_cast<size_t>(workerId) * c->stripStrideFloats;
    packChwStrip8(c, stripStart, plen, workerStrip);
    pointwiseConv1x1Reg4x8(c, workerStrip, stripStart, plen, 0, c->outC);
}

static void pwWorkerByOcGroup(void* rawCtx, int32_t groupIdx, int32_t workerId) noexcept {
    const PwTiledCtx* c = static_cast<const PwTiledCtx*>(rawCtx);
    if (c->cancel->cancelled()) return;
    const int32_t ocStart = groupIdx * 4;
    if (ocStart >= c->outC) return;
    const int32_t ocEnd = minI32(c->outC, ocStart + 4);
    float* workerStrip = c->stripBufPool + static_cast<size_t>(workerId) * c->stripStrideFloats;
    for (size_t stripStart = 0u; stripStart < c->planeN; stripStart += kPwStripPx) {
        const size_t rem = c->planeN - stripStart;
        const size_t plen = rem < kPwStripPx ? rem : kPwStripPx;
        packChwStrip8(c, stripStart, plen, workerStrip);
        pointwiseConv1x1Reg4x8(c, workerStrip, stripStart, plen, ocStart, ocEnd);
    }
}

static BubbleStatusC runPwTiled(const PwTiledCtx& ctx) noexcept {
    if (ctx.cancel->cancelled()) return BUBBLE_STATUS_CANCELED;
    const int32_t numStrips = static_cast<int32_t>((ctx.planeN + kPwStripPx - 1u) / kPwStripPx);
    if (numStrips >= kMaxPoolThreads || ctx.outC < 8) {
        parallelFor(numStrips, &pwWorkerByTile, const_cast<PwTiledCtx*>(&ctx));
    } else {
        const int32_t numGroups = (ctx.outC + 3) / 4;
        parallelFor(numGroups, &pwWorkerByOcGroup, const_cast<PwTiledCtx*>(&ctx));
    }
    return ctx.cancel->cancelled() ? BUBBLE_STATUS_CANCELED : BUBBLE_STATUS_OK;
}

// -----------------------------------------------------------------------------
// Standard MVP SIMD128 / ARM NEON / SSE / Scalar W8A8 Symmetric [-127, 127]
// Zero-Bloat 1x1 Pointwise Microkernel (arch=5 quantMode==2, 0 ULP / 0 LSB parity).
// Both weights and quantized activations strictly lie in [-127, 127] (-128 rejected
// on load), guaranteeing |x*w| <= 16,129 and zero int16/int32 overflow.
// Packed int8 weight layout (8-channel chunks, zero-padded to multiple of 8):
//   - Even pairs oc = 0,2,..: [nChunks8, 2, 8] (16 bytes per 8-ch chunk = 1 v128 load)
//   - Optional odd tail oc  : [nChunks8, 8]    (8 bytes per 8-ch chunk)
// Packed L1 strip layout:
//   - WASM SIMD128 / x86 SSE: [nBlocks4, nChunks8, 4, 8] int16_t (64 B = 1 cache line / chunk,
//     enabling zero-extend input loads into MVP i32x4.dot_i16x8_s / pmaddwd)
//   - ARM NEON / Scalar     : [nBlocks4, nChunks8, 4, 8] int8_t  (32 B / chunk, vmull_s8+vmlal_s8+vpadalq_s16).
// -----------------------------------------------------------------------------

#if defined(__wasm_simd128__) || defined(__SSE4_1__) || defined(__SSE2__)
#define BUBBLE_W8A8_STRIP_I16 1
typedef int16_t BubbleStripQ8Elem;
#else
#define BUBBLE_W8A8_STRIP_I16 0
typedef int8_t BubbleStripQ8Elem;
#endif

static inline size_t packedQ8LayerBytes(uint32_t outC, uint32_t inC) noexcept {
    const size_t nChunks8 = (static_cast<size_t>(inC) + 7u) >> 3;
    return static_cast<size_t>(outC) * nChunks8 * 8u;
}

// Packs row-major int8 [outC, inC] weights into zero-padded [outC/2, nChunks8, 2, 8]
// (+ odd tail [nChunks8, 8]) while strictly rejecting INT8_MIN (-128).
static bool packPwWeightsQ8Layer(
    const uint8_t* srcRowMajorBytes,
    int32_t outC,
    int32_t inC,
    int8_t* dstPacked) noexcept {
    const size_t uInC = static_cast<size_t>(inC);
    const size_t nChunks8 = (uInC + 7u) >> 3;

    int32_t oc = 0;
    for (; oc + 2 <= outC; oc += 2) {
        const uint8_t* r0 = srcRowMajorBytes + static_cast<size_t>(oc + 0) * uInC;
        const uint8_t* r1 = srcRowMajorBytes + static_cast<size_t>(oc + 1) * uInC;
        int8_t* dstPair = dstPacked + static_cast<size_t>(oc) * nChunks8 * 8u;
        for (size_t c8 = 0u; c8 < nChunks8; ++c8) {
            const size_t icBase = c8 * 8u;
            const size_t rem = uInC - icBase;
            const size_t blk = rem < 8u ? rem : 8u;
            int8_t* d0 = dstPair + c8 * 16u;
            int8_t* d1 = d0 + 8u;
            for (size_t k = 0u; k < blk; ++k) {
                const int8_t q0 = static_cast<int8_t>(r0[icBase + k]);
                const int8_t q1 = static_cast<int8_t>(r1[icBase + k]);
                if (q0 == -128 || q1 == -128) return false;
                d0[k] = q0;
                d1[k] = q1;
            }
            for (size_t k = blk; k < 8u; ++k) {
                d0[k] = 0;
                d1[k] = 0;
            }
        }
    }
    if (oc < outC) {
        const uint8_t* r0 = srcRowMajorBytes + static_cast<size_t>(oc) * uInC;
        int8_t* dstTail = dstPacked + static_cast<size_t>(oc) * nChunks8 * 8u;
        for (size_t c8 = 0u; c8 < nChunks8; ++c8) {
            const size_t icBase = c8 * 8u;
            const size_t rem = uInC - icBase;
            const size_t blk = rem < 8u ? rem : 8u;
            int8_t* d0 = dstTail + c8 * 8u;
            for (size_t k = 0u; k < blk; ++k) {
                const int8_t q0 = static_cast<int8_t>(r0[icBase + k]);
                if (q0 == -128) return false;
                d0[k] = q0;
            }
            for (size_t k = blk; k < 8u; ++k) {
                d0[k] = 0;
            }
        }
    }
    return true;
}

struct PwQ8Ctx {
    const float* inSeg0;
    int32_t cSeg0;
    const float* inSeg1;
    int32_t cSeg1;
    const float* inSeg2;
    int32_t cSeg2;
    const float* residualX;
    int32_t inC;
    int32_t outC;
    size_t planeN;
    const int8_t* pwQ8Packed;
    const float* pwScales;
    const float* pwB;
    float* stripFloatPool;
    size_t stripFloatStrideFloats;
    int8_t* stripQ8Pool;
    size_t stripQ8StrideBytes;
    float* stripScalePool;
    uint8_t* stripNonFinitePool;
    float* out;
    int32_t mode;  // 0 = SiLU, 1 = Residual SiLU(x+h), 2 = Sigmoid, 3 = Linear(h), 4 = Linear Residual(x+h)
    const CancelProbe* cancel;
};

static inline const float* pwQ8InputPlaneAt(const PwQ8Ctx* c, int32_t ic) noexcept {
    if (ic < c->cSeg0) {
        return c->inSeg0 + static_cast<size_t>(ic) * c->planeN;
    }
    const int32_t ic1 = ic - c->cSeg0;
    if (ic1 < c->cSeg1) {
        return c->inSeg1 + static_cast<size_t>(ic1) * c->planeN;
    }
    return c->inSeg2 + static_cast<size_t>(ic1 - c->cSeg1) * c->planeN;
}

// Deterministically quantizes planar CHW strip [stripStart .. stripStart + plen) into
// [nBlocks4, nChunks8, 4, 8] symmetric [-127, 127] with a single CHW pass (staging into
// per-worker L1/L2 `tmpFloatStrip` while computing maxAbs), preserving per-pixel xScale
// and exact non-finite flags for qNaN pass-through (zero UB on NaN/Inf/subnormals).
static void packChwStrip4Q8(
    const PwQ8Ctx* c,
    size_t stripStart,
    size_t plen,
    float* tmpFloatStrip,
    int8_t* dstQ8StripBytes,
    float* dstXScale,
    uint8_t* dstNonFinite) noexcept {
    const int32_t inC = c->inC;
    const size_t nChunks8 = (static_cast<size_t>(inC) + 7u) >> 3;
    const size_t nBlocks4 = (plen + 3u) >> 2;
    const size_t padPlen = nBlocks4 * 4u;

    alignas(16) float maxAbs[kPwStripPx];
    alignas(16) float invScale[kPwStripPx];
    for (size_t p = 0u; p < padPlen; ++p) {
        maxAbs[p] = 0.0f;
        invScale[p] = 0.0f;
        dstXScale[p] = 0.0f;
        dstNonFinite[p] = 0u;
    }

    for (int32_t ic = 0; ic < inC; ++ic) {
        const float* src = pwQ8InputPlaneAt(c, ic) + stripStart;
        float* staged = tmpFloatStrip + static_cast<size_t>(ic) * kPwStripPx;
        size_t p = 0u;
#if defined(__wasm_simd128__)
        const v128_t vInf = wasm_f32x4_splat(__builtin_huge_valf());
        for (; p + 4u <= plen; p += 4u) {
            const v128_t v = wasm_v128_load(src + p);
            wasm_v128_store(staged + p, v);
            const v128_t av = wasm_f32x4_abs(v);
            const v128_t finMask = wasm_f32x4_lt(av, vInf);
            if (__builtin_expect(wasm_i32x4_bitmask(finMask) == 0xF, 1)) {
                const v128_t cur = wasm_v128_load(maxAbs + p);
                wasm_v128_store(maxAbs + p, wasm_f32x4_pmax(cur, av));
            } else {
                for (size_t j = 0u; j < 4u; ++j) {
                    const float s = src[p + j];
                    if (!isfinite(s)) {
                        dstNonFinite[p + j] = 1u;
                    } else {
                        const float a = fabsf(s);
                        if (a > maxAbs[p + j]) maxAbs[p + j] = a;
                    }
                }
            }
        }
#elif defined(__SSE4_1__) || defined(__SSE2__)
        const __m128 vSignMask = _mm_castsi128_ps(_mm_set1_epi32(0x7FFFFFFF));
        const __m128 vInf = _mm_set1_ps(__builtin_huge_valf());
        for (; p + 4u <= plen; p += 4u) {
            const __m128 v = _mm_loadu_ps(src + p);
            _mm_storeu_ps(staged + p, v);
            const __m128 av = _mm_and_ps(v, vSignMask);
            const __m128 finMask = _mm_cmplt_ps(av, vInf);
            if (__builtin_expect(_mm_movemask_ps(finMask) == 0xF, 1)) {
                const __m128 cur = _mm_load_ps(maxAbs + p);
                _mm_store_ps(maxAbs + p, _mm_max_ps(cur, av));
            } else {
                for (size_t j = 0u; j < 4u; ++j) {
                    const float s = src[p + j];
                    if (!isfinite(s)) {
                        dstNonFinite[p + j] = 1u;
                    } else {
                        const float a = fabsf(s);
                        if (a > maxAbs[p + j]) maxAbs[p + j] = a;
                    }
                }
            }
        }
#endif
        for (; p < plen; ++p) {
            const float s = src[p];
            staged[p] = s;
            if (!isfinite(s)) {
                dstNonFinite[p] = 1u;
            } else {
                const float a = fabsf(s);
                if (a > maxAbs[p]) maxAbs[p] = a;
            }
        }
    }

    bool anyNonFinite = false;
    for (size_t p = 0u; p < plen; ++p) {
        if (dstNonFinite[p] != 0u) {
            anyNonFinite = true;
            dstXScale[p] = 0.0f;
            invScale[p] = 0.0f;
        } else if (maxAbs[p] > 0.0f) {
            const float invS = 127.0f / maxAbs[p];
            if (isfinite(invS)) {
                dstXScale[p] = maxAbs[p] / 127.0f;
                invScale[p] = invS;
            } else {
                dstXScale[p] = 0.0f;
                invScale[p] = 0.0f;
            }
        }
    }
    (void)anyNonFinite;

    BubbleStripQ8Elem* dstQ8Strip = reinterpret_cast<BubbleStripQ8Elem*>(dstQ8StripBytes);
    alignas(16) BubbleStripQ8Elem chunkTmp[8][kPwStripPx];
    for (size_t c8 = 0u; c8 < nChunks8; ++c8) {
        const int32_t icBase = static_cast<int32_t>(c8 * 8u);
        const int32_t blkC = minI32(8, inC - icBase);
        for (int32_t k = 0; k < blkC; ++k) {
            const float* src = tmpFloatStrip + static_cast<size_t>(icBase + k) * kPwStripPx;
            BubbleStripQ8Elem* dstRow = chunkTmp[k];
            size_t p = 0u;
#if defined(__wasm_simd128__)
            if (__builtin_expect(!anyNonFinite, 1)) {
                const v128_t vZero = wasm_f32x4_splat(0.0f);
                const v128_t vPosHalf = wasm_f32x4_splat(0.5f);
                const v128_t vNegHalf = wasm_f32x4_splat(-0.5f);
                const v128_t vMin127 = wasm_i32x4_splat(-127);
                const v128_t vMax127 = wasm_i32x4_splat(127);
                for (; p + 8u <= plen; p += 8u) {
                    const v128_t sc0 = wasm_f32x4_mul(wasm_v128_load(src + p + 0u), wasm_v128_load(invScale + p + 0u));
                    const v128_t sc1 = wasm_f32x4_mul(wasm_v128_load(src + p + 4u), wasm_v128_load(invScale + p + 4u));
                    const v128_t adj0 = wasm_v128_bitselect(vPosHalf, vNegHalf, wasm_f32x4_ge(sc0, vZero));
                    const v128_t adj1 = wasm_v128_bitselect(vPosHalf, vNegHalf, wasm_f32x4_ge(sc1, vZero));
                    const v128_t qi0 = wasm_i32x4_min(
                        vMax127,
                        wasm_i32x4_max(vMin127, wasm_i32x4_trunc_sat_f32x4(wasm_f32x4_add(sc0, adj0))));
                    const v128_t qi1 = wasm_i32x4_min(
                        vMax127,
                        wasm_i32x4_max(vMin127, wasm_i32x4_trunc_sat_f32x4(wasm_f32x4_add(sc1, adj1))));
                    wasm_v128_store(dstRow + p, wasm_i16x8_narrow_i32x4(qi0, qi1));
                }
                for (; p + 4u <= plen; p += 4u) {
                    const v128_t sc = wasm_f32x4_mul(wasm_v128_load(src + p), wasm_v128_load(invScale + p));
                    const v128_t adj = wasm_v128_bitselect(vPosHalf, vNegHalf, wasm_f32x4_ge(sc, vZero));
                    const v128_t qi = wasm_i32x4_min(
                        vMax127,
                        wasm_i32x4_max(vMin127, wasm_i32x4_trunc_sat_f32x4(wasm_f32x4_add(sc, adj))));
                    const v128_t q16 = wasm_i16x8_narrow_i32x4(qi, qi);
                    wasm_v128_store64_lane(dstRow + p, q16, 0);
                }
            }
#elif defined(__SSE4_1__) || defined(__SSE2__)
            if (__builtin_expect(!anyNonFinite, 1)) {
                const __m128 vZero = _mm_setzero_ps();
                const __m128 vPosHalf = _mm_set1_ps(0.5f);
                const __m128 vNegHalf = _mm_set1_ps(-0.5f);
                const __m128i vMin127 = _mm_set1_epi16(-127);
                const __m128i vMax127 = _mm_set1_epi16(127);
                for (; p + 8u <= plen; p += 8u) {
                    const __m128 sc0 = _mm_mul_ps(_mm_loadu_ps(src + p + 0u), _mm_load_ps(invScale + p + 0u));
                    const __m128 sc1 = _mm_mul_ps(_mm_loadu_ps(src + p + 4u), _mm_load_ps(invScale + p + 4u));
                    const __m128 m0 = _mm_cmpge_ps(sc0, vZero);
                    const __m128 m1 = _mm_cmpge_ps(sc1, vZero);
                    const __m128 adj0 = _mm_or_ps(_mm_and_ps(m0, vPosHalf), _mm_andnot_ps(m0, vNegHalf));
                    const __m128 adj1 = _mm_or_ps(_mm_and_ps(m1, vPosHalf), _mm_andnot_ps(m1, vNegHalf));
                    const __m128i qi0 = _mm_cvttps_epi32(_mm_add_ps(sc0, adj0));
                    const __m128i qi1 = _mm_cvttps_epi32(_mm_add_ps(sc1, adj1));
                    const __m128i q16 = _mm_min_epi16(vMax127, _mm_max_epi16(vMin127, _mm_packs_epi32(qi0, qi1)));
                    _mm_storeu_si128(reinterpret_cast<__m128i*>(dstRow + p), q16);
                }
            }
#endif
            for (; p < plen; ++p) {
                if (dstNonFinite[p] != 0u || invScale[p] == 0.0f) {
                    dstRow[p] = 0;
                } else {
                    const float scaled = src[p] * invScale[p];
                    int32_t q = static_cast<int32_t>(scaled >= 0.0f ? (scaled + 0.5f) : (scaled - 0.5f));
                    if (q > 127) q = 127;
                    if (q < -127) q = -127;
                    dstRow[p] = static_cast<BubbleStripQ8Elem>(q);
                }
            }
            for (; p < padPlen; ++p) {
                dstRow[p] = 0;
            }
        }
        for (int32_t k = blkC; k < 8; ++k) {
            memset(chunkTmp[k], 0, padPlen * sizeof(BubbleStripQ8Elem));
        }

        // Transpose 8 x (nBlocks4 * 4) -> dstQ8Strip[b, c8, 4, 8]:
        for (size_t b = 0u; b < nBlocks4; ++b) {
            BubbleStripQ8Elem* dstBlk = dstQ8Strip + (b * nChunks8 + c8) * 32u;
            const size_t p0 = b * 4u;
#if defined(__wasm_simd128__)
            const v128_t v01 = wasm_v128_load64_lane(chunkTmp[1] + p0, wasm_v128_load64_zero(chunkTmp[0] + p0), 1);
            const v128_t v23 = wasm_v128_load64_lane(chunkTmp[3] + p0, wasm_v128_load64_zero(chunkTmp[2] + p0), 1);
            const v128_t v45 = wasm_v128_load64_lane(chunkTmp[5] + p0, wasm_v128_load64_zero(chunkTmp[4] + p0), 1);
            const v128_t v67 = wasm_v128_load64_lane(chunkTmp[7] + p0, wasm_v128_load64_zero(chunkTmp[6] + p0), 1);
            const v128_t t0 = wasm_i16x8_shuffle(v01, v23, 0, 4, 8, 12, 1, 5, 9, 13);
            const v128_t t1 = wasm_i16x8_shuffle(v01, v23, 2, 6, 10, 14, 3, 7, 11, 15);
            const v128_t t2 = wasm_i16x8_shuffle(v45, v67, 0, 4, 8, 12, 1, 5, 9, 13);
            const v128_t t3 = wasm_i16x8_shuffle(v45, v67, 2, 6, 10, 14, 3, 7, 11, 15);
            wasm_v128_store(dstBlk + 0u, wasm_i64x2_shuffle(t0, t2, 0, 2));
            wasm_v128_store(dstBlk + 8u, wasm_i64x2_shuffle(t0, t2, 1, 3));
            wasm_v128_store(dstBlk + 16u, wasm_i64x2_shuffle(t1, t3, 0, 2));
            wasm_v128_store(dstBlk + 24u, wasm_i64x2_shuffle(t1, t3, 1, 3));
#elif defined(__SSE4_1__) || defined(__SSE2__)
            const __m128i r0 = _mm_loadl_epi64(reinterpret_cast<const __m128i*>(chunkTmp[0] + p0));
            const __m128i r1 = _mm_loadl_epi64(reinterpret_cast<const __m128i*>(chunkTmp[1] + p0));
            const __m128i r2 = _mm_loadl_epi64(reinterpret_cast<const __m128i*>(chunkTmp[2] + p0));
            const __m128i r3 = _mm_loadl_epi64(reinterpret_cast<const __m128i*>(chunkTmp[3] + p0));
            const __m128i r4 = _mm_loadl_epi64(reinterpret_cast<const __m128i*>(chunkTmp[4] + p0));
            const __m128i r5 = _mm_loadl_epi64(reinterpret_cast<const __m128i*>(chunkTmp[5] + p0));
            const __m128i r6 = _mm_loadl_epi64(reinterpret_cast<const __m128i*>(chunkTmp[6] + p0));
            const __m128i r7 = _mm_loadl_epi64(reinterpret_cast<const __m128i*>(chunkTmp[7] + p0));
            const __m128i u01 = _mm_unpacklo_epi16(r0, r1);
            const __m128i u23 = _mm_unpacklo_epi16(r2, r3);
            const __m128i u45 = _mm_unpacklo_epi16(r4, r5);
            const __m128i u67 = _mm_unpacklo_epi16(r6, r7);
            const __m128i t0 = _mm_unpacklo_epi32(u01, u23);  // [p0:c0..3, p1:c0..3]
            const __m128i t1 = _mm_unpackhi_epi32(u01, u23);  // [p2:c0..3, p3:c0..3]
            const __m128i t2 = _mm_unpacklo_epi32(u45, u67);  // [p0:c4..7, p1:c4..7]
            const __m128i t3 = _mm_unpackhi_epi32(u45, u67);  // [p2:c4..7, p3:c4..7]
            _mm_storeu_si128(reinterpret_cast<__m128i*>(dstBlk + 0u), _mm_unpacklo_epi64(t0, t2));
            _mm_storeu_si128(reinterpret_cast<__m128i*>(dstBlk + 8u), _mm_unpackhi_epi64(t0, t2));
            _mm_storeu_si128(reinterpret_cast<__m128i*>(dstBlk + 16u), _mm_unpacklo_epi64(t1, t3));
            _mm_storeu_si128(reinterpret_cast<__m128i*>(dstBlk + 24u), _mm_unpackhi_epi64(t1, t3));
#else
            for (int32_t k = 0; k < 8; ++k) {
                const BubbleStripQ8Elem* r = chunkTmp[k] + p0;
                dstBlk[0u + static_cast<size_t>(k)] = r[0];
                dstBlk[8u + static_cast<size_t>(k)] = r[1];
                dstBlk[16u + static_cast<size_t>(k)] = r[2];
                dstBlk[24u + static_cast<size_t>(k)] = r[3];
            }
#endif
        }
    }
}

#if defined(__ARM_NEON) || defined(__aarch64__)
static inline int32_t hsumNeonS32(int32x4_t v) noexcept {
    alignas(16) int32_t tmp[4];
    vst1q_s32(tmp, v);
    return (tmp[0] + tmp[1]) + (tmp[2] + tmp[3]);
}
#elif defined(__wasm_simd128__)
static inline v128_t hsum4WasmS32(v128_t a0, v128_t a1, v128_t a2, v128_t a3) noexcept {
    const v128_t s01 = wasm_i32x4_add(
        wasm_i32x4_shuffle(a0, a1, 0, 2, 4, 6),
        wasm_i32x4_shuffle(a0, a1, 1, 3, 5, 7));
    const v128_t s23 = wasm_i32x4_add(
        wasm_i32x4_shuffle(a2, a3, 0, 2, 4, 6),
        wasm_i32x4_shuffle(a2, a3, 1, 3, 5, 7));
    return wasm_i32x4_add(
        wasm_i32x4_shuffle(s01, s23, 0, 2, 4, 6),
        wasm_i32x4_shuffle(s01, s23, 1, 3, 5, 7));
}
#elif defined(__SSE4_1__) || defined(__SSE2__)
static inline int32_t hsumSseS32(__m128i v) noexcept {
    const __m128i hi = _mm_unpackhi_epi64(v, v);
    const __m128i s2 = _mm_add_epi32(v, hi);
    const __m128i s1 = _mm_add_epi32(s2, _mm_shuffle_epi32(s2, 1));
    return _mm_cvtsi128_si32(s1);
}
static inline void extendS8ToS16Sse(__m128i v, __m128i* outLo, __m128i* outHi) noexcept {
#if defined(__SSE4_1__)
    *outLo = _mm_cvtepi8_epi16(v);
    *outHi = _mm_cvtepi8_epi16(_mm_srli_si128(v, 8));
#else
    const __m128i zero = _mm_setzero_si128();
    *outLo = _mm_srai_epi16(_mm_unpacklo_epi8(zero, v), 8);
    *outHi = _mm_srai_epi16(_mm_unpackhi_epi8(zero, v), 8);
#endif
}
#endif

// Register-resident 2oc x 4px W8A8 microkernel (12 v128 regs, zero stack spills, 0 ULP parity).
static inline void runPw2OcBlock4Q8(
    const PwQ8Ctx* c,
    const BubbleStripQ8Elem* xBlock,
    const float* xScale4,
    const uint8_t* nf4,
    size_t blkStart,
    size_t blkPx,
    int32_t oc) noexcept {
    const size_t nChunks8 = (static_cast<size_t>(c->inC) + 7u) >> 3;
    const size_t planeN = c->planeN;
    const int8_t* wp = c->pwQ8Packed + static_cast<size_t>(oc) * nChunks8 * 8u;
    const BubbleStripQ8Elem* xp = xBlock;
    const float b0 = c->pwB[oc + 0];
    const float b1 = c->pwB[oc + 1];
    const float ws0 = c->pwScales[oc + 0];
    const float ws1 = c->pwScales[oc + 1];
    const size_t off0 = static_cast<size_t>(oc + 0) * planeN + blkStart;
    const size_t off1 = static_cast<size_t>(oc + 1) * planeN + blkStart;
    const float* res0 = c->residualX ? (c->residualX + off0) : nullptr;
    const float* res1 = c->residualX ? (c->residualX + off1) : nullptr;
    const uint8_t nfAny = nf4[0] | nf4[1] | nf4[2] | nf4[3];

#if defined(__wasm_simd128__)
    v128_t a00 = wasm_i32x4_splat(0);
    v128_t a01 = a00;
    v128_t a02 = a00;
    v128_t a03 = a00;
    v128_t a10 = a00;
    v128_t a11 = a00;
    v128_t a12 = a00;
    v128_t a13 = a00;
    for (size_t c8 = 0u; c8 < nChunks8; ++c8) {
        const v128_t wPair = wasm_v128_load(wp);
        wp += 16u;
        const v128_t w0 = wasm_i16x8_extend_low_i8x16(wPair);
        const v128_t w1 = wasm_i16x8_extend_high_i8x16(wPair);

        const v128_t x0 = wasm_v128_load(xp + 0u);
        a00 = wasm_i32x4_add(a00, wasm_i32x4_dot_i16x8(x0, w0));
        a10 = wasm_i32x4_add(a10, wasm_i32x4_dot_i16x8(x0, w1));

        const v128_t x1 = wasm_v128_load(xp + 8u);
        a01 = wasm_i32x4_add(a01, wasm_i32x4_dot_i16x8(x1, w0));
        a11 = wasm_i32x4_add(a11, wasm_i32x4_dot_i16x8(x1, w1));

        const v128_t x2 = wasm_v128_load(xp + 16u);
        a02 = wasm_i32x4_add(a02, wasm_i32x4_dot_i16x8(x2, w0));
        a12 = wasm_i32x4_add(a12, wasm_i32x4_dot_i16x8(x2, w1));

        const v128_t x3 = wasm_v128_load(xp + 24u);
        xp += 32u;
        a03 = wasm_i32x4_add(a03, wasm_i32x4_dot_i16x8(x3, w0));
        a13 = wasm_i32x4_add(a13, wasm_i32x4_dot_i16x8(x3, w1));
    }

    const v128_t dot0 = hsum4WasmS32(a00, a01, a02, a03);
    const v128_t dot1 = hsum4WasmS32(a10, a11, a12, a13);
    const v128_t vXS = wasm_v128_load(xScale4);
    v128_t v0 = wasm_f32x4_add(
        wasm_f32x4_splat(b0),
        wasm_f32x4_mul(wasm_f32x4_convert_i32x4(dot0), wasm_f32x4_mul(vXS, wasm_f32x4_splat(ws0))));
    v128_t v1 = wasm_f32x4_add(
        wasm_f32x4_splat(b1),
        wasm_f32x4_mul(wasm_f32x4_convert_i32x4(dot1), wasm_f32x4_mul(vXS, wasm_f32x4_splat(ws1))));

    if (__builtin_expect(nfAny != 0u, 0)) {
        alignas(16) float t0[4];
        alignas(16) float t1[4];
        wasm_v128_store(t0, v0);
        wasm_v128_store(t1, v1);
        const float qnan = quietNanF();
        for (size_t j = 0u; j < 4u; ++j) {
            if (nf4[j] != 0u) {
                t0[j] = qnan;
                t1[j] = qnan;
            }
        }
        v0 = wasm_v128_load(t0);
        v1 = wasm_v128_load(t1);
    }
    if (__builtin_expect(blkPx == 4u, 1)) {
        storePwBlock4WasmFull(c->out + off0, res0, v0, c->mode);
        storePwBlock4WasmFull(c->out + off1, res1, v1, c->mode);
        return;
    }
    alignas(16) float out0[4];
    alignas(16) float out1[4];
    wasm_v128_store(out0, v0);
    wasm_v128_store(out1, v1);
    storePwBlock8(c->out + off0, res0, out0, blkPx, c->mode);
    storePwBlock8(c->out + off1, res1, out1, blkPx, c->mode);
#else
    int32_t d0[4] = {0, 0, 0, 0};
    int32_t d1[4] = {0, 0, 0, 0};
#if defined(__ARM_NEON) || defined(__aarch64__)
    int32x4_t a00 = vdupq_n_s32(0), a01 = a00, a02 = a00, a03 = a00;
    int32x4_t a10 = a00, a11 = a00, a12 = a00, a13 = a00;
    size_t c8 = 0u;
    for (; c8 + 2u <= nChunks8; c8 += 2u) {
        const int8x16_t wA = vld1q_s8(wp + 0u);
        const int8x16_t wB = vld1q_s8(wp + 16u);
        wp += 32u;
        const int8x8_t w0A = vget_low_s8(wA), w1A = vget_high_s8(wA);
        const int8x8_t w0B = vget_low_s8(wB), w1B = vget_high_s8(wB);

        const int8x16_t x01A = vld1q_s8(xp + 0u);
        const int8x16_t x23A = vld1q_s8(xp + 16u);
        const int8x16_t x01B = vld1q_s8(xp + 32u);
        const int8x16_t x23B = vld1q_s8(xp + 48u);
        xp += 64u;

        a00 = vpadalq_s16(a00, vmlal_s8(vmull_s8(vget_low_s8(x01A), w0A), vget_low_s8(x01B), w0B));
        a10 = vpadalq_s16(a10, vmlal_s8(vmull_s8(vget_low_s8(x01A), w1A), vget_low_s8(x01B), w1B));
        a01 = vpadalq_s16(a01, vmlal_s8(vmull_s8(vget_high_s8(x01A), w0A), vget_high_s8(x01B), w0B));
        a11 = vpadalq_s16(a11, vmlal_s8(vmull_s8(vget_high_s8(x01A), w1A), vget_high_s8(x01B), w1B));
        a02 = vpadalq_s16(a02, vmlal_s8(vmull_s8(vget_low_s8(x23A), w0A), vget_low_s8(x23B), w0B));
        a12 = vpadalq_s16(a12, vmlal_s8(vmull_s8(vget_low_s8(x23A), w1A), vget_low_s8(x23B), w1B));
        a03 = vpadalq_s16(a03, vmlal_s8(vmull_s8(vget_high_s8(x23A), w0A), vget_high_s8(x23B), w0B));
        a13 = vpadalq_s16(a13, vmlal_s8(vmull_s8(vget_high_s8(x23A), w1A), vget_high_s8(x23B), w1B));
    }
    if (c8 < nChunks8) {
        const int8x16_t wA = vld1q_s8(wp);
        const int8x8_t w0A = vget_low_s8(wA), w1A = vget_high_s8(wA);
        const int8x16_t x01A = vld1q_s8(xp + 0u);
        const int8x16_t x23A = vld1q_s8(xp + 16u);
        a00 = vpadalq_s16(a00, vmull_s8(vget_low_s8(x01A), w0A));
        a10 = vpadalq_s16(a10, vmull_s8(vget_low_s8(x01A), w1A));
        a01 = vpadalq_s16(a01, vmull_s8(vget_high_s8(x01A), w0A));
        a11 = vpadalq_s16(a11, vmull_s8(vget_high_s8(x01A), w1A));
        a02 = vpadalq_s16(a02, vmull_s8(vget_low_s8(x23A), w0A));
        a12 = vpadalq_s16(a12, vmull_s8(vget_low_s8(x23A), w1A));
        a03 = vpadalq_s16(a03, vmull_s8(vget_high_s8(x23A), w0A));
        a13 = vpadalq_s16(a13, vmull_s8(vget_high_s8(x23A), w1A));
    }
    d0[0] = hsumNeonS32(a00);
    d0[1] = hsumNeonS32(a01);
    d0[2] = hsumNeonS32(a02);
    d0[3] = hsumNeonS32(a03);
    d1[0] = hsumNeonS32(a10);
    d1[1] = hsumNeonS32(a11);
    d1[2] = hsumNeonS32(a12);
    d1[3] = hsumNeonS32(a13);
#elif defined(__SSE4_1__) || defined(__SSE2__)
    __m128i a00 = _mm_setzero_si128(), a01 = a00, a02 = a00, a03 = a00;
    __m128i a10 = a00, a11 = a00, a12 = a00, a13 = a00;
    for (size_t c8 = 0u; c8 < nChunks8; ++c8) {
        __m128i w0, w1;
        extendS8ToS16Sse(_mm_loadu_si128(reinterpret_cast<const __m128i*>(wp)), &w0, &w1);
        wp += 16u;

        const __m128i x0 = _mm_loadu_si128(reinterpret_cast<const __m128i*>(xp + 0u));
        a00 = _mm_add_epi32(a00, _mm_madd_epi16(x0, w0));
        a10 = _mm_add_epi32(a10, _mm_madd_epi16(x0, w1));

        const __m128i x1 = _mm_loadu_si128(reinterpret_cast<const __m128i*>(xp + 8u));
        a01 = _mm_add_epi32(a01, _mm_madd_epi16(x1, w0));
        a11 = _mm_add_epi32(a11, _mm_madd_epi16(x1, w1));

        const __m128i x2 = _mm_loadu_si128(reinterpret_cast<const __m128i*>(xp + 16u));
        a02 = _mm_add_epi32(a02, _mm_madd_epi16(x2, w0));
        a12 = _mm_add_epi32(a12, _mm_madd_epi16(x2, w1));

        const __m128i x3 = _mm_loadu_si128(reinterpret_cast<const __m128i*>(xp + 24u));
        xp += 32u;
        a03 = _mm_add_epi32(a03, _mm_madd_epi16(x3, w0));
        a13 = _mm_add_epi32(a13, _mm_madd_epi16(x3, w1));
    }
    d0[0] = hsumSseS32(a00);
    d0[1] = hsumSseS32(a01);
    d0[2] = hsumSseS32(a02);
    d0[3] = hsumSseS32(a03);
    d1[0] = hsumSseS32(a10);
    d1[1] = hsumSseS32(a11);
    d1[2] = hsumSseS32(a12);
    d1[3] = hsumSseS32(a13);
#else
    for (size_t c8 = 0u; c8 < nChunks8; ++c8) {
        const int8_t* w0 = wp + 0u;
        const int8_t* w1 = wp + 8u;
        wp += 16u;
        const BubbleStripQ8Elem* x0 = xp + 0u;
        const BubbleStripQ8Elem* x1 = xp + 8u;
        const BubbleStripQ8Elem* x2 = xp + 16u;
        const BubbleStripQ8Elem* x3 = xp + 24u;
        xp += 32u;
        for (size_t k = 0u; k < 8u; ++k) {
            const int32_t vw0 = static_cast<int32_t>(w0[k]);
            const int32_t vw1 = static_cast<int32_t>(w1[k]);
            const int32_t vx0 = static_cast<int32_t>(x0[k]);
            const int32_t vx1 = static_cast<int32_t>(x1[k]);
            const int32_t vx2 = static_cast<int32_t>(x2[k]);
            const int32_t vx3 = static_cast<int32_t>(x3[k]);
            d0[0] += vx0 * vw0;
            d1[0] += vx0 * vw1;
            d0[1] += vx1 * vw0;
            d1[1] += vx1 * vw1;
            d0[2] += vx2 * vw0;
            d1[2] += vx2 * vw1;
            d0[3] += vx3 * vw0;
            d1[3] += vx3 * vw1;
        }
    }
#endif
    alignas(16) float out0[4];
    alignas(16) float out1[4];
    const float qnan = quietNanF();
    for (size_t j = 0u; j < blkPx; ++j) {
        if (nfAny != 0u && nf4[j] != 0u) {
            out0[j] = qnan;
            out1[j] = qnan;
        } else {
            out0[j] = b0 + static_cast<float>(d0[j]) * (xScale4[j] * ws0);
            out1[j] = b1 + static_cast<float>(d1[j]) * (xScale4[j] * ws1);
        }
    }
    storePwBlock8(c->out + off0, res0, out0, blkPx, c->mode);
    storePwBlock8(c->out + off1, res1, out1, blkPx, c->mode);
#endif
}

// Tail 1oc x 4px W8A8 microkernel for odd outC.
static inline void runPw1OcBlock4Q8(
    const PwQ8Ctx* c,
    const BubbleStripQ8Elem* xBlock,
    const float* xScale4,
    const uint8_t* nf4,
    size_t blkStart,
    size_t blkPx,
    int32_t oc) noexcept {
    const size_t nChunks8 = (static_cast<size_t>(c->inC) + 7u) >> 3;
    const size_t planeN = c->planeN;
    const int8_t* wp = c->pwQ8Packed + static_cast<size_t>(oc) * nChunks8 * 8u;
    const BubbleStripQ8Elem* xp = xBlock;
    const float b0 = c->pwB[oc];
    const float ws0 = c->pwScales[oc];
    const size_t off0 = static_cast<size_t>(oc) * planeN + blkStart;
    const float* res0 = c->residualX ? (c->residualX + off0) : nullptr;
    const uint8_t nfAny = nf4[0] | nf4[1] | nf4[2] | nf4[3];

#if defined(__wasm_simd128__)
    v128_t a00 = wasm_i32x4_splat(0);
    v128_t a01 = a00;
    v128_t a02 = a00;
    v128_t a03 = a00;
    for (size_t c8 = 0u; c8 < nChunks8; ++c8) {
        const v128_t w0 = wasm_i16x8_load8x8(wp);
        wp += 8u;
        a00 = wasm_i32x4_add(a00, wasm_i32x4_dot_i16x8(wasm_v128_load(xp + 0u), w0));
        a01 = wasm_i32x4_add(a01, wasm_i32x4_dot_i16x8(wasm_v128_load(xp + 8u), w0));
        a02 = wasm_i32x4_add(a02, wasm_i32x4_dot_i16x8(wasm_v128_load(xp + 16u), w0));
        a03 = wasm_i32x4_add(a03, wasm_i32x4_dot_i16x8(wasm_v128_load(xp + 24u), w0));
        xp += 32u;
    }
    const v128_t dot0 = hsum4WasmS32(a00, a01, a02, a03);
    v128_t v0 = wasm_f32x4_add(
        wasm_f32x4_splat(b0),
        wasm_f32x4_mul(wasm_f32x4_convert_i32x4(dot0),
                       wasm_f32x4_mul(wasm_v128_load(xScale4), wasm_f32x4_splat(ws0))));
    if (__builtin_expect(nfAny != 0u, 0)) {
        alignas(16) float t0[4];
        wasm_v128_store(t0, v0);
        const float qnan = quietNanF();
        for (size_t j = 0u; j < 4u; ++j) {
            if (nf4[j] != 0u) t0[j] = qnan;
        }
        v0 = wasm_v128_load(t0);
    }
    if (__builtin_expect(blkPx == 4u, 1)) {
        storePwBlock4WasmFull(c->out + off0, res0, v0, c->mode);
        return;
    }
    alignas(16) float out0[4];
    wasm_v128_store(out0, v0);
    storePwBlock8(c->out + off0, res0, out0, blkPx, c->mode);
#else
    int32_t d0[4] = {0, 0, 0, 0};
#if defined(__ARM_NEON) || defined(__aarch64__)
    int32x4_t a00 = vdupq_n_s32(0), a01 = a00, a02 = a00, a03 = a00;
    for (size_t c8 = 0u; c8 < nChunks8; ++c8) {
        const int8x8_t w0 = vld1_s8(wp);
        wp += 8u;
        const int8x16_t x01 = vld1q_s8(xp + 0u);
        const int8x16_t x23 = vld1q_s8(xp + 16u);
        xp += 32u;
        a00 = vpadalq_s16(a00, vmull_s8(vget_low_s8(x01), w0));
        a01 = vpadalq_s16(a01, vmull_s8(vget_high_s8(x01), w0));
        a02 = vpadalq_s16(a02, vmull_s8(vget_low_s8(x23), w0));
        a03 = vpadalq_s16(a03, vmull_s8(vget_high_s8(x23), w0));
    }
    d0[0] = hsumNeonS32(a00);
    d0[1] = hsumNeonS32(a01);
    d0[2] = hsumNeonS32(a02);
    d0[3] = hsumNeonS32(a03);
#elif defined(__SSE4_1__) || defined(__SSE2__)
    __m128i a00 = _mm_setzero_si128(), a01 = a00, a02 = a00, a03 = a00;
    for (size_t c8 = 0u; c8 < nChunks8; ++c8) {
        __m128i w0, wUnused;
        extendS8ToS16Sse(_mm_loadl_epi64(reinterpret_cast<const __m128i*>(wp)), &w0, &wUnused);
        wp += 8u;
        a00 = _mm_add_epi32(a00, _mm_madd_epi16(_mm_loadu_si128(reinterpret_cast<const __m128i*>(xp + 0u)), w0));
        a01 = _mm_add_epi32(a01, _mm_madd_epi16(_mm_loadu_si128(reinterpret_cast<const __m128i*>(xp + 8u)), w0));
        a02 = _mm_add_epi32(a02, _mm_madd_epi16(_mm_loadu_si128(reinterpret_cast<const __m128i*>(xp + 16u)), w0));
        a03 = _mm_add_epi32(a03, _mm_madd_epi16(_mm_loadu_si128(reinterpret_cast<const __m128i*>(xp + 24u)), w0));
        xp += 32u;
    }
    d0[0] = hsumSseS32(a00);
    d0[1] = hsumSseS32(a01);
    d0[2] = hsumSseS32(a02);
    d0[3] = hsumSseS32(a03);
#else
    for (size_t c8 = 0u; c8 < nChunks8; ++c8) {
        const int8_t* w0 = wp;
        wp += 8u;
        const BubbleStripQ8Elem* x0 = xp + 0u;
        const BubbleStripQ8Elem* x1 = xp + 8u;
        const BubbleStripQ8Elem* x2 = xp + 16u;
        const BubbleStripQ8Elem* x3 = xp + 24u;
        xp += 32u;
        for (size_t k = 0u; k < 8u; ++k) {
            const int32_t vw0 = static_cast<int32_t>(w0[k]);
            d0[0] += static_cast<int32_t>(x0[k]) * vw0;
            d0[1] += static_cast<int32_t>(x1[k]) * vw0;
            d0[2] += static_cast<int32_t>(x2[k]) * vw0;
            d0[3] += static_cast<int32_t>(x3[k]) * vw0;
        }
    }
#endif
    alignas(16) float out0[4];
    const float qnan = quietNanF();
    for (size_t j = 0u; j < blkPx; ++j) {
        out0[j] = (nfAny != 0u && nf4[j] != 0u)
                      ? qnan
                      : (b0 + static_cast<float>(d0[j]) * (xScale4[j] * ws0));
    }
    storePwBlock8(c->out + off0, res0, out0, blkPx, c->mode);
#endif
}

static void pointwiseConv1x1Q8(
    const PwQ8Ctx* c,
    const int8_t* stripQ8Bytes,
    const float* xScale,
    const uint8_t* nf,
    size_t stripStart,
    size_t plen,
    int32_t ocStart,
    int32_t ocEnd) noexcept {
    const BubbleStripQ8Elem* stripQ8 = reinterpret_cast<const BubbleStripQ8Elem*>(stripQ8Bytes);
    const size_t nChunks8 = (static_cast<size_t>(c->inC) + 7u) >> 3;
    const size_t blockStride = nChunks8 * 32u;
    const size_t nBlocks4 = (plen + 3u) >> 2;
    const size_t ocSpan = static_cast<size_t>(ocEnd - ocStart);
    const bool largeWeights = (ocSpan * nChunks8 * 8u) > 65536u;

    if (largeWeights) {
        int32_t oc = ocStart;
        for (; oc + 2 <= ocEnd; oc += 2) {
            for (size_t b = 0u; b < nBlocks4; ++b) {
                const size_t blkOff = b * 4u;
                const size_t rem = plen - blkOff;
                const size_t blkPx = rem < 4u ? rem : 4u;
                runPw2OcBlock4Q8(
                    c, stripQ8 + b * blockStride, xScale + blkOff, nf + blkOff,
                    stripStart + blkOff, blkPx, oc);
            }
        }
        for (; oc < ocEnd; ++oc) {
            for (size_t b = 0u; b < nBlocks4; ++b) {
                const size_t blkOff = b * 4u;
                const size_t rem = plen - blkOff;
                const size_t blkPx = rem < 4u ? rem : 4u;
                runPw1OcBlock4Q8(
                    c, stripQ8 + b * blockStride, xScale + blkOff, nf + blkOff,
                    stripStart + blkOff, blkPx, oc);
            }
        }
    } else {
        for (size_t b = 0u; b < nBlocks4; ++b) {
            const size_t blkOff = b * 4u;
            const size_t rem = plen - blkOff;
            const size_t blkPx = rem < 4u ? rem : 4u;
            const BubbleStripQ8Elem* xBlk = stripQ8 + b * blockStride;
            const float* xsBlk = xScale + blkOff;
            const uint8_t* nfBlk = nf + blkOff;
            int32_t oc = ocStart;
            for (; oc + 2 <= ocEnd; oc += 2) {
                runPw2OcBlock4Q8(c, xBlk, xsBlk, nfBlk, stripStart + blkOff, blkPx, oc);
            }
            for (; oc < ocEnd; ++oc) {
                runPw1OcBlock4Q8(c, xBlk, xsBlk, nfBlk, stripStart + blkOff, blkPx, oc);
            }
        }
    }
}

static void pwWorkerByTileQ8(void* rawCtx, int32_t stripIdx, int32_t workerId) noexcept {
    const PwQ8Ctx* c = static_cast<const PwQ8Ctx*>(rawCtx);
    if (c->cancel->cancelled()) return;
    const size_t stripStart = static_cast<size_t>(stripIdx) * kPwStripPx;
    if (stripStart >= c->planeN) return;
    const size_t rem = c->planeN - stripStart;
    const size_t plen = rem < kPwStripPx ? rem : kPwStripPx;
    float* workerFloat = c->stripFloatPool + static_cast<size_t>(workerId) * c->stripFloatStrideFloats;
    int8_t* workerQ8 = c->stripQ8Pool + static_cast<size_t>(workerId) * c->stripQ8StrideBytes;
    float* workerScale = c->stripScalePool + static_cast<size_t>(workerId) * kPwStripPx;
    uint8_t* workerNf = c->stripNonFinitePool + static_cast<size_t>(workerId) * kPwStripPx;
    packChwStrip4Q8(c, stripStart, plen, workerFloat, workerQ8, workerScale, workerNf);
    pointwiseConv1x1Q8(c, workerQ8, workerScale, workerNf, stripStart, plen, 0, c->outC);
}

static void pwWorkerByOcGroupQ8(void* rawCtx, int32_t groupIdx, int32_t workerId) noexcept {
    const PwQ8Ctx* c = static_cast<const PwQ8Ctx*>(rawCtx);
    if (c->cancel->cancelled()) return;
    const int32_t ocStart = groupIdx * 4;
    if (ocStart >= c->outC) return;
    const int32_t ocEnd = minI32(c->outC, ocStart + 4);
    float* workerFloat = c->stripFloatPool + static_cast<size_t>(workerId) * c->stripFloatStrideFloats;
    int8_t* workerQ8 = c->stripQ8Pool + static_cast<size_t>(workerId) * c->stripQ8StrideBytes;
    float* workerScale = c->stripScalePool + static_cast<size_t>(workerId) * kPwStripPx;
    uint8_t* workerNf = c->stripNonFinitePool + static_cast<size_t>(workerId) * kPwStripPx;
    for (size_t stripStart = 0u; stripStart < c->planeN; stripStart += kPwStripPx) {
        const size_t rem = c->planeN - stripStart;
        const size_t plen = rem < kPwStripPx ? rem : kPwStripPx;
        packChwStrip4Q8(c, stripStart, plen, workerFloat, workerQ8, workerScale, workerNf);
        pointwiseConv1x1Q8(c, workerQ8, workerScale, workerNf, stripStart, plen, ocStart, ocEnd);
    }
}

static BubbleStatusC runPwTiledQ8(const PwQ8Ctx& ctx) noexcept {
    if (ctx.cancel->cancelled()) return BUBBLE_STATUS_CANCELED;
    const int32_t numStrips = static_cast<int32_t>((ctx.planeN + kPwStripPx - 1u) / kPwStripPx);
    if (numStrips >= kMaxPoolThreads || ctx.outC < 8) {
        parallelFor(numStrips, &pwWorkerByTileQ8, const_cast<PwQ8Ctx*>(&ctx));
    } else {
        const int32_t numGroups = (ctx.outC + 3) / 4;
        parallelFor(numGroups, &pwWorkerByOcGroupQ8, const_cast<PwQ8Ctx*>(&ctx));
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
    const float* pwWPacked4,
    const float* pwB,
    float* dwBuf,
    float* stripBufPool,
    size_t stripStrideFloats,
    float* out,
    const CancelProbe& cancel) noexcept {
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
    const size_t planeN = static_cast<size_t>(h) * static_cast<size_t>(w);

    DsResDwCtx dwCtx{x, h, w, dilation, dwW, dwB, dwBuf, &cancel};
    parallelFor(ch, &dsResDwWorker, &dwCtx);
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    PwTiledCtx pwCtx{
        dwBuf, ch, nullptr, 0, nullptr, 0,
        x, ch, ch, planeN, pwW, pwWPacked4, pwB, stripBufPool, stripStrideFloats, out, 1, &cancel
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
    int32_t cRaw,
    int32_t outC,
    int32_t S,
    const float* pwW,
    const float* pwWPacked4,
    const float* pwB,
    float* upBufScratch,
    float* stripBufPool,
    size_t stripStrideFloats,
    float* out,
    const CancelProbe& cancel) noexcept {
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
    const int32_t halfS = S / 2;
    const size_t planeN = static_cast<size_t>(S) * static_cast<size_t>(S);

    RefineUpCtx upCtx{u1, halfS, upBufScratch, &cancel};
    parallelFor(cU1, &refineUpWorker, &upCtx);
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    PwTiledCtx pwCtx{
        upBufScratch, cU1, s0, cS0, rawX, cRaw,
        nullptr, cU1 + cS0 + cRaw, outC, planeN, pwW, pwWPacked4, pwB, stripBufPool, stripStrideFloats, out, 0, &cancel
    };
    return runPwTiled(pwCtx);
}

// -----------------------------------------------------------------------------
// TinyBottleneckMHSA at S/16 (v4 arch=4):
//   qkv = conv1x1(cb -> 3*dAttn, linear)
//   Add deterministic 2D SinCos PosEmbed to Q and K (V untouched)
//   Per-head attention: softmax((Q_h^T @ K_h) / sqrt(hd)) @ V_h^T
//   x_out = x + conv1x1(dAttn -> cb, linear)
// 1T vs 4T pthread pool produces 0-LSB identical output.
// -----------------------------------------------------------------------------

constexpr int32_t kMhsaQueryTile = 32;

struct MhsaAttnCtx {
    const float* Q;
    const float* K;
    const float* V;
    float* out;
    float* scoresPool;
    int32_t numHeads;
    int32_t hd;
    int32_t tilesPerHead;
    size_t N;
    float scale;
    const CancelProbe* cancel;
    int32_t* nonFiniteDetected;
};

static void mhsaAttnWorker(void* rawCtx, int32_t taskIdx, int32_t workerId) noexcept {
    const MhsaAttnCtx* c = static_cast<const MhsaAttnCtx*>(rawCtx);
    if (c->cancel->cancelled()) return;
    const int32_t h = taskIdx / c->tilesPerHead;
    const int32_t tile = taskIdx - h * c->tilesPerHead;
    const size_t N = c->N;
    const size_t qStart = static_cast<size_t>(tile) * static_cast<size_t>(kMhsaQueryTile);
    if (qStart >= N) return;
    const size_t qEnd = (qStart + static_cast<size_t>(kMhsaQueryTile) < N)
                            ? (qStart + static_cast<size_t>(kMhsaQueryTile))
                            : N;
    const int32_t hd = c->hd;
    const float scale = c->scale;
    const size_t headOff = static_cast<size_t>(h) * static_cast<size_t>(hd) * N;
    const float* Qh = c->Q + headOff;
    const float* Kh = c->K + headOff;
    const float* Vh = c->V + headOff;
    float* Oh = c->out + headOff;
    float* scores = c->scoresPool + static_cast<size_t>(workerId) * N;

    for (size_t qi = qStart; qi < qEnd; ++qi) {
        if ((qi & 15u) == 0u && c->cancel->cancelled()) return;

        // scores[j] = sum_{d=0}^{hd-1} Q_h[d, qi] * K_h[d, j]
        fillPlane(scores, N, 0.0f);
        for (int32_t d = 0; d < hd; ++d) {
            const float qv = Qh[static_cast<size_t>(d) * N + qi];
            if (qv != 0.0f) {
                axpyPlane(scores, Kh + static_cast<size_t>(d) * N, N, qv);
            }
        }

        // Scale and numerically stable max-subtracted Softmax via expf.
        // Detect non-finite scores/sumExp without clamping finite scores (0-LSB exact parity).
        float maxScore = 0.0f;
        bool rowNonFinite = false;
        for (size_t j = 0u; j < N; ++j) {
            const float s = scores[j] * scale;
            scores[j] = s;
            if (!isfinite(s)) {
                rowNonFinite = true;
            } else if (j == 0u || s > maxScore) {
                maxScore = s;
            }
        }
        float sumExp = 0.0f;
        if (!rowNonFinite) {
            for (size_t j = 0u; j < N; ++j) {
                const float diff = scores[j] - maxScore;
                const float e = (diff <= -104.0f) ? 0.0f : expf(diff);
                scores[j] = e;
                sumExp += e;
            }
            if (!isfinite(sumExp) || !(sumExp > 0.0f)) {
                rowNonFinite = true;
            }
        }
        if (rowNonFinite) {
            if (c->nonFiniteDetected) {
                __atomic_store_n(c->nonFiniteDetected, 1, __ATOMIC_RELAXED);
            }
            const float qnan = quietNanF();
            for (int32_t d = 0; d < hd; ++d) {
                Oh[static_cast<size_t>(d) * N + qi] = qnan;
            }
            continue;
        }
        const float invSum = 1.0f / sumExp;
        for (size_t j = 0u; j < N; ++j) {
            scores[j] *= invSum;
        }

        // O_h[d, qi] = sum_{j=0}^{N-1} V_h[d, j] * attn[qi, j]
        for (int32_t d = 0; d < hd; ++d) {
            const float ov = dotPlane(Vh + static_cast<size_t>(d) * N, scores, N);
            if (!isfinite(ov)) {
                if (c->nonFiniteDetected) {
                    __atomic_store_n(c->nonFiniteDetected, 1, __ATOMIC_RELAXED);
                }
                Oh[static_cast<size_t>(d) * N + qi] = quietNanF();
            } else {
                Oh[static_cast<size_t>(d) * N + qi] = ov;
            }
        }
    }
}

static BubbleStatusC tinyBottleneckMhsa(
    const float* x,
    int32_t cb,
    int32_t H,
    int32_t W,
    int32_t dAttn,
    int32_t numHeads,
    const float* qkvW,
    const float* qkvWPacked4,
    const float* qkvB,
    const float* projW,
    const float* projWPacked4,
    const float* projB,
    float* mhsaQkv,
    float* mhsaOut,
    float* mhsaScores,
    float* stripBufPool,
    size_t stripStrideFloats,
    float* out,
    const CancelProbe& cancel,
    int32_t* nonFiniteDetected) noexcept {
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
    if (dAttn < 16 || dAttn > 128 || (dAttn & 3) != 0 || numHeads <= 0 || (dAttn % numHeads) != 0 ||
        H <= 0 || W <= 0 || H > 32 || W > 32) {
        return BUBBLE_STATUS_INVALID_ARG;
    }

    const size_t N = static_cast<size_t>(H) * static_cast<size_t>(W);
    const int32_t qkvC = 3 * dAttn;

    // 1. qkv = conv1x1(cb -> 3*dAttn, linear) into mhsaQkv
    {
        PwTiledCtx qkvCtx{
            x, cb, nullptr, 0, nullptr, 0,
            nullptr, cb, qkvC, N, qkvW, qkvWPacked4, qkvB, stripBufPool, stripStrideFloats, mhsaQkv, 3, &cancel
        };
        const BubbleStatusC st = runPwTiled(qkvCtx);
        if (st != BUBBLE_STATUS_OK) return st;
    }

    // 2. Deterministic 2D SinCos PosEmbed added to Q and K (V untouched).
    float* Q = mhsaQkv;
    float* K = mhsaQkv + static_cast<size_t>(dAttn) * N;
    const float* V = mhsaQkv + static_cast<size_t>(2 * dAttn) * N;

    const int32_t qDim = dAttn / 4;
    const float scaleY = 24.0f / static_cast<float>(H);
    const float scaleX = 24.0f / static_cast<float>(W);

    float sinY[32];
    float cosY[32];
    float sinX[32];
    float cosX[32];
    for (int32_t k = 0; k < qDim; ++k) {
        const float invFreq = expf(-9.21034037f * static_cast<float>(k) / static_cast<float>(qDim));
        for (int32_t y = 0; y < H; ++y) {
            const float py = static_cast<float>(y) * scaleY;
            maSinCos(py * invFreq, &sinY[y], &cosY[y]);
        }
        for (int32_t xPos = 0; xPos < W; ++xPos) {
            const float px = static_cast<float>(xPos) * scaleX;
            maSinCos(px * invFreq, &sinX[xPos], &cosX[xPos]);
        }

        const size_t off0 = static_cast<size_t>(0 * qDim + k) * N;
        const size_t off1 = static_cast<size_t>(1 * qDim + k) * N;
        const size_t off2 = static_cast<size_t>(2 * qDim + k) * N;
        const size_t off3 = static_cast<size_t>(3 * qDim + k) * N;
        float* q0 = Q + off0;
        float* k0 = K + off0;
        float* q1 = Q + off1;
        float* k1 = K + off1;
        float* q2 = Q + off2;
        float* k2 = K + off2;
        float* q3 = Q + off3;
        float* k3 = K + off3;

        for (int32_t y = 0; y < H; ++y) {
            const size_t rowOff = static_cast<size_t>(y) * static_cast<size_t>(W);
            const float sy = sinY[y];
            const float cy = cosY[y];
            for (int32_t xPos = 0; xPos < W; ++xPos) {
                const size_t idx = rowOff + static_cast<size_t>(xPos);
                const float sx = sinX[xPos];
                const float cx = cosX[xPos];
                q0[idx] += sy;
                k0[idx] += sy;
                q1[idx] += cy;
                k1[idx] += cy;
                q2[idx] += sx;
                k2[idx] += sx;
                q3[idx] += cx;
                k3[idx] += cx;
            }
        }
    }
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    // 3. Multi-head scaled dot-product attention into mhsaOut.
    const int32_t hd = dAttn / numHeads;
    const float attnScale = 1.0f / sqrtf(static_cast<float>(hd));
    const int32_t tilesPerHead = static_cast<int32_t>((N + static_cast<size_t>(kMhsaQueryTile) - 1u) /
                                                      static_cast<size_t>(kMhsaQueryTile));
    MhsaAttnCtx attnCtx{
        Q, K, V, mhsaOut, mhsaScores, numHeads, hd, tilesPerHead, N, attnScale, &cancel, nonFiniteDetected
    };
    parallelFor(numHeads * tilesPerHead, &mhsaAttnWorker, &attnCtx);
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    // 4. proj = conv1x1(dAttn -> cb, linear) + residual x_out = x + proj
    PwTiledCtx projCtx{
        mhsaOut, dAttn, nullptr, 0, nullptr, 0,
        x, dAttn, cb, N, projW, projWPacked4, projB, stripBufPool, stripStrideFloats, out, 4, &cancel
    };
    return runPwTiled(projCtx);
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
    const float* pwWPacked4,
    const float* pwB,
    float* upPlaneSlots,
    float* dwBuf,
    float* stripBufPool,
    size_t stripStrideFloats,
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
        nullptr, inC, outC, outPlaneN, pwW, pwWPacked4, pwB, stripBufPool, stripStrideFloats, out, 0, &cancel
    };
    return runPwTiled(pwCtx);
}

// Arch=5 DSResBlock with parallel 15x1 + 1x15 StripDW (enc1_res & enc2_res):
//   dwPreAct = (dw3x3_linear(x) + strip15x1_linear(x)) + strip1x15_linear(x)
//   dwBuf    = SiLU(dwPreAct)
//   out      = SiLU(x + PWConv1x1(dwBuf))  [FP32 when quantMode==1, W8A8 when quantMode==2]
struct DsResStripDwCtx {
    const float* x;
    int32_t h;
    int32_t w;
    const float* dwW;
    const float* dwB;
    const float* stripVW;
    const float* stripVB;
    const float* stripHW;
    const float* stripHB;
    float* dwBuf;
    const CancelProbe* cancel;
};

static void dsResStripDwWorker(void* rawCtx, int32_t ic, int32_t /*workerId*/) noexcept {
    DsResStripDwCtx* c = static_cast<DsResStripDwCtx*>(rawCtx);
    if (c->cancel->cancelled()) return;
    const size_t planeN = static_cast<size_t>(c->h) * static_cast<size_t>(c->w);
    const float* srcPlane = c->x + static_cast<size_t>(ic) * planeN;
    float* dstPlane = c->dwBuf + static_cast<size_t>(ic) * planeN;
    dwConv3x3LinearPlane(srcPlane, c->h, c->w, 1, 1, c->dwW + static_cast<size_t>(ic) * 9u, c->dwB[ic], dstPlane);
    stripDw15x1AddPlane(srcPlane, c->h, c->w, c->stripVW + static_cast<size_t>(ic) * 15u, c->stripVB[ic], dstPlane);
    stripDw1x15AddPlane(srcPlane, c->h, c->w, c->stripHW + static_cast<size_t>(ic) * 15u, c->stripHB[ic], dstPlane);
    applySiluPlane(dstPlane, planeN);
}

static BubbleStatusC dsResBlockQ8(
    const float* x,
    int32_t ch,
    int32_t h,
    int32_t w,
    int32_t dilation,
    const float* dwW,
    const float* dwB,
    const int8_t* pwQ8Packed,
    const float* pwScales,
    const float* pwB,
    float* dwBuf,
    float* stripFloatPool,
    size_t stripFloatStrideFloats,
    int8_t* stripQ8Pool,
    size_t stripQ8StrideBytes,
    float* stripScalePool,
    uint8_t* stripNfPool,
    float* out,
    const CancelProbe& cancel) noexcept {
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
    const size_t planeN = static_cast<size_t>(h) * static_cast<size_t>(w);

    DsResDwCtx dwCtx{x, h, w, dilation, dwW, dwB, dwBuf, &cancel};
    parallelFor(ch, &dsResDwWorker, &dwCtx);
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    PwQ8Ctx pwCtx{
        dwBuf, ch, nullptr, 0, nullptr, 0,
        x, ch, ch, planeN, pwQ8Packed, pwScales, pwB,
        stripFloatPool, stripFloatStrideFloats,
        stripQ8Pool, stripQ8StrideBytes, stripScalePool, stripNfPool, out, 1, &cancel
    };
    return runPwTiledQ8(pwCtx);
}

static BubbleStatusC dsResBlockWithStripFp32(
    const float* x,
    int32_t ch,
    int32_t h,
    int32_t w,
    const float* dwW,
    const float* dwB,
    const float* stripVW,
    const float* stripVB,
    const float* stripHW,
    const float* stripHB,
    const float* pwW,
    const float* pwWPacked4,
    const float* pwB,
    float* dwBuf,
    float* stripBufPool,
    size_t stripStrideFloats,
    float* out,
    const CancelProbe& cancel) noexcept {
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
    const size_t planeN = static_cast<size_t>(h) * static_cast<size_t>(w);

    DsResStripDwCtx dwCtx{x, h, w, dwW, dwB, stripVW, stripVB, stripHW, stripHB, dwBuf, &cancel};
    parallelFor(ch, &dsResStripDwWorker, &dwCtx);
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    PwTiledCtx pwCtx{
        dwBuf, ch, nullptr, 0, nullptr, 0,
        x, ch, ch, planeN, pwW, pwWPacked4, pwB, stripBufPool, stripStrideFloats, out, 1, &cancel
    };
    return runPwTiled(pwCtx);
}

static BubbleStatusC dsResBlockWithStripQ8(
    const float* x,
    int32_t ch,
    int32_t h,
    int32_t w,
    const float* dwW,
    const float* dwB,
    const float* stripVW,
    const float* stripVB,
    const float* stripHW,
    const float* stripHB,
    const int8_t* pwQ8Packed,
    const float* pwScales,
    const float* pwB,
    float* dwBuf,
    float* stripFloatPool,
    size_t stripFloatStrideFloats,
    int8_t* stripQ8Pool,
    size_t stripQ8StrideBytes,
    float* stripScalePool,
    uint8_t* stripNfPool,
    float* out,
    const CancelProbe& cancel) noexcept {
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
    const size_t planeN = static_cast<size_t>(h) * static_cast<size_t>(w);

    DsResStripDwCtx dwCtx{x, h, w, dwW, dwB, stripVW, stripVB, stripHW, stripHB, dwBuf, &cancel};
    parallelFor(ch, &dsResStripDwWorker, &dwCtx);
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    PwQ8Ctx pwCtx{
        dwBuf, ch, nullptr, 0, nullptr, 0,
        x, ch, ch, planeN, pwQ8Packed, pwScales, pwB,
        stripFloatPool, stripFloatStrideFloats,
        stripQ8Pool, stripQ8StrideBytes, stripScalePool, stripNfPool, out, 1, &cancel
    };
    return runPwTiledQ8(pwCtx);
}

static BubbleStatusC dsConvBlockQ8(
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
    const int8_t* pwQ8Packed,
    const float* pwScales,
    const float* pwB,
    float* upPlaneSlots,
    float* dwBuf,
    float* stripFloatPool,
    size_t stripFloatStrideFloats,
    int8_t* stripQ8Pool,
    size_t stripQ8StrideBytes,
    float* stripScalePool,
    uint8_t* stripNfPool,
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

    PwQ8Ctx pwCtx{
        dwBuf, inC, nullptr, 0, nullptr, 0,
        nullptr, inC, outC, outPlaneN, pwQ8Packed, pwScales, pwB,
        stripFloatPool, stripFloatStrideFloats,
        stripQ8Pool, stripQ8StrideBytes, stripScalePool, stripNfPool, out, 0, &cancel
    };
    return runPwTiledQ8(pwCtx);
}

static BubbleStatusC refineProj1x1SiluQ8(
    const float* u1,
    int32_t cU1,
    const float* s0,
    int32_t cS0,
    const float* rawX,
    int32_t cRaw,
    int32_t outC,
    int32_t S,
    const int8_t* pwQ8Packed,
    const float* pwScales,
    const float* pwB,
    float* upBufScratch,
    float* stripFloatPool,
    size_t stripFloatStrideFloats,
    int8_t* stripQ8Pool,
    size_t stripQ8StrideBytes,
    float* stripScalePool,
    uint8_t* stripNfPool,
    float* out,
    const CancelProbe& cancel) noexcept {
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
    const int32_t halfS = S / 2;
    const size_t planeN = static_cast<size_t>(S) * static_cast<size_t>(S);

    RefineUpCtx upCtx{u1, halfS, upBufScratch, &cancel};
    parallelFor(cU1, &refineUpWorker, &upCtx);
    if (cancel.cancelled()) return BUBBLE_STATUS_CANCELED;

    PwQ8Ctx pwCtx{
        upBufScratch, cU1, s0, cS0, rawX, cRaw,
        nullptr, cU1 + cS0 + cRaw, outC, planeN, pwQ8Packed, pwScales, pwB,
        stripFloatPool, stripFloatStrideFloats,
        stripQ8Pool, stripQ8StrideBytes, stripScalePool, stripNfPool, out, 0, &cancel
    };
    return runPwTiledQ8(pwCtx);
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

// Surgery C (Architect #2): Bounded interior hole fill for Stage-3.
// Rejects huge low-probability holes (e.g., character silhouettes inside a swallowed panel corridor:
// holeArea > 1800 * sRatio^2 && holeMeanProb < 0.48f), while filling valid internal text-stroke
// cavities in outFilled (prob is read-only here; the >= 0.75f kanji probability floor is deferred
// until AFTER Step 5 quality gates pass so weak activation rings cannot bypass meanProb/highConfRatio).
static void fillBoundedBubbleHolesSq(
    const uint8_t* region,
    int32_t size,
    const float* prob,
    uint8_t* outFilled,
    uint8_t* workExt,
    uint32_t* queueBuf) noexcept {
    const size_t w = static_cast<size_t>(size);
    const size_t planeN = w * w;
    const int32_t last = size - 1;
    const float sRatio = static_cast<float>(size) * (1.0f / 256.0f);
    const int32_t maxLowProbHoleArea = roundHalfUp(1800.0f * sRatio * sRatio);

    memcpy(outFilled, region, planeN);
    memset(workExt, 0, planeN);

    int32_t head = 0;
    int32_t tail = 0;
    auto pushBorder = [&](int32_t x, int32_t y) noexcept {
        const size_t idx = static_cast<size_t>(y) * w + static_cast<size_t>(x);
        if (!region[idx] && !workExt[idx]) {
            workExt[idx] = 1u;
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
        if (cx > 0 && !region[cur - 1u] && !workExt[cur - 1u]) {
            workExt[cur - 1u] = 1u;
            queueBuf[tail++] = packXY(cx - 1, cy);
        }
        if (cx < last && !region[cur + 1u] && !workExt[cur + 1u]) {
            workExt[cur + 1u] = 1u;
            queueBuf[tail++] = packXY(cx + 1, cy);
        }
        if (cy > 0 && !region[cur - w] && !workExt[cur - w]) {
            workExt[cur - w] = 1u;
            queueBuf[tail++] = packXY(cx, cy - 1);
        }
        if (cy < last && !region[cur + w] && !workExt[cur + w]) {
            workExt[cur + w] = 1u;
            queueBuf[tail++] = packXY(cx, cy + 1);
        }
    }

    for (int32_t sy = 1; sy < last; ++sy) {
        const size_t sRow = static_cast<size_t>(sy) * w;
        for (int32_t sx = 1; sx < last; ++sx) {
            const size_t startIdx = sRow + static_cast<size_t>(sx);
            if (region[startIdx] || workExt[startIdx]) continue;
            int32_t hHead = 0;
            int32_t hTail = 0;
            workExt[startIdx] = 2u;
            queueBuf[hTail++] = packXY(sx, sy);
            double holeProbSum = 0.0;
            while (hHead < hTail) {
                const uint32_t packed = queueBuf[hHead++];
                const int32_t cx = unpackX(packed);
                const int32_t cy = unpackY(packed);
                const size_t cur = static_cast<size_t>(cy) * w + static_cast<size_t>(cx);
                if (prob) {
                    holeProbSum += static_cast<double>(prob[cur]);
                }
                if (cx > 0 && !region[cur - 1u] && !workExt[cur - 1u]) {
                    workExt[cur - 1u] = 2u;
                    queueBuf[hTail++] = packXY(cx - 1, cy);
                }
                if (cx < last && !region[cur + 1u] && !workExt[cur + 1u]) {
                    workExt[cur + 1u] = 2u;
                    queueBuf[hTail++] = packXY(cx + 1, cy);
                }
                if (cy > 0 && !region[cur - w] && !workExt[cur - w]) {
                    workExt[cur - w] = 2u;
                    queueBuf[hTail++] = packXY(cx, cy - 1);
                }
                if (cy < last && !region[cur + w] && !workExt[cur + w]) {
                    workExt[cur + w] = 2u;
                    queueBuf[hTail++] = packXY(cx, cy + 1);
                }
            }
            const int32_t holeArea = hTail;
            const float holeMeanProb =
                (prob && holeArea > 0)
                    ? static_cast<float>(holeProbSum / static_cast<double>(holeArea))
                    : 0.0f;
            if (holeArea > maxLowProbHoleArea && holeMeanProb < 0.48f) {
                continue;
            }
            for (int32_t k = 0; k < holeArea; ++k) {
                const uint32_t pk = queueBuf[k];
                const size_t idx = static_cast<size_t>(unpackY(pk)) * w + static_cast<size_t>(unpackX(pk));
                outFilled[idx] = 1u;
            }
        }
    }
}

// Surgery B: Zero-atan2f, zero-division 16-sector bubble contour geometry classifier.
enum class BubbleContourMode : uint8_t {
    SMOOTH_CONTOUR = 0,
    FRAMELESS_TEXT = 1,
    JAGGED_SPIKY = 2,
    RADIAL_BRISTLE = 3,
};

struct BubbleContourAnalysis {
    BubbleContourMode mode = BubbleContourMode::SMOOTH_CONTOUR;
    uint8_t sectorAllowSpike[16] = {0};
    float midX = 0.0f;
    float midY = 0.0f;
    float invHalfW = 1.0f;
    float invHalfH = 1.0f;
};

// Maps aspect-normalized (nx, ny) to continuous cyclic [0..15] sector index without atan2f/division.
// Spatial neighbors of sector s are strictly (s + 15) & 15 and (s + 1) & 15.
inline int32_t sector16FromNormDelta(float nx, float ny) noexcept {
    const float ax = fabsf(nx);
    const float ay = fabsf(ny);
    int32_t k = 0;
    if (ay < 0.41421356f * ax) {
        k = 0;
    } else if (ay < ax) {
        k = 1;
    } else if (ay < 2.41421356f * ax) {
        k = 2;
    } else {
        k = 3;
    }
    if (nx >= 0.0f) {
        return (ny >= 0.0f) ? k : (15 - k);
    }
    return (ny >= 0.0f) ? (7 - k) : (8 + k);
}

static BubbleStatusC analyzeBubbleContourMode(
    const uint8_t* floodCore,
    const float* d2F,
    const float* d2Nbr,
    const uint8_t* luma,
    const float* probSticker,
    const float* probRimOrNull,
    const uint8_t* neckBarrierOrNull,
    int32_t size,
    int32_t vx0,
    int32_t vy0,
    int32_t vx1,
    int32_t vy1,
    float erodeRSq,
    uint8_t* scratchMask,
    float* scratchDist2,
    BubbleContourAnalysis* out) noexcept {
    out->mode = BubbleContourMode::SMOOTH_CONTOUR;
    for (int32_t s = 0; s < 16; ++s) out->sectorAllowSpike[s] = 0u;

    const size_t w = static_cast<size_t>(size);
    const float sRatio = static_cast<float>(size) * (1.0f / 256.0f);
    const float sRatio2 = sRatio * sRatio;
    const bool hasRimHead = (probRimOrNull != nullptr);
    const bool hasNeckWall = (neckBarrierOrNull != nullptr);

    int32_t fcMinX = size - 1;
    int32_t fcMaxX = 0;
    int32_t fcMinY = size - 1;
    int32_t fcMaxY = 0;
    bool hasCorePx = false;
    for (int32_t y = vy0; y < vy1; ++y) {
        const size_t rowOff = static_cast<size_t>(y) * w;
        for (int32_t x = vx0; x < vx1; ++x) {
            if (floodCore[rowOff + static_cast<size_t>(x)]) {
                if (x < fcMinX) fcMinX = x;
                if (x > fcMaxX) fcMaxX = x;
                if (y < fcMinY) fcMinY = y;
                if (y > fcMaxY) fcMaxY = y;
                hasCorePx = true;
            }
        }
    }
    if (!hasCorePx) {
        out->midX = 0.5f * static_cast<float>(vx0 + vx1);
        out->midY = 0.5f * static_cast<float>(vy0 + vy1);
        out->invHalfW = 0.25f;
        out->invHalfH = 0.25f;
        return BUBBLE_STATUS_OK;
    }
    out->midX = 0.5f * static_cast<float>(fcMinX + fcMaxX);
    out->midY = 0.5f * static_cast<float>(fcMinY + fcMaxY);
    out->invHalfW = 1.0f / maxF(4.0f, 0.5f * static_cast<float>(fcMaxX - fcMinX + 1));
    out->invHalfH = 1.0f / maxF(4.0f, 0.5f * static_cast<float>(fcMaxY - fcMinY + 1));

    // Single extra Euclidean closing EDT (rClose = 5.5 * sRatio) over floodCore.
    const float rClose = 5.5f * sRatio;
    const float rCloseSq = rClose * rClose;
    for (int32_t y = 0; y < size; ++y) {
        const bool yValid = (y >= vy0 && y < vy1);
        const size_t rowOff = static_cast<size_t>(y) * w;
        for (int32_t x = 0; x < size; ++x) {
            const size_t i = rowOff + static_cast<size_t>(x);
            const bool inDilClose = yValid && (x >= vx0) && (x < vx1) && (d2F[i] <= rCloseSq);
            scratchMask[i] = inDilClose ? 0u : 1u;  // notDilClose
        }
    }
    const CancelProbe noCancel{nullptr, nullptr, nullptr, 0};
    const BubbleStatusC edtSt = computeSquaredEdt2d(scratchMask, size, size, scratchDist2, noCancel);
    if (edtSt != BUBBLE_STATUS_OK) return edtSt;

    const float tangMinSq = (2.6f * sRatio) * (2.6f * sRatio);
    const float tangMaxSq = (9.5f * sRatio) * (9.5f * sRatio);
    const float valleyMaxSq = (4.8f * sRatio) * (4.8f * sRatio);
    const float tipMinSq = (3.4f * sRatio) * (3.4f * sRatio);
    const float shellOuterSq = (2.8f * sRatio) * (2.8f * sRatio);
    const int32_t gStep = (size >= 360) ? 2 : 1;
    const size_t gRowStep = static_cast<size_t>(gStep) * w;

    int32_t ringCandPx[16] = {0};
    int32_t tangEdgePx[16] = {0};
    int32_t valleyPx[16] = {0};
    int32_t outSpikeTipPx[16] = {0};
    int32_t secShellTotal[16] = {0};
    int32_t secShellDark[16] = {0};
    int32_t borderShellTotal = 0;
    int32_t borderShellDark = 0;

    for (int32_t y = vy0; y < vy1; ++y) {
        const size_t rowOff = static_cast<size_t>(y) * w;
        const float normY = (static_cast<float>(y) - out->midY) * out->invHalfH;
        const bool yCanGrad = (y >= vy0 + gStep) && (y + gStep < vy1);
        const int32_t borderDy = minI32(y - vy0 + 1, vy1 - y);
        for (int32_t x = vx0; x < vx1; ++x) {
            const size_t i = rowOff + static_cast<size_t>(x);
            if (floodCore[i]) continue;
            if (hasNeckWall && neckBarrierOrNull[i]) continue;
            const float d2 = d2F[i];
            if (d2Nbr[i] < d2) continue;

            const float normX = (static_cast<float>(x) - out->midX) * out->invHalfW;
            const int32_t sec = sector16FromNormDelta(normX, normY);
            const float pS = probSticker[i];
            const float pR = hasRimHead ? probRimOrNull[i] : 0.0f;
            const uint8_t lv = luma[i];

            // Evidence 1: Tangential radial gradient cross product (|L x N| > 1.25 * |L . N|).
            if (d2 >= tangMinSq && d2 <= tangMaxSq &&
                pS >= 0.54f && (!hasRimHead || pR >= 0.42f)) {
                ++ringCandPx[sec];
                if (yCanGrad && x >= vx0 + gStep && x + gStep < vx1) {
                    const float lx = static_cast<float>(luma[i + static_cast<size_t>(gStep)]) -
                                     static_cast<float>(luma[i - static_cast<size_t>(gStep)]);
                    const float ly = static_cast<float>(luma[i + gRowStep]) -
                                     static_cast<float>(luma[i - gRowStep]);
                    if (lx * lx + ly * ly >= 900.0f) {
                        const float nx = d2F[i + static_cast<size_t>(gStep)] -
                                         d2F[i - static_cast<size_t>(gStep)];
                        const float ny = d2F[i + gRowStep] - d2F[i - gRowStep];
                        const float crossAbs = fabsf(lx * ny - ly * nx);
                        const float dotAbs = fabsf(lx * nx + ly * ny);
                        if (crossAbs > 1.25f * dotAbs) {
                            ++tangEdgePx[sec];
                        }
                    }
                }
            }

            // Evidence 2: Closed-core V-valleys + outer dark spike tips.
            const int32_t borderD = minI32(minI32(x - vx0 + 1, vx1 - x), borderDy);
            const float borderD2 = static_cast<float>(borderD * borderD);
            const float effCloseD2 = (scratchDist2[i] < borderD2) ? scratchDist2[i] : borderD2;
            const bool inClosedCore = (!scratchMask[i]) && (effCloseD2 >= rCloseSq);
            if (inClosedCore && d2 <= valleyMaxSq && lv < 142u && pS >= 0.52f) {
                ++valleyPx[sec];
            }
            if (d2 >= tipMinSq && lv < 142u && pS >= 0.58f && (!hasRimHead || pR >= 0.48f)) {
                ++outSpikeTipPx[sec];
            }

            // Architect #1: 1px shojo thin-outline guard — strictly exclude 0 < d2 <= erodeRSq white ring.
            if (d2 > erodeRSq && d2 <= shellOuterSq) {
                ++secShellTotal[sec];
                ++borderShellTotal;
                if (lv < 165u) {
                    ++secShellDark[sec];
                    ++borderShellDark;
                }
            }
        }
    }

    const int32_t bristleMinPx = roundHalfUp(6.0f * sRatio2);
    const int32_t valleyMinPx = roundHalfUp(3.0f * sRatio2);
    const int32_t tipThresh = roundHalfUp(4.0f * sRatio2);
    const int32_t jaggedTangMinPx = roundHalfUp(3.0f * sRatio2);
    const int32_t framelessMinShellPx = roundHalfUp(24.0f * sRatio2);

    int32_t framedSectorCount = 0;
    int32_t bristleSecCount = 0;
    int32_t valleySecCount = 0;
    int32_t jaggedSecCount = 0;
    uint8_t hasJagged[16] = {0};

    for (int32_t s = 0; s < 16; ++s) {
        if (secShellTotal[s] >= 3 && secShellDark[s] * 100 >= secShellTotal[s] * 22) {
            ++framedSectorCount;
        }
        const bool isBristle =
            (tangEdgePx[s] >= bristleMinPx) &&
            (tangEdgePx[s] * 100 >= maxI32(12, ringCandPx[s]) * 14);
        const bool hasNeighborTip =
            (outSpikeTipPx[(s + 15) & 15] >= tipThresh) ||
            (outSpikeTipPx[s] >= tipThresh) ||
            (outSpikeTipPx[(s + 1) & 15] >= tipThresh);
        const bool isValley = (valleyPx[s] >= valleyMinPx) && hasNeighborTip;
        const bool isJagged = isBristle || (isValley && tangEdgePx[s] >= jaggedTangMinPx);
        hasJagged[s] = isJagged ? 1u : 0u;
        if (isBristle) ++bristleSecCount;
        if (isValley) ++valleySecCount;
        if (isJagged) ++jaggedSecCount;
    }

    if (bristleSecCount >= 6) {
        out->mode = BubbleContourMode::RADIAL_BRISTLE;
    } else if ((valleySecCount >= 3 && jaggedSecCount >= 4) ||
               (bristleSecCount >= 4 && valleySecCount >= 2)) {
        out->mode = BubbleContourMode::JAGGED_SPIKY;
    } else if (framedSectorCount <= 6 &&
               borderShellTotal >= framelessMinShellPx &&
               borderShellDark * 100 < borderShellTotal * 32) {
        out->mode = BubbleContourMode::FRAMELESS_TEXT;
    } else {
        out->mode = BubbleContourMode::SMOOTH_CONTOUR;
    }

    if (out->mode == BubbleContourMode::RADIAL_BRISTLE ||
        out->mode == BubbleContourMode::JAGGED_SPIKY) {
        for (int32_t s = 0; s < 16; ++s) {
            if (hasJagged[s]) {
                out->sectorAllowSpike[(s + 15) & 15] = 1u;
                out->sectorAllowSpike[s] = 1u;
                out->sectorAllowSpike[(s + 1) & 15] = 1u;
            }
        }
    }
    return BUBBLE_STATUS_OK;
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

static inline size_t computeMaxPwInC(
    uint16_t c0,
    uint16_t c1,
    uint16_t c2,
    uint16_t c3,
    uint16_t cb,
    uint16_t cr,
    uint16_t inChannels,
    uint16_t dAttn) noexcept {
    size_t m = static_cast<size_t>(cb) + static_cast<size_t>(c3);
    m = maxSize(m, static_cast<size_t>(c3) + static_cast<size_t>(c2));
    m = maxSize(m, static_cast<size_t>(c2) + static_cast<size_t>(c1));
    m = maxSize(m, static_cast<size_t>(c1) + static_cast<size_t>(c0) + static_cast<size_t>(inChannels));
    m = maxSize(m, static_cast<size_t>(cb));
    m = maxSize(m, static_cast<size_t>(cr));
    m = maxSize(m, static_cast<size_t>(dAttn));
    return m;
}

static bool computeArenaRequirements(
    uint32_t inputSize,
    uint16_t c0,
    uint16_t c1,
    uint16_t c2,
    uint16_t c3,
    uint16_t cb,
    uint16_t cr,
    uint16_t inChannels,
    uint16_t dAttn,
    uint16_t quantMode,
    size_t* outSkip,
    size_t* outWorkA,
    size_t* outWorkB,
    size_t* outUp,
    size_t* outDw,
    size_t* outMhsaQkv,
    size_t* outMhsaOut,
    size_t* outMhsaScores,
    size_t* outStrip,
    size_t* outStripQ8,
    size_t* outStripQ8Scale) noexcept {
    if (!isSupportedModelSize(static_cast<int32_t>(inputSize))) return false;
    if (dAttn > 128u || (dAttn > 0u && (dAttn < 16u || (dAttn & 3u) != 0u))) return false;
    const size_t s0 = static_cast<size_t>(inputSize);
    const size_t s1 = s0 >> 1;
    const size_t s2 = s0 >> 2;
    const size_t s3 = s0 >> 3;
    const size_t s4 = s0 >> 4;
    size_t p0 = 0u, p1 = 0u, p2 = 0u, p3 = 0u, p4 = 0u;
    if (mulOverflowSize(s0, s0, &p0) ||
        mulOverflowSize(s1, s1, &p1) ||
        mulOverflowSize(s2, s2, &p2) ||
        mulOverflowSize(s3, s3, &p3) ||
        mulOverflowSize(s4, s4, &p4)) {
        return false;
    }

    size_t c0p0 = 0u, c1p1 = 0u, c2p2 = 0u, c3p3 = 0u, cbp4 = 0u, crp0 = 0u, c1p0 = 0u;
    size_t c21p1 = 0u, c32p2 = 0u, cb3p3 = 0u;
    if (mulOverflowSize(static_cast<size_t>(c0), p0, &c0p0) ||
        mulOverflowSize(static_cast<size_t>(c1), p1, &c1p1) ||
        mulOverflowSize(static_cast<size_t>(c2), p2, &c2p2) ||
        mulOverflowSize(static_cast<size_t>(c3), p3, &c3p3) ||
        mulOverflowSize(static_cast<size_t>(cb), p4, &cbp4) ||
        mulOverflowSize(static_cast<size_t>(cr), p0, &crp0) ||
        mulOverflowSize(static_cast<size_t>(c1), p0, &c1p0) ||
        mulOverflowSize(static_cast<size_t>(c2) + static_cast<size_t>(c1), p1, &c21p1) ||
        mulOverflowSize(static_cast<size_t>(c3) + static_cast<size_t>(c2), p2, &c32p2) ||
        mulOverflowSize(static_cast<size_t>(cb) + static_cast<size_t>(c3), p3, &cb3p3)) {
        return false;
    }

    size_t skipEnc = 0u;
    if (addOverflowSize(c0p0, c1p1, &skipEnc) ||
        addOverflowSize(skipEnc, c2p2, &skipEnc) ||
        addOverflowSize(skipEnc, c3p3, &skipEnc)) {
        return false;
    }
    const size_t needSkip = maxSize(skipEnc, crp0);

    size_t needWorkA = c0p0;
    needWorkA = maxSize(needWorkA, c1p1);
    needWorkA = maxSize(needWorkA, c2p2);
    needWorkA = maxSize(needWorkA, c3p3);
    needWorkA = maxSize(needWorkA, cbp4);
    needWorkA = maxSize(needWorkA, crp0);

    size_t needWorkB = c1p1;
    needWorkB = maxSize(needWorkB, c2p2);
    needWorkB = maxSize(needWorkB, c3p3);
    needWorkB = maxSize(needWorkB, cbp4);

    // upPlane needs >= p0 (note: 4 * (S/2)*(S/2) == S*S == p0, so 4 threads fit inside p0!).
    size_t poolP1 = 0u;
    if (mulOverflowSize(static_cast<size_t>(kMaxPoolThreads), p1, &poolP1)) return false;
    const size_t needUp = maxSize(p0, poolP1);

    // dwPlane stores intermediate depthwise planes or upsampled u1 for refineProj.
    size_t needDw = c0p0;
    needDw = maxSize(needDw, c1p0);
    needDw = maxSize(needDw, crp0);
    needDw = maxSize(needDw, c21p1);
    needDw = maxSize(needDw, c32p2);
    needDw = maxSize(needDw, cb3p3);
    needDw = maxSize(needDw, cbp4);

    size_t needMhsaQkv = 0u;
    size_t needMhsaOut = 0u;
    size_t needMhsaScores = 0u;
    if (dAttn > 0u) {
        if (mulOverflowSize(3u * static_cast<size_t>(dAttn), p4, &needMhsaQkv) ||
            mulOverflowSize(static_cast<size_t>(dAttn), p4, &needMhsaOut) ||
            mulOverflowSize(static_cast<size_t>(kMaxPoolThreads), p4, &needMhsaScores)) {
            return false;
        }
    }

    const size_t maxPwInC = computeMaxPwInC(c0, c1, c2, c3, cb, cr, inChannels, dAttn);
    size_t stripPerWorker = 0u;
    size_t needStrip = 0u;
    if (mulOverflowSize(kPwStripPx, maxPwInC, &stripPerWorker) ||
        mulOverflowSize(static_cast<size_t>(kMaxPoolThreads), stripPerWorker, &needStrip)) {
        return false;
    }

    size_t needStripQ8 = 0u;
    size_t needStripQ8Scale = 0u;
    if (quantMode == 2u) {
        size_t maxPwInCPad8 = 0u;
        size_t q8ElemsPerWorker = 0u;
        size_t q8BytesPerWorker = 0u;
        if (addOverflowSize(maxPwInC, 7u, &maxPwInCPad8)) return false;
        maxPwInCPad8 &= ~static_cast<size_t>(7u);
        if (mulOverflowSize(kPwStripPx, maxPwInCPad8, &q8ElemsPerWorker) ||
            mulOverflowSize(q8ElemsPerWorker, sizeof(BubbleStripQ8Elem), &q8BytesPerWorker) ||
            mulOverflowSize(static_cast<size_t>(kMaxPoolThreads), q8BytesPerWorker, &needStripQ8) ||
            mulOverflowSize(static_cast<size_t>(kMaxPoolThreads), kPwStripPx, &needStripQ8Scale)) {
            return false;
        }
    }

    *outSkip = needSkip;
    *outWorkA = needWorkA;
    *outWorkB = needWorkB;
    *outUp = needUp;
    *outDw = needDw;
    *outMhsaQkv = needMhsaQkv;
    *outMhsaOut = needMhsaOut;
    *outMhsaScores = needMhsaScores;
    *outStrip = needStrip;
    *outStripQ8 = needStripQ8;
    *outStripQ8Scale = needStripQ8Scale;
    return true;
}

static BubbleStatusC arenaEnsureCapacities(
    BubbleMicroUNetArenaC* arena,
    size_t needSkip,
    size_t needWorkA,
    size_t needWorkB,
    size_t needUp,
    size_t needDw,
    size_t needMhsaQkv,
    size_t needMhsaOut,
    size_t needMhsaScores,
    size_t needStrip,
    size_t needStripQ8,
    size_t needStripQ8Scale) noexcept {
    if (!arena) return BUBBLE_STATUS_INVALID_ARG;
    const bool mhsaOk = (needMhsaQkv == 0u) ||
                        (arena->mhsaQkv && arena->mhsaOut && arena->mhsaScores &&
                         arena->mhsaQkvCap >= needMhsaQkv &&
                         arena->mhsaOutCap >= needMhsaOut &&
                         arena->mhsaScoresCap >= needMhsaScores);
    const bool q8Ok = (needStripQ8 == 0u) ||
                      (arena->stripQ8Buf && arena->stripQ8Scale && arena->stripQ8NonFinite &&
                       arena->stripQ8Cap >= needStripQ8 &&
                       arena->stripQ8ScaleCap >= needStripQ8Scale);
    if (arena->allocated &&
        arena->bufSkip && arena->workA && arena->workB && arena->upPlane && arena->dwPlane && arena->stripBuf &&
        arena->skipCap >= needSkip &&
        arena->workACap >= needWorkA &&
        arena->workBCap >= needWorkB &&
        arena->upCap >= needUp &&
        arena->dwCap >= needDw &&
        arena->stripCap >= needStrip &&
        mhsaOk &&
        q8Ok) {
        return BUBBLE_STATUS_OK;
    }
    bubbleMicroUNetArenaFree(arena);

    size_t skipBytes = 0u, workABytes = 0u, workBBytes = 0u, upBytes = 0u, dwBytes = 0u;
    size_t mhsaQkvBytes = 0u, mhsaOutBytes = 0u, mhsaScoresBytes = 0u, stripBytes = 0u;
    size_t stripQ8ScaleBytes = 0u;
    if (mulOverflowSize(needSkip, sizeof(float), &skipBytes) ||
        mulOverflowSize(needWorkA, sizeof(float), &workABytes) ||
        mulOverflowSize(needWorkB, sizeof(float), &workBBytes) ||
        mulOverflowSize(needUp, sizeof(float), &upBytes) ||
        mulOverflowSize(needDw, sizeof(float), &dwBytes) ||
        mulOverflowSize(needMhsaQkv, sizeof(float), &mhsaQkvBytes) ||
        mulOverflowSize(needMhsaOut, sizeof(float), &mhsaOutBytes) ||
        mulOverflowSize(needMhsaScores, sizeof(float), &mhsaScoresBytes) ||
        mulOverflowSize(needStrip, sizeof(float), &stripBytes) ||
        mulOverflowSize(needStripQ8Scale, sizeof(float), &stripQ8ScaleBytes)) {
        return BUBBLE_STATUS_OOM;
    }

    arena->bufSkip = static_cast<float*>(malloc(skipBytes));
    arena->workA = static_cast<float*>(malloc(workABytes));
    arena->workB = static_cast<float*>(malloc(workBBytes));
    arena->upPlane = static_cast<float*>(malloc(upBytes));
    arena->dwPlane = static_cast<float*>(malloc(dwBytes));
    arena->stripBuf = static_cast<float*>(malloc(stripBytes));
    if (needMhsaQkv > 0u) {
        arena->mhsaQkv = static_cast<float*>(malloc(mhsaQkvBytes));
        arena->mhsaOut = static_cast<float*>(malloc(mhsaOutBytes));
        arena->mhsaScores = static_cast<float*>(malloc(mhsaScoresBytes));
    }
    if (needStripQ8 > 0u) {
        arena->stripQ8Buf = static_cast<int8_t*>(malloc(needStripQ8));
        arena->stripQ8Scale = static_cast<float*>(malloc(stripQ8ScaleBytes));
        arena->stripQ8NonFinite = static_cast<uint8_t*>(malloc(needStripQ8Scale));
    }
    if (!arena->bufSkip || !arena->workA || !arena->workB ||
        !arena->upPlane || !arena->dwPlane || !arena->stripBuf ||
        (needMhsaQkv > 0u && (!arena->mhsaQkv || !arena->mhsaOut || !arena->mhsaScores)) ||
        (needStripQ8 > 0u && (!arena->stripQ8Buf || !arena->stripQ8Scale || !arena->stripQ8NonFinite))) {
        bubbleMicroUNetArenaFree(arena);
        return BUBBLE_STATUS_OOM;
    }
    arena->skipCap = needSkip;
    arena->workACap = needWorkA;
    arena->workBCap = needWorkB;
    arena->upCap = needUp;
    arena->dwCap = needDw;
    arena->mhsaQkvCap = needMhsaQkv;
    arena->mhsaOutCap = needMhsaOut;
    arena->mhsaScoresCap = needMhsaScores;
    arena->stripCap = needStrip;
    arena->stripQ8Cap = needStripQ8;
    arena->stripQ8ScaleCap = needStripQ8Scale;
    arena->allocated = 1u;
    return BUBBLE_STATUS_OK;
}

static void packPwWeights4Layer(
    const float* src,
    int32_t outC,
    int32_t inC,
    float* dst) noexcept {
    const size_t uInC = static_cast<size_t>(inC);
    int32_t oc = 0;
    for (; oc + 4 <= outC; oc += 4) {
        const float* r0 = src + static_cast<size_t>(oc + 0) * uInC;
        const float* r1 = src + static_cast<size_t>(oc + 1) * uInC;
        const float* r2 = src + static_cast<size_t>(oc + 2) * uInC;
        const float* r3 = src + static_cast<size_t>(oc + 3) * uInC;
        float* d = dst + static_cast<size_t>(oc) * uInC;
        for (int32_t ic = 0; ic < inC; ++ic) {
            d[static_cast<size_t>(ic) * 4u + 0u] = r0[ic];
            d[static_cast<size_t>(ic) * 4u + 1u] = r1[ic];
            d[static_cast<size_t>(ic) * 4u + 2u] = r2[ic];
            d[static_cast<size_t>(ic) * 4u + 3u] = r3[ic];
        }
    }
    if (oc < outC) {
        const size_t tailOff = static_cast<size_t>(oc) * uInC;
        const size_t tailCount = static_cast<size_t>(outC - oc) * uInC;
        memcpy(dst + tailOff, src + tailOff, tailCount * sizeof(float));
    }
}

struct ArchLayerDesc {
    uint32_t outCh;
    uint32_t elemsPerOutCh;
    uint8_t isPw;    // 1 for 1x1 pointwise layers eligible for packed-4 FP32 layout
    uint8_t isW8A8;  // 1 for heavy intermediate 1x1 PWConv layers run on W8A8 when quantMode==2
};

constexpr int32_t kArch4MaxLayers = 40;
constexpr int32_t kArch5MaxLayers = static_cast<int32_t>(BUBBLE_MABM_ARCH_V5_MAX_LAYERS);

static int32_t buildArch4LayerDescs(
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
    ArchLayerDesc* outDescs) noexcept {
    int32_t n = 0;
    auto pushLayer = [&](uint32_t oc, uint32_t elems, uint8_t isPw, uint8_t isW8A8) noexcept {
        if (outDescs && n < kArch5MaxLayers) {
            outDescs[n].outCh = oc;
            outDescs[n].elemsPerOutCh = elems;
            outDescs[n].isPw = isPw;
            outDescs[n].isW8A8 = isW8A8;
        }
        ++n;
    };
    auto pushDsConv = [&](uint32_t ic, uint32_t oc) noexcept {
        pushLayer(ic, 9u, 0u, 0u);
        pushLayer(oc, ic, 1u, 1u);
    };
    auto pushDsRes = [&](uint32_t ch) noexcept {
        pushLayer(ch, 9u, 0u, 0u);
        pushLayer(ch, ch, 1u, 1u);
    };

    // Exact locked layer order (37 layers for nBot=3 & dAttn>0; 35 for nBot=3 & dAttn==0):
    pushLayer(c0, static_cast<uint32_t>(inChannels) * 9u, 0u, 0u);  // enc0_conv
    pushDsRes(c0);                                                   // enc0_res
    pushDsConv(c0, c1);                                              // down1
    pushDsRes(c1);                                                   // enc1_res
    pushDsConv(c1, c2);                                              // down2
    pushDsRes(c2);                                                   // enc2_res
    pushDsConv(c2, c3);                                              // down3
    pushDsRes(c3);                                                   // enc3_res
    pushDsConv(c3, cb);                                              // down4
    for (uint16_t k = 0u; k < nBot; ++k) {
        pushDsRes(cb);                                               // bot[k]
    }
    if (dAttn > 0u) {
        pushLayer(3u * static_cast<uint32_t>(dAttn), cb, 1u, 0u);    // mhsa_qkv
        pushLayer(cb, dAttn, 1u, 0u);                                // mhsa_proj
    }
    pushDsConv(static_cast<uint32_t>(cb) + static_cast<uint32_t>(c3), c3);  // dec3
    pushDsConv(static_cast<uint32_t>(c3) + static_cast<uint32_t>(c2), c2);  // dec2
    pushDsConv(static_cast<uint32_t>(c2) + static_cast<uint32_t>(c1), c1);  // dec1
    pushLayer(cr, static_cast<uint32_t>(c1) + static_cast<uint32_t>(c0) + static_cast<uint32_t>(inChannels), 1u, 1u);  // refine_proj
    pushDsRes(cr);                                                   // refine_res1
    pushDsRes(cr);                                                   // refine_res2
    pushLayer(outChannels, cr, 0u, 0u);                              // head (outCh <= 3, row-major FP32)
    return n;
}

static int32_t buildArch5LayerDescs(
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
    ArchLayerDesc* outDescs) noexcept {
    int32_t n = 0;
    auto pushLayer = [&](uint32_t oc, uint32_t elems, uint8_t isPw, uint8_t isW8A8) noexcept {
        if (outDescs && n < kArch5MaxLayers) {
            outDescs[n].outCh = oc;
            outDescs[n].elemsPerOutCh = elems;
            outDescs[n].isPw = isPw;
            outDescs[n].isW8A8 = isW8A8;
        }
        ++n;
    };
    auto pushDsConv = [&](uint32_t ic, uint32_t oc) noexcept {
        pushLayer(ic, 9u, 0u, 0u);
        pushLayer(oc, ic, 1u, 1u);
    };
    auto pushDsRes = [&](uint32_t ch) noexcept {
        pushLayer(ch, 9u, 0u, 0u);
        pushLayer(ch, ch, 1u, 1u);
    };
    auto pushDsResWithStrip = [&](uint32_t ch) noexcept {
        pushLayer(ch, 9u, 0u, 0u);   // 3x3 DWConv
        pushLayer(ch, 15u, 0u, 0u);  // 15x1 vertical StripDW (padY=7)
        pushLayer(ch, 15u, 0u, 0u);  // 1x15 horizontal StripDW (padX=7)
        pushLayer(ch, ch, 1u, 1u);   // 1x1 PWConv
    };

    // Exact locked arch=5 layer order (43 layers for nBot=4 & dAttn>0; 41 for nBot=3 & dAttn>0):
    pushLayer(c0, static_cast<uint32_t>(inChannels) * 9u, 0u, 0u);  // enc0_conv (FP32)
    pushDsRes(c0);                                                   // enc0_res
    pushDsConv(c0, c1);                                              // down1
    pushDsResWithStrip(c1);                                          // enc1_res (+ enc1_strip_v, enc1_strip_h)
    pushDsConv(c1, c2);                                              // down2
    pushDsResWithStrip(c2);                                          // enc2_res (+ enc2_strip_v, enc2_strip_h)
    pushDsConv(c2, c3);                                              // down3
    pushDsRes(c3);                                                   // enc3_res
    pushDsConv(c3, cb);                                              // down4
    for (uint16_t k = 0u; k < nBot; ++k) {
        pushDsRes(cb);                                               // bot[k]
    }
    if (dAttn > 0u) {
        pushLayer(3u * static_cast<uint32_t>(dAttn), cb, 1u, 0u);    // mhsa_qkv (FP32)
        pushLayer(cb, dAttn, 1u, 0u);                                // mhsa_proj (FP32)
    }
    pushDsConv(static_cast<uint32_t>(cb) + static_cast<uint32_t>(c3), c3);  // dec3
    pushDsConv(static_cast<uint32_t>(c3) + static_cast<uint32_t>(c2), c2);  // dec2
    pushDsConv(static_cast<uint32_t>(c2) + static_cast<uint32_t>(c1), c1);  // dec1
    pushLayer(cr, static_cast<uint32_t>(c1) + static_cast<uint32_t>(c0) + static_cast<uint32_t>(inChannels), 1u, 1u);  // refine_proj
    pushDsRes(cr);                                                   // refine_res1
    pushDsRes(cr);                                                   // refine_res2
    pushLayer(outChannels, cr, 0u, 0u);                              // head (FP32)
    return n;
}

static bool packModelPwWeights4FromDescs(
    const ArchLayerDesc* descs,
    int32_t numLayers,
    const float* weights,
    uint32_t weightCount,
    float* dstPacked4) noexcept {
    size_t wi = 0u;
    const size_t total = static_cast<size_t>(weightCount);
    for (int32_t li = 0; li < numLayers; ++li) {
        const size_t count =
            static_cast<size_t>(descs[li].outCh) * static_cast<size_t>(descs[li].elemsPerOutCh);
        if (count > total - wi) return false;
        if (descs[li].isPw != 0u) {
            packPwWeights4Layer(
                weights + wi,
                static_cast<int32_t>(descs[li].outCh),
                static_cast<int32_t>(descs[li].elemsPerOutCh),
                dstPacked4 + wi);
        } else {
            memcpy(dstPacked4 + wi, weights + wi, count * sizeof(float));
        }
        wi += count;
    }
    return wi == total;
}

static bool packModelPwWeights4(
    uint32_t archId,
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
    const float* weights,
    uint32_t weightCount,
    float* dstPacked4) noexcept {
    ArchLayerDesc descs[kArch5MaxLayers];
    const int32_t numLayers = (archId == BUBBLE_MABM_ARCH_V5_ID)
                                  ? buildArch5LayerDescs(c0, c1, c2, c3, cb, nBot, cr, outChannels, inChannels, dAttn, descs)
                                  : buildArch4LayerDescs(c0, c1, c2, c3, cb, nBot, cr, outChannels, inChannels, dAttn, descs);
    if (numLayers <= 0 || numLayers > kArch5MaxLayers) return false;
    return packModelPwWeights4FromDescs(descs, numLayers, weights, weightCount, dstPacked4);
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
    size_t* outFileBytes) {
    const uint16_t mainChs[5] = {c0, c1, c2, c3, cb};
    for (int i = 0; i < 5; ++i) {
        if (mainChs[i] < 8u || mainChs[i] > 768u || (mainChs[i] & 3u) != 0u) {
            return BUBBLE_STATUS_INVALID_ARG;
        }
    }
    if (nBot < 1u || nBot > 4u) return BUBBLE_STATUS_INVALID_ARG;
    if (cr < 8u || cr > 128u || (cr & 3u) != 0u) return BUBBLE_STATUS_INVALID_ARG;
    if (outChannels < 1u || outChannels > 3u) return BUBBLE_STATUS_INVALID_ARG;
    if (inChannels != 5u) return BUBBLE_STATUS_INVALID_ARG;
    if (dAttn == 0u) {
        if (numHeads != 0u) return BUBBLE_STATUS_INVALID_ARG;
    } else {
        if (dAttn < 16u || dAttn > 128u || (dAttn & 3u) != 0u) {
            return BUBBLE_STATUS_INVALID_ARG;
        }
        if (numHeads != 1u && numHeads != 2u && numHeads != 4u && numHeads != 8u) {
            return BUBBLE_STATUS_INVALID_ARG;
        }
        if ((dAttn % numHeads) != 0u) {
            return BUBBLE_STATUS_INVALID_ARG;
        }
    }
    if (quantMode != 0u && quantMode != 1u) return BUBBLE_STATUS_INVALID_ARG;

    ArchLayerDesc descs[kArch4MaxLayers];
    const int32_t numLayers = buildArch4LayerDescs(
        c0, c1, c2, c3, cb, nBot, cr, outChannels, inChannels, dAttn, descs);
    if (numLayers <= 0 || numLayers > kArch4MaxLayers) {
        return BUBBLE_STATUS_INVALID_ARG;
    }

    uint64_t w = 0u;
    uint64_t b = 0u;
    for (int32_t i = 0; i < numLayers; ++i) {
        const uint64_t oc = static_cast<uint64_t>(descs[i].outCh);
        const uint64_t elems = static_cast<uint64_t>(descs[i].elemsPerOutCh);
        const uint64_t lw = oc * elems;
        if (w > UINT64_MAX - lw || b > UINT64_MAX - oc) {
            return BUBBLE_STATUS_INVALID_ARG;
        }
        w += lw;
        b += oc;
    }

    const uint64_t scales = (quantMode == 1u) ? b : 0u;
    if (w > 0xFFFFFFFFu || b > 0xFFFFFFFFu || scales > 0xFFFFFFFFu) {
        return BUBBLE_STATUS_INVALID_ARG;
    }

    size_t wBytes = 0u;
    size_t bBytes = 0u;
    size_t sBytes = 0u;
    size_t payloadBytes = 0u;
    size_t fileBytes = 0u;
    const size_t bytesPerWeight = (quantMode == 1u) ? 1u : 2u;
    if (mulOverflowSize(static_cast<size_t>(w), bytesPerWeight, &wBytes) ||
        mulOverflowSize(static_cast<size_t>(b), 4u, &bBytes) ||
        mulOverflowSize(static_cast<size_t>(scales), 2u, &sBytes) ||
        addOverflowSize(sBytes, wBytes, &payloadBytes) ||
        addOverflowSize(payloadBytes, bBytes, &payloadBytes) ||
        addOverflowSize(BUBBLE_MABM_HEADER_BYTES, payloadBytes, &fileBytes)) {
        return BUBBLE_STATUS_INVALID_ARG;
    }

    // Also guard unpacked FP32 runtime allocation sizes.
    size_t runtimeWBytes = 0u;
    size_t runtimeBBytes = 0u;
    if (mulOverflowSize(static_cast<size_t>(w), sizeof(float), &runtimeWBytes) ||
        mulOverflowSize(static_cast<size_t>(b), sizeof(float), &runtimeBBytes)) {
        return BUBBLE_STATUS_INVALID_ARG;
    }

    if (outWeightCount) *outWeightCount = static_cast<uint32_t>(w);
    if (outBiasCount) *outBiasCount = static_cast<uint32_t>(b);
    if (outScaleCount) *outScaleCount = static_cast<uint32_t>(scales);
    if (outFileBytes) *outFileBytes = fileBytes;
    return BUBBLE_STATUS_OK;
}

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
    size_t* outFileBytes) {
    const uint16_t mainChs[5] = {c0, c1, c2, c3, cb};
    for (int i = 0; i < 5; ++i) {
        if (mainChs[i] < 8u || mainChs[i] > 768u || (mainChs[i] & 1u) != 0u) {
            return BUBBLE_STATUS_INVALID_ARG;
        }
    }
    if (nBot < 1u || nBot > 4u) return BUBBLE_STATUS_INVALID_ARG;
    if (cr < 8u || cr > 128u || (cr & 1u) != 0u) return BUBBLE_STATUS_INVALID_ARG;
    if (outChannels < 1u || outChannels > 3u) return BUBBLE_STATUS_INVALID_ARG;
    if (inChannels != 5u) return BUBBLE_STATUS_INVALID_ARG;
    if (dAttn == 0u) {
        if (numHeads != 0u) return BUBBLE_STATUS_INVALID_ARG;
    } else {
        if (dAttn < 16u || dAttn > 128u || (dAttn & 3u) != 0u) {
            return BUBBLE_STATUS_INVALID_ARG;
        }
        if (numHeads != 1u && numHeads != 2u && numHeads != 4u && numHeads != 8u) {
            return BUBBLE_STATUS_INVALID_ARG;
        }
        if ((dAttn % numHeads) != 0u) {
            return BUBBLE_STATUS_INVALID_ARG;
        }
    }
    if (quantMode != 1u && quantMode != 2u) return BUBBLE_STATUS_INVALID_ARG;

    ArchLayerDesc descs[kArch5MaxLayers];
    const int32_t numLayers = buildArch5LayerDescs(
        c0, c1, c2, c3, cb, nBot, cr, outChannels, inChannels, dAttn, descs);
    if (numLayers <= 0 || numLayers > kArch5MaxLayers) {
        return BUBBLE_STATUS_INVALID_ARG;
    }

    uint64_t w = 0u;
    uint64_t b = 0u;
    size_t q8PackedTotal = 0u;
    size_t fp32Total = 0u;
    for (int32_t i = 0; i < numLayers; ++i) {
        const uint64_t oc = static_cast<uint64_t>(descs[i].outCh);
        const uint64_t elems = static_cast<uint64_t>(descs[i].elemsPerOutCh);
        const uint64_t lw = oc * elems;
        if (w > UINT64_MAX - lw || b > UINT64_MAX - oc) {
            return BUBBLE_STATUS_INVALID_ARG;
        }
        w += lw;
        b += oc;
        if (quantMode == 2u) {
            if (descs[i].isW8A8 != 0u) {
                size_t nChunks8 = 0u;
                size_t paddedRow = 0u;
                size_t layerQ8Bytes = 0u;
                if (addOverflowSize(static_cast<size_t>(elems), 7u, &nChunks8)) {
                    return BUBBLE_STATUS_INVALID_ARG;
                }
                nChunks8 >>= 3;
                if (mulOverflowSize(nChunks8, 8u, &paddedRow) ||
                    mulOverflowSize(static_cast<size_t>(oc), paddedRow, &layerQ8Bytes) ||
                    addOverflowSize(q8PackedTotal, layerQ8Bytes, &q8PackedTotal)) {
                    return BUBBLE_STATUS_INVALID_ARG;
                }
            } else {
                if (lw > static_cast<uint64_t>(SIZE_MAX) ||
                    addOverflowSize(fp32Total, static_cast<size_t>(lw), &fp32Total)) {
                    return BUBBLE_STATUS_INVALID_ARG;
                }
            }
        }
    }

    const uint64_t scales = b;
    if (w > 0xFFFFFFFFu || b > 0xFFFFFFFFu || scales > 0xFFFFFFFFu) {
        return BUBBLE_STATUS_INVALID_ARG;
    }

    size_t wBytes = 0u;
    size_t bBytes = 0u;
    size_t sBytes = 0u;
    size_t payloadBytes = 0u;
    size_t fileBytes = 0u;
    if (mulOverflowSize(static_cast<size_t>(w), 1u, &wBytes) ||
        mulOverflowSize(static_cast<size_t>(b), 4u, &bBytes) ||
        mulOverflowSize(static_cast<size_t>(scales), 2u, &sBytes) ||
        addOverflowSize(sBytes, wBytes, &payloadBytes) ||
        addOverflowSize(payloadBytes, bBytes, &payloadBytes) ||
        addOverflowSize(BUBBLE_MABM_HEADER_BYTES, payloadBytes, &fileBytes)) {
        return BUBBLE_STATUS_INVALID_ARG;
    }

    size_t runtimeBBytes = 0u;
    if (mulOverflowSize(static_cast<size_t>(b), sizeof(float), &runtimeBBytes)) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    if (quantMode == 1u) {
        size_t runtimeWBytes = 0u;
        if (mulOverflowSize(static_cast<size_t>(w), sizeof(float), &runtimeWBytes)) {
            return BUBBLE_STATUS_INVALID_ARG;
        }
    } else {
        size_t runtimeFp32Bytes = 0u;
        if (mulOverflowSize(fp32Total, sizeof(float), &runtimeFp32Bytes)) {
            return BUBBLE_STATUS_INVALID_ARG;
        }
    }

    if (outWeightCount) *outWeightCount = static_cast<uint32_t>(w);
    if (outBiasCount) *outBiasCount = static_cast<uint32_t>(b);
    if (outScaleCount) *outScaleCount = static_cast<uint32_t>(scales);
    if (outFileBytes) *outFileBytes = fileBytes;
    return BUBBLE_STATUS_OK;
}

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
    size_t* outFileBytes) {
    return bubbleComputeArch5ParamCounts(
        c0, c1, c2, c3, cb, nBot, cr, outChannels,
        inChannels, dAttn, numHeads, quantMode,
        outWeightCount, outBiasCount, outScaleCount, outFileBytes);
}

size_t bubbleMicroUNetModelResidentWeightBytes(const BubbleMicroUNetModelC* model) {
    if (!model || !model->loaded) return 0u;
    size_t total = 0u;
    if (model->weights) total += model->fp32WeightsCount * sizeof(float);
    if (model->weightsPacked4) total += static_cast<size_t>(model->weightCount) * sizeof(float);
    if (model->pwWeightsQ8) total += model->pwWeightsQ8Bytes;
    if (model->pwScales) total += model->pwScalesCount * sizeof(float);
    if (model->biases) total += static_cast<size_t>(model->biasCount) * sizeof(float);
    return total;
}

void bubbleComputeCornerSafeGeodesicCh4(
    const uint8_t* luma,
    uint8_t* dilBuf,
    uint8_t* closedDark,
    float* distBuf,
    uint32_t S,
    int32_t tapX,
    int32_t tapY) noexcept {
    if (!luma || !dilBuf || !closedDark || !distBuf || S == 0u || S > 4096u) {
        return;
    }
    const int32_t side = static_cast<int32_t>(S);
    const int32_t last = side - 1;
    const size_t w = static_cast<size_t>(S);
    const size_t planeN = w * w;

    // Step 1a: 3x3 max-dilate of (255 - luma) -> dilBuf
    for (int32_t y = 0; y < side; ++y) {
        const int32_t y0 = (y > 0) ? (y - 1) : 0;
        const int32_t y1 = (y < last) ? (y + 1) : last;
        uint8_t* dstRow = dilBuf + static_cast<size_t>(y) * w;
        for (int32_t x = 0; x < side; ++x) {
            const int32_t x0 = (x > 0) ? (x - 1) : 0;
            const int32_t x1 = (x < last) ? (x + 1) : last;
            uint8_t mx = 0u;
            for (int32_t ny = y0; ny <= y1; ++ny) {
                const uint8_t* lRow = luma + static_cast<size_t>(ny) * w;
                for (int32_t nx = x0; nx <= x1; ++nx) {
                    const uint8_t dark = static_cast<uint8_t>(255u - lRow[nx]);
                    if (dark > mx) mx = dark;
                }
            }
            dstRow[x] = mx;
        }
    }

    // Step 1b: 3x3 min-erode of dilBuf -> mn; blend rawDark & mn into closedDark
    for (int32_t y = 0; y < side; ++y) {
        const int32_t y0 = (y > 0) ? (y - 1) : 0;
        const int32_t y1 = (y < last) ? (y + 1) : last;
        const size_t rowOff = static_cast<size_t>(y) * w;
        for (int32_t x = 0; x < side; ++x) {
            const int32_t x0 = (x > 0) ? (x - 1) : 0;
            const int32_t x1 = (x < last) ? (x + 1) : last;
            uint8_t mn = 255u;
            for (int32_t ny = y0; ny <= y1; ++ny) {
                const uint8_t* dRow = dilBuf + static_cast<size_t>(ny) * w;
                for (int32_t nx = x0; nx <= x1; ++nx) {
                    const uint8_t v = dRow[nx];
                    if (v < mn) mn = v;
                }
            }
            const size_t idx = rowOff + static_cast<size_t>(x);
            const uint8_t rawDark = static_cast<uint8_t>(255u - luma[idx]);
            closedDark[idx] = (rawDark > mn)
                                  ? rawDark
                                  : static_cast<uint8_t>((static_cast<uint32_t>(rawDark) * 179u +
                                                          static_cast<uint32_t>(mn) * 77u) >>
                                                         8);
        }
    }

    // Step 2: Initialize distBuf = 1e9f and anchor seed at clamp(tapY,0,S-1)*S + clamp(tapX,0,S-1)
    for (size_t i = 0u; i < planeN; ++i) {
        distBuf[i] = 1.0e9f;
    }
    const int32_t cx = clampI32(tapX, 0, last);
    const int32_t cy = clampI32(tapY, 0, last);
    distBuf[static_cast<size_t>(cy) * w + static_cast<size_t>(cx)] = 0.0f;

    // Step 3: 2 bidirectional passes (TL->BR, BR->TL) with corner-safe diagonal barrier
    constexpr float kBarrierScale = 24.0f / (255.0f * 255.0f);
    constexpr float kDiag = 1.41421356f;

    auto cornerCost = [&](float dCur, uint8_t flank1, uint8_t flank2) noexcept -> float {
        const float flank = static_cast<float>(flank1 > flank2 ? flank1 : flank2);
        const float m = (dCur > flank) ? dCur : flank;
        const float raw = (m * m) * kBarrierScale;
        return (raw < 36.0f) ? raw : 36.0f;
    };

    for (int32_t pass = 0; pass < 2; ++pass) {
        // Forward scan: TL -> BR
        for (int32_t y = 0; y < side; ++y) {
            const size_t rowOff = static_cast<size_t>(y) * w;
            for (int32_t x = 0; x < side; ++x) {
                const size_t idx = rowOff + static_cast<size_t>(x);
                float best = distBuf[idx];
                const float dCur = static_cast<float>(closedDark[idx]);
                const float wOrtho = 1.0f + dCur * dCur * kBarrierScale;

                if (x > 0) {
                    const float cand = distBuf[idx - 1u] + wOrtho;
                    if (cand < best) best = cand;
                }
                if (y > 0) {
                    const float cand = distBuf[idx - w] + wOrtho;
                    if (cand < best) best = cand;
                    if (x > 0) {
                        const float wCorner = cornerCost(dCur, closedDark[idx - 1u], closedDark[idx - w]);
                        const float candDiag = distBuf[idx - w - 1u] + kDiag + wCorner;
                        if (candDiag < best) best = candDiag;
                    }
                    if (x < last) {
                        const float wCorner = cornerCost(dCur, closedDark[idx + 1u], closedDark[idx - w]);
                        const float candDiag = distBuf[idx - w + 1u] + kDiag + wCorner;
                        if (candDiag < best) best = candDiag;
                    }
                }
                distBuf[idx] = best;
            }
        }

        // Backward scan: BR -> TL
        for (int32_t y = last; y >= 0; --y) {
            const size_t rowOff = static_cast<size_t>(y) * w;
            for (int32_t x = last; x >= 0; --x) {
                const size_t idx = rowOff + static_cast<size_t>(x);
                float best = distBuf[idx];
                const float dCur = static_cast<float>(closedDark[idx]);
                const float wOrtho = 1.0f + dCur * dCur * kBarrierScale;

                if (x < last) {
                    const float cand = distBuf[idx + 1u] + wOrtho;
                    if (cand < best) best = cand;
                }
                if (y < last) {
                    const float cand = distBuf[idx + w] + wOrtho;
                    if (cand < best) best = cand;
                    if (x < last) {
                        const float wCorner = cornerCost(dCur, closedDark[idx + 1u], closedDark[idx + w]);
                        const float candDiag = distBuf[idx + w + 1u] + kDiag + wCorner;
                        if (candDiag < best) best = candDiag;
                    }
                    if (x > 0) {
                        const float wCorner = cornerCost(dCur, closedDark[idx - 1u], closedDark[idx + w]);
                        const float candDiag = distBuf[idx + w - 1u] + kDiag + wCorner;
                        if (candDiag < best) best = candDiag;
                    }
                }
                distBuf[idx] = best;
            }
        }
    }

    // Step 4: Rational decay mapping geodesic distance -> (0, 1]
    const float invTau = 1.0f / (0.38f * static_cast<float>(S));
    for (size_t i = 0u; i < planeN; ++i) {
        const float scaled = distBuf[i] * invTau;
        const float u = (scaled < 16.0f) ? scaled : 16.0f;
        distBuf[i] = 1.0f / (1.0f + u + 0.48f * u * u + 0.10f * u * u * u);
    }
}

void bubbleMicroUNetSetThreadCount(int32_t numThreads) {
#if BUBBLE_USE_PTHREAD_POOL
    const int32_t clamped = (numThreads <= 0) ? 0 : clampI32(numThreads, 1, kMaxPoolThreads);
    __atomic_store_n(&gRequestedThreadCount, clamped, __ATOMIC_RELAXED);
#else
    (void)numThreads;
#endif
}

void bubbleMicroUNetShutdownThreadPool(void) noexcept {
#if BUBBLE_USE_PTHREAD_POOL
    pthread_mutex_lock(&gPoolDispatchMu);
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
    pthread_mutex_unlock(&gPoolDispatchMu);
#endif
}

float bubbleMicroUNetDotPlaneForTest(const float* a, const float* b, size_t n) noexcept {
    if (!a || !b || n == 0u) return 0.0f;
    return dotPlane(a, b, n);
}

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
    float* out) noexcept {
    if (!inSeg0 || cSeg0 <= 0 || cSeg1 < 0 || cSeg2 < 0 ||
        (cSeg1 > 0 && !inSeg1) || (cSeg2 > 0 && !inSeg2) ||
        outC <= 0 || planeN == 0u || !pwW || !pwB || !out ||
        ((mode == 1 || mode == 4) && !residualX)) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    const int32_t inC = cSeg0 + cSeg1 + cSeg2;
    size_t stripPerWorker = 0u;
    size_t totalStrip = 0u;
    if (mulOverflowSize(kPwStripPx, static_cast<size_t>(inC), &stripPerWorker) ||
        mulOverflowSize(static_cast<size_t>(kMaxPoolThreads), stripPerWorker, &totalStrip)) {
        return BUBBLE_STATUS_OOM;
    }
    OwnedPodBuf<float> stripBuf;
    if (!stripBuf.alloc(totalStrip)) return BUBBLE_STATUS_OOM;

    OwnedPodBuf<float> packedBuf;
    const float* packedPtr = nullptr;
    if (usePackedWeights != 0u) {
        size_t wTotal = 0u;
        if (mulOverflowSize(static_cast<size_t>(outC), static_cast<size_t>(inC), &wTotal) ||
            !packedBuf.alloc(wTotal)) {
            return BUBBLE_STATUS_OOM;
        }
        packPwWeights4Layer(pwW, outC, inC, packedBuf.data());
        packedPtr = packedBuf.data();
    }

    const CancelProbe noCancel{nullptr, nullptr, nullptr, 0};
    PwTiledCtx ctx{
        inSeg0, cSeg0, inSeg1, cSeg1, inSeg2, cSeg2,
        residualX, inC, outC, planeN, pwW, packedPtr, pwB,
        stripBuf.data(), stripPerWorker, out, mode, &noCancel
    };
    return runPwTiled(ctx);
}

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
    float* out) noexcept {
    if (!inSeg0 || cSeg0 <= 0 || cSeg1 < 0 || cSeg2 < 0 ||
        (cSeg1 > 0 && !inSeg1) || (cSeg2 > 0 && !inSeg2) ||
        outC <= 0 || planeN == 0u || !pwQ8RowMajor || !pwScales || !pwB || !out ||
        ((mode == 1 || mode == 4) && !residualX)) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    const int32_t inC = cSeg0 + cSeg1 + cSeg2;
    for (int32_t oc = 0; oc < outC; ++oc) {
        if (!isfinite(pwScales[oc]) || !(pwScales[oc] > 0.0f) || !isfinite(pwB[oc])) {
            return BUBBLE_STATUS_INVALID_ARG;
        }
    }

    const size_t packedBytes = packedQ8LayerBytes(static_cast<uint32_t>(outC), static_cast<uint32_t>(inC));
    OwnedPodBuf<int8_t> packedQ8;
    if (!packedQ8.allocZeroed(packedBytes)) return BUBBLE_STATUS_OOM;
    if (!packPwWeightsQ8Layer(
            reinterpret_cast<const uint8_t*>(pwQ8RowMajor), outC, inC, packedQ8.data())) {
        return BUBBLE_STATUS_INVALID_ARG;
    }

    const size_t inCPad8 = (static_cast<size_t>(inC) + 7u) & ~static_cast<size_t>(7u);
    size_t floatPerWorker = 0u;
    size_t totalFloatStrip = 0u;
    size_t q8ElemsPerWorker = 0u;
    size_t q8PerWorker = 0u;
    size_t totalQ8Strip = 0u;
    size_t totalScale = 0u;
    if (mulOverflowSize(kPwStripPx, static_cast<size_t>(inC), &floatPerWorker) ||
        mulOverflowSize(static_cast<size_t>(kMaxPoolThreads), floatPerWorker, &totalFloatStrip) ||
        mulOverflowSize(kPwStripPx, inCPad8, &q8ElemsPerWorker) ||
        mulOverflowSize(q8ElemsPerWorker, sizeof(BubbleStripQ8Elem), &q8PerWorker) ||
        mulOverflowSize(static_cast<size_t>(kMaxPoolThreads), q8PerWorker, &totalQ8Strip) ||
        mulOverflowSize(static_cast<size_t>(kMaxPoolThreads), kPwStripPx, &totalScale)) {
        return BUBBLE_STATUS_OOM;
    }
    OwnedPodBuf<float> stripFloat;
    OwnedPodBuf<int8_t> stripQ8;
    OwnedPodBuf<float> stripScale;
    OwnedPodBuf<uint8_t> stripNf;
    if (!stripFloat.alloc(totalFloatStrip) || !stripQ8.alloc(totalQ8Strip) ||
        !stripScale.alloc(totalScale) || !stripNf.alloc(totalScale)) {
        return BUBBLE_STATUS_OOM;
    }

    const CancelProbe noCancel{nullptr, nullptr, nullptr, 0};
    PwQ8Ctx ctx{
        inSeg0, cSeg0, inSeg1, cSeg1, inSeg2, cSeg2,
        residualX, inC, outC, planeN, packedQ8.data(), pwScales, pwB,
        stripFloat.data(), floatPerWorker,
        stripQ8.data(), q8PerWorker, stripScale.data(), stripNf.data(), out, mode, &noCancel
    };
    return runPwTiledQ8(ctx);
}

BubbleStatusC bubbleMicroUNetRunStripDwForTest(
    const float* src,
    int32_t ch,
    int32_t h,
    int32_t w,
    const float* stripVW,
    const float* stripVB,
    const float* stripHW,
    const float* stripHB,
    float* inOutDst) noexcept {
    if (!src || !stripVW || !stripVB || !stripHW || !stripHB || !inOutDst ||
        ch <= 0 || h <= 0 || w <= 0) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    size_t planeN = 0u;
    if (mulOverflowSize(static_cast<size_t>(h), static_cast<size_t>(w), &planeN)) {
        return BUBBLE_STATUS_OOM;
    }
    for (int32_t c = 0; c < ch; ++c) {
        const float* sPlane = src + static_cast<size_t>(c) * planeN;
        float* dPlane = inOutDst + static_cast<size_t>(c) * planeN;
        stripDw15x1AddPlane(sPlane, h, w, stripVW + static_cast<size_t>(c) * 15u, stripVB[c], dPlane);
        stripDw1x15AddPlane(sPlane, h, w, stripHW + static_cast<size_t>(c) * 15u, stripHB[c], dPlane);
    }
    return BUBBLE_STATUS_OK;
}

void bubbleMicroUNetModelInit(BubbleMicroUNetModelC* model) {
    if (!model) return;
    memset(model, 0, sizeof(*model));
}

void bubbleMicroUNetModelFree(BubbleMicroUNetModelC* model) {
    if (!model) return;
    free(model->weights);
    free(model->weightsPacked4);
    free(model->biases);
    free(model->pwWeightsQ8);
    free(model->pwScales);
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
    uint16_t inChannels = 4u, dAttn = 0u, numHeads = 0u, quantMode = 0u;
    uint32_t scaleCount = 0u;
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
        inChannels = 4u;
        dAttn = 0u;
        numHeads = 0u;
        quantMode = 0u;
        scaleCount = 0u;
        botDilations[0] = 2u;
        botDilations[1] = 4u;
        refineDilation2 = 1u;
        expectedFileBytes = BUBBLE_MABM_FILE_BYTES;
    } else if (archId == BUBBLE_MABM_ARCH_V3_ID) {
        if (!isSupportedArch3Size(static_cast<int32_t>(inputSize)) || (inputSize & 15u) != 0u) {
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
        inChannels = 4u;
        dAttn = 0u;
        numHeads = 0u;
        quantMode = 0u;
        scaleCount = 0u;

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
    } else if (archId == BUBBLE_MABM_ARCH_V4_ID || archId == BUBBLE_MABM_ARCH_V5_ID) {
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
        inChannels = readU16LE(data + 44);
        dAttn = readU16LE(data + 46);
        numHeads = readU16LE(data + 48);
        quantMode = readU16LE(data + 50);
        scaleCount = readU32LE(data + 52);

        // Reserved bytes [56..63] MUST be strictly all zero.
        for (size_t i = 56u; i < BUBBLE_MABM_HEADER_BYTES; ++i) {
            if (data[i] != 0u) {
                bubbleMicroUNetModelFree(model);
                return BUBBLE_STATUS_INVALID_ARG;
            }
        }

        uint32_t expW = 0u;
        uint32_t expB = 0u;
        uint32_t expScales = 0u;
        const BubbleStatusC paramSt =
            (archId == BUBBLE_MABM_ARCH_V5_ID)
                ? bubbleComputeArch5ParamCounts(c0, c1, c2, c3, cb, nBot, cr, outChannels,
                                                inChannels, dAttn, numHeads, quantMode,
                                                &expW, &expB, &expScales, &expectedFileBytes)
                : bubbleComputeArch4ParamCounts(c0, c1, c2, c3, cb, nBot, cr, outChannels,
                                                inChannels, dAttn, numHeads, quantMode,
                                                &expW, &expB, &expScales, &expectedFileBytes);
        if (paramSt != BUBBLE_STATUS_OK) {
            bubbleMicroUNetModelFree(model);
            return BUBBLE_STATUS_INVALID_ARG;
        }
        if (weightCount != expW || biasCount != expB || scaleCount != expScales ||
            sizeBytes != expectedFileBytes) {
            bubbleMicroUNetModelFree(model);
            return BUBBLE_STATUS_INVALID_ARG;
        }
        static const uint8_t kArch4BotDils[4] = {1u, 2u, 4u, 6u};
        for (uint16_t k = 0u; k < nBot; ++k) {
            botDilations[k] = kArch4BotDils[k];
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

    OwnedPodBuf<float> weightsBuf;
    OwnedPodBuf<float> weightsPacked4Buf;
    OwnedPodBuf<int8_t> pwWeightsQ8Buf;
    OwnedPodBuf<float> pwScalesBuf;
    OwnedPodBuf<float> biasesBuf;
    if (!biasesBuf.alloc(static_cast<size_t>(biasCount))) {
        bubbleMicroUNetModelFree(model);
        return BUBBLE_STATUS_OOM;
    }
    float* biases = biasesBuf.data();

    size_t pwLayerOffset[BUBBLE_MABM_ARCH_V5_MAX_LAYERS];
    size_t pwLayerScaleOffset[BUBBLE_MABM_ARCH_V5_MAX_LAYERS];
    size_t fp32LayerOffset[BUBBLE_MABM_ARCH_V5_MAX_LAYERS];
    for (uint32_t i = 0u; i < BUBBLE_MABM_ARCH_V5_MAX_LAYERS; ++i) {
        pwLayerOffset[i] = SIZE_MAX;
        pwLayerScaleOffset[i] = SIZE_MAX;
        fp32LayerOffset[i] = SIZE_MAX;
    }

    size_t fp32WeightsCount = 0u;
    size_t pwWeightsQ8Bytes = 0u;
    size_t pwScalesCount = 0u;
    const uint8_t* bSrc = nullptr;

    if (quantMode == 2u) {
        // W8A8 zero-bloat (arch=5):
        //   [scales: scaleCount * u16 FP16 LE][weights: weightCount * int8 (-127..127)][biases: biasCount * f32 LE]
        //   Strictly reject INT8_MIN (-128) in ANY weight byte on load!
        //   Only non-W8A8 layers (conv0, DW3x3, StripDW, MHSA, head) unpack into `weights`;
        //   heavy intermediate 1x1 PW layers pack directly into compact `pwWeightsQ8` (zero 8x FP32 bloat!).
        ArchLayerDesc descs[kArch5MaxLayers];
        const int32_t numLayers = buildArch5LayerDescs(
            c0, c1, c2, c3, cb, nBot, cr, outChannels, inChannels, dAttn, descs);
        if (numLayers <= 0 || numLayers > kArch5MaxLayers) {
            bubbleMicroUNetModelFree(model);
            return BUBBLE_STATUS_INVALID_ARG;
        }

        for (int32_t li = 0; li < numLayers; ++li) {
            if (descs[li].isW8A8 != 0u) {
                const size_t packedB = packedQ8LayerBytes(descs[li].outCh, descs[li].elemsPerOutCh);
                if (addOverflowSize(pwWeightsQ8Bytes, packedB, &pwWeightsQ8Bytes) ||
                    addOverflowSize(pwScalesCount, static_cast<size_t>(descs[li].outCh), &pwScalesCount)) {
                    bubbleMicroUNetModelFree(model);
                    return BUBBLE_STATUS_OOM;
                }
            } else {
                const size_t cnt =
                    static_cast<size_t>(descs[li].outCh) * static_cast<size_t>(descs[li].elemsPerOutCh);
                if (addOverflowSize(fp32WeightsCount, cnt, &fp32WeightsCount)) {
                    bubbleMicroUNetModelFree(model);
                    return BUBBLE_STATUS_OOM;
                }
            }
        }

        if (!weightsBuf.alloc(fp32WeightsCount) ||
            !pwWeightsQ8Buf.allocZeroed(pwWeightsQ8Bytes) ||
            !pwScalesBuf.alloc(pwScalesCount)) {
            bubbleMicroUNetModelFree(model);
            return BUBBLE_STATUS_OOM;
        }
        float* fp32W = weightsBuf.data();
        int8_t* pwQ8 = pwWeightsQ8Buf.data();
        float* pwSc = pwScalesBuf.data();

        const uint8_t* sSrc = payload;
        const uint8_t* wSrc = payload + static_cast<size_t>(scaleCount) * 2u;
        bSrc = wSrc + static_cast<size_t>(weightCount);

        size_t sIdx = 0u;
        size_t wIdx = 0u;
        size_t fp32Off = 0u;
        size_t q8Off = 0u;
        size_t scOff = 0u;

        for (int32_t li = 0; li < numLayers; ++li) {
            const uint32_t ocCount = descs[li].outCh;
            const uint32_t elems = descs[li].elemsPerOutCh;
            if (descs[li].isW8A8 != 0u) {
                pwLayerOffset[li] = q8Off;
                pwLayerScaleOffset[li] = scOff;
                for (uint32_t oc = 0u; oc < ocCount; ++oc) {
                    const float sc = bubbleUnpackFp16ToFloat(readU16LE(sSrc + sIdx * 2u));
                    ++sIdx;
                    if (!isfinite(sc) || !(sc > 0.0f)) {
                        bubbleMicroUNetModelFree(model);
                        return BUBBLE_STATUS_INVALID_ARG;
                    }
                    pwSc[scOff + oc] = sc;
                }
                if (!packPwWeightsQ8Layer(
                        wSrc + wIdx,
                        static_cast<int32_t>(ocCount),
                        static_cast<int32_t>(elems),
                        pwQ8 + q8Off)) {
                    bubbleMicroUNetModelFree(model);
                    return BUBBLE_STATUS_INVALID_ARG;
                }
                wIdx += static_cast<size_t>(ocCount) * static_cast<size_t>(elems);
                q8Off += packedQ8LayerBytes(ocCount, elems);
                scOff += static_cast<size_t>(ocCount);
            } else {
                fp32LayerOffset[li] = fp32Off;
                float* dstLayer = fp32W + fp32Off;
                const bool pack4InPlace = (descs[li].isPw != 0u);  // mhsa_qkv & mhsa_proj
                const uint32_t fullOc4 = ocCount & ~3u;
                for (uint32_t oc = 0u; oc < ocCount; ++oc) {
                    const float sc = bubbleUnpackFp16ToFloat(readU16LE(sSrc + sIdx * 2u));
                    ++sIdx;
                    if (!isfinite(sc) || !(sc > 0.0f)) {
                        bubbleMicroUNetModelFree(model);
                        return BUBBLE_STATUS_INVALID_ARG;
                    }
                    for (uint32_t e = 0u; e < elems; ++e) {
                        const int8_t q = static_cast<int8_t>(wSrc[wIdx]);
                        if (q == -128) {
                            bubbleMicroUNetModelFree(model);
                            return BUBBLE_STATUS_INVALID_ARG;
                        }
                        const float v = static_cast<float>(q) * sc;
                        if (!isfinite(v)) {
                            bubbleMicroUNetModelFree(model);
                            return BUBBLE_STATUS_INVALID_ARG;
                        }
                        if (pack4InPlace && oc < fullOc4) {
                            dstLayer[static_cast<size_t>(oc & ~3u) * static_cast<size_t>(elems) +
                                     static_cast<size_t>(e) * 4u + static_cast<size_t>(oc & 3u)] = v;
                        } else {
                            dstLayer[static_cast<size_t>(oc) * static_cast<size_t>(elems) + static_cast<size_t>(e)] = v;
                        }
                        ++wIdx;
                    }
                }
                fp32Off += static_cast<size_t>(ocCount) * static_cast<size_t>(elems);
            }
        }
        if (sIdx != static_cast<size_t>(scaleCount) ||
            wIdx != static_cast<size_t>(weightCount) ||
            fp32Off != fp32WeightsCount ||
            q8Off != pwWeightsQ8Bytes ||
            scOff != pwScalesCount) {
            bubbleMicroUNetModelFree(model);
            return BUBBLE_STATUS_INVALID_ARG;
        }
    } else {
        if (!weightsBuf.alloc(static_cast<size_t>(weightCount)) ||
            !weightsPacked4Buf.alloc(static_cast<size_t>(weightCount))) {
            bubbleMicroUNetModelFree(model);
            return BUBBLE_STATUS_OOM;
        }
        fp32WeightsCount = static_cast<size_t>(weightCount);
        float* weights = weightsBuf.data();

        if (quantMode == 1u) {
            // W8A32: [scales: scaleCount * u16 FP16 LE][weights: weightCount * int8][biases: biasCount * f32 LE]
            ArchLayerDesc descs[kArch5MaxLayers];
            const int32_t numLayers =
                (archId == BUBBLE_MABM_ARCH_V5_ID)
                    ? buildArch5LayerDescs(c0, c1, c2, c3, cb, nBot, cr, outChannels, inChannels, dAttn, descs)
                    : buildArch4LayerDescs(c0, c1, c2, c3, cb, nBot, cr, outChannels, inChannels, dAttn, descs);
            if (numLayers <= 0 || numLayers > kArch5MaxLayers) {
                bubbleMicroUNetModelFree(model);
                return BUBBLE_STATUS_INVALID_ARG;
            }
            const uint8_t* sSrc = payload;
            const uint8_t* wSrc = payload + static_cast<size_t>(scaleCount) * 2u;
            bSrc = wSrc + static_cast<size_t>(weightCount);

            size_t sIdx = 0u;
            size_t wIdx = 0u;
            for (int32_t li = 0; li < numLayers; ++li) {
                const uint32_t ocCount = descs[li].outCh;
                const uint32_t elems = descs[li].elemsPerOutCh;
                for (uint32_t oc = 0u; oc < ocCount; ++oc) {
                    const float sc = bubbleUnpackFp16ToFloat(readU16LE(sSrc + sIdx * 2u));
                    ++sIdx;
                    if (!isfinite(sc) || !(sc > 0.0f)) {
                        bubbleMicroUNetModelFree(model);
                        return BUBBLE_STATUS_INVALID_ARG;
                    }
                    for (uint32_t e = 0u; e < elems; ++e) {
                        const int8_t q = static_cast<int8_t>(wSrc[wIdx]);
                        const float v = static_cast<float>(q) * sc;
                        if (!isfinite(v)) {
                            bubbleMicroUNetModelFree(model);
                            return BUBBLE_STATUS_INVALID_ARG;
                        }
                        weights[wIdx] = v;
                        ++wIdx;
                    }
                }
            }
            if (sIdx != static_cast<size_t>(scaleCount) || wIdx != static_cast<size_t>(weightCount)) {
                bubbleMicroUNetModelFree(model);
                return BUBBLE_STATUS_INVALID_ARG;
            }
        } else {
            const uint8_t* wSrc = payload;
            for (uint32_t i = 0u; i < weightCount; ++i) {
                const float v = bubbleUnpackFp16ToFloat(readU16LE(wSrc + static_cast<size_t>(i) * 2u));
                if (!isfinite(v)) {
                    bubbleMicroUNetModelFree(model);
                    return BUBBLE_STATUS_INVALID_ARG;
                }
                weights[i] = v;
            }
            bSrc = payload + static_cast<size_t>(weightCount) * 2u;
        }

        if (!packModelPwWeights4(archId, c0, c1, c2, c3, cb, nBot, cr, outChannels, inChannels, dAttn,
                                 weights, weightCount, weightsPacked4Buf.data())) {
            bubbleMicroUNetModelFree(model);
            return BUBBLE_STATUS_INVALID_ARG;
        }
    }

    for (uint32_t i = 0u; i < biasCount; ++i) {
        const float v = readF32LE(bSrc + static_cast<size_t>(i) * 4u);
        if (!isfinite(v)) {
            bubbleMicroUNetModelFree(model);
            return BUBBLE_STATUS_INVALID_ARG;
        }
        biases[i] = v;
    }

    bubbleMicroUNetModelFree(model);
    model->weights = weightsBuf.release();
    model->weightsPacked4 = weightsPacked4Buf.release();
    model->biases = biasesBuf.release();
    model->pwWeightsQ8 = pwWeightsQ8Buf.release();
    model->pwScales = pwScalesBuf.release();
    model->pwWeightsQ8Bytes = pwWeightsQ8Bytes;
    model->pwScalesCount = pwScalesCount;
    model->fp32WeightsCount = fp32WeightsCount;
    memcpy(model->pwLayerOffset, pwLayerOffset, sizeof(pwLayerOffset));
    memcpy(model->pwLayerScaleOffset, pwLayerScaleOffset, sizeof(pwLayerScaleOffset));
    memcpy(model->fp32LayerOffset, fp32LayerOffset, sizeof(fp32LayerOffset));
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
    model->inChannels = inChannels;
    model->dAttn = dAttn;
    model->numHeads = numHeads;
    model->quantMode = quantMode;
    model->weightCount = weightCount;
    model->biasCount = biasCount;
    model->scaleCount = scaleCount;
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
    free(arena->mhsaQkv);
    free(arena->mhsaOut);
    free(arena->mhsaScores);
    free(arena->stripBuf);
    free(arena->stripQ8Buf);
    free(arena->stripQ8Scale);
    free(arena->stripQ8NonFinite);
    memset(arena, 0, sizeof(*arena));
}

BubbleStatusC bubbleMicroUNetArenaEnsure(BubbleMicroUNetArenaC* arena) {
    size_t needSkip = 0u, needWorkA = 0u, needWorkB = 0u, needUp = 0u, needDw = 0u;
    size_t needMhsaQkv = 0u, needMhsaOut = 0u, needMhsaScores = 0u, needStrip = 0u;
    size_t needStripQ8 = 0u, needStripQ8Scale = 0u;
    if (!computeArenaRequirements(256u, 16u, 24u, 48u, 96u, 128u, 24u, 4u, 0u, 0u,
                                  &needSkip, &needWorkA, &needWorkB, &needUp, &needDw,
                                  &needMhsaQkv, &needMhsaOut, &needMhsaScores, &needStrip,
                                  &needStripQ8, &needStripQ8Scale)) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    return arenaEnsureCapacities(
        arena, needSkip, needWorkA, needWorkB, needUp, needDw,
        needMhsaQkv, needMhsaOut, needMhsaScores, needStrip, needStripQ8, needStripQ8Scale);
}

BubbleStatusC bubbleMicroUNetArenaEnsureForModel(
    BubbleMicroUNetArenaC* arena,
    const BubbleMicroUNetModelC* model) {
    if (!arena || !model || !model->loaded) return BUBBLE_STATUS_INVALID_ARG;
    const uint16_t inCh = (model->inChannels == 0u) ? 4u : model->inChannels;
    size_t needSkip = 0u, needWorkA = 0u, needWorkB = 0u, needUp = 0u, needDw = 0u;
    size_t needMhsaQkv = 0u, needMhsaOut = 0u, needMhsaScores = 0u, needStrip = 0u;
    size_t needStripQ8 = 0u, needStripQ8Scale = 0u;
    if (!computeArenaRequirements(model->inputSize, model->c0, model->c1, model->c2,
                                  model->c3, model->cb, model->cr, inCh, model->dAttn, model->quantMode,
                                  &needSkip, &needWorkA, &needWorkB, &needUp, &needDw,
                                  &needMhsaQkv, &needMhsaOut, &needMhsaScores, &needStrip,
                                  &needStripQ8, &needStripQ8Scale)) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    return arenaEnsureCapacities(
        arena, needSkip, needWorkA, needWorkB, needUp, needDw,
        needMhsaQkv, needMhsaOut, needMhsaScores, needStrip, needStripQ8, needStripQ8Scale);
}

BubbleStatusC bubbleBuildMicroUNetInputRgbaV4(
    const uint8_t* rgba,
    int32_t strideBytes,
    int32_t size,
    int32_t inChannels,
    float tapX,
    float tapY,
    uint8_t invertLuma,
    float* outInput) {
    if (!rgba || !outInput || !isSupportedModelSize(size) || strideBytes < size * 4 ||
        (inChannels != 4 && inChannels != 5)) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    const float halfS = 0.5f * static_cast<float>(size);
    const float maxCoord = static_cast<float>(size - 1);
    if (!isfinite(tapX) || !isfinite(tapY)) {
        tapX = halfS;
        tapY = halfS;
    } else {
        tapX = clampF(tapX, 0.0f, maxCoord);
        tapY = clampF(tapY, 0.0f, maxCoord);
    }

    const size_t w = static_cast<size_t>(size);
    const size_t planeN = w * w;
    const float sRatio = static_cast<float>(size) * (1.0f / 256.0f);
    const float sRatio2 = sRatio * sRatio;
    const int32_t last = size - 1;

    float* chR = outInput + 0u * planeN;
    float* chG = outInput + 1u * planeN;
    float* chB = outInput + 2u * planeN;
    float* chT = outInput + 3u * planeN;

    const float inv255 = 1.0f / 255.0f;

    OwnedPodBuf<uint8_t> whiteBuf;
    OwnedPodBuf<uint8_t> whiteCoreBuf;
    OwnedPodBuf<uint8_t> compCoreBuf;
    OwnedPodBuf<uint8_t> cavHintBuf;
    OwnedPodBuf<uint32_t> queueBuf;
    if (!whiteBuf.alloc(planeN) ||
        !whiteCoreBuf.alloc(planeN) ||
        !compCoreBuf.allocZeroed(planeN) ||
        !cavHintBuf.alloc(planeN) ||
        !queueBuf.alloc(planeN)) {
        return BUBBLE_STATUS_OOM;
    }

    // Dedicated uint8_t scratch buffers for v4 ch4 (strictly zero float* aliasing UB).
    OwnedPodBuf<uint8_t> lumaU8Buf;
    OwnedPodBuf<uint8_t> dilBuf;
    OwnedPodBuf<uint8_t> closedDarkBuf;
    if (inChannels == 5) {
        if (!lumaU8Buf.alloc(planeN) || !dilBuf.alloc(planeN) || !closedDarkBuf.alloc(planeN)) {
            return BUBBLE_STATUS_OOM;
        }
    }

    uint8_t* white = whiteBuf.data();
    uint8_t* lumaU8 = (inChannels == 5) ? lumaU8Buf.data() : nullptr;

    // 1. Composite premultiplied RGBA onto white paper, apply optional invertLuma, emit planar RGB [0..1].
    // 2. Integer BT.709 luma = (54*r + 183*g + 19*b + 128) >> 8, white = (luma >= 192).
    //    Simultaneously build a 2 KiB stack histogram of integer chroma cMag = max(|Co|, |Cg|) in [0..510]
    //    so P95(cMag) < 28 takes the bit-exact B&W path while P95(cMag) >= 28 activates the Color Chroma Barrier.
    uint32_t cHist[512];
    memset(cHist, 0, sizeof(cHist));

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
            const int32_t luma = (54 * r + 183 * g + 19 * b + 128) >> 8;
            white[idx] = (luma >= static_cast<int32_t>(BUBBLE_MABM_CAV_WHITE_LUMA_MIN)) ? 1u : 0u;
            if (lumaU8) {
                lumaU8[idx] = static_cast<uint8_t>(luma);
            }
            const int32_t coVal = r - b;
            const int32_t cgVal = 2 * g - r - b;
            const int32_t cMag = maxI32(absI32(coVal), absI32(cgVal));
            ++cHist[static_cast<uint32_t>(cMag)];
        }
    }

    const uint32_t target95 = static_cast<uint32_t>((planeN * 95u + 99u) / 100u);
    uint32_t cAcc = 0u;
    int32_t p95Chroma = 0;
    for (int32_t bin = 0; bin < 512; ++bin) {
        cAcc += cHist[bin];
        if (cAcc >= target95) {
            p95Chroma = bin;
            break;
        }
    }
    const bool isColorPage = (p95Chroma >= 28);

    const int32_t seedR = roundHalfUp(12.0f * sRatio);
    const int32_t minValidArea = roundHalfUp(48.0f * sRatio2);
    const int32_t maxValidArea = roundHalfUp(44000.0f * sRatio2);
    const int32_t maxEnclosedArea = roundHalfUp(1024.0f * sRatio2);
    const int32_t maxEnclosedDim = roundHalfUp(56.0f * sRatio);
    const int32_t minParentArea = roundHalfUp(96.0f * sRatio2);
    const int32_t escapePad = roundHalfUp(5.0f * sRatio);
    const int32_t dilR = roundHalfUp(2.0f * sRatio);

    // Color Page Chroma Barrier (P95(cMag) >= 28): zero-ABI enhancement for isoluminant color bubbles.
    // B&W pages (P95(cMag) < 28) skip this block completely (0 extra allocations, 0 LSB bit-exact).
    OwnedPodBuf<uint8_t> chromaWallBuf;
    if (isColorPage) {
        OwnedPodBuf<int16_t> coBuf;
        OwnedPodBuf<int16_t> cgBuf;
        if (!coBuf.alloc(planeN) || !cgBuf.alloc(planeN) || !chromaWallBuf.alloc(planeN)) {
            return BUBBLE_STATUS_OOM;
        }
        if (!lumaU8) {
            if (!lumaU8Buf.alloc(planeN)) {
                return BUBBLE_STATUS_OOM;
            }
            lumaU8 = lumaU8Buf.data();
        }
        int16_t* co = coBuf.data();
        int16_t* cg = cgBuf.data();
        uint8_t* chromaWall = chromaWallBuf.data();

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
                co[idx] = static_cast<int16_t>(r - b);
                cg[idx] = static_cast<int16_t>(2 * g - r - b);
                if (inChannels != 5) {
                    lumaU8[idx] = static_cast<uint8_t>((54 * r + 183 * g + 19 * b + 128) >> 8);
                }
            }
        }

        // Pure integer 3x3 Sobel chroma gradient on (Co, Cg) -> chromaWall [0..255].
        for (int32_t y = 0; y < size; ++y) {
            const size_t ym = static_cast<size_t>(y > 0 ? y - 1 : 0) * w;
            const size_t y0 = static_cast<size_t>(y) * w;
            const size_t yp = static_cast<size_t>(y < last ? y + 1 : last) * w;
            for (int32_t x = 0; x < size; ++x) {
                const size_t xm = static_cast<size_t>(x > 0 ? x - 1 : 0);
                const size_t x0 = static_cast<size_t>(x);
                const size_t xp = static_cast<size_t>(x < last ? x + 1 : last);
                const int32_t gxCo =
                    (static_cast<int32_t>(co[ym + xp]) + 2 * static_cast<int32_t>(co[y0 + xp]) + static_cast<int32_t>(co[yp + xp])) -
                    (static_cast<int32_t>(co[ym + xm]) + 2 * static_cast<int32_t>(co[y0 + xm]) + static_cast<int32_t>(co[yp + xm]));
                const int32_t gyCo =
                    (static_cast<int32_t>(co[yp + xm]) + 2 * static_cast<int32_t>(co[yp + x0]) + static_cast<int32_t>(co[yp + xp])) -
                    (static_cast<int32_t>(co[ym + xm]) + 2 * static_cast<int32_t>(co[ym + x0]) + static_cast<int32_t>(co[ym + xp]));
                const int32_t gxCg =
                    (static_cast<int32_t>(cg[ym + xp]) + 2 * static_cast<int32_t>(cg[y0 + xp]) + static_cast<int32_t>(cg[yp + xp])) -
                    (static_cast<int32_t>(cg[ym + xm]) + 2 * static_cast<int32_t>(cg[y0 + xm]) + static_cast<int32_t>(cg[yp + xm]));
                const int32_t gyCg =
                    (static_cast<int32_t>(cg[yp + xm]) + 2 * static_cast<int32_t>(cg[yp + x0]) + static_cast<int32_t>(cg[yp + xp])) -
                    (static_cast<int32_t>(cg[ym + xm]) + 2 * static_cast<int32_t>(cg[ym + x0]) + static_cast<int32_t>(cg[ym + xp]));
                const int32_t gCo = (absI32(gxCo) + absI32(gyCo)) >> 2;
                const int32_t gCg = (absI32(gxCg) + absI32(gyCg)) >> 2;
                const int32_t cGrad = maxI32(gCo, gCg);
                chromaWall[y0 + x0] = (cGrad > 24)
                                          ? static_cast<uint8_t>(minI32(255, 128 + (cGrad - 24) * 5))
                                          : 0u;
            }
        }

        // Color-page ch3 cavity enhancement: if the local interior seed around tap is a colored bubble
        // (luma < 192 OR distinct chroma >= 28), build white[] via local (Y, Co, Cg) similarity while
        // respecting chroma gradient walls; otherwise keep bright white interior masked by chromaWall.
        const int32_t itx = clampI32(roundHalfUp(tapX), 0, last);
        const int32_t ity = clampI32(roundHalfUp(tapY), 0, last);
        auto isCleanColorPx = [&](int32_t px, int32_t py) noexcept -> bool {
            const size_t idx = static_cast<size_t>(py) * w + static_cast<size_t>(px);
            if (chromaWall[idx] != 0u || lumaU8[idx] < 140u) return false;
            const size_t xl = static_cast<size_t>(px > 0 ? px - 1 : 0);
            const size_t xr = static_cast<size_t>(px < last ? px + 1 : last);
            const size_t yt = static_cast<size_t>(py > 0 ? py - 1 : 0) * w;
            const size_t yb = static_cast<size_t>(py < last ? py + 1 : last) * w;
            const size_t yRow = static_cast<size_t>(py) * w;
            const size_t ux = static_cast<size_t>(px);
            return chromaWall[yRow + xl] == 0u && lumaU8[yRow + xl] >= 140u &&
                   chromaWall[yRow + xr] == 0u && lumaU8[yRow + xr] >= 140u &&
                   chromaWall[yt + ux] == 0u && lumaU8[yt + ux] >= 140u &&
                   chromaWall[yb + ux] == 0u && lumaU8[yb + ux] >= 140u;
        };

        int32_t cSx = -1;
        int32_t cSy = -1;
        int32_t fbSx = -1;
        int32_t fbSy = -1;
        if (isCleanColorPx(itx, ity)) {
            cSx = itx;
            cSy = ity;
        } else {
            const int32_t py0 = maxI32(0, ity - seedR);
            const int32_t py1 = minI32(last, ity + seedR);
            const int32_t px0 = maxI32(0, itx - seedR);
            const int32_t px1 = minI32(last, itx + seedR);
            int32_t bestCleanD2 = INT32_MAX;
            int32_t bestFbD2 = INT32_MAX;
            for (int32_t py = py0; py <= py1; ++py) {
                const size_t rowOff = static_cast<size_t>(py) * w;
                const int32_t dy = py - ity;
                const int32_t dy2 = dy * dy;
                for (int32_t px = px0; px <= px1; ++px) {
                    const size_t idx = rowOff + static_cast<size_t>(px);
                    if (chromaWall[idx] != 0u || lumaU8[idx] < 140u) continue;
                    const int32_t dx = px - itx;
                    const int32_t d2 = dx * dx + dy2;
                    if (d2 < bestFbD2) {
                        bestFbD2 = d2;
                        fbSx = px;
                        fbSy = py;
                    }
                    if (d2 < bestCleanD2 && isCleanColorPx(px, py)) {
                        bestCleanD2 = d2;
                        cSx = px;
                        cSy = py;
                    }
                }
            }
            if (cSx < 0 && fbSx >= 0) {
                cSx = fbSx;
                cSy = fbSy;
            }
        }

        bool usedColorSimilarity = false;
        if (cSx >= 0) {
            const size_t sIdx = static_cast<size_t>(cSy) * w + static_cast<size_t>(cSx);
            const int32_t sY = static_cast<int32_t>(lumaU8[sIdx]);
            const int32_t sCo = static_cast<int32_t>(co[sIdx]);
            const int32_t sCg = static_cast<int32_t>(cg[sIdx]);
            const int32_t sCmag = maxI32(absI32(sCo), absI32(sCg));
            if (sY < static_cast<int32_t>(BUBBLE_MABM_CAV_WHITE_LUMA_MIN) || sCmag >= 28) {
                usedColorSimilarity = true;
                for (size_t i = 0u; i < planeN; ++i) {
                    const bool sim =
                        (chromaWall[i] == 0u) &&
                        (static_cast<int32_t>(lumaU8[i]) >= 140) &&
                        (absI32(static_cast<int32_t>(lumaU8[i]) - sY) <= 28) &&
                        (absI32(static_cast<int32_t>(co[i]) - sCo) <= 36) &&
                        (absI32(static_cast<int32_t>(cg[i]) - sCg) <= 36);
                    white[i] = sim ? 1u : 0u;
                }
            }
        }
        if (!usedColorSimilarity) {
            for (size_t i = 0u; i < planeN; ++i) {
                if (chromaWall[i] != 0u) {
                    white[i] = 0u;
                }
            }
        }
    }

    bool validCavity = false;
    float cxEff = tapX;
    float cyEff = tapY;
    uint8_t* cavHint = nullptr;

    {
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

            // Surgery A: Panel-wide broken-outline cavity leak circuit breaker (shared by R8-a & Step 5).
            auto isPanelWideCavityLeak = [&](const uint8_t* mask,
                                             int32_t area,
                                             int32_t bMinX,
                                             int32_t bMaxX,
                                             int32_t bMinY,
                                             int32_t bMaxY) noexcept -> bool {
                const int32_t cavBoxW = bMaxX - bMinX + 1;
                const int32_t cavBoxH = bMaxY - bMinY + 1;
                const float cavFillRatio =
                    static_cast<float>(area) / static_cast<float>(maxI32(1, cavBoxW * cavBoxH));
                int32_t cavPerim = 0;
                for (int32_t y = bMinY; y <= bMaxY; ++y) {
                    const size_t rowOff = static_cast<size_t>(y) * w;
                    for (int32_t x = bMinX; x <= bMaxX; ++x) {
                        const size_t idx = rowOff + static_cast<size_t>(x);
                        if (!mask[idx]) continue;
                        const bool isBoundary =
                            (x == 0 || x == last || y == 0 || y == last) ||
                            (!mask[idx - 1u] || !mask[idx + 1u] ||
                             !mask[idx - w] || !mask[idx + w]);
                        if (isBoundary) ++cavPerim;
                    }
                }
                const float cavCompactness =
                    (cavPerim > 0)
                        ? ((4.0f * kPiF * static_cast<float>(area)) /
                           (static_cast<float>(cavPerim) * static_cast<float>(cavPerim)))
                        : 0.0f;
                if (cavBoxW * 100 >= size * 78 && cavBoxH * 100 >= size * 55 && cavFillRatio < 0.52f) {
                    return true;
                }
                if (static_cast<int64_t>(area) * 100 >= static_cast<int64_t>(planeN) * 38 &&
                    cavCompactness < 0.085f) {
                    return true;
                }
                if (cavCompactness < 0.055f) {
                    return true;
                }
                return false;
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
                OwnedPodBuf<uint8_t> candMaskBuf;
                if (!seenBuf.alloc(planeN) || !candMaskBuf.allocZeroed(planeN)) {
                    return BUBBLE_STATUS_OOM;
                }
                {
                    uint8_t* seen = seenBuf.data();
                    uint8_t* candMask = candMaskBuf.data();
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
                                // Isolate ONLY the current candidate component in candMask for exact perimeter check.
                                for (int32_t k = 0; k < pArea; ++k) {
                                    const uint32_t pk = q[k];
                                    candMask[static_cast<size_t>(unpackY(pk)) * w + static_cast<size_t>(unpackX(pk))] = 1u;
                                }
                                const bool pLeaked = isPanelWideCavityLeak(candMask, pArea, pMinX, pMaxX, pMinY, pMaxY);
                                for (int32_t k = 0; k < pArea; ++k) {
                                    const uint32_t pk = q[k];
                                    candMask[static_cast<size_t>(unpackY(pk)) * w + static_cast<size_t>(unpackX(pk))] = 0u;
                                }
                                if (pLeaked) continue;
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

            // 5. Broken-outline leak guard & dark-bubble guard (with Surgery A panel-wide leak circuit breaker).
            const bool spansLR = (minX <= 1 && maxX >= size - 2);
            const bool spansTB = (minY <= 1 && maxY >= size - 2);
            if (areaCore >= minValidArea && areaCore <= maxValidArea &&
                !spansLR && !spansTB &&
                !isPanelWideCavityLeak(compCore, areaCore, minX, maxX, minY, maxY)) {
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

    // 7. When inChannels == 5 (v4 arch=4), compute ch4 corner-safe geodesic distance map.
    //    On color pages (P95(cMag) >= 28), fuse chroma gradient wall into lumaU8 before closing
    //    so isoluminant color transitions act as crisp geodesic barriers while B&W stays 0 LSB identical.
    if (inChannels == 5) {
        if (isColorPage && chromaWallBuf) {
            const uint8_t* cw = chromaWallBuf.data();
            uint8_t* lDst = lumaU8Buf.data();
            for (size_t i = 0u; i < planeN; ++i) {
                const uint8_t invWall = static_cast<uint8_t>(255u - cw[i]);
                if (invWall < lDst[i]) {
                    lDst[i] = invWall;
                }
            }
        }
        bubbleComputeCornerSafeGeodesicCh4(
            lumaU8Buf.data(),
            dilBuf.data(),
            closedDarkBuf.data(),
            outInput + 4u * planeN,
            static_cast<uint32_t>(size),
            roundHalfUp(tapX),
            roundHalfUp(tapY));
    }
    return BUBBLE_STATUS_OK;
}

BubbleStatusC bubbleBuildMicroUNetInputRgba(
    const uint8_t* rgba,
    int32_t strideBytes,
    int32_t size,
    float tapX,
    float tapY,
    uint8_t invertLuma,
    float* outInput4xSxS) {
    return bubbleBuildMicroUNetInputRgbaV4(
        rgba, strideBytes, size, 4, tapX, tapY, invertLuma, outInput4xSxS);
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
    size_t stripPerWorker = 0u;
    size_t totalStrip = 0u;
    if (mulOverflowSize(static_cast<size_t>(h), static_cast<size_t>(w), &planeN) ||
        mulOverflowSize(static_cast<size_t>(ch), planeN, &totalFloats) ||
        mulOverflowSize(kPwStripPx, static_cast<size_t>(ch), &stripPerWorker) ||
        mulOverflowSize(static_cast<size_t>(kMaxPoolThreads), stripPerWorker, &totalStrip)) {
        return BUBBLE_STATUS_OOM;
    }
    OwnedPodBuf<float> dwBuf;
    OwnedPodBuf<float> stripBuf;
    if (!dwBuf.alloc(totalFloats) || !stripBuf.alloc(totalStrip)) return BUBBLE_STATUS_OOM;
    const CancelProbe noCancel{nullptr, nullptr, nullptr, 0};
    return dsResBlock(x, ch, h, w, dilation, dwW, dwB, pwW, nullptr, pwB,
                      dwBuf.data(), stripBuf.data(), stripPerWorker, out, noCancel);
}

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
    int32_t expectedEpoch) {
    if (!model || !model->loaded || !model->weights || !model->biases ||
        !inputSxS || !outProbStickerSxS) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    const bool isArch5 = (model->archId == BUBBLE_MABM_ARCH_V5_ID);
    const bool isW8A8 = (model->quantMode == 2u);
    if (isW8A8 && (!isArch5 || !model->pwWeightsQ8 || !model->pwScales)) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    const int32_t S = static_cast<int32_t>(model->inputSize);
    if (!isSupportedModelSize(S)) return BUBBLE_STATUS_INVALID_ARG;
    const int32_t inCh = (model->inChannels == 0u) ? 4 : static_cast<int32_t>(model->inChannels);
    if (inCh != 4 && inCh != 5) return BUBBLE_STATUS_INVALID_ARG;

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
    const int32_t dAttn = static_cast<int32_t>(model->dAttn);
    const int32_t numHeads = static_cast<int32_t>(model->numHeads);

    float* s0 = useArena->bufSkip;
    float* s1 = s0 + static_cast<size_t>(c0) * P0;
    float* s2 = s1 + static_cast<size_t>(c1) * P1;
    float* s3 = s2 + static_cast<size_t>(c2) * P2;
    float* workA = useArena->workA;
    float* workB = useArena->workB;
    float* upPlane = useArena->upPlane;
    float* dwBuf = useArena->dwPlane;
    float* stripBuf = useArena->stripBuf;
    const size_t maxPwInC = computeMaxPwInC(
        model->c0, model->c1, model->c2, model->c3, model->cb, model->cr,
        static_cast<uint16_t>(inCh), model->dAttn);
    const size_t stripStride = kPwStripPx * maxPwInC;
    int8_t* stripQ8Buf = useArena->stripQ8Buf;
    float* stripQ8Scale = useArena->stripQ8Scale;
    uint8_t* stripQ8Nf = useArena->stripQ8NonFinite;
    const size_t stripQ8Stride =
        kPwStripPx * ((maxPwInC + 7u) & ~static_cast<size_t>(7u)) * sizeof(BubbleStripQ8Elem);

    const float* W = model->weights;
    const float* WP = model->weightsPacked4;
    const int8_t* WQ8 = model->pwWeightsQ8;
    const float* WSC = model->pwScales;
    const float* B = model->biases;
    size_t wi = 0u;
    size_t bi = 0u;
    int32_t li = 0;

    auto nextFp32Layer = [&](size_t count) noexcept -> const float* {
        if (isW8A8) {
            const size_t off = model->fp32LayerOffset[li++];
            return (off != SIZE_MAX) ? (W + off) : nullptr;
        }
        const float* ptr = W + wi;
        wi += count;
        ++li;
        return ptr;
    };

    auto runDs = [&](const float* inA, int32_t cA, int32_t aH, int32_t aW, bool upA,
                     const float* inB, int32_t cB, int32_t outC, int32_t stride,
                     float* dst) noexcept -> BubbleStatusC {
        const int32_t inC = cA + cB;
        const float* dwW = nextFp32Layer(static_cast<size_t>(inC) * 9u);
        if (!dwW) return BUBBLE_STATUS_INVALID_ARG;
        const float* dwB = B + bi;
        bi += static_cast<size_t>(inC);
        const float* pwB = B + bi;
        bi += static_cast<size_t>(outC);
        if (isW8A8) {
            const size_t qOff = model->pwLayerOffset[li];
            const size_t scOff = model->pwLayerScaleOffset[li];
            ++li;
            if (qOff == SIZE_MAX || scOff == SIZE_MAX) return BUBBLE_STATUS_INVALID_ARG;
            return dsConvBlockQ8(inA, cA, aH, aW, upA, inB, cB, outC, stride,
                                 dwW, dwB, WQ8 + qOff, WSC + scOff, pwB,
                                 upPlane, dwBuf, stripBuf, stripStride,
                                 stripQ8Buf, stripQ8Stride, stripQ8Scale, stripQ8Nf, dst, cancel);
        }
        const size_t pwOff = wi;
        const float* pwW = W + pwOff;
        const float* pwWPacked4 = WP ? (WP + pwOff) : nullptr;
        wi += static_cast<size_t>(outC) * static_cast<size_t>(inC);
        ++li;
        return dsConvBlock(inA, cA, aH, aW, upA, inB, cB, outC, stride,
                           dwW, dwB, pwW, pwWPacked4, pwB, upPlane, dwBuf, stripBuf, stripStride, dst, cancel);
    };

    auto runRes = [&](const float* src, int32_t ch, int32_t h, int32_t w, int32_t dilation,
                      float* dst) noexcept -> BubbleStatusC {
        const float* dwW = nextFp32Layer(static_cast<size_t>(ch) * 9u);
        if (!dwW) return BUBBLE_STATUS_INVALID_ARG;
        const float* dwB = B + bi;
        bi += static_cast<size_t>(ch);
        const float* pwB = B + bi;
        bi += static_cast<size_t>(ch);
        if (isW8A8) {
            const size_t qOff = model->pwLayerOffset[li];
            const size_t scOff = model->pwLayerScaleOffset[li];
            ++li;
            if (qOff == SIZE_MAX || scOff == SIZE_MAX) return BUBBLE_STATUS_INVALID_ARG;
            return dsResBlockQ8(src, ch, h, w, dilation, dwW, dwB, WQ8 + qOff, WSC + scOff, pwB,
                                dwBuf, stripBuf, stripStride,
                                stripQ8Buf, stripQ8Stride, stripQ8Scale, stripQ8Nf, dst, cancel);
        }
        const size_t pwOff = wi;
        const float* pwW = W + pwOff;
        const float* pwWPacked4 = WP ? (WP + pwOff) : nullptr;
        wi += static_cast<size_t>(ch) * static_cast<size_t>(ch);
        ++li;
        return dsResBlock(src, ch, h, w, dilation, dwW, dwB, pwW, pwWPacked4, pwB,
                          dwBuf, stripBuf, stripStride, dst, cancel);
    };

    auto runResStrip = [&](const float* src, int32_t ch, int32_t h, int32_t w,
                           float* dst) noexcept -> BubbleStatusC {
        const float* dwW = nextFp32Layer(static_cast<size_t>(ch) * 9u);
        const float* dwB = B + bi;
        bi += static_cast<size_t>(ch);
        const float* svW = nextFp32Layer(static_cast<size_t>(ch) * 15u);
        const float* svB = B + bi;
        bi += static_cast<size_t>(ch);
        const float* shW = nextFp32Layer(static_cast<size_t>(ch) * 15u);
        const float* shB = B + bi;
        bi += static_cast<size_t>(ch);
        if (!dwW || !svW || !shW) return BUBBLE_STATUS_INVALID_ARG;
        const float* pwB = B + bi;
        bi += static_cast<size_t>(ch);
        if (isW8A8) {
            const size_t qOff = model->pwLayerOffset[li];
            const size_t scOff = model->pwLayerScaleOffset[li];
            ++li;
            if (qOff == SIZE_MAX || scOff == SIZE_MAX) return BUBBLE_STATUS_INVALID_ARG;
            return dsResBlockWithStripQ8(src, ch, h, w, dwW, dwB, svW, svB, shW, shB,
                                         WQ8 + qOff, WSC + scOff, pwB,
                                         dwBuf, stripBuf, stripStride,
                                         stripQ8Buf, stripQ8Stride, stripQ8Scale, stripQ8Nf, dst, cancel);
        }
        const size_t pwOff = wi;
        const float* pwW = W + pwOff;
        const float* pwWPacked4 = WP ? (WP + pwOff) : nullptr;
        wi += static_cast<size_t>(ch) * static_cast<size_t>(ch);
        ++li;
        return dsResBlockWithStripFp32(src, ch, h, w, dwW, dwB, svW, svB, shW, shB,
                                       pwW, pwWPacked4, pwB, dwBuf, stripBuf, stripStride, dst, cancel);
    };

    // 1. enc0 (S x S): Conv3x3(inCh -> c0, s=1, p=1) + SiLU -> DSResBlock(c0, d=1) => s0
    {
        const float* e0w = nextFp32Layer(static_cast<size_t>(c0) * static_cast<size_t>(inCh) * 9u);
        if (!e0w) { bubbleMicroUNetArenaFree(&localArena); return BUBBLE_STATUS_INVALID_ARG; }
        const float* e0b = B + bi;
        bi += static_cast<size_t>(c0);
        st = enc0Conv3x3Silu(inputSxS, inCh, c0, S, S, e0w, e0b, workA, cancel);
        if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
        st = runRes(workA, c0, S, S, 1, s0);
        if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
    }

    // 2. enc1 (S/2): DSConv(c0->c1, s=2) -> DSResBlock(c1, d=1 [+ StripDW15x1/1x15 on arch=5]) => s1
    st = runDs(s0, c0, S, S, false, nullptr, 0, c1, 2, workA);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
    st = isArch5 ? runResStrip(workA, c1, S1, S1, s1) : runRes(workA, c1, S1, S1, 1, s1);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }

    // 3. enc2 (S/4): DSConv(c1->c2, s=2) -> DSResBlock(c2, d=1 [+ StripDW15x1/1x15 on arch=5]) => s2
    st = runDs(s1, c1, S1, S1, false, nullptr, 0, c2, 2, workA);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
    st = isArch5 ? runResStrip(workA, c2, S2, S2, s2) : runRes(workA, c2, S2, S2, 1, s2);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }

    // 4. enc3 (S/8): DSConv(c2->c3, s=2) -> DSResBlock(c3, d=1) => s3
    st = runDs(s2, c2, S2, S2, false, nullptr, 0, c3, 2, workA);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
    st = runRes(workA, c3, S3, S3, 1, s3);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }

    // 5. bot (S/16): DSConv(c3->cb, s=2) -> nBot * DSResBlock(cb, d=botDilations[k]) -> optional TinyMHSA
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
    int32_t mhsaNonFiniteDetected = 0;
    if (dAttn > 0) {
        const float* qkvW = nullptr;
        const float* qkvWPacked4 = nullptr;
        const float* projW = nullptr;
        const float* projWPacked4 = nullptr;
        if (isW8A8) {
            qkvW = nextFp32Layer(0u);
            qkvWPacked4 = qkvW;
            projW = nextFp32Layer(0u);
            projWPacked4 = projW;
            if (!qkvW || !projW) { bubbleMicroUNetArenaFree(&localArena); return BUBBLE_STATUS_INVALID_ARG; }
        } else {
            const size_t qkvOff = wi;
            qkvW = W + qkvOff;
            qkvWPacked4 = WP ? (WP + qkvOff) : nullptr;
            wi += static_cast<size_t>(3 * dAttn) * static_cast<size_t>(cb);
            ++li;
            const size_t projOff = wi;
            projW = W + projOff;
            projWPacked4 = WP ? (WP + projOff) : nullptr;
            wi += static_cast<size_t>(cb) * static_cast<size_t>(dAttn);
            ++li;
        }
        const float* qkvB = B + bi;
        bi += static_cast<size_t>(3 * dAttn);
        const float* projB = B + bi;
        bi += static_cast<size_t>(cb);
        st = tinyBottleneckMhsa(
            botCur, cb, S4, S4, dAttn, numHeads,
            qkvW, qkvWPacked4, qkvB, projW, projWPacked4, projB,
            useArena->mhsaQkv, useArena->mhsaOut, useArena->mhsaScores,
            stripBuf, stripStride,
            botOther, cancel, &mhsaNonFiniteDetected);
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
    //    If u1 happens to be workA, copy u1 into workB first so workA is free.
    if (u1 == workA) {
        memcpy(workB, workA, static_cast<size_t>(c1) * P1 * sizeof(float));
        u1 = workB;
    }
    {
        const int32_t rInC = c1 + c0 + inCh;
        const float* rpb = B + bi;
        bi += static_cast<size_t>(cr);
        if (isW8A8) {
            const size_t qOff = model->pwLayerOffset[li];
            const size_t scOff = model->pwLayerScaleOffset[li];
            ++li;
            if (qOff == SIZE_MAX || scOff == SIZE_MAX) {
                bubbleMicroUNetArenaFree(&localArena);
                return BUBBLE_STATUS_INVALID_ARG;
            }
            st = refineProj1x1SiluQ8(u1, c1, s0, c0, inputSxS, inCh, cr, S,
                                     WQ8 + qOff, WSC + scOff, rpb,
                                     dwBuf, stripBuf, stripStride,
                                     stripQ8Buf, stripQ8Stride, stripQ8Scale, stripQ8Nf, workA, cancel);
        } else {
            const size_t rpwOff = wi;
            const float* rpw = W + rpwOff;
            const float* rpwPacked4 = WP ? (WP + rpwOff) : nullptr;
            wi += static_cast<size_t>(cr) * static_cast<size_t>(rInC);
            ++li;
            st = refineProj1x1Silu(u1, c1, s0, c0, inputSxS, inCh, cr, S, rpw, rpwPacked4, rpb,
                                   dwBuf, stripBuf, stripStride, workA, cancel);
        }
        if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
    }
    // Skips s0..s3 are dead now; reuse useArena->bufSkip for refine_res1 ping-pong!
    st = runRes(workA, cr, S, S, 1, useArena->bufSkip);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
    st = runRes(useArena->bufSkip, cr, S, S, static_cast<int32_t>(model->refineDilation2), workA);
    if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }

    // 10. head (S x S): Conv1x1(cr -> outCh) + bias + Sigmoid (always FP32 for boundary accuracy)
    if (cancel.cancelled()) { bubbleMicroUNetArenaFree(&localArena); return BUBBLE_STATUS_CANCELED; }
    {
        const float* hw = nextFp32Layer(static_cast<size_t>(cr) * static_cast<size_t>(outCh));
        if (!hw) { bubbleMicroUNetArenaFree(&localArena); return BUBBLE_STATUS_INVALID_ARG; }
        const float* hb = B + bi;
        bi += static_cast<size_t>(outCh);

        // Channel 0: sticker probability
        {
            PwTiledCtx head0{
                workA, cr, nullptr, 0, nullptr, 0,
                nullptr, cr, 1, P0, hw, nullptr, hb, stripBuf, stripStride, outProbStickerSxS, 2, &cancel
            };
            st = runPwTiled(head0);
            if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
        }

        // Optional Channel 1: own-rim probability
        if (outProbOwnRimSxS != nullptr) {
            if (outCh >= 2) {
                PwTiledCtx head1{
                    workA, cr, nullptr, 0, nullptr, 0,
                    nullptr, cr, 1, P0, hw + static_cast<size_t>(cr), nullptr, hb + 1, stripBuf, stripStride, outProbOwnRimSxS, 2, &cancel
                };
                st = runPwTiled(head1);
                if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
            } else {
                fillPlane(outProbOwnRimSxS, P0, 0.0f);
            }
        }

        // Optional Channel 2: semantic neck-wall probability
        if (outProbNeckWallSxS != nullptr) {
            if (outCh >= 3) {
                PwTiledCtx head2{
                    workA, cr, nullptr, 0, nullptr, 0,
                    nullptr, cr, 1, P0, hw + static_cast<size_t>(2 * cr), nullptr, hb + 2, stripBuf, stripStride, outProbNeckWallSxS, 2, &cancel
                };
                st = runPwTiled(head2);
                if (st != BUBBLE_STATUS_OK) { bubbleMicroUNetArenaFree(&localArena); return st; }
            } else {
                fillPlane(outProbNeckWallSxS, P0, 0.0f);
            }
        }
    }

    bubbleMicroUNetArenaFree(&localArena);
    if (bi != static_cast<size_t>(model->biasCount)) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    if (isW8A8) {
        const int32_t expectedLayers = buildArch5LayerDescs(
            model->c0, model->c1, model->c2, model->c3, model->cb, model->nBot,
            model->cr, model->outChannels, static_cast<uint16_t>(inCh), model->dAttn, nullptr);
        if (li != expectedLayers) {
            return BUBBLE_STATUS_INVALID_ARG;
        }
    } else if (wi != static_cast<size_t>(model->weightCount)) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    if (__atomic_load_n(&mhsaNonFiniteDetected, __ATOMIC_RELAXED) != 0) {
        const float qnan = quietNanF();
        outProbStickerSxS[0] = qnan;
        if (outProbOwnRimSxS != nullptr) {
            outProbOwnRimSxS[0] = qnan;
        }
        if (outProbNeckWallSxS != nullptr) {
            outProbNeckWallSxS[0] = qnan;
        }
    }
    return BUBBLE_STATUS_OK;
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
    return bubbleMicroUNetForwardV4(
        model, arena, input4xSxS, outProbStickerSxS, outProbOwnRimSxS, nullptr,
        cancelFn, cancelCtx, activeEpochPtr, expectedEpoch);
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
    tapX256 = clampF(tapX256, static_cast<float>(vx0), static_cast<float>(vx1 - 1));
    tapY256 = clampF(tapY256, static_cast<float>(vy0), static_cast<float>(vy1 - 1));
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
    const float tapXEff = clampF(
        isfinite(tapX) ? tapX : 0.5f * static_cast<float>(vx0 + vx1),
        static_cast<float>(vx0),
        static_cast<float>(vx1 - 1));
    const float tapYEff = clampF(
        isfinite(tapY) ? tapY : 0.5f * static_cast<float>(vy0 + vy1),
        static_cast<float>(vy0),
        static_cast<float>(vy1 - 1));
    const int32_t tx = clampI32(
        isfinite(tapX) ? roundHalfUp(tapXEff) : (vx0 + vx1) / 2,
        vx0,
        vx1 - 1);
    const int32_t ty = clampI32(
        isfinite(tapY) ? roundHalfUp(tapYEff) : (vy0 + vy1) / 2,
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
    const bool hasNeckWall = (probNeckWallOrNull != nullptr);
    OwnedPodBuf<uint8_t> neckBarrierBuf;
    if (hasNeckWall && !neckBarrierBuf.allocZeroed(planeN)) {
        return BUBBLE_STATUS_OOM;
    }
    uint8_t* neckBarrier = hasNeckWall ? neckBarrierBuf.data() : nullptr;

    OwnedPodBuf<float> rimTempBuf;
    float* rimClean = outCleanedRimOrNull;
    if (hasRimHead && !rimClean) {
        if (!rimTempBuf.alloc(planeN)) return BUBBLE_STATUS_OOM;
        rimClean = rimTempBuf.data();
    } else if (!hasRimHead && outCleanedRimOrNull) {
        for (size_t i = 0u; i < planeN; ++i) outCleanedRimOrNull[i] = 0.0f;
    }

    OwnedPodBuf<uint8_t> lumaBuf;
    const uint8_t* lumaOrNull = nullptr;
    if (guideRgba != nullptr) {
        if (!lumaBuf.alloc(planeN)) return BUBBLE_STATUS_OOM;
        uint8_t* lumaDst = lumaBuf.data();
        for (int32_t y = 0; y < size; ++y) {
            const uint8_t* row = guideRgba + static_cast<size_t>(y) * static_cast<size_t>(guideStrideBytes);
            uint8_t* dstRow = lumaDst + static_cast<size_t>(y) * w;
            for (int32_t x = 0; x < size; ++x) {
                float l = premulRgbaToWhiteCompositedLuma(row + static_cast<size_t>(x) * 4u);
                if (invertLuma) l = 255.0f - l;
                dstRow[x] = roundClampU8(l);
            }
        }
        lumaOrNull = lumaDst;
    }

    // Hard-zero probabilities outside physical page valid bounds BEFORE Stage-3 barrier & quality gates.
    // When v4 probNeckWall is supplied: outside r <= 3px of (tapX, tapY), pixels with probNeckWall >= 0.45f
    // (or >= 0.64f on bright open white high-prob interiors to protect conjoined twin-bubble lobes from
    // noisy over-cutting) become hard semantic barriers and attenuate prob by (1.0f - probNeckWall).
    int32_t totalFg = 0;
    for (int32_t y = 0; y < size; ++y) {
        const bool yValid = (y >= vy0 && y < vy1);
        const size_t rowOff = static_cast<size_t>(y) * w;
        const float dyTap = static_cast<float>(y) - tapYEff;
        const float dyTap2 = dyTap * dyTap;
        for (int32_t x = 0; x < size; ++x) {
            const size_t i = rowOff + static_cast<size_t>(x);
            if (!yValid || x < vx0 || x >= vx1) {
                outCleanedProb[i] = 0.0f;
                if (hasRimHead) rimClean[i] = 0.0f;
                binBuf.data()[i] = 0u;
                continue;
            }
            float p = clampF(probSticker[i], 0.0f, 1.0f);
            bool isNeckBarrier = false;
            if (hasNeckWall) {
                const float pNeck = clampF(probNeckWallOrNull[i], 0.0f, 1.0f);
                const float dxTap = static_cast<float>(x) - tapXEff;
                const bool openBrightInterior =
                    (lumaOrNull != nullptr && lumaOrNull[i] >= 176u && p >= 0.78f);
                const float neckThresh = openBrightInterior ? 0.64f : 0.45f;
                if ((dxTap * dxTap + dyTap2) > 9.0f && pNeck >= neckThresh) {
                    isNeckBarrier = true;
                    p *= (1.0f - pNeck);
                }
                neckBarrier[i] = isNeckBarrier ? 1u : 0u;
            }
            outCleanedProb[i] = p;
            if (hasRimHead) {
                rimClean[i] = clampF(probOwnRimOrNull[i], 0.0f, 1.0f);
            }
            if (!isNeckBarrier && p >= thresh) {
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

    // 4-neighbor 1px erosion (d^2 >= 2 on integer grid) seals 1~2px orthogonal & 45-deg black dividers
    // without pinching 3px open diagonal conjoined waists or narrow white channels around bold text at S=384.
    const float erodeRSq = 1.25f;
    const float whiteRimKeepSq = (size == 256) ? 2.89f : (1.70f * sRatio) * (1.70f * sRatio);
    const float smoothBlackRimKeepSq = (size == 256) ? 6.76f : (2.60f * sRatio) * (2.60f * sRatio);
    const float blackRimKeepSq = (size == 256) ? 10.24f : (3.20f * sRatio) * (3.20f * sRatio);
    const float darkSpikeReachSq = (16.0f * sRatio) * (16.0f * sRatio);
    const float nonSpikeMaxSq = (6.0f * sRatio) * (6.0f * sRatio);
    const float bristleReachSq = (44.0f * sRatio) * (44.0f * sRatio);
    const float foreignGuardSq = (5.0f * sRatio) * (5.0f * sRatio);
    const float bristleEdgeDistSq = (2.5f * sRatio) * (2.5f * sRatio);
    const float ringInnerSq = (4.0f * sRatio) * (4.0f * sRatio);
    const float ringOuterSq = (14.0f * sRatio) * (14.0f * sRatio);
    const float foreignKeepMaxDistSq = (4.0f * sRatio) * (4.0f * sRatio);
    const float smoothExtKeepSq = (0.85f * sRatio) * (0.85f * sRatio);
    const float bristleHaloDistSq = (1.5f * sRatio) * (1.5f * sRatio);

    bool useLightBarrier = false;
    bool detectedDarkBubble = (isDarkBubble == 1u);
    if (lumaOrNull != nullptr) {
        const uint8_t* luma = lumaOrNull;
        if (isDarkBubble == 0u) {
            detectedDarkBubble = false;
            useLightBarrier = true;
        } else if (isDarkBubble == 1u) {
            detectedDarkBubble = true;
            useLightBarrier = false;
        } else {
            uint8_t* bin50 = workBufB.data();
            for (size_t i = 0u; i < planeN; ++i) {
                bin50[i] = (outCleanedProb[i] >= 0.5f && !(hasNeckWall && neckBarrier[i])) ? 1u : 0u;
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
            bool autoDark = (compPx > 0) &&
                (static_cast<int64_t>(darkPx) * 100 >= static_cast<int64_t>(compPx) * 55 ||
                 lumaSum < static_cast<int64_t>(compPx) * 120);
            // A genuine dark/screentone bubble has a dark outer interior shell, whereas a white bubble
            // packed with giant bold black calligraphy retains a bright white paper ring just inside its outline.
            if (autoDark && compPx >= minRawFallbackArea &&
                static_cast<int64_t>(darkPx) * 100 < static_cast<int64_t>(compPx) * 78) {
                const int32_t insetStep = maxI32(3, roundHalfUp(5.0f * sRatio));
                const size_t insetU = static_cast<size_t>(insetStep);
                int32_t shellTotal = 0;
                int32_t shellBright = 0;
                const uint8_t* compMask = workBufA.data();
                for (int32_t y = vy0; y < vy1; ++y) {
                    const size_t rowOff = static_cast<size_t>(y) * w;
                    for (int32_t x = vx0; x < vx1; ++x) {
                        const size_t i = rowOff + static_cast<size_t>(x);
                        if (!compMask[i]) continue;
                        if ((x == vx0 || !compMask[i - 1u]) && x + insetStep < vx1 && compMask[i + insetU]) {
                            ++shellTotal;
                            if (luma[i + insetU] >= 180u) ++shellBright;
                        }
                        if ((x + 1 == vx1 || !compMask[i + 1u]) && x - insetStep >= vx0 && compMask[i - insetU]) {
                            ++shellTotal;
                            if (luma[i - insetU] >= 180u) ++shellBright;
                        }
                        if ((y == vy0 || !compMask[i - w]) && y + insetStep < vy1 && compMask[i + insetU * w]) {
                            ++shellTotal;
                            if (luma[i + insetU * w] >= 180u) ++shellBright;
                        }
                        if ((y + 1 == vy1 || !compMask[i + w]) && y - insetStep >= vy0 && compMask[i - insetU * w]) {
                            ++shellTotal;
                            if (luma[i - insetU * w] >= 180u) ++shellBright;
                        }
                    }
                }
                if (shellTotal >= 24 && shellBright * 100 >= shellTotal * 65) {
                    autoDark = false;
                }
            }
            detectedDarkBubble = autoDark;
            useLightBarrier = !autoDark;
        }
    }

    OwnedPodBuf<float> dist2FloodBuf;
    OwnedPodBuf<float> dist2FwcBuf;
    BubbleContourAnalysis contour{};
    bool barrierFloodSucceeded = false;

    if (useLightBarrier) {
        if (!dist2FloodBuf.alloc(planeN) || !dist2FwcBuf.alloc(planeN)) return BUBBLE_STATUS_OOM;
        const uint8_t* luma = lumaBuf.data();
        const uint8_t* bin = binBuf.data();

        // 1. Mark black outlines (luma < 142), semantic neck-wall barrier, and exterior as barrier;
        //    cavity = bin && luma >= 142 && !neckBarrier.
        uint8_t* notCavity = workBufA.data();
        for (size_t i = 0u; i < planeN; ++i) {
            const bool inCavity = (bin[i] != 0u) && (luma[i] >= 142u) && !(hasNeckWall && neckBarrier[i]);
            notCavity[i] = inCavity ? 0u : 1u;
        }

        // 1b. Anti-bleed Patch #3 (R4-hardened): exempt strictly internal floating bold text strokes
        //     inside bin (not touching image border, bin==0 exterior, or semantic neckBarrier).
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
                    if (!bin[startIdx] || luma[startIdx] >= 142u || darkVisited[startIdx] ||
                        (hasNeckWall && neckBarrier[startIdx])) {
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
                        if (cx < minXComp) minXComp = cx;
                        if (cx > maxXComp) maxXComp = cx;
                        if (cy < minYComp) minYComp = cy;
                        if (cy > maxYComp) maxYComp = cy;
                        if (cx == 0 || cx == last || cy == 0 || cy == last) {
                            touchesBorder = true;
                        }
                        // 8-connected dark tracing keeps 1px curved shojo bubble outlines as a single
                        // large component (never shattered into tiny pieces and falsely exempted as glyphs).
                        const int32_t ny0 = cy > 0 ? cy - 1 : 0;
                        const int32_t ny1 = cy < last ? cy + 1 : last;
                        const int32_t nx0 = cx > 0 ? cx - 1 : 0;
                        const int32_t nx1 = cx < last ? cx + 1 : last;
                        for (int32_t ny = ny0; ny <= ny1; ++ny) {
                            const size_t rOff = static_cast<size_t>(ny) * w;
                            for (int32_t nx = nx0; nx <= nx1; ++nx) {
                                if (nx == cx && ny == cy) continue;
                                const size_t ni = rOff + static_cast<size_t>(nx);
                                if (!bin[ni] || (hasNeckWall && neckBarrier[ni])) {
                                    touchesExterior = true;
                                } else if (luma[ni] < 142u && !darkVisited[ni]) {
                                    darkVisited[ni] = 1u;
                                    q[tail++] = packXY(nx, ny);
                                }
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
        // When tap lands dead-center on a wide bold black stroke (> 22*sRatio from nearest white),
        // escape to the nearest eroded white cavity strictly inside the same `bin` connected component.
        if (coreArea < minCoreArea && luma[static_cast<size_t>(ty) * w + static_cast<size_t>(tx)] < 142u) {
            int32_t binSx = tx;
            int32_t binSy = ty;
            const int32_t wideSearchR = minI32(size / 4, roundHalfUp(48.0f * sRatio));
            if (findNearestMaskPixelSq(bin, size, tx, ty, seedSearchR, &binSx, &binSy)) {
                OwnedPodBuf<uint8_t> tapBinBuf;
                if (!tapBinBuf.alloc(planeN)) return BUBBLE_STATUS_OOM;
                floodFill4Sq(bin, size, binSx, binSy, tapBinBuf.data(), queueBuf.data(), nullptr);
                uint8_t* tapBin = tapBinBuf.data();
                for (size_t i = 0u; i < planeN; ++i) {
                    tapBin[i] = (eroded[i] && tapBin[i]) ? 1u : 0u;
                }
                int32_t wideSx = tx;
                int32_t wideSy = ty;
                if (findNearestMaskPixelSq(tapBin, size, tx, ty, wideSearchR, &wideSx, &wideSy)) {
                    coreArea = floodFill8Sq(eroded, size, wideSx, wideSy, floodCore, queueBuf.data());
                }
            }
        }

        if (coreArea >= minCoreArea) {
            // 4. Distance from floodCore, neighbor Voronoi fields, and Surgery B contour mode analysis.
            edtSt = computeSquaredEdt2d(floodCore, size, size, dist2FloodBuf.data(), noCancel);
            if (edtSt != BUBBLE_STATUS_OK) return edtSt;
            const float* d2F = dist2FloodBuf.data();

            OwnedPodBuf<uint8_t> auxMaskA;
            OwnedPodBuf<uint8_t> auxMaskB;
            OwnedPodBuf<uint8_t> foreignWhiteBuf;
            OwnedPodBuf<float> dist2AuxA;
            OwnedPodBuf<float> dist2NbrBinWhite;
            if (!auxMaskA.alloc(planeN) || !auxMaskB.alloc(planeN) ||
                !foreignWhiteBuf.alloc(planeN) ||
                !dist2AuxA.alloc(planeN) || !dist2NbrBinWhite.alloc(planeN)) {
                return BUBBLE_STATUS_OOM;
            }

            // 4a. Build full-image allWhiteEroded -> ownWhiteCore -> foreignWhiteCore -> d2Fwc & d2Nbr.
            uint8_t* notAllWhite = auxMaskA.data();
            for (int32_t y = 0; y < size; ++y) {
                const bool yValid = (y >= vy0 && y < vy1);
                const size_t rowOff = static_cast<size_t>(y) * w;
                for (int32_t x = 0; x < size; ++x) {
                    const size_t i = rowOff + static_cast<size_t>(x);
                    notAllWhite[i] =
                        (yValid && x >= vx0 && x < vx1 && luma[i] >= 142u && !(hasNeckWall && neckBarrier[i]))
                            ? 0u
                            : 1u;
                }
            }
            edtSt = computeSquaredEdt2d(notAllWhite, size, size, dist2AuxA.data(), noCancel);
            if (edtSt != BUBBLE_STATUS_OK) return edtSt;
            uint8_t* allWhiteEroded = auxMaskB.data();
            for (size_t i = 0u; i < planeN; ++i) {
                allWhiteEroded[i] = (!notAllWhite[i] && dist2AuxA.data()[i] >= erodeRSq) ? 1u : 0u;
            }

            // ownWhiteCore: multi-source 8-connected flood of allWhiteEroded seeded from floodCore.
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
            for (size_t i = 0u; i < planeN; ++i) {
                foreignWhiteCore[i] = (allWhiteEroded[i] && !ownWhiteCore[i]) ? 1u : 0u;
            }
            // Drop sub-bubble disconnected erosion beads (< minCoreArea, e.g., 1..7px rasterization spots
            // inside thin radiating white sea-urchin bristles) so they never masquerade as neighbor bubbles
            // in d2Fwc / d2Nbr Voronoi guards.
            {
                uint8_t* fwcVis = auxMaskA.data();
                memset(fwcVis, 0, planeN);
                uint32_t* q = queueBuf.data();
                for (int32_t sy = vy0; sy < vy1; ++sy) {
                    const size_t sRow = static_cast<size_t>(sy) * w;
                    for (int32_t sx = vx0; sx < vx1; ++sx) {
                        const size_t startIdx = sRow + static_cast<size_t>(sx);
                        if (!foreignWhiteCore[startIdx] || fwcVis[startIdx]) continue;
                        int32_t head = 0;
                        int32_t tail = 0;
                        fwcVis[startIdx] = 1u;
                        q[tail++] = packXY(sx, sy);
                        while (head < tail) {
                            const uint32_t packed = q[head++];
                            const int32_t cx = unpackX(packed);
                            const int32_t cy = unpackY(packed);
                            const int32_t ny0 = cy > vy0 ? cy - 1 : vy0;
                            const int32_t ny1 = cy + 1 < vy1 ? cy + 1 : vy1 - 1;
                            const int32_t nx0 = cx > vx0 ? cx - 1 : vx0;
                            const int32_t nx1 = cx + 1 < vx1 ? cx + 1 : vx1 - 1;
                            for (int32_t ny = ny0; ny <= ny1; ++ny) {
                                const size_t rOff = static_cast<size_t>(ny) * w;
                                for (int32_t nx = nx0; nx <= nx1; ++nx) {
                                    const size_t ni = rOff + static_cast<size_t>(nx);
                                    if (foreignWhiteCore[ni] && !fwcVis[ni]) {
                                        fwcVis[ni] = 1u;
                                        q[tail++] = packXY(nx, ny);
                                    }
                                }
                            }
                        }
                        if (tail < minCoreArea) {
                            for (int32_t k = 0; k < tail; ++k) {
                                const uint32_t pk = q[k];
                                foreignWhiteCore[static_cast<size_t>(unpackY(pk)) * w + static_cast<size_t>(unpackX(pk))] = 0u;
                            }
                        }
                    }
                }
            }
            uint8_t* neighborBinWhite = auxMaskA.data();  // reuse auxMaskA
            for (size_t i = 0u; i < planeN; ++i) {
                neighborBinWhite[i] = (foreignWhiteCore[i] && bin[i]) ? 1u : 0u;
            }
            edtSt = computeSquaredEdt2d(foreignWhiteCore, size, size, dist2FwcBuf.data(), noCancel);
            if (edtSt != BUBBLE_STATUS_OK) return edtSt;
            const float* d2Fwc = dist2FwcBuf.data();

            edtSt = computeSquaredEdt2d(neighborBinWhite, size, size, dist2NbrBinWhite.data(), noCancel);
            if (edtSt != BUBBLE_STATUS_OK) return edtSt;
            const float* d2Nbr = dist2NbrBinWhite.data();

            // 4b. Surgery B: 16-sector geometric contour classification (reuses auxMaskA & dist2AuxA).
            edtSt = analyzeBubbleContourMode(
                floodCore,
                d2F,
                d2Nbr,
                luma,
                outCleanedProb,
                hasRimHead ? rimClean : nullptr,
                hasNeckWall ? neckBarrier : nullptr,
                size,
                vx0,
                vy0,
                vx1,
                vy1,
                erodeRSq,
                auxMaskA.data(),
                dist2AuxA.data(),
                &contour);
            if (edtSt != BUBBLE_STATUS_OK) return edtSt;

            // 4c. Surgery C: Geodesic 4-connected dark-rim dilation seeded from white core + white rim.
            //     FRAMELESS_TEXT skips dark-rim expansion entirely; smooth sectors cap at smoothBlackRimKeepSq.
            uint8_t* dilatedCore = workBufB.data();
            memset(dilatedCore, 0, planeN);
            {
                uint32_t* q = queueBuf.data();
                int32_t head = 0;
                int32_t tail = 0;
                for (int32_t y = vy0; y < vy1; ++y) {
                    const size_t rowOff = static_cast<size_t>(y) * w;
                    for (int32_t x = vx0; x < vx1; ++x) {
                        const size_t i = rowOff + static_cast<size_t>(x);
                        if (bin[i] && !(hasNeckWall && neckBarrier[i]) &&
                            (floodCore[i] || (luma[i] >= 142u && d2F[i] <= whiteRimKeepSq))) {
                            dilatedCore[i] = 1u;
                            q[tail++] = packXY(x, y);
                        }
                    }
                }
                if (contour.mode != BubbleContourMode::FRAMELESS_TEXT) {
                    auto tryExpandDark = [&](int32_t nx, int32_t ny) noexcept {
                        const size_t ni = static_cast<size_t>(ny) * w + static_cast<size_t>(nx);
                        if (dilatedCore[ni]) return;
                        if (!bin[ni] || luma[ni] >= 142u) return;
                        if (hasNeckWall && neckBarrier[ni]) return;
                        if (d2Nbr[ni] < d2F[ni]) return;
                        const int32_t sec = sector16FromNormDelta(
                            (static_cast<float>(nx) - contour.midX) * contour.invHalfW,
                            (static_cast<float>(ny) - contour.midY) * contour.invHalfH);
                        const float maxD2 = contour.sectorAllowSpike[sec] ? blackRimKeepSq : smoothBlackRimKeepSq;
                        if (d2F[ni] <= maxD2) {
                            dilatedCore[ni] = 1u;
                            q[tail++] = packXY(nx, ny);
                        }
                    };
                    while (head < tail) {
                        const uint32_t packed = q[head++];
                        const int32_t cx = unpackX(packed);
                        const int32_t cy = unpackY(packed);
                        if (cx > vx0) tryExpandDark(cx - 1, cy);
                        if (cx + 1 < vx1) tryExpandDark(cx + 1, cy);
                        if (cy > vy0) tryExpandDark(cx, cy - 1);
                        if (cy + 1 < vy1) tryExpandDark(cx, cy + 1);
                    }
                }
            }

            // 4d. Surgery C: Step 4c dark-spike / radial-bristle extension strictly locked to
            //     JAGGED_SPIKY / RADIAL_BRISTLE and active sectorAllowSpike[sec] with Voronoi guard.
            const bool isSpikyOrBristle =
                (contour.mode == BubbleContourMode::JAGGED_SPIKY) ||
                (contour.mode == BubbleContourMode::RADIAL_BRISTLE);
            if (isSpikyOrBristle) {
                OwnedPodBuf<float> dist2AuxB;
                OwnedPodBuf<float> dist2AuxC;
                if (!dist2AuxB.alloc(planeN) || !dist2AuxC.alloc(planeN)) {
                    return BUBBLE_STATUS_OOM;
                }

                // Guardrail A: Measure dark ratio (luma < 68) in [4*sRatio .. 14*sRatio] ring around new dilatedCore.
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

                uint8_t* extendable = auxMaskB.data();
                memset(extendable, 0, planeN);
                uint32_t* q = queueBuf.data();
                int32_t head = 0;
                int32_t tail = 0;

                for (int32_t y = vy0; y < vy1; ++y) {
                    const size_t rowOff = static_cast<size_t>(y) * w;
                    const float normY = (static_cast<float>(y) - contour.midY) * contour.invHalfH;
                    for (int32_t x = vx0; x < vx1; ++x) {
                        const size_t i = rowOff + static_cast<size_t>(x);
                        if (dilatedCore[i]) {
                            q[tail++] = packXY(x, y);
                            continue;
                        }
                        if (hasNeckWall && neckBarrier[i]) continue;
                        if (d2Nbr[i] < d2F[i]) continue;
                        const float pS = outCleanedProb[i];
                        if (pS < 0.55f) continue;

                        const int32_t sec = sector16FromNormDelta(
                            (static_cast<float>(x) - contour.midX) * contour.invHalfW, normY);
                        if (!contour.sectorAllowSpike[sec]) continue;

                        const float pR = hasRimHead ? rimClean[i] : 0.0f;
                        const bool allowDarkSpike =
                            (!hasRimHead || pR >= 0.38f) &&
                            (luma[i] < 142u) &&
                            (d2F[i] <= darkSpikeReachSq) &&
                            (d2NonSpike[i] <= nonSpikeMaxSq);

                        const bool bristleGate =
                            (contour.mode == BubbleContourMode::RADIAL_BRISTLE) &&
                            (isBlackSurround || (hasRimHead && pR >= 0.58f));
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
            }

            // Fill bounded enclosed internal text holes (cleaned prob >= 0.75f floor deferred until after Step 5 passes).
            fillBoundedBubbleHolesSq(
                dilatedCore, size, outCleanedProb, keepFilledBuf.data(), workBufA.data(), queueBuf.data());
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
            fillBoundedBubbleHolesSq(
                workBufB.data(), size, outCleanedProb, keepFilledBuf.data(), workBufA.data(), queueBuf.data());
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
        fillBoundedBubbleHolesSq(
            workBufB.data(), size, outCleanedProb, keepFilledBuf.data(), workBufA.data(), queueBuf.data());
    }

    zeroU8OutsideRect(keepFilledBuf.data(), size, size, vx0, vy0, vx1, vy1);

    // 5. Stage-3 6-rule + R5 anti-sieve false-positive quality gates (resolution-scaled).
    // All three paths above preserve the pre-fill component mask in workBufB (untouched by Step 5).
    const uint8_t* preFillMask = workBufB.data();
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

    // Apply >= 0.75f cleaned probability floor to admitted internal holes AFTER Step 5 quality
    // gates pass, preventing weak activation rings from bypassing meanProb/highConfRatio gates
    // while keeping bold kanji ink cores inside genuine bubbles free of Stage-4 pinholes.
    for (size_t i = 0u; i < planeN; ++i) {
        if (keepFilled[i] != 0u && preFillMask[i] == 0u && outCleanedProb[i] < 0.75f) {
            outCleanedProb[i] = 0.75f;
        }
    }

    // 6. Foreign neighbor suppression + Surgery C external dark halo tightening & zero-ABI rim semantic encoding.
    const bool isSpikyOrBristleFinal =
        barrierFloodSucceeded &&
        ((contour.mode == BubbleContourMode::JAGGED_SPIKY) ||
         (contour.mode == BubbleContourMode::RADIAL_BRISTLE));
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
        for (int32_t y = 0; y < size; ++y) {
            const size_t rowOff = static_cast<size_t>(y) * w;
            const float normY = (static_cast<float>(y) - contour.midY) * contour.invHalfH;
            for (int32_t x = 0; x < size; ++x) {
                const size_t i = rowOff + static_cast<size_t>(x);
                if (keepFilled[i]) continue;
                bool activeSpikeSec = false;
                if (isSpikyOrBristleFinal) {
                    const int32_t sec = sector16FromNormDelta(
                        (static_cast<float>(x) - contour.midX) * contour.invHalfW, normY);
                    activeSpikeSec = (contour.sectorAllowSpike[sec] != 0u);
                }
                const float d2k = dist2Keep.data()[i];
                const float maxExtKeepSq = activeSpikeSec ? foreignKeepMaxDistSq : smoothExtKeepSq;
                const bool suppressWhite =
                    (luma != nullptr && luma[i] >= 142u &&
                     (d2Fwc[i] <= foreignGuardSq ? (d2Flood[i] > whiteRimKeepSq) : (d2k > bristleHaloDistSq)));
                if (d2k > maxExtKeepSq || suppressWhite) {
                    outCleanedProb[i] = 0.0f;
                    if (outCleanedRimOrNull) outCleanedRimOrNull[i] = 0.0f;
                } else if (outCleanedRimOrNull) {
                    if (!activeSpikeSec || d2k > rimAttenSq) {
                        outCleanedRimOrNull[i] = 0.0f;
                    }
                }
            }
        }
    }

    // Zero-ABI cross-stage rim semantic encoding on foreground pixels:
    //   FRAMELESS_TEXT        -> 0.0f
    //   Smooth sectors        -> capped <= 0.52f (prevents Stage-4 >= 0.65f long-spike unlock)
    //   Active spike sectors  -> dark pixels beyond smoothBlackRimKeepSq with rim >= 0.38f lifted >= 0.72f
    if (barrierFloodSucceeded && outCleanedRimOrNull != nullptr) {
        const uint8_t* luma = lumaBuf.data();
        const float* d2Flood = dist2FloodBuf.data();
        for (int32_t y = vy0; y < vy1; ++y) {
            const size_t rowOff = static_cast<size_t>(y) * w;
            const float normY = (static_cast<float>(y) - contour.midY) * contour.invHalfH;
            for (int32_t x = vx0; x < vx1; ++x) {
                const size_t i = rowOff + static_cast<size_t>(x);
                if (!keepFilled[i]) continue;
                if (contour.mode == BubbleContourMode::FRAMELESS_TEXT) {
                    outCleanedRimOrNull[i] = 0.0f;
                } else {
                    const int32_t sec = sector16FromNormDelta(
                        (static_cast<float>(x) - contour.midX) * contour.invHalfW, normY);
                    if (!isSpikyOrBristleFinal || !contour.sectorAllowSpike[sec]) {
                        if (outCleanedRimOrNull[i] > 0.52f) {
                            outCleanedRimOrNull[i] = 0.52f;
                        }
                    } else if (luma[i] < 142u &&
                               d2Flood[i] > smoothBlackRimKeepSq &&
                               outCleanedRimOrNull[i] >= 0.38f) {
                        if (outCleanedRimOrNull[i] < 0.72f) {
                            outCleanedRimOrNull[i] = 0.72f;
                        }
                    }
                }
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
    return extractTightBubbleBoundsWithBarrierV4(
        probSticker,
        probOwnRimOrNull,
        nullptr,
        guideRgba,
        guideStrideBytes,
        size,
        invertLuma,
        isDarkBubble,
        tapX,
        tapY,
        probThreshold,
        marginPx,
        suppressForeign,
        validX0,
        validY0,
        validX1,
        validY1,
        outCleanedProb,
        outCleanedRimOrNull,
        outBounds);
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
            // Surgery D: For smooth rims (< 0.65f), restrict fgFloor to dark pixels (guideLuma01 < 0.58f).
            if (upsampledRimOrNull != nullptr) {
                for (size_t i = 0u; i < n; ++i) {
                    if (upsampledPOrNull[i] >= 0.56f &&
                        upsampledRimOrNull[i] >= 0.45f &&
                        (upsampledRimOrNull[i] >= 0.65f || guideLuma01[i] < 0.58f) &&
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

        // Step 1 (R10 + Surgery D): White-core distance-anchored shaving of external dark hair/sofa/panel spikes,
        // measuring adaptive stroke width p65 on clean bright-exterior boundaries and requiring
        // upsampledRimOrNull >= 0.65f to unlock maxSpikePx.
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
            // Identify dark foreground pixels reachable from the image exterior (alpha < 180) so Step 1
            // only shaves external hair/sofa/panel spikes and NEVER punches hollow holes through strictly
            // enclosed interior bold black kanji strokes before Step 2 hole fill.
            OwnedPodBuf<uint8_t> extPreBuf;
            OwnedPodBuf<uint8_t> extDarkBuf;
            OwnedPodBuf<uint32_t> preQBuf;
            if (!extPreBuf.allocZeroed(n) || !extDarkBuf.allocZeroed(n) || !preQBuf.alloc(n)) {
                return BUBBLE_STATUS_OOM;
            }
            {
                uint8_t* extPre = extPreBuf.data();
                uint32_t* pq = preQBuf.data();
                size_t pHead = 0u;
                size_t pTail = 0u;
                const size_t wPre = static_cast<size_t>(width);
                auto pushPreBorder = [&](int32_t x, int32_t y) noexcept {
                    const size_t idx = static_cast<size_t>(y) * wPre + static_cast<size_t>(x);
                    if (inOutAlphaU8[idx] < 180u && !extPre[idx]) {
                        extPre[idx] = 1u;
                        pq[pTail++] = packXY(x, y);
                    }
                };
                for (int32_t x = 0; x < width; ++x) {
                    pushPreBorder(x, 0);
                    pushPreBorder(x, height - 1);
                }
                for (int32_t y = 1; y < height - 1; ++y) {
                    pushPreBorder(0, y);
                    pushPreBorder(width - 1, y);
                }
                while (pHead < pTail) {
                    if ((pHead & 4095u) == 0u && cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
                    const uint32_t packed = pq[pHead++];
                    const int32_t cx = unpackX(packed);
                    const int32_t cy = unpackY(packed);
                    const size_t cur = static_cast<size_t>(cy) * wPre + static_cast<size_t>(cx);
                    if (cx > 0 && inOutAlphaU8[cur - 1u] < 180u && !extPre[cur - 1u]) {
                        extPre[cur - 1u] = 1u;
                        pq[pTail++] = packXY(cx - 1, cy);
                    }
                    if (cx + 1 < width && inOutAlphaU8[cur + 1u] < 180u && !extPre[cur + 1u]) {
                        extPre[cur + 1u] = 1u;
                        pq[pTail++] = packXY(cx + 1, cy);
                    }
                    if (cy > 0 && inOutAlphaU8[cur - wPre] < 180u && !extPre[cur - wPre]) {
                        extPre[cur - wPre] = 1u;
                        pq[pTail++] = packXY(cx, cy - 1);
                    }
                    if (cy + 1 < height && inOutAlphaU8[cur + wPre] < 180u && !extPre[cur + wPre]) {
                        extPre[cur + wPre] = 1u;
                        pq[pTail++] = packXY(cx, cy + 1);
                    }
                }

                // Seed 8-connected flood of dark foreground pixels touching exterior or border.
                uint8_t* extDark = extDarkBuf.data();
                pHead = 0u;
                pTail = 0u;
                for (int32_t y = 0; y < height; ++y) {
                    const size_t rowOff = static_cast<size_t>(y) * wPre;
                    const bool yBorder = (y == 0 || y == height - 1);
                    const int32_t ny0 = y > 0 ? y - 1 : 0;
                    const int32_t ny1 = y + 1 < height ? y + 1 : height - 1;
                    for (int32_t x = 0; x < width; ++x) {
                        const size_t i = rowOff + static_cast<size_t>(x);
                        if (inOutAlphaU8[i] == 0u || guideLuma01[i] >= 0.58f) continue;
                        bool touchesExt = yBorder || (x == 0 || x == width - 1) || (extPre[i] != 0u);
                        if (!touchesExt) {
                            const int32_t nx0 = x > 0 ? x - 1 : 0;
                            const int32_t nx1 = x + 1 < width ? x + 1 : width - 1;
                            for (int32_t ny = ny0; ny <= ny1 && !touchesExt; ++ny) {
                                const size_t nRow = static_cast<size_t>(ny) * wPre;
                                for (int32_t nx = nx0; nx <= nx1; ++nx) {
                                    if (extPre[nRow + static_cast<size_t>(nx)]) {
                                        touchesExt = true;
                                        break;
                                    }
                                }
                            }
                        }
                        if (touchesExt) {
                            extDark[i] = 1u;
                            pq[pTail++] = packXY(x, y);
                        }
                    }
                }
                while (pHead < pTail) {
                    if ((pHead & 4095u) == 0u && cancel.cancelled()) return BUBBLE_STATUS_CANCELED;
                    const uint32_t packed = pq[pHead++];
                    const int32_t cx = unpackX(packed);
                    const int32_t cy = unpackY(packed);
                    const int32_t ny0 = cy > 0 ? cy - 1 : 0;
                    const int32_t ny1 = cy + 1 < height ? cy + 1 : height - 1;
                    const int32_t nx0 = cx > 0 ? cx - 1 : 0;
                    const int32_t nx1 = cx + 1 < width ? cx + 1 : width - 1;
                    for (int32_t ny = ny0; ny <= ny1; ++ny) {
                        const size_t nRow = static_cast<size_t>(ny) * wPre;
                        for (int32_t nx = nx0; nx <= nx1; ++nx) {
                            const size_t ni = nRow + static_cast<size_t>(nx);
                            if (!extDark[ni] && inOutAlphaU8[ni] > 0u && guideLuma01[ni] < 0.58f) {
                                extDark[ni] = 1u;
                                pq[pTail++] = packXY(nx, ny);
                            }
                        }
                    }
                }
            }
            const uint8_t* extDarkMask = extDarkBuf.data();

            OwnedPodBuf<float> dist2Buf;
            if (!dist2Buf.alloc(n)) return BUBBLE_STATUS_OOM;
            BubbleStatusC edtSt = computeSquaredEdt2d(whiteCore.data(), width, height, dist2Buf.data(), cancel);
            if (edtSt != BUBBLE_STATUS_OK) return edtSt;

            const float geomDim = sqrtf(static_cast<float>(width) * static_cast<float>(height));
            float maxRimBase = clampF(0.014f * geomDim, 4.0f, 6.8f);
            if (width >= 3 && height >= 3) {
                int32_t hist[37] = {0};
                int32_t sampleCount = 0;
                const size_t wU = static_cast<size_t>(width);
                const float* d2Arr = dist2Buf.data();
                for (int32_t y = 1; y < height - 1; ++y) {
                    const size_t rowOff = static_cast<size_t>(y) * wU;
                    for (int32_t x = 1; x < width - 1; ++x) {
                        const size_t i = rowOff + static_cast<size_t>(x);
                        if (inOutAlphaU8[i] < 96u || guideLuma01[i] >= 0.55f) continue;
                        const float d2 = d2Arr[i];
                        if (!(d2 > 0.0f && d2 <= 81.0f)) continue;
                        const bool hasCleanBrightExt =
                            (inOutAlphaU8[i - 1u] < 80u && guideLuma01[i - 1u] >= 0.62f) ||
                            (inOutAlphaU8[i + 1u] < 80u && guideLuma01[i + 1u] >= 0.62f) ||
                            (inOutAlphaU8[i - wU] < 80u && guideLuma01[i - wU] >= 0.62f) ||
                            (inOutAlphaU8[i + wU] < 80u && guideLuma01[i + wU] >= 0.62f);
                        if (hasCleanBrightExt) {
                            const float dist = sqrtf(d2);
                            const int32_t bin = clampI32(static_cast<int32_t>(dist * 4.0f + 0.5f), 0, 36);
                            ++hist[bin];
                            ++sampleCount;
                        }
                    }
                }
                if (sampleCount >= 24) {
                    const int32_t target = (sampleCount * 65 + 99) / 100;
                    int32_t acc = 0;
                    int32_t p65Bin = 0;
                    for (int32_t b = 0; b < 37; ++b) {
                        acc += hist[b];
                        if (acc >= target) {
                            p65Bin = b;
                            break;
                        }
                    }
                    const float p65Px = static_cast<float>(p65Bin) * 0.25f;
                    maxRimBase = clampF(p65Px + 1.25f, 3.8f, 7.2f);
                }
            }
            const float maxSpikePx = clampF(0.070f * maxDim, 18.0f, 48.0f);
            const float featherPx = 1.5f;

            for (size_t i = 0u; i < n; ++i) {
                const uint8_t a = inOutAlphaU8[i];
                if (a == 0u) continue;
                if (guideLuma01[i] < 0.58f && extDarkMask[i] != 0u) {
                    float effMaxRim = maxRimBase;
                    if (upsampledPOrNull != nullptr &&
                        upsampledRimOrNull != nullptr &&
                        upsampledRimOrNull[i] >= 0.65f &&
                        upsampledPOrNull[i] >= 0.58f &&
                        d2NonDark != nullptr &&
                        d2NonDark[i] <= maxHalfThickSq) {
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
                if (upsampledPOrNull != nullptr && upsampledPOrNull[idx] < 0.35f) continue;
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

static inline float clampFClassicFallback(float v, float lo, float hi) noexcept {
    if (!(v >= lo)) return lo;
    if (v > hi) return hi;
    return v;
}

static inline uint8_t roundClampU8ClassicFallback(float v) noexcept {
    if (!(v > 0.0f)) return 0u;
    if (v >= 255.0f) return 255u;
    return static_cast<uint8_t>(floorf(v + 0.5f));
}

BubbleStatusC bubbleDownsampleSquareRgbaTo256(
    const uint8_t* src,
    int32_t srcSize,
    uint8_t* dst256) {
    if (!src || !dst256 || srcSize <= 0 || srcSize > kMaxModelInputSize) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    if (src == dst256 && srcSize != kInputSize256) {
        return BUBBLE_STATUS_INVALID_ARG;
    }
    const float scale = static_cast<float>(srcSize) / 256.0f;
    const float maxCoord = static_cast<float>(srcSize - 1);
    const size_t srcStride = static_cast<size_t>(srcSize) * 4u;
    const size_t dstStride = 256u * 4u;

    int32_t x0Tab[256];
    int32_t x1Tab[256];
    float wxTab[256];
    for (int32_t dx = 0; dx < 256; ++dx) {
        const float sx = clampFClassicFallback((static_cast<float>(dx) + 0.5f) * scale - 0.5f, 0.0f, maxCoord);
        const int32_t x0 = static_cast<int32_t>(floorf(sx));
        const int32_t x1 = (x0 + 1 < srcSize) ? (x0 + 1) : (srcSize - 1);
        x0Tab[dx] = x0;
        x1Tab[dx] = x1;
        wxTab[dx] = sx - static_cast<float>(x0);
    }

    for (int32_t dy = 0; dy < 256; ++dy) {
        const float sy = clampFClassicFallback((static_cast<float>(dy) + 0.5f) * scale - 0.5f, 0.0f, maxCoord);
        const int32_t y0 = static_cast<int32_t>(floorf(sy));
        const int32_t y1 = (y0 + 1 < srcSize) ? (y0 + 1) : (srcSize - 1);
        const float wy = sy - static_cast<float>(y0);
        const float invWy = 1.0f - wy;

        const uint8_t* row0 = src + static_cast<size_t>(y0) * srcStride;
        const uint8_t* row1 = src + static_cast<size_t>(y1) * srcStride;
        uint8_t* outRow = dst256 + static_cast<size_t>(dy) * dstStride;

        for (int32_t dx = 0; dx < 256; ++dx) {
            const size_t o0 = static_cast<size_t>(x0Tab[dx]) * 4u;
            const size_t o1 = static_cast<size_t>(x1Tab[dx]) * 4u;
            const float wx = wxTab[dx];
            const float invWx = 1.0f - wx;
            uint8_t* dstPx = outRow + static_cast<size_t>(dx) * 4u;

            float ch[4];
            for (int c = 0; c < 4; ++c) {
                const float top = static_cast<float>(row0[o0 + c]) * invWx +
                                  static_cast<float>(row0[o1 + c]) * wx;
                const float bot = static_cast<float>(row1[o0 + c]) * invWx +
                                  static_cast<float>(row1[o1 + c]) * wx;
                ch[c] = top * invWy + bot * wy;
            }
            const uint8_t a = roundClampU8ClassicFallback(ch[3]);
            uint8_t r = roundClampU8ClassicFallback(ch[0]);
            uint8_t g = roundClampU8ClassicFallback(ch[1]);
            uint8_t b = roundClampU8ClassicFallback(ch[2]);
            if (r > a) r = a;
            if (g > a) g = a;
            if (b > a) b = a;
            dstPx[0] = r;
            dstPx[1] = g;
            dstPx[2] = b;
            dstPx[3] = a;
        }
    }
    return BUBBLE_STATUS_OK;
}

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
    int32_t* outVy1) {
    if (!srcRgba || !dstRgba256 || !outTapX256 || !outTapY256 ||
        !outVx0 || !outVy0 || !outVx1 || !outVy1 ||
        srcSize <= 0 || srcSize > kMaxModelInputSize) {
        return BUBBLE_STATUS_INVALID_ARG;
    }

    const int32_t clampedVx0 = clampI32(vx0, 0, srcSize);
    const int32_t clampedVy0 = clampI32(vy0, 0, srcSize);
    const int32_t clampedVx1 = clampI32(vx1, clampedVx0, srcSize);
    const int32_t clampedVy1 = clampI32(vy1, clampedVy0, srcSize);

    if (srcSize != kInputSize256) {
        const BubbleStatusC st = bubbleDownsampleSquareRgbaTo256(srcRgba, srcSize, dstRgba256);
        if (st != BUBBLE_STATUS_OK) return st;
    } else if (srcRgba != dstRgba256) {
        memcpy(dstRgba256, srcRgba, kPlane256 * 4u);
    }

    const float scale256 = 256.0f / static_cast<float>(srcSize);
    *outTapX256 = clampFClassicFallback(tapX * scale256, 0.0f, 255.0f);
    *outTapY256 = clampFClassicFallback(tapY * scale256, 0.0f, 255.0f);

    int32_t s3vx0 = clampI32(roundHalfUp(static_cast<float>(clampedVx0) * scale256), 0, kInputSize256);
    int32_t s3vy0 = clampI32(roundHalfUp(static_cast<float>(clampedVy0) * scale256), 0, kInputSize256);
    int32_t s3vx1 = clampI32(roundHalfUp(static_cast<float>(clampedVx1) * scale256), s3vx0, kInputSize256);
    int32_t s3vy1 = clampI32(roundHalfUp(static_cast<float>(clampedVy1) * scale256), s3vy0, kInputSize256);
    if (s3vx1 <= s3vx0) {
        if (s3vx0 < kInputSize256) s3vx1 = s3vx0 + 1;
        else s3vx0 = kInputSize256 - 1;
    }
    if (s3vy1 <= s3vy0) {
        if (s3vy0 < kInputSize256) s3vy1 = s3vy0 + 1;
        else s3vy0 = kInputSize256 - 1;
    }

    *outVx0 = s3vx0;
    *outVy0 = s3vy0;
    *outVx1 = s3vx1;
    *outVy1 = s3vy1;
    return BUBBLE_STATUS_OK;
}

}  // extern "C"
