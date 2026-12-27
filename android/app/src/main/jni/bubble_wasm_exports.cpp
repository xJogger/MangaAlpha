/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// Zero-libc / zero-WASI / zero-Emscripten WebAssembly (wasm32 + SIMD128) export
// glue layer for MangaAlpha's single-source C++17 bubble detector & MicroUNet core.
//
// Compiled via `scripts/build-bubble-wasm.sh` into `web/reader/public/models/bubble_core.wasm`.
// NEVER listed in `android/app/src/main/jni/Android.mk` (keeps Android libmangaresample.so
// strictly at its 6 explicit .cpp sources). INVARIANT(§6.9, §6.10)

#if defined(__clang__)
#pragma clang fp contract(off)
#elif defined(__GNUC__)
#pragma GCC optimize("fp-contract=off")
#else
#pragma STDC FP_CONTRACT OFF
#endif

#include "bubble_detector_core.h"
#include "bubble_micro_unet_core.h"

#include <stddef.h>
#include <stdint.h>

#if defined(__wasm__)

#define MA_WASM_EXPORT(name) __attribute__((visibility("default"), export_name(name)))

// Linker-provided start of dynamic linear memory heap.
extern "C" unsigned char __heap_base;

namespace {

constexpr uint32_t kWasmPageSize = 65536u;
constexpr uint64_t kWasmMaxLinearBytes = 0x100000000ULL;
constexpr uint32_t kAllocAlign = 16u;
constexpr uint32_t kBlockMagic = 0x4D41424Du;  // "MABM"

struct alignas(16) HeapBlock {
    uint32_t size;      // payload bytes (multiple of 16)
    uint32_t flags;     // bit 0: 1=free, 0=allocated; upper 31 bits: magic tag
    HeapBlock* prev;
    HeapBlock* next;
};
static_assert(sizeof(HeapBlock) == 16u, "HeapBlock must be 16 bytes on wasm32");

HeapBlock* gHeapHead = nullptr;
HeapBlock* gHeapTail = nullptr;
uint64_t gHeapCursor = 0ULL;
uint64_t gHeapLimit = 0ULL;
uint32_t gHeapUsedBytes = 0u;

inline bool isBlockFree(const HeapBlock* b) noexcept {
    return (b->flags & 1u) != 0u;
}

inline void setBlockFree(HeapBlock* b, bool freeFlag) noexcept {
    b->flags = (kBlockMagic & ~1u) | (freeFlag ? 1u : 0u);
}

inline bool isValidBlock(const HeapBlock* b) noexcept {
    return b != nullptr && (b->flags & ~1u) == (kBlockMagic & ~1u);
}

inline uint32_t alignUp16(size_t n) noexcept {
    if (n == 0u) return kAllocAlign;
    const size_t mask = static_cast<size_t>(kAllocAlign - 1u);
    if (n > (static_cast<size_t>(0xFFFFFFFFu) - mask)) return 0u;
    return static_cast<uint32_t>((n + mask) & ~mask);
}

void ensureHeapInit() noexcept {
    if (gHeapCursor != 0ULL) return;
    const uint64_t base = static_cast<uint64_t>(reinterpret_cast<uintptr_t>(&__heap_base));
    gHeapCursor = (base + static_cast<uint64_t>(kAllocAlign - 1u)) & ~static_cast<uint64_t>(kAllocAlign - 1u);
    gHeapLimit = static_cast<uint64_t>(__builtin_wasm_memory_size(0)) * static_cast<uint64_t>(kWasmPageSize);
}

bool ensureHeapCapacity(uint64_t neededEnd) noexcept {
    ensureHeapInit();
    if (neededEnd > kWasmMaxLinearBytes) return false;
    if (neededEnd <= gHeapLimit) return true;
    const uint64_t deficit = neededEnd - gHeapLimit;
    const uint64_t addPages64 =
        (deficit + static_cast<uint64_t>(kWasmPageSize) - 1ULL) / static_cast<uint64_t>(kWasmPageSize);
    if (addPages64 > static_cast<uint64_t>(SIZE_MAX)) return false;
    const size_t prevPages = __builtin_wasm_memory_grow(0, static_cast<size_t>(addPages64));
    if (prevPages == static_cast<size_t>(-1)) {
        return false;
    }
    gHeapLimit = static_cast<uint64_t>(__builtin_wasm_memory_size(0)) * static_cast<uint64_t>(kWasmPageSize);
    return neededEnd <= gHeapLimit;
}

void* heapMalloc(size_t reqSize) noexcept {
    ensureHeapInit();
    const uint32_t size = alignUp16(reqSize);
    if (size == 0u) return nullptr;

    // First-fit search over free blocks with splitting when remainder >= 32 bytes.
    for (HeapBlock* cur = gHeapHead; cur != nullptr; cur = cur->next) {
        if (!isBlockFree(cur) || cur->size < size) continue;
        if (static_cast<uint64_t>(cur->size) >=
            static_cast<uint64_t>(size) + static_cast<uint64_t>(sizeof(HeapBlock)) + static_cast<uint64_t>(kAllocAlign)) {
            uint8_t* curPayload = reinterpret_cast<uint8_t*>(cur + 1);
            HeapBlock* split = reinterpret_cast<HeapBlock*>(curPayload + size);
            split->size = cur->size - size - static_cast<uint32_t>(sizeof(HeapBlock));
            setBlockFree(split, true);
            split->prev = cur;
            split->next = cur->next;
            if (cur->next) {
                cur->next->prev = split;
            } else {
                gHeapTail = split;
            }
            cur->next = split;
            cur->size = size;
        }
        setBlockFree(cur, false);
        gHeapUsedBytes += cur->size;
        return static_cast<void*>(cur + 1);
    }

    // Grow heap tail (reuse trailing free block if present).
    if (gHeapTail != nullptr && isBlockFree(gHeapTail)) {
        const uint32_t extra = size - gHeapTail->size;
        const uint64_t newEnd = gHeapCursor + static_cast<uint64_t>(extra);
        if (newEnd > kWasmMaxLinearBytes || !ensureHeapCapacity(newEnd)) {
            return nullptr;
        }
        gHeapCursor = newEnd;
        gHeapTail->size = size;
        setBlockFree(gHeapTail, false);
        gHeapUsedBytes += gHeapTail->size;
        return static_cast<void*>(gHeapTail + 1);
    }

    const uint64_t totalNeeded = static_cast<uint64_t>(sizeof(HeapBlock)) + static_cast<uint64_t>(size);
    const uint64_t newEnd = gHeapCursor + totalNeeded;
    if (newEnd > kWasmMaxLinearBytes || !ensureHeapCapacity(newEnd)) {
        return nullptr;
    }
    HeapBlock* blk = reinterpret_cast<HeapBlock*>(static_cast<uintptr_t>(gHeapCursor));
    gHeapCursor = newEnd;
    blk->size = size;
    setBlockFree(blk, false);
    blk->prev = gHeapTail;
    blk->next = nullptr;
    if (gHeapTail) {
        gHeapTail->next = blk;
    } else {
        gHeapHead = blk;
    }
    gHeapTail = blk;
    gHeapUsedBytes += blk->size;
    return static_cast<void*>(blk + 1);
}

void heapFree(void* ptr) noexcept {
    if (!ptr) return;
    HeapBlock* blk = reinterpret_cast<HeapBlock*>(ptr) - 1;
    if (!isValidBlock(blk) || isBlockFree(blk)) return;
    if (gHeapUsedBytes >= blk->size) {
        gHeapUsedBytes -= blk->size;
    } else {
        gHeapUsedBytes = 0u;
    }
    setBlockFree(blk, true);

    // Coalesce with next physical block if free.
    if (blk->next && isBlockFree(blk->next)) {
        HeapBlock* nxt = blk->next;
        blk->size += static_cast<uint32_t>(sizeof(HeapBlock)) + nxt->size;
        blk->next = nxt->next;
        if (nxt->next) {
            nxt->next->prev = blk;
        } else {
            gHeapTail = blk;
        }
    }
    // Coalesce with previous physical block if free.
    if (blk->prev && isBlockFree(blk->prev)) {
        HeapBlock* prv = blk->prev;
        prv->size += static_cast<uint32_t>(sizeof(HeapBlock)) + blk->size;
        prv->next = blk->next;
        if (blk->next) {
            blk->next->prev = prv;
        } else {
            gHeapTail = prv;
        }
    }
}

BubbleMicroUNetModelC gWasmModel{};
BubbleMicroUNetArenaC gWasmArena{};

constexpr int32_t kWasmMaxGuidedDim = 4096;
constexpr uint64_t kWasmMaxGuidedPixels = 4194304ULL;
constexpr int32_t kWasmMaxRgbaWidth = INT32_MAX / 4;

inline int32_t clampI64ToI32W(int64_t v, int32_t lo, int32_t hi) noexcept {
    const int64_t lo64 = static_cast<int64_t>(lo);
    const int64_t hi64 = static_cast<int64_t>(hi);
    if (v < lo64) return lo;
    if (v > hi64) return hi;
    return static_cast<int32_t>(v);
}

inline bool isSupportedGridSizeW(int32_t size) noexcept {
    return size == 256 || size == 320 || size == 384;
}

inline bool validateLinearRangeW(const void* ptr, uint64_t elemCount, uint64_t elemBytes) noexcept {
    if (!ptr) return false;
    if (elemCount == 0ULL || elemBytes == 0ULL) return true;
    if (elemCount > static_cast<uint64_t>(SIZE_MAX) / elemBytes) return false;
    const uint64_t totalBytes = elemCount * elemBytes;
    const uint64_t memBytes =
        static_cast<uint64_t>(__builtin_wasm_memory_size(0)) * static_cast<uint64_t>(kWasmPageSize);
    const uint64_t addr = static_cast<uint64_t>(reinterpret_cast<uintptr_t>(ptr));
    return addr < memBytes && totalBytes <= (memBytes - addr);
}

inline bool validateRgbaSurfaceW(
    const uint8_t* ptr,
    int32_t w,
    int32_t h,
    int32_t stride) noexcept {
    if (!ptr || w <= 0 || h <= 0 || w > kWasmMaxRgbaWidth) return false;
    const uint64_t minRowBytes = static_cast<uint64_t>(w) * 4ULL;
    if (stride <= 0 || static_cast<uint64_t>(stride) < minRowBytes) return false;
    const uint64_t lastRowOff = static_cast<uint64_t>(h - 1) * static_cast<uint64_t>(stride);
    if (lastRowOff > static_cast<uint64_t>(SIZE_MAX) - minRowBytes) return false;
    const uint64_t totalBytes = lastRowOff + minRowBytes;
    const uint64_t memBytes =
        static_cast<uint64_t>(__builtin_wasm_memory_size(0)) * static_cast<uint64_t>(kWasmPageSize);
    const uint64_t addr = static_cast<uint64_t>(reinterpret_cast<uintptr_t>(ptr));
    return addr < memBytes && totalBytes <= (memBytes - addr);
}

inline uint8_t compositeStraightOverWhiteU8(uint8_t c, uint8_t a) noexcept {
    if (a == 255u) return c;
    if (a == 0u) return 255u;
    const uint32_t invA = 255u - static_cast<uint32_t>(a);
    return static_cast<uint8_t>(
        (static_cast<uint32_t>(c) * static_cast<uint32_t>(a) + 255u * invA + 127u) / 255u);
}

inline uint8_t compositeOverChannelU8(uint8_t fgPremul, uint8_t fgAlpha, uint8_t bgPremul) noexcept {
    if (fgAlpha == 255u) return fgPremul;
    if (fgAlpha == 0u) return bgPremul;
    const uint32_t invA = 255u - static_cast<uint32_t>(fgAlpha);
    const uint32_t blended = static_cast<uint32_t>(fgPremul) + ((static_cast<uint32_t>(bgPremul) * invA + 127u) / 255u);
    return blended > 255u ? 255u : static_cast<uint8_t>(blended);
}

static bool hasTranslucentPixelW(
    const uint8_t* rgba,
    int32_t w,
    int32_t h,
    int32_t stride) noexcept {
    for (int32_t y = 0; y < h; ++y) {
        const uint8_t* row = rgba + static_cast<size_t>(y) * static_cast<size_t>(stride);
        for (int32_t x = 0; x < w; ++x) {
            if (row[static_cast<size_t>(x) * 4u + 3u] != 255u) {
                return true;
            }
        }
    }
    return false;
}

// Adapts HTML5 ImageData Straight RGBA to opaque white-composited RGBA for C++17 core.
// Fast-path: zero-copy / zero-alloc passthrough when all pixels have alpha == 255.
struct WasmOpaqueRgbaView {
    const uint8_t* ptr = nullptr;
    int32_t stride = 0;
    uint8_t* owned = nullptr;

    WasmOpaqueRgbaView() noexcept = default;
    ~WasmOpaqueRgbaView() noexcept {
        if (owned) {
            heapFree(owned);
            owned = nullptr;
        }
    }

    WasmOpaqueRgbaView(const WasmOpaqueRgbaView&) = delete;
    WasmOpaqueRgbaView& operator=(const WasmOpaqueRgbaView&) = delete;

    BubbleStatusC init(const uint8_t* srcPtr, int32_t w, int32_t h, int32_t srcStride) noexcept {
        if (!hasTranslucentPixelW(srcPtr, w, h, srcStride)) {
            ptr = srcPtr;
            stride = srcStride;
            return BUBBLE_STATUS_OK;
        }
        const uint64_t rowBytes64 = static_cast<uint64_t>(w) * 4ULL;
        const uint64_t totalBytes64 = rowBytes64 * static_cast<uint64_t>(h);
        if (rowBytes64 > static_cast<uint64_t>(INT32_MAX) ||
            totalBytes64 > static_cast<uint64_t>(SIZE_MAX)) {
            return BUBBLE_STATUS_OOM;
        }
        uint8_t* dst = static_cast<uint8_t*>(heapMalloc(static_cast<size_t>(totalBytes64)));
        if (!dst) {
            return BUBBLE_STATUS_OOM;
        }
        const size_t dstRowBytes = static_cast<size_t>(rowBytes64);
        for (int32_t y = 0; y < h; ++y) {
            const uint8_t* sRow = srcPtr + static_cast<size_t>(y) * static_cast<size_t>(srcStride);
            uint8_t* dRow = dst + static_cast<size_t>(y) * dstRowBytes;
            for (int32_t x = 0; x < w; ++x) {
                const size_t o = static_cast<size_t>(x) * 4u;
                const uint8_t a = sRow[o + 3u];
                if (a == 255u) {
                    dRow[o + 0u] = sRow[o + 0u];
                    dRow[o + 1u] = sRow[o + 1u];
                    dRow[o + 2u] = sRow[o + 2u];
                    dRow[o + 3u] = 255u;
                } else if (a == 0u) {
                    dRow[o + 0u] = 255u;
                    dRow[o + 1u] = 255u;
                    dRow[o + 2u] = 255u;
                    dRow[o + 3u] = 255u;
                } else {
                    dRow[o + 0u] = compositeStraightOverWhiteU8(sRow[o + 0u], a);
                    dRow[o + 1u] = compositeStraightOverWhiteU8(sRow[o + 1u], a);
                    dRow[o + 2u] = compositeStraightOverWhiteU8(sRow[o + 2u], a);
                    dRow[o + 3u] = 255u;
                }
            }
        }
        owned = dst;
        ptr = dst;
        stride = static_cast<int32_t>(dstRowBytes);
        return BUBBLE_STATUS_OK;
    }
};

}  // namespace

// -----------------------------------------------------------------------------
// Freestanding libc / libm symbols required by bubble_*_core.cpp
// -----------------------------------------------------------------------------

extern "C" {

__attribute__((used)) void* malloc(size_t size) {
    return heapMalloc(size);
}

__attribute__((used)) void free(void* ptr) {
    heapFree(ptr);
}

__attribute__((used)) void* memset(void* dst, int c, size_t n) {
    uint8_t* d = static_cast<uint8_t*>(dst);
    const uint8_t v = static_cast<uint8_t>(c);
    for (size_t i = 0u; i < n; ++i) {
        d[i] = v;
    }
    return dst;
}

__attribute__((used)) void* memcpy(void* dst, const void* src, size_t n) {
    uint8_t* d = static_cast<uint8_t*>(dst);
    const uint8_t* s = static_cast<const uint8_t*>(src);
    for (size_t i = 0u; i < n; ++i) {
        d[i] = s[i];
    }
    return dst;
}

__attribute__((used)) void* memmove(void* dst, const void* src, size_t n) {
    uint8_t* d = static_cast<uint8_t*>(dst);
    const uint8_t* s = static_cast<const uint8_t*>(src);
    if (d == s || n == 0u) return dst;
    if (d < s) {
        for (size_t i = 0u; i < n; ++i) d[i] = s[i];
    } else {
        for (size_t i = n; i > 0u; --i) d[i - 1u] = s[i - 1u];
    }
    return dst;
}

__attribute__((used)) void* calloc(size_t count, size_t size) {
    if (count != 0u && size > (SIZE_MAX / count)) return nullptr;
    const size_t total = count * size;
    void* ptr = heapMalloc(total);
    if (ptr) {
        memset(ptr, 0, total);
    }
    return ptr;
}

__attribute__((used)) void* realloc(void* ptr, size_t size) {
    if (!ptr) return heapMalloc(size);
    if (size == 0u) {
        heapFree(ptr);
        return nullptr;
    }
    HeapBlock* blk = reinterpret_cast<HeapBlock*>(ptr) - 1;
    if (!isValidBlock(blk) || isBlockFree(blk)) return nullptr;
    const uint32_t aligned = alignUp16(size);
    if (aligned == 0u) return nullptr;
    if (blk->size >= aligned) {
        return ptr;
    }
    // Expand in place into an adjacent free block if large enough.
    if (blk->next && isBlockFree(blk->next)) {
        const uint64_t combined64 = static_cast<uint64_t>(blk->size) +
            static_cast<uint64_t>(sizeof(HeapBlock)) + static_cast<uint64_t>(blk->next->size);
        if (combined64 <= 0xFFFFFFFFULL && combined64 >= static_cast<uint64_t>(aligned)) {
            const uint32_t combined = static_cast<uint32_t>(combined64);
            HeapBlock* nxt = blk->next;
            gHeapUsedBytes += (combined - blk->size);
            blk->size = combined;
            blk->next = nxt->next;
            if (nxt->next) {
                nxt->next->prev = blk;
            } else {
                gHeapTail = blk;
            }
            return ptr;
        }
    }
    void* fresh = heapMalloc(aligned);
    if (!fresh) return nullptr;
    memcpy(fresh, ptr, blk->size);
    heapFree(ptr);
    return fresh;
}

// High-precision single-precision expf via f64 Cody-Waite range reduction + degree-10 Horner
// (<= 1 ULP vs glibc/musl/Android libm across the entire IEEE-754 binary32 domain).
__attribute__((used)) float expf(float x) {
    if (x != x) return x;  // NaN
    if (x <= -104.0f) return 0.0f;
    if (x >= 88.722839f) {
        const uint32_t infBits = 0x7F800000u;
        float infVal = 0.0f;
        memcpy(&infVal, &infBits, sizeof(infVal));
        return infVal;
    }

    constexpr double kInvLn2 = 1.44269504088896340735992468100189214;
    constexpr double kLn2Hi = 6.93147180369123816490e-01;  // 0x3FE62E42FEE00000
    constexpr double kLn2Lo = 1.90821492927058770002e-10;  // 0x3DEA39EF35793C76
    const double xd = static_cast<double>(x);
    const double kd = __builtin_floor(xd * kInvLn2 + 0.5);
    const int32_t k = static_cast<int32_t>(kd);
    const double r = (xd - kd * kLn2Hi) - kd * kLn2Lo;

    // Degree-10 Taylor polynomial on |r| <= ln(2)/2 ≈ 0.3466 (error < 1e-12 in f64).
    double p = 1.0 / 3628800.0;
    p = p * r + 1.0 / 362880.0;
    p = p * r + 1.0 / 40320.0;
    p = p * r + 1.0 / 5040.0;
    p = p * r + 1.0 / 720.0;
    p = p * r + 1.0 / 120.0;
    p = p * r + 1.0 / 24.0;
    p = p * r + 1.0 / 6.0;
    p = p * r + 0.5;
    p = p * r + 1.0;
    p = p * r + 1.0;

    // Scale by exact power of two 2^k in f64 (handles float32 subnormals automatically).
    const uint64_t scaleBits = static_cast<uint64_t>(static_cast<int64_t>(k) + 1023LL) << 52;
    double scale = 1.0;
    memcpy(&scale, &scaleBits, sizeof(scale));
    return static_cast<float>(p * scale);
}

// High-precision double natural log via IEEE-754 f64 exponent extraction + atanh series.
__attribute__((used)) double log(double x) {
    if (!(x > 0.0)) {
        if (x == 0.0) {
            const uint64_t negInf = 0xFFF0000000000000ULL;
            double v = 0.0;
            memcpy(&v, &negInf, sizeof(v));
            return v;
        }
        const uint64_t nanBits = 0x7FF8000000000000ULL;
        double v = 0.0;
        memcpy(&v, &nanBits, sizeof(v));
        return v;
    }
    if (!__builtin_isfinite(x)) return x;

    uint64_t bits = 0u;
    memcpy(&bits, &x, sizeof(bits));
    int32_t exp = static_cast<int32_t>((bits >> 52) & 0x7FFu) - 1023;
    if (exp == -1023) {
        // Normalize subnormal double.
        x *= 4503599627370496.0;  // 2^52
        memcpy(&bits, &x, sizeof(bits));
        exp = static_cast<int32_t>((bits >> 52) & 0x7FFu) - 1023 - 52;
    }
    bits = (bits & 0x000FFFFFFFFFFFFFULL) | 0x3FF0000000000000ULL;
    double m = 1.0;
    memcpy(&m, &bits, sizeof(m));
    if (m > 1.4142135623730950488) {
        m *= 0.5;
        ++exp;
    }

    const double t = (m - 1.0) / (m + 1.0);
    const double t2 = t * t;
    double poly = 1.0 / 15.0;
    poly = poly * t2 + 1.0 / 13.0;
    poly = poly * t2 + 1.0 / 11.0;
    poly = poly * t2 + 1.0 / 9.0;
    poly = poly * t2 + 1.0 / 7.0;
    poly = poly * t2 + 1.0 / 5.0;
    poly = poly * t2 + 1.0 / 3.0;
    poly = poly * t2 + 1.0;

    constexpr double kLn2 = 0.693147180559945309417232121458176568;
    return 2.0 * t * poly + static_cast<double>(exp) * kLn2;
}

__attribute__((used)) float hypotf(float x, float y) {
    const double dx = static_cast<double>(x);
    const double dy = static_cast<double>(y);
    return static_cast<float>(__builtin_sqrt(dx * dx + dy * dy));
}

// -----------------------------------------------------------------------------
// Stable WebAssembly C ABI Exports for Web BubbleCoreWasm.ts & Node tests
// -----------------------------------------------------------------------------

MA_WASM_EXPORT("ma_wasm_abi_version")
uint32_t ma_wasm_abi_version(void) {
    return 2u;
}

MA_WASM_EXPORT("ma_wasm_malloc")
void* ma_wasm_malloc(uint32_t size) {
    return heapMalloc(static_cast<size_t>(size));
}

MA_WASM_EXPORT("ma_wasm_free")
void ma_wasm_free(void* ptr) {
    heapFree(ptr);
}

MA_WASM_EXPORT("ma_wasm_heap_used_bytes")
uint32_t ma_wasm_heap_used_bytes(void) {
    return gHeapUsedBytes;
}

MA_WASM_EXPORT("ma_detect_bubbles_rgba")
int32_t ma_detect_bubbles_rgba(
    const uint8_t* rgbaPtr,
    int32_t w,
    int32_t h,
    int32_t stride,
    int32_t maxOut,
    float* outRectsPtr,
    int32_t* outCountPtr) {
    const bool hasOutCount = validateLinearRangeW(outCountPtr, 1ULL, sizeof(int32_t));
    if (hasOutCount) *outCountPtr = 0;
    if (!hasOutCount || !validateRgbaSurfaceW(rgbaPtr, w, h, stride) || maxOut <= 0) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    const int32_t cap = maxOut > 256 ? 256 : maxOut;
    if (!validateLinearRangeW(outRectsPtr, static_cast<uint64_t>(cap) * 6ULL, sizeof(float))) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }

    WasmOpaqueRgbaView rgbaView;
    const BubbleStatusC viewSt = rgbaView.init(rgbaPtr, w, h, stride);
    if (viewSt != BUBBLE_STATUS_OK) {
        return static_cast<int32_t>(viewSt);
    }

    BubbleCandidateC* cands = static_cast<BubbleCandidateC*>(heapMalloc(static_cast<size_t>(cap) * sizeof(BubbleCandidateC)));
    if (!cands) {
        return static_cast<int32_t>(BUBBLE_STATUS_OOM);
    }

    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    cfg.maxCandidates = cap;

    int32_t outCount = 0;
    const BubbleStatusC st = detectBubblesRgba(
        rgbaView.ptr, w, h, rgbaView.stride,
        static_cast<float>(w), static_cast<float>(h),
        &cfg, cands, cap, &outCount, nullptr, nullptr);

    if (st == BUBBLE_STATUS_OK) {
        for (int32_t i = 0; i < outCount; ++i) {
            const int32_t base = i * 6;
            outRectsPtr[base + 0] = cands[i].x;
            outRectsPtr[base + 1] = cands[i].y;
            outRectsPtr[base + 2] = cands[i].w;
            outRectsPtr[base + 3] = cands[i].h;
            outRectsPtr[base + 4] = cands[i].score;
            outRectsPtr[base + 5] = static_cast<float>(cands[i].kind);
        }
        *outCountPtr = outCount;
    } else {
        *outCountPtr = 0;
    }
    heapFree(cands);
    return static_cast<int32_t>(st);
}

static int32_t detectBubblesRgbaExImpl(
    const uint8_t* rgbaPtr,
    int32_t w,
    int32_t h,
    int32_t stride,
    float logicalW,
    float logicalH,
    int32_t maxWorkingSide,
    int32_t readingDirection,
    uint32_t allowSilent,
    uint32_t invertLuma,
    uint32_t enableBanding,
    int32_t roiX,
    int32_t roiY,
    int32_t roiW,
    int32_t roiH,
    float scoreThreshold,
    float refPageArea,
    int32_t physEdgeMask,
    int32_t maxOut,
    float* outRects6Ptr,
    int32_t* outCountPtr) {
    const bool hasOutCount = validateLinearRangeW(outCountPtr, 1ULL, sizeof(int32_t));
    if (hasOutCount) *outCountPtr = 0;
    if (!hasOutCount || !validateRgbaSurfaceW(rgbaPtr, w, h, stride) ||
        maxOut <= 0 || roiW < 0 || roiH < 0) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    const int32_t cap = maxOut > 256 ? 256 : maxOut;
    if (!validateLinearRangeW(outRects6Ptr, static_cast<uint64_t>(cap) * 6ULL, sizeof(float))) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }

    WasmOpaqueRgbaView rgbaView;
    const BubbleStatusC viewSt = rgbaView.init(rgbaPtr, w, h, stride);
    if (viewSt != BUBBLE_STATUS_OK) {
        return static_cast<int32_t>(viewSt);
    }

    BubbleCandidateC* cands = static_cast<BubbleCandidateC*>(heapMalloc(static_cast<size_t>(cap) * sizeof(BubbleCandidateC)));
    if (!cands) {
        return static_cast<int32_t>(BUBBLE_STATUS_OOM);
    }

    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    cfg.maxWorkingSide = maxWorkingSide;
    cfg.maxCandidates = cap;
    cfg.scoreThreshold = scoreThreshold;
    cfg.readingDirection = static_cast<uint8_t>(readingDirection & 0xFF);
    cfg.allowSilent = allowSilent ? 1u : 0u;
    cfg.invertLuma = invertLuma ? 1u : 0u;
    cfg.enableBanding = enableBanding ? 1u : 0u;
    cfg.roiX = roiX;
    cfg.roiY = roiY;
    cfg.roiW = roiW;
    cfg.roiH = roiH;
    if (__builtin_isfinite(refPageArea) && refPageArea > 0.0f) {
        cfg.refPageArea = refPageArea;
    }
    if (physEdgeMask >= 0) {
        cfg.hasPhysEdgeMask = 1u;
        cfg.physEdgeMask = static_cast<uint8_t>(physEdgeMask & 0x0F);
    }

    int32_t outCount = 0;
    const BubbleStatusC st = detectBubblesRgba(
        rgbaView.ptr, w, h, rgbaView.stride, logicalW, logicalH,
        &cfg, cands, cap, &outCount, nullptr, nullptr);

    if (st == BUBBLE_STATUS_OK) {
        for (int32_t i = 0; i < outCount; ++i) {
            const int32_t base = i * 6;
            outRects6Ptr[base + 0] = cands[i].x;
            outRects6Ptr[base + 1] = cands[i].y;
            outRects6Ptr[base + 2] = cands[i].w;
            outRects6Ptr[base + 3] = cands[i].h;
            outRects6Ptr[base + 4] = cands[i].score;
            outRects6Ptr[base + 5] = static_cast<float>(cands[i].kind);
        }
        *outCountPtr = outCount;
    } else {
        *outCountPtr = 0;
    }
    heapFree(cands);
    return static_cast<int32_t>(st);
}

MA_WASM_EXPORT("ma_detect_bubbles_rgba_ex")
int32_t ma_detect_bubbles_rgba_ex(
    const uint8_t* rgbaPtr,
    int32_t w,
    int32_t h,
    int32_t stride,
    float logicalW,
    float logicalH,
    int32_t maxWorkingSide,
    int32_t readingDirection,
    uint32_t allowSilent,
    uint32_t invertLuma,
    uint32_t enableBanding,
    int32_t roiX,
    int32_t roiY,
    int32_t roiW,
    int32_t roiH,
    float scoreThreshold,
    int32_t maxOut,
    float* outRects6Ptr,
    int32_t* outCountPtr) {
    return detectBubblesRgbaExImpl(
        rgbaPtr, w, h, stride, logicalW, logicalH, maxWorkingSide,
        readingDirection, allowSilent, invertLuma, enableBanding,
        roiX, roiY, roiW, roiH, scoreThreshold,
        0.0f, -1, maxOut, outRects6Ptr, outCountPtr);
}

MA_WASM_EXPORT("ma_detect_bubbles_rgba_with_context")
int32_t ma_detect_bubbles_rgba_with_context(
    const uint8_t* rgbaPtr,
    int32_t w,
    int32_t h,
    int32_t stride,
    float logicalW,
    float logicalH,
    int32_t maxWorkingSide,
    int32_t readingDirection,
    uint32_t allowSilent,
    uint32_t invertLuma,
    uint32_t enableBanding,
    int32_t roiX,
    int32_t roiY,
    int32_t roiW,
    int32_t roiH,
    float scoreThreshold,
    float refPageArea,
    int32_t physEdgeMask,
    int32_t maxOut,
    float* outRects6Ptr,
    int32_t* outCountPtr) {
    return detectBubblesRgbaExImpl(
        rgbaPtr, w, h, stride, logicalW, logicalH, maxWorkingSide,
        readingDirection, allowSilent, invertLuma, enableBanding,
        roiX, roiY, roiW, roiH, scoreThreshold,
        refPageArea, physEdgeMask, maxOut, outRects6Ptr, outCountPtr);
}

static int32_t detectLocalSeedRgbaImpl(
    const uint8_t* rgbaPtr,
    int32_t w,
    int32_t h,
    int32_t stride,
    float tapX,
    float tapY,
    float scoreThreshold,
    uint32_t allowSilent,
    uint32_t invertLuma,
    float refPageArea,
    int32_t physEdgeMask,
    float* outRect5Ptr) {
    if (!validateRgbaSurfaceW(rgbaPtr, w, h, stride) ||
        !validateLinearRangeW(outRect5Ptr, 5ULL, sizeof(float)) ||
        !__builtin_isfinite(tapX) || !__builtin_isfinite(tapY)) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }

    WasmOpaqueRgbaView rgbaView;
    const BubbleStatusC viewSt = rgbaView.init(rgbaPtr, w, h, stride);
    if (viewSt != BUBBLE_STATUS_OK) {
        return static_cast<int32_t>(viewSt);
    }

    BubbleLocalConfigC cfg = bubbleLocalConfigDefault();
    if (__builtin_isfinite(scoreThreshold) && scoreThreshold > 0.0f) {
        cfg.scoreThreshold = scoreThreshold;
    }
    cfg.allowSilent = allowSilent ? 1u : 0u;
    cfg.invertLuma = invertLuma ? 1u : 0u;
    if (__builtin_isfinite(refPageArea) && refPageArea > 0.0f) {
        cfg.refPageArea = refPageArea;
    }
    if (physEdgeMask >= 0) {
        cfg.hasPhysEdgeMask = 1u;
        cfg.physEdgeMask = static_cast<uint8_t>(physEdgeMask & 0x0F);
    }
    BubbleCandidateC cand{};
    const BubbleStatusC st = detectLocalBubbleRgba(
        rgbaView.ptr, w, h, rgbaView.stride,
        static_cast<float>(w), static_cast<float>(h),
        tapX, tapY, &cfg, &cand, nullptr, nullptr);
    if (st == BUBBLE_STATUS_OK) {
        outRect5Ptr[0] = cand.x;
        outRect5Ptr[1] = cand.y;
        outRect5Ptr[2] = cand.w;
        outRect5Ptr[3] = cand.h;
        outRect5Ptr[4] = cand.score;
    }
    return static_cast<int32_t>(st);
}

MA_WASM_EXPORT("ma_detect_local_seed_rgba")
int32_t ma_detect_local_seed_rgba(
    const uint8_t* rgbaPtr,
    int32_t w,
    int32_t h,
    int32_t stride,
    float tapX,
    float tapY,
    float* outRect5Ptr) {
    return detectLocalSeedRgbaImpl(
        rgbaPtr, w, h, stride, tapX, tapY,
        0.0f, 0u, 0u, 0.0f, -1, outRect5Ptr);
}

MA_WASM_EXPORT("ma_detect_local_seed_rgba_ex")
int32_t ma_detect_local_seed_rgba_ex(
    const uint8_t* rgbaPtr,
    int32_t w,
    int32_t h,
    int32_t stride,
    float tapX,
    float tapY,
    float scoreThreshold,
    uint32_t allowSilent,
    uint32_t invertLuma,
    float refPageArea,
    int32_t physEdgeMask,
    float* outRect5Ptr) {
    return detectLocalSeedRgbaImpl(
        rgbaPtr, w, h, stride, tapX, tapY,
        scoreThreshold, allowSilent, invertLuma, refPageArea, physEdgeMask, outRect5Ptr);
}

MA_WASM_EXPORT("ma_unet_model_load")
int32_t ma_unet_model_load(const uint8_t* dataPtr, uint32_t sizeBytes) {
    bubbleMicroUNetArenaFree(&gWasmArena);
    if (sizeBytes < BUBBLE_MABM_HEADER_BYTES ||
        !validateLinearRangeW(dataPtr, static_cast<uint64_t>(sizeBytes), 1ULL)) {
        bubbleMicroUNetModelFree(&gWasmModel);
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    return static_cast<int32_t>(bubbleMicroUNetModelLoad(&gWasmModel, dataPtr, static_cast<size_t>(sizeBytes)));
}

MA_WASM_EXPORT("ma_unet_model_free")
void ma_unet_model_free(void) {
    bubbleMicroUNetArenaFree(&gWasmArena);
    bubbleMicroUNetModelFree(&gWasmModel);
}

MA_WASM_EXPORT("ma_unet_model_input_size")
uint32_t ma_unet_model_input_size(void) {
    return gWasmModel.loaded ? gWasmModel.inputSize : 0u;
}

MA_WASM_EXPORT("ma_unet_model_out_channels")
uint32_t ma_unet_model_out_channels(void) {
    return gWasmModel.loaded ? static_cast<uint32_t>(gWasmModel.outChannels) : 0u;
}

MA_WASM_EXPORT("ma_unet_model_in_channels")
uint32_t ma_unet_model_in_channels(void) {
    return gWasmModel.loaded ? static_cast<uint32_t>(gWasmModel.inChannels) : 0u;
}

MA_WASM_EXPORT("ma_unet_model_arch_id")
uint32_t ma_unet_model_arch_id(void) {
    return gWasmModel.loaded ? gWasmModel.archId : 0u;
}

MA_WASM_EXPORT("ma_unet_arena_free")
void ma_unet_arena_free(void) {
    bubbleMicroUNetArenaFree(&gWasmArena);
}

MA_WASM_EXPORT("ma_unet_build_input_rgba")
int32_t ma_unet_build_input_rgba(
    const uint8_t* rgbaPtr,
    int32_t stride,
    int32_t size,
    float tapX,
    float tapY,
    uint32_t invertLuma,
    float* outInputPtr) {
    if (!isSupportedGridSizeW(size) ||
        !validateRgbaSurfaceW(rgbaPtr, size, size, stride) ||
        !validateLinearRangeW(
            outInputPtr,
            4ULL * static_cast<uint64_t>(size) * static_cast<uint64_t>(size),
            sizeof(float))) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }

    WasmOpaqueRgbaView rgbaView;
    const BubbleStatusC viewSt = rgbaView.init(rgbaPtr, size, size, stride);
    if (viewSt != BUBBLE_STATUS_OK) {
        return static_cast<int32_t>(viewSt);
    }

    return static_cast<int32_t>(bubbleBuildMicroUNetInputRgba(
        rgbaView.ptr, rgbaView.stride, size, tapX, tapY, invertLuma ? 1u : 0u, outInputPtr));
}

MA_WASM_EXPORT("ma_unet_build_input_rgba_v4")
int32_t ma_unet_build_input_rgba_v4(
    const uint8_t* rgbaPtr,
    int32_t strideBytes,
    int32_t size,
    int32_t inChannels,
    float tapX,
    float tapY,
    uint32_t invertLuma,
    float* outInputPtr) {
    if (!isSupportedGridSizeW(size) ||
        (inChannels != 4 && inChannels != 5) ||
        !validateRgbaSurfaceW(rgbaPtr, size, size, strideBytes) ||
        !validateLinearRangeW(
            outInputPtr,
            static_cast<uint64_t>(inChannels) * static_cast<uint64_t>(size) * static_cast<uint64_t>(size),
            sizeof(float))) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }

    WasmOpaqueRgbaView rgbaView;
    const BubbleStatusC viewSt = rgbaView.init(rgbaPtr, size, size, strideBytes);
    if (viewSt != BUBBLE_STATUS_OK) {
        return static_cast<int32_t>(viewSt);
    }

    return static_cast<int32_t>(bubbleBuildMicroUNetInputRgbaV4(
        rgbaView.ptr, rgbaView.stride, size, inChannels, tapX, tapY, invertLuma ? 1u : 0u, outInputPtr));
}

MA_WASM_EXPORT("ma_compute_corner_safe_geodesic_ch4")
int32_t ma_compute_corner_safe_geodesic_ch4(
    const uint8_t* lumaPtr,
    uint32_t size,
    int32_t tapX,
    int32_t tapY,
    float* outCh4Ptr) {
    if (size == 0u || size > 1024u) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    const uint64_t planeN = static_cast<uint64_t>(size) * static_cast<uint64_t>(size);
    if (!validateLinearRangeW(lumaPtr, planeN, 1ULL) ||
        !validateLinearRangeW(outCh4Ptr, planeN, sizeof(float))) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    uint8_t* dilBuf = static_cast<uint8_t*>(heapMalloc(static_cast<size_t>(planeN)));
    uint8_t* closedDark = static_cast<uint8_t*>(heapMalloc(static_cast<size_t>(planeN)));
    if (!dilBuf || !closedDark) {
        heapFree(dilBuf);
        heapFree(closedDark);
        return static_cast<int32_t>(BUBBLE_STATUS_OOM);
    }
    bubbleComputeCornerSafeGeodesicCh4(lumaPtr, dilBuf, closedDark, outCh4Ptr, size, tapX, tapY);
    heapFree(dilBuf);
    heapFree(closedDark);
    return static_cast<int32_t>(BUBBLE_STATUS_OK);
}

MA_WASM_EXPORT("ma_unet_forward_dual")
int32_t ma_unet_forward_dual(
    const float* inputPtr,
    float* outStickerPtr,
    float* outRimPtr) {
    if (!gWasmModel.loaded ||
        !isSupportedGridSizeW(static_cast<int32_t>(gWasmModel.inputSize)) ||
        (gWasmModel.inChannels != 0u && gWasmModel.inChannels != 4u)) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    const uint64_t planeN =
        static_cast<uint64_t>(gWasmModel.inputSize) * static_cast<uint64_t>(gWasmModel.inputSize);
    if (!validateLinearRangeW(inputPtr, 4ULL * planeN, sizeof(float)) ||
        !validateLinearRangeW(outStickerPtr, planeN, sizeof(float)) ||
        (outRimPtr != nullptr && !validateLinearRangeW(outRimPtr, planeN, sizeof(float)))) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    return static_cast<int32_t>(bubbleMicroUNetForwardDual(
        &gWasmModel, &gWasmArena, inputPtr, outStickerPtr, outRimPtr,
        nullptr, nullptr, nullptr, 0));
}

MA_WASM_EXPORT("ma_unet_forward_v4")
int32_t ma_unet_forward_v4(
    const float* inPtr,
    float* outStickerPtr,
    float* outRimPtr,
    float* outNeckPtr) {
    if (!gWasmModel.loaded || !isSupportedGridSizeW(static_cast<int32_t>(gWasmModel.inputSize))) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    const uint64_t inCh = (gWasmModel.inChannels == 0u) ? 4ULL : static_cast<uint64_t>(gWasmModel.inChannels);
    if (inCh != 4ULL && inCh != 5ULL) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    const uint64_t planeN =
        static_cast<uint64_t>(gWasmModel.inputSize) * static_cast<uint64_t>(gWasmModel.inputSize);
    if (!validateLinearRangeW(inPtr, inCh * planeN, sizeof(float)) ||
        !validateLinearRangeW(outStickerPtr, planeN, sizeof(float)) ||
        (outRimPtr != nullptr && !validateLinearRangeW(outRimPtr, planeN, sizeof(float))) ||
        (outNeckPtr != nullptr && !validateLinearRangeW(outNeckPtr, planeN, sizeof(float)))) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    return static_cast<int32_t>(bubbleMicroUNetForwardV4(
        &gWasmModel, &gWasmArena, inPtr, outStickerPtr, outRimPtr, outNeckPtr,
        nullptr, nullptr, nullptr, 0));
}

MA_WASM_EXPORT("ma_unet_extract_bounds_clipped")
int32_t ma_unet_extract_bounds_clipped(
    const float* probStickerPtr,
    const float* probRimPtr,
    const uint8_t* rgbaPtr,
    int32_t stride,
    int32_t size,
    float tapX,
    float tapY,
    int32_t validW,
    int32_t validH,
    float* outCleanedProbPtr,
    float* outCleanedRimPtr,
    int32_t* outBounds6Ptr) {
    const bool hasOutBounds = validateLinearRangeW(outBounds6Ptr, 6ULL, sizeof(int32_t));
    if (hasOutBounds) {
        for (int i = 0; i < 6; ++i) outBounds6Ptr[i] = 0;
    }
    if (!hasOutBounds || !isSupportedGridSizeW(size)) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    const uint64_t planeN = static_cast<uint64_t>(size) * static_cast<uint64_t>(size);
    if (!validateLinearRangeW(probStickerPtr, planeN, sizeof(float)) ||
        (probRimPtr != nullptr && !validateLinearRangeW(probRimPtr, planeN, sizeof(float))) ||
        !validateLinearRangeW(outCleanedProbPtr, planeN, sizeof(float)) ||
        (outCleanedRimPtr != nullptr && !validateLinearRangeW(outCleanedRimPtr, planeN, sizeof(float)))) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }

    WasmOpaqueRgbaView rgbaView;
    const uint8_t* guidePtr = nullptr;
    int32_t guideStride = 0;
    if (rgbaPtr != nullptr) {
        if (!validateRgbaSurfaceW(rgbaPtr, size, size, stride)) {
            return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
        }
        const BubbleStatusC viewSt = rgbaView.init(rgbaPtr, size, size, stride);
        if (viewSt != BUBBLE_STATUS_OK) {
            return static_cast<int32_t>(viewSt);
        }
        guidePtr = rgbaView.ptr;
        guideStride = rgbaView.stride;
    }

    BubbleMaskBoundsC bnd{};
    const BubbleStatusC st = extractTightBubbleBoundsWithBarrierClipped(
        probStickerPtr, probRimPtr, guidePtr, guideStride, size,
        0u, 2u, tapX, tapY, 0.45f, 3, 1u,
        0, 0, validW, validH,
        outCleanedProbPtr, outCleanedRimPtr, &bnd);
    outBounds6Ptr[0] = bnd.minX;
    outBounds6Ptr[1] = bnd.minY;
    outBounds6Ptr[2] = bnd.maxX;
    outBounds6Ptr[3] = bnd.maxY;
    outBounds6Ptr[4] = bnd.area;
    outBounds6Ptr[5] = static_cast<int32_t>(bnd.isDarkBubble);
    return static_cast<int32_t>(st);
}

MA_WASM_EXPORT("ma_unet_extract_bounds_rect_clipped")
int32_t ma_unet_extract_bounds_rect_clipped(
    const float* probStickerPtr,
    const float* probRimPtr,
    const uint8_t* rgbaPtr,
    int32_t stride,
    int32_t size,
    uint32_t invertLuma,
    uint32_t isDarkBubble,
    float tapX,
    float tapY,
    float probThreshold,
    int32_t marginPx,
    uint32_t suppressForeign,
    int32_t validX0,
    int32_t validY0,
    int32_t validX1,
    int32_t validY1,
    float* outCleanedProbPtr,
    float* outCleanedRimPtr,
    int32_t* outBounds6Ptr) {
    const bool hasOutBounds = validateLinearRangeW(outBounds6Ptr, 6ULL, sizeof(int32_t));
    if (hasOutBounds) {
        for (int i = 0; i < 6; ++i) outBounds6Ptr[i] = 0;
    }
    if (!hasOutBounds || !isSupportedGridSizeW(size)) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    const uint64_t planeN = static_cast<uint64_t>(size) * static_cast<uint64_t>(size);
    if (!validateLinearRangeW(probStickerPtr, planeN, sizeof(float)) ||
        (probRimPtr != nullptr && !validateLinearRangeW(probRimPtr, planeN, sizeof(float))) ||
        !validateLinearRangeW(outCleanedProbPtr, planeN, sizeof(float)) ||
        (outCleanedRimPtr != nullptr && !validateLinearRangeW(outCleanedRimPtr, planeN, sizeof(float)))) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }

    WasmOpaqueRgbaView rgbaView;
    const uint8_t* guidePtr = nullptr;
    int32_t guideStride = 0;
    if (rgbaPtr != nullptr) {
        if (!validateRgbaSurfaceW(rgbaPtr, size, size, stride)) {
            return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
        }
        const BubbleStatusC viewSt = rgbaView.init(rgbaPtr, size, size, stride);
        if (viewSt != BUBBLE_STATUS_OK) {
            return static_cast<int32_t>(viewSt);
        }
        guidePtr = rgbaView.ptr;
        guideStride = rgbaView.stride;
    }

    BubbleMaskBoundsC bnd{};
    const BubbleStatusC st = extractTightBubbleBoundsWithBarrierClipped(
        probStickerPtr, probRimPtr, guidePtr, guideStride, size,
        invertLuma ? 1u : 0u, static_cast<uint8_t>(isDarkBubble),
        tapX, tapY, probThreshold, marginPx, suppressForeign ? 1u : 0u,
        validX0, validY0, validX1, validY1,
        outCleanedProbPtr, outCleanedRimPtr, &bnd);
    outBounds6Ptr[0] = bnd.minX;
    outBounds6Ptr[1] = bnd.minY;
    outBounds6Ptr[2] = bnd.maxX;
    outBounds6Ptr[3] = bnd.maxY;
    outBounds6Ptr[4] = bnd.area;
    outBounds6Ptr[5] = static_cast<int32_t>(bnd.isDarkBubble);
    return static_cast<int32_t>(st);
}

MA_WASM_EXPORT("ma_stage3_extract_tight_bounds_v4")
int32_t ma_stage3_extract_tight_bounds_v4(
    const float* probStickerPtr,
    const float* probOwnRimPtr,
    const float* probNeckWallPtr,
    const uint8_t* rgbaPtr,
    int32_t stride,
    int32_t size,
    uint32_t invertLuma,
    uint32_t isDarkBubble,
    float tapX,
    float tapY,
    float probThreshold,
    int32_t marginPx,
    uint32_t suppressForeign,
    int32_t validX0,
    int32_t validY0,
    int32_t validX1,
    int32_t validY1,
    float* outCleanedProbPtr,
    float* outCleanedRimPtr,
    int32_t* outBounds6Ptr) {
    const bool hasOutBounds = validateLinearRangeW(outBounds6Ptr, 6ULL, sizeof(int32_t));
    if (hasOutBounds) {
        for (int i = 0; i < 6; ++i) outBounds6Ptr[i] = 0;
    }
    if (!hasOutBounds || !isSupportedGridSizeW(size)) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    const uint64_t planeN = static_cast<uint64_t>(size) * static_cast<uint64_t>(size);
    if (!validateLinearRangeW(probStickerPtr, planeN, sizeof(float)) ||
        (probOwnRimPtr != nullptr && !validateLinearRangeW(probOwnRimPtr, planeN, sizeof(float))) ||
        (probNeckWallPtr != nullptr && !validateLinearRangeW(probNeckWallPtr, planeN, sizeof(float))) ||
        !validateLinearRangeW(outCleanedProbPtr, planeN, sizeof(float)) ||
        (outCleanedRimPtr != nullptr && !validateLinearRangeW(outCleanedRimPtr, planeN, sizeof(float)))) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }

    WasmOpaqueRgbaView rgbaView;
    const uint8_t* guidePtr = nullptr;
    int32_t guideStride = 0;
    if (rgbaPtr != nullptr) {
        if (!validateRgbaSurfaceW(rgbaPtr, size, size, stride)) {
            return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
        }
        const BubbleStatusC viewSt = rgbaView.init(rgbaPtr, size, size, stride);
        if (viewSt != BUBBLE_STATUS_OK) {
            return static_cast<int32_t>(viewSt);
        }
        guidePtr = rgbaView.ptr;
        guideStride = rgbaView.stride;
    }

    BubbleMaskBoundsC bnd{};
    const BubbleStatusC st = extractTightBubbleBoundsWithBarrierV4(
        probStickerPtr, probOwnRimPtr, probNeckWallPtr, guidePtr, guideStride, size,
        invertLuma ? 1u : 0u, static_cast<uint8_t>(isDarkBubble),
        tapX, tapY, probThreshold, marginPx, suppressForeign ? 1u : 0u,
        validX0, validY0, validX1, validY1,
        outCleanedProbPtr, outCleanedRimPtr, &bnd);
    outBounds6Ptr[0] = bnd.minX;
    outBounds6Ptr[1] = bnd.minY;
    outBounds6Ptr[2] = bnd.maxX;
    outBounds6Ptr[3] = bnd.maxY;
    outBounds6Ptr[4] = bnd.area;
    outBounds6Ptr[5] = static_cast<int32_t>(bnd.isDarkBubble);
    return static_cast<int32_t>(st);
}

MA_WASM_EXPORT("ma_unet_apply_guided_cutout_dual_clipped")
int32_t ma_unet_apply_guided_cutout_dual_clipped(
    const uint8_t* srcRgbaPtr,
    int32_t srcW,
    int32_t srcH,
    int32_t srcStride,
    const float* probStickerPtr,
    const float* probRimPtr,
    int32_t gridSize,
    float roiX,
    float roiY,
    float roiSpan,
    int32_t cropX,
    int32_t cropY,
    int32_t cropW,
    int32_t cropH,
    int32_t validW,
    int32_t validH,
    uint32_t isDarkBubble,
    uint32_t dropShadow,
    uint32_t invertLuma,
    uint8_t* outRgbaPtr,
    int32_t outStride) {
    if (!isSupportedGridSizeW(gridSize) ||
        !validateRgbaSurfaceW(srcRgbaPtr, srcW, srcH, srcStride) ||
        cropW <= 0 || cropH <= 0 ||
        cropW > kWasmMaxGuidedDim || cropH > kWasmMaxGuidedDim ||
        static_cast<uint64_t>(cropW) * static_cast<uint64_t>(cropH) > kWasmMaxGuidedPixels ||
        !validateRgbaSurfaceW(outRgbaPtr, cropW, cropH, outStride) ||
        !__builtin_isfinite(roiX) || !__builtin_isfinite(roiY) ||
        !__builtin_isfinite(roiSpan) || !(roiSpan > 0.0f) ||
        validW <= 0 || validH <= 0) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    const uint64_t gridN = static_cast<uint64_t>(gridSize) * static_cast<uint64_t>(gridSize);
    if (!validateLinearRangeW(probStickerPtr, gridN, sizeof(float)) ||
        (probRimPtr != nullptr && !validateLinearRangeW(probRimPtr, gridN, sizeof(float)))) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }

    const int64_t cropX64 = static_cast<int64_t>(cropX);
    const int64_t cropY64 = static_cast<int64_t>(cropY);
    const int64_t cropX1_64 = cropX64 + static_cast<int64_t>(cropW);
    const int64_t cropY1_64 = cropY64 + static_cast<int64_t>(cropH);
    if (cropX1_64 <= 0LL || cropX64 >= static_cast<int64_t>(srcW) ||
        cropY1_64 <= 0LL || cropY64 >= static_cast<int64_t>(srcH)) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }

    const float scale = static_cast<float>(gridSize) / roiSpan;
    const float maskLeft = (static_cast<float>(cropX64) - roiX) * scale;
    const float maskTop = (static_cast<float>(cropY64) - roiY) * scale;
    const float maskRight = (static_cast<float>(cropX1_64) - roiX) * scale;
    const float maskBottom = (static_cast<float>(cropY1_64) - roiY) * scale;
    if (!__builtin_isfinite(scale) ||
        !__builtin_isfinite(maskLeft) || !__builtin_isfinite(maskTop) ||
        !__builtin_isfinite(maskRight) || !__builtin_isfinite(maskBottom) ||
        maskRight <= maskLeft || maskBottom <= maskTop) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }

    const int32_t vx0 = clampI64ToI32W(-cropX64, 0, cropW);
    const int32_t vy0 = clampI64ToI32W(-cropY64, 0, cropH);
    const int32_t vx1 = clampI64ToI32W(static_cast<int64_t>(validW) - cropX64, vx0, cropW);
    const int32_t vy1 = clampI64ToI32W(static_cast<int64_t>(validH) - cropY64, vy0, cropH);

    // Safe on 32-bit wasm32: cropW * cropH <= 4,194,304 => cropBytes <= 16,777,216.
    const size_t cropStride = static_cast<size_t>(cropW) * 4u;
    const size_t cropBytes = cropStride * static_cast<size_t>(cropH);
    uint8_t* guideBuf = static_cast<uint8_t*>(heapMalloc(cropBytes));
    uint8_t* fgBuf = static_cast<uint8_t*>(heapMalloc(cropBytes));
    uint8_t* shadowBuf = dropShadow ? static_cast<uint8_t*>(heapMalloc(cropBytes)) : nullptr;
    if (!guideBuf || !fgBuf || (dropShadow && !shadowBuf)) {
        heapFree(guideBuf);
        heapFree(fgBuf);
        heapFree(shadowBuf);
        return static_cast<int32_t>(BUBBLE_STATUS_OOM);
    }

    // Copy crop window from HTML5 Straight RGBA srcRgbaPtr: white-pad OOB pixels and
    // composite translucent Straight RGBA onto white paper (a = 255) before passing to core.
    for (int32_t y = 0; y < cropH; ++y) {
        const int64_t sy64 = cropY64 + static_cast<int64_t>(y);
        const bool syIn = (sy64 >= 0LL && sy64 < static_cast<int64_t>(srcH));
        const uint8_t* srcRow = syIn
            ? (srcRgbaPtr + static_cast<size_t>(sy64) * static_cast<size_t>(srcStride))
            : nullptr;
        uint8_t* gRow = guideBuf + static_cast<size_t>(y) * cropStride;
        uint8_t* fRow = fgBuf + static_cast<size_t>(y) * cropStride;
        for (int32_t x = 0; x < cropW; ++x) {
            const int64_t sx64 = cropX64 + static_cast<int64_t>(x);
            uint8_t r = 255u, g = 255u, b = 255u;
            if (srcRow && sx64 >= 0LL && sx64 < static_cast<int64_t>(srcW)) {
                const uint8_t* sp = srcRow + static_cast<size_t>(sx64) * 4u;
                const uint8_t a = sp[3];
                if (a == 255u) {
                    r = sp[0];
                    g = sp[1];
                    b = sp[2];
                } else if (a > 0u) {
                    r = compositeStraightOverWhiteU8(sp[0], a);
                    g = compositeStraightOverWhiteU8(sp[1], a);
                    b = compositeStraightOverWhiteU8(sp[2], a);
                }
            }
            const size_t o = static_cast<size_t>(x) * 4u;
            fRow[o + 0] = r;
            fRow[o + 1] = g;
            fRow[o + 2] = b;
            fRow[o + 3] = 255u;
            if (invertLuma) {
                gRow[o + 0] = static_cast<uint8_t>(255u - r);
                gRow[o + 1] = static_cast<uint8_t>(255u - g);
                gRow[o + 2] = static_cast<uint8_t>(255u - b);
                gRow[o + 3] = 255u;
            } else {
                gRow[o + 0] = r;
                gRow[o + 1] = g;
                gRow[o + 2] = b;
                gRow[o + 3] = 255u;
            }
        }
    }

    const BubbleStatusC st = applyGuidedStickerCutoutRgbaDualClipped(
        guideBuf, static_cast<int32_t>(cropStride),
        fgBuf, static_cast<int32_t>(cropStride),
        shadowBuf, shadowBuf ? static_cast<int32_t>(cropStride) : 0,
        cropW, cropH,
        probStickerPtr, probRimPtr, gridSize,
        maskLeft, maskTop, maskRight, maskBottom,
        /*guardMarginPx=*/0,
        /*shadowOffsetY=*/4,
        /*shadowBlurRadius=*/5,
        /*einkMoatRadiusPx=*/4,
        /*einkBorderRadiusPx=*/2,
        /*einkMode=*/0u,
        isDarkBubble ? 1u : 0u,
        vx0, vy0, vx1, vy1,
        nullptr, nullptr);

    if (st == BUBBLE_STATUS_OK) {
        // Composite straight-alpha foreground directly from unmodified `guideBuf` RGB over
        // optional pure-black contour shadow for HTML5 Canvas `ImageData` / `putImageData`,
        // avoiding any 8-bit premultiplied round-trip quantization drift on low-alpha AA fringes.
        for (int32_t y = 0; y < cropH; ++y) {
            uint8_t* dstRow = outRgbaPtr + static_cast<size_t>(y) * static_cast<size_t>(outStride);
            const uint8_t* gRow = guideBuf + static_cast<size_t>(y) * cropStride;
            const uint8_t* fgRow = fgBuf + static_cast<size_t>(y) * cropStride;
            const uint8_t* shRow = shadowBuf ? (shadowBuf + static_cast<size_t>(y) * cropStride) : nullptr;
            for (int32_t x = 0; x < cropW; ++x) {
                const size_t o = static_cast<size_t>(x) * 4u;
                const uint8_t fa = fgRow[o + 3];
                const uint8_t outA = shRow ? compositeOverChannelU8(fa, fa, shRow[o + 3]) : fa;
                if (outA == 0u) {
                    dstRow[o + 0] = 0u;
                    dstRow[o + 1] = 0u;
                    dstRow[o + 2] = 0u;
                    dstRow[o + 3] = 0u;
                } else if (fa == 0u) {
                    dstRow[o + 0] = 0u;
                    dstRow[o + 1] = 0u;
                    dstRow[o + 2] = 0u;
                    dstRow[o + 3] = outA;
                } else {
                    const uint8_t origR = invertLuma ? static_cast<uint8_t>(255u - gRow[o + 0]) : gRow[o + 0];
                    const uint8_t origG = invertLuma ? static_cast<uint8_t>(255u - gRow[o + 1]) : gRow[o + 1];
                    const uint8_t origB = invertLuma ? static_cast<uint8_t>(255u - gRow[o + 2]) : gRow[o + 2];
                    if (fa >= outA) {
                        dstRow[o + 0] = origR;
                        dstRow[o + 1] = origG;
                        dstRow[o + 2] = origB;
                        dstRow[o + 3] = outA;
                    } else {
                        const uint32_t halfA = static_cast<uint32_t>(outA) >> 1;
                        dstRow[o + 0] = static_cast<uint8_t>(
                            (static_cast<uint32_t>(origR) * static_cast<uint32_t>(fa) + halfA) /
                            static_cast<uint32_t>(outA));
                        dstRow[o + 1] = static_cast<uint8_t>(
                            (static_cast<uint32_t>(origG) * static_cast<uint32_t>(fa) + halfA) /
                            static_cast<uint32_t>(outA));
                        dstRow[o + 2] = static_cast<uint8_t>(
                            (static_cast<uint32_t>(origB) * static_cast<uint32_t>(fa) + halfA) /
                            static_cast<uint32_t>(outA));
                        dstRow[o + 3] = outA;
                    }
                }
            }
        }

        // Enforce docs/INVARIANTS.md §6.9 4-corner alpha === 0 contract.
        auto clearCorner = [&](int32_t cx, int32_t cy) noexcept {
            uint8_t* p = outRgbaPtr +
                         static_cast<size_t>(cy) * static_cast<size_t>(outStride) +
                         static_cast<size_t>(cx) * 4u;
            p[0] = 0u;
            p[1] = 0u;
            p[2] = 0u;
            p[3] = 0u;
        };
        clearCorner(0, 0);
        clearCorner(cropW - 1, 0);
        clearCorner(0, cropH - 1);
        clearCorner(cropW - 1, cropH - 1);
    }

    heapFree(guideBuf);
    heapFree(fgBuf);
    heapFree(shadowBuf);
    return static_cast<int32_t>(st);
}

MA_WASM_EXPORT("ma_unet_refine_alpha_dual")
int32_t ma_unet_refine_alpha_dual(
    const float* guideLumaPtr,
    const float* upsampledPPtr,
    const float* upsampledRimPtr,
    int32_t w,
    int32_t h,
    uint32_t isDarkBubble,
    uint8_t* inOutAlphaU8Ptr) {
    if (w <= 0 || h <= 0 || w > kWasmMaxGuidedDim || h > kWasmMaxGuidedDim) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    const uint64_t n = static_cast<uint64_t>(w) * static_cast<uint64_t>(h);
    if (n > kWasmMaxGuidedPixels ||
        !validateLinearRangeW(guideLumaPtr, n, sizeof(float)) ||
        (upsampledPPtr != nullptr && !validateLinearRangeW(upsampledPPtr, n, sizeof(float))) ||
        (upsampledRimPtr != nullptr && !validateLinearRangeW(upsampledRimPtr, n, sizeof(float))) ||
        !validateLinearRangeW(inOutAlphaU8Ptr, n, 1ULL)) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    return static_cast<int32_t>(refineStickerAlphaStage4Dual(
        guideLumaPtr, upsampledPPtr, upsampledRimPtr, inOutAlphaU8Ptr,
        w, h, isDarkBubble ? 1u : 0u, nullptr, nullptr));
}

MA_WASM_EXPORT("ma_unet_classic_fallback_mask_clipped")
int32_t ma_unet_classic_fallback_mask_clipped(
    const uint8_t* rgbaPtr,
    int32_t stride,
    float tapX,
    float tapY,
    uint32_t invertLuma,
    int32_t validX0,
    int32_t validY0,
    int32_t validX1,
    int32_t validY1,
    float* outProb256Ptr) {
    if (!validateRgbaSurfaceW(rgbaPtr, 256, 256, stride) ||
        !validateLinearRangeW(outProb256Ptr, 256ULL * 256ULL, sizeof(float))) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }

    WasmOpaqueRgbaView rgbaView;
    const BubbleStatusC viewSt = rgbaView.init(rgbaPtr, 256, 256, stride);
    if (viewSt != BUBBLE_STATUS_OK) {
        return static_cast<int32_t>(viewSt);
    }

    return static_cast<int32_t>(predictClassicBubbleMask256Clipped(
        rgbaView.ptr, rgbaView.stride, tapX, tapY, invertLuma ? 1u : 0u,
        validX0, validY0, validX1, validY1, outProb256Ptr, nullptr, nullptr));
}

MA_WASM_EXPORT("ma_unet_guided_filter_snap")
int32_t ma_unet_guided_filter_snap(
    const float* guideLumaPtr,
    const float* probPtr,
    int32_t w,
    int32_t h,
    int32_t radius,
    float eps,
    uint8_t* outAlphaU8Ptr) {
    if (w <= 0 || h <= 0 || w > kWasmMaxGuidedDim || h > kWasmMaxGuidedDim) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    const uint64_t n = static_cast<uint64_t>(w) * static_cast<uint64_t>(h);
    if (n > kWasmMaxGuidedPixels ||
        !validateLinearRangeW(guideLumaPtr, n, sizeof(float)) ||
        !validateLinearRangeW(probPtr, n, sizeof(float)) ||
        !validateLinearRangeW(outAlphaU8Ptr, n, 1ULL)) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    return static_cast<int32_t>(guidedFilterSnapMaskToNativeCrop(
        guideLumaPtr, probPtr, w, h, radius, eps, outAlphaU8Ptr, nullptr, nullptr));
}

MA_WASM_EXPORT("ma_bubble_resample_area_rgba_strip")
int32_t ma_bubble_resample_area_rgba_strip(
    const uint8_t* srcRgbaPtr,
    int32_t srcW,
    int32_t srcH,
    int32_t srcStride,
    int32_t srcYOffset,
    int32_t fullSrcH,
    int32_t dstW,
    int32_t fullDstH,
    int32_t dstY0,
    int32_t dstY1,
    uint8_t* dstRgbaPtr,
    int32_t dstStride) {
    if (dstY0 < 0 || dstY1 <= dstY0 || dstY1 > fullDstH ||
        !validateRgbaSurfaceW(srcRgbaPtr, srcW, srcH, srcStride) ||
        !validateRgbaSurfaceW(dstRgbaPtr, dstW, dstY1 - dstY0, dstStride)) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    return static_cast<int32_t>(bubbleResampleAreaRgbaStrip(
        srcRgbaPtr, srcW, srcH, srcStride, srcYOffset, fullSrcH,
        dstW, fullDstH, dstY0, dstY1, dstRgbaPtr, dstStride));
}

MA_WASM_EXPORT("ma_bubble_resample_area_rgba_square_roi")
int32_t ma_bubble_resample_area_rgba_square_roi(
    const uint8_t* srcRgbaPtr,
    int32_t srcW,
    int32_t srcH,
    int32_t srcStride,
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
    uint32_t padR,
    uint32_t padG,
    uint32_t padB,
    uint8_t* dstRgbaPtr,
    int32_t dstStride) {
    if (dstY0 < 0 || dstY1 <= dstY0 || dstY1 > dstSize ||
        !validateRgbaSurfaceW(dstRgbaPtr, dstSize, dstY1 - dstY0, dstStride)) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    if (hdW > 0 && hdH > 0) {
        if (!validateRgbaSurfaceW(srcRgbaPtr, srcW, srcH, srcStride)) {
            return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
        }
    }
    return static_cast<int32_t>(bubbleResampleAreaRgbaSquareRoi(
        srcRgbaPtr, srcW, srcH, srcStride, srcYOffset,
        roiX, roiY, roiSpan, hdX, hdY, hdW, hdH,
        dstSize, dstY0, dstY1,
        static_cast<uint8_t>(padR & 0xFFu),
        static_cast<uint8_t>(padG & 0xFFu),
        static_cast<uint8_t>(padB & 0xFFu),
        dstRgbaPtr, dstStride));
}

MA_WASM_EXPORT("ma_unet_crc32")
uint32_t ma_unet_crc32(const uint8_t* dataPtr, uint32_t len) {
    if (len > 0u && !validateLinearRangeW(dataPtr, static_cast<uint64_t>(len), 1ULL)) {
        return 0u;
    }
    return bubbleComputeCrc32(dataPtr, static_cast<size_t>(len));
}

}  // extern "C"

#endif  // defined(__wasm__)
