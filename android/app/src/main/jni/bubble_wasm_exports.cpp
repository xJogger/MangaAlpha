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
// strictly at its 6 explicit .cpp sources).

#if defined(__clang__)
#pragma clang fp contract(off)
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
uintptr_t gHeapCursor = 0u;
uintptr_t gHeapLimit = 0u;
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
    if (gHeapCursor != 0u) return;
    const uintptr_t base = reinterpret_cast<uintptr_t>(&__heap_base);
    gHeapCursor = (base + static_cast<uintptr_t>(kAllocAlign - 1u)) & ~static_cast<uintptr_t>(kAllocAlign - 1u);
    gHeapLimit = static_cast<uintptr_t>(__builtin_wasm_memory_size(0)) * static_cast<uintptr_t>(kWasmPageSize);
}

bool ensureHeapCapacity(uintptr_t neededEnd) noexcept {
    ensureHeapInit();
    if (neededEnd <= gHeapLimit) return true;
    const uintptr_t deficit = neededEnd - gHeapLimit;
    const size_t addPages = static_cast<size_t>((deficit + kWasmPageSize - 1u) / kWasmPageSize);
    const size_t prevPages = __builtin_wasm_memory_grow(0, addPages);
    if (prevPages == static_cast<size_t>(-1)) {
        return false;
    }
    gHeapLimit = static_cast<uintptr_t>(__builtin_wasm_memory_size(0)) * static_cast<uintptr_t>(kWasmPageSize);
    return neededEnd <= gHeapLimit;
}

void* heapMalloc(size_t reqSize) noexcept {
    ensureHeapInit();
    const uint32_t size = alignUp16(reqSize);
    if (size == 0u) return nullptr;

    // First-fit search over free blocks with splitting when remainder >= 32 bytes.
    for (HeapBlock* cur = gHeapHead; cur != nullptr; cur = cur->next) {
        if (!isBlockFree(cur) || cur->size < size) continue;
        if (cur->size >= size + sizeof(HeapBlock) + kAllocAlign) {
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
        const uintptr_t newEnd = gHeapCursor + static_cast<uintptr_t>(extra);
        if (newEnd < gHeapCursor || !ensureHeapCapacity(newEnd)) {
            return nullptr;
        }
        gHeapCursor = newEnd;
        gHeapTail->size = size;
        setBlockFree(gHeapTail, false);
        gHeapUsedBytes += gHeapTail->size;
        return static_cast<void*>(gHeapTail + 1);
    }

    const uintptr_t totalNeeded = static_cast<uintptr_t>(sizeof(HeapBlock)) + static_cast<uintptr_t>(size);
    const uintptr_t newEnd = gHeapCursor + totalNeeded;
    if (newEnd < gHeapCursor || !ensureHeapCapacity(newEnd)) {
        return nullptr;
    }
    HeapBlock* blk = reinterpret_cast<HeapBlock*>(gHeapCursor);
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

inline int32_t clampI32W(int32_t v, int32_t lo, int32_t hi) noexcept {
    return v < lo ? lo : (v > hi ? hi : v);
}

inline uint8_t compositeOverChannelU8(uint8_t fgPremul, uint8_t fgAlpha, uint8_t bgPremul) noexcept {
    if (fgAlpha == 255u) return fgPremul;
    if (fgAlpha == 0u) return bgPremul;
    const uint32_t invA = 255u - static_cast<uint32_t>(fgAlpha);
    const uint32_t blended = static_cast<uint32_t>(fgPremul) + ((static_cast<uint32_t>(bgPremul) * invA + 127u) / 255u);
    return blended > 255u ? 255u : static_cast<uint8_t>(blended);
}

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
        const uint32_t combined = blk->size + static_cast<uint32_t>(sizeof(HeapBlock)) + blk->next->size;
        if (combined >= aligned) {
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
    constexpr double kLn2Hi = 0.693147180559945309417232121458176568;
    const double xd = static_cast<double>(x);
    const double kd = __builtin_floor(xd * kInvLn2 + 0.5);
    const int32_t k = static_cast<int32_t>(kd);
    const double r = xd - kd * kLn2Hi;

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
    return 1u;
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
    if (!rgbaPtr || !outRectsPtr || !outCountPtr || w <= 0 || h <= 0 || maxOut <= 0) {
        if (outCountPtr) *outCountPtr = 0;
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    const int32_t cap = maxOut > 256 ? 256 : maxOut;
    BubbleCandidateC* cands = static_cast<BubbleCandidateC*>(heapMalloc(static_cast<size_t>(cap) * sizeof(BubbleCandidateC)));
    if (!cands) {
        *outCountPtr = 0;
        return static_cast<int32_t>(BUBBLE_STATUS_OOM);
    }

    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    cfg.maxCandidates = cap;

    int32_t outCount = 0;
    const BubbleStatusC st = detectBubblesRgba(
        rgbaPtr, w, h, stride,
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
    if (!rgbaPtr || !outRects6Ptr || !outCountPtr || w <= 0 || h <= 0 || maxOut <= 0) {
        if (outCountPtr) *outCountPtr = 0;
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    const int32_t cap = maxOut > 256 ? 256 : maxOut;
    BubbleCandidateC* cands = static_cast<BubbleCandidateC*>(heapMalloc(static_cast<size_t>(cap) * sizeof(BubbleCandidateC)));
    if (!cands) {
        *outCountPtr = 0;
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

    int32_t outCount = 0;
    const BubbleStatusC st = detectBubblesRgba(
        rgbaPtr, w, h, stride, logicalW, logicalH,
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

MA_WASM_EXPORT("ma_detect_local_seed_rgba")
int32_t ma_detect_local_seed_rgba(
    const uint8_t* rgbaPtr,
    int32_t w,
    int32_t h,
    int32_t stride,
    float tapX,
    float tapY,
    float* outRect5Ptr) {
    if (!rgbaPtr || !outRect5Ptr || w <= 0 || h <= 0) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }
    BubbleLocalConfigC cfg = bubbleLocalConfigDefault();
    BubbleCandidateC cand{};
    const BubbleStatusC st = detectLocalBubbleRgba(
        rgbaPtr, w, h, stride,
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

MA_WASM_EXPORT("ma_unet_model_load")
int32_t ma_unet_model_load(const uint8_t* dataPtr, uint32_t sizeBytes) {
    bubbleMicroUNetArenaFree(&gWasmArena);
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
    return static_cast<int32_t>(bubbleBuildMicroUNetInputRgba(
        rgbaPtr, stride, size, tapX, tapY, invertLuma ? 1u : 0u, outInputPtr));
}

MA_WASM_EXPORT("ma_unet_forward_dual")
int32_t ma_unet_forward_dual(
    const float* inputPtr,
    float* outStickerPtr,
    float* outRimPtr) {
    return static_cast<int32_t>(bubbleMicroUNetForwardDual(
        &gWasmModel, &gWasmArena, inputPtr, outStickerPtr, outRimPtr,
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
    if (!outBounds6Ptr) return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    BubbleMaskBoundsC bnd{};
    const BubbleStatusC st = extractTightBubbleBoundsWithBarrierClipped(
        probStickerPtr, probRimPtr, rgbaPtr, stride, size,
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
    if (!outBounds6Ptr) return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    BubbleMaskBoundsC bnd{};
    const BubbleStatusC st = extractTightBubbleBoundsWithBarrierClipped(
        probStickerPtr, probRimPtr, rgbaPtr, stride, size,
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
    if (!srcRgbaPtr || !probStickerPtr || !outRgbaPtr ||
        srcW <= 0 || srcH <= 0 || srcStride < srcW * 4 ||
        cropW <= 0 || cropH <= 0 || outStride < cropW * 4 ||
        !(roiSpan > 0.0f) || (gridSize != 256 && gridSize != 320)) {
        return static_cast<int32_t>(BUBBLE_STATUS_INVALID_ARG);
    }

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

    // Copy crop window from srcRgbaPtr (white-padding any out-of-bounds pixels).
    for (int32_t y = 0; y < cropH; ++y) {
        const int32_t sy = cropY + y;
        uint8_t* gRow = guideBuf + static_cast<size_t>(y) * cropStride;
        uint8_t* fRow = fgBuf + static_cast<size_t>(y) * cropStride;
        for (int32_t x = 0; x < cropW; ++x) {
            const int32_t sx = cropX + x;
            uint8_t r = 255u, g = 255u, b = 255u, a = 255u;
            if (sx >= 0 && sx < srcW && sy >= 0 && sy < srcH) {
                const uint8_t* sp = srcRgbaPtr + static_cast<size_t>(sy) * static_cast<size_t>(srcStride) +
                                    static_cast<size_t>(sx) * 4u;
                r = sp[0];
                g = sp[1];
                b = sp[2];
                a = sp[3];
            }
            const size_t o = static_cast<size_t>(x) * 4u;
            fRow[o + 0] = r;
            fRow[o + 1] = g;
            fRow[o + 2] = b;
            fRow[o + 3] = a;
            if (invertLuma) {
                gRow[o + 0] = static_cast<uint8_t>(255u - r);
                gRow[o + 1] = static_cast<uint8_t>(255u - g);
                gRow[o + 2] = static_cast<uint8_t>(255u - b);
                gRow[o + 3] = a;
            } else {
                gRow[o + 0] = r;
                gRow[o + 1] = g;
                gRow[o + 2] = b;
                gRow[o + 3] = a;
            }
        }
    }

    const float scale = static_cast<float>(gridSize) / roiSpan;
    const float maskLeft = (static_cast<float>(cropX) - roiX) * scale;
    const float maskTop = (static_cast<float>(cropY) - roiY) * scale;
    const float maskRight = (static_cast<float>(cropX + cropW) - roiX) * scale;
    const float maskBottom = (static_cast<float>(cropY + cropH) - roiY) * scale;

    const int32_t vx0 = clampI32W(-cropX, 0, cropW);
    const int32_t vy0 = clampI32W(-cropY, 0, cropH);
    const int32_t vx1 = clampI32W(validW - cropX, vx0, cropW);
    const int32_t vy1 = clampI32W(validH - cropY, vy0, cropH);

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
        for (int32_t y = 0; y < cropH; ++y) {
            uint8_t* dstRow = outRgbaPtr + static_cast<size_t>(y) * static_cast<size_t>(outStride);
            const uint8_t* fgRow = fgBuf + static_cast<size_t>(y) * cropStride;
            if (!shadowBuf) {
                memcpy(dstRow, fgRow, cropStride);
            } else {
                const uint8_t* shRow = shadowBuf + static_cast<size_t>(y) * cropStride;
                for (int32_t x = 0; x < cropW; ++x) {
                    const size_t o = static_cast<size_t>(x) * 4u;
                    const uint8_t fa = fgRow[o + 3];
                    dstRow[o + 0] = compositeOverChannelU8(fgRow[o + 0], fa, shRow[o + 0]);
                    dstRow[o + 1] = compositeOverChannelU8(fgRow[o + 1], fa, shRow[o + 1]);
                    dstRow[o + 2] = compositeOverChannelU8(fgRow[o + 2], fa, shRow[o + 2]);
                    dstRow[o + 3] = compositeOverChannelU8(fa, fa, shRow[o + 3]);
                }
            }
        }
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
    return static_cast<int32_t>(predictClassicBubbleMask256Clipped(
        rgbaPtr, stride, tapX, tapY, invertLuma ? 1u : 0u,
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
    return static_cast<int32_t>(guidedFilterSnapMaskToNativeCrop(
        guideLumaPtr, probPtr, w, h, radius, eps, outAlphaU8Ptr, nullptr, nullptr));
}

MA_WASM_EXPORT("ma_unet_crc32")
uint32_t ma_unet_crc32(const uint8_t* dataPtr, uint32_t len) {
    return bubbleComputeCrc32(dataPtr, static_cast<size_t>(len));
}

}  // extern "C"

#endif  // defined(__wasm__)
