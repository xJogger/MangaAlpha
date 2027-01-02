/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// Shared C++17 host test harness for MangaAlpha bubble detector & MicroUNet suites.
// Preserves strict FP-contract-off determinism across every translation unit.

#ifndef MA_HOST_BUBBLE_TEST_COMMON_H
#define MA_HOST_BUBBLE_TEST_COMMON_H

#if defined(__clang__)
#pragma clang fp contract(off)
#elif defined(__GNUC__)
#pragma GCC optimize("fp-contract=off")
#else
#pragma STDC FP_CONTRACT OFF
#endif

#include "bubble_detector_core.h"
#include "bubble_micro_unet_core.h"

#include <limits.h>
#include <math.h>
#include <stddef.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>

#if defined(__SANITIZE_ADDRESS__)
#define MA_BUBBLE_HAS_ASAN 1
#elif defined(__has_feature)
#if __has_feature(address_sanitizer)
#define MA_BUBBLE_HAS_ASAN 1
#endif
#endif

#if defined(MA_BUBBLE_HAS_ASAN)
#include <sanitizer/allocator_interface.h>
#elif defined(__GLIBC__)
#include <malloc.h>
#endif

#if defined(BUBBLE_ENABLE_PTHREAD_POOL)
#include <pthread.h>
#endif

namespace bubble_host_test {

extern int gTestsRun;
extern int gTestsFailed;
extern uint64_t gAssertionsRun;

void runTest(const char* name, bool (*fn)());

#define CHECK(cond, fmt, ...)                                                      \
    do {                                                                           \
        ++::bubble_host_test::gAssertionsRun;                                      \
        if (!(cond)) {                                                             \
            fprintf(stderr, "  [FAIL] %s:%d: " fmt "\n", __FILE__, __LINE__,       \
                    ##__VA_ARGS__);                                                \
            return false;                                                          \
        }                                                                          \
    } while (0)

inline double nowMs() {
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return static_cast<double>(ts.tv_sec) * 1000.0 + static_cast<double>(ts.tv_nsec) * 1e-6;
}

struct TestImage {
    int32_t width;
    int32_t height;
    int32_t stride;
    uint8_t* rgba;

    TestImage() : width(0), height(0), stride(0), rgba(nullptr) {}
    ~TestImage() { free(rgba); }

    TestImage(const TestImage&) = delete;
    TestImage& operator=(const TestImage&) = delete;

    bool init(int32_t w, int32_t h, uint8_t fillValue = 245, int32_t extraStrideBytes = 0) {
        free(rgba);
        width = w;
        height = h;
        stride = w * 4 + extraStrideBytes;
        const size_t totalBytes = static_cast<size_t>(stride) * static_cast<size_t>(h);
        rgba = static_cast<uint8_t*>(malloc(totalBytes));
        if (!rgba) return false;
        // Fill padding bytes with poison pattern 0xAA to catch stride bugs.
        memset(rgba, 0xAA, totalBytes);
        for (int32_t y = 0; y < h; ++y) {
            uint8_t* row = rgba + static_cast<size_t>(y) * static_cast<size_t>(stride);
            for (int32_t x = 0; x < w; ++x) {
                row[x * 4 + 0] = fillValue;
                row[x * 4 + 1] = fillValue;
                row[x * 4 + 2] = fillValue;
                row[x * 4 + 3] = 255;
            }
        }
        return true;
    }

    void setPixel(int32_t x, int32_t y, uint8_t r, uint8_t g, uint8_t b, uint8_t a = 255) {
        if (x < 0 || y < 0 || x >= width || y >= height) return;
        uint8_t* p = rgba + static_cast<size_t>(y) * static_cast<size_t>(stride) +
                     static_cast<size_t>(x) * 4u;
        p[0] = r;
        p[1] = g;
        p[2] = b;
        p[3] = a;
    }

    void fillRect(int32_t x, int32_t y, int32_t w, int32_t h, uint8_t value, uint8_t alpha = 255) {
        int32_t y0 = y < 0 ? 0 : y;
        int32_t y1 = (y + h) > height ? height : (y + h);
        int32_t x0 = x < 0 ? 0 : x;
        int32_t x1 = (x + w) > width ? width : (x + w);
        for (int32_t yy = y0; yy < y1; ++yy) {
            uint8_t* row = rgba + static_cast<size_t>(yy) * static_cast<size_t>(stride);
            for (int32_t xx = x0; xx < x1; ++xx) {
                uint8_t* p = row + static_cast<size_t>(xx) * 4u;
                p[0] = value;
                p[1] = value;
                p[2] = value;
                p[3] = alpha;
            }
        }
    }

    void outlineRect(int32_t x, int32_t y, int32_t w, int32_t h, int32_t thickness, uint8_t value) {
        fillRect(x, y, w, thickness, value);
        fillRect(x, y + h - thickness, w, thickness, value);
        fillRect(x, y, thickness, h, value);
        fillRect(x + w - thickness, y, thickness, h, value);
    }

    void ellipse(int32_t cx, int32_t cy, int32_t rx, int32_t ry, uint8_t value, int32_t thickness = 0) {
        const int32_t x0 = (cx - rx - 1) < 0 ? 0 : (cx - rx - 1);
        const int32_t x1 = (cx + rx + 1) >= width ? (width - 1) : (cx + rx + 1);
        const int32_t y0 = (cy - ry - 1) < 0 ? 0 : (cy - ry - 1);
        const int32_t y1 = (cy + ry + 1) >= height ? (height - 1) : (cy + ry + 1);
        const double invRx = 1.0 / static_cast<double>(rx);
        const double invRy = 1.0 / static_cast<double>(ry);
        const double invInRx = thickness > 0 ? 1.0 / static_cast<double>(rx - thickness) : 0.0;
        const double invInRy = thickness > 0 ? 1.0 / static_cast<double>(ry - thickness) : 0.0;
        for (int32_t y = y0; y <= y1; ++y) {
            const double dy = static_cast<double>(y - cy);
            const double oy = (dy * invRy) * (dy * invRy);
            const double iy = thickness > 0 ? (dy * invInRy) * (dy * invInRy) : 0.0;
            uint8_t* row = rgba + static_cast<size_t>(y) * static_cast<size_t>(stride);
            for (int32_t x = x0; x <= x1; ++x) {
                const double dx = static_cast<double>(x - cx);
                const double outer = (dx * invRx) * (dx * invRx) + oy;
                const double inner = thickness > 0 ? (dx * invInRx) * (dx * invInRx) + iy : -1.0;
                if (outer <= 1.0 && (thickness <= 0 || inner >= 1.0)) {
                    uint8_t* p = row + static_cast<size_t>(x) * 4u;
                    p[0] = value;
                    p[1] = value;
                    p[2] = value;
                    p[3] = 255;
                }
            }
        }
    }

    void drawText(
        int32_t cx,
        int32_t cy,
        int32_t columns = 4,
        int32_t rows = 3,
        uint8_t value = 10,
        int32_t barW = 14,
        int32_t barH = 15,
        int32_t gapX = 7,
        int32_t gapY = 8) {
        const int32_t totalW = columns * barW + (columns - 1) * gapX;
        const int32_t totalH = rows * barH + (rows - 1) * gapY;
        const int32_t startX = static_cast<int32_t>(floor(static_cast<double>(cx) - totalW * 0.5 + 0.5));
        const int32_t startY = static_cast<int32_t>(floor(static_cast<double>(cy) - totalH * 0.5 + 0.5));
        for (int32_t row = 0; row < rows; ++row) {
            for (int32_t col = 0; col < columns; ++col) {
                fillRect(
                    startX + col * (barW + gapX),
                    startY + row * (barH + gapY),
                    barW,
                    barH,
                    value);
            }
        }
    }
};

inline float rectIou(float ax, float ay, float aw, float ah, float bx, float by, float bw, float bh) {
    const float left = ax > bx ? ax : bx;
    const float top = ay > by ? ay : by;
    const float right = (ax + aw) < (bx + bw) ? (ax + aw) : (bx + bw);
    const float bottom = (ay + ah) < (by + bh) ? (ay + ah) : (by + bh);
    if (right <= left || bottom <= top) return 0.0f;
    const float inter = (right - left) * (bottom - top);
    const float uni = aw * ah + bw * bh - inter;
    return uni > 0.0f ? inter / uni : 0.0f;
}

inline bool buildStandardBubbleImage(TestImage& img, int32_t outlineGap, bool innerPanel) {
    if (!img.init(400, 320, 245)) return false;
    if (innerPanel) img.outlineRect(20, 20, 360, 280, 6, 10);
    img.ellipse(200, 160, 100, 75, 10, 6);
    img.drawText(200, 160, 4, 3, 10);
    if (outlineGap > 0) img.fillRect(198, 232, outlineGap, 10, 245);
    return true;
}

struct CancelState {
    int32_t calls;
    int32_t triggerAt;
    double cancelTimestampMs;
};

inline bool cancelCallback(void* ctx) {
    CancelState* s = static_cast<CancelState*>(ctx);
    s->calls += 1;
    if (s->calls >= s->triggerAt) {
        if (s->cancelTimestampMs == 0.0) s->cancelTimestampMs = nowMs();
        return true;
    }
    return false;
}

inline uint8_t* readFileBytes(const char* const* candidatePaths, int pathCount, size_t* outSize) {
    *outSize = 0u;
    for (int i = 0; i < pathCount; ++i) {
        FILE* f = fopen(candidatePaths[i], "rb");
        if (!f) continue;
        if (fseek(f, 0, SEEK_END) != 0) {
            fclose(f);
            continue;
        }
        long sz = ftell(f);
        if (sz <= 0 || fseek(f, 0, SEEK_SET) != 0) {
            fclose(f);
            continue;
        }
        uint8_t* buf = static_cast<uint8_t*>(malloc(static_cast<size_t>(sz) + 1u));
        if (!buf) {
            fclose(f);
            return nullptr;
        }
        const size_t got = fread(buf, 1u, static_cast<size_t>(sz), f);
        fclose(f);
        if (got != static_cast<size_t>(sz)) {
            free(buf);
            continue;
        }
        buf[got] = 0u;
        *outSize = got;
        return buf;
    }
    return nullptr;
}

inline bool buildAnalyticGoldenInputForModel(uint32_t size, uint32_t inChannels, float* inpOut) {
    const int32_t S = static_cast<int32_t>(size);
    const float sRatio = static_cast<float>(S) / 256.0f;
    const float cx = 128.0f * sRatio;
    const float cy = 124.0f * sRatio;
    const float rx = 72.0f * sRatio;
    const float ry = 92.0f * sRatio;
    const float col0a = 106.0f * sRatio;
    const float col0b = 114.0f * sRatio;
    const float col1a = 138.0f * sRatio;
    const float col1b = 146.0f * sRatio;
    const float sy0 = 74.0f * sRatio;
    const float sy1 = 172.0f * sRatio;
    const int32_t dashPeriod = static_cast<int32_t>(floorf(14.0f * sRatio + 0.5f));
    const int32_t dashOn = static_cast<int32_t>(floorf(10.0f * sRatio + 0.5f));

    TestImage rgbaGolden;
    if (!rgbaGolden.init(S, S, 255)) return false;
    for (int32_t y = 0; y < S; ++y) {
        const float yf = static_cast<float>(y);
        const float dyEll = (yf - cy) / ry;
        for (int32_t x = 0; x < S; ++x) {
            const float xf = static_cast<float>(x);
            const float dxEll = (xf - cx) / rx;
            const float dist2 = dxEll * dxEll + dyEll * dyEll;
            uint8_t val = 255u;
            if (dist2 >= 0.94f && dist2 <= 1.06f) {
                val = 0u;
            }
            const bool inStrokeCol = ((xf >= col0a && xf <= col0b) || (xf >= col1a && xf <= col1b));
            if (inStrokeCol && yf >= sy0 && yf <= sy1 && ((static_cast<int32_t>(yf - sy0)) % dashPeriod) < dashOn) {
                val = 20u;
            }
            rgbaGolden.setPixel(x, y, val, val, val, 255u);
        }
    }
    if (inChannels == 5u) {
        return bubbleBuildMicroUNetInputRgbaV4(
                   rgbaGolden.rgba, rgbaGolden.stride, S, 5, cx, cy, 0u, inpOut) == BUBBLE_STATUS_OK;
    }
    if (size == 256u) {
        return bubbleBuildMicroUNetInputRgba256(
                   rgbaGolden.rgba, rgbaGolden.stride, cx, cy, 0u, inpOut) == BUBBLE_STATUS_OK;
    }
    return bubbleBuildMicroUNetInputRgbaV4(
               rgbaGolden.rgba, rgbaGolden.stride, S, static_cast<int32_t>(inChannels), cx, cy, 0u, inpOut) == BUBBLE_STATUS_OK;
}

inline void writeLe16Host(uint8_t* p, uint16_t v) {
    p[0] = static_cast<uint8_t>(v & 0xFFu);
    p[1] = static_cast<uint8_t>((v >> 8) & 0xFFu);
}

inline void writeLe32Host(uint8_t* p, uint32_t v) {
    p[0] = static_cast<uint8_t>(v & 0xFFu);
    p[1] = static_cast<uint8_t>((v >> 8) & 0xFFu);
    p[2] = static_cast<uint8_t>((v >> 16) & 0xFFu);
    p[3] = static_cast<uint8_t>((v >> 24) & 0xFFu);
}

inline uint16_t f32ToF16Host(float f) {
    uint32_t bits = 0u;
    memcpy(&bits, &f, sizeof(bits));
    const uint32_t sign = (bits >> 16) & 0x8000u;
    const int32_t exp = static_cast<int32_t>((bits >> 23) & 0xFFu) - 127 + 15;
    const uint32_t mant = bits & 0x007FFFFFu;
    if (exp <= 0) return static_cast<uint16_t>(sign);
    if (exp >= 31) return static_cast<uint16_t>(sign | 0x7C00u);
    return static_cast<uint16_t>(sign | (static_cast<uint32_t>(exp) << 10) | (mant >> 13));
}

inline bool buildSyntheticArch3Mabm(
    uint16_t inputSize,
    uint16_t c0,
    uint16_t c1,
    uint16_t c2,
    uint16_t c3,
    uint16_t cb,
    uint16_t nBot,
    uint16_t cr,
    uint16_t outChannels,
    uint8_t** outBuf,
    size_t* outSize) {
    uint32_t wCount = 0u;
    uint32_t bCount = 0u;
    size_t totalBytes = 0u;
    if (bubbleComputeArch3ParamCounts(c0, c1, c2, c3, cb, nBot, cr, outChannels,
                                      &wCount, &bCount, &totalBytes) != BUBBLE_STATUS_OK) {
        return false;
    }
    uint8_t* buf = static_cast<uint8_t*>(calloc(totalBytes, 1u));
    if (!buf) return false;

    buf[0] = 'M';
    buf[1] = 'A';
    buf[2] = 'B';
    buf[3] = 'M';
    writeLe32Host(buf + 4, 2u);
    writeLe32Host(buf + 8, 3u);
    writeLe32Host(buf + 12, inputSize);
    writeLe32Host(buf + 16, wCount);
    writeLe32Host(buf + 20, bCount);
    writeLe16Host(buf + 28, c0);
    writeLe16Host(buf + 30, c1);
    writeLe16Host(buf + 32, c2);
    writeLe16Host(buf + 34, c3);
    writeLe16Host(buf + 36, cb);
    writeLe16Host(buf + 38, nBot);
    writeLe16Host(buf + 40, cr);
    writeLe16Host(buf + 42, outChannels);
    // bytes[44..63] stay strictly 0 from calloc.

    uint32_t rng = 0x13579BDFu ^ (static_cast<uint32_t>(c0) << 8) ^ static_cast<uint32_t>(inputSize);
    uint8_t* wPtr = buf + 64u;
    for (uint32_t i = 0u; i < wCount; ++i) {
        rng = rng * 1664525u + 1013904223u;
        const float val = (static_cast<float>((rng >> 16) & 0xFFFFu) / 65535.0f - 0.5f) * 0.08f;
        writeLe16Host(wPtr + static_cast<size_t>(i) * 2u, f32ToF16Host(val));
    }
    uint8_t* bPtr = wPtr + static_cast<size_t>(wCount) * 2u;
    for (uint32_t i = 0u; i < bCount; ++i) {
        rng = rng * 1664525u + 1013904223u;
        const float val = (static_cast<float>((rng >> 16) & 0xFFFFu) / 65535.0f - 0.5f) * 0.12f;
        uint32_t bits = 0u;
        memcpy(&bits, &val, sizeof(bits));
        writeLe32Host(bPtr + static_cast<size_t>(i) * 4u, bits);
    }
    const uint32_t crc = bubbleComputeCrc32(buf + 64u, totalBytes - 64u);
    writeLe32Host(buf + 24, crc);
    *outBuf = buf;
    *outSize = totalBytes;
    return true;
}

inline bool buildSyntheticArch4Mabm(
    uint16_t inputSize,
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
    uint8_t** outBuf,
    size_t* outSize) {
    uint32_t wCount = 0u;
    uint32_t bCount = 0u;
    uint32_t sCount = 0u;
    size_t totalBytes = 0u;
    if (bubbleComputeArch4ParamCounts(c0, c1, c2, c3, cb, nBot, cr, outChannels,
                                      inChannels, dAttn, numHeads, quantMode,
                                      &wCount, &bCount, &sCount, &totalBytes) != BUBBLE_STATUS_OK) {
        return false;
    }
    uint8_t* buf = static_cast<uint8_t*>(calloc(totalBytes, 1u));
    if (!buf) return false;

    buf[0] = 'M';
    buf[1] = 'A';
    buf[2] = 'B';
    buf[3] = 'M';
    writeLe32Host(buf + 4, 2u);
    writeLe32Host(buf + 8, 4u);
    writeLe32Host(buf + 12, inputSize);
    writeLe32Host(buf + 16, wCount);
    writeLe32Host(buf + 20, bCount);
    writeLe16Host(buf + 28, c0);
    writeLe16Host(buf + 30, c1);
    writeLe16Host(buf + 32, c2);
    writeLe16Host(buf + 34, c3);
    writeLe16Host(buf + 36, cb);
    writeLe16Host(buf + 38, nBot);
    writeLe16Host(buf + 40, cr);
    writeLe16Host(buf + 42, outChannels);
    writeLe16Host(buf + 44, inChannels);
    writeLe16Host(buf + 46, dAttn);
    writeLe16Host(buf + 48, numHeads);
    writeLe16Host(buf + 50, quantMode);
    writeLe32Host(buf + 52, sCount);
    // bytes[56..63] stay strictly 0 from calloc.

    uint32_t rng = 0x2468ACE1u ^ (static_cast<uint32_t>(c0) << 12) ^
                   (static_cast<uint32_t>(dAttn) << 4) ^ static_cast<uint32_t>(inputSize);
    uint8_t* ptr = buf + 64u;
    if (quantMode == 1u) {
        for (uint32_t i = 0u; i < sCount; ++i) {
            rng = rng * 1664525u + 1013904223u;
            const float sc = 0.0005f + (static_cast<float>((rng >> 16) & 0xFFFFu) / 65535.0f) * 0.0020f;
            writeLe16Host(ptr + static_cast<size_t>(i) * 2u, f32ToF16Host(sc));
        }
        ptr += static_cast<size_t>(sCount) * 2u;
        for (uint32_t i = 0u; i < wCount; ++i) {
            rng = rng * 1664525u + 1013904223u;
            const int8_t q = static_cast<int8_t>(static_cast<int32_t>((rng >> 24) % 255u) - 127);
            ptr[i] = static_cast<uint8_t>(q);
        }
        ptr += static_cast<size_t>(wCount);
    } else {
        for (uint32_t i = 0u; i < wCount; ++i) {
            rng = rng * 1664525u + 1013904223u;
            const float val = (static_cast<float>((rng >> 16) & 0xFFFFu) / 65535.0f - 0.5f) * 0.08f;
            writeLe16Host(ptr + static_cast<size_t>(i) * 2u, f32ToF16Host(val));
        }
        ptr += static_cast<size_t>(wCount) * 2u;
    }
    for (uint32_t i = 0u; i < bCount; ++i) {
        rng = rng * 1664525u + 1013904223u;
        const float val = (static_cast<float>((rng >> 16) & 0xFFFFu) / 65535.0f - 0.5f) * 0.12f;
        uint32_t bits = 0u;
        memcpy(&bits, &val, sizeof(bits));
        writeLe32Host(ptr + static_cast<size_t>(i) * 4u, bits);
    }

    const uint32_t crc = bubbleComputeCrc32(buf + 64u, totalBytes - 64u);
    writeLe32Host(buf + 24, crc);
    *outBuf = buf;
    *outSize = totalBytes;
    return true;
}

inline bool buildSyntheticArch5Mabm(
    uint16_t inputSize,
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
    uint8_t** outBuf,
    size_t* outSize) {
    uint32_t wCount = 0u;
    uint32_t bCount = 0u;
    uint32_t sCount = 0u;
    size_t totalBytes = 0u;
    if (bubbleComputeArch5ParamCounts(c0, c1, c2, c3, cb, nBot, cr, outChannels,
                                      inChannels, dAttn, numHeads, quantMode,
                                      &wCount, &bCount, &sCount, &totalBytes) != BUBBLE_STATUS_OK) {
        return false;
    }
    uint8_t* buf = static_cast<uint8_t*>(calloc(totalBytes, 1u));
    if (!buf) return false;

    buf[0] = 'M';
    buf[1] = 'A';
    buf[2] = 'B';
    buf[3] = 'M';
    writeLe32Host(buf + 4, 2u);
    writeLe32Host(buf + 8, BUBBLE_MABM_ARCH_V5_ID);
    writeLe32Host(buf + 12, inputSize);
    writeLe32Host(buf + 16, wCount);
    writeLe32Host(buf + 20, bCount);
    writeLe16Host(buf + 28, c0);
    writeLe16Host(buf + 30, c1);
    writeLe16Host(buf + 32, c2);
    writeLe16Host(buf + 34, c3);
    writeLe16Host(buf + 36, cb);
    writeLe16Host(buf + 38, nBot);
    writeLe16Host(buf + 40, cr);
    writeLe16Host(buf + 42, outChannels);
    writeLe16Host(buf + 44, inChannels);
    writeLe16Host(buf + 46, dAttn);
    writeLe16Host(buf + 48, numHeads);
    writeLe16Host(buf + 50, quantMode);
    writeLe32Host(buf + 52, sCount);

    uint32_t rng = 0x51A7BEEFu ^ (static_cast<uint32_t>(c0) << 12) ^
                   (static_cast<uint32_t>(cb) << 3) ^ static_cast<uint32_t>(inputSize);
    uint8_t* ptr = buf + 64u;
    for (uint32_t i = 0u; i < sCount; ++i) {
        rng = rng * 1664525u + 1013904223u;
        const float sc = 0.0005f + (static_cast<float>((rng >> 16) & 0xFFFFu) / 65535.0f) * 0.0018f;
        writeLe16Host(ptr + static_cast<size_t>(i) * 2u, f32ToF16Host(sc));
    }
    ptr += static_cast<size_t>(sCount) * 2u;
    for (uint32_t i = 0u; i < wCount; ++i) {
        rng = rng * 1664525u + 1013904223u;
        // Symmetric [-127, 127] (never -128).
        const int8_t q = static_cast<int8_t>(static_cast<int32_t>((rng >> 24) % 255u) - 127);
        ptr[i] = static_cast<uint8_t>(q);
    }
    ptr += static_cast<size_t>(wCount);
    for (uint32_t i = 0u; i < bCount; ++i) {
        rng = rng * 1664525u + 1013904223u;
        const float val = (static_cast<float>((rng >> 16) & 0xFFFFu) / 65535.0f - 0.5f) * 0.12f;
        uint32_t bits = 0u;
        memcpy(&bits, &val, sizeof(bits));
        writeLe32Host(ptr + static_cast<size_t>(i) * 4u, bits);
    }

    const uint32_t crc = bubbleComputeCrc32(buf + 64u, totalBytes - 64u);
    writeLe32Host(buf + 24, crc);
    *outBuf = buf;
    *outSize = totalBytes;
    return true;
}

// Helper: run full Stage-3 (extractTightBubbleBoundsWithBarrierV4) + HD GuidedFilter/B-1/Stage-4 cutout.
inline BubbleStatusC runFullStage3And4Pipeline(
    const TestImage& guide,
    const float* inProb,
    const float* inRim,
    const float* inNeckOrNull,
    int32_t S,
    float tapX,
    float tapY,
    float* outProb,
    float* outRim,
    BubbleMaskBoundsC* outBounds,
    TestImage* outFg) {
    const BubbleStatusC s3 = extractTightBubbleBoundsWithBarrierV4(
        inProb, inRim, inNeckOrNull, guide.rgba, guide.stride, S, 0u, 2u,
        tapX, tapY, 0.45f, 4, 1u, 0, 0, S, S, outProb, outRim, outBounds);
    if (s3 != BUBBLE_STATUS_OK) return s3;
    if (!outFg->init(S, S, 0)) return BUBBLE_STATUS_OOM;
    memcpy(outFg->rgba, guide.rgba, static_cast<size_t>(guide.stride) * static_cast<size_t>(S));
    return applyGuidedStickerCutoutRgbaDualClipped(
        guide.rgba, guide.stride, outFg->rgba, outFg->stride,
        nullptr, 0, S, S, outProb, outRim, S,
        0.0f, 0.0f, static_cast<float>(S), static_cast<float>(S),
        4, 4, 3, 4, 2, 0u, outBounds->isDarkBubble,
        0, 0, S, S, nullptr, nullptr);
}

inline size_t queryBubbleAllocatedBytes() {
#if defined(MA_BUBBLE_HAS_ASAN)
    return __sanitizer_get_current_allocated_bytes();
#elif defined(__GLIBC__)
    return mallinfo2().uordblks;
#else
    return 0u;
#endif
}

// Semantic test suite entry points (invoked in deterministic order by main()).
void runBubbleConnectedComponentsSuite();
void runBubbleFloodPriorSuite();
void runBubbleMaskRefineSuite();
void runBubbleUnetInferSuite();
void runBubbleRegressionCorpusSuite();
void runBubbleThreadpoolArenaSuite();

}  // namespace bubble_host_test

#endif  // MA_HOST_BUBBLE_TEST_COMMON_H
