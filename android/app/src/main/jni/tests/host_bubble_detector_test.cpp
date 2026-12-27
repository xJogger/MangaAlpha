/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

#if defined(__clang__)
#pragma clang fp contract(off)
#elif defined(__GNUC__)
#pragma GCC optimize("fp-contract=off")
#else
#pragma STDC FP_CONTRACT OFF
#endif

#include "bubble_detector_core.h"
#include "bubble_micro_unet_core.h"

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

namespace {

int gTestsRun = 0;
int gTestsFailed = 0;

#define CHECK(cond, fmt, ...)                                                      \
    do {                                                                           \
        if (!(cond)) {                                                             \
            fprintf(stderr, "  [FAIL] %s:%d: " fmt "\n", __FILE__, __LINE__,       \
                    ##__VA_ARGS__);                                                \
            return false;                                                          \
        }                                                                          \
    } while (0)

static double nowMs() {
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

static float rectIou(float ax, float ay, float aw, float ah, float bx, float by, float bw, float bh) {
    const float left = ax > bx ? ax : bx;
    const float top = ay > by ? ay : by;
    const float right = (ax + aw) < (bx + bw) ? (ax + aw) : (bx + bw);
    const float bottom = (ay + ah) < (by + bh) ? (ay + ah) : (by + bh);
    if (right <= left || bottom <= top) return 0.0f;
    const float inter = (right - left) * (bottom - top);
    const float uni = aw * ah + bw * bh - inter;
    return uni > 0.0f ? inter / uni : 0.0f;
}

static bool buildStandardBubbleImage(TestImage& img, int32_t outlineGap, bool innerPanel) {
    if (!img.init(400, 320, 245)) return false;
    if (innerPanel) img.outlineRect(20, 20, 360, 280, 6, 10);
    img.ellipse(200, 160, 100, 75, 10, 6);
    img.drawText(200, 160, 4, 3, 10);
    if (outlineGap > 0) img.fillRect(198, 232, outlineGap, 10, 245);
    return true;
}

// 1. White speech bubble with text
static bool testWhiteBubbleWithText() {
    TestImage img;
    CHECK(buildStandardBubbleImage(img, 0, false), "init failed");
    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    BubbleCandidateC out[16];
    int32_t count = 0;
    BubbleStatusC st = detectBubblesRgba(
        img.rgba, img.width, img.height, img.stride,
        static_cast<float>(img.width), static_cast<float>(img.height),
        &cfg, out, 16, &count, nullptr, nullptr);
    CHECK(st == BUBBLE_STATUS_OK, "status=%d", st);
    CHECK(count == 1, "expected 1 bubble, got %d", count);
    CHECK(out[0].kind == BUBBLE_KIND_WHITE, "expected WHITE, got %u", out[0].kind);
    CHECK(out[0].score >= 0.45f, "score too low: %.3f", out[0].score);
    const float overlap = rectIou(out[0].x, out[0].y, out[0].w, out[0].h, 100.0f, 85.0f, 200.0f, 150.0f);
    CHECK(overlap > 0.70f, "IoU too low: %.3f rect=(%.1f,%.1f,%.1f,%.1f)",
          overlap, out[0].x, out[0].y, out[0].w, out[0].h);
    return true;
}

// 2. Black inverted bubble
static bool testDarkInvertedBubble() {
    TestImage img;
    CHECK(img.init(400, 320, 245), "init failed");
    img.ellipse(200, 160, 90, 65, 10, 0);
    img.drawText(200, 160, 4, 3, 245);
    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    BubbleCandidateC out[16];
    int32_t count = 0;
    BubbleStatusC st = detectBubblesRgba(
        img.rgba, img.width, img.height, img.stride,
        static_cast<float>(img.width), static_cast<float>(img.height),
        &cfg, out, 16, &count, nullptr, nullptr);
    CHECK(st == BUBBLE_STATUS_OK, "status=%d", st);
    CHECK(count == 1, "expected 1 dark bubble, got %d", count);
    CHECK(out[0].kind == BUBBLE_KIND_DARK, "expected DARK, got %u", out[0].kind);
    CHECK(out[0].score >= 0.50f, "score too low: %.3f", out[0].score);
    const float overlap = rectIou(out[0].x, out[0].y, out[0].w, out[0].h, 110.0f, 95.0f, 180.0f, 130.0f);
    CHECK(overlap > 0.70f, "dark IoU too low: %.3f", overlap);
    return true;
}

// 3. Rectangular narration box
static bool testNarrationBox() {
    TestImage img;
    CHECK(img.init(400, 320, 245), "init failed");
    img.outlineRect(100, 100, 200, 110, 6, 10);
    img.drawText(200, 155, 5, 2, 10);
    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    BubbleCandidateC out[16];
    int32_t count = 0;
    BubbleStatusC st = detectBubblesRgba(
        img.rgba, img.width, img.height, img.stride,
        static_cast<float>(img.width), static_cast<float>(img.height),
        &cfg, out, 16, &count, nullptr, nullptr);
    CHECK(st == BUBBLE_STATUS_OK, "status=%d", st);
    CHECK(count == 1, "expected 1 narration box, got %d", count);
    CHECK(out[0].kind == BUBBLE_KIND_WHITE, "expected WHITE, got %u", out[0].kind);
    const float overlap = rectIou(out[0].x, out[0].y, out[0].w, out[0].h, 106.0f, 106.0f, 188.0f, 98.0f);
    CHECK(overlap > 0.75f, "narration IoU too low: %.3f", overlap);
    return true;
}

// 4. Outer panel containing bubble is rejected while inner bubble survives
static bool testPanelContainingBubbleRejected() {
    TestImage img;
    CHECK(buildStandardBubbleImage(img, 0, true), "init failed");
    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    BubbleCandidateC out[16];
    int32_t count = 0;
    BubbleStatusC st = detectBubblesRgba(
        img.rgba, img.width, img.height, img.stride,
        static_cast<float>(img.width), static_cast<float>(img.height),
        &cfg, out, 16, &count, nullptr, nullptr);
    CHECK(st == BUBBLE_STATUS_OK, "status=%d", st);
    CHECK(count == 1, "expected 1 inner bubble, got %d", count);
    CHECK(out[0].w < 200.0f, "outer panel leaked: w=%.1f", out[0].w);
    return true;
}

// 5. White clothing with internal folds rejected
static bool testClothingFoldsRejected() {
    TestImage img;
    CHECK(img.init(400, 320, 245), "init failed");
    img.ellipse(200, 160, 90, 70, 10, 6);
    for (int32_t i = 0; i < 7; ++i) {
        img.fillRect(140 + i * 20, 118, 3, 84, 120);
    }
    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    BubbleCandidateC out[16];
    int32_t count = 0;
    BubbleStatusC st = detectBubblesRgba(
        img.rgba, img.width, img.height, img.stride,
        static_cast<float>(img.width), static_cast<float>(img.height),
        &cfg, out, 16, &count, nullptr, nullptr);
    CHECK(st == BUBBLE_STATUS_OK, "status=%d", st);
    CHECK(count == 0, "clothing folds must yield 0 bubbles, got %d", count);
    return true;
}

// 6. 1-3px outline gaps sealed by barrier closing pass
static bool testOutlineGapsSealed() {
    for (int32_t gap = 1; gap <= 3; ++gap) {
        TestImage img;
        CHECK(buildStandardBubbleImage(img, gap, false), "init failed");
        BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
        BubbleCandidateC out[16];
        int32_t count = 0;
        BubbleStatusC st = detectBubblesRgba(
            img.rgba, img.width, img.height, img.stride,
            static_cast<float>(img.width), static_cast<float>(img.height),
            &cfg, out, 16, &count, nullptr, nullptr);
        CHECK(st == BUBBLE_STATUS_OK, "gap=%d status=%d", gap, st);
        CHECK(count == 1, "gap=%d expected 1 bubble, got %d", gap, count);
        CHECK(out[0].kind == BUBBLE_KIND_WHITE, "gap=%d expected WHITE", gap);
    }
    return true;
}

// 7. Tinted color gradient background
static bool testTintedGradientBackground() {
    TestImage img;
    CHECK(img.init(400, 320, 200), "init failed");
    for (int32_t y = 0; y < img.height; ++y) {
        for (int32_t x = 0; x < img.width; ++x) {
            const int32_t v = 180 + static_cast<int32_t>(floor(50.0 * static_cast<double>(x) / img.width + 0.5));
            img.setPixel(x, y,
                         static_cast<uint8_t>(v),
                         static_cast<uint8_t>(v - 12),
                         static_cast<uint8_t>(v - 45),
                         255);
        }
    }
    img.ellipse(200, 160, 100, 75, 20, 6);
    img.drawText(200, 160, 4, 3, 20);
    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    BubbleCandidateC out[16];
    int32_t count = 0;
    BubbleStatusC st = detectBubblesRgba(
        img.rgba, img.width, img.height, img.stride,
        static_cast<float>(img.width), static_cast<float>(img.height),
        &cfg, out, 16, &count, nullptr, nullptr);
    CHECK(st == BUBBLE_STATUS_OK, "status=%d", st);
    CHECK(count == 1, "expected 1 bubble on gradient, got %d", count);
    CHECK(out[0].kind == BUBBLE_KIND_WHITE, "expected WHITE");
    return true;
}

// 8. Long-strip band planning & cross-band overlap deduplication
static bool testLongStripBandsAndDedupe() {
    BubbleBandC bands[BUBBLE_MAX_BANDS];
    int32_t n1 = planBubbleBands(480, 1800, bands, BUBBLE_MAX_BANDS);
    CHECK(n1 >= 2, "expected >= 2 bands for 480x1800, got %d", n1);
    CHECK(bands[0].sy == 0, "first band sy=%d", bands[0].sy);
    CHECK(bands[n1 - 1].sy + bands[n1 - 1].sh >= 1800, "last band ends at %d",
          bands[n1 - 1].sy + bands[n1 - 1].sh);
    CHECK((bands[1].sy - bands[0].sy) < bands[0].sh, "bands must overlap");

    int32_t n2 = planBubbleBands(480, 120000, bands, BUBBLE_MAX_BANDS);
    CHECK(n2 >= 2 && n2 <= BUBBLE_MAX_BANDS, "expected <= 64 bands, got %d", n2);
    CHECK(bands[n2 - 1].sy + bands[n2 - 1].sh >= 120000, "last band ends at %d",
          bands[n2 - 1].sy + bands[n2 - 1].sh);

    // End-to-end 480x1800 strip with a bubble right across the join (y=900) and another at y=1500.
    TestImage strip;
    CHECK(strip.init(480, 1800, 245), "strip init failed");
    strip.ellipse(240, 900, 95, 70, 10, 6);
    strip.drawText(240, 900, 4, 3, 10);
    strip.ellipse(240, 1500, 95, 70, 10, 6);
    strip.drawText(240, 1500, 4, 3, 10);

    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    cfg.maxWorkingSide = 960;
    cfg.readingDirection = BUBBLE_DIR_VERTICAL;
    BubbleCandidateC out[32];
    int32_t count = 0;
    BubbleStatusC st = detectBubblesRgba(
        strip.rgba, strip.width, strip.height, strip.stride,
        480.0f, 1800.0f, &cfg, out, 32, &count, nullptr, nullptr);
    CHECK(st == BUBBLE_STATUS_OK, "status=%d", st);
    CHECK(count == 2, "expected 2 deduped bubbles across bands, got %d", count);
    CHECK(rectIou(out[0].x, out[0].y, out[0].w, out[0].h, 145.0f, 830.0f, 190.0f, 140.0f) > 0.70f,
          "join bubble IoU too low: (%.1f,%.1f,%.1f,%.1f)", out[0].x, out[0].y, out[0].w, out[0].h);
    CHECK(rectIou(out[1].x, out[1].y, out[1].w, out[1].h, 145.0f, 1430.0f, 190.0f, 140.0f) > 0.70f,
          "bottom bubble IoU too low: (%.1f,%.1f,%.1f,%.1f)", out[1].x, out[1].y, out[1].w, out[1].h);
    return true;
}

// 9. Local seed wraps floating text and stays inside page
static bool testLocalSeedFloatingText() {
    TestImage img;
    CHECK(img.init(400, 320, 245), "init failed");
    img.drawText(180, 150, 7, 2, 10);

    BubbleLocalConfigC cfg = bubbleLocalConfigDefault();
    BubbleCandidateC cand;
    BubbleStatusC st = detectLocalBubbleRgba(
        img.rgba, img.width, img.height, img.stride,
        400.0f, 320.0f, 150.0f, 150.0f, &cfg, &cand, nullptr, nullptr);
    CHECK(st == BUBBLE_STATUS_OK, "status=%d", st);
    CHECK(cand.kind == BUBBLE_KIND_LOCAL, "expected LOCAL, got %u", cand.kind);
    CHECK(cand.x < 150.0f && (cand.x + cand.w) > 230.0f, "x span wrong: %.1f..%.1f",
          cand.x, cand.x + cand.w);
    CHECK(cand.y < 150.0f && (cand.y + cand.h) > 180.0f, "y span wrong: %.1f..%.1f",
          cand.y, cand.y + cand.h);
    CHECK(cand.x >= 0.0f && cand.y >= 0.0f, "negative origin");
    CHECK(cand.x + cand.w <= 400.0f && cand.y + cand.h <= 320.0f, "exceeds page bounds");
    return true;
}

// 10. Long-strip local edge clamping (never truncates width) & 256x256 low-mem mode
static bool testLocalEdgeClampAndLowMemMode() {
    const BubbleRegionC b = computeLocalBubbleBounds(330.0f, 1330.0f, 480, 1800, 240, 384, 0.45f);
    CHECK(b.sx == 0 && b.sy == 1090 && b.sw == 480 && b.sh == 480,
          "bounds=(%d,%d,%d,%d) expected (0,1090,480,480)", b.sx, b.sy, b.sw, b.sh);

    TestImage img;
    CHECK(img.init(480, 1800, 245), "init failed");
    const int32_t cx = 330;
    const int32_t cy = 1330;
    img.ellipse(cx, cy, 76, 66, 10, 6);
    img.drawText(cx, cy, 4, 3, 10);

    // Full 768 local working resolution
    BubbleLocalConfigC cfg768 = bubbleLocalConfigDefault();
    cfg768.minRadius = 240;
    cfg768.maxWorkingSide = 768;
    BubbleCandidateC cand768;
    BubbleStatusC st = detectLocalBubbleRgba(
        img.rgba, img.width, img.height, img.stride,
        480.0f, 1800.0f, static_cast<float>(cx), static_cast<float>(cy),
        &cfg768, &cand768, nullptr, nullptr);
    CHECK(st == BUBBLE_STATUS_OK, "768 status=%d", st);
    const float iou768 = rectIou(
        cand768.x, cand768.y, cand768.w, cand768.h,
        static_cast<float>(cx - 76), static_cast<float>(cy - 66), 152.0f, 132.0f);
    CHECK(iou768 > 0.70f, "local 768 IoU too low: %.3f rect=(%.1f,%.1f,%.1f,%.1f)",
          iou768, cand768.x, cand768.y, cand768.w, cand768.h);

    // Ultra-low-memory localOnly 256x256 mode (< 512 KB native peak)
    BubbleLocalConfigC cfg256 = cfg768;
    cfg256.maxWorkingSide = 256;
    BubbleCandidateC cand256;
    st = detectLocalBubbleRgba(
        img.rgba, img.width, img.height, img.stride,
        480.0f, 1800.0f, static_cast<float>(cx), static_cast<float>(cy),
        &cfg256, &cand256, nullptr, nullptr);
    CHECK(st == BUBBLE_STATUS_OK, "256 status=%d", st);
    const float iou256 = rectIou(
        cand256.x, cand256.y, cand256.w, cand256.h,
        static_cast<float>(cx - 76), static_cast<float>(cy - 66), 152.0f, 132.0f);
    CHECK(iou256 > 0.65f, "local 256 IoU too low: %.3f rect=(%.1f,%.1f,%.1f,%.1f)",
          iou256, cand256.x, cand256.y, cand256.w, cand256.h);
    return true;
}

// 11. Reading order: RTL, LTR, VERTICAL
static bool testReadingOrderSorting() {
    const BubbleCandidateC base[3] = {
        {260.0f, 100.0f, 60.0f, 50.0f, 0.8f, BUBBLE_KIND_WHITE},
        {60.0f, 108.0f, 60.0f, 50.0f, 0.8f, BUBBLE_KIND_WHITE},
        {150.0f, 220.0f, 60.0f, 50.0f, 0.8f, BUBBLE_KIND_WHITE},
    };

    BubbleCandidateC rtl[3];
    memcpy(rtl, base, sizeof(base));
    sortBubblesC(rtl, 3, BUBBLE_DIR_RTL);
    CHECK(rtl[0].x == 260.0f && rtl[1].x == 60.0f && rtl[2].x == 150.0f,
          "RTL order wrong: [%.0f, %.0f, %.0f]", rtl[0].x, rtl[1].x, rtl[2].x);

    BubbleCandidateC ltr[3];
    memcpy(ltr, base, sizeof(base));
    sortBubblesC(ltr, 3, BUBBLE_DIR_LTR);
    CHECK(ltr[0].x == 60.0f && ltr[1].x == 260.0f && ltr[2].x == 150.0f,
          "LTR order wrong: [%.0f, %.0f, %.0f]", ltr[0].x, ltr[1].x, ltr[2].x);

    // VERTICAL: strictly top-to-bottom by center y (125 < 133 < 245)
    BubbleCandidateC vert[3];
    memcpy(vert, base, sizeof(base));
    sortBubblesC(vert, 3, BUBBLE_DIR_VERTICAL);
    CHECK(vert[0].y == 100.0f && vert[1].y == 108.0f && vert[2].y == 220.0f,
          "VERTICAL order wrong: [%.0f, %.0f, %.0f]", vert[0].y, vert[1].y, vert[2].y);

    // VERTICAL equal-y tie breaks left-to-right
    BubbleCandidateC vertTie[2] = {
        {260.0f, 100.0f, 60.0f, 50.0f, 0.8f, BUBBLE_KIND_WHITE},
        {60.0f, 100.0f, 60.0f, 50.0f, 0.8f, BUBBLE_KIND_WHITE},
    };
    sortBubblesC(vertTie, 2, BUBBLE_DIR_VERTICAL);
    CHECK(vertTie[0].x == 60.0f && vertTie[1].x == 260.0f, "VERTICAL tie-break wrong");
    return true;
}

// 12. Premultiplied alpha + padded stride + logical scaling + invertLuma polarity fallback
static bool testPremulAlphaStrideLogicalAndInvert() {
    // Transparent background (alpha=0, RGB_pm=0 -> composited onto white=254) + padded stride (+64)
    TestImage img;
    CHECK(img.init(400, 320, 0, 64), "init failed");
    img.fillRect(0, 0, 400, 320, 0, 0);  // fully transparent -> white paper!
    img.ellipse(200, 160, 100, 75, 10, 6);
    img.drawText(200, 160, 4, 3, 10);

    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    BubbleCandidateC out[8];
    int32_t count = 0;
    // Map to 2x logical page space (800 x 640)
    BubbleStatusC st = detectBubblesRgba(
        img.rgba, img.width, img.height, img.stride,
        800.0f, 640.0f, &cfg, out, 8, &count, nullptr, nullptr);
    CHECK(st == BUBBLE_STATUS_OK, "premul status=%d", st);
    CHECK(count == 1, "premul expected 1 bubble, got %d", count);
    const float overlap = rectIou(out[0].x, out[0].y, out[0].w, out[0].h, 200.0f, 170.0f, 400.0f, 300.0f);
    CHECK(overlap > 0.70f, "logical-scaled premul IoU too low: %.3f", overlap);

    // Inverted dark-mode page restored via invertLuma=1
    TestImage inv;
    CHECK(buildStandardBubbleImage(inv, 0, false), "init failed");
    for (int32_t y = 0; y < inv.height; ++y) {
        uint8_t* row = inv.rgba + static_cast<size_t>(y) * static_cast<size_t>(inv.stride);
        for (int32_t x = 0; x < inv.width; ++x) {
            row[x * 4 + 0] = static_cast<uint8_t>(255 - row[x * 4 + 0]);
            row[x * 4 + 1] = static_cast<uint8_t>(255 - row[x * 4 + 1]);
            row[x * 4 + 2] = static_cast<uint8_t>(255 - row[x * 4 + 2]);
        }
    }
    cfg.invertLuma = 1;
    count = 0;
    st = detectBubblesRgba(
        inv.rgba, inv.width, inv.height, inv.stride,
        400.0f, 320.0f, &cfg, out, 8, &count, nullptr, nullptr);
    CHECK(st == BUBBLE_STATUS_OK, "invertLuma status=%d", st);
    CHECK(count == 1, "invertLuma expected 1 bubble, got %d", count);
    CHECK(out[0].kind == BUBBLE_KIND_WHITE, "invertLuma expected WHITE, got %u", out[0].kind);
    return true;
}

struct CancelState {
    int32_t calls;
    int32_t triggerAt;
    double cancelTimestampMs;
};

static bool cancelCallback(void* ctx) {
    CancelState* s = static_cast<CancelState*>(ctx);
    s->calls += 1;
    if (s->calls >= s->triggerAt) {
        if (s->cancelTimestampMs == 0.0) s->cancelTimestampMs = nowMs();
        return true;
    }
    return false;
}

// 13. Cooperative cancellation latency < 1 ms
static bool testCooperativeCancellation() {
    TestImage page;
    CHECK(page.init(1600, 2400, 245), "init failed");
    page.ellipse(500, 600, 180, 130, 10, 8);
    page.drawText(500, 600, 4, 3, 10, 24, 26, 12, 14);

    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    BubbleCandidateC out[16];
    int32_t count = 99;

    // Immediate cancel
    CancelState immediate = {0, 1, 0.0};
    BubbleStatusC st = detectBubblesRgba(
        page.rgba, page.width, page.height, page.stride,
        1600.0f, 2400.0f, &cfg, out, 16, &count, cancelCallback, &immediate);
    CHECK(st == BUBBLE_STATUS_CANCELED, "expected CANCELED, got %d", st);
    CHECK(count == 0, "canceled outCount must be 0, got %d", count);

    // Mid-flight cancel after 8 checks (deep inside Sauvola/CCL/sampling)
    CancelState mid = {0, 8, 0.0};
    st = detectBubblesRgba(
        page.rgba, page.width, page.height, page.stride,
        1600.0f, 2400.0f, &cfg, out, 16, &count, cancelCallback, &mid);
    const double returnMs = nowMs();
    const double cancelLatencyMs = returnMs - mid.cancelTimestampMs;
    CHECK(st == BUBBLE_STATUS_CANCELED, "mid cancel expected CANCELED, got %d", st);
    CHECK(mid.cancelTimestampMs > 0.0, "cancel callback never triggered");
    CHECK(cancelLatencyMs < 1.0, "cancel latency %.3f ms >= 1.0 ms", cancelLatencyMs);
    printf("  [INFO] mid-flight cancel latency = %.4f ms (triggered at check #%d)\n",
           cancelLatencyMs, mid.calls);
    return true;
}

// 14. Edge / invalid input resilience
static bool testInvalidAndEdgeInputs() {
    BubbleCandidateC out[8];
    int32_t count = 0;
    CHECK(detectBubblesRgba(nullptr, 100, 100, 400, 100, 100, nullptr, out, 8, &count, nullptr, nullptr) ==
              BUBBLE_STATUS_INVALID_ARG,
          "null rgba must fail");

    TestImage tiny;
    CHECK(tiny.init(1, 1, 245), "1x1 init failed");
    CHECK(detectBubblesRgba(tiny.rgba, 1, 1, 2, 1, 1, nullptr, out, 8, &count, nullptr, nullptr) ==
              BUBBLE_STATUS_INVALID_ARG,
          "short stride must fail");
    CHECK(detectBubblesRgba(tiny.rgba, 1, 1, 4, 1, 1, nullptr, out, 8, &count, nullptr, nullptr) ==
              BUBBLE_STATUS_OK && count == 0,
          "1x1 page must return 0 bubbles");

    TestImage blank;
    CHECK(blank.init(64, 64, 255), "blank init failed");
    CHECK(detectBubblesRgba(blank.rgba, 64, 64, blank.stride, 64, 64, nullptr, out, 8, &count, nullptr, nullptr) ==
              BUBBLE_STATUS_OK && count == 0,
          "blank white page must return 0 bubbles");

    BubbleLocalConfigC noFb = bubbleLocalConfigDefault();
    noFb.allowFallback = 0;
    BubbleCandidateC localOut;
    CHECK(detectLocalBubbleRgba(blank.rgba, 64, 64, blank.stride, 64, 64, 32, 32,
                                &noFb, &localOut, nullptr, nullptr) == BUBBLE_STATUS_NOT_FOUND,
          "blank local without fallback must return NOT_FOUND");

    // Extreme ROI & local radius boundaries must never trigger signed int32 overflow UB.
    TestImage bubblePage;
    CHECK(buildStandardBubbleImage(bubblePage, 0, false), "bubblePage init failed");

    BubbleDetectConfigC overflowRoi = bubbleDetectConfigDefault();
    overflowRoi.roiX = INT32_MAX - 10;
    overflowRoi.roiW = 100;
    overflowRoi.roiY = INT32_MAX - 10;
    overflowRoi.roiH = 100;
    count = 99;
    CHECK(detectBubblesRgba(bubblePage.rgba, bubblePage.width, bubblePage.height, bubblePage.stride,
                            static_cast<float>(bubblePage.width), static_cast<float>(bubblePage.height),
                            &overflowRoi, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "INT32_MAX ROI overflow must return OK");
    CHECK(count == 0, "out-of-bounds INT32_MAX ROI must yield 0 bubbles, got %d", count);

    BubbleDetectConfigC fullSpanRoi = bubbleDetectConfigDefault();
    fullSpanRoi.roiX = -50;
    fullSpanRoi.roiW = INT32_MAX;
    fullSpanRoi.roiY = -50;
    fullSpanRoi.roiH = INT32_MAX;
    count = 0;
    CHECK(detectBubblesRgba(bubblePage.rgba, bubblePage.width, bubblePage.height, bubblePage.stride,
                            static_cast<float>(bubblePage.width), static_cast<float>(bubblePage.height),
                            &fullSpanRoi, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "negative roiX + INT32_MAX roiW must clamp cleanly");
    CHECK(count == 1, "full-span clamped ROI must still detect 1 bubble, got %d", count);

    const BubbleRegionC hugeRadius = computeLocalBubbleBounds(
        200.0f, 160.0f, 400, 320, INT32_MAX, INT32_MAX, 0.45f);
    CHECK(hugeRadius.sx == 0 && hugeRadius.sy == 0 && hugeRadius.sw == 400 && hugeRadius.sh == 320,
          "INT32_MAX radius must clamp to full image, got (%d,%d,%d,%d)",
          hugeRadius.sx, hugeRadius.sy, hugeRadius.sw, hugeRadius.sh);

    const BubbleRegionC extremePoint = computeLocalBubbleBounds(
        1e30f, -1e30f, 400, 320, 100, 100, 0.45f);
    CHECK(extremePoint.sx == 200 && extremePoint.sy == 0 && extremePoint.sw == 200 && extremePoint.sh == 200,
          "extreme float coordinates must clamp cleanly, got (%d,%d,%d,%d)",
          extremePoint.sx, extremePoint.sy, extremePoint.sw, extremePoint.sh);

    // applyStickerAlphaPremulRgba must reject oversized width/height/pixels BEFORE computing width * 4
    // so large widths like 0x20000001 cannot trigger signed int32 overflow UB.
    uint8_t dummyRgba[16] = {200u, 150u, 100u, 255u, 0u};
    uint8_t dummyAlpha[4] = {0u, 128u, 255u, 255u};
    CHECK(applyStickerAlphaPremulRgba(dummyRgba, 4, dummyAlpha, 0x20000001, 1) == BUBBLE_STATUS_INVALID_ARG,
          "applyStickerAlphaPremulRgba must reject width=0x20000001 without width*4 UB");
    CHECK(applyStickerAlphaPremulRgba(dummyRgba, 4, dummyAlpha, INT32_MAX, 1) == BUBBLE_STATUS_INVALID_ARG,
          "applyStickerAlphaPremulRgba must reject width=INT32_MAX");
    CHECK(applyStickerAlphaPremulRgba(dummyRgba, 16388, dummyAlpha, 4097, 1) == BUBBLE_STATUS_INVALID_ARG,
          "applyStickerAlphaPremulRgba must reject width > kMaxGuidedDim");
    CHECK(applyStickerAlphaPremulRgba(dummyRgba, 4, dummyAlpha, 1, 4097) == BUBBLE_STATUS_INVALID_ARG,
          "applyStickerAlphaPremulRgba must reject height > kMaxGuidedDim");
    CHECK(applyStickerAlphaPremulRgba(dummyRgba, 4096 * 4, dummyAlpha, 4096, 1025) == BUBBLE_STATUS_INVALID_ARG,
          "applyStickerAlphaPremulRgba must reject width*height > kMaxGuidedPixels");
    CHECK(applyStickerAlphaPremulRgba(dummyRgba, 3, dummyAlpha, 1, 1) == BUBBLE_STATUS_INVALID_ARG,
          "applyStickerAlphaPremulRgba must reject short stride");
    CHECK(applyStickerAlphaPremulRgba(nullptr, 4, dummyAlpha, 1, 1) == BUBBLE_STATUS_INVALID_ARG &&
              applyStickerAlphaPremulRgba(dummyRgba, 4, nullptr, 1, 1) == BUBBLE_STATUS_INVALID_ARG,
          "applyStickerAlphaPremulRgba must reject null buffers");
    CHECK(applyStickerAlphaPremulRgba(dummyRgba, 4, dummyAlpha, 1, 1) == BUBBLE_STATUS_OK &&
              dummyRgba[0] == 0u && dummyRgba[1] == 0u && dummyRgba[2] == 0u && dummyRgba[3] == 0u,
          "applyStickerAlphaPremulRgba valid 1x1 alpha=0 must zero RGBA cleanly");
    return true;
}

// 15. 1600x2400 realistic multi-bubble synthetic page + host timing benchmark
static bool testFullPage1600x2400AndBenchmark() {
    TestImage page;
    CHECK(page.init(1600, 2400, 245), "1600x2400 init failed");

    // Two large panel frames (must be rejected)
    page.outlineRect(60, 60, 1480, 1100, 12, 10);
    page.outlineRect(60, 1220, 1480, 1120, 12, 10);

    // Bubble 1 (top-right white speech bubble, RTL #1)
    page.ellipse(1180, 420, 220, 165, 10, 10);
    page.drawText(1180, 420, 4, 3, 10, 26, 28, 14, 16);

    // Bubble 2 (top-left white speech bubble with 2px-equivalent gap, RTL #2)
    page.ellipse(420, 460, 210, 160, 10, 10);
    page.drawText(420, 460, 4, 3, 10, 26, 28, 14, 16);
    page.fillRect(418, 610, 4, 20, 245);

    // Decoy clothing torso with shaded internal folds in bottom-left panel (must be rejected)
    for (int32_t y = 1430; y <= 2130; ++y) {
        const double dy = static_cast<double>(y - 1780) / 350.0;
        for (int32_t x = 90; x <= 830; ++x) {
            const double dx = static_cast<double>(x - 460) / 370.0;
            if (dx * dx + dy * dy <= 1.0) {
                const uint8_t shade = static_cast<uint8_t>(170 + (x - 90) * 70 / 740);
                page.setPixel(x, y, shade, shade, shade, 255);
            }
        }
    }
    page.ellipse(460, 1780, 370, 350, 10, 10);
    for (int32_t i = 0; i < 7; ++i) {
        page.fillRect(230 + i * 74, 1560, 10, 440, 120);
    }

    // Bubble 3 (middle-right rectangular narration box, RTL #3)
    page.outlineRect(920, 1340, 480, 240, 10, 10);
    page.drawText(1160, 1460, 5, 2, 10, 26, 28, 14, 16);

    // Bubble 4 (bottom-right black inverted bubble, RTL #4)
    page.ellipse(1160, 1980, 220, 155, 10, 0);
    page.drawText(1160, 1980, 4, 3, 245, 26, 28, 14, 16);

    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    cfg.maxWorkingSide = 960;
    cfg.readingDirection = BUBBLE_DIR_RTL;

    BubbleCandidateC out[32];
    int32_t count = 0;

    // Warmup + correctness verification
    BubbleStatusC st = detectBubblesRgba(
        page.rgba, page.width, page.height, page.stride,
        1600.0f, 2400.0f, &cfg, out, 32, &count, nullptr, nullptr);
    CHECK(st == BUBBLE_STATUS_OK, "1600x2400 status=%d", st);
    CHECK(count == 4, "expected 4 bubbles on 1600x2400 page, got %d", count);
    CHECK(out[0].kind == BUBBLE_KIND_WHITE && out[0].x > 900.0f && out[0].y < 500.0f,
          "RTL #1 mismatch: (%.1f,%.1f,%.1f,%.1f) kind=%u", out[0].x, out[0].y, out[0].w, out[0].h, out[0].kind);
    CHECK(out[1].kind == BUBBLE_KIND_WHITE && out[1].x < 400.0f && out[1].y < 500.0f,
          "RTL #2 mismatch: (%.1f,%.1f,%.1f,%.1f) kind=%u", out[1].x, out[1].y, out[1].w, out[1].h, out[1].kind);
    CHECK(out[2].kind == BUBBLE_KIND_WHITE && out[2].y > 1250.0f && out[2].y < 1650.0f,
          "RTL #3 narration mismatch: (%.1f,%.1f,%.1f,%.1f) kind=%u", out[2].x, out[2].y, out[2].w, out[2].h, out[2].kind);
    CHECK(out[3].kind == BUBBLE_KIND_DARK && out[3].y > 1750.0f,
          "RTL #4 dark mismatch: (%.1f,%.1f,%.1f,%.1f) kind=%u", out[3].x, out[3].y, out[3].w, out[3].h, out[3].kind);

    // Benchmark full-page 1600x2400 (maxWorkingSide=960 -> 640x960)
    const int kFullRuns = 10;
    double fullMin = 1e9;
    double fullSum = 0.0;
    for (int i = 0; i < kFullRuns; ++i) {
        const double t0 = nowMs();
        st = detectBubblesRgba(
            page.rgba, page.width, page.height, page.stride,
            1600.0f, 2400.0f, &cfg, out, 32, &count, nullptr, nullptr);
        const double dt = nowMs() - t0;
        CHECK(st == BUBBLE_STATUS_OK && count == 4, "bench run failed");
        if (dt < fullMin) fullMin = dt;
        fullSum += dt;
    }

    // Benchmark local ROI (768 and 256 low-memory mode)
    BubbleLocalConfigC localCfg768 = bubbleLocalConfigDefault();
    localCfg768.maxWorkingSide = 768;
    BubbleLocalConfigC localCfg256 = bubbleLocalConfigDefault();
    localCfg256.maxWorkingSide = 256;
    BubbleCandidateC localCand;

    // Warmup
    CHECK(detectLocalBubbleRgba(page.rgba, page.width, page.height, page.stride,
                                1600.0f, 2400.0f, 1180.0f, 420.0f,
                                &localCfg768, &localCand, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "local 768 warmup failed");
    CHECK(rectIou(localCand.x, localCand.y, localCand.w, localCand.h, 960.0f, 255.0f, 440.0f, 330.0f) > 0.70f,
          "local 768 1600x2400 IoU too low");

    const int kLocalRuns = 20;
    double local768Min = 1e9;
    double local768Sum = 0.0;
    for (int i = 0; i < kLocalRuns; ++i) {
        const double t0 = nowMs();
        st = detectLocalBubbleRgba(
            page.rgba, page.width, page.height, page.stride,
            1600.0f, 2400.0f, 1180.0f, 420.0f,
            &localCfg768, &localCand, nullptr, nullptr);
        const double dt = nowMs() - t0;
        CHECK(st == BUBBLE_STATUS_OK, "local 768 bench failed");
        if (dt < local768Min) local768Min = dt;
        local768Sum += dt;
    }

    double local256Min = 1e9;
    double local256Sum = 0.0;
    for (int i = 0; i < kLocalRuns; ++i) {
        const double t0 = nowMs();
        st = detectLocalBubbleRgba(
            page.rgba, page.width, page.height, page.stride,
            1600.0f, 2400.0f, 1180.0f, 420.0f,
            &localCfg256, &localCand, nullptr, nullptr);
        const double dt = nowMs() - t0;
        CHECK(st == BUBBLE_STATUS_OK, "local 256 bench failed");
        if (dt < local256Min) local256Min = dt;
        local256Sum += dt;
    }
    CHECK(rectIou(localCand.x, localCand.y, localCand.w, localCand.h, 960.0f, 255.0f, 440.0f, 330.0f) > 0.70f,
          "local 256 1600x2400 IoU too low");

    printf("  [BENCH] 1600x2400 full-page (maxWorkingSide=960 -> 640x960): avg=%.2f ms, min=%.2f ms (%d runs)\n",
           fullSum / kFullRuns, fullMin, kFullRuns);
    printf("  [BENCH] 1600x2400 local ROI (maxWorkingSide=768 -> 768x768): avg=%.2f ms, min=%.2f ms (%d runs)\n",
           local768Sum / kLocalRuns, local768Min, kLocalRuns);
    printf("  [BENCH] 1600x2400 local ROI (maxWorkingSide=256 -> 256x256): avg=%.2f ms, min=%.2f ms (%d runs)\n",
           local256Sum / kLocalRuns, local256Min, kLocalRuns);
    return true;
}

static uint8_t* readFileBytes(const char* const* candidatePaths, int pathCount, size_t* outSize) {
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

static bool parseJsonIntAfterKey(const char* json, const char* key, int32_t* outVal) {
    const char* p = strstr(json, key);
    if (!p) return false;
    p += strlen(key);
    while (*p && (*p == ' ' || *p == '\t' || *p == '\n' || *p == '\r' || *p == ':')) ++p;
    char* end = nullptr;
    long v = strtol(p, &end, 10);
    if (end == p) return false;
    *outVal = static_cast<int32_t>(v);
    return true;
}

static bool parseJson2DGridU8(const char* json, const char* key, int32_t rows, int32_t cols, uint8_t* outGrid) {
    const char* p = strstr(json, key);
    if (!p) return false;
    p = strchr(p, '[');
    if (!p) return false;
    int32_t count = 0;
    const int32_t total = rows * cols;
    while (*p && count < total) {
        if (*p >= '0' && *p <= '9') {
            char* end = nullptr;
            long v = strtol(p, &end, 10);
            if (end == p || v < 0 || v > 255) return false;
            outGrid[count++] = static_cast<uint8_t>(v);
            p = end;
        } else {
            ++p;
        }
    }
    return count == total;
}

static bool parseJsonHexU32AfterKey(const char* json, const char* key, uint32_t* outVal) {
    const char* p = strstr(json, key);
    if (!p) return false;
    p += strlen(key);
    while (*p && (*p == ' ' || *p == '\t' || *p == '\n' || *p == '\r' || *p == ':' || *p == '"')) ++p;
    char* end = nullptr;
    unsigned long v = strtoul(p, &end, 16);
    if (end == p) return false;
    *outVal = static_cast<uint32_t>(v);
    return true;
}

static bool buildAnalyticGoldenInputForModel(uint32_t size, uint32_t inChannels, float* inpOut) {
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

// 16. BubbleMicroUNet .mabm v2/v3/v4 golden parity (all 3 heads <= 1 LSB) + Guided Filter golden parity (0 LSB)
static bool testMicroUNetAndGuidedFilterGoldenParity() {
    static const char* kMabmPaths[] = {
        "android/app/src/standard/assets/bubble_micro_unet_v2.mabm",
        "app/src/standard/assets/bubble_micro_unet_v2.mabm",
        "../app/src/standard/assets/bubble_micro_unet_v2.mabm",
        "../../standard/assets/bubble_micro_unet_v2.mabm",
    };
    static const char* kGoldenPaths[] = {
        "tests/fixtures/manga-bubble-mask-golden.json",
        "../tests/fixtures/manga-bubble-mask-golden.json",
        "../../tests/fixtures/manga-bubble-mask-golden.json",
        "../../../../../tests/fixtures/manga-bubble-mask-golden.json",
    };

    size_t mabmSize = 0u;
    uint8_t* mabmBytes = readFileBytes(kMabmPaths, 4, &mabmSize);
    CHECK(mabmBytes != nullptr, "unable to locate bubble_micro_unet_v2.mabm");
    CHECK(mabmSize >= BUBBLE_MABM_HEADER_BYTES, "unexpected .mabm size %zu", mabmSize);

    size_t goldenSize = 0u;
    uint8_t* goldenBytes = readFileBytes(kGoldenPaths, 4, &goldenSize);
    CHECK(goldenBytes != nullptr, "unable to locate tests/fixtures/manga-bubble-mask-golden.json");
    const char* goldenJson = reinterpret_cast<const char*>(goldenBytes);

    int32_t schemaVersion = 0;
    int32_t modelBytesJson = 0;
    uint32_t expectedCrc32 = 0u;
    uint8_t expectedGrid16[256];
    uint8_t expectedRimGrid16[256];
    uint8_t expectedNeckGrid16[256];
    uint8_t expectedGf8[64];
    int32_t expectedFgArea = 0;
    int32_t expectedRimArea = 0;
    int32_t expectedNeckArea = 0;
    CHECK(parseJsonIntAfterKey(goldenJson, "\"schemaVersion\"", &schemaVersion) && schemaVersion == 2,
          "expected schemaVersion == 2, got %d", schemaVersion);
    CHECK(parseJsonIntAfterKey(goldenJson, "\"modelBytes\"", &modelBytesJson) &&
              modelBytesJson == static_cast<int32_t>(mabmSize),
          "expected modelBytes == %zu, got %d", mabmSize, modelBytesJson);
    CHECK(parseJsonHexU32AfterKey(goldenJson, "\"crc32Hex\"", &expectedCrc32),
          "failed to parse crc32Hex");
    CHECK(parseJson2DGridU8(goldenJson, "\"expectedGrid16x16U8\"", 16, 16, expectedGrid16),
          "failed to parse expectedGrid16x16U8");
    CHECK(parseJsonIntAfterKey(goldenJson, "\"expectedForegroundArea\"", &expectedFgArea),
          "failed to parse expectedForegroundArea");
    CHECK(parseJson2DGridU8(goldenJson, "\"expectedGrid8x8U8\"", 8, 8, expectedGf8),
          "failed to parse expectedGrid8x8U8");

    const bool isV4Golden = (strstr(goldenJson, "\"analytic_oval_strokes_v4\"") != nullptr);
    const bool isV3Golden = (strstr(goldenJson, "\"analytic_oval_strokes_v3\"") != nullptr);
    const bool isV22Golden = (strstr(goldenJson, "\"analytic_oval_strokes_v2_2\"") != nullptr);
    CHECK(isV4Golden || isV3Golden || isV22Golden,
          "expected analytic_oval_strokes_v4/v3/v2_2 golden fixture");

    BubbleMicroUNetModelC model;
    bubbleMicroUNetModelInit(&model);
    BubbleMicroUNetArenaC arena;
    bubbleMicroUNetArenaInit(&arena);

    const BubbleStatusC loadSt = bubbleMicroUNetModelLoad(&model, mabmBytes, mabmSize);
    CHECK(loadSt == BUBBLE_STATUS_OK, "model load failed: %d", loadSt);
    CHECK(model.loaded == 1u && model.crc32 == expectedCrc32,
          "unexpected CRC32 0x%08x (expected 0x%08x)", model.crc32, expectedCrc32);
    const uint32_t S = model.inputSize;
    const size_t hw = static_cast<size_t>(S) * static_cast<size_t>(S);
    const uint32_t inCh = model.inChannels;
    CHECK(S == 256u || S == 320u || S == 384u, "unexpected golden inputSize %u", S);
    const bool expectDualRim = (model.outChannels >= 2u);
    const bool expectTripleNeck = (model.outChannels >= 3u);
    if (expectDualRim) {
        CHECK(parseJson2DGridU8(goldenJson, "\"expectedRimGrid16x16U8\"", 16, 16, expectedRimGrid16),
              "failed to parse expectedRimGrid16x16U8 for multi-head model");
        CHECK(parseJsonIntAfterKey(goldenJson, "\"expectedRimArea\"", &expectedRimArea),
              "failed to parse expectedRimArea for multi-head model");
    }
    if (expectTripleNeck) {
        CHECK(parseJson2DGridU8(goldenJson, "\"expectedNeckGrid16x16U8\"", 16, 16, expectedNeckGrid16),
              "failed to parse expectedNeckGrid16x16U8 for 3-head model");
        CHECK(parseJsonIntAfterKey(goldenJson, "\"expectedNeckArea\"", &expectedNeckArea),
              "failed to parse expectedNeckArea for 3-head model");
    }

    float* inp = static_cast<float*>(malloc(static_cast<size_t>(inCh) * hw * sizeof(float)));
    float* prob = static_cast<float*>(malloc(hw * sizeof(float)));
    float* rimProb = static_cast<float*>(malloc(hw * sizeof(float)));
    float* neckProb = static_cast<float*>(malloc(hw * sizeof(float)));
    CHECK(inp != nullptr && prob != nullptr && rimProb != nullptr && neckProb != nullptr, "alloc failed");

    CHECK(buildAnalyticGoldenInputForModel(S, inCh, inp), "buildAnalyticGoldenInputForModel failed");
    const float* chT = inp + 3u * hw;
    const int32_t cxI = static_cast<int32_t>(floorf(128.0f * (static_cast<float>(S) / 256.0f) + 0.5f));
    const int32_t cyI = static_cast<int32_t>(floorf(124.0f * (static_cast<float>(S) / 256.0f) + 0.5f));
    CHECK(chT[static_cast<size_t>(cyI) * S + static_cast<size_t>(cxI)] >= 0.99f,
          "Ch3 center tap should include cavHint (~1.0), got %.4f",
          chT[static_cast<size_t>(cyI) * S + static_cast<size_t>(cxI)]);
    CHECK(chT[8u * S + 8u] < 0.15f, "Ch3 outer corner should not receive cavHint, got %.4f",
          chT[8u * S + 8u]);
    if (inCh == 5u) {
        const float* ch4 = inp + 4u * hw;
        CHECK(ch4[static_cast<size_t>(cyI) * S + static_cast<size_t>(cxI)] >= 0.999f,
              "Ch4 geodesic at tap must equal 1.0, got %.4f",
              ch4[static_cast<size_t>(cyI) * S + static_cast<size_t>(cxI)]);
        CHECK(ch4[8u * S + 8u] < 0.25f, "Ch4 geodesic outside oval border must decay strongly, got %.4f",
              ch4[8u * S + 8u]);
    }

    const double t0 = nowMs();
    const BubbleStatusC fwdSt = bubbleMicroUNetForwardV4(
        &model, &arena, inp, prob,
        expectDualRim ? rimProb : nullptr,
        expectTripleNeck ? neckProb : nullptr,
        nullptr, nullptr, nullptr, 0);
    const double dtMs = nowMs() - t0;
    CHECK(fwdSt == BUBBLE_STATUS_OK, "forward pass failed: %d", fwdSt);

    for (size_t i = 0u; i < hw; ++i) {
        CHECK(isfinite(prob[i]) && prob[i] >= 0.0f && prob[i] <= 1.0f,
              "non-finite or out-of-range forward output at %zu: %.6f", i, prob[i]);
        if (expectDualRim) {
            CHECK(isfinite(rimProb[i]) && rimProb[i] >= 0.0f && rimProb[i] <= 1.0f,
                  "non-finite or out-of-range rim output at %zu: %.6f", i, rimProb[i]);
        }
        if (expectTripleNeck) {
            CHECK(isfinite(neckProb[i]) && neckProb[i] >= 0.0f && neckProb[i] <= 1.0f,
                  "non-finite or out-of-range neck output at %zu: %.6f", i, neckProb[i]);
        }
    }

    {
        const int32_t stride16 = static_cast<int32_t>(S / 16u);
        const int32_t off16 = stride16 / 2;
        int32_t maxAbsDiff = 0;
        int32_t inter16 = 0;
        int32_t union16 = 0;
        for (int32_t r = 0; r < 16; ++r) {
            for (int32_t c = 0; c < 16; ++c) {
                const float p = prob[static_cast<size_t>(off16 + r * stride16) * S + static_cast<size_t>(off16 + c * stride16)];
                const int32_t actualU8 = static_cast<int32_t>(floorf(p * 255.0f + 0.5f));
                const int32_t expU8 = static_cast<int32_t>(expectedGrid16[r * 16 + c]);
                const int32_t diff = abs(actualU8 - expU8);
                if (diff > maxAbsDiff) maxAbsDiff = diff;
                const bool aBin = actualU8 >= 128;
                const bool eBin = expU8 >= 128;
                if (aBin && eBin) ++inter16;
                if (aBin || eBin) ++union16;
            }
        }
        const double gridIou = union16 > 0 ? static_cast<double>(inter16) / static_cast<double>(union16) : 0.0;

        int32_t fgArea = 0;
        for (size_t i = 0u; i < hw; ++i) {
            if (prob[i] >= 0.5f) ++fgArea;
        }
        const int32_t areaDelta = abs(fgArea - expectedFgArea);
        const double areaRatio = expectedFgArea > 0 ? (1.0 - static_cast<double>(areaDelta) / static_cast<double>(expectedFgArea)) : 1.0;

        printf("  [GOLDEN] BubbleMicroUNet arch=%u S=%u inCh=%u outCh=%u quant=%u: maxAbsErr=%d LSB, grid16_IoU=%.6f, fgArea=%d (expected=%d, match=%.6f), time=%.2f ms\n",
               model.archId, S, inCh, model.outChannels, model.quantMode, maxAbsDiff, gridIou, fgArea, expectedFgArea, areaRatio, dtMs);

        CHECK(maxAbsDiff <= 1, "BubbleMicroUNet sticker maxAbsDiff=%d > 1 LSB", maxAbsDiff);
        CHECK(gridIou >= 0.999, "BubbleMicroUNet sticker binary IoU=%.6f < 0.999", gridIou);
        CHECK(areaDelta <= 4, "BubbleMicroUNet fgArea drift=%d > 4 (got %d vs expected %d)", areaDelta, fgArea, expectedFgArea);

        if (expectDualRim) {
            int32_t rimMaxAbsDiff = 0;
            int32_t rimArea = 0;
            for (int32_t r = 0; r < 16; ++r) {
                for (int32_t c = 0; c < 16; ++c) {
                    const float p = rimProb[static_cast<size_t>(off16 + r * stride16) * S + static_cast<size_t>(off16 + c * stride16)];
                    const int32_t actualU8 = static_cast<int32_t>(floorf(p * 255.0f + 0.5f));
                    const int32_t expU8 = static_cast<int32_t>(expectedRimGrid16[r * 16 + c]);
                    const int32_t diff = abs(actualU8 - expU8);
                    if (diff > rimMaxAbsDiff) rimMaxAbsDiff = diff;
                }
            }
            for (size_t i = 0u; i < hw; ++i) {
                if (rimProb[i] >= 0.5f) ++rimArea;
            }
            const int32_t rimAreaDelta = abs(rimArea - expectedRimArea);
            printf("  [GOLDEN] BubbleMicroUNet Ch1 own_rim: maxAbsErr=%d LSB, rimArea=%d (expected=%d)\n",
                   rimMaxAbsDiff, rimArea, expectedRimArea);
            CHECK(rimMaxAbsDiff <= 1, "BubbleMicroUNet own_rim maxAbsDiff=%d > 1 LSB", rimMaxAbsDiff);
            CHECK(rimAreaDelta <= 4, "BubbleMicroUNet rimArea drift=%d > 4 (got %d vs expected %d)",
                  rimAreaDelta, rimArea, expectedRimArea);
        }
        if (expectTripleNeck) {
            int32_t neckMaxAbsDiff = 0;
            int32_t neckArea = 0;
            for (int32_t r = 0; r < 16; ++r) {
                for (int32_t c = 0; c < 16; ++c) {
                    const float p = neckProb[static_cast<size_t>(off16 + r * stride16) * S + static_cast<size_t>(off16 + c * stride16)];
                    const int32_t actualU8 = static_cast<int32_t>(floorf(p * 255.0f + 0.5f));
                    const int32_t expU8 = static_cast<int32_t>(expectedNeckGrid16[r * 16 + c]);
                    const int32_t diff = abs(actualU8 - expU8);
                    if (diff > neckMaxAbsDiff) neckMaxAbsDiff = diff;
                }
            }
            for (size_t i = 0u; i < hw; ++i) {
                if (neckProb[i] >= 0.5f) ++neckArea;
            }
            const int32_t neckAreaDelta = abs(neckArea - expectedNeckArea);
            printf("  [GOLDEN] BubbleMicroUNet Ch2 neck_wall: maxAbsErr=%d LSB, neckArea=%d (expected=%d)\n",
                   neckMaxAbsDiff, neckArea, expectedNeckArea);
            CHECK(neckMaxAbsDiff <= 1, "BubbleMicroUNet neck_wall maxAbsDiff=%d > 1 LSB", neckMaxAbsDiff);
            CHECK(neckAreaDelta <= 4, "BubbleMicroUNet neckArea drift=%d > 4 (got %d vs expected %d)",
                  neckAreaDelta, neckArea, expectedNeckArea);
        }
    }
    free(neckProb);

    // Fast Guided Filter golden fixture (64x64, r=4, eps=1e-3 -> 8x8 checkpoints)
    float gfGuide[64 * 64];
    float gfProb[64 * 64];
    uint8_t gfOut[64 * 64];
    for (int32_t y = 0; y < 64; ++y) {
        const float dy = (static_cast<float>(y) - 32.0f) / 22.0f;
        for (int32_t x = 0; x < 64; ++x) {
            const float dx = (static_cast<float>(x) - 32.0f) / 18.0f;
            const float d2 = dx * dx + dy * dy;
            const int32_t idx = y * 64 + x;
            gfGuide[idx] = (d2 >= 0.85f && d2 <= 1.15f) ? 0.05f : 0.96f;
            float p = 1.0f - (d2 - 0.75f) * 1.1f;
            if (p < 0.0f) p = 0.0f;
            if (p > 1.0f) p = 1.0f;
            gfProb[idx] = p;
        }
    }
    const BubbleStatusC gfSt = guidedFilterSnapMaskToNativeCrop(
        gfGuide, gfProb, 64, 64, 4, 1.0e-3f, gfOut, nullptr, nullptr);
    CHECK(gfSt == BUBBLE_STATUS_OK, "guidedFilter failed: %d", gfSt);

    int32_t gfMaxErr = 0;
    for (int32_t r = 0; r < 8; ++r) {
        for (int32_t c = 0; c < 8; ++c) {
            const int32_t act = static_cast<int32_t>(gfOut[(4 + r * 8) * 64 + (4 + c * 8)]);
            const int32_t exp = static_cast<int32_t>(expectedGf8[r * 8 + c]);
            const int32_t diff = abs(act - exp);
            if (diff > gfMaxErr) gfMaxErr = diff;
        }
    }
    printf("  [GOLDEN] GuidedFilter 64x64->8x8: maxAbsErr=%d LSB\n", gfMaxErr);
    CHECK(gfMaxErr <= 1, "GuidedFilter maxAbsErr=%d > 1 LSB", gfMaxErr);

    free(inp);
    free(prob);
    free(rimProb);
    free(mabmBytes);
    free(goldenBytes);
    bubbleMicroUNetArenaFree(&arena);
    bubbleMicroUNetModelFree(&model);
    return true;
}

// 17. Malformed / truncated / CRC-corrupted .mabm safety + FP16 unpack + epoch cancel
static bool testMabmSafetyValidationAndEpochCancel() {
    // IEEE-754 FP16 edge cases
    CHECK(bubbleUnpackFp16ToFloat(0x0000u) == 0.0f, "+0 failed");
    CHECK(signbit(bubbleUnpackFp16ToFloat(0x8000u)) != 0, "-0 sign failed");
    CHECK(bubbleUnpackFp16ToFloat(0x3C00u) == 1.0f, "1.0 failed");
    CHECK(bubbleUnpackFp16ToFloat(0xC000u) == -2.0f, "-2.0 failed");
    CHECK(fabsf(bubbleUnpackFp16ToFloat(0x0001u) - ldexpf(1.0f, -24)) < 1e-12f, "min subnormal failed");
    CHECK(fabsf(bubbleUnpackFp16ToFloat(0x03FFu) - (1023.0f * ldexpf(1.0f, -24))) < 1e-10f, "max subnormal failed");
    CHECK(fabsf(bubbleUnpackFp16ToFloat(0x0400u) - ldexpf(1.0f, -14)) < 1e-10f, "min normal failed");
    CHECK(bubbleUnpackFp16ToFloat(0x7BFFu) == 65504.0f, "max finite failed");

    static const char* kMabmPaths[] = {
        "android/app/src/standard/assets/bubble_micro_unet_v2.mabm",
        "app/src/standard/assets/bubble_micro_unet_v2.mabm",
        "../app/src/standard/assets/bubble_micro_unet_v2.mabm",
        "../../standard/assets/bubble_micro_unet_v2.mabm",
    };
    size_t mabmSize = 0u;
    uint8_t* validBytes = readFileBytes(kMabmPaths, 4, &mabmSize);
    CHECK(validBytes != nullptr && mabmSize >= BUBBLE_MABM_HEADER_BYTES, "load valid .mabm failed");

    BubbleMicroUNetModelC model;
    bubbleMicroUNetModelInit(&model);

    // Null / truncated / oversized rejected safely
    CHECK(bubbleMicroUNetModelLoad(&model, nullptr, mabmSize) == BUBBLE_STATUS_INVALID_ARG, "null rejected");
    CHECK(bubbleMicroUNetModelLoad(&model, validBytes, 64u) == BUBBLE_STATUS_INVALID_ARG, "truncated rejected");
    CHECK(bubbleMicroUNetModelLoad(&model, validBytes, mabmSize - 1u) == BUBBLE_STATUS_INVALID_ARG, "short rejected");
    CHECK(model.loaded == 0u, "model must remain unloaded");

    // Corrupted magic rejected
    uint8_t* badBuf = static_cast<uint8_t*>(malloc(mabmSize));
    CHECK(badBuf != nullptr, "alloc failed");
    memcpy(badBuf, validBytes, mabmSize);
    badBuf[0] = 'X';
    CHECK(bubbleMicroUNetModelLoad(&model, badBuf, mabmSize) == BUBBLE_STATUS_INVALID_ARG, "bad magic rejected");

    // Corrupted payload CRC mismatch rejected
    memcpy(badBuf, validBytes, mabmSize);
    badBuf[mabmSize - 1u] ^= 0x01u;
    CHECK(bubbleMicroUNetModelLoad(&model, badBuf, mabmSize) == BUBBLE_STATUS_INVALID_ARG, "bad crc rejected");
    CHECK(model.loaded == 0u, "model must stay unloaded on bad crc");

    // Valid load then test epoch cooperative cancellation
    CHECK(bubbleMicroUNetModelLoad(&model, validBytes, mabmSize) == BUBBLE_STATUS_OK, "valid load failed");
    const size_t cHw = static_cast<size_t>(model.inputSize) * static_cast<size_t>(model.inputSize);
    float* inp = static_cast<float*>(calloc(static_cast<size_t>(model.inChannels) * cHw, sizeof(float)));
    float* prob = static_cast<float*>(calloc(cHw, sizeof(float)));
    CHECK(inp != nullptr && prob != nullptr, "alloc failed");

    BubbleMicroUNetArenaC arena;
    bubbleMicroUNetArenaInit(&arena);
    CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK, "arena ensure failed");

    int32_t epoch = 42;
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, inp, prob, nullptr, nullptr, nullptr, nullptr, &epoch, 41) == BUBBLE_STATUS_CANCELED,
          "mismatched activeEpoch must immediately cancel");

    CancelState mid = {0, 6, 0.0};
    const BubbleStatusC midSt = bubbleMicroUNetForwardV4(&model, &arena, inp, prob, nullptr, nullptr, cancelCallback, &mid, &epoch, 42);
    const double cancelLatencyMs = nowMs() - mid.cancelTimestampMs;
    printf("  [INFO] UNet mid-flight cancel latency = %.4f ms (triggered at check #%d)\n",
           cancelLatencyMs, mid.calls);
    const double maxCancelLatencyMs =
#if defined(MA_BUBBLE_HAS_ASAN)
        50.0;
#else
        15.0;
#endif
    const bool midOk = (midSt == BUBBLE_STATUS_CANCELED) &&
                       (mid.cancelTimestampMs > 0.0) &&
                       (cancelLatencyMs < maxCancelLatencyMs);

    bubbleMicroUNetArenaFree(&arena);
    free(inp);
    free(prob);
    free(badBuf);
    free(validBytes);
    bubbleMicroUNetModelFree(&model);
    CHECK(midSt == BUBBLE_STATUS_CANCELED, "mid-flight UNet cancel expected CANCELED, got %d", midSt);
    CHECK(midOk, "UNet cancel latency %.3f ms >= %.1f ms", cancelLatencyMs, maxCancelLatencyMs);
    return true;
}

// 18. Classic CV zero-weight fallback, contour drop shadow, and e-ink pure B&W moat sticker
static bool testClassicFallbackShadowAndEinkSticker() {
    // Build a 256x256 oval speech bubble with dark text strokes directly at tap seed (128, 128)
    TestImage roi;
    CHECK(roi.init(256, 256, 210), "roi init failed");
    roi.ellipse(128, 128, 72, 86, 250, 0);
    roi.ellipse(128, 128, 72, 86, 10, 4);
    roi.drawText(128, 128, 3, 3, 12, 10, 12, 6, 6);

    float prob256[256 * 256];
    BubbleStatusC st = predictClassicBubbleMask256(
        roi.rgba, roi.stride, 128.0f, 128.0f, 0u, prob256, nullptr, nullptr);
    CHECK(st == BUBBLE_STATUS_OK, "classic fallback failed: %d", st);

    BubbleMaskBoundsC bounds{};
    st = extractTightBubbleBounds256(prob256, 128.0f, 128.0f, 0.45f, 3, 1u, &bounds);
    CHECK(st == BUBBLE_STATUS_OK, "extract bounds failed: %d", st);
    CHECK(bounds.area > 5000 && bounds.area < 30000, "unexpected classic bubble area: %d", bounds.area);
    CHECK(prob256[128 * 256 + 128] > 0.8f, "center text stroke must be hole-filled inside mask");
    CHECK(prob256[4 * 256 + 4] < 0.05f, "outer corner must be background");

    // Broken outline leak -> narrow-neck cutoff / capsule fallback still yields bounded foreground
    TestImage leaked;
    CHECK(leaked.init(256, 256, 252), "leaked init failed");
    leaked.drawText(128, 128, 3, 2, 15, 10, 12, 6, 6);
    float leakedProb[256 * 256];
    st = predictClassicBubbleMask256(
        leaked.rgba, leaked.stride, 128.0f, 128.0f, 0u, leakedProb, nullptr, nullptr);
    CHECK(st == BUBBLE_STATUS_OK, "leaked classic fallback failed: %d", st);
    CHECK(leakedProb[128 * 256 + 128] > 0.7f, "leaked fallback center must stay foreground");
    CHECK(leakedProb[0] < 0.1f, "leaked fallback corner must stay background");

    // Color mode guided cutout + independent contour drop shadow
    TestImage fgColor;
    TestImage shadowColor;
    CHECK(fgColor.init(256, 256, 240) && shadowColor.init(256, 256, 0), "fg/shadow init failed");
    memcpy(fgColor.rgba, roi.rgba, static_cast<size_t>(roi.stride) * 256u);

    st = applyGuidedStickerCutoutRgba(
        roi.rgba, roi.stride,
        fgColor.rgba, fgColor.stride,
        shadowColor.rgba, shadowColor.stride,
        256, 256,
        prob256,
        0.0f, 0.0f, 256.0f, 256.0f,
        10, 8, 6, 4, 2,
        0u, 0u, nullptr, nullptr);
    CHECK(st == BUBBLE_STATUS_OK, "color cutout+shadow failed: %d", st);

    // Outer guard margin must be strictly alpha == 0 (for AGSL pm.a <= 1e-4 early exit!)
    CHECK(fgColor.rgba[3] == 0u && fgColor.rgba[0] == 0u, "outer corner foreground must be transparent");
    int32_t nonZeroShadowPx = 0;
    for (int32_t y = 0; y < 256; ++y) {
        const uint8_t* row = shadowColor.rgba + static_cast<size_t>(y) * static_cast<size_t>(shadowColor.stride);
        for (int32_t x = 0; x < 256; ++x) {
            const uint8_t* px = row + static_cast<size_t>(x) * 4u;
            CHECK(px[0] == 0u && px[1] == 0u && px[2] == 0u,
                  "shadow RGB must stay pure black premultiplied, got (%u,%u,%u,%u)", px[0], px[1], px[2], px[3]);
            if (px[3] > 0u) ++nonZeroShadowPx;
        }
    }
    CHECK(nonZeroShadowPx > 1000, "shadow bitmap should contain blurred silhouette, got %d px", nonZeroShadowPx);

    // E-ink pure B&W moat + black outline sticker (STRICTLY #000000, #FFFFFF, or transparent!)
    TestImage fgEink;
    CHECK(fgEink.init(256, 256, 240), "eink init failed");
    memcpy(fgEink.rgba, roi.rgba, static_cast<size_t>(roi.stride) * 256u);
    st = applyGuidedStickerCutoutRgba(
        roi.rgba, roi.stride,
        fgEink.rgba, fgEink.stride,
        nullptr, 0,
        256, 256,
        prob256,
        0.0f, 0.0f, 256.0f, 256.0f,
        10, 0, 0, 4, 2,
        1u, 0u, nullptr, nullptr);
    CHECK(st == BUBBLE_STATUS_OK, "eink cutout failed: %d", st);

    int32_t pureWhiteCount = 0;
    int32_t pureBlackCount = 0;
    int32_t transparentCount = 0;
    for (int32_t y = 0; y < 256; ++y) {
        const uint8_t* row = fgEink.rgba + static_cast<size_t>(y) * static_cast<size_t>(fgEink.stride);
        for (int32_t x = 0; x < 256; ++x) {
            const uint8_t* px = row + static_cast<size_t>(x) * 4u;
            const bool isTransparent = (px[0] == 0u && px[1] == 0u && px[2] == 0u && px[3] == 0u);
            const bool isWhite = (px[0] == 255u && px[1] == 255u && px[2] == 255u && px[3] == 255u);
            const bool isBlack = (px[0] == 0u && px[1] == 0u && px[2] == 0u && px[3] == 255u);
            CHECK(isTransparent || isWhite || isBlack,
                  "e-ink sticker pixel at (%d,%d) has illegal gray/alpha (%u,%u,%u,%u)",
                  x, y, px[0], px[1], px[2], px[3]);
            if (isWhite) ++pureWhiteCount;
            else if (isBlack) ++pureBlackCount;
            else ++transparentCount;
        }
    }
    CHECK(pureWhiteCount > 1000 && pureBlackCount > 200 && transparentCount > 1000,
          "e-ink sticker missing white/black/transparent regions: W=%d B=%d T=%d",
          pureWhiteCount, pureBlackCount, transparentCount);
    return true;
}

static float refSilu(float x) {
    if (x < -80.0f) x = -80.0f;
    if (x > 80.0f) x = 80.0f;
    return x / (1.0f + expf(-x));
}

// 19. DSResBlock(dilation=2) exact zero-padding boundary & residual SiLU(x + h) parity
static bool testDSResBlockDilation2Boundary() {
    constexpr int32_t C = 2;
    constexpr int32_t H = 8;
    constexpr int32_t W = 8;
    constexpr size_t P = static_cast<size_t>(H) * static_cast<size_t>(W);

    float inp[C * H * W];
    for (int32_t c = 0; c < C; ++c) {
        for (int32_t y = 0; y < H; ++y) {
            for (int32_t x = 0; x < W; ++x) {
                inp[c * P + y * W + x] = 0.1f * static_cast<float>((c + 1) * (y + 1) + x) - 0.5f;
            }
        }
    }

    float dwW[C * 9];
    for (int32_t i = 0; i < C * 9; ++i) {
        dwW[i] = 0.08f * static_cast<float>((i % 5) - 2);
    }
    const float dwB[C] = {0.15f, -0.10f};
    const float pwW[C * C] = {0.6f, -0.25f, 0.35f, 0.5f};
    const float pwB[C] = {0.05f, -0.08f};

    float actual[C * H * W];
    float dwScratch[H * W];
    const BubbleStatusC st = bubbleMicroUNetRunDSResBlock(
        inp, C, H, W, 2, dwW, dwB, pwW, pwB, dwScratch, actual);
    CHECK(st == BUBBLE_STATUS_OK, "bubbleMicroUNetRunDSResBlock failed: %d", st);

    // Exact naive reference with dilation=2 zero padding: iy = y + (ky - 1) * 2, ix = x + (kx - 1) * 2
    float dwRef[C * H * W];
    for (int32_t c = 0; c < C; ++c) {
        const float* kw = dwW + c * 9;
        for (int32_t y = 0; y < H; ++y) {
            for (int32_t x = 0; x < W; ++x) {
                float acc = dwB[c];
                for (int32_t ky = 0; ky < 3; ++ky) {
                    const int32_t iy = y + (ky - 1) * 2;
                    if (iy < 0 || iy >= H) continue;
                    for (int32_t kx = 0; kx < 3; ++kx) {
                        const int32_t ix = x + (kx - 1) * 2;
                        if (ix < 0 || ix >= W) continue;
                        acc += inp[c * P + iy * W + ix] * kw[ky * 3 + kx];
                    }
                }
                dwRef[c * P + y * W + x] = refSilu(acc);
            }
        }
    }

    float maxErr = 0.0f;
    for (int32_t oc = 0; oc < C; ++oc) {
        for (int32_t y = 0; y < H; ++y) {
            for (int32_t x = 0; x < W; ++x) {
                const size_t idx = static_cast<size_t>(oc) * P + static_cast<size_t>(y) * W + static_cast<size_t>(x);
                float h = pwB[oc];
                for (int32_t ic = 0; ic < C; ++ic) {
                    h += pwW[oc * C + ic] * dwRef[ic * P + y * W + x];
                }
                const float expected = refSilu(inp[idx] + h);
                const float err = fabsf(actual[idx] - expected);
                if (err > maxErr) maxErr = err;
            }
        }
    }
    CHECK(maxErr < 1e-5f, "DSResBlock(d=2) maxErr=%.7f >= 1e-5", maxErr);

    // Also verify v2.2 bottleneck dilation=4 on 16x16 feature map with strict zero-padding under ASan/UBSan.
    {
        constexpr int32_t C4 = 2;
        constexpr int32_t H4 = 16;
        constexpr int32_t W4 = 16;
        constexpr size_t P4 = static_cast<size_t>(H4) * static_cast<size_t>(W4);
        float inp4[C4 * H4 * W4];
        for (int32_t c = 0; c < C4; ++c) {
            for (int32_t y = 0; y < H4; ++y) {
                for (int32_t x = 0; x < W4; ++x) {
                    inp4[c * P4 + y * W4 + x] = 0.05f * static_cast<float>((c + 1) * (y - 7) + (x - 8));
                }
            }
        }
        float actual4[C4 * H4 * W4];
        float dwScratch4[H4 * W4];
        CHECK(bubbleMicroUNetRunDSResBlock(
                  inp4, C4, H4, W4, 4, dwW, dwB, pwW, pwB, dwScratch4, actual4) == BUBBLE_STATUS_OK,
              "bubbleMicroUNetRunDSResBlock(d=4, 16x16) failed");

        float dwRef4[C4 * H4 * W4];
        for (int32_t c = 0; c < C4; ++c) {
            const float* kw = dwW + c * 9;
            for (int32_t y = 0; y < H4; ++y) {
                for (int32_t x = 0; x < W4; ++x) {
                    float acc = dwB[c];
                    for (int32_t ky = 0; ky < 3; ++ky) {
                        const int32_t iy = y + (ky - 1) * 4;
                        if (iy < 0 || iy >= H4) continue;
                        for (int32_t kx = 0; kx < 3; ++kx) {
                            const int32_t ix = x + (kx - 1) * 4;
                            if (ix < 0 || ix >= W4) continue;
                            acc += inp4[c * P4 + iy * W4 + ix] * kw[ky * 3 + kx];
                        }
                    }
                    dwRef4[c * P4 + y * W4 + x] = refSilu(acc);
                }
            }
        }
        float maxErr4 = 0.0f;
        for (int32_t oc = 0; oc < C4; ++oc) {
            for (int32_t y = 0; y < H4; ++y) {
                for (int32_t x = 0; x < W4; ++x) {
                    const size_t idx = static_cast<size_t>(oc) * P4 + static_cast<size_t>(y) * W4 + static_cast<size_t>(x);
                    float h = pwB[oc];
                    for (int32_t ic = 0; ic < C4; ++ic) {
                        h += pwW[oc * C4 + ic] * dwRef4[ic * P4 + y * W4 + x];
                    }
                    const float expected = refSilu(inp4[idx] + h);
                    const float err = fabsf(actual4[idx] - expected);
                    if (err > maxErr4) maxErr4 = err;
                }
            }
        }
        CHECK(maxErr4 < 1e-5f, "DSResBlock(d=4, 16x16) maxErr=%.7f >= 1e-5", maxErr4);
    }
    return true;
}

// 20. Stage-3 black-line barrier neck cut (1px & 2px) vs white-merged conjoined twin bubble
static bool testStage3BarrierNeckCutVsTwinMergedBubble() {
    // Case A: Two touching white oval bubbles separated by a 1px (then 2px) black dividing wall at x=128.
    for (int32_t wallPx = 1; wallPx <= 2; ++wallPx) {
        TestImage twin;
        CHECK(twin.init(256, 256, 200), "twin init failed");
        twin.ellipse(88, 128, 42, 56, 250, 0);
        twin.ellipse(168, 128, 42, 56, 250, 0);
        twin.ellipse(88, 128, 42, 56, 12, 3);
        twin.ellipse(168, 128, 42, 56, 12, 3);
        twin.fillRect(128, 70, wallPx, 116, 10);

        float prob[256 * 256];
        for (int32_t y = 0; y < 256; ++y) {
            for (int32_t x = 0; x < 256; ++x) {
                const float dlx = (static_cast<float>(x) - 88.0f) / 42.0f;
                const float drx = (static_cast<float>(x) - 168.0f) / 42.0f;
                const float dy = (static_cast<float>(y) - 128.0f) / 56.0f;
                const bool inL = (dlx * dlx + dy * dy) <= 1.0f;
                const bool inR = (drx * drx + dy * dy) <= 1.0f;
                prob[y * 256 + x] = (inL || inR) ? 0.95f : 0.02f;
            }
        }

        BubbleMaskBoundsC bounds{};
        const BubbleStatusC st = extractTightBubbleBoundsWithBarrier256(
            prob, twin.rgba, twin.stride, 0u, 2u,
            88.0f, 128.0f, 0.45f, 3, 1u, &bounds);
        CHECK(st == BUBBLE_STATUS_OK, "wallPx=%d status=%d", wallPx, st);
        CHECK(bounds.maxX <= 136, "wallPx=%d swallowed neighbor bubble: maxX=%d", wallPx, bounds.maxX);
        CHECK(prob[128 * 256 + 168] == 0.0f,
              "wallPx=%d neighbor bubble center must be strictly zeroed, got %.3f",
              wallPx, prob[128 * 256 + 168]);
        CHECK(prob[128 * 256 + 88] >= 0.90f,
              "wallPx=%d tapped bubble center must remain intact, got %.3f",
              wallPx, prob[128 * 256 + 88]);
    }

    // Case B: Conjoined twin bubble connected by an open white neck (no black wall between lobes).
    TestImage merged;
    CHECK(merged.init(256, 256, 180), "merged init failed");
    merged.ellipse(88, 128, 42, 54, 12, 0);
    merged.ellipse(168, 128, 42, 54, 12, 0);
    merged.fillRect(110, 108, 36, 40, 12);
    merged.ellipse(88, 128, 38, 50, 252, 0);
    merged.ellipse(168, 128, 38, 50, 252, 0);
    merged.fillRect(108, 112, 40, 32, 252);

    float probMerged[256 * 256];
    for (int32_t y = 0; y < 256; ++y) {
        for (int32_t x = 0; x < 256; ++x) {
            const float dlx = (static_cast<float>(x) - 88.0f) / 42.0f;
            const float drx = (static_cast<float>(x) - 168.0f) / 42.0f;
            const float dy = (static_cast<float>(y) - 128.0f) / 54.0f;
            const bool inL = (dlx * dlx + dy * dy) <= 1.0f;
            const bool inR = (drx * drx + dy * dy) <= 1.0f;
            const bool inNeck = (x >= 108 && x <= 148 && y >= 108 && y <= 148);
            probMerged[y * 256 + x] = (inL || inR || inNeck) ? 0.95f : 0.02f;
        }
    }
    BubbleMaskBoundsC mergedBounds{};
    const BubbleStatusC mergedSt = extractTightBubbleBoundsWithBarrier256(
        probMerged, merged.rgba, merged.stride, 0u, 2u,
        88.0f, 128.0f, 0.45f, 3, 1u, &mergedBounds);
    CHECK(mergedSt == BUBBLE_STATUS_OK, "conjoined twin status=%d", mergedSt);
    CHECK(mergedBounds.minX <= 55 && mergedBounds.maxX >= 200,
          "conjoined twin must keep both lobes: minX=%d maxX=%d",
          mergedBounds.minX, mergedBounds.maxX);
    CHECK(probMerged[128 * 256 + 168] >= 0.90f,
          "conjoined right lobe must stay preserved, got %.3f", probMerged[128 * 256 + 168]);
    return true;
}

// 21. Stage-3 anti-sieve & low-quality false positive gates return BUBBLE_STATUS_NOT_FOUND
static bool testStage3SieveAndQualityGates() {
    float prob[256 * 256];
    BubbleMaskBoundsC bounds{};

    // 1) Hollow sieve / ring with preFillSolidity < 0.68
    memset(prob, 0, sizeof(prob));
    for (int32_t y = 60; y < 196; ++y) {
        for (int32_t x = 60; x < 196; ++x) {
            const bool border = (x < 68 || x >= 188 || y < 68 || y >= 188);
            prob[y * 256 + x] = border ? 0.95f : 0.05f;
        }
    }
    CHECK(extractTightBubbleBounds256(prob, 64.0f, 128.0f, 0.45f, 3, 1u, &bounds) == BUBBLE_STATUS_NOT_FOUND,
          "hollow ring (low preFillSolidity) must be rejected");

    // 2) Tiny area < 320
    memset(prob, 0, sizeof(prob));
    for (int32_t y = 120; y < 136; ++y) {
        for (int32_t x = 120; x < 136; ++x) {
            prob[y * 256 + x] = 0.95f;
        }
    }
    CHECK(extractTightBubbleBounds256(prob, 128.0f, 128.0f, 0.45f, 3, 1u, &bounds) == BUBBLE_STATUS_NOT_FOUND,
          "tiny 16x16 blob (< 320 px) must be rejected");

    // 3) Low mean probability (< 0.62)
    memset(prob, 0, sizeof(prob));
    for (int32_t y = 88; y < 168; ++y) {
        for (int32_t x = 88; x < 168; ++x) {
            prob[y * 256 + x] = 0.55f;
        }
    }
    CHECK(extractTightBubbleBounds256(prob, 128.0f, 128.0f, 0.45f, 3, 1u, &bounds) == BUBBLE_STATUS_NOT_FOUND,
          "low meanProb (0.55 < 0.62) must be rejected");

    // 4) Low highConfRatio (>= 0.75 ratio < 0.40)
    memset(prob, 0, sizeof(prob));
    for (int32_t y = 88; y < 168; ++y) {
        for (int32_t x = 88; x < 168; ++x) {
            prob[y * 256 + x] = 0.68f;
        }
    }
    CHECK(extractTightBubbleBounds256(prob, 128.0f, 128.0f, 0.45f, 3, 1u, &bounds) == BUBBLE_STATUS_NOT_FOUND,
          "low highConfRatio (0.0 < 0.40) must be rejected");

    // 5) Low fillToBox (< 0.34) — thin diagonal ribbon
    memset(prob, 0, sizeof(prob));
    for (int32_t i = 40; i < 200; ++i) {
        for (int32_t d = -4; d <= 4; ++d) {
            prob[(i + d) * 256 + i] = 0.95f;
        }
    }
    CHECK(extractTightBubbleBounds256(prob, 120.0f, 120.0f, 0.45f, 3, 1u, &bounds) == BUBBLE_STATUS_NOT_FOUND,
          "thin diagonal ribbon (low fillToBox / compactness) must be rejected");

    return true;
}

// 22. Stage-4 white-core distance-anchored dark-spike shave (preserving dark thought bubbles)
static bool testStage4WhiteCoreShaveDarkSpikes() {
    constexpr int32_t W = 160;
    constexpr int32_t H = 160;
    TestImage guide;
    CHECK(guide.init(W, H, 220), "guide init failed");
    guide.ellipse(72, 80, 36, 30, 250, 0);
    guide.ellipse(72, 80, 36, 30, 12, 3);
    guide.fillRect(106, 72, 38, 16, 10);  // External black hair spike

    float guideLuma[W * H];
    uint8_t alpha[W * H];
    memset(alpha, 0, sizeof(alpha));
    for (int32_t y = 0; y < H; ++y) {
        const uint8_t* row = guide.rgba + static_cast<size_t>(y) * static_cast<size_t>(guide.stride);
        for (int32_t x = 0; x < W; ++x) {
            guideLuma[y * W + x] = static_cast<float>(row[x * 4]) / 255.0f;
            const float dx = (static_cast<float>(x) - 72.0f) / 37.0f;
            const float dy = (static_cast<float>(y) - 80.0f) / 31.0f;
            const bool inOval = (dx * dx + dy * dy) <= 1.0f;
            const bool inSpike = (x >= 106 && x < 144 && y >= 72 && y < 88);
            if (inOval || inSpike) alpha[y * W + x] = 255u;
        }
    }

    CHECK(refineStickerAlphaStage4(guideLuma, alpha, W, H, 0u, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "refineStickerAlphaStage4 failed");
    CHECK(alpha[80 * W + 72] == 255u, "white core center must remain opaque");
    CHECK(alpha[80 * W + 108] > 180u, "own close black outline must remain intact, got %u", alpha[80 * W + 108]);
    CHECK(alpha[80 * W + 135] == 0u,
          "distant external black hair spike must be shaved to 0, got %u", alpha[80 * W + 135]);

    // Dark inverted thought bubble must NOT have its dark interior/rim shaved away
    TestImage darkGuide;
    CHECK(darkGuide.init(W, H, 240), "darkGuide init failed");
    darkGuide.ellipse(80, 80, 44, 34, 15, 0);
    darkGuide.drawText(80, 80, 2, 2, 245, 6, 8, 6, 6);
    float darkGuideLuma[W * H];
    uint8_t darkAlpha[W * H];
    memset(darkAlpha, 0, sizeof(darkAlpha));
    for (int32_t y = 0; y < H; ++y) {
        const uint8_t* row = darkGuide.rgba + static_cast<size_t>(y) * static_cast<size_t>(darkGuide.stride);
        for (int32_t x = 0; x < W; ++x) {
            darkGuideLuma[y * W + x] = static_cast<float>(row[x * 4]) / 255.0f;
            const float dx = (static_cast<float>(x) - 80.0f) / 44.0f;
            const float dy = (static_cast<float>(y) - 80.0f) / 34.0f;
            if (dx * dx + dy * dy <= 1.0f) darkAlpha[y * W + x] = 255u;
        }
    }
    CHECK(refineStickerAlphaStage4(darkGuideLuma, darkAlpha, W, H, 1u, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "dark bubble Stage-4 failed");
    CHECK(darkAlpha[80 * W + 42] == 255u,
          "dark thought bubble rim must NOT be shaved away, got %u", darkAlpha[80 * W + 42]);
    return true;
}

// 23. Stage-4 AA-preserving interior hole fill: internal holes -> 255, outer 180..254 AA ring untouched!
static bool testStage4AaPreservingHoleFill() {
    constexpr int32_t W = 128;
    constexpr int32_t H = 128;
    float whiteGuideLuma[W * H];
    for (int32_t i = 0; i < W * H; ++i) whiteGuideLuma[i] = 0.98f;

    uint8_t alpha[W * H];
    uint8_t origAlpha[W * H];
    memset(alpha, 0, sizeof(alpha));
    for (int32_t y = 0; y < H; ++y) {
        for (int32_t x = 0; x < W; ++x) {
            const float dx = static_cast<float>(x - 64);
            const float dy = static_cast<float>(y - 64);
            const float r = sqrtf(dx * dx + dy * dy);
            if (r <= 38.0f) {
                alpha[y * W + x] = 255u;
            } else if (r <= 39.2f) {
                alpha[y * W + x] = 220u;
            } else if (r <= 40.4f) {
                alpha[y * W + x] = 188u;
            }
        }
    }
    for (int32_t y = 58; y <= 66; ++y) {
        for (int32_t x = 58; x <= 66; ++x) {
            alpha[y * W + x] = 0u;
        }
    }
    for (int32_t y = 48; y <= 52; ++y) {
        for (int32_t x = 70; x <= 74; ++x) {
            alpha[y * W + x] = 110u;
        }
    }
    memcpy(origAlpha, alpha, sizeof(alpha));

    CHECK(refineStickerAlphaStage4(whiteGuideLuma, alpha, W, H, 0u, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "AA hole fill failed");

    for (int32_t y = 58; y <= 66; ++y) {
        for (int32_t x = 58; x <= 66; ++x) {
            CHECK(alpha[y * W + x] == 255u, "interior 0-hole at (%d,%d) not filled: %u", x, y, alpha[y * W + x]);
        }
    }
    for (int32_t y = 48; y <= 52; ++y) {
        for (int32_t x = 70; x <= 74; ++x) {
            CHECK(alpha[y * W + x] == 255u, "interior 110-hole at (%d,%d) not filled: %u", x, y, alpha[y * W + x]);
        }
    }

    int32_t preservedAaCount = 0;
    for (int32_t y = 1; y < H - 1; ++y) {
        for (int32_t x = 1; x < W - 1; ++x) {
            const int32_t idx = y * W + x;
            if (origAlpha[idx] >= 180u && origAlpha[idx] < 255u) {
                const bool touchesExt =
                    origAlpha[idx - 1] < 180u || origAlpha[idx + 1] < 180u ||
                    origAlpha[idx - W] < 180u || origAlpha[idx + W] < 180u;
                if (touchesExt) {
                    CHECK(alpha[idx] == origAlpha[idx],
                          "outer AA pixel at (%d,%d) was corrupted: orig=%u now=%u",
                          x, y, origAlpha[idx], alpha[idx]);
                    ++preservedAaCount;
                }
            }
        }
    }
    CHECK(preservedAaCount > 100, "expected > 100 outer AA pixels preserved, got %d", preservedAaCount);
    CHECK(alpha[0] == 0u && alpha[(H - 1) * W + (W - 1)] == 0u, "exterior corners must stay 0");
    return true;
}

// 24. Arena repeated init -> forward -> free lifecycle (zero leaks, deterministic re-alloc)
static bool testArenaRepeatedInitForwardFreeZeroLeaks() {
    static const char* kMabmPaths[] = {
        "android/app/src/standard/assets/bubble_micro_unet_v2.mabm",
        "app/src/standard/assets/bubble_micro_unet_v2.mabm",
        "../app/src/standard/assets/bubble_micro_unet_v2.mabm",
        "../../standard/assets/bubble_micro_unet_v2.mabm",
    };
    size_t mabmSize = 0u;
    uint8_t* mabmBytes = readFileBytes(kMabmPaths, 4, &mabmSize);
    CHECK(mabmBytes != nullptr && mabmSize >= BUBBLE_MABM_HEADER_BYTES, "load .mabm failed");

    BubbleMicroUNetModelC model;
    bubbleMicroUNetModelInit(&model);
    CHECK(bubbleMicroUNetModelLoad(&model, mabmBytes, mabmSize) == BUBBLE_STATUS_OK, "model load failed");

    const size_t aHw = static_cast<size_t>(model.inputSize) * static_cast<size_t>(model.inputSize);
    float* inp = static_cast<float*>(malloc(static_cast<size_t>(model.inChannels) * aHw * sizeof(float)));
    float* prob0 = static_cast<float*>(malloc(aHw * sizeof(float)));
    float* probCur = static_cast<float*>(malloc(aHw * sizeof(float)));
    CHECK(inp != nullptr && prob0 != nullptr && probCur != nullptr, "alloc failed");
    CHECK(buildAnalyticGoldenInputForModel(model.inputSize, model.inChannels, inp), "buildAnalyticGoldenInputForModel failed");

    BubbleMicroUNetArenaC arena;
    bubbleMicroUNetArenaInit(&arena);
    for (int round = 0; round < 4; ++round) {
        CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK, "round %d arenaEnsure failed", round);
        CHECK(arena.allocated == 1u && arena.bufSkip != nullptr && arena.workA != nullptr && arena.workB != nullptr,
              "round %d arena pointers invalid", round);
        float* dst = (round == 0) ? prob0 : probCur;
        CHECK(bubbleMicroUNetForwardV4(&model, &arena, inp, dst, nullptr, nullptr, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "round %d forward failed", round);
        if (round > 0) {
            CHECK(memcmp(prob0, probCur, aHw * sizeof(float)) == 0,
                  "round %d output drifted after arena free/realloc", round);
        }
        bubbleMicroUNetArenaFree(&arena);
        CHECK(arena.allocated == 0u && arena.bufSkip == nullptr && arena.workA == nullptr && arena.workB == nullptr,
              "round %d arenaFree did not reset heap state to 0", round);
    }

    free(inp);
    free(prob0);
    free(probCur);
    free(mabmBytes);
    bubbleMicroUNetModelFree(&model);
    return true;
}

// 25. Stage-1 illustration false-positive rejections (gray uniform, polka-dot bow, Tier-2 gray paper)
static bool testStage1FalsePositiveRejections() {
    // 1) Gray halftone uniform inside dark outline (mean = 165 < 196) -> rejected by detectWhiteBubbles
    TestImage grayUniform;
    CHECK(grayUniform.init(400, 320, 245), "grayUniform init failed");
    grayUniform.ellipse(200, 160, 95, 70, 165, 0);
    grayUniform.ellipse(200, 160, 95, 70, 10, 6);
    grayUniform.drawText(200, 160, 3, 2, 10);
    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    BubbleCandidateC out[8];
    int32_t count = 0;
    CHECK(detectBubblesRgba(grayUniform.rgba, grayUniform.width, grayUniform.height, grayUniform.stride,
                            400.0f, 320.0f, &cfg, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "grayUniform detect failed");
    CHECK(count == 0, "gray halftone uniform (mean<196) must yield 0 bubbles, got %d", count);

    // 2) Dark polka-dot hair bow with bright dots near edges (fails >= 10% inset / >= 3 dark cross) -> rejected
    TestImage polkaBow;
    CHECK(polkaBow.init(400, 320, 245), "polkaBow init failed");
    polkaBow.fillRect(160, 130, 80, 60, 12);
    polkaBow.fillRect(162, 132, 10, 10, 245);
    polkaBow.fillRect(228, 132, 10, 10, 245);
    polkaBow.fillRect(162, 178, 10, 10, 245);
    count = 0;
    CHECK(detectBubblesRgba(polkaBow.rgba, polkaBow.width, polkaBow.height, polkaBow.stride,
                            400.0f, 320.0f, &cfg, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "polkaBow detect failed");
    CHECK(count == 0, "edge polka-dot dark bow must yield 0 bubbles, got %d", count);

    // 3) Tier-2 local seed on gray illustration background (paperMean = 175 < 204) -> NOT_FOUND
    TestImage grayArt;
    CHECK(grayArt.init(400, 320, 175), "grayArt init failed");
    grayArt.drawText(180, 150, 5, 2, 10);
    BubbleLocalConfigC localCfg = bubbleLocalConfigDefault();
    BubbleCandidateC localOut{};
    CHECK(detectLocalBubbleRgba(grayArt.rgba, grayArt.width, grayArt.height, grayArt.stride,
                                400.0f, 320.0f, 180.0f, 150.0f, &localCfg, &localOut, nullptr, nullptr) ==
              BUBBLE_STATUS_NOT_FOUND,
          "Tier-2 local seed on gray art (paperMean<204) must return NOT_FOUND");
    return true;
}

// 26. Stage-3 -> Stage-4 explicit isDarkBubble plumbing protects dark thought bubbles with large bold white text (> 28% area)
static bool testStage4DarkBubbleBoldWhiteTextPreservesOuterRim() {
    // Build a 256x256 dark thought bubble (luma=16, rx=76, ry=64) whose center contains large bold white text
    // occupying ~38% (> 28%) of foreground area, leaving a wide dark rim (> 20px away from white strokes).
    TestImage darkBold;
    CHECK(darkBold.init(256, 256, 242), "darkBold init failed");
    darkBold.ellipse(128, 128, 76, 64, 16, 0);
    // Two big bold white character blocks centered inside: ~56x54 area with gaps -> ~38% bright pixels.
    darkBold.fillRect(88, 92, 34, 72, 248);
    darkBold.fillRect(134, 92, 34, 72, 248);

    float prob[256 * 256];
    for (int32_t y = 0; y < 256; ++y) {
        for (int32_t x = 0; x < 256; ++x) {
            const float dx = (static_cast<float>(x) - 128.0f) / 76.0f;
            const float dy = (static_cast<float>(y) - 128.0f) / 64.0f;
            prob[y * 256 + x] = (dx * dx + dy * dy <= 1.0f) ? 0.95f : 0.02f;
        }
    }

    // 1. Stage-3 auto-detect must classify this dark bubble as isDarkBubble == 1!
    BubbleMaskBoundsC bounds{};
    CHECK(extractTightBubbleBoundsWithBarrier256(
              prob, darkBold.rgba, darkBold.stride, 0u, 2u,
              128.0f, 128.0f, 0.45f, 3, 1u, &bounds) == BUBBLE_STATUS_OK,
          "Stage-3 dark bubble with bold white text must succeed");
    CHECK(bounds.isDarkBubble == 1u,
          "Stage-3 must report isDarkBubble==1 for dark thought bubble with ~38%% bold white text");

    // 2. End-to-end Stage-4 applyGuidedStickerCutoutRgba with explicit isDarkBubble == 1 preserves dark outer rim.
    TestImage fgOut;
    TestImage shadowOut;
    CHECK(fgOut.init(256, 256, 0) && shadowOut.init(256, 256, 0), "fg/shadow init failed");
    memcpy(fgOut.rgba, darkBold.rgba, static_cast<size_t>(darkBold.stride) * 256u);
    CHECK(applyGuidedStickerCutoutRgba(
              darkBold.rgba, darkBold.stride,
              fgOut.rgba, fgOut.stride,
              shadowOut.rgba, shadowOut.stride,
              256, 256,
              prob,
              0.0f, 0.0f, 256.0f, 256.0f,
              8, 5, 4, 4, 2,
              0u, bounds.isDarkBubble, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "Stage-4 applyGuidedStickerCutoutRgba failed on dark bold-text bubble");

    // Outer dark rim pixels at (60, 128) and (196, 128) are 28px away from the bold white text —
    // far beyond maxRimPx (4.5..8.5px), so they MUST stay fully opaque when isDarkBubble == 1!
    const uint8_t leftRimA = fgOut.rgba[128 * fgOut.stride + 60 * 4 + 3];
    const uint8_t rightRimA = fgOut.rgba[128 * fgOut.stride + 196 * 4 + 3];
    CHECK(leftRimA == 255u && rightRimA == 255u,
          "dark thought bubble outer rim must remain intact with isDarkBubble=1 (leftA=%u rightA=%u)",
          leftRimA, rightRimA);

    // 3. Direct contrast check: without explicit isDarkBubble=1 (passing 0), white-core > 28% WOULD shave the rim.
    float guideLuma[256 * 256];
    uint8_t alphaDark[256 * 256];
    uint8_t alphaLightBug[256 * 256];
    for (int32_t y = 0; y < 256; ++y) {
        const uint8_t* row = darkBold.rgba + static_cast<size_t>(y) * static_cast<size_t>(darkBold.stride);
        for (int32_t x = 0; x < 256; ++x) {
            const int32_t idx = y * 256 + x;
            guideLuma[idx] = static_cast<float>(row[x * 4]) / 255.0f;
            const uint8_t a = (prob[idx] >= 0.5f) ? 255u : 0u;
            alphaDark[idx] = a;
            alphaLightBug[idx] = a;
        }
    }
    CHECK(refineStickerAlphaStage4(guideLuma, alphaDark, 256, 256, 1u, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "refineStickerAlphaStage4(isDarkBubble=1) failed");
    CHECK(refineStickerAlphaStage4(guideLuma, alphaLightBug, 256, 256, 0u, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "refineStickerAlphaStage4(isDarkBubble=0) failed");
    CHECK(alphaDark[128 * 256 + 60] == 255u,
          "isDarkBubble=1 must strictly preserve dark rim at (60,128), got %u", alphaDark[128 * 256 + 60]);
    CHECK(alphaLightBug[128 * 256 + 60] == 0u,
          "sanity check: test fixture has >28%% white core so light path shaves (60,128), got %u",
          alphaLightBug[128 * 256 + 60]);
    return true;
}

// 27. Stage-3 gray halftone screen-tone thought bubble tolerance & Web-aligned dark threshold (>=55% <142 or mean<120)
static bool testStage3GrayHalftoneThoughtBubbleTolerance() {
    // Case A: Checkerboard gray halftone thought bubble (48% dark dots luma=110 + 52% bright paper luma=245 at 2px pitch).
    // darkPx/compPx < 55% and meanLuma ~ 180 >= 120 -> enters light barrier path, where 1.5px erosion shatters
    // cavityArea to 0 (< 16), yet rawPreFillArea >= 320 and meanProb = 0.90 >= 0.72 -> smoothly degrades to tap component!
    TestImage halftone;
    CHECK(halftone.init(256, 256, 240), "halftone init failed");
    for (int32_t y = 58; y <= 198; ++y) {
        const float dy = (static_cast<float>(y) - 128.0f) / 70.0f;
        for (int32_t x = 48; x <= 208; ++x) {
            const float dx = (static_cast<float>(x) - 128.0f) / 80.0f;
            if (dx * dx + dy * dy <= 1.0f) {
                // 2px checkerboard where (x+y)%2 == 0 is white (245) and odd is dark halftone dot (110).
                // Slightly bias bright (~52%) via periodic spacing so dark ratio stays < 55%.
                const bool isDot = (((x + y) & 1) == 1) && !((x % 6 == 0) && (y % 6 == 1));
                const uint8_t v = isDot ? 110u : 245u;
                halftone.setPixel(x, y, v, v, v, 255u);
            }
        }
    }
    halftone.ellipse(128, 128, 80, 70, 15, 3);

    float probHi[256 * 256];
    float probLo[256 * 256];
    for (int32_t y = 0; y < 256; ++y) {
        for (int32_t x = 0; x < 256; ++x) {
            const float dx = (static_cast<float>(x) - 128.0f) / 80.0f;
            const float dy = (static_cast<float>(y) - 128.0f) / 70.0f;
            const bool inside = (dx * dx + dy * dy <= 1.0f);
            probHi[y * 256 + x] = inside ? 0.90f : 0.02f;
            probLo[y * 256 + x] = inside ? 0.65f : 0.02f;
        }
    }

    BubbleMaskBoundsC htBounds{};
    CHECK(extractTightBubbleBoundsWithBarrier256(
              probHi, halftone.rgba, halftone.stride, 0u, 2u,
              128.0f, 128.0f, 0.45f, 3, 1u, &htBounds) == BUBBLE_STATUS_OK,
          "high-confidence gray halftone thought bubble must degrade smoothly instead of NOT_FOUND");
    CHECK(htBounds.area >= 12000 && htBounds.minX <= 54 && htBounds.maxX >= 202,
          "halftone fallback bounds look clipped: area=%d [%d..%d]", htBounds.area, htBounds.minX, htBounds.maxX);

    // Case B: Low-confidence halftone (meanProb=0.65 < 0.72) must still be rejected!
    BubbleMaskBoundsC loBounds{};
    CHECK(extractTightBubbleBoundsWithBarrier256(
              probLo, halftone.rgba, halftone.stride, 0u, 2u,
              128.0f, 128.0f, 0.45f, 3, 1u, &loBounds) == BUBBLE_STATUS_NOT_FOUND,
          "low-confidence (meanProb=0.65 < 0.72) shattered halftone must stay rejected");

    // Case C: Deep-gray bubble (58% luma=110 + 42% luma=230 -> meanLuma=160 >= 120, darkRatio=58% >= 55%)
    // must classify as dark bubble (isDarkBubble == 1), aligned with Web TS >= 55% threshold.
    TestImage deepGray;
    CHECK(deepGray.init(256, 256, 245), "deepGray init failed");
    deepGray.ellipse(128, 128, 70, 60, 110, 0);
    deepGray.fillRect(92, 92, 72, 72, 230);  // ~39% bright patch -> ~61% dark (< 142)
    float probDark[256 * 256];
    for (int32_t y = 0; y < 256; ++y) {
        for (int32_t x = 0; x < 256; ++x) {
            const float dx = (static_cast<float>(x) - 128.0f) / 70.0f;
            const float dy = (static_cast<float>(y) - 128.0f) / 60.0f;
            probDark[y * 256 + x] = (dx * dx + dy * dy <= 1.0f) ? 0.92f : 0.02f;
        }
    }
    BubbleMaskBoundsC dgBounds{};
    CHECK(extractTightBubbleBoundsWithBarrier256(
              probDark, deepGray.rgba, deepGray.stride, 0u, 2u,
              128.0f, 128.0f, 0.45f, 3, 1u, &dgBounds) == BUBBLE_STATUS_OK,
          "deep-gray thought bubble (>=55%% luma<142) must succeed");
    CHECK(dgBounds.isDarkBubble == 1u, "deep-gray thought bubble (>=55%% luma<142) must set isDarkBubble=1");

    // Case D: Mean-luma < 120 dark bubble (50% luma=15 + 50% luma=200 -> darkRatio=50% < 55%, meanLuma=107.5 < 120)
    // must ALSO classify as dark bubble (isDarkBubble == 1).
    TestImage meanDark;
    CHECK(meanDark.init(256, 256, 245), "meanDark init failed");
    meanDark.ellipse(128, 128, 70, 60, 15, 0);
    meanDark.fillRect(128, 68, 70, 120, 200);
    for (int32_t y = 0; y < 256; ++y) {
        for (int32_t x = 0; x < 256; ++x) {
            const float dx = (static_cast<float>(x) - 128.0f) / 70.0f;
            const float dy = (static_cast<float>(y) - 128.0f) / 60.0f;
            probDark[y * 256 + x] = (dx * dx + dy * dy <= 1.0f) ? 0.92f : 0.02f;
        }
    }
    BubbleMaskBoundsC mdBounds{};
    CHECK(extractTightBubbleBoundsWithBarrier256(
              probDark, meanDark.rgba, meanDark.stride, 0u, 2u,
              128.0f, 128.0f, 0.45f, 3, 1u, &mdBounds) == BUBBLE_STATUS_OK,
          "meanLuma<120 bubble must succeed");
    CHECK(mdBounds.isDarkBubble == 1u, "meanLuma<120 bubble must set isDarkBubble=1");
    return true;
}

// 28. Stage-1 single-symbol bubbles (♡ / ー), LOW_RAM 256px '!' tolerance, and rawNonInkMean>=170 gray collar rejection
static bool testStage1SingleSymbolLowRamExclamationAndGrayCollar() {
    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    cfg.allowSilent = 0;  // Strictly test single-symbol text acceptance (not silent-bubble shortcut).
    BubbleCandidateC out[8];
    int32_t count = 0;

    // 1) Bright white closed bubble containing a single centered connected heart symbol ♡
    TestImage heartImg;
    CHECK(heartImg.init(400, 320, 248), "heartImg init failed");
    heartImg.ellipse(200, 160, 75, 62, 10, 5);
    // Draw a single 8-connected stylized heart ♡ (~20x18) dead-center at (200, 160)
    heartImg.fillRect(191, 152, 8, 7, 10);
    heartImg.fillRect(201, 152, 8, 7, 10);
    heartImg.fillRect(193, 157, 14, 5, 10);
    heartImg.fillRect(196, 162, 8, 4, 10);
    heartImg.fillRect(198, 166, 4, 3, 10);
    count = 0;
    CHECK(detectBubblesRgba(heartImg.rgba, heartImg.width, heartImg.height, heartImg.stride,
                            400.0f, 320.0f, &cfg, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "heart detect failed");
    CHECK(count == 1 && out[0].kind == BUBBLE_KIND_WHITE,
          "single-symbol ♡ bright white bubble must be detected, got count=%d", count);

    // 2) Bright white closed bubble containing a single centered horizontal dash ー
    TestImage dashImg;
    CHECK(dashImg.init(400, 320, 248), "dashImg init failed");
    dashImg.ellipse(200, 160, 72, 58, 10, 5);
    dashImg.fillRect(186, 158, 28, 4, 10);
    count = 0;
    CHECK(detectBubblesRgba(dashImg.rgba, dashImg.width, dashImg.height, dashImg.stride,
                            400.0f, 320.0f, &cfg, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "dash detect failed");
    CHECK(count == 1 && out[0].kind == BUBBLE_KIND_WHITE,
          "single-symbol ー bright white bubble must be detected, got count=%d", count);

    // 3) LOW_RAM 256px working scale exclamation bubble '!' where the dot shrinks to ~2x2 (area=4, h=2)
    TestImage exclImg;
    CHECK(exclImg.init(768, 768, 248), "exclImg init failed");
    exclImg.ellipse(384, 384, 96, 128, 10, 12);
    // Stem: 12x48 -> at 256px (1/3 scale) becomes ~4x16; Dot: 6x6 -> at 256px becomes ~2x2 (area=4, h=2)!
    exclImg.fillRect(378, 332, 12, 48, 10);
    exclImg.fillRect(381, 396, 6, 6, 10);

    BubbleDetectConfigC lowRamCfg = bubbleDetectConfigDefault();
    lowRamCfg.maxWorkingSide = 256;
    lowRamCfg.allowSilent = 0;
    count = 0;
    CHECK(detectBubblesRgba(exclImg.rgba, exclImg.width, exclImg.height, exclImg.stride,
                            768.0f, 768.0f, &lowRamCfg, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "low-ram ! full detect failed");
    CHECK(count == 1 && out[0].kind == BUBBLE_KIND_WHITE,
          "LOW_RAM 256px '!' bubble must be detected, got count=%d", count);

    BubbleLocalConfigC lowRamLocalCfg = bubbleLocalConfigDefault();
    lowRamLocalCfg.maxWorkingSide = 256;
    lowRamLocalCfg.allowSilent = 0;
    BubbleCandidateC localExcl{};
    CHECK(detectLocalBubbleRgba(exclImg.rgba, exclImg.width, exclImg.height, exclImg.stride,
                                768.0f, 768.0f, 384.0f, 384.0f, &lowRamLocalCfg, &localExcl,
                                nullptr, nullptr) == BUBBLE_STATUS_OK,
          "LOW_RAM 256px local '!' bubble must be detected");

    // 4) Low-contrast gray collar (raw luma = 158 < 170 on a 162 gray page so contrastStretch lifts
    //    stretched luma to ~250 >= 196!) MUST still be rejected by rawNonInkMean >= 170.0!
    TestImage lowContrastGrayCollar;
    CHECK(lowContrastGrayCollar.init(400, 320, 162), "lowContrastGrayCollar init failed");
    lowContrastGrayCollar.ellipse(200, 160, 88, 66, 158, 0);
    lowContrastGrayCollar.ellipse(200, 160, 88, 66, 10, 6);
    lowContrastGrayCollar.drawText(200, 160, 3, 2, 10);
    count = 0;
    BubbleDetectConfigC fullCfg = bubbleDetectConfigDefault();
    CHECK(detectBubblesRgba(lowContrastGrayCollar.rgba, lowContrastGrayCollar.width, lowContrastGrayCollar.height,
                            lowContrastGrayCollar.stride, 400.0f, 320.0f, &fullCfg, out, 8, &count,
                            nullptr, nullptr) == BUBBLE_STATUS_OK,
          "lowContrastGrayCollar detect failed");
    CHECK(count == 0,
          "low-contrast gray collar (rawMean=158 < 170 even after contrast stretch) must be rejected, got %d",
          count);

    // 5) Mid-gray collar (raw luma = 182 < 195) with 1 centered crease stroke MUST NOT qualify for single-symbol pass!
    TestImage grayCollarSingle;
    CHECK(grayCollarSingle.init(400, 320, 248), "grayCollarSingle init failed");
    grayCollarSingle.ellipse(200, 160, 75, 62, 182, 0);
    grayCollarSingle.ellipse(200, 160, 75, 62, 10, 5);
    grayCollarSingle.fillRect(192, 152, 16, 16, 10);
    count = 0;
    CHECK(detectBubblesRgba(grayCollarSingle.rgba, grayCollarSingle.width, grayCollarSingle.height,
                            grayCollarSingle.stride, 400.0f, 320.0f, &cfg, out, 8, &count,
                            nullptr, nullptr) == BUBBLE_STATUS_OK,
          "grayCollarSingle detect failed");
    CHECK(count == 0,
          "mid-gray collar (rawMean=182 < 195) with 1 stroke must be rejected, got %d", count);

    // 6) White collar with 1 border-attached collar fold stroke MUST be rejected!
    TestImage attachedFold;
    CHECK(attachedFold.init(400, 320, 248), "attachedFold init failed");
    attachedFold.ellipse(200, 160, 75, 62, 10, 5);
    attachedFold.fillRect(128, 156, 18, 8, 10);  // Directly attached to left rim
    count = 0;
    CHECK(detectBubblesRgba(attachedFold.rgba, attachedFold.width, attachedFold.height,
                            attachedFold.stride, 400.0f, 320.0f, &cfg, out, 8, &count,
                            nullptr, nullptr) == BUBBLE_STATUS_OK,
          "attachedFold detect failed");
    CHECK(count == 0, "border-attached collar fold must be rejected, got %d", count);

    return true;
}

// 29. (1A) Left-edge open bleed half-ellipse bubble + strict off-page mask zeroing (U-Net + Classic + Guided)
static bool test1ALeftBleedBubbleAndOffPageMaskZeroing() {
    // Part A: Stage-1 full-page & local detection on left-bleed half-ellipse open at x=0.
    TestImage page;
    CHECK(page.init(600, 800, 248), "1A page init failed");
    page.ellipse(0, 360, 140, 110, 10, 6);
    page.drawText(62, 360, 3, 3, 10, 12, 14, 7, 8);

    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    BubbleCandidateC out[8];
    int32_t count = 0;
    CHECK(detectBubblesRgba(page.rgba, page.width, page.height, page.stride,
                            600.0f, 800.0f, &cfg, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "1A detectBubblesRgba failed");
    CHECK(count == 1 && out[0].kind == BUBBLE_KIND_WHITE,
          "1A expected 1 left-bleed white bubble, got count=%d", count);
    CHECK(out[0].x <= 2.0f && out[0].w >= 110.0f && out[0].w <= 155.0f,
          "1A bleed bubble x/w unexpected: (%.1f, %.1f, %.1f, %.1f)",
          out[0].x, out[0].y, out[0].w, out[0].h);

    BubbleLocalConfigC localCfg = bubbleLocalConfigDefault();
    BubbleCandidateC localCand{};
    CHECK(detectLocalBubbleRgba(page.rgba, page.width, page.height, page.stride,
                                600.0f, 800.0f, 62.0f, 360.0f, &localCfg, &localCand,
                                nullptr, nullptr) == BUBBLE_STATUS_OK,
          "1A detectLocalBubbleRgba failed");
    CHECK(localCand.x <= 2.0f && localCand.w >= 110.0f,
          "1A local bleed bubble unexpected: (%.1f, %.1f, %.1f, %.1f)",
          localCand.x, localCand.y, localCand.w, localCand.h);

    // Part B & C: 256x256 ROI where x=[0..63] is off-page pure white padding and x=[64..255] is the page.
    constexpr int32_t kValidX0 = 64;
    TestImage roi;
    CHECK(roi.init(256, 256, 255), "1A roi init failed");
    // Draw a distinct gray background on the physical page outside the bleed bubble so the bubble is well-defined.
    roi.fillRect(kValidX0, 0, 256 - kValidX0, 256, 175);
    // Half-ellipse bleed bubble open along x = kValidX0 (left half x < 64 stays pure white 255 off-page padding!).
    roi.ellipse(kValidX0, 128, 96, 84, 252, 0);
    roi.ellipse(kValidX0, 128, 96, 84, 12, 4);
    roi.fillRect(0, 0, kValidX0, 256, 255);  // Pure white off-page padding on x < 64
    roi.drawText(106, 128, 3, 3, 12, 8, 10, 5, 5);

    // Part B: U-Net forward path + Stage-3 clipped extraction + Stage-4 clipped Guided Filter cutout.
    static const char* kMabmPaths[] = {
        "android/app/src/standard/assets/bubble_micro_unet_v2.mabm",
        "app/src/standard/assets/bubble_micro_unet_v2.mabm",
        "../app/src/standard/assets/bubble_micro_unet_v2.mabm",
        "../../standard/assets/bubble_micro_unet_v2.mabm",
    };
    size_t mabmSize = 0u;
    uint8_t* mabmBytes = readFileBytes(kMabmPaths, 4, &mabmSize);
    CHECK(mabmBytes != nullptr && mabmSize >= BUBBLE_MABM_HEADER_BYTES, "1A load .mabm failed");

    BubbleMicroUNetModelC model;
    bubbleMicroUNetModelInit(&model);
    CHECK(bubbleMicroUNetModelLoad(&model, mabmBytes, mabmSize) == BUBBLE_STATUS_OK, "1A model load failed");
    CHECK(model.loaded == 1u && model.archId == 5u && model.inputSize == 384u &&
              model.inChannels == 5u && model.outChannels == 3u && model.quantMode == 2u &&
              model.crc32 == 0x44e353a8u,
          "v5-Unified-22 BubbleMicroUNet arch=5 W8A8 3-head CRC32 must match 0x44e353a8");
    free(mabmBytes);

    const int32_t mS = static_cast<int32_t>(model.inputSize);
    const size_t mHw = static_cast<size_t>(mS) * static_cast<size_t>(mS);
    const int32_t mValidX0 = (kValidX0 * mS) / 256;
    TestImage roiModel;
    CHECK(roiModel.init(mS, mS, 255), "1A model ROI init failed");
    roiModel.fillRect(0, 0, mValidX0, mS, 255);
    roiModel.ellipse((106 * mS) / 256, (128 * mS) / 256, (44 * mS) / 256, (66 * mS) / 256, 255, 0);
    roiModel.ellipse((106 * mS) / 256, (128 * mS) / 256, (44 * mS) / 256, (66 * mS) / 256, 12, (4 * mS) / 256);
    roiModel.fillRect(0, 0, mValidX0, mS, 255);
    roiModel.drawText((106 * mS) / 256, (128 * mS) / 256, 3, 3, (12 * mS) / 256, (8 * mS) / 256, (10 * mS) / 256, (5 * mS) / 256, (5 * mS) / 256);

    float* inp = static_cast<float*>(malloc(static_cast<size_t>(model.inChannels) * mHw * sizeof(float)));
    float* unetProb = static_cast<float*>(malloc(mHw * sizeof(float)));
    float* unetRim = static_cast<float*>(malloc(mHw * sizeof(float)));
    float* unetNeck = static_cast<float*>(malloc(mHw * sizeof(float)));
    CHECK(inp != nullptr && unetProb != nullptr && unetRim != nullptr && unetNeck != nullptr, "1A alloc failed");
    const float tapXModel = 106.0f * (static_cast<float>(mS) / 256.0f);
    const float tapYModel = 128.0f * (static_cast<float>(mS) / 256.0f);
    CHECK(bubbleBuildMicroUNetInputRgbaV4(roiModel.rgba, roiModel.stride, mS, static_cast<int32_t>(model.inChannels), tapXModel, tapYModel, 0u, inp) == BUBBLE_STATUS_OK,
          "1A build input v4 failed");
    CHECK(bubbleMicroUNetForwardV4(&model, nullptr, inp, unetProb, unetRim, unetNeck, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "1A U-Net v4 forward failed");
    free(inp);
    bubbleMicroUNetModelFree(&model);

    // Explicitly inject synthetic off-page bleed in x < mValidX0 to prove Stage-3 pre-clipping hard-zeroes it.
    for (int32_t y = (52 * mS) / 256; y <= (204 * mS) / 256; ++y) {
        for (int32_t x = (16 * mS) / 256; x < mValidX0; ++x) {
            unetProb[static_cast<size_t>(y) * mS + static_cast<size_t>(x)] = 0.94f;
        }
    }
    BubbleMaskBoundsC unetBounds{};
    const BubbleStatusC unetSt = extractTightBubbleBoundsWithBarrierV4(
        unetProb, unetRim, unetNeck,
        roiModel.rgba, roiModel.stride, mS, 0u, 2u,
        tapXModel, tapYModel, 0.45f, 3, 1u,
        mValidX0, 0, mS, mS,
        unetProb, unetRim, &unetBounds);
    CHECK(unetSt == BUBBLE_STATUS_OK, "1A U-Net v4 Stage-3 clipped extraction failed: %d", unetSt);
    CHECK(unetBounds.minX >= mValidX0 && unetBounds.maxX <= (172 * mS) / 256,
          "1A U-Net bounds out of physical page: [%d..%d]", unetBounds.minX, unetBounds.maxX);
    for (int32_t y = 0; y < mS; ++y) {
        for (int32_t x = 0; x < mValidX0; ++x) {
            CHECK(unetProb[static_cast<size_t>(y) * mS + static_cast<size_t>(x)] == 0.0f,
                  "1A U-Net off-page mask leaked at (%d,%d): %.4f", x, y, unetProb[static_cast<size_t>(y) * mS + static_cast<size_t>(x)]);
        }
    }

    // Verify Stage-4 Guided Filter clipped cutout never bleeds off-page white padding into foreground alpha.
    TestImage fgCutout;
    TestImage shadowCutout;
    CHECK(fgCutout.init(mS, mS, 240) && shadowCutout.init(mS, mS, 0), "1A cutout init failed");
    memcpy(fgCutout.rgba, roiModel.rgba, static_cast<size_t>(roiModel.stride) * static_cast<size_t>(mS));
    CHECK(applyGuidedStickerCutoutRgbaDualClipped(
              roiModel.rgba, roiModel.stride,
              fgCutout.rgba, fgCutout.stride,
              shadowCutout.rgba, shadowCutout.stride,
              mS, mS,
              unetProb, unetRim, mS,
              0.0f, 0.0f, static_cast<float>(mS), static_cast<float>(mS),
              8, 5, 4, 4, 2,
              0u, unetBounds.isDarkBubble,
              mValidX0, 0, mS, mS,
              nullptr, nullptr) == BUBBLE_STATUS_OK,
          "1A applyGuidedStickerCutoutRgbaDualClipped failed");
    for (int32_t y = 0; y < mS; ++y) {
        const uint8_t* row = fgCutout.rgba + static_cast<size_t>(y) * static_cast<size_t>(fgCutout.stride);
        for (int32_t x = 0; x < mValidX0; ++x) {
            const uint8_t* px = row + static_cast<size_t>(x) * 4u;
            CHECK(px[0] == 0u && px[1] == 0u && px[2] == 0u && px[3] == 0u,
                  "1A Guided cutout bled into off-page white padding at (%d,%d): (%u,%u,%u,%u)",
                  x, y, px[0], px[1], px[2], px[3]);
        }
    }
    CHECK(fgCutout.rgba[((128 * mS) / 256) * fgCutout.stride + ((106 * mS) / 256) * 4 + 3] == 255u,
          "1A bubble interior must stay opaque after clipped cutout");
    free(unetProb);
    free(unetRim);
    free(unetNeck);

    // Part C: E-Ink classic flood kernel must NOT flood into x < 64 off-page white padding.
    float classicProb[256 * 256];
    CHECK(predictClassicBubbleMask256Clipped(
              roi.rgba, roi.stride, 106.0f, 128.0f, 0u,
              kValidX0, 0, 256, 256,
              classicProb, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "1A classic clipped mask failed");
    for (int32_t y = 0; y < 256; ++y) {
        for (int32_t x = 0; x < kValidX0; ++x) {
            CHECK(classicProb[y * 256 + x] == 0.0f,
                  "1A classic flood leaked into off-page padding at (%d,%d): %.4f",
                  x, y, classicProb[y * 256 + x]);
        }
    }
    CHECK(classicProb[128 * 256 + 106] > 0.8f,
          "1A classic bleed bubble interior must be foreground, got %.3f", classicProb[128 * 256 + 106]);

    BubbleMaskBoundsC classicBounds{};
    CHECK(extractTightBubbleBoundsWithBarrier256Clipped(
              classicProb, roi.rgba, roi.stride, 0u, 2u,
              106.0f, 128.0f, 0.45f, 3, 1u,
              kValidX0, 0, 256, 256, &classicBounds) == BUBBLE_STATUS_OK,
          "1A classic Stage-3 clipped extraction failed");
    CHECK(classicBounds.minX >= kValidX0 && classicBounds.maxX <= 172,
          "1A classic bounds out of physical page: [%d..%d]", classicBounds.minX, classicBounds.maxX);
    for (int32_t y = 0; y < 256; ++y) {
        for (int32_t x = 0; x < kValidX0; ++x) {
            CHECK(classicProb[y * 256 + x] == 0.0f,
                  "1A classic post-Stage-3 off-page mask non-zero at (%d,%d): %.4f",
                  x, y, classicProb[y * 256 + x]);
        }
    }

    // Empty / inverted valid rect must safely return BUBBLE_STATUS_NOT_FOUND.
    CHECK(predictClassicBubbleMask256Clipped(
              roi.rgba, roi.stride, 106.0f, 128.0f, 0u,
              128, 0, 128, 256, classicProb, nullptr, nullptr) == BUBBLE_STATUS_NOT_FOUND,
          "1A empty valid rect in classic kernel must return NOT_FOUND");
    CHECK(extractTightBubbleBoundsWithBarrier256Clipped(
              classicProb, roi.rgba, roi.stride, 0u, 2u,
              106.0f, 128.0f, 0.45f, 3, 1u,
              200, 0, 100, 256, &classicBounds) == BUBBLE_STATUS_NOT_FOUND,
          "1A inverted valid rect in Stage-3 must return NOT_FOUND");
    return true;
}

// 30. (1B) 1px black-bordered bubble flush at x=0 survives closeMaskInPlace clamp-to-edge erode
static bool test1BOnePxFlushBorderAtX0SurvivesClosing() {
    TestImage img;
    CHECK(img.init(400, 320, 248), "1B init failed");
    // Rectangular bubble flush with x=0 where the left wall is strictly 1px thick at x=0.
    // Under the old zero-out erode bug, wiping x=0 opened the interior directly into the white background!
    img.fillRect(0, 80, 160, 5, 10);    // top wall
    img.fillRect(0, 220, 160, 5, 10);   // bottom wall
    img.fillRect(155, 80, 5, 145, 10);  // right wall
    img.fillRect(0, 80, 1, 145, 10);    // 1px left wall right on x=0
    img.drawText(82, 152, 4, 3, 10, 12, 14, 6, 7);

    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    BubbleCandidateC out[8];
    int32_t count = 0;
    CHECK(detectBubblesRgba(img.rgba, img.width, img.height, img.stride,
                            400.0f, 320.0f, &cfg, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "1B detect failed");
    CHECK(count == 1 && out[0].kind == BUBBLE_KIND_WHITE,
          "1B 1px border at x=0 must yield 1 white bubble, got count=%d", count);
    const float overlap = rectIou(out[0].x, out[0].y, out[0].w, out[0].h, 1.0f, 85.0f, 154.0f, 135.0f);
    CHECK(overlap > 0.75f, "1B IoU too low: %.3f rect=(%.1f,%.1f,%.1f,%.1f)",
          overlap, out[0].x, out[0].y, out[0].w, out[0].h);
    return true;
}

// 31. (1C) Tall narrow bubble waist-cut by FastROI local window is cleanly detected
static bool test1CFastRoiSlicedTallNarrowBubble() {
    TestImage page;
    CHECK(page.init(1200, 1800, 248), "1C init failed");
    // Tall narrow manga bubble (184 x 1120 -> aspect ~0.23 inside 960x960 FastROI) with detached dialogue strokes.
    page.outlineRect(400, 240, 184, 1120, 8, 10);
    for (int32_t row = 0; row < 14; ++row) {
        page.fillRect(444, 290 + row * 72, 24, 38, 10);
        page.fillRect(508, 290 + row * 72, 24, 38, 10);
    }

    // Simulate FastROI window centered on tap (492, 500): slices the tall bubble cleanly at ROI bottom edge.
    const BubbleRegionC roi = computeLocalBubbleBounds(492.0f, 500.0f, 1200, 1800, 240, 480, 0.50f);
    CHECK(roi.sw == 960 && roi.sh == 960, "1C expected 960x960 FastROI, got %dx%d", roi.sw, roi.sh);
    CHECK(roi.sy + roi.sh < 1360, "1C FastROI must waist-cut the tall bubble at bottom edge");

    BubbleDetectConfigC fastRoiCfg = bubbleDetectConfigDefault();
    fastRoiCfg.maxWorkingSide = 768;
    fastRoiCfg.roiX = roi.sx;
    fastRoiCfg.roiY = roi.sy;
    fastRoiCfg.roiW = roi.sw;
    fastRoiCfg.roiH = roi.sh;
    BubbleCandidateC out[8];
    int32_t count = 0;
    CHECK(detectBubblesRgba(page.rgba, page.width, page.height, page.stride,
                            1200.0f, 1800.0f, &fastRoiCfg, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "1C FastROI detect failed");
    CHECK(count == 1 && out[0].kind == BUBBLE_KIND_WHITE,
          "1C expected 1 waist-cut tall bubble in FastROI, got count=%d", count);
    CHECK(out[0].x <= 425.0f && (out[0].x + out[0].w) >= 560.0f &&
              out[0].y <= 265.0f && (out[0].y + out[0].h) >= 940.0f,
          "1C FastROI bubble bounds unexpected: (%.1f,%.1f,%.1f,%.1f)",
          out[0].x, out[0].y, out[0].w, out[0].h);

    BubbleLocalConfigC localCfg = bubbleLocalConfigDefault();
    BubbleCandidateC localOut{};
    CHECK(detectLocalBubbleRgba(page.rgba, page.width, page.height, page.stride,
                                1200.0f, 1800.0f, 492.0f, 500.0f, &localCfg, &localOut,
                                nullptr, nullptr) == BUBBLE_STATUS_OK,
          "1C detectLocalBubbleRgba failed");
    CHECK(492.0f >= localOut.x && 492.0f <= localOut.x + localOut.w &&
              500.0f >= localOut.y && 500.0f <= localOut.y + localOut.h,
          "1C local bubble must cover tap (492,500), got (%.1f,%.1f,%.1f,%.1f)",
          localOut.x, localOut.y, localOut.w, localOut.h);
    return true;
}

// 32. (1D) Edge medium-large bubble (>22% local ROI, <12% full page) + 800x12000 long-strip small bubble
static bool test1DEdgeMediumLargeBubbleAndLongStripSmallBubbleCap() {
    // Part A: Edge-adjacent medium-large bubble occupying ~32% of 960x960 local ROI (>22%) but ~7.8% (<12%) of 1600x2400 page.
    TestImage page;
    CHECK(page.init(1600, 2400, 248), "1D page init failed");
    page.outlineRect(24, 400, 424, 720, 10, 10);
    page.drawText(236, 760, 5, 6, 10, 28, 34, 18, 22);

    BubbleDetectConfigC roiCfg = bubbleDetectConfigDefault();
    roiCfg.maxWorkingSide = 768;
    roiCfg.roiX = 0;
    roiCfg.roiY = 280;
    roiCfg.roiW = 960;
    roiCfg.roiH = 960;
    BubbleCandidateC out[8];
    int32_t count = 0;
    CHECK(detectBubblesRgba(page.rgba, page.width, page.height, page.stride,
                            1600.0f, 2400.0f, &roiCfg, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "1D FastROI detect failed");
    CHECK(count == 1 && out[0].kind == BUBBLE_KIND_WHITE,
          "1D edge medium-large bubble (>22%% ROI, <12%% full page) must be detected, got count=%d", count);
    const float overlap = rectIou(out[0].x, out[0].y, out[0].w, out[0].h, 34.0f, 410.0f, 404.0f, 700.0f);
    CHECK(overlap > 0.75f, "1D FastROI IoU too low: %.3f rect=(%.1f,%.1f,%.1f,%.1f)",
          overlap, out[0].x, out[0].y, out[0].w, out[0].h);

    BubbleLocalConfigC localCfg = bubbleLocalConfigDefault();
    BubbleCandidateC localCand{};
    CHECK(detectLocalBubbleRgba(page.rgba, page.width, page.height, page.stride,
                                1600.0f, 2400.0f, 236.0f, 760.0f, &localCfg, &localCand,
                                nullptr, nullptr) == BUBBLE_STATUS_OK,
          "1D detectLocalBubbleRgba failed");
    CHECK(rectIou(localCand.x, localCand.y, localCand.w, localCand.h, 34.0f, 410.0f, 404.0f, 700.0f) > 0.75f,
          "1D local IoU too low: (%.1f,%.1f,%.1f,%.1f)",
          localCand.x, localCand.y, localCand.w, localCand.h);

    // Part B: 800x12000 ultra-tall webtoon strip with a small bubble (~1650 px interior area:
    // < 0.0002 * 800 * 12000 = 1920 px so uncapped fullSrcW*fullSrcH WOULD kill it, while
    // outer width 76px > maxStrokeWidth(61px) ensures barrier classification and strip-capped
    // 800 * 1600 = 1,280,000 keeps areaFraction ~ 0.0013 >= 0.0002!).
    TestImage strip;
    CHECK(strip.init(800, 12000, 248), "1D 800x12000 strip init failed");
    strip.ellipse(400, 6000, 38, 18, 10, 3);
    strip.fillRect(380, 5994, 7, 12, 10);
    strip.fillRect(396, 5994, 7, 12, 10);
    strip.fillRect(412, 5994, 7, 12, 10);

    BubbleLocalConfigC stripLocalCfg = bubbleLocalConfigDefault();
    BubbleCandidateC stripLocal{};
    CHECK(detectLocalBubbleRgba(strip.rgba, strip.width, strip.height, strip.stride,
                                800.0f, 12000.0f, 400.0f, 6000.0f, &stripLocalCfg, &stripLocal,
                                nullptr, nullptr) == BUBBLE_STATUS_OK,
          "1D 800x12000 local small bubble must NOT be killed by uncapped reference area");
    CHECK(rectIou(stripLocal.x, stripLocal.y, stripLocal.w, stripLocal.h, 362.0f, 5982.0f, 76.0f, 36.0f) > 0.55f,
          "1D 800x12000 local small bubble rect mismatch: (%.1f,%.1f,%.1f,%.1f)",
          stripLocal.x, stripLocal.y, stripLocal.w, stripLocal.h);

    BubbleDetectConfigC stripRoiCfg = bubbleDetectConfigDefault();
    stripRoiCfg.maxWorkingSide = 768;
    stripRoiCfg.roiX = 0;
    stripRoiCfg.roiY = 5600;
    stripRoiCfg.roiW = 800;
    stripRoiCfg.roiH = 800;
    count = 0;
    CHECK(detectBubblesRgba(strip.rgba, strip.width, strip.height, strip.stride,
                            800.0f, 12000.0f, &stripRoiCfg, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "1D 800x12000 FastROI detect failed");
    CHECK(count == 1 && out[0].kind == BUBBLE_KIND_WHITE,
          "1D 800x12000 FastROI small bubble must survive strip-capped ref area, got count=%d", count);
    return true;
}

// 33. (1E) 60px white page margins + L-shaped corner margin + bottom page number "41" yield strictly 0 false positives
static bool test1EWhitePageMarginsAndBottomPageNumberZeroFalsePositives() {
    auto drawPageNumber41 = [](TestImage& img, int32_t cx, int32_t cy) {
        // Digit '4'
        img.fillRect(cx - 16, cy - 10, 3, 12, 10);
        img.fillRect(cx - 16, cy, 12, 3, 10);
        img.fillRect(cx - 7, cy - 10, 3, 20, 10);
        // Digit '1'
        img.fillRect(cx + 6, cy - 10, 3, 20, 10);
    };

    // Case A: Full 60px pure white margin on all 4 sides around a panel + bottom page number "41".
    TestImage fullMargin;
    CHECK(fullMargin.init(800, 1200, 252), "1E fullMargin init failed");
    fullMargin.fillRect(60, 60, 680, 1080, 155);
    fullMargin.outlineRect(60, 60, 680, 1080, 6, 10);
    drawPageNumber41(fullMargin, 400, 1170);

    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    BubbleCandidateC out[8];
    int32_t count = 0;
    CHECK(detectBubblesRgba(fullMargin.rgba, fullMargin.width, fullMargin.height, fullMargin.stride,
                            800.0f, 1200.0f, &cfg, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "1E fullMargin detect failed");
    CHECK(count == 0, "1E 4-side 60px white margin + page number '41' must yield 0 bubbles, got %d", count);

    BubbleLocalConfigC localCfg = bubbleLocalConfigDefault();
    BubbleCandidateC localOut{};
    CHECK(detectLocalBubbleRgba(fullMargin.rgba, fullMargin.width, fullMargin.height, fullMargin.stride,
                                800.0f, 1200.0f, 400.0f, 1170.0f, &localCfg, &localOut,
                                nullptr, nullptr) == BUBBLE_STATUS_NOT_FOUND,
          "1E local tap on bottom margin page number '41' must return NOT_FOUND");

    // Case B: Isolated L-shaped 60px pure white corner margin (left + bottom only, bt = 1|8) + page number "41".
    TestImage lMargin;
    CHECK(lMargin.init(800, 1200, 252), "1E lMargin init failed");
    lMargin.fillRect(60, 0, 740, 1140, 150);
    lMargin.outlineRect(60, 0, 740, 1140, 6, 10);
    lMargin.fillRect(0, 0, 60, 420, 15);        // Bleed block sealing top of left margin
    lMargin.fillRect(540, 1140, 260, 60, 15);   // Bleed block sealing right of bottom margin
    drawPageNumber41(lMargin, 300, 1170);

    count = 0;
    CHECK(detectBubblesRgba(lMargin.rgba, lMargin.width, lMargin.height, lMargin.stride,
                            800.0f, 1200.0f, &cfg, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "1E lMargin detect failed");
    CHECK(count == 0, "1E L-shaped 60px corner margin + page number '41' must yield 0 bubbles, got %d", count);
    CHECK(detectLocalBubbleRgba(lMargin.rgba, lMargin.width, lMargin.height, lMargin.stride,
                                800.0f, 1200.0f, 300.0f, 1170.0f, &localCfg, &localOut,
                                nullptr, nullptr) == BUBBLE_STATUS_NOT_FOUND,
          "1E local tap on L-shaped corner margin page number '41' must return NOT_FOUND");
    return true;
}

// 34. Default allowSilent=0 rejects 0-stroke hollow circle while preserving centered single-symbol (?/!) bubbles
static bool testDefaultAllowSilentZeroRejectsHollowCircleKeepsSingleSymbol() {
    const BubbleDetectConfigC defDetect = bubbleDetectConfigDefault();
    const BubbleLocalConfigC defLocal = bubbleLocalConfigDefault();
    CHECK(defDetect.allowSilent == 0u, "bubbleDetectConfigDefault().allowSilent must default to 0");
    CHECK(defLocal.allowSilent == 0u, "bubbleLocalConfigDefault().allowSilent must default to 0");
    CHECK(defLocal.minRadius == 280, "bubbleLocalConfigDefault().minRadius must default to 280, got %d", defLocal.minRadius);
    CHECK(defLocal.maxRadius == 720, "bubbleLocalConfigDefault().maxRadius must default to 720, got %d", defLocal.maxRadius);
    CHECK(fabsf(defLocal.radiusRatio - 0.65f) < 1e-5f,
          "bubbleLocalConfigDefault().radiusRatio must default to 0.65, got %.3f", defLocal.radiusRatio);
    const BubbleRegionC expandedLocal = computeLocalBubbleBounds(
        800.0f, 1200.0f, 1600, 2400, defLocal.minRadius, defLocal.maxRadius, defLocal.radiusRatio);
    CHECK(expandedLocal.sx == 80 && expandedLocal.sy == 480 && expandedLocal.sw == 1440 && expandedLocal.sh == 1440,
          "expanded local bounds expected (80,480,1440,1440), got (%d,%d,%d,%d)",
          expandedLocal.sx, expandedLocal.sy, expandedLocal.sw, expandedLocal.sh);
    const BubbleRegionC fallbackRatio = computeLocalBubbleBounds(400.0f, 600.0f, 800, 1200, 0, 720, 0.0f);
    CHECK(fallbackRatio.sw == 800 && fallbackRatio.sh == 1040,
          "computeLocalBubbleBounds fallback ratio=0.65 expected 800x1040, got %dx%d",
          fallbackRatio.sw, fallbackRatio.sh);

    // 1) 0-stroke pure hollow geometric circle (thin pen outline, areaFraction ~ 0.055 inside [0.002, 0.08], stdDev < 14) ->
    //    rejected under default allowSilent=0 (both full & local), accepted only if allowSilent=1.
    TestImage hollow;
    CHECK(hollow.init(600, 480, 248), "hollow init failed");
    hollow.ellipse(300, 240, 74, 74, 10, 3);

    BubbleCandidateC out[8];
    int32_t count = 0;
    CHECK(detectBubblesRgba(hollow.rgba, hollow.width, hollow.height, hollow.stride,
                            600.0f, 480.0f, &defDetect, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "hollow full detect failed");
    CHECK(count == 0, "0-stroke hollow circle must be rejected under default allowSilent=0, got %d", count);

    BubbleCandidateC localOut{};
    CHECK(detectLocalBubbleRgba(hollow.rgba, hollow.width, hollow.height, hollow.stride,
                                600.0f, 480.0f, 300.0f, 240.0f, &defLocal, &localOut,
                                nullptr, nullptr) == BUBBLE_STATUS_NOT_FOUND,
          "0-stroke hollow circle local detect must return NOT_FOUND under default allowSilent=0");

    // Sanity check: explicit allowSilent=1 still allows opt-in silent bubbles.
    BubbleDetectConfigC optInSilent = defDetect;
    optInSilent.allowSilent = 1;
    count = 0;
    CHECK(detectBubblesRgba(hollow.rgba, hollow.width, hollow.height, hollow.stride,
                            600.0f, 480.0f, &optInSilent, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "opt-in allowSilent=1 detect failed");
    CHECK(count == 1, "explicit allowSilent=1 sanity check expected 1 bubble, got %d", count);

    // 2) Single centered detached stroke bubble (e.g., single-glyph symbol) still detected under default allowSilent=0.
    TestImage singleGlyph;
    CHECK(singleGlyph.init(400, 320, 248), "singleGlyph init failed");
    singleGlyph.ellipse(200, 160, 72, 60, 10, 5);
    singleGlyph.fillRect(196, 151, 8, 18, 10);  // Strictly 1 centered detached stroke (<= maxStrokeHeight=22)
    count = 0;
    CHECK(detectBubblesRgba(singleGlyph.rgba, singleGlyph.width, singleGlyph.height, singleGlyph.stride,
                            400.0f, 320.0f, &defDetect, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "singleGlyph detect failed");
    CHECK(count == 1 && out[0].kind == BUBBLE_KIND_WHITE,
          "1 centered detached stroke bubble must be detected under default allowSilent=0, got %d", count);

    // 3) Classic '?' and '!' bubbles detected cleanly under default allowSilent=0 (full & local).
    TestImage qMark;
    CHECK(qMark.init(600, 480, 248), "qMark init failed");
    qMark.ellipse(300, 240, 88, 76, 10, 5);
    // '?' top hook (1 connected stroke, h=24 <= maxStrokeHeight=34) + bottom dot
    qMark.fillRect(290, 220, 20, 5, 10);
    qMark.fillRect(305, 225, 5, 9, 10);
    qMark.fillRect(297, 231, 13, 5, 10);
    qMark.fillRect(297, 236, 5, 8, 10);
    qMark.fillRect(297, 250, 6, 6, 10);
    count = 0;
    CHECK(detectBubblesRgba(qMark.rgba, qMark.width, qMark.height, qMark.stride,
                            600.0f, 480.0f, &defDetect, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "qMark detect failed");
    CHECK(count == 1 && out[0].kind == BUBBLE_KIND_WHITE,
          "'?' bubble must be detected under default allowSilent=0, got %d", count);
    CHECK(detectLocalBubbleRgba(qMark.rgba, qMark.width, qMark.height, qMark.stride,
                                600.0f, 480.0f, 300.0f, 240.0f, &defLocal, &localOut,
                                nullptr, nullptr) == BUBBLE_STATUS_OK,
          "'?' bubble local detect must succeed under default allowSilent=0");

    TestImage exclMark;
    CHECK(exclMark.init(600, 480, 248), "exclMark init failed");
    exclMark.ellipse(300, 240, 88, 76, 10, 5);
    exclMark.fillRect(297, 220, 6, 24, 10);
    exclMark.fillRect(297, 250, 6, 6, 10);
    count = 0;
    CHECK(detectBubblesRgba(exclMark.rgba, exclMark.width, exclMark.height, exclMark.stride,
                            600.0f, 480.0f, &defDetect, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "exclMark detect failed");
    CHECK(count == 1 && out[0].kind == BUBBLE_KIND_WHITE,
          "'!' bubble must be detected under default allowSilent=0, got %d", count);
    return true;
}

// 35. Stage-1 single-centered-symbol 1:1 parity with Web:
//     non-border-touching allows 0.65 <= borderClosure < 0.72 (and bypasses text.score < 0.12),
//     while border-touching gaps strictly still require borderClosure >= 0.72.
static bool testStage1SingleCenteredSymbolClosureAndScoreOrderParity() {
    // 1) Direct Stage-1 gate assertions: non-border-touching (bt == 0) single centered symbol
    //    with 0.65 <= borderClosure < 0.72 MUST pass regardless of textScore < 0.12 vs >= 0.12.
    CHECK(bubbleStage1PassesWhiteTextGate(0u, 0u, 1, 1, 0.22, 240.0, 232.0, 0.65) == 1u,
          "bt=0 single centered symbol at exact borderClosure=0.65 must be admitted");
    CHECK(bubbleStage1PassesWhiteTextGate(0u, 0u, 1, 1, 0.22, 240.0, 232.0, 0.68) == 1u,
          "bt=0 single centered symbol at borderClosure=0.68 (< 0.72) must be admitted");
    CHECK(bubbleStage1PassesWhiteTextGate(0u, 0u, 1, 1, 0.08, 240.0, 232.0, 0.68) == 1u,
          "bt=0 single centered symbol at borderClosure=0.68 with textScore=0.08 < 0.12 must bypass score gate (Web 1:1)");
    CHECK(bubbleStage1PassesWhiteTextGate(0u, 0u, 1, 1, 0.08, 240.0, 232.0, 0.719) == 1u,
          "bt=0 single centered symbol at borderClosure=0.719 with textScore < 0.12 must be admitted");
    CHECK(bubbleStage1PassesWhiteTextGate(0u, 0u, 1, 1, 0.22, 240.0, 232.0, 0.649) == 0u,
          "bt=0 single centered symbol below borderClosure=0.65 must be rejected");

    // 2) Border-touching (bt != 0) gaps MUST still require borderClosure >= 0.72.
    const uint8_t edgeMasks[4] = {1u, 2u, 4u, 8u};
    for (int i = 0; i < 4; ++i) {
        CHECK(bubbleStage1PassesWhiteTextGate(edgeMasks[i], 0u, 1, 1, 0.22, 240.0, 232.0, 0.68) == 0u,
              "bt=%u single centered symbol at borderClosure=0.68 must be rejected (< 0.72)", edgeMasks[i]);
        CHECK(bubbleStage1PassesWhiteTextGate(edgeMasks[i], 0u, 1, 1, 0.22, 240.0, 232.0, 0.719) == 0u,
              "bt=%u single centered symbol at borderClosure=0.719 must be rejected (< 0.72)", edgeMasks[i]);
        CHECK(bubbleStage1PassesWhiteTextGate(edgeMasks[i], 0u, 1, 1, 0.08, 240.0, 232.0, 0.72) == 1u,
              "bt=%u single centered symbol at borderClosure=0.72 must be admitted", edgeMasks[i]);
    }

    // 3) Negative guardrails: multi-stroke with low score, off-center single stroke, or dim interior.
    CHECK(bubbleStage1PassesWhiteTextGate(0u, 0u, 2, 1, 0.11, 240.0, 232.0, 0.95) == 0u,
          "multi-stroke bubble with textScore=0.11 < 0.12 and silent=0 must be rejected");
    CHECK(bubbleStage1PassesWhiteTextGate(0u, 0u, 2, 1, 0.12, 240.0, 232.0, 0.95) == 1u,
          "multi-stroke bubble with textScore=0.12 must be admitted");
    CHECK(bubbleStage1PassesWhiteTextGate(0u, 0u, 1, 0, 0.25, 240.0, 232.0, 0.95) == 0u,
          "single off-center stroke must be rejected");
    CHECK(bubbleStage1PassesWhiteTextGate(0u, 0u, 1, 1, 0.25, 209.0, 232.0, 0.95) == 0u,
          "single centered stroke with meanLuma=209 < 210 must be rejected");
    CHECK(bubbleStage1PassesWhiteTextGate(0u, 0u, 1, 1, 0.25, 240.0, 194.0, 0.95) == 0u,
          "single centered stroke with rawNonInkMean=194 < 195 must be rejected");
    CHECK(bubbleStage1PassesWhiteTextGate(0u, 1u, 0, 0, 0.0, 200.0, 180.0, 0.85) == 1u,
          "explicit silent=1 must still bypass text gate");

    // 4) End-to-end detectBubblesRgba verification of Web 1:1 text.score < 0.12 bypass:
    //    Tall narrow bright white bubble (interior ~108x348, area ~30,000, candidateAspect ~0.31)
    //    with a single centered thin horizontal dash (10x3, textAspect ~3.33 -> textAspectScore == 0,
    //    density ~0.001 -> text.score ~0.118 < 0.12!). Must be detected under default allowSilent=0.
    TestImage tallDash;
    CHECK(tallDash.init(700, 700, 248), "tallDash init failed");
    tallDash.ellipse(350, 350, 60, 180, 10, 5);
    tallDash.fillRect(345, 349, 10, 3, 10);

    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    BubbleCandidateC out[8];
    int32_t count = 0;
    CHECK(detectBubblesRgba(tallDash.rgba, tallDash.width, tallDash.height, tallDash.stride,
                            700.0f, 700.0f, &cfg, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "tallDash detect failed");
    CHECK(count == 1 && out[0].kind == BUBBLE_KIND_WHITE,
          "tall narrow single-centered-dash bubble (text.score < 0.12) must be detected (Web 1:1), got count=%d",
          count);

    // 5) End-to-end border-touching left-bleed single-centered-symbol bubble vs broken border-touching gap:
    TestImage bleedSingle;
    CHECK(bleedSingle.init(600, 480, 248), "bleedSingle init failed");
    // Left-bleed oval sliced at x=0 with intact black outline on top/right/bottom and 1 centered glyph.
    bleedSingle.ellipse(24, 240, 96, 86, 10, 6);
    bleedSingle.fillRect(52, 231, 10, 18, 10);
    count = 0;
    CHECK(detectBubblesRgba(bleedSingle.rgba, bleedSingle.width, bleedSingle.height, bleedSingle.stride,
                            600.0f, 480.0f, &cfg, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "bleedSingle detect failed");
    CHECK(count == 1 && out[0].kind == BUBBLE_KIND_WHITE,
          "intact left-bleed single-centered-symbol bubble must be detected, got count=%d", count);

    // Open a wide gap in the right outline so the border-touching bubble leaks into the page margin -> rejected!
    bleedSingle.fillRect(108, 200, 24, 80, 248);
    count = 0;
    CHECK(detectBubblesRgba(bleedSingle.rgba, bleedSingle.width, bleedSingle.height, bleedSingle.stride,
                            600.0f, 480.0f, &cfg, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "bleedSingle broken-gap detect failed");
    CHECK(count == 0,
          "border-touching single-symbol region with broken outline gap must be rejected, got count=%d", count);

    return true;
}

// 36. (v4.4.2) Same-bubble head/tail dual-tap consistency over a 3-cavity staircase white-neck conjoined bubble
static bool testV442SameBubbleDualTapConsistency() {
    auto drawThickSegment = [](TestImage& img, float x0, float y0, float x1, float y1, float halfW, uint8_t val) {
        const float dx = x1 - x0;
        const float dy = y1 - y0;
        const float len2 = dx * dx + dy * dy;
        const float hw2 = halfW * halfW;
        for (int32_t y = 0; y < img.height; ++y) {
            for (int32_t x = 0; x < img.width; ++x) {
                const float px = static_cast<float>(x) - x0;
                const float py = static_cast<float>(y) - y0;
                float t = (len2 > 1e-5f) ? ((px * dx + py * dy) / len2) : 0.0f;
                if (t < 0.0f) t = 0.0f;
                if (t > 1.0f) t = 1.0f;
                const float cx = x0 + t * dx;
                const float cy = y0 + t * dy;
                const float ex = static_cast<float>(x) - cx;
                const float ey = static_cast<float>(y) - cy;
                if (ex * ex + ey * ey <= hw2) {
                    img.setPixel(x, y, val, val, val, 255u);
                }
            }
        }
    };

    TestImage tri;
    CHECK(tri.init(256, 256, 170), "tri init failed");
    // Black outer shell of 3-lobe staircase conjoined bubble
    tri.ellipse(72, 68, 36, 30, 12, 0);
    tri.ellipse(132, 118, 36, 30, 12, 0);
    tri.ellipse(186, 174, 36, 30, 12, 0);
    drawThickSegment(tri, 72.0f, 68.0f, 132.0f, 118.0f, 14.0f, 12u);
    drawThickSegment(tri, 132.0f, 118.0f, 186.0f, 174.0f, 14.0f, 12u);
    // Open white interior + white necks connecting all 3 cavities
    tri.ellipse(72, 68, 32, 26, 252, 0);
    tri.ellipse(132, 118, 32, 26, 252, 0);
    tri.ellipse(186, 174, 32, 26, 252, 0);
    drawThickSegment(tri, 72.0f, 68.0f, 132.0f, 118.0f, 9.0f, 252u);
    drawThickSegment(tri, 132.0f, 118.0f, 186.0f, 174.0f, 9.0f, 252u);
    // Small detached text strokes inside each lobe
    tri.fillRect(66, 62, 5, 12, 15);
    tri.fillRect(75, 62, 5, 12, 15);
    tri.fillRect(126, 112, 5, 12, 15);
    tri.fillRect(135, 112, 5, 12, 15);
    tri.fillRect(180, 168, 5, 12, 15);
    tri.fillRect(189, 168, 5, 12, 15);

    float* inpHead = static_cast<float*>(malloc(4u * 256u * 256u * sizeof(float)));
    float* inpTail = static_cast<float*>(malloc(4u * 256u * 256u * sizeof(float)));
    CHECK(inpHead != nullptr && inpTail != nullptr, "alloc failed");
    CHECK(bubbleBuildMicroUNetInputRgba256(tri.rgba, tri.stride, 72.0f, 68.0f, 0u, inpHead) == BUBBLE_STATUS_OK,
          "Ch4 head build failed");
    CHECK(bubbleBuildMicroUNetInputRgba256(tri.rgba, tri.stride, 186.0f, 174.0f, 0u, inpTail) == BUBBLE_STATUS_OK,
          "Ch4 tail build failed");

    const float* chTHead = inpHead + 3u * 256u * 256u;
    const float* chTTail = inpTail + 3u * 256u * 256u;
    // Far-end lobe MUST receive +0.30 cavHint even when tapping the opposite lobe (pure far Gaussian alone is < 0.05)!
    CHECK(chTHead[68 * 256 + 72] >= 0.70f, "head Ch4 at lobe1 too low: %.4f", chTHead[68 * 256 + 72]);
    CHECK(chTHead[118 * 256 + 132] >= 0.45f, "head Ch4 at lobe2 missing cavHint: %.4f", chTHead[118 * 256 + 132]);
    CHECK(chTHead[174 * 256 + 186] >= 0.30f, "head Ch4 at far lobe3 missing cavHint: %.4f", chTHead[174 * 256 + 186]);
    CHECK(chTTail[174 * 256 + 186] >= 0.70f, "tail Ch4 at lobe3 too low: %.4f", chTTail[174 * 256 + 186]);
    CHECK(chTTail[118 * 256 + 132] >= 0.45f, "tail Ch4 at lobe2 missing cavHint: %.4f", chTTail[118 * 256 + 132]);
    CHECK(chTTail[68 * 256 + 72] >= 0.30f, "tail Ch4 at far lobe1 missing cavHint: %.4f", chTTail[68 * 256 + 72]);
    CHECK(chTHead[240 * 256 + 12] < 0.15f && chTTail[12 * 256 + 240] < 0.15f,
          "outside background must not get cavHint: %.4f / %.4f",
          chTHead[240 * 256 + 12], chTTail[12 * 256 + 240]);
    free(inpHead);
    free(inpTail);

    // Stage-3 barrier isolation from head tap vs tail tap over the 3-lobe mask must produce near-identical masks.
    float probHead[256 * 256];
    float probTail[256 * 256];
    for (int32_t y = 0; y < 256; ++y) {
        const uint8_t* row = tri.rgba + static_cast<size_t>(y) * static_cast<size_t>(tri.stride);
        for (int32_t x = 0; x < 256; ++x) {
            const uint8_t v = row[x * 4];
            const float p = (v != 170u) ? 0.94f : 0.02f;
            probHead[y * 256 + x] = p;
            probTail[y * 256 + x] = p;
        }
    }
    BubbleMaskBoundsC bHead{};
    BubbleMaskBoundsC bTail{};
    CHECK(extractTightBubbleBoundsWithBarrier256(
              probHead, tri.rgba, tri.stride, 0u, 2u, 72.0f, 68.0f, 0.45f, 3, 1u, &bHead) == BUBBLE_STATUS_OK,
          "Stage-3 head tap failed");
    CHECK(extractTightBubbleBoundsWithBarrier256(
              probTail, tri.rgba, tri.stride, 0u, 2u, 186.0f, 174.0f, 0.45f, 3, 1u, &bTail) == BUBBLE_STATUS_OK,
          "Stage-3 tail tap failed");
    CHECK(bHead.minX <= 42 && bHead.maxX >= 216 && bHead.minY <= 44 && bHead.maxY >= 198,
          "head bounds clipped: [%d..%d, %d..%d]", bHead.minX, bHead.maxX, bHead.minY, bHead.maxY);
    CHECK(bTail.minX <= 42 && bTail.maxX >= 216 && bTail.minY <= 44 && bTail.maxY >= 198,
          "tail bounds clipped: [%d..%d, %d..%d]", bTail.minX, bTail.maxX, bTail.minY, bTail.maxY);

    int32_t inter = 0;
    int32_t uni = 0;
    for (size_t i = 0u; i < 256u * 256u; ++i) {
        const bool a = probHead[i] >= 0.5f;
        const bool b = probTail[i] >= 0.5f;
        if (a && b) ++inter;
        if (a || b) ++uni;
    }
    const float dualIou = uni > 0 ? static_cast<float>(inter) / static_cast<float>(uni) : 0.0f;
    CHECK(dualIou >= 0.99f, "dual-tap Stage-3 consistency IoU=%.4f < 0.99", dualIou);
    return true;
}

// 37. (v4.4.2) Anti-bleed regression (Patches #1 & #2): 45-deg diagonal tightly-touching pair with 2px AA black wall
static bool testV442Diagonal45DegAntiBleedPatch1And2() {
    auto drawAaCircle = [](TestImage& img, float cx, float cy, float radius, float strokeHalfW) {
        for (int32_t y = 0; y < img.height; ++y) {
            const float dy = static_cast<float>(y) - cy;
            for (int32_t x = 0; x < img.width; ++x) {
                const float dx = static_cast<float>(x) - cx;
                const float dist = sqrtf(dx * dx + dy * dy);
                if (dist <= radius - strokeHalfW - 0.8f) {
                    img.setPixel(x, y, 255u, 255u, 255u, 255u);
                } else if (fabsf(dist - radius) <= strokeHalfW) {
                    img.setPixel(x, y, 12u, 12u, 12u, 255u);
                } else if (fabsf(dist - radius) <= strokeHalfW + 0.8f) {
                    // Anti-aliased gray fringe around the 45-deg black outline
                    const float t = (fabsf(dist - radius) - strokeHalfW) / 0.8f;
                    const uint8_t v = static_cast<uint8_t>(12.0f + t * 185.0f);
                    img.setPixel(x, y, v, v, v, 255u);
                }
            }
        }
    };

    // Part A (Patch #1): Stage-1 candidate list MUST NOT merge two diagonal touching bubbles (~28% AABB overlap).
    TestImage stage1Page;
    CHECK(stage1Page.init(640, 640, 225), "stage1Page init failed");
    drawAaCircle(stage1Page, 268.0f, 372.0f, 116.0f, 2.2f);  // bottom-left
    drawAaCircle(stage1Page, 372.0f, 268.0f, 116.0f, 2.2f);  // top-right (~28% AABB overlap)
    stage1Page.drawText(254, 386, 3, 3, 12, 12, 14, 7, 7);
    stage1Page.drawText(380, 260, 3, 3, 12, 12, 14, 7, 7);

    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    BubbleCandidateC cands[16];
    int32_t candCount = 0;
    CHECK(detectBubblesRgba(stage1Page.rgba, stage1Page.width, stage1Page.height, stage1Page.stride,
                            640.0f, 640.0f, &cfg, cands, 16, &candCount, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "Stage-1 diagonal pair detect failed");
    CHECK(candCount == 2,
          "Patch #1: diagonal touching pair must stay 2 independent Stage-1 candidates, got %d", candCount);
    bool hasTR = false;
    bool hasBL = false;
    for (int32_t i = 0; i < candCount; ++i) {
        const bool coversTR = (380.0f >= cands[i].x && 380.0f <= cands[i].x + cands[i].w &&
                               260.0f >= cands[i].y && 260.0f <= cands[i].y + cands[i].h);
        const bool coversBL = (254.0f >= cands[i].x && 254.0f <= cands[i].x + cands[i].w &&
                               386.0f >= cands[i].y && 386.0f <= cands[i].y + cands[i].h);
        CHECK(!(coversTR && coversBL), "Patch #1: single candidate swallowed both diagonal bubbles!");
        if (coversTR) hasTR = true;
        if (coversBL) hasBL = true;
    }
    CHECK(hasTR && hasBL, "Patch #1: expected distinct top-right and bottom-left candidates");

    // Part B (Patch #2): Channel-4 v2.2 1px pre-erosion seals 2px AA 45-deg wall with ZERO cavHint leak!
    TestImage pair256;
    TestImage ctrlDarkBL;
    CHECK(pair256.init(256, 256, 225) && ctrlDarkBL.init(256, 256, 225), "pair256 init failed");
    drawAaCircle(pair256, 98.0f, 158.0f, 54.0f, 1.0f);    // bottom-left (2px AA black outline)
    drawAaCircle(pair256, 158.0f, 98.0f, 54.0f, 1.0f);    // top-right on top
    memcpy(ctrlDarkBL.rgba, pair256.rgba, static_cast<size_t>(pair256.stride) * 256u);
    // Paint bottom-left interior dark gray (90) in control image so it can never contribute to whiteCore/cavHint.
    for (int32_t y = 0; y < 256; ++y) {
        for (int32_t x = 0; x < 256; ++x) {
            const float dBL = hypotf(static_cast<float>(x) - 98.0f, static_cast<float>(y) - 158.0f);
            const float dTR = hypotf(static_cast<float>(x) - 158.0f, static_cast<float>(y) - 98.0f);
            if (dBL < 52.0f && dTR > 56.0f) {
                ctrlDarkBL.setPixel(x, y, 90u, 90u, 90u, 255u);
            }
        }
    }

    float* inpPair = static_cast<float*>(malloc(4u * 256u * 256u * sizeof(float)));
    float* inpCtrl = static_cast<float*>(malloc(4u * 256u * 256u * sizeof(float)));
    CHECK(inpPair != nullptr && inpCtrl != nullptr, "alloc failed");
    CHECK(bubbleBuildMicroUNetInputRgba256(pair256.rgba, pair256.stride, 158.0f, 98.0f, 0u, inpPair) == BUBBLE_STATUS_OK,
          "pair256 Ch4 build failed");
    CHECK(bubbleBuildMicroUNetInputRgba256(ctrlDarkBL.rgba, ctrlDarkBL.stride, 158.0f, 98.0f, 0u, inpCtrl) == BUBBLE_STATUS_OK,
          "ctrlDarkBL Ch4 build failed");

    const float* chTPair = inpPair + 3u * 256u * 256u;
    const float* chTCtrl = inpCtrl + 3u * 256u * 256u;
    CHECK(chTPair[98 * 256 + 158] >= 0.90f, "top-right tap should have active cavHint, got %.4f",
          chTPair[98 * 256 + 158]);
    float maxCh4LeakDiff = 0.0f;
    for (size_t i = 0u; i < 256u * 256u; ++i) {
        const float diff = fabsf(chTPair[i] - chTCtrl[i]);
        if (diff > maxCh4LeakDiff) maxCh4LeakDiff = diff;
    }
    CHECK(maxCh4LeakDiff < 1e-6f,
          "Patch #2: Channel-4 cavHint leaked across 2px AA 45-deg black wall (maxDiff=%.6f)", maxCh4LeakDiff);
    free(inpPair);
    free(inpCtrl);

    // Part C: Stage-3 barrier isolation must NOT swallow bottom-left bubble when tapping top-right.
    float probBoth[256 * 256];
    for (int32_t y = 0; y < 256; ++y) {
        for (int32_t x = 0; x < 256; ++x) {
            const float dBL = hypotf(static_cast<float>(x) - 98.0f, static_cast<float>(y) - 158.0f);
            const float dTR = hypotf(static_cast<float>(x) - 158.0f, static_cast<float>(y) - 98.0f);
            probBoth[y * 256 + x] = (dBL <= 55.0f || dTR <= 55.0f) ? 0.95f : 0.02f;
        }
    }
    BubbleMaskBoundsC trBounds{};
    CHECK(extractTightBubbleBoundsWithBarrier256(
              probBoth, pair256.rgba, pair256.stride, 0u, 2u, 158.0f, 98.0f, 0.45f, 3, 1u, &trBounds) ==
              BUBBLE_STATUS_OK,
          "Stage-3 diagonal pair isolation failed");
    CHECK(probBoth[98 * 256 + 158] >= 0.90f, "top-right center must remain preserved");
    for (int32_t y = 0; y < 256; ++y) {
        for (int32_t x = 0; x < 256; ++x) {
            const float dBL = hypotf(static_cast<float>(x) - 98.0f, static_cast<float>(y) - 158.0f);
            const float dTR = hypotf(static_cast<float>(x) - 158.0f, static_cast<float>(y) - 98.0f);
            if (dBL <= 36.0f && dTR >= 58.0f) {
                CHECK(probBoth[y * 256 + x] == 0.0f,
                      "Stage-3 swallowed bottom-left diagonal neighbor at (%d,%d): %.3f", x, y, probBoth[y * 256 + x]);
            }
        }
    }
    return true;
}

// 38. (v4.4.2 R5) 24-spike burst shout bubble passes via r=3 shaved core; thin comb/sieve noise rejected;
//     large high-conf L-bubble passes via adaptive minFillToBox=0.24
static bool testV442R5SpikyBurst24AndThinSieveRejection() {
    constexpr float kPiLocal = 3.14159265358979323846f;
    // Part A: 24-spike burst shout bubble (solid central torso r=50 + 24 narrow radial spikes reaching r=82;
    // raw compactness < 0.09 so legacy gate rejects, while r=3 shaved core compactness >= 0.22 admits!)
    float probBurst[256 * 256];
    uint8_t binBurst[256 * 256];
    memset(binBurst, 0, sizeof(binBurst));
    const float sector = (2.0f * kPiLocal) / 24.0f;
    int32_t burstArea = 0;
    for (int32_t y = 0; y < 256; ++y) {
        const float dy = static_cast<float>(y) - 128.0f;
        for (int32_t x = 0; x < 256; ++x) {
            const float dx = static_cast<float>(x) - 128.0f;
            const float r = hypotf(dx, dy);
            bool inside = (r <= 50.0f);
            if (!inside && r <= 82.0f) {
                const float ang = atan2f(dy, dx) + kPiLocal;
                const float inSector = fmodf(ang, sector);
                const float dAng = fabsf(inSector - 0.5f * sector);
                const float halfW = 2.4f * (1.0f - (r - 50.0f) / 34.0f);
                if (r * dAng <= halfW) {
                    inside = true;
                }
            }
            binBurst[y * 256 + x] = inside ? 1u : 0u;
            probBurst[y * 256 + x] = inside ? 0.92f : 0.02f;
            if (inside) ++burstArea;
        }
    }
    int32_t burstPerim = 0;
    for (int32_t y = 1; y < 255; ++y) {
        for (int32_t x = 1; x < 255; ++x) {
            const int32_t idx = y * 256 + x;
            if (!binBurst[idx]) continue;
            if (!binBurst[idx - 1] || !binBurst[idx + 1] || !binBurst[idx - 256] || !binBurst[idx + 256]) {
                ++burstPerim;
            }
        }
    }
    const float rawCompactness = (4.0f * kPiLocal * static_cast<float>(burstArea)) /
                                 (static_cast<float>(burstPerim) * static_cast<float>(burstPerim));
    CHECK(rawCompactness < 0.09f, "expected 24-spike burst raw compactness < 0.09, got %.4f", rawCompactness);

    BubbleMaskBoundsC burstBounds{};
    CHECK(extractTightBubbleBounds256(probBurst, 128.0f, 128.0f, 0.45f, 3, 1u, &burstBounds) == BUBBLE_STATUS_OK,
          "R5: 24-spike shout bubble (compactness=%.4f) must be admitted via r=3 shaved core", rawCompactness);
    CHECK(burstBounds.area >= burstArea * 95 / 100 && burstBounds.area <= burstArea,
          "burst area unexpected: %d vs %d", burstBounds.area, burstArea);

    // Part B: Open thin comb/sieve noise (3px-wide teeth + 4px spine -> shavedArea == 0 < 240 -> MUST reject!)
    float probMesh[256 * 256];
    for (size_t i = 0u; i < 256u * 256u; ++i) probMesh[i] = 0.02f;
    for (int32_t y = 58; y < 198; ++y) {
        for (int32_t x = 126; x < 130; ++x) {
            probMesh[y * 256 + x] = 0.92f;
        }
    }
    for (int32_t k = 0; k < 18; ++k) {
        const int32_t y0 = 58 + k * 8;
        for (int32_t y = y0; y < y0 + 3; ++y) {
            for (int32_t x = 68; x < 188; ++x) {
                probMesh[y * 256 + x] = 0.92f;
            }
        }
    }
    BubbleMaskBoundsC meshBounds{};
    CHECK(extractTightBubbleBounds256(probMesh, 128.0f, 128.0f, 0.45f, 3, 1u, &meshBounds) == BUBBLE_STATUS_NOT_FOUND,
          "R5: thin sieve/comb noise (shavedArea < 240) must be rejected");

    // Part C: Large high-confidence L-shaped multi-cavity bubble (fillToBox ~ 0.277 in [0.24, 0.34)) passes,
    //         while small L-shape (filledArea < 2400) with same fillToBox < 0.34 is rejected.
    float probLargeL[256 * 256];
    for (size_t i = 0u; i < 256u * 256u; ++i) probLargeL[i] = 0.02f;
    for (int32_t y = 44; y < 204; ++y) {
        for (int32_t x = 44; x < 68; ++x) probLargeL[y * 256 + x] = 0.92f;
    }
    for (int32_t y = 180; y < 204; ++y) {
        for (int32_t x = 44; x < 204; ++x) probLargeL[y * 256 + x] = 0.92f;
    }
    BubbleMaskBoundsC largeLBounds{};
    CHECK(extractTightBubbleBounds256(probLargeL, 56.0f, 192.0f, 0.45f, 3, 1u, &largeLBounds) == BUBBLE_STATUS_OK,
          "R5: large high-conf L-bubble (area>=2400, fillToBox~0.28) must pass adaptive minFillToBox=0.24");

    float probSmallL[256 * 256];
    for (size_t i = 0u; i < 256u * 256u; ++i) probSmallL[i] = 0.02f;
    for (int32_t y = 80; y < 170; ++y) {
        for (int32_t x = 80; x < 92; ++x) probSmallL[y * 256 + x] = 0.92f;
    }
    for (int32_t y = 158; y < 170; ++y) {
        for (int32_t x = 80; x < 170; ++x) probSmallL[y * 256 + x] = 0.92f;
    }
    BubbleMaskBoundsC smallLBounds{};
    CHECK(extractTightBubbleBounds256(probSmallL, 86.0f, 164.0f, 0.45f, 3, 1u, &smallLBounds) == BUBBLE_STATUS_NOT_FOUND,
          "R5: small L-shape (area<2400, fillToBox<0.34) must stay rejected");
    return true;
}

// 39. (v4.4.2 R4-hardened) Center tap on 36x36 bold internal character (area<=420) passes via Patch #3 exemption,
//     while long exterior-touching black divider is NOT exempted and still blocks neighbor bleed
static bool testV442R4HardenedInternalBoldGlyphExemptionVsLongDivider() {
    // Part A: 36x36 bold kanji/cross glyph (area = 396 <= 420) dead-center inside white oval bubble
    TestImage boldImg;
    CHECK(boldImg.init(256, 256, 180), "boldImg init failed");
    boldImg.ellipse(128, 128, 76, 64, 252, 0);
    boldImg.ellipse(128, 128, 76, 64, 12, 4);
    boldImg.fillRect(110, 125, 36, 6, 10);
    boldImg.fillRect(125, 110, 6, 36, 10);

    float probOval[256 * 256];
    for (int32_t y = 0; y < 256; ++y) {
        for (int32_t x = 0; x < 256; ++x) {
            const float dx = (static_cast<float>(x) - 128.0f) / 76.0f;
            const float dy = (static_cast<float>(y) - 128.0f) / 64.0f;
            probOval[y * 256 + x] = (dx * dx + dy * dy <= 1.0f) ? 0.94f : 0.02f;
        }
    }
    BubbleMaskBoundsC ovalBounds{};
    CHECK(extractTightBubbleBoundsWithBarrier256(
              probOval, boldImg.rgba, boldImg.stride, 0u, 2u, 128.0f, 128.0f, 0.45f, 3, 1u, &ovalBounds) ==
              BUBBLE_STATUS_OK,
          "R4-hardened: center tap on 36x36 internal bold glyph must succeed");
    CHECK(ovalBounds.minX <= 56 && ovalBounds.maxX >= 200 && ovalBounds.minY <= 68 && ovalBounds.maxY >= 188,
          "R4-hardened: oval bounds clipped: [%d..%d, %d..%d]",
          ovalBounds.minX, ovalBounds.maxX, ovalBounds.minY, ovalBounds.maxY);
    CHECK(probOval[128 * 256 + 128] >= 0.90f, "center glyph pixel must remain foreground");

    // Part B: Floating 18x20 bold glyph (area=360 <= 420) bridging a 24px neck leaving only 2px white above/below;
    // Patch #3 exempts it so tapping dead-center (128, 128) keeps BOTH left and right lobes connected!
    TestImage bridgeImg;
    CHECK(bridgeImg.init(256, 256, 180), "bridgeImg init failed");
    bridgeImg.ellipse(84, 128, 40, 46, 12, 0);
    bridgeImg.ellipse(172, 128, 40, 46, 12, 0);
    bridgeImg.fillRect(106, 112, 44, 32, 12);
    bridgeImg.ellipse(84, 128, 36, 42, 252, 0);
    bridgeImg.ellipse(172, 128, 36, 42, 252, 0);
    bridgeImg.fillRect(104, 116, 48, 24, 252);
    bridgeImg.fillRect(119, 118, 18, 20, 10);  // strictly internal 18x20 (area=360<=420), leaves 2px white top/bottom

    float probBridge[256 * 256];
    for (int32_t y = 0; y < 256; ++y) {
        const uint8_t* row = bridgeImg.rgba + static_cast<size_t>(y) * static_cast<size_t>(bridgeImg.stride);
        for (int32_t x = 0; x < 256; ++x) {
            probBridge[y * 256 + x] = (row[x * 4] != 180u) ? 0.94f : 0.02f;
        }
    }
    BubbleMaskBoundsC bridgeBounds{};
    CHECK(extractTightBubbleBoundsWithBarrier256(
              probBridge, bridgeImg.rgba, bridgeImg.stride, 0u, 2u, 128.0f, 128.0f, 0.45f, 3, 1u, &bridgeBounds) ==
              BUBBLE_STATUS_OK,
          "R4-hardened: center tap on floating 18x20 glyph in neck must succeed");
    CHECK(probBridge[128 * 256 + 84] >= 0.90f && probBridge[128 * 256 + 172] >= 0.90f,
          "R4-hardened: exempted internal glyph must keep both lobes connected: L=%.3f R=%.3f",
          probBridge[128 * 256 + 84], probBridge[128 * 256 + 172]);

    // Part C: Replace floating glyph with a long black divider touching the outer black border & exterior ->
    // MUST NOT be exempted and MUST sever the right lobe cleanly when tapping the left lobe!
    bridgeImg.fillRect(127, 74, 2, 108, 10);
    for (int32_t y = 0; y < 256; ++y) {
        const uint8_t* row = bridgeImg.rgba + static_cast<size_t>(y) * static_cast<size_t>(bridgeImg.stride);
        for (int32_t x = 0; x < 256; ++x) {
            const float dL = hypotf((static_cast<float>(x) - 84.0f) / 40.0f, (static_cast<float>(y) - 128.0f) / 46.0f);
            const float dR = hypotf((static_cast<float>(x) - 172.0f) / 40.0f, (static_cast<float>(y) - 128.0f) / 46.0f);
            const bool inNeck = (x >= 106 && x < 150 && y >= 112 && y < 144);
            probBridge[y * 256 + x] = (dL <= 1.0f || dR <= 1.0f || inNeck) ? 0.94f : 0.02f;
            (void)row;
        }
    }
    BubbleMaskBoundsC splitBounds{};
    CHECK(extractTightBubbleBoundsWithBarrier256(
              probBridge, bridgeImg.rgba, bridgeImg.stride, 0u, 2u, 84.0f, 128.0f, 0.45f, 3, 1u, &splitBounds) ==
              BUBBLE_STATUS_OK,
          "R4-hardened: long divider split left lobe must succeed");
    CHECK(probBridge[128 * 256 + 84] >= 0.90f, "left lobe center must stay intact");
    CHECK(probBridge[128 * 256 + 172] == 0.0f,
          "R4-hardened: long exterior-touching divider must NOT be exempted (right lobe=%.3f)",
          probBridge[128 * 256 + 172]);
    return true;
}

// 40. (v4.4.2 R1) Stage-1 detectWhiteBubbles physBt vs innerRoiBt split:
//     inner-ROI-cut 0.78-span bubble with >=2 strokes & text.score>=0.18 passes,
//     while single-symbol / 0-stroke inner-ROI cuts and 0.78-span physical-edge cuts are rejected
static bool testV442R1InnerRoiVsPhysicalEdgeSplit() {
    // Build a 1600x2400 page with an interior vertical bubble cut at the right inner edge of an 800x800 FastROI
    // spanning 624/800 = 0.78 (> 0.62 physical cap, <= 0.86 inner ROI cap).
    TestImage page;
    CHECK(page.init(1600, 2400, 248), "R1 page init failed");
    page.outlineRect(920, 670, 320, 624, 8, 10);
    // Dense detached dialogue strokes strictly inside the visible ROI slice x in [928..1152]
    for (int32_t row = 0; row < 8; ++row) {
        page.fillRect(962, 710 + row * 68, 22, 34, 10);
        page.fillRect(1022, 710 + row * 68, 22, 34, 10);
        page.fillRect(1082, 710 + row * 68, 22, 34, 10);
    }

    BubbleDetectConfigC innerRoiCfg = bubbleDetectConfigDefault();
    innerRoiCfg.maxWorkingSide = 768;
    innerRoiCfg.roiX = 360;
    innerRoiCfg.roiY = 580;
    innerRoiCfg.roiW = 800;
    innerRoiCfg.roiH = 800;  // Strictly inside [360..1160] x [580..1380] => physEdgeMask == 0!

    BubbleCandidateC out[8];
    int32_t count = 0;
    CHECK(detectBubblesRgba(page.rgba, page.width, page.height, page.stride,
                            1600.0f, 2400.0f, &innerRoiCfg, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "R1 inner ROI detect failed");
    CHECK(count == 1 && out[0].kind == BUBBLE_KIND_WHITE,
          "R1: 0.78-span inner-ROI-cut bubble with >=2 strokes must be admitted, got count=%d", count);

    // Same 0.78-span inner-ROI-cut bubble with ONLY 1 centered stroke (no multi-stroke evidence) MUST be rejected!
    TestImage singleInner;
    CHECK(singleInner.init(1600, 2400, 248), "R1 singleInner init failed");
    singleInner.outlineRect(920, 670, 320, 624, 8, 10);
    singleInner.fillRect(1030, 968, 14, 28, 10);
    count = 0;
    CHECK(detectBubblesRgba(singleInner.rgba, singleInner.width, singleInner.height, singleInner.stride,
                            1600.0f, 2400.0f, &innerRoiCfg, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "R1 singleInner detect failed");
    CHECK(count == 0,
          "R1: inner-ROI-cut region with only 1 stroke must NOT bypass via single-symbol shortcut, got count=%d", count);

    // Same 0.78-span bubble flush against REAL right physical page edge (physBt = 2) MUST still be rejected (> 0.62)!
    TestImage physPage;
    CHECK(physPage.init(1600, 2400, 248), "R1 physPage init failed");
    physPage.outlineRect(1360, 670, 248, 624, 8, 10);
    physPage.fillRect(1592, 670, 8, 624, 248);  // Open bleed on real right physical edge x=1600
    for (int32_t row = 0; row < 8; ++row) {
        physPage.fillRect(1402, 710 + row * 68, 22, 34, 10);
        physPage.fillRect(1462, 710 + row * 68, 22, 34, 10);
        physPage.fillRect(1522, 710 + row * 68, 22, 34, 10);
    }
    BubbleDetectConfigC physRoiCfg = innerRoiCfg;
    physRoiCfg.roiX = 800;  // [800..1600] -> right edge is REAL physical edge (physEdgeMask & 2 != 0)
    count = 0;
    CHECK(detectBubblesRgba(physPage.rgba, physPage.width, physPage.height, physPage.stride,
                            1600.0f, 2400.0f, &physRoiCfg, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "R1 physPage detect failed");
    CHECK(count == 0,
          "R1: real physical-edge 0.78-span (>0.62) cut must remain strictly rejected, got count=%d", count);

    // Mixed border touch (physBt != 0 && innerRoiBt != 0):
    // ROI [0..800) x [400..1200) on 1600x2400 page -> physEdgeMask == 1 (left physical only; bottom y=1200 is inner ROI cut).
    // (A) Bright left-bleed bubble touching BOTH left physical edge (x=0, physBt=1) AND bottom inner ROI cut (y=1200,
    //     innerRoiBt=8) with valid physical span (240/800=0.30 <= 0.62), high closure (>= 0.72), and 1 centered glyph:
    //     MUST take the physical-edge branch (passesWhiteBubbleTextGate), NOT the physBt==0 && innerRoiBt!=0 branch!
    TestImage mixedSingle;
    CHECK(mixedSingle.init(1600, 2400, 248), "R1 mixedSingle init failed");
    mixedSingle.outlineRect(0, 960, 220, 300, 8, 10);
    mixedSingle.fillRect(0, 968, 8, 292, 248);  // Open left physical bleed at x=0; y=1200 is clipped by inner ROI bottom
    mixedSingle.fillRect(96, 1054, 18, 46, 10);  // Single strictly detached centered glyph inside [0..212) x [968..1200)

    BubbleDetectConfigC mixedRoiCfg = bubbleDetectConfigDefault();
    mixedRoiCfg.maxWorkingSide = 768;
    mixedRoiCfg.roiX = 0;
    mixedRoiCfg.roiY = 400;
    mixedRoiCfg.roiW = 800;
    mixedRoiCfg.roiH = 800;
    count = 0;
    CHECK(detectBubblesRgba(mixedSingle.rgba, mixedSingle.width, mixedSingle.height, mixedSingle.stride,
                            1600.0f, 2400.0f, &mixedRoiCfg, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "R1 mixedSingle detect failed");
    CHECK(count == 1 && out[0].kind == BUBBLE_KIND_WHITE,
          "R1: mixed physBt!=0 && innerRoiBt!=0 single-centered-symbol bleed bubble must pass physical branch (Web 1:1), got count=%d",
          count);

    // (B) Mixed border bubble exceeding physical 0.62 span cap (592/800=0.74 > 0.62, even though <= 0.86 inner ROI cap
    //     and carrying dense multi-stroke text) MUST still be rejected by the physical 5-gate!
    TestImage mixedTall;
    CHECK(mixedTall.init(1600, 2400, 248), "R1 mixedTall init failed");
    mixedTall.outlineRect(0, 608, 220, 660, 8, 10);
    mixedTall.fillRect(0, 616, 8, 644, 248);
    for (int32_t row = 0; row < 8; ++row) {
        mixedTall.fillRect(34, 650 + row * 68, 22, 34, 10);
        mixedTall.fillRect(94, 650 + row * 68, 22, 34, 10);
        mixedTall.fillRect(154, 650 + row * 68, 22, 34, 10);
    }
    count = 0;
    CHECK(detectBubblesRgba(mixedTall.rgba, mixedTall.width, mixedTall.height, mixedTall.stride,
                            1600.0f, 2400.0f, &mixedRoiCfg, out, 8, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "R1 mixedTall detect failed");
    CHECK(count == 0,
          "R1: mixed physBt!=0 && innerRoiBt!=0 bubble exceeding 0.62 physical span must remain rejected, got count=%d",
          count);

    return true;
}

static void writeLe16Host(uint8_t* p, uint16_t v) {
    p[0] = static_cast<uint8_t>(v & 0xFFu);
    p[1] = static_cast<uint8_t>((v >> 8) & 0xFFu);
}

static void writeLe32Host(uint8_t* p, uint32_t v) {
    p[0] = static_cast<uint8_t>(v & 0xFFu);
    p[1] = static_cast<uint8_t>((v >> 8) & 0xFFu);
    p[2] = static_cast<uint8_t>((v >> 16) & 0xFFu);
    p[3] = static_cast<uint8_t>((v >> 24) & 0xFFu);
}

static uint16_t f32ToF16Host(float f) {
    uint32_t bits = 0u;
    memcpy(&bits, &f, sizeof(bits));
    const uint32_t sign = (bits >> 16) & 0x8000u;
    const int32_t exp = static_cast<int32_t>((bits >> 23) & 0xFFu) - 127 + 15;
    const uint32_t mant = bits & 0x007FFFFFu;
    if (exp <= 0) return static_cast<uint16_t>(sign);
    if (exp >= 31) return static_cast<uint16_t>(sign | 0x7C00u);
    return static_cast<uint16_t>(sign | (static_cast<uint32_t>(exp) << 10) | (mant >> 13));
}

static bool buildSyntheticArch3Mabm(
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

// 41. (v4.4.3) Dynamic arch=3 header loading (Track-A/B/C exact param counts + strict rejection of non-zero reserved/bad CRC/NaN)
static bool testV443Arch3DynamicHeaderLoadValidation() {
    // Track-A: S=256, (24,32,64,112,160), nBot=3, cr=32, outCh=2 => exact 186,608 W / 2,962 B / 385,128 B
    uint32_t wA = 0u, bA = 0u;
    size_t bytesA = 0u;
    CHECK(bubbleComputeArch3ParamCounts(24, 32, 64, 112, 160, 3, 32, 2, &wA, &bA, &bytesA) == BUBBLE_STATUS_OK,
          "Track-A param count failed");
    CHECK(wA == 186608u && bA == 2962u && bytesA == 385128u,
          "Track-A param count mismatch: W=%u B=%u bytes=%zu", wA, bA, bytesA);

    uint8_t* bufA = nullptr;
    size_t szA = 0u;
    CHECK(buildSyntheticArch3Mabm(256, 24, 32, 64, 112, 160, 3, 32, 2, &bufA, &szA), "build Track-A failed");
    CHECK(szA == 385128u, "Track-A size expected 385128 got %zu", szA);

    BubbleMicroUNetModelC modA;
    bubbleMicroUNetModelInit(&modA);
    CHECK(bubbleMicroUNetModelLoad(&modA, bufA, szA) == BUBBLE_STATUS_OK, "Track-A load failed");
    CHECK(modA.loaded == 1u && modA.archId == 3u && modA.inputSize == 256 && modA.outChannels == 2 &&
          modA.nBot == 3 && modA.botDilations[0] == 2u && modA.botDilations[1] == 4u && modA.botDilations[2] == 6u &&
          modA.refineDilation2 == 2u && modA.weightCount == 186608u && modA.biasCount == 2962u,
          "Track-A parsed header fields unexpected");
    bubbleMicroUNetModelFree(&modA);

    // Reject non-zero reserved byte anywhere in [44..63]
    for (int32_t r = 44; r < 64; ++r) {
        bufA[r] = 1u;
        bubbleMicroUNetModelInit(&modA);
        CHECK(bubbleMicroUNetModelLoad(&modA, bufA, szA) == BUBBLE_STATUS_INVALID_ARG,
              "Non-zero reserved byte at offset %d must be rejected", r);
        bubbleMicroUNetModelFree(&modA);
        bufA[r] = 0u;
    }

    // Reject corrupted CRC32
    bufA[24] ^= 0x01u;
    bubbleMicroUNetModelInit(&modA);
    CHECK(bubbleMicroUNetModelLoad(&modA, bufA, szA) == BUBBLE_STATUS_INVALID_ARG,
          "Corrupted CRC32 must be rejected");
    bubbleMicroUNetModelFree(&modA);
    bufA[24] ^= 0x01u;

    // Reject NaN fp16 weight even with valid recomputed CRC32
    const uint8_t origW0 = bufA[64], origW1 = bufA[65];
    writeLe16Host(bufA + 64, 0x7E00u);  // fp16 NaN
    writeLe32Host(bufA + 24, bubbleComputeCrc32(bufA + 64, szA - 64u));
    bubbleMicroUNetModelInit(&modA);
    CHECK(bubbleMicroUNetModelLoad(&modA, bufA, szA) == BUBBLE_STATUS_INVALID_ARG,
          "fp16 NaN weight must be rejected");
    bubbleMicroUNetModelFree(&modA);
    bufA[64] = origW0;
    bufA[65] = origW1;
    writeLe32Host(bufA + 24, bubbleComputeCrc32(bufA + 64, szA - 64u));
    free(bufA);

    // Track-B: S=320, (32,48,96,176,256), nBot=3, cr=40, outCh=2 (~1 MiB class)
    uint8_t* bufB = nullptr;
    size_t szB = 0u;
    CHECK(buildSyntheticArch3Mabm(256, 32, 48, 96, 176, 256, 3, 40, 2, &bufB, &szB), "build Track-B failed");
    BubbleMicroUNetModelC modB;
    bubbleMicroUNetModelInit(&modB);
    CHECK(bubbleMicroUNetModelLoad(&modB, bufB, szB) == BUBBLE_STATUS_OK, "Track-B load failed");
    CHECK(modB.inputSize == 256 && modB.cb == 256 && modB.outChannels == 2, "Track-B metadata mismatch");
    bubbleMicroUNetModelFree(&modB);
    free(bufB);

    // Track-C: S=320, (32,48,96,176,256), nBot=4 ({1,2,4,6}), cr=40, outCh=2 (~1.06 MiB)
    uint8_t* bufC = nullptr;
    size_t szC = 0u;
    CHECK(buildSyntheticArch3Mabm(320, 32, 48, 96, 176, 256, 4, 40, 2, &bufC, &szC), "build Track-C failed");
    BubbleMicroUNetModelC modC;
    bubbleMicroUNetModelInit(&modC);
    CHECK(bubbleMicroUNetModelLoad(&modC, bufC, szC) == BUBBLE_STATUS_OK, "Track-C load failed");
    CHECK(modC.inputSize == 320 && modC.nBot == 4 &&
          modC.botDilations[0] == 1u && modC.botDilations[1] == 2u &&
          modC.botDilations[2] == 4u && modC.botDilations[3] == 6u &&
          modC.outChannels == 2,
          "Track-C metadata mismatch");
    bubbleMicroUNetModelFree(&modC);
    free(bufC);

    // Single-head arch=3 (outChannels == 1) loads and zeroes outProbOwnRimSxS
    uint8_t* buf1H = nullptr;
    size_t sz1H = 0u;
    CHECK(buildSyntheticArch3Mabm(256, 24, 32, 64, 112, 160, 3, 32, 1, &buf1H, &sz1H), "build 1-head failed");
    BubbleMicroUNetModelC mod1H;
    bubbleMicroUNetModelInit(&mod1H);
    CHECK(bubbleMicroUNetModelLoad(&mod1H, buf1H, sz1H) == BUBBLE_STATUS_OK, "1-head load failed");
    BubbleMicroUNetArenaC arena1H;
    bubbleMicroUNetArenaInit(&arena1H);
    float* in4 = static_cast<float*>(calloc(4u * 256u * 256u, sizeof(float)));
    float* outS = static_cast<float*>(calloc(256u * 256u, sizeof(float)));
    float* outR = static_cast<float*>(malloc(256u * 256u * sizeof(float)));
    CHECK(in4 && outS && outR, "1-head alloc failed");
    for (size_t i = 0u; i < 256u * 256u; ++i) outR[i] = 0.77f;
    CHECK(bubbleMicroUNetForwardDual(&mod1H, &arena1H, in4, outS, outR, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "1-head forward failed");
    for (size_t i = 0u; i < 256u * 256u; ++i) {
        CHECK(outR[i] == 0.0f, "1-head model must zero outProbOwnRim at %zu", i);
    }
    free(in4);
    free(outS);
    free(outR);
    bubbleMicroUNetArenaFree(&arena1H);
    bubbleMicroUNetModelFree(&mod1H);
    free(buf1H);
    return true;
}

// 42. (v4.4.3) Multithreaded pthread pool vs single-thread 0-LSB bit-for-bit determinism + Track-A/B/C timing benchmark
static bool testV443PthreadPoolZeroLsbDeterminismAndBenchmark() {
    struct TrackSpec {
        const char* label;
        uint16_t size;
        uint16_t c0, c1, c2, c3, cb, nBot, cr, outCh;
    };
    const TrackSpec tracks[3] = {
        {"Track-A (256, ~385KB)", 256, 24, 32, 64, 112, 160, 3, 32, 2},
        {"Track-B (256, ~1.0MiB)", 256, 32, 48, 96, 176, 256, 3, 40, 2},
        {"Track-C (320, ~1.06MiB)", 320, 32, 48, 96, 176, 256, 4, 40, 2},
    };

    for (int t = 0; t < 3; ++t) {
        const TrackSpec& spec = tracks[t];
        uint8_t* raw = nullptr;
        size_t rawSize = 0u;
        CHECK(buildSyntheticArch3Mabm(spec.size, spec.c0, spec.c1, spec.c2, spec.c3, spec.cb,
                                      spec.nBot, spec.cr, spec.outCh, &raw, &rawSize),
              "build %s failed", spec.label);

        BubbleMicroUNetModelC model;
        bubbleMicroUNetModelInit(&model);
        CHECK(bubbleMicroUNetModelLoad(&model, raw, rawSize) == BUBBLE_STATUS_OK, "load %s failed", spec.label);
        free(raw);

        BubbleMicroUNetArenaC arena;
        bubbleMicroUNetArenaInit(&arena);
        CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK, "arena %s failed", spec.label);

        const size_t nPix = static_cast<size_t>(spec.size) * static_cast<size_t>(spec.size);
        float* in4 = static_cast<float*>(malloc(4u * nPix * sizeof(float)));
        float* s1 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* r1 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* s4 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* r4 = static_cast<float*>(malloc(nPix * sizeof(float)));
        CHECK(in4 && s1 && r1 && s4 && r4, "alloc %s failed", spec.label);

        for (size_t i = 0u; i < 4u * nPix; ++i) {
            in4[i] = static_cast<float>((i * 37u + 13u) % 251u) / 250.0f;
        }

        // Single-threaded baseline
        bubbleMicroUNetSetThreadCount(1);
        const double t1Start = nowMs();
        CHECK(bubbleMicroUNetForwardDual(&model, &arena, in4, s1, r1, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "%s 1T forward failed", spec.label);
        const double t1Ms = nowMs() - t1Start;

        // 4-thread sleeping pool
        bubbleMicroUNetSetThreadCount(4);
        const double t4Start = nowMs();
        CHECK(bubbleMicroUNetForwardDual(&model, &arena, in4, s4, r4, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "%s 4T forward failed", spec.label);
        const double t4Ms = nowMs() - t4Start;

        int32_t diffS = 0;
        int32_t diffR = 0;
        for (size_t i = 0u; i < nPix; ++i) {
            CHECK(isfinite(s1[i]) && s1[i] >= 0.0f && s1[i] <= 1.0f, "%s invalid s1[%zu]=%f", spec.label, i, s1[i]);
            CHECK(isfinite(r1[i]) && r1[i] >= 0.0f && r1[i] <= 1.0f, "%s invalid r1[%zu]=%f", spec.label, i, r1[i]);
            if (memcmp(&s1[i], &s4[i], sizeof(float)) != 0) ++diffS;
            if (memcmp(&r1[i], &r4[i], sizeof(float)) != 0) ++diffR;
        }
        CHECK(diffS == 0 && diffR == 0,
              "%s 4T vs 1T must be 0-LSB bit-for-bit identical, got diffS=%d diffR=%d",
              spec.label, diffS, diffR);
        printf("    [bench] %s (%zu B): 1T=%.2f ms, 4T=%.2f ms, bit-diff=0 LSB\n",
               spec.label, rawSize, t1Ms, t4Ms);

        free(in4);
        free(s1);
        free(r1);
        free(s4);
        free(r4);
        bubbleMicroUNetArenaFree(&arena);
        bubbleMicroUNetModelFree(&model);
    }

    bubbleMicroUNetSetThreadCount(0);
    return true;
}

// 43. (v4.4.3 R7) 45-degree narrow diagonal white neck connects in Ch4 & Stage-3 while 1-2px black line wall has 0px leak
static bool testV443R7DiagonalNeckConnectivityAndZeroBlackLineLeak() {
    // Part A: Ch4 8-connected diagonal neck (whiteCore steps diagonally corner-to-corner)
    TestImage neckImg;
    CHECK(neckImg.init(256, 256, 12), "neckImg init failed");
    neckImg.fillRect(60, 60, 44, 44, 252);   // Top-left white lobe: [60..103] x [60..103]
    neckImg.fillRect(108, 108, 44, 44, 252); // Bottom-right white lobe: [108..151] x [108..151]
    // Build a 45-deg staircase of 3x3 white blocks centered along (103,103) -> (108,108)
    // After 1px 4-neighbor erosion, each 3x3 block yields a single diagonal whiteCore pixel (k,k)
    // which is strictly 8-connected (NOT 4-connected!).
    for (int32_t k = 102; k <= 109; ++k) {
        neckImg.fillRect(k - 1, k - 1, 3, 3, 252);
    }
    float* in4 = static_cast<float*>(malloc(4u * 256u * 256u * sizeof(float)));
    CHECK(in4 != nullptr, "in4 alloc failed");
    CHECK(bubbleBuildMicroUNetInputRgba(neckImg.rgba, neckImg.stride, 256, 80.0f, 80.0f, 0u, in4) == BUBBLE_STATUS_OK,
          "Ch4 diagonal neck failed");
    const float* ch4 = in4 + 3u * 256u * 256u;
    // Compare lobe-2 center (130, 130) against a dark background pixel at identical distance from tap (80,80): (30, 130)
    const float ch4Lobe2 = ch4[130 * 256 + 130];
    const float ch4BgMirror = ch4[130 * 256 + 30];
    CHECK(ch4Lobe2 - ch4BgMirror >= 0.25f,
          "R7 Ch4: 45-deg diagonal narrow neck must connect lobe 2 (lobe2=%.3f vs bgMirror=%.3f)",
          ch4Lobe2, ch4BgMirror);

    // Part B: Two adjacent 45-deg bubbles separated by a 2px black wall -> 0px leak across wall in Ch4
    TestImage wallImg;
    CHECK(wallImg.init(256, 256, 12), "wallImg init failed");
    wallImg.fillRect(50, 50, 156, 156, 252);
    for (int32_t y = 50; y < 206; ++y) {
        for (int32_t x = 50; x < 206; ++x) {
            const int32_t d = (x + y) - 256;
            if (d >= -1 && d <= 1) {
                wallImg.setPixel(x, y, 10, 10, 10, 255);  // 2-3px diagonal black wall
            }
        }
    }
    CHECK(bubbleBuildMicroUNetInputRgba(wallImg.rgba, wallImg.stride, 256, 86.0f, 86.0f, 0u, in4) == BUBBLE_STATUS_OK,
          "Ch4 wall build failed");
    // Pixel (170, 170) is in the OTHER bubble across the diagonal wall; compute pure Gaussian baseline (no cavity)
    // Notice (86,86) has cavity in upper-left triangle so centroid pulls upper-left; any cavity leak into (170,170)
    // would jump ch4 by +0.30! Check ch4[170,170] vs nearby dark pixel (170, 220) or theoretical max Gaussian (<0.18).
    const float ch4AcrossWall = ch4[170 * 256 + 170];
    CHECK(ch4AcrossWall < 0.20f,
          "R7 Ch4: diagonal 2px black wall must have 0px cavity leak (got ch4=%.3f at across-wall lobe)",
          ch4AcrossWall);
    free(in4);

    // Part C: Stage-3 8-connected diagonal bridge & 0px leak across 2px black wall at S=320
    TestImage s3Wall;
    CHECK(s3Wall.init(320, 320, 180), "s3Wall init failed");
    s3Wall.fillRect(60, 60, 200, 200, 252);
    s3Wall.outlineRect(58, 58, 204, 204, 3, 12);
    for (int32_t y = 58; y < 262; ++y) {
        for (int32_t x = 58; x < 262; ++x) {
            const int32_t d = (x + y) - 320;
            if (d >= -1 && d <= 1) {
                s3Wall.setPixel(x, y, 10, 10, 10, 255);
            }
        }
    }
    float* prob320 = static_cast<float*>(malloc(320u * 320u * sizeof(float)));
    CHECK(prob320 != nullptr, "prob320 alloc failed");
    for (int32_t y = 0; y < 320; ++y) {
        for (int32_t x = 0; x < 320; ++x) {
            prob320[y * 320 + x] = (x >= 58 && x < 262 && y >= 58 && y < 262) ? 0.92f : 0.02f;
        }
    }
    BubbleMaskBoundsC bnd320{};
    CHECK(extractTightBubbleBoundsWithBarrierClipped(
              prob320, nullptr, s3Wall.rgba, s3Wall.stride, 320, 0u, 2u,
              110.0f, 110.0f, 0.45f, 3, 1u, 0, 0, 320, 320, prob320, nullptr, &bnd320) == BUBBLE_STATUS_OK,
          "R7 Stage-3 S=320 wall test failed");
    CHECK(prob320[110 * 320 + 110] >= 0.85f, "R7 Stage-3 tapped triangle must remain foreground");
    CHECK(prob320[210 * 320 + 210] == 0.0f, "R7 Stage-3 neighbor across diagonal wall must have 0px leak (got %.3f)",
          prob320[210 * 320 + 210]);
    free(prob320);
    return true;
}

// 44. (v4.4.3 R8-a) Enclosed kanji ('回') inner square tap escapes to enclosing parent bubble cavity
static bool testV443R8aEnclosedKanjiParentCavityEscape() {
    TestImage img;
    CHECK(img.init(256, 256, 15), "R8a img init failed");
    // Outer white bubble oval
    img.ellipse(128, 128, 72, 64, 252, 0);
    img.ellipse(128, 128, 72, 64, 10, 4);
    // Draw enclosed kanji '回' centered at (128, 128):
    // Outer black ring [112..144) x [112..144) (3px thick), inner black box [120..136) x [120..136) (3px thick)
    // Innermost enclosed white square [123..133) x [123..133) => 10x10 (whiteCore = 8x8 = 64 px <= 1024).
    img.outlineRect(120, 120, 16, 16, 3, 10);

    float* in4 = static_cast<float*>(malloc(4u * 256u * 256u * sizeof(float)));
    CHECK(in4 != nullptr, "R8a alloc failed");
    // Tap dead center inside the enclosed inner white square of '回'
    CHECK(bubbleBuildMicroUNetInputRgba(img.rgba, img.stride, 256, 128.0f, 128.0f, 0u, in4) == BUBBLE_STATUS_OK,
          "R8a Ch4 build failed");
    const float* ch4 = in4 + 3u * 256u * 256u;

    // Outer bubble interior at (76, 128) is 52px away from tap (128,128).
    // Compare against an exterior dark pixel at (76, 30) or symmetric distance (128, 180) vs (28, 128).
    // At distance 52px: pure Gaussian without cavity is ~0.28*exp(-52^2/392) + 0.42*exp(-52^2/6272) ~= 0.273.
    // With parent cavity escape, ch4 at (76, 128) gets +0.30 cavity => >= 0.52!
    const float outerBubbleCh4 = ch4[128 * 256 + 76];
    const float outerBubbleRightCh4 = ch4[128 * 256 + 180];
    CHECK(outerBubbleCh4 >= 0.50f && outerBubbleRightCh4 >= 0.50f,
          "R8-a: tapping inside enclosed '回' must escape to parent bubble cavity (L=%.3f R=%.3f)",
          outerBubbleCh4, outerBubbleRightCh4);
    free(in4);
    return true;
}

// 45. (v4.4.3 R8-b) Concave L-shaped twin bubble does NOT delete independent small bubble in its concave bay
static bool testV443R8bConcaveBayTopologyContainment() {
    TestImage page;
    CHECK(page.init(1000, 1400, 175), "R8b page init failed");
    // L-shaped merged bubble: vertical arm [120..300] x [200..820] + horizontal arm [120..760] x [640..820]
    page.fillRect(114, 194, 192, 632, 12);
    page.fillRect(114, 634, 652, 192, 12);
    page.fillRect(122, 202, 176, 616, 252);
    page.fillRect(122, 642, 636, 176, 252);
    // Dialogue text inside L-shaped bubble
    page.drawText(210, 420, 3, 5, 14, 34);
    page.drawText(520, 730, 5, 3, 14, 34);

    // Independent small bubble sitting strictly inside the concave bay [380..680] x [260..540],
    // which lies 100% INSIDE the L-shaped bubble's AABB [120..760] x [200..820]!
    page.ellipse(530, 400, 120, 105, 12, 0);
    page.ellipse(530, 400, 112, 97, 252, 0);
    page.drawText(530, 400, 3, 3, 12, 26);

    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    cfg.maxWorkingSide = 960;
    BubbleCandidateC out[16];
    int32_t count = 0;
    CHECK(detectBubblesRgba(page.rgba, page.width, page.height, page.stride,
                            1000.0f, 1400.0f, &cfg, out, 16, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "R8b detect failed");
    bool foundL = false;
    bool foundBaySmall = false;
    for (int32_t i = 0; i < count; ++i) {
        const float cx = out[i].x + out[i].w * 0.5f;
        const float cy = out[i].y + out[i].h * 0.5f;
        if (out[i].w > 500.0f && out[i].h > 500.0f) foundL = true;
        if (cx >= 430.0f && cx <= 630.0f && cy >= 300.0f && cy <= 500.0f && out[i].w < 340.0f) {
            foundBaySmall = true;
        }
    }
    CHECK(foundL && foundBaySmall,
          "R8-b: 4-ray topology containment must keep BOTH L-shaped bubble and concave-bay small bubble (foundL=%d foundSmall=%d count=%d)",
          foundL ? 1 : 0, foundBaySmall ? 1 : 0, count);
    return true;
}

// 46. (v4.4.3 R9 + Guardrail A) White-bg bubble touching black hair blocks 44px bristle spill; black-bg urchin keeps spikes
static bool testV443R9GuardrailABlackSurroundVsWhiteBgHair() {
    // Part A: White manga page background (isBlackSurround == false) with white bubble touching a 36px dark hair strand
    TestImage whiteBg;
    CHECK(whiteBg.init(256, 256, 245), "R9 whiteBg init failed");
    whiteBg.ellipse(128, 128, 46, 46, 12, 0);
    whiteBg.ellipse(128, 128, 42, 42, 252, 0);
    // Dark hair strand protruding rightward from bubble edge x=172..216, y=126..130 (4px thick)
    whiteBg.fillRect(172, 126, 44, 4, 15);

    float probWhite[256 * 256];
    float rimWhite[256 * 256];
    for (int32_t y = 0; y < 256; ++y) {
        for (int32_t x = 0; x < 256; ++x) {
            const float dx = static_cast<float>(x - 128);
            const float dy = static_cast<float>(y - 128);
            const bool inBubble = (dx * dx + dy * dy <= 47.0f * 47.0f);
            const bool inHair = (x >= 172 && x < 216 && y >= 126 && y < 130);
            probWhite[y * 256 + x] = (inBubble || inHair) ? 0.85f : 0.02f;
            // Low rim confidence on foreign black hair strand
            rimWhite[y * 256 + x] = inBubble ? 0.80f : 0.10f;
        }
    }
    BubbleMaskBoundsC bndWhite{};
    CHECK(extractTightBubbleBoundsWithBarrierClipped(
              probWhite, rimWhite, whiteBg.rgba, whiteBg.stride, 256, 0u, 2u,
              128.0f, 128.0f, 0.45f, 3, 1u, 0, 0, 256, 256, probWhite, rimWhite, &bndWhite) == BUBBLE_STATUS_OK,
          "R9 Part A white-bg bubble failed");
    // Hair pixel 30px outside bubble (x=204, y=128) MUST be zeroed because isBlackSurround==false & rim==0.10!
    CHECK(probWhite[128 * 256 + 204] == 0.0f && bndWhite.maxX <= 190,
          "Guardrail A: white-bg bubble touching black hair must NOT bleed 44px (prob[204]=%.3f maxX=%d)",
          probWhite[128 * 256 + 204], bndWhite.maxX);

    // Part B: True black background (isBlackSurround == true) sea-urchin bubble with 2px radiating white bristles
    // (2px width is eroded out of `eroded`, so survival genuinely requires R9-b `allowBlackBgBristle` + Guardrail A!).
    // Adapted for v4.5.0 Surgery B+C: a true sea-urchin bubble radiates bristles across >= 6 sectors (RADIAL_BRISTLE),
    // distinguishing it from smooth black-sky bubbles with only 1-2 stray background lines.
    // Includes a neighbor white bubble 42px away on the right with a 2px bristle pointing toward it to test foreignGuard=5px.
    TestImage blackBg;
    CHECK(blackBg.init(256, 256, 12), "R9 blackBg init failed");
    blackBg.ellipse(104, 128, 36, 36, 252, 0);  // Core bubble center (104,128), r=36 (left edge=68, right edge=140)
    // Radiating 2px-wide white bristle going LEFT from x=68 down to x=36 (32px outward into pure black background!)
    blackBg.fillRect(36, 127, 34, 2, 248);
    // Neighbor white bubble on the RIGHT [182..238] x [96..160], plus a 2px white bristle pointing toward it
    blackBg.ellipse(210, 128, 28, 32, 252, 0);
    blackBg.fillRect(140, 127, 44, 2, 248);

    // Populate additional radial sea-urchin bristles around the remaining directions (16-ray urchin) so
    // Surgery B classifies it as RADIAL_BRISTLE while staying clear of the right neighbor bubble.
    constexpr float kPiUrchin = 3.14159265358979323846f;
    uint8_t urchinRayMask[256 * 256];
    memset(urchinRayMask, 0, sizeof(urchinRayMask));
    for (int32_t k = 0; k < 16; ++k) {
        if (k == 0 || k == 8) continue;  // Right bridge & left bristle already drawn above
        const float ang = static_cast<float>(k) * (2.0f * kPiUrchin / 16.0f);
        const float ca = cosf(ang);
        const float sa = sinf(ang);
        const float maxR = 52.0f;
        for (float r = 34.0f; r <= maxR; r += 0.5f) {
            const float fx = 104.0f + ca * r;
            const float fy = 128.0f + sa * r;
            const int32_t ix = static_cast<int32_t>(floorf(fx + 0.5f));
            const int32_t iy = static_cast<int32_t>(floorf(fy + 0.5f));
            for (int32_t dy = -1; dy <= 0; ++dy) {
                for (int32_t dx = -1; dx <= 0; ++dx) {
                    const int32_t px = ix + dx;
                    const int32_t py = iy + dy;
                    if (px >= 4 && px < 252 && py >= 4 && py < 252) {
                        blackBg.setPixel(px, py, 248u, 248u, 248u, 255u);
                    }
                }
            }
            for (int32_t dy = -2; dy <= 2; ++dy) {
                for (int32_t dx = -2; dx <= 2; ++dx) {
                    const int32_t px = ix + dx;
                    const int32_t py = iy + dy;
                    if (px >= 0 && px < 256 && py >= 0 && py < 256) {
                        urchinRayMask[py * 256 + px] = 1u;
                    }
                }
            }
        }
    }

    float probBlack[256 * 256];
    for (int32_t y = 0; y < 256; ++y) {
        for (int32_t x = 0; x < 256; ++x) {
            const float dx = static_cast<float>(x - 104);
            const float dy = static_cast<float>(y - 128);
            const bool inCore = (dx * dx + dy * dy <= 37.0f * 37.0f);
            const bool inLeftBristle = (x >= 36 && x <= 70 && y >= 125 && y <= 130);
            const bool inRightBridge = (x >= 140 && x <= 186 && y >= 125 && y <= 130);
            const float nx = static_cast<float>(x - 210) / 28.0f;
            const float ny = static_cast<float>(y - 128) / 32.0f;
            const bool inNbr = (nx * nx + ny * ny <= 1.0f);
            probBlack[y * 256 + x] =
                (inCore || inLeftBristle || inRightBridge || inNbr || urchinRayMask[y * 256 + x]) ? 0.85f : 0.02f;
        }
    }
    BubbleMaskBoundsC bndBlack{};
    CHECK(extractTightBubbleBoundsWithBarrierClipped(
              probBlack, nullptr, blackBg.rgba, blackBg.stride, 256, 0u, 2u,
              104.0f, 128.0f, 0.45f, 3, 1u, 0, 0, 256, 256, probBlack, nullptr, &bndBlack) == BUBBLE_STATUS_OK,
          "R9 Part B black-bg urchin failed");
    // Left radiating 2px bristle tip at (40, 128) (28px outside core) MUST survive via isBlackSurround==true!
    CHECK(probBlack[128 * 256 + 40] >= 0.70f,
          "Guardrail A + R9-b: black-bg sea-urchin 2px bristle at x=40 must survive (got %.3f)",
          probBlack[128 * 256 + 40]);
    // Right 2px bristle partway out (x=158, well outside foreignGuard=5px from neighbor x=182) survives,
    // while within 5px of neighbor (x=180) and neighbor interior (210, 128) MUST be strictly zeroed!
    CHECK(probBlack[128 * 256 + 158] >= 0.70f,
          "R9-b: right 2px bristle outside foreignGuard must survive (got %.3f)",
          probBlack[128 * 256 + 158]);
    CHECK(probBlack[128 * 256 + 180] == 0.0f && probBlack[128 * 256 + 210] == 0.0f,
          "R9-b foreignGuard: must stop 5px before neighbor white bubble (x180=%.3f x210=%.3f)",
          probBlack[128 * 256 + 180], probBlack[128 * 256 + 210]);
    return true;
}

// 47. (v4.4.3 R10 + R11 + Guardrail B) Dual-head selective r=1 sharp rescue, black-bg fgFloor, & dynamic spike shaving
static bool testV443R10R11GuardrailBDualHeadStage4() {
    // Part A: Guardrail B-2 (fgFloor) + R10 (dynamic spike shaving vs foreign black hair blob)
    const int32_t W = 200;
    const int32_t H = 200;
    const size_t N = static_cast<size_t>(W) * static_cast<size_t>(H);
    float* luma = static_cast<float*>(malloc(N * sizeof(float)));
    float* upP = static_cast<float*>(malloc(N * sizeof(float)));
    float* upRim = static_cast<float*>(malloc(N * sizeof(float)));
    uint8_t* alpha = static_cast<uint8_t*>(malloc(N));
    CHECK(luma && upP && upRim && alpha, "R10/R11 alloc failed");

    for (int32_t y = 0; y < H; ++y) {
        for (int32_t x = 0; x < W; ++x) {
            const size_t idx = static_cast<size_t>(y) * static_cast<size_t>(W) + static_cast<size_t>(x);
            const float dx = static_cast<float>(x - 100);
            const float dy = static_cast<float>(y - 100);
            const bool inWhiteCore = (dx * dx + dy * dy <= 42.0f * 42.0f);
            // Left: own dark rim + dark spike (3px thick) extending 18px out into equal-luma black bg (x in [40..58], y in [99..101])
            // Note: maxHalfThick = clamp(0.022*200, 7, 16) = 7px; spike is 3px wide surrounded by bright/non-dark?
            // Put a 2px bright-gray highlight next to spike or thin dark spike on gray panel:
            // Wait: on pure black background (luma=0.05), d2NonDark measures distance to pixels with luma > 0.35.
            // So a thin dark rim right outside the white core (within 7px of white core, e.g. x=53..58) has d2NonDark <= 7^2!
            // And on a light page (luma=0.80), a thin dark spike (width 4px) extending 18px outward has d2NonDark <= 2^2 <= 7^2!
            // Let's test BOTH:
            // 1) Top half (y < 100): light background (luma=0.85), sharp 4px dark spike going UP from y=58 to y=42 (16px beyond white core)
            //    with high upP=0.90 & high upRim=0.85;
            // 2) Right side (x > 142): thick 30x30 foreign black hair blob (x in [142..172], y in [85..115]) with low upRim=0.10;
            // 3) Bottom rim (y in [142..146], x in [94..106]): equal-luma black background (luma=0.05) where guided filter alpha
            //    collapsed to 0, but upP=0.90 & upRim=0.85 & d2NonDark <= 5^2 <= 7^2 -> Guardrail B-2 fgFloor MUST rescue it!
            const bool inTopSpike = (x >= 98 && x <= 101 && y >= 42 && y <= 60);
            const bool inRightHair = (x >= 142 && x <= 172 && y >= 85 && y <= 115);
            const bool inBottomBlackBg = (y >= 142 && x >= 70 && x <= 130);
            const bool inBottomOwnRim = (y >= 142 && y <= 146 && x >= 94 && x <= 106);

            if (inWhiteCore) {
                luma[idx] = 0.98f;
                upP[idx] = 0.95f;
                upRim[idx] = 0.15f;
                alpha[idx] = 255u;
            } else if (inTopSpike) {
                luma[idx] = 0.08f;
                upP[idx] = 0.90f;
                upRim[idx] = 0.85f;
                alpha[idx] = 240u;
            } else if (inRightHair) {
                luma[idx] = 0.06f;
                upP[idx] = 0.72f;
                upRim[idx] = 0.10f;
                alpha[idx] = 240u;
            } else if (inBottomOwnRim) {
                luma[idx] = 0.05f;
                upP[idx] = 0.90f;
                upRim[idx] = 0.85f;
                alpha[idx] = 0u;  // Simulates Guided Filter failure on equal-luminance black rim
            } else if (inBottomBlackBg) {
                luma[idx] = 0.05f;
                upP[idx] = 0.05f;
                upRim[idx] = 0.05f;
                alpha[idx] = 0u;
            } else {
                luma[idx] = 0.85f;
                upP[idx] = 0.02f;
                upRim[idx] = 0.02f;
                alpha[idx] = 0u;
            }
        }
    }

    CHECK(refineStickerAlphaStage4Dual(luma, upP, upRim, alpha, W, H, 0u, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "refineStickerAlphaStage4Dual failed");
    // 1) Top sharp spike tip (x=100, y=44, 14px beyond white core > maxRimBase=4.5px) MUST survive via R10!
    CHECK(alpha[44 * W + 100] >= 200u,
          "R10: high-conf thin dark spike (rim=0.85) must survive dynamic spike shaving (alpha=%u)",
          alpha[44 * W + 100]);
    // 2) Thick foreign black hair blob far from white core (x=162, y=100, 20px out, rim=0.10) MUST be shaved to 0!
    CHECK(alpha[100 * W + 162] == 0u,
          "R10: thick foreign black hair blob (rim=0.10) must be shaved clean (alpha=%u)",
          alpha[100 * W + 162]);
    // 3) Bottom equal-luminance own rim (x=100, y=144, within 3px of white core, rim=0.85) MUST be rescued by fgFloor!
    CHECK(alpha[144 * W + 100] >= 200u,
          "Guardrail B-2: equal-luminance own rim must be rescued by fgFloor (alpha=%u)",
          alpha[144 * W + 100]);

    free(luma);
    free(upP);
    free(upRim);
    free(alpha);

    // Part B: Guardrail B-1 selective r=1 sharp rescue inside applyGuidedStickerCutoutRgbaDualClipped
    // Compare dual-head cutout vs single-head cutout on a 128x128 crop containing:
    // - Smooth oval white bubble with normal dark edge (probRim=0.10 -> MUST remain identical r=4 AA!)
    // - Thin 2px dark spike tip (probSticker=0.85, probRim=0.80 -> r=1 sharp rescue lifts tip alpha!)
    TestImage guideImg, fgSingle, fgDual;
    CHECK(guideImg.init(128, 128, 220), "B1 guide init failed");
    guideImg.ellipse(64, 64, 34, 34, 252, 0);
    guideImg.ellipse(64, 64, 34, 34, 15, 2);
    guideImg.fillRect(63, 18, 2, 14, 12);  // Thin 2px sharp dark spike going UP from y=30 to y=18

    CHECK(fgSingle.init(128, 128, 220), "B1 fgSingle init failed");
    CHECK(fgDual.init(128, 128, 220), "B1 fgDual init failed");
    memcpy(fgSingle.rgba, guideImg.rgba, static_cast<size_t>(guideImg.stride) * 128u);
    memcpy(fgDual.rgba, guideImg.rgba, static_cast<size_t>(guideImg.stride) * 128u);

    float* mask256 = static_cast<float*>(malloc(256u * 256u * sizeof(float)));
    float* rim256 = static_cast<float*>(malloc(256u * 256u * sizeof(float)));
    CHECK(mask256 && rim256, "B1 mask alloc failed");
    for (int32_t y = 0; y < 256; ++y) {
        const int32_t sy = y / 2;
        for (int32_t x = 0; x < 256; ++x) {
            const int32_t sx = x / 2;
            const float dx = static_cast<float>(sx - 64);
            const float dy = static_cast<float>(sy - 64);
            const bool inOval = (dx * dx + dy * dy <= 35.0f * 35.0f);
            const bool inSpike = (sx >= 63 && sx <= 64 && sy >= 18 && sy <= 32);
            mask256[y * 256 + x] = (inOval || inSpike) ? 0.90f : 0.02f;
            rim256[y * 256 + x] = inSpike ? 0.85f : 0.10f;
        }
    }

    CHECK(applyGuidedStickerCutoutRgbaDualClipped(
              guideImg.rgba, guideImg.stride, fgSingle.rgba, fgSingle.stride,
              nullptr, 0, 128, 128, mask256, nullptr, 256,
              0.0f, 0.0f, 256.0f, 256.0f, 4, 4, 3, 4, 2, 0u, 0u,
              0, 0, 128, 128, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "B1 single-head cutout failed");
    CHECK(applyGuidedStickerCutoutRgbaDualClipped(
              guideImg.rgba, guideImg.stride, fgDual.rgba, fgDual.stride,
              nullptr, 0, 128, 128, mask256, rim256, 256,
              0.0f, 0.0f, 256.0f, 256.0f, 4, 4, 3, 4, 2, 0u, 0u,
              0, 0, 128, 128, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "B1 dual-head cutout failed");

    // 1) Smooth bottom oval edge (y=96..102, x=64, where rim=0.10) must be 100% identical to r=4 smooth AA!
    for (int32_t y = 94; y <= 104; ++y) {
        const uint8_t aS = fgSingle.rgba[y * fgSingle.stride + 64 * 4 + 3];
        const uint8_t aD = fgDual.rgba[y * fgDual.stride + 64 * 4 + 3];
        CHECK(aS == aD, "Guardrail B-1: smooth oval edge at y=%d must keep r=4 AA (single=%u dual=%u)", y, aS, aD);
    }
    // 2) Sharp spike tip (x=63, y=20) with rim=0.85 must have >= single-head alpha and be rescued (> 128)!
    const uint8_t tipSingle = fgSingle.rgba[20 * fgSingle.stride + 63 * 4 + 3];
    const uint8_t tipDual = fgDual.rgba[20 * fgDual.stride + 63 * 4 + 3];
    CHECK(tipDual >= tipSingle && tipDual >= 180u,
          "Guardrail B-1: dual-head r=1 sharp rescue must preserve thin dark spike tip (single=%u dual=%u)",
          tipSingle, tipDual);

    free(mask256);
    free(rim256);
    return true;
}

// 48. (Wave 2AF P0-1) arch=3 odd nBot=3 with c2*p2 > c1*p1 must size workB >= c2*p2 with zero heap overflow
static bool testV443Arch3OddNbotLargeC2ArenaWorkBNoOverflow() {
    struct CaseSpec {
        const char* label;
        uint16_t size;
        uint16_t c0, c1, c2, c3, cb, nBot, cr, outCh;
    };
    const CaseSpec cases[2] = {
        {"S=256 odd nBot=3 c2=128 > 4*c1", 256, 16, 16, 128, 64, 64, 3, 16, 2},
        {"S=320 odd nBot=3 c2=128 > 4*c1", 320, 16, 16, 128, 64, 64, 3, 16, 2},
    };

    BubbleMicroUNetArenaC arena;
    bubbleMicroUNetArenaInit(&arena);

    for (int ci = 0; ci < 2; ++ci) {
        const CaseSpec& cs = cases[ci];
        uint8_t* raw = nullptr;
        size_t rawSize = 0u;
        CHECK(buildSyntheticArch3Mabm(cs.size, cs.c0, cs.c1, cs.c2, cs.c3, cs.cb,
                                      cs.nBot, cs.cr, cs.outCh, &raw, &rawSize),
              "%s: buildSyntheticArch3Mabm failed", cs.label);

        BubbleMicroUNetModelC model;
        bubbleMicroUNetModelInit(&model);
        CHECK(bubbleMicroUNetModelLoad(&model, raw, rawSize) == BUBBLE_STATUS_OK,
              "%s: model load failed", cs.label);
        free(raw);

        CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK,
              "%s: arena ensure failed", cs.label);
        const size_t s2 = static_cast<size_t>(cs.size) >> 2;
        const size_t minWorkB = static_cast<size_t>(cs.c2) * s2 * s2;
        CHECK(arena.workBCap >= minWorkB,
              "%s: arena.workBCap=%zu must be >= c2*p2=%zu", cs.label, arena.workBCap, minWorkB);

        const size_t nPix = static_cast<size_t>(cs.size) * static_cast<size_t>(cs.size);
        float* in4 = static_cast<float*>(malloc(4u * nPix * sizeof(float)));
        float* s1 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* r1 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* s4 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* r4 = static_cast<float*>(malloc(nPix * sizeof(float)));
        CHECK(in4 && s1 && r1 && s4 && r4, "%s: buffer alloc failed", cs.label);

        for (size_t i = 0u; i < 4u * nPix; ++i) {
            in4[i] = static_cast<float>((i * 29u + 7u) % 251u) / 250.0f;
        }

        bubbleMicroUNetSetThreadCount(1);
        CHECK(bubbleMicroUNetForwardDual(&model, &arena, in4, s1, r1, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "%s: 1T forward failed", cs.label);

        bubbleMicroUNetSetThreadCount(4);
        CHECK(bubbleMicroUNetForwardDual(&model, &arena, in4, s4, r4, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "%s: 4T forward failed", cs.label);

        int32_t diffS = 0;
        int32_t diffR = 0;
        for (size_t i = 0u; i < nPix; ++i) {
            CHECK(isfinite(s1[i]) && s1[i] >= 0.0f && s1[i] <= 1.0f,
                  "%s: invalid s1[%zu]=%f", cs.label, i, s1[i]);
            CHECK(isfinite(r1[i]) && r1[i] >= 0.0f && r1[i] <= 1.0f,
                  "%s: invalid r1[%zu]=%f", cs.label, i, r1[i]);
            if (memcmp(&s1[i], &s4[i], sizeof(float)) != 0) ++diffS;
            if (memcmp(&r1[i], &r4[i], sizeof(float)) != 0) ++diffR;
        }
        CHECK(diffS == 0 && diffR == 0,
              "%s: 4T vs 1T must be 0-LSB identical (diffS=%d diffR=%d)", cs.label, diffS, diffR);

        free(in4);
        free(s1);
        free(r1);
        free(s4);
        free(r4);
        bubbleMicroUNetModelFree(&model);
    }

    bubbleMicroUNetArenaFree(&arena);
    bubbleMicroUNetSetThreadCount(0);
    return true;
}

static bool buildSyntheticArch4Mabm(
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

// 49. (v4.5.0 Wave v4-2A) arch=4 param counts, W8A32 exact dequant roundtrip, & malformed header rejection
static bool testV450Arch4ParamCountsW8A32AndMalformedHeaders() {
    // 1. Default arch=4 W8A32 spec: S=384, (20,32,64,128,320), nBot=3, cr=24, inCh=5, outCh=3, dAttn=64, numHeads=4, quantMode=1
    uint32_t wDef = 0u, bDef = 0u, sDef = 0u;
    size_t bytesDef = 0u;
    CHECK(bubbleComputeArch4ParamCounts(20, 32, 64, 128, 320, 3, 24, 3, 5, 64, 4, 1,
                                        &wDef, &bDef, &sDef, &bytesDef) == BUBBLE_STATUS_OK,
          "default arch=4 param counts failed");
    CHECK(wDef == 559148u && bDef == 4811u && sDef == 4811u && bytesDef == 588078u,
          "default arch=4 param counts mismatch: W=%u B=%u S=%u bytes=%zu", wDef, bDef, sDef, bytesDef);

    // 2. dAttn=0 (35-layer) FP16 mode: W = 559148 - (192*320 + 320*64) = 477228, B = 4811 - 512 = 4299
    uint32_t wNoAttn = 0u, bNoAttn = 0u, sNoAttn = 0u;
    size_t bytesNoAttn = 0u;
    CHECK(bubbleComputeArch4ParamCounts(20, 32, 64, 128, 320, 3, 24, 3, 5, 0, 0, 0,
                                        &wNoAttn, &bNoAttn, &sNoAttn, &bytesNoAttn) == BUBBLE_STATUS_OK,
          "dAttn=0 arch=4 param counts failed");
    CHECK(wNoAttn == 477228u && bNoAttn == 4299u && sNoAttn == 0u && bytesNoAttn == 971716u,
          "dAttn=0 arch=4 mismatch: W=%u B=%u S=%u bytes=%zu", wNoAttn, bNoAttn, sNoAttn, bytesNoAttn);

    // 3. Synthetic arch=4 W8A32 load & exact per-output-channel dequant verification
    uint8_t* raw = nullptr;
    size_t rawSize = 0u;
    CHECK(buildSyntheticArch4Mabm(384, 20, 32, 64, 128, 320, 3, 24, 3, 5, 64, 4, 1, &raw, &rawSize),
          "buildSyntheticArch4Mabm default failed");
    CHECK(rawSize == 588078u, "default arch=4 size expected 588078 got %zu", rawSize);

    BubbleMicroUNetModelC mod;
    bubbleMicroUNetModelInit(&mod);
    CHECK(bubbleMicroUNetModelLoad(&mod, raw, rawSize) == BUBBLE_STATUS_OK, "default arch=4 load failed");
    CHECK(mod.loaded == 1u && mod.archId == 4u && mod.inputSize == 384u &&
          mod.inChannels == 5u && mod.outChannels == 3u && mod.nBot == 3u &&
          mod.dAttn == 64u && mod.numHeads == 4u && mod.quantMode == 1u &&
          mod.weightCount == 559148u && mod.biasCount == 4811u && mod.scaleCount == 4811u &&
          mod.botDilations[0] == 1u && mod.botDilations[1] == 2u && mod.botDilations[2] == 4u &&
          mod.refineDilation2 == 2u,
          "arch=4 parsed header fields mismatch");

    // Verify exact bit-for-bit W8A32 dequant on enc0_conv (layer 0: 20 outCh x 45 elems) and head (last layer: 3 outCh x 24 elems)
    const uint8_t* sPtr = raw + 64u;
    const uint8_t* qPtr = sPtr + static_cast<size_t>(mod.scaleCount) * 2u;
    for (uint32_t oc = 0u; oc < 20u; ++oc) {
        const uint16_t sBits = static_cast<uint16_t>(sPtr[oc * 2u] | (static_cast<uint16_t>(sPtr[oc * 2u + 1u]) << 8));
        const float sc = bubbleUnpackFp16ToFloat(sBits);
        for (uint32_t e = 0u; e < 45u; ++e) {
            const size_t idx = static_cast<size_t>(oc) * 45u + static_cast<size_t>(e);
            const float expected = static_cast<float>(static_cast<int8_t>(qPtr[idx])) * sc;
            CHECK(memcmp(&mod.weights[idx], &expected, sizeof(float)) == 0,
                  "W8A32 enc0_conv weight mismatch at idx=%zu", idx);
        }
    }
    const size_t headWOff = static_cast<size_t>(mod.weightCount) - 3u * 24u;
    const size_t headSOff = static_cast<size_t>(mod.scaleCount) - 3u;
    for (uint32_t oc = 0u; oc < 3u; ++oc) {
        const size_t si = headSOff + oc;
        const uint16_t sBits = static_cast<uint16_t>(sPtr[si * 2u] | (static_cast<uint16_t>(sPtr[si * 2u + 1u]) << 8));
        const float sc = bubbleUnpackFp16ToFloat(sBits);
        for (uint32_t e = 0u; e < 24u; ++e) {
            const size_t idx = headWOff + static_cast<size_t>(oc) * 24u + static_cast<size_t>(e);
            const float expected = static_cast<float>(static_cast<int8_t>(qPtr[idx])) * sc;
            CHECK(memcmp(&mod.weights[idx], &expected, sizeof(float)) == 0,
                  "W8A32 head weight mismatch at idx=%zu", idx);
        }
    }
    bubbleMicroUNetModelFree(&mod);

    // 4. Strict rejection of malformed arch=4 headers & corrupted W8A32 scales
    auto expectReject = [&](const uint8_t* buf, size_t sz, const char* reason) -> bool {
        BubbleMicroUNetModelC tmp;
        bubbleMicroUNetModelInit(&tmp);
        const BubbleStatusC st = bubbleMicroUNetModelLoad(&tmp, buf, sz);
        const bool ok = (st == BUBBLE_STATUS_INVALID_ARG && tmp.loaded == 0u);
        bubbleMicroUNetModelFree(&tmp);
        if (!ok) {
            fprintf(stderr, "  Expected INVALID_ARG for %s, got status=%d loaded=%u\n", reason, static_cast<int>(st), tmp.loaded);
        }
        return ok;
    };

    // 4a. Non-zero reserved bytes [56..63]
    for (int32_t r = 56; r < 64; ++r) {
        raw[r] = 1u;
        CHECK(expectReject(raw, rawSize, "non-zero reserved byte [56..63]"), "reserved[%d] accepted", r);
        raw[r] = 0u;
    }

    // 4b. Bad CRC32
    raw[24] ^= 0x80u;
    CHECK(expectReject(raw, rawSize, "bad CRC32"), "bad CRC32 accepted");
    raw[24] ^= 0x80u;

    // 4c. Bad inChannels (4 instead of 5)
    writeLe16Host(raw + 44, 4u);
    CHECK(expectReject(raw, rawSize, "arch=4 inChannels=4"), "inChannels=4 accepted");
    writeLe16Host(raw + 44, 5u);

    // 4d. Bad inputSize (512)
    writeLe32Host(raw + 12, 512u);
    CHECK(expectReject(raw, rawSize, "arch=4 inputSize=512"), "inputSize=512 accepted");
    writeLe32Host(raw + 12, 384u);

    // 4e. Bad dAttn / numHeads combinations
    writeLe16Host(raw + 46, 0u);  // dAttn=0 with numHeads=4
    CHECK(expectReject(raw, rawSize, "dAttn=0 numHeads=4"), "dAttn=0 numHeads=4 accepted");
    writeLe16Host(raw + 46, 64u);
    writeLe16Host(raw + 48, 3u);  // numHeads=3 not in {1,2,4,8}
    CHECK(expectReject(raw, rawSize, "numHeads=3"), "numHeads=3 accepted");
    writeLe16Host(raw + 48, 4u);

    // 4f. Bad quantMode (2) & mismatched scaleCount
    writeLe16Host(raw + 50, 2u);
    CHECK(expectReject(raw, rawSize, "quantMode=2"), "quantMode=2 accepted");
    writeLe16Host(raw + 50, 1u);
    writeLe32Host(raw + 52, 0u);  // scaleCount=0 for quantMode=1
    CHECK(expectReject(raw, rawSize, "scaleCount=0 for W8A32"), "scaleCount=0 accepted");
    writeLe32Host(raw + 52, 4811u);

    // 4g. Negative FP16 scale (-1.0f = 0xBC00) with valid recomputed CRC32
    const uint8_t origS0 = raw[64], origS1 = raw[65];
    writeLe16Host(raw + 64, 0xBC00u);
    writeLe32Host(raw + 24, bubbleComputeCrc32(raw + 64u, rawSize - 64u));
    CHECK(expectReject(raw, rawSize, "negative W8A32 scale"), "negative W8A32 scale accepted");

    // 4h. NaN FP16 scale (0x7E00), +Inf (0x7C00), and zero scales (+0.0f = 0x0000, -0.0f = 0x8000) with valid CRC32
    writeLe16Host(raw + 64, 0x7E00u);
    writeLe32Host(raw + 24, bubbleComputeCrc32(raw + 64u, rawSize - 64u));
    CHECK(expectReject(raw, rawSize, "NaN W8A32 scale"), "NaN W8A32 scale accepted");

    writeLe16Host(raw + 64, 0x7C00u);
    writeLe32Host(raw + 24, bubbleComputeCrc32(raw + 64u, rawSize - 64u));
    CHECK(expectReject(raw, rawSize, "+Inf W8A32 scale"), "+Inf W8A32 scale accepted");

    writeLe16Host(raw + 64, 0x0000u);
    writeLe32Host(raw + 24, bubbleComputeCrc32(raw + 64u, rawSize - 64u));
    CHECK(expectReject(raw, rawSize, "+0.0f W8A32 scale at idx 0"), "+0.0f W8A32 scale at idx 0 accepted");

    writeLe16Host(raw + 64, 0x8000u);
    writeLe32Host(raw + 24, bubbleComputeCrc32(raw + 64u, rawSize - 64u));
    CHECK(expectReject(raw, rawSize, "-0.0f W8A32 scale at idx 0"), "-0.0f W8A32 scale at idx 0 accepted");

    raw[64] = origS0;
    raw[65] = origS1;
    // Also verify zero scale at an interior channel index (idx=42) is strictly rejected.
    const size_t midScaleOff = 64u + 42u * 2u;
    const uint8_t origMid0 = raw[midScaleOff];
    const uint8_t origMid1 = raw[midScaleOff + 1u];
    writeLe16Host(raw + midScaleOff, 0x0000u);
    writeLe32Host(raw + 24, bubbleComputeCrc32(raw + 64u, rawSize - 64u));
    CHECK(expectReject(raw, rawSize, "+0.0f W8A32 scale at interior idx 42"),
          "+0.0f W8A32 scale at interior idx 42 accepted");

    // Smallest positive FP16 subnormal (0x0001 > 0.0f) must still load cleanly.
    writeLe16Host(raw + midScaleOff, 0x0001u);
    writeLe32Host(raw + 24, bubbleComputeCrc32(raw + 64u, rawSize - 64u));
    {
        BubbleMicroUNetModelC subMod;
        bubbleMicroUNetModelInit(&subMod);
        CHECK(bubbleMicroUNetModelLoad(&subMod, raw, rawSize) == BUBBLE_STATUS_OK && subMod.loaded == 1u,
              "positive subnormal W8A32 scale (0x0001) should be accepted");
        bubbleMicroUNetModelFree(&subMod);
    }
    raw[midScaleOff] = origMid0;
    raw[midScaleOff + 1u] = origMid1;
    writeLe32Host(raw + 24, bubbleComputeCrc32(raw + 64u, rawSize - 64u));
    free(raw);

    // 4i. Verify arch=4 channel cap (<= 768) accepts v4-App-Pro (cb=624) and rejects > 768,
    //     and verify arch=3 still strictly rejects S=384.
    CHECK(bubbleComputeArch4ParamCounts(4, 32, 64, 128, 320, 3, 24, 3, 5, 64, 4, 1, nullptr, nullptr, nullptr, nullptr) == BUBBLE_STATUS_INVALID_ARG,
          "c0=4 (<8) must fail");
    CHECK(bubbleComputeArch4ParamCounts(22, 32, 64, 128, 320, 3, 24, 3, 5, 64, 4, 1, nullptr, nullptr, nullptr, nullptr) == BUBBLE_STATUS_INVALID_ARG,
          "c0=22 (mod 4 != 0) must fail");
    CHECK(bubbleComputeArch4ParamCounts(28, 48, 112, 256, 624, 4, 32, 3, 5, 128, 8, 1, nullptr, nullptr, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "v4-App-Pro (cb=624 <= 768) must succeed");
    CHECK(bubbleComputeArch4ParamCounts(20, 32, 64, 128, 772, 3, 24, 3, 5, 64, 4, 1, nullptr, nullptr, nullptr, nullptr) == BUBBLE_STATUS_INVALID_ARG,
          "cb=772 (>768) must fail");
    CHECK(bubbleComputeArch4ParamCounts(20, 32, 64, 128, 320, 0, 24, 3, 5, 64, 4, 1, nullptr, nullptr, nullptr, nullptr) == BUBBLE_STATUS_INVALID_ARG,
          "nBot=0 must fail");
    CHECK(bubbleComputeArch4ParamCounts(20, 32, 64, 128, 320, 3, 132, 3, 5, 64, 4, 1, nullptr, nullptr, nullptr, nullptr) == BUBBLE_STATUS_INVALID_ARG,
          "cr=132 (>128) must fail");
    CHECK(bubbleComputeArch4ParamCounts(20, 32, 64, 128, 320, 3, 24, 4, 5, 64, 4, 1, nullptr, nullptr, nullptr, nullptr) == BUBBLE_STATUS_INVALID_ARG,
          "outCh=4 must fail");

    uint8_t* rawArch3 = nullptr;
    size_t szArch3 = 0u;
    CHECK(buildSyntheticArch3Mabm(320, 24, 32, 64, 112, 160, 3, 32, 2, &rawArch3, &szArch3), "build arch=3 failed");
    writeLe32Host(rawArch3 + 12, 384u);
    CHECK(expectReject(rawArch3, szArch3, "arch=3 inputSize=384"), "arch=3 inputSize=384 must be rejected");
    free(rawArch3);
    return true;
}

// 50. (v4.5.0 Wave v4-2A) arch=4 W8A32 + TinyMHSA forward (1T vs 4T 0-LSB determinism, 5-ch input, & dAttn=0)
static bool testV450Arch4W8A32AndTinyMhsaForwardZeroLsbDeterminism() {
    // Part A: Full default S=384 W8A32 3-head + TinyMHSA (dAttn=64, numHeads=4)
    uint8_t* raw = nullptr;
    size_t rawSize = 0u;
    CHECK(buildSyntheticArch4Mabm(384, 20, 32, 64, 128, 320, 3, 24, 3, 5, 64, 4, 1, &raw, &rawSize),
          "build default arch=4 failed");

    BubbleMicroUNetModelC model;
    bubbleMicroUNetModelInit(&model);
    CHECK(bubbleMicroUNetModelLoad(&model, raw, rawSize) == BUBBLE_STATUS_OK, "load default arch=4 failed");
    free(raw);

    BubbleMicroUNetArenaC arena;
    bubbleMicroUNetArenaInit(&arena);
    CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK, "arena ensure arch=4 failed");
    CHECK(arena.mhsaQkv != nullptr && arena.mhsaOut != nullptr && arena.mhsaScores != nullptr,
          "MHSA arena buffers must be allocated when dAttn > 0");

    TestImage img;
    CHECK(img.init(384, 384, 230), "384x384 test img init failed");
    img.ellipse(192, 192, 96, 84, 12, 0);
    img.ellipse(192, 192, 90, 78, 252, 0);
    img.drawText(192, 192, 3, 4, 10, 22);

    const size_t nPix = 384u * 384u;
    float* in4 = static_cast<float*>(malloc(4u * nPix * sizeof(float)));
    float* in5 = static_cast<float*>(malloc(5u * nPix * sizeof(float)));
    float* s1 = static_cast<float*>(malloc(nPix * sizeof(float)));
    float* r1 = static_cast<float*>(malloc(nPix * sizeof(float)));
    float* n1 = static_cast<float*>(malloc(nPix * sizeof(float)));
    float* s4 = static_cast<float*>(malloc(nPix * sizeof(float)));
    float* r4 = static_cast<float*>(malloc(nPix * sizeof(float)));
    float* n4 = static_cast<float*>(malloc(nPix * sizeof(float)));
    CHECK(in4 && in5 && s1 && r1 && n1 && s4 && r4 && n4, "arch=4 forward alloc failed");

    CHECK(bubbleBuildMicroUNetInputRgba(img.rgba, img.stride, 384, 192.0f, 192.0f, 0u, in4) == BUBBLE_STATUS_OK,
          "build 4-ch input failed");
    CHECK(bubbleBuildMicroUNetInputRgbaV4(img.rgba, img.stride, 384, 5, 192.0f, 192.0f, 0u, in5) == BUBBLE_STATUS_OK,
          "build 5-ch input failed");
    // Channels 0..3 of 5-ch input must be 0-LSB identical to 4-ch input!
    CHECK(memcmp(in4, in5, 4u * nPix * sizeof(float)) == 0,
          "bubbleBuildMicroUNetInputRgbaV4 ch0..3 must be 0-LSB identical to 4-ch builder");
    for (size_t i = 0u; i < nPix; ++i) {
        const float v = in5[4u * nPix + i];
        CHECK(isfinite(v) && v > 0.0f && v <= 1.0f, "invalid ch4[%zu]=%f", i, v);
    }

    bubbleMicroUNetSetThreadCount(1);
    const double t1Start = nowMs();
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s1, r1, n1, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "arch=4 1T forward failed");
    const double t1Ms = nowMs() - t1Start;

    bubbleMicroUNetSetThreadCount(4);
    const double t4Start = nowMs();
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s4, r4, n4, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "arch=4 4T forward failed");
    const double t4Ms = nowMs() - t4Start;

    int32_t diffS = 0, diffR = 0, diffN = 0;
    for (size_t i = 0u; i < nPix; ++i) {
        CHECK(isfinite(s1[i]) && s1[i] >= 0.0f && s1[i] <= 1.0f, "invalid s1[%zu]=%f", i, s1[i]);
        CHECK(isfinite(r1[i]) && r1[i] >= 0.0f && r1[i] <= 1.0f, "invalid r1[%zu]=%f", i, r1[i]);
        CHECK(isfinite(n1[i]) && n1[i] >= 0.0f && n1[i] <= 1.0f, "invalid n1[%zu]=%f", i, n1[i]);
        if (memcmp(&s1[i], &s4[i], sizeof(float)) != 0) ++diffS;
        if (memcmp(&r1[i], &r4[i], sizeof(float)) != 0) ++diffR;
        if (memcmp(&n1[i], &n4[i], sizeof(float)) != 0) ++diffN;
    }
    CHECK(diffS == 0 && diffR == 0 && diffN == 0,
          "arch=4 4T vs 1T must be 0-LSB identical (diffS=%d diffR=%d diffN=%d)", diffS, diffR, diffN);
    printf("    [bench] arch=4 default (384, W8A32, TinyMHSA 4H, 588078 B): 1T=%.2f ms, 4T=%.2f ms, bit-diff=0 LSB\n",
           t1Ms, t4Ms);

    // Verify TinyMHSA actively contributes (perturb Q and V biases in mhsa_qkv -> tests Q@K^T, softmax, V@attn, projW, residual).
    // Offset of mhsa_qkv biases: sum of outCh before mhsa_qkv
    // enc0(20)+enc0_res(40)+down1(52)+enc1_res(64)+down2(96)+enc2_res(128)+down3(192)+enc3_res(256)+down4(448)
    // + 3*bot(1920) = 3216. Q=[3216..3279], K=[3280..3343], V=[3344..3407].
    for (size_t k = 0u; k < 64u; ++k) {
        model.biases[3216u + k] += ((k & 1u) != 0u) ? 4.0f : -4.0f;  // Q bias
        model.biases[3344u + k] += 12.0f;                              // V bias
    }
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s4, r4, n4, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "arch=4 perturbed MHSA forward failed");
    int32_t changed = 0;
    float maxDelta = 0.0f;
    for (size_t i = 0u; i < nPix; ++i) {
        CHECK(isfinite(s4[i]), "perturbed s4[%zu] non-finite", i);
        const float d = fabsf(s4[i] - s1[i]);
        if (d > maxDelta) maxDelta = d;
        if (d > 1e-4f) ++changed;
    }
    CHECK(changed > 10000 && maxDelta > 1e-4f,
          "TinyMHSA perturbation must measurably affect output (changed=%d maxDelta=%.6f)",
          changed, maxDelta);

    free(in4);
    free(in5);
    free(s1);
    free(r1);
    free(n1);
    free(s4);
    free(r4);
    free(n4);
    bubbleMicroUNetArenaFree(&arena);
    bubbleMicroUNetModelFree(&model);

    // Part B: arch=4 FP16 without MHSA (dAttn=0, outCh=2) zeroes outProbNeckWall cleanly
    uint8_t* rawNoAttn = nullptr;
    size_t szNoAttn = 0u;
    CHECK(buildSyntheticArch4Mabm(256, 16, 24, 48, 64, 96, 2, 16, 2, 5, 0, 0, 0, &rawNoAttn, &szNoAttn),
          "build dAttn=0 arch=4 failed");
    bubbleMicroUNetModelInit(&model);
    CHECK(bubbleMicroUNetModelLoad(&model, rawNoAttn, szNoAttn) == BUBBLE_STATUS_OK, "load dAttn=0 arch=4 failed");
    free(rawNoAttn);

    bubbleMicroUNetArenaInit(&arena);
    CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK, "arena dAttn=0 failed");
    CHECK(arena.mhsaQkv == nullptr && arena.mhsaOut == nullptr && arena.mhsaScores == nullptr,
          "dAttn=0 must not allocate MHSA arena buffers");

    const size_t n256 = 256u * 256u;
    float* in256 = static_cast<float*>(calloc(5u * n256, sizeof(float)));
    float* outS = static_cast<float*>(calloc(n256, sizeof(float)));
    float* outR = static_cast<float*>(calloc(n256, sizeof(float)));
    float* outN = static_cast<float*>(malloc(n256 * sizeof(float)));
    CHECK(in256 && outS && outR && outN, "dAttn=0 alloc failed");
    for (size_t i = 0u; i < n256; ++i) outN[i] = 0.88f;
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in256, outS, outR, outN, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "dAttn=0 forward failed");
    for (size_t i = 0u; i < n256; ++i) {
        CHECK(isfinite(outS[i]) && isfinite(outR[i]) && outN[i] == 0.0f,
              "outCh=2 arch=4 must zero outProbNeckWall at %zu", i);
    }
    free(in256);
    free(outS);
    free(outR);
    free(outN);
    bubbleMicroUNetArenaFree(&arena);
    bubbleMicroUNetModelFree(&model);

    // Part C: arch=4 numHeads=1 and numHeads=8 determinism check (S=256)
    const uint16_t headCounts[2] = {1u, 8u};
    for (int hi = 0; hi < 2; ++hi) {
        uint8_t* hBuf = nullptr;
        size_t hSz = 0u;
        CHECK(buildSyntheticArch4Mabm(256, 16, 24, 32, 48, 64, 1, 16, 3, 5, 32, headCounts[hi], 1, &hBuf, &hSz),
              "build numHeads=%u failed", headCounts[hi]);
        bubbleMicroUNetModelInit(&model);
        CHECK(bubbleMicroUNetModelLoad(&model, hBuf, hSz) == BUBBLE_STATUS_OK, "load numHeads=%u failed", headCounts[hi]);
        free(hBuf);
        bubbleMicroUNetArenaInit(&arena);
        float* hiIn = static_cast<float*>(malloc(5u * n256 * sizeof(float)));
        float* hS1 = static_cast<float*>(malloc(n256 * sizeof(float)));
        float* hS4 = static_cast<float*>(malloc(n256 * sizeof(float)));
        CHECK(hiIn && hS1 && hS4, "heads alloc failed");
        for (size_t i = 0u; i < 5u * n256; ++i) hiIn[i] = static_cast<float>((i * 19u + 3u) % 251u) / 250.0f;
        bubbleMicroUNetSetThreadCount(1);
        CHECK(bubbleMicroUNetForwardV4(&model, &arena, hiIn, hS1, nullptr, nullptr, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "numHeads=%u 1T failed", headCounts[hi]);
        bubbleMicroUNetSetThreadCount(4);
        CHECK(bubbleMicroUNetForwardV4(&model, &arena, hiIn, hS4, nullptr, nullptr, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "numHeads=%u 4T failed", headCounts[hi]);
        CHECK(memcmp(hS1, hS4, n256 * sizeof(float)) == 0,
              "numHeads=%u 1T vs 4T must be 0-LSB identical", headCounts[hi]);
        free(hiIn);
        free(hS1);
        free(hS4);
        bubbleMicroUNetArenaFree(&arena);
        bubbleMicroUNetModelFree(&model);
    }

    bubbleMicroUNetSetThreadCount(0);
    return true;
}

// 51. (v4.5.0 Wave v4-2A) ch4 corner-safe geodesic blocks 45-degree 1px diagonal black wall & honors invertLuma
static bool testV450Ch4CornerSafeGeodesicDiagonalWallBlocking() {
    const uint32_t S = 256u;
    const size_t N = static_cast<size_t>(S) * static_cast<size_t>(S);
    uint8_t* luma = static_cast<uint8_t*>(malloc(N));
    uint8_t* dilBuf = static_cast<uint8_t*>(malloc(N));
    uint8_t* closedDark = static_cast<uint8_t*>(malloc(N));
    float* ch4 = static_cast<float*>(malloc(N * sizeof(float)));
    CHECK(luma && dilBuf && closedDark && ch4, "ch4 test alloc failed");

    // White paper split diagonally by a STRICTLY 1px-thin 45-degree black line along x + y == 256.
    // Every pixel (x, y) on x+y==255 is diagonally adjacent to (x+1, y+1) on x+y==257,
    // flanked orthogonally by black wall pixels (x+1, y) and (x, y+1)!
    memset(luma, 252, N);
    for (uint32_t y = 0u; y < S; ++y) {
        const int32_t x = static_cast<int32_t>(S) - static_cast<int32_t>(y);
        if (x >= 0 && x < static_cast<int32_t>(S)) {
            luma[y * S + static_cast<uint32_t>(x)] = 8u;
        }
    }

    bubbleComputeCornerSafeGeodesicCh4(luma, dilBuf, closedDark, ch4, S, 80, 80);

    // Seed pixel must be exact 1.0f; all values finite in (0, 1].
    CHECK(ch4[80u * S + 80u] == 1.0f, "ch4 at seed must be 1.0f (got %f)", ch4[80u * S + 80u]);
    for (size_t i = 0u; i < N; ++i) {
        CHECK(isfinite(ch4[i]) && ch4[i] > 0.0f && ch4[i] <= 1.0f, "ch4[%zu]=%f out of range", i, ch4[i]);
    }

    // Compare two pixels equidistant from tap (80, 80):
    //   - Same-side pixel (80, 160): distance 80px along white interior (x+y=240 < 256) -> analytical ch4 ~ 0.4529
    //   - Across-wall pixel (136, 136): Euclidean 79.2px, strictly across 1px wall x+y=256 (x+y=272 > 256)
    //     WITHOUT corner-safe diagonal barrier, (136,136) would have ch4 ~ 0.457 > sameSide!
    //     WITH corner-safe diagonal barrier (+22.52 geodesic cost), analytical ch4 ~ 0.3719.
    const float sameSide = ch4[160u * S + 80u];
    const float acrossWall = ch4[136u * S + 136u];
    CHECK(sameSide >= 0.44f && acrossWall <= 0.38f && (sameSide - acrossWall) >= 0.075f,
          "ch4 corner-safe geodesic must block 1px 45-deg diagonal black wall (same=%.4f across=%.4f)",
          sameSide, acrossWall);

    // Immediate single diagonal step across the 1px wall: (127, 128) [x+y=255] -> (128, 129) [x+y=257]
    // Must exhibit a sharp cliff (~0.510 -> ~0.408, drop >= 0.08), impossible without corner-safe flanks!
    const float beforeDiag = ch4[128u * S + 127u];
    const float afterDiag = ch4[129u * S + 128u];
    CHECK((beforeDiag - afterDiag) >= 0.08f,
          "single diagonal step across 1px 45-deg wall must drop >=0.08 (before=%.4f after=%.4f)",
          beforeDiag, afterDiag);

    // 3px-thick 45-deg diagonal black outline (realistic manga border) must drop across-wall ch4 steeply (<0.24)
    for (uint32_t y = 0u; y < S; ++y) {
        for (int32_t d = -1; d <= 1; ++d) {
            const int32_t x = static_cast<int32_t>(S) - static_cast<int32_t>(y) + d;
            if (x >= 0 && x < static_cast<int32_t>(S)) {
                luma[y * S + static_cast<uint32_t>(x)] = 8u;
            }
        }
    }
    bubbleComputeCornerSafeGeodesicCh4(luma, dilBuf, closedDark, ch4, S, 80, 80);
    const float sameSide3 = ch4[160u * S + 80u];
    const float acrossWall3 = ch4[136u * S + 136u];
    // 3px-wide x+y=S+{-1,0,+1} diagonal wall = 2 diagonal black hops (+45.0 geodesic -> analytical across ~ 0.3055)
    CHECK(sameSide3 >= 0.44f && acrossWall3 <= 0.32f && (sameSide3 - acrossWall3) >= 0.14f,
          "ch4 across 3px 45-deg diagonal wall must drop sharply (same=%.4f across=%.4f)",
          sameSide3, acrossWall3);

    // Also verify invertLuma=1 on an inverted dark bubble surrounded by a white outline
    TestImage invImg;
    CHECK(invImg.init(256, 256, 250), "invImg init failed");
    invImg.fillRect(0, 0, 256, 256, 12);        // dark interior everywhere
    invImg.outlineRect(64, 64, 128, 128, 3, 250);  // bright white outline around dark bubble
    float* in5Inv = static_cast<float*>(malloc(5u * N * sizeof(float)));
    CHECK(in5Inv != nullptr, "in5Inv alloc failed");
    CHECK(bubbleBuildMicroUNetInputRgbaV4(invImg.rgba, invImg.stride, 256, 5, 128.0f, 128.0f, 1u, in5Inv) == BUBBLE_STATUS_OK,
          "5-ch inverted input failed");
    const float* ch4Inv = in5Inv + 4u * N;
    const float insideDark = ch4Inv[128u * S + 168u];   // 40px right inside dark bubble
    const float outsideDark = ch4Inv[128u * S + 208u];  // 80px right outside white wall
    CHECK(insideDark > outsideDark + 0.25f,
          "invertLuma=1 ch4 must keep dark bubble interior high and drop across white wall (in=%.4f out=%.4f)",
          insideDark, outsideDark);

    free(in5Inv);
    free(luma);
    free(dilBuf);
    free(closedDark);
    free(ch4);
    return true;
}

// 52. (v4.5.0 Wave v4-2A) Stage-3 probNeckWall semantic barrier cuts 45-deg touching pair with 0px leak & protects tap r<=3px
static bool testV450Stage3ProbNeckWall45DegTouchingPairZeroLeakCut() {
    const int32_t S = 384;
    const size_t N = static_cast<size_t>(S) * static_cast<size_t>(S);
    TestImage pairImg;
    CHECK(pairImg.init(S, S, 180), "pairImg init failed");

    // Two 45-degree touching white bubbles:
    //   Bubble A centered at (136, 136), radius 76
    //   Bubble B centered at (248, 248), radius 76
    //   Distance between centers = sqrt(112^2 + 112^2) = 158.4 -> overlapping/touching around (192, 192)
    //   with an open white-on-white neck (broken outline) so physical luma barrier alone leaks!
    pairImg.ellipse(136, 136, 80, 80, 12, 0);
    pairImg.ellipse(248, 248, 80, 80, 12, 0);
    pairImg.ellipse(136, 136, 74, 74, 252, 0);
    pairImg.ellipse(248, 248, 74, 74, 252, 0);
    // Open a 14px white-on-white neck right through the touching diagonal around (192, 192).
    pairImg.ellipse(192, 192, 14, 14, 252, 0);

    float* probBase = static_cast<float*>(malloc(N * sizeof(float)));
    float* probCut = static_cast<float*>(malloc(N * sizeof(float)));
    float* rimCut = static_cast<float*>(malloc(N * sizeof(float)));
    float* neckWall = static_cast<float*>(calloc(N, sizeof(float)));
    CHECK(probBase && probCut && rimCut && neckWall, "Stage-3 neck test alloc failed");

    for (int32_t y = 0; y < S; ++y) {
        for (int32_t x = 0; x < S; ++x) {
            const float dA = static_cast<float>((x - 136) * (x - 136) + (y - 136) * (y - 136));
            const float dB = static_cast<float>((x - 248) * (x - 248) + (y - 248) * (y - 248));
            const float dN = static_cast<float>((x - 192) * (x - 192) + (y - 192) * (y - 192));
            const bool inUnion = (dA <= 80.0f * 80.0f) || (dB <= 80.0f * 80.0f) || (dN <= 16.0f * 16.0f);
            const size_t i = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
            probBase[i] = inUnion ? 0.92f : 0.02f;
            probCut[i] = probBase[i];
            rimCut[i] = inUnion ? 0.70f : 0.02f;
            // 45-degree semantic neck wall along x + y in [383..385] across the neck region
            const int32_t diag = x + y;
            if (diag >= 383 && diag <= 385 && x >= 150 && x <= 234 && y >= 150 && y <= 234) {
                neckWall[i] = 0.90f;
            }
        }
    }
    // Inject spurious high neckWall right next to tap (136, 136) within r <= 3px to verify tap protection!
    neckWall[137 * S + 137] = 0.95f;
    neckWall[136 * S + 138] = 0.95f;

    // Baseline without probNeckWall: broken white neck leaks into Bubble B.
    BubbleMaskBoundsC bndBase{};
    CHECK(extractTightBubbleBoundsWithBarrierClipped(
              probBase, nullptr, pairImg.rgba, pairImg.stride, S, 0u, 2u,
              136.0f, 136.0f, 0.45f, 4, 1u, 0, 0, S, S, probBase, nullptr, &bndBase) == BUBBLE_STATUS_OK,
          "Stage-3 baseline failed");
    CHECK(probBase[248 * S + 248] >= 0.85f,
          "Baseline without probNeckWall should leak through open white neck into Bubble B (got %.3f)",
          probBase[248 * S + 248]);

    // With probNeckWall via extractTightBubbleBoundsWithBarrierV4: 0px leak into Bubble B!
    BubbleMaskBoundsC bndCut{};
    CHECK(extractTightBubbleBoundsWithBarrierV4(
              probCut, rimCut, neckWall, pairImg.rgba, pairImg.stride, S, 0u, 2u,
              136.0f, 136.0f, 0.45f, 4, 1u, 0, 0, S, S, probCut, rimCut, &bndCut) == BUBBLE_STATUS_OK,
          "Stage-3 V4 with probNeckWall failed");

    // 1. Tapped Bubble A center and r<=3px tap-protected pixels remain strong foreground!
    CHECK(probCut[136 * S + 136] >= 0.90f && probCut[137 * S + 137] >= 0.90f && probCut[136 * S + 138] >= 0.90f,
          "Tap r<=3px protection failed (c=%.3f d1=%.3f d2=%.3f)",
          probCut[136 * S + 136], probCut[137 * S + 137], probCut[136 * S + 138]);
    // 2. Neck wall pixel attenuated by (1 - 0.90) -> <= 0.10
    CHECK(probCut[192 * S + 192] <= 0.10f,
          "Neck wall pixel must be attenuated (got %.3f)", probCut[192 * S + 192]);
    // 3. Entire Bubble B interior strictly 0.0f (zero leak!) and tight bounds stay on Bubble A!
    int32_t leakPixels = 0;
    for (int32_t y = 210; y < 320; ++y) {
        for (int32_t x = 210; x < 320; ++x) {
            if (probCut[y * S + x] > 0.0f) ++leakPixels;
        }
    }
    CHECK(leakPixels == 0 && bndCut.maxX <= 228 && bndCut.maxY <= 228,
          "Stage-3 probNeckWall must yield 0px leak into Bubble B (leakPixels=%d maxX=%d maxY=%d)",
          leakPixels, bndCut.maxX, bndCut.maxY);

    free(probBase);
    free(probCut);
    free(rimCut);
    free(neckWall);
    return true;
}

// 53. (v4.5.0 Wave v4-2AF P1) Extreme finite (1e20f, -1e20f, 3.4e38f) and NaN/Inf tap coords:
//     zero float-cast-overflow UB, zero +Inf distance overflow, valid finite & 0-LSB deterministic outputs.
static bool testV450ExtremeTapCoordsZeroUbAndDeterminism() {
    // Part A: bubbleBuildMicroUNetInputRgbaV4 (S=256 and S=384, inChannels=5)
    static const int32_t kInputSizes[2] = {256, 384};
    for (int si = 0; si < 2; ++si) {
        const int32_t S = kInputSizes[si];
        const size_t N = static_cast<size_t>(S) * static_cast<size_t>(S);
        const size_t totalF = 5u * N;
        TestImage img;
        CHECK(img.init(S, S, 235), "extreme tap img init S=%d failed", S);
        img.ellipse(S / 2, S / 2, S / 4, S / 5, 14, 0);
        img.ellipse(S / 2, S / 2, S / 4 - 4, S / 5 - 4, 250, 0);
        img.drawText(S / 2, S / 2, 3, 3, 12, 16);

        float* refMaxMin = static_cast<float*>(malloc(totalF * sizeof(float)));
        float* refMinMax = static_cast<float*>(malloc(totalF * sizeof(float)));
        float* refCenter = static_cast<float*>(malloc(totalF * sizeof(float)));
        float* cur = static_cast<float*>(malloc(totalF * sizeof(float)));
        CHECK(refMaxMin && refMinMax && refCenter && cur, "extreme tap input alloc failed");

        const float maxC = static_cast<float>(S - 1);
        const float halfC = 0.5f * static_cast<float>(S);
        CHECK(bubbleBuildMicroUNetInputRgbaV4(img.rgba, img.stride, S, 5, maxC, 0.0f, 0u, refMaxMin) == BUBBLE_STATUS_OK,
              "S=%d refMaxMin failed", S);
        CHECK(bubbleBuildMicroUNetInputRgbaV4(img.rgba, img.stride, S, 5, 0.0f, maxC, 0u, refMinMax) == BUBBLE_STATUS_OK,
              "S=%d refMinMax failed", S);
        CHECK(bubbleBuildMicroUNetInputRgbaV4(img.rgba, img.stride, S, 5, halfC, halfC, 0u, refCenter) == BUBBLE_STATUS_OK,
              "S=%d refCenter failed", S);

        struct TapCase {
            const char* label;
            float tx;
            float ty;
            const float* expected;
        };
        const TapCase cases[] = {
            {"+1e20/-1e20", 1.0e20f, -1.0e20f, refMaxMin},
            {"-1e20/+1e20", -1.0e20f, 1.0e20f, refMinMax},
            {"+3.4e38/-3.4e38", 3.4e38f, -3.4e38f, refMaxMin},
            {"NaN/NaN", static_cast<float>(NAN), static_cast<float>(NAN), refCenter},
            {"NaN/finite", static_cast<float>(NAN), 64.0f, refCenter},
            {"+Inf/-Inf", static_cast<float>(INFINITY), -static_cast<float>(INFINITY), refCenter},
            {"-Inf/finite", -static_cast<float>(INFINITY), 64.0f, refCenter},
        };
        for (size_t ci = 0u; ci < sizeof(cases) / sizeof(cases[0]); ++ci) {
            CHECK(bubbleBuildMicroUNetInputRgbaV4(
                      img.rgba, img.stride, S, 5, cases[ci].tx, cases[ci].ty, 0u, cur) == BUBBLE_STATUS_OK,
                  "S=%d input V4 %s failed", S, cases[ci].label);
            for (size_t i = 0u; i < totalF; ++i) {
                CHECK(isfinite(cur[i]), "S=%d input V4 %s non-finite at [%zu]", S, cases[ci].label, i);
            }
            for (size_t i = 0u; i < N; ++i) {
                const float g = cur[4u * N + i];
                CHECK(g > 0.0f && g <= 1.0f, "S=%d input V4 %s ch4[%zu]=%f out of (0,1]", S, cases[ci].label, i, g);
            }
            CHECK(memcmp(cur, cases[ci].expected, totalF * sizeof(float)) == 0,
                  "S=%d input V4 %s must be 0-LSB identical to clamped/center reference", S, cases[ci].label);
        }

        free(refMaxMin);
        free(refMinMax);
        free(refCenter);
        free(cur);
    }

    // Part B: extractTightBubbleBoundsWithBarrierV4 (with probOwnRim + probNeckWall + clipped valid rect)
    {
        const int32_t S = 256;
        const size_t N = static_cast<size_t>(S) * static_cast<size_t>(S);
        const int32_t vx0 = 16, vy0 = 20, vx1 = 240, vy1 = 236;
        TestImage guide;
        CHECK(guide.init(S, S, 180), "stage3 extreme guide init failed");
        // Bubble 1 near top-right corner of valid rect (around (212, 48), touching (239, 20))
        guide.ellipse(212, 48, 34, 34, 12, 0);
        guide.ellipse(212, 48, 30, 30, 250, 0);
        // Bubble 2 at center of valid rect (128, 128)
        guide.ellipse(128, 128, 42, 36, 12, 0);
        guide.ellipse(128, 128, 38, 32, 250, 0);

        float* probSrc = static_cast<float*>(malloc(N * sizeof(float)));
        float* rimSrc = static_cast<float*>(malloc(N * sizeof(float)));
        float* neckSrc = static_cast<float*>(calloc(N, sizeof(float)));
        float* outProbRef = static_cast<float*>(malloc(N * sizeof(float)));
        float* outRimRef = static_cast<float*>(malloc(N * sizeof(float)));
        float* outProbCur = static_cast<float*>(malloc(N * sizeof(float)));
        float* outRimCur = static_cast<float*>(malloc(N * sizeof(float)));
        CHECK(probSrc && rimSrc && neckSrc && outProbRef && outRimRef && outProbCur && outRimCur,
              "stage3 extreme alloc failed");

        for (int32_t y = 0; y < S; ++y) {
            for (int32_t x = 0; x < S; ++x) {
                const float d1 = static_cast<float>((x - 212) * (x - 212) + (y - 48) * (y - 48));
                const float d2x = (static_cast<float>(x) - 128.0f) / 42.0f;
                const float d2y = (static_cast<float>(y) - 128.0f) / 36.0f;
                const bool inB = (d1 <= 34.0f * 34.0f) || ((d2x * d2x + d2y * d2y) <= 1.0f);
                const size_t i = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
                probSrc[i] = inB ? 0.94f : 0.02f;
                rimSrc[i] = inB ? 0.72f : 0.02f;
                // Place a neckWall patch right around (239, 20) & (128, 128) to exercise r<=3px distance math
                if ((x >= 234 && y <= 26) || (x >= 125 && x <= 131 && y >= 125 && y <= 131)) {
                    neckSrc[i] = 0.85f;
                }
            }
        }

        // Reference for clamped corner (vx1-1=239, vy0=20)
        BubbleMaskBoundsC bRefCorner{};
        const BubbleStatusC stRefCorner = extractTightBubbleBoundsWithBarrierV4(
            probSrc, rimSrc, neckSrc, guide.rgba, guide.stride, S, 0u, 2u,
            static_cast<float>(vx1 - 1), static_cast<float>(vy0),
            0.45f, 3, 1u, vx0, vy0, vx1, vy1, outProbRef, outRimRef, &bRefCorner);
        CHECK(stRefCorner == BUBBLE_STATUS_OK && bRefCorner.area > 0,
              "stage3 ref corner failed: st=%d area=%d", stRefCorner, bRefCorner.area);

        const float extremePairs[2][2] = {
            {1.0e20f, -1.0e20f},
            {3.4e38f, -3.4e38f},
        };
        for (int pi = 0; pi < 2; ++pi) {
            BubbleMaskBoundsC bCur{};
            const BubbleStatusC stCur = extractTightBubbleBoundsWithBarrierV4(
                probSrc, rimSrc, neckSrc, guide.rgba, guide.stride, S, 0u, 2u,
                extremePairs[pi][0], extremePairs[pi][1],
                0.45f, 3, 1u, vx0, vy0, vx1, vy1, outProbCur, outRimCur, &bCur);
            CHECK(stCur == stRefCorner, "stage3 extreme[%d] status mismatch: %d vs %d", pi, stCur, stRefCorner);
            CHECK(memcmp(&bCur, &bRefCorner, sizeof(bCur)) == 0, "stage3 extreme[%d] bounds mismatch", pi);
            CHECK(memcmp(outProbCur, outProbRef, N * sizeof(float)) == 0,
                  "stage3 extreme[%d] outProb must be 0-LSB identical to clamped corner", pi);
            CHECK(memcmp(outRimCur, outRimRef, N * sizeof(float)) == 0,
                  "stage3 extreme[%d] outRim must be 0-LSB identical to clamped corner", pi);
            for (size_t i = 0u; i < N; ++i) {
                CHECK(isfinite(outProbCur[i]) && outProbCur[i] >= 0.0f && outProbCur[i] <= 1.0f,
                      "stage3 extreme[%d] outProb[%zu] invalid", pi, i);
            }
        }

        // Reference for non-finite NaN / Inf fallback -> center of valid rect (128, 128)
        BubbleMaskBoundsC bRefCenter{};
        const BubbleStatusC stRefCenter = extractTightBubbleBoundsWithBarrierV4(
            probSrc, rimSrc, neckSrc, guide.rgba, guide.stride, S, 0u, 2u,
            0.5f * static_cast<float>(vx0 + vx1), 0.5f * static_cast<float>(vy0 + vy1),
            0.45f, 3, 1u, vx0, vy0, vx1, vy1, outProbRef, outRimRef, &bRefCenter);
        CHECK(stRefCenter == BUBBLE_STATUS_OK && bRefCenter.area > 0,
              "stage3 ref center failed: st=%d area=%d", stRefCenter, bRefCenter.area);

        const float nonFinitePairs[3][2] = {
            {static_cast<float>(NAN), static_cast<float>(NAN)},
            {static_cast<float>(INFINITY), -static_cast<float>(INFINITY)},
            {-static_cast<float>(INFINITY), static_cast<float>(NAN)},
        };
        for (int pi = 0; pi < 3; ++pi) {
            BubbleMaskBoundsC bCur{};
            const BubbleStatusC stCur = extractTightBubbleBoundsWithBarrierV4(
                probSrc, rimSrc, neckSrc, guide.rgba, guide.stride, S, 0u, 2u,
                nonFinitePairs[pi][0], nonFinitePairs[pi][1],
                0.45f, 3, 1u, vx0, vy0, vx1, vy1, outProbCur, outRimCur, &bCur);
            CHECK(stCur == stRefCenter, "stage3 nonFinite[%d] status mismatch: %d vs %d", pi, stCur, stRefCenter);
            CHECK(memcmp(&bCur, &bRefCenter, sizeof(bCur)) == 0, "stage3 nonFinite[%d] bounds mismatch", pi);
            CHECK(memcmp(outProbCur, outProbRef, N * sizeof(float)) == 0,
                  "stage3 nonFinite[%d] outProb must be 0-LSB identical to center fallback", pi);
            CHECK(memcmp(outRimCur, outRimRef, N * sizeof(float)) == 0,
                  "stage3 nonFinite[%d] outRim must be 0-LSB identical to center fallback", pi);
        }

        // Also test opposite extreme (-1e20f, +1e20f) where no bubble sits -> cleanly NOT_FOUND / finite without UB
        BubbleMaskBoundsC bOpp{};
        const BubbleStatusC stOpp = extractTightBubbleBoundsWithBarrierV4(
            probSrc, rimSrc, neckSrc, guide.rgba, guide.stride, S, 0u, 2u,
            -1.0e20f, 1.0e20f,
            0.45f, 3, 1u, vx0, vy0, vx1, vy1, outProbCur, outRimCur, &bOpp);
        CHECK(stOpp == BUBBLE_STATUS_OK || stOpp == BUBBLE_STATUS_NOT_FOUND,
              "stage3 (-1e20,+1e20) unexpected status=%d", stOpp);

        free(probSrc);
        free(rimSrc);
        free(neckSrc);
        free(outProbRef);
        free(outRimRef);
        free(outProbCur);
        free(outRimCur);
    }

    // Part C: predictClassicBubbleMask256Clipped
    {
        const int32_t S = 256;
        const size_t N = static_cast<size_t>(S) * static_cast<size_t>(S);
        const int32_t vx0 = 16, vy0 = 20, vx1 = 240, vy1 = 236;
        TestImage img;
        CHECK(img.init(S, S, 180), "classic extreme img init failed");
        img.ellipse(128, 128, 52, 44, 12, 0);
        img.ellipse(128, 128, 48, 40, 250, 0);
        img.drawText(128, 128, 3, 2, 10, 14);

        float* refMaxMin = static_cast<float*>(malloc(N * sizeof(float)));
        float* refMinMax = static_cast<float*>(malloc(N * sizeof(float)));
        float* refCenter = static_cast<float*>(malloc(N * sizeof(float)));
        float* cur = static_cast<float*>(malloc(N * sizeof(float)));
        CHECK(refMaxMin && refMinMax && refCenter && cur, "classic extreme alloc failed");

        CHECK(predictClassicBubbleMask256Clipped(
                  img.rgba, img.stride, static_cast<float>(vx1 - 1), static_cast<float>(vy0),
                  0u, vx0, vy0, vx1, vy1, refMaxMin, nullptr, nullptr) == BUBBLE_STATUS_OK,
              "classic refMaxMin failed");
        CHECK(predictClassicBubbleMask256Clipped(
                  img.rgba, img.stride, static_cast<float>(vx0), static_cast<float>(vy1 - 1),
                  0u, vx0, vy0, vx1, vy1, refMinMax, nullptr, nullptr) == BUBBLE_STATUS_OK,
              "classic refMinMax failed");
        CHECK(predictClassicBubbleMask256Clipped(
                  img.rgba, img.stride, 0.5f * static_cast<float>(vx0 + vx1), 0.5f * static_cast<float>(vy0 + vy1),
                  0u, vx0, vy0, vx1, vy1, refCenter, nullptr, nullptr) == BUBBLE_STATUS_OK,
              "classic refCenter failed");

        struct ClassicCase {
            const char* label;
            float tx;
            float ty;
            const float* expected;
        };
        const ClassicCase cases[] = {
            {"+1e20/-1e20", 1.0e20f, -1.0e20f, refMaxMin},
            {"-1e20/+1e20", -1.0e20f, 1.0e20f, refMinMax},
            {"+3.4e38/-3.4e38", 3.4e38f, -3.4e38f, refMaxMin},
            {"NaN/NaN", static_cast<float>(NAN), static_cast<float>(NAN), refCenter},
            {"+Inf/-Inf", static_cast<float>(INFINITY), -static_cast<float>(INFINITY), refCenter},
            {"NaN/finite", static_cast<float>(NAN), 100.0f, refCenter},
        };
        for (size_t ci = 0u; ci < sizeof(cases) / sizeof(cases[0]); ++ci) {
            CHECK(predictClassicBubbleMask256Clipped(
                      img.rgba, img.stride, cases[ci].tx, cases[ci].ty,
                      0u, vx0, vy0, vx1, vy1, cur, nullptr, nullptr) == BUBBLE_STATUS_OK,
                  "classic %s failed", cases[ci].label);
            for (int32_t y = 0; y < S; ++y) {
                for (int32_t x = 0; x < S; ++x) {
                    const float v = cur[static_cast<size_t>(y) * S + static_cast<size_t>(x)];
                    CHECK(isfinite(v) && v >= 0.0f && v <= 1.0f,
                          "classic %s invalid prob[%d,%d]=%f", cases[ci].label, x, y, v);
                    if (x < vx0 || x >= vx1 || y < vy0 || y >= vy1) {
                        CHECK(v == 0.0f, "classic %s leaked outside valid rect at (%d,%d)", cases[ci].label, x, y);
                    }
                }
            }
            CHECK(memcmp(cur, cases[ci].expected, N * sizeof(float)) == 0,
                  "classic %s must be 0-LSB identical to clamped/center reference", cases[ci].label);
        }

        free(refMaxMin);
        free(refMinMax);
        free(refCenter);
        free(cur);
    }
    return true;
}

// 54. (v4.5.0 Wave v4-2AF P2) Non-grayscale color pixels ch4 fixed-point luma ((54*R+183*G+19*B+128)>>8) 0-LSB parity
static bool testV450Ch4ColorFixedPointLumaZeroLsbParity() {
    const int32_t S = 256;
    const size_t N = static_cast<size_t>(S) * static_cast<size_t>(S);

    // Part A: Lightly-tinted near-B&W paper (P95(cMag) < 28) takes the 0-LSB fixed-point luma fast path
    // while exercising >10,000 pixels where integer ((54*R+183*G+19*B+128)>>8) differs from float BT.709.
    TestImage warmPaperImg;
    CHECK(warmPaperImg.init(S, S, 240, 12), "warmPaperImg init failed");
    for (int32_t y = 0; y < S; ++y) {
        for (int32_t x = 0; x < S; ++x) {
            uint8_t r = 244u, g = 242u, b = 238u, a = 255u;
            if (x >= 32 && x < 224 && y >= 32 && y < 224) {
                // (214, 202, 188): cMag=26 (< 28), fixed-point luma=203 vs float round=204 (and inv: 52 vs 51).
                r = 214u;
                g = 202u;
                b = 188u;
            }
            warmPaperImg.setPixel(x, y, r, g, b, a);
        }
    }

    // Part B: High-chroma color tiles (P95(cMag) >= 28) activate the Color Page Chroma Barrier.
    TestImage colorImg;
    CHECK(colorImg.init(S, S, 240, 12), "colorImg init failed");

    for (int32_t y = 0; y < S; ++y) {
        for (int32_t x = 0; x < S; ++x) {
            uint8_t r = 245u, g = 234u, b = 195u, a = 255u;
            if (x >= 40 && x < 110 && y >= 40 && y < 216) {
                r = 200u;
                g = 0u;
                b = 0u;
            } else if (x >= 110 && x < 180 && y >= 40 && y < 128) {
                r = static_cast<uint8_t>((x * 7 + y * 3) & 255);
                g = static_cast<uint8_t>((x * 5 + y * 11) & 255);
                b = static_cast<uint8_t>((x * 13 + y * 2) & 255);
            } else if (x >= 180 && x < 236 && y >= 128 && y < 220) {
                a = 180u;
                r = 160u;
                g = 20u;
                b = 10u;
            }
            colorImg.setPixel(x, y, r, g, b, a);
        }
    }

    float* in5 = static_cast<float*>(malloc(5u * N * sizeof(float)));
    uint8_t* lumaFixed = static_cast<uint8_t*>(malloc(N));
    uint8_t* lumaFloat = static_cast<uint8_t*>(malloc(N));
    uint8_t* dilBuf = static_cast<uint8_t*>(malloc(N));
    uint8_t* closedBuf = static_cast<uint8_t*>(malloc(N));
    float* ch4Fixed = static_cast<float*>(malloc(N * sizeof(float)));
    float* ch4Float = static_cast<float*>(malloc(N * sizeof(float)));
    CHECK(in5 && lumaFixed && lumaFloat && dilBuf && closedBuf && ch4Fixed && ch4Float,
          "ch4 color parity alloc failed");

    auto computeLumas = [&](const TestImage& src, uint8_t inv) -> int32_t {
        int32_t diffPixels = 0;
        for (int32_t y = 0; y < S; ++y) {
            const uint8_t* row = src.rgba + static_cast<size_t>(y) * static_cast<size_t>(src.stride);
            for (int32_t x = 0; x < S; ++x) {
                const uint8_t* px = row + static_cast<size_t>(x) * 4u;
                const uint8_t a = px[3];
                int32_t r = 255, g = 255, b = 255;
                if (a == 255u) {
                    r = px[0];
                    g = px[1];
                    b = px[2];
                } else if (a > 0u) {
                    const int32_t invA = 255 - static_cast<int32_t>(a);
                    r = (static_cast<int32_t>(px[0]) + invA) < 255 ? (static_cast<int32_t>(px[0]) + invA) : 255;
                    g = (static_cast<int32_t>(px[1]) + invA) < 255 ? (static_cast<int32_t>(px[1]) + invA) : 255;
                    b = (static_cast<int32_t>(px[2]) + invA) < 255 ? (static_cast<int32_t>(px[2]) + invA) : 255;
                }
                if (inv) {
                    r = 255 - r;
                    g = 255 - g;
                    b = 255 - b;
                }
                const size_t idx = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
                const uint8_t lf = static_cast<uint8_t>((54 * r + 183 * g + 19 * b + 128) >> 8);
                const float l709 = 0.2126f * static_cast<float>(r) +
                                   0.7152f * static_cast<float>(g) +
                                   0.0722f * static_cast<float>(b);
                const uint8_t lfl = static_cast<uint8_t>(floorf(l709 + 0.5f));
                lumaFixed[idx] = lf;
                lumaFloat[idx] = lfl;
                if (lf != lfl) ++diffPixels;
            }
        }
        return diffPixels;
    };

    for (uint8_t inv = 0u; inv <= 1u; ++inv) {
        // Part A: P95(cMag) < 28 must stay 0-LSB identical to fixed-point luma ch4.
        const int32_t warmDiff = computeLumas(warmPaperImg, inv);
        CHECK(warmDiff > 10000, "inv=%u expected >10000 1-LSB warm paper pixels, got %d", inv, warmDiff);
        CHECK(bubbleBuildMicroUNetInputRgbaV4(
                  warmPaperImg.rgba, warmPaperImg.stride, S, 5, 128.0f, 128.0f, inv, in5) == BUBBLE_STATUS_OK,
              "inv=%u warmPaperImg bubbleBuildMicroUNetInputRgbaV4 failed", inv);
        bubbleComputeCornerSafeGeodesicCh4(lumaFixed, dilBuf, closedBuf, ch4Fixed, static_cast<uint32_t>(S), 128, 128);
        bubbleComputeCornerSafeGeodesicCh4(lumaFloat, dilBuf, closedBuf, ch4Float, static_cast<uint32_t>(S), 128, 128);

        CHECK(memcmp(in5 + 4u * N, ch4Fixed, N * sizeof(float)) == 0,
              "inv=%u P95(cMag)<28 ch4 must be 0-LSB identical to fixed-point ((54*R+183*G+19*B+128)>>8)",
              inv);
        CHECK(memcmp(ch4Fixed, ch4Float, N * sizeof(float)) != 0,
              "inv=%u warm paper test image must measurably diverge between fixed-point and float BT.709 ch4",
              inv);

        // Part B: High-chroma P95(cMag) >= 28 activates chroma barrier (strictly attenuates ch4 across color walls).
        const int32_t colorDiff = computeLumas(colorImg, inv);
        CHECK(colorDiff > 10000, "inv=%u expected >10000 1-LSB color pixels, got %d", inv, colorDiff);
        CHECK(bubbleBuildMicroUNetInputRgbaV4(
                  colorImg.rgba, colorImg.stride, S, 5, 128.0f, 128.0f, inv, in5) == BUBBLE_STATUS_OK,
              "inv=%u colorImg bubbleBuildMicroUNetInputRgbaV4 failed", inv);
        bubbleComputeCornerSafeGeodesicCh4(lumaFixed, dilBuf, closedBuf, ch4Fixed, static_cast<uint32_t>(S), 128, 128);

        const float* ch4Color = in5 + 4u * N;
        CHECK(ch4Color[128u * static_cast<size_t>(S) + 128u] == 1.0f,
              "inv=%u colorImg seed ch4 must equal 1.0f", inv);
        int32_t strictlyLowerPx = 0;
        for (size_t i = 0u; i < N; ++i) {
            CHECK(isfinite(ch4Color[i]) && ch4Color[i] > 0.0f && ch4Color[i] <= 1.0f,
                  "inv=%u colorImg ch4[%zu] out of (0,1]: %f", inv, i, ch4Color[i]);
            CHECK(ch4Color[i] <= ch4Fixed[i] + 1e-6f,
                  "inv=%u chroma barrier must never weaken geodesic barrier (idx=%zu: %.6f > %.6f)",
                  inv, i, ch4Color[i], ch4Fixed[i]);
            if (ch4Color[i] + 1e-3f < ch4Fixed[i]) ++strictlyLowerPx;
        }
        CHECK(strictlyLowerPx > 1000,
              "inv=%u high-chroma colorImg must activate chroma barrier (>1000 attenuated px), got %d",
              inv, strictlyLowerPx);
    }

    free(in5);
    free(lumaFixed);
    free(lumaFloat);
    free(dilBuf);
    free(closedBuf);
    free(ch4Fixed);
    free(ch4Float);
    return true;
}

// Helper: exact Euclidean overhang distance from every dark cutout pixel (alpha >= 64 && luma < 142)
// outside gtWhite[] to the nearest gtWhite[] boundary pixel.
static float computeMaxDarkOverhangPx(
    const TestImage& guide,
    const TestImage& fgOut,
    const uint8_t* gtWhite,
    int32_t S) {
    // Collect boundary pixels of gtWhite for fast exact Euclidean distance queries.
    int32_t* bndX = static_cast<int32_t*>(malloc(static_cast<size_t>(S) * static_cast<size_t>(S) * sizeof(int32_t)));
    int32_t* bndY = static_cast<int32_t*>(malloc(static_cast<size_t>(S) * static_cast<size_t>(S) * sizeof(int32_t)));
    if (!bndX || !bndY) {
        free(bndX);
        free(bndY);
        return 9999.0f;
    }
    int32_t bndCount = 0;
    for (int32_t y = 0; y < S; ++y) {
        for (int32_t x = 0; x < S; ++x) {
            const int32_t i = y * S + x;
            if (!gtWhite[i]) continue;
            const bool isBnd =
                (x == 0 || x == S - 1 || y == 0 || y == S - 1) ||
                (!gtWhite[i - 1] || !gtWhite[i + 1] || !gtWhite[i - S] || !gtWhite[i + S]);
            if (isBnd) {
                bndX[bndCount] = x;
                bndY[bndCount] = y;
                ++bndCount;
            }
        }
    }
    float maxOverhang = 0.0f;
    for (int32_t y = 0; y < S; ++y) {
        const uint8_t* gRow = guide.rgba + static_cast<size_t>(y) * static_cast<size_t>(guide.stride);
        const uint8_t* fRow = fgOut.rgba + static_cast<size_t>(y) * static_cast<size_t>(fgOut.stride);
        for (int32_t x = 0; x < S; ++x) {
            if (gtWhite[y * S + x]) continue;
            const uint8_t alpha = fRow[x * 4 + 3];
            if (alpha < 64u) continue;
            const int32_t luma = (54 * static_cast<int32_t>(gRow[x * 4 + 0]) +
                                  183 * static_cast<int32_t>(gRow[x * 4 + 1]) +
                                  19 * static_cast<int32_t>(gRow[x * 4 + 2]) + 128) >> 8;
            if (luma >= 142) continue;
            int32_t bestD2 = 0x7FFFFFFF;
            for (int32_t k = 0; k < bndCount; ++k) {
                const int32_t dx = x - bndX[k];
                const int32_t dy = y - bndY[k];
                const int32_t d2 = dx * dx + dy * dy;
                if (d2 < bestD2) bestD2 = d2;
            }
            const float dist = sqrtf(static_cast<float>(bestD2));
            if (dist > maxOverhang) maxOverhang = dist;
        }
    }
    free(bndX);
    free(bndY);
    return maxOverhang;
}

// Helper: run full Stage-3 (extractTightBubbleBoundsWithBarrierV4) + HD GuidedFilter/B-1/Stage-4 cutout.
static BubbleStatusC runFullStage3And4Pipeline(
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

// 55. (v4.5.0 Wave 1 Gate 1) Gate-SmoothDarkOverhangVsSpikyRecall:
//     Verifies 16-sector cyclic wrap continuity, smooth anti-cases 1-3 (max_overhang_px <= 8.5px),
//     1px shojo thin-frame recall >= 0.90 (Architect #1), and spiky/sea-urchin recall >= 0.95 with 0 T-rail spill.
static bool testGateSmoothDarkOverhangVsSpikyRecall() {
    constexpr float kPiG = 3.14159265358979323846f;
    // 0. Verify sector16FromNormDelta 16-direction continuous cyclic wraparound (zero atan2f / zero jump).
    auto sector16Mirror = [](float nx, float ny) -> int32_t {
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
    };
    int32_t seenMask = 0;
    int32_t prevSec = -1;
    for (int32_t deg = 0; deg < 360; ++deg) {
        const float rad = (static_cast<float>(deg) + 0.37f) * (kPiG / 180.0f);
        const int32_t sec = sector16Mirror(cosf(rad), sinf(rad));
        CHECK(sec >= 0 && sec < 16, "sector16 out of bounds: %d at deg=%d", sec, deg);
        seenMask |= (1 << sec);
        if (prevSec >= 0) {
            CHECK(sec == prevSec || sec == ((prevSec + 1) & 15),
                  "sector16 non-contiguous jump: %d -> %d at deg=%d", prevSec, sec, deg);
        }
        prevSec = sec;
    }
    CHECK(seenMask == 0xFFFF, "sector16 missed sectors: mask=0x%04x", seenMask);
    CHECK(sector16Mirror(cosf(0.01f), sinf(0.01f)) == ((prevSec + 1) & 15) ||
              sector16Mirror(cosf(0.01f), sinf(0.01f)) == prevSec,
          "sector16 failed cyclic wrap from 359deg -> 0deg");

    const int32_t S = 384;
    const size_t N = static_cast<size_t>(S) * static_cast<size_t>(S);
    float* probIn = static_cast<float*>(malloc(N * sizeof(float)));
    float* rimIn = static_cast<float*>(malloc(N * sizeof(float)));
    float* probOut = static_cast<float*>(malloc(N * sizeof(float)));
    float* rimOut = static_cast<float*>(malloc(N * sizeof(float)));
    uint8_t* gtWhite = static_cast<uint8_t*>(malloc(N));
    CHECK(probIn && rimIn && probOut && rimOut && gtWhite, "Gate 1 alloc failed");

    // --- Anti-case 1: Smooth oval tangent top & bottom to 5px thick horizontal black panel lines ---
    float overhang1 = 999.0f;
    {
        TestImage guide, fgOut;
        CHECK(guide.init(S, S, 242), "anti1 init failed");
        guide.ellipse(192, 192, 92, 76, 12, 0);
        guide.ellipse(192, 192, 89, 73, 252, 0);
        guide.drawText(192, 192, 3, 4, 10, 14, 14, 7, 7);
        // 5px thick horizontal black panel borders tangent to oval top (y=116) & bottom (y=268)
        guide.fillRect(20, 112, 344, 5, 10);
        guide.fillRect(20, 268, 344, 5, 10);

        memset(gtWhite, 0, N);
        for (int32_t y = 0; y < S; ++y) {
            for (int32_t x = 0; x < S; ++x) {
                const float dxIn = static_cast<float>(x - 192) / 89.0f;
                const float dyIn = static_cast<float>(y - 192) / 73.0f;
                const float dxOut = static_cast<float>(x - 192) / 92.0f;
                const float dyOut = static_cast<float>(y - 192) / 76.0f;
                const float dxSpill = static_cast<float>(x - 192) / 117.0f;
                const float dySpill = static_cast<float>(y - 192) / 101.0f;
                const size_t i = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
                if (dxIn * dxIn + dyIn * dyIn <= 1.0f) gtWhite[i] = 1u;
                const bool inOval = (dxOut * dxOut + dyOut * dyOut <= 1.0f);
                const bool inSpill25 = (dxSpill * dxSpill + dySpill * dySpill <= 1.0f) ||
                                       (((y >= 110 && y <= 119) || (y >= 266 && y <= 275)) && x >= 75 && x <= 309);
                if (inOval) {
                    probIn[i] = 0.94f;
                    rimIn[i] = (dxIn * dxIn + dyIn * dyIn >= 0.85f) ? 0.70f : 0.12f;
                } else if (inSpill25) {
                    probIn[i] = 0.82f;
                    rimIn[i] = 0.60f;
                } else {
                    probIn[i] = 0.02f;
                    rimIn[i] = 0.02f;
                }
            }
        }
        BubbleMaskBoundsC bnd{};
        CHECK(runFullStage3And4Pipeline(guide, probIn, rimIn, nullptr, S, 192.0f, 192.0f,
                                        probOut, rimOut, &bnd, &fgOut) == BUBBLE_STATUS_OK,
              "Gate 1 anti1 pipeline failed");
        overhang1 = computeMaxDarkOverhangPx(guide, fgOut, gtWhite, S);
        CHECK(overhang1 <= 8.5f, "Gate 1 anti1 (tangent 5px panel lines) max_overhang_px=%.2f > 8.5", overhang1);
        CHECK(fgOut.rgba[192 * fgOut.stride + 192 * 4 + 3] == 255u, "Gate 1 anti1 center must stay opaque");
    }

    // --- Anti-case 2: Smooth oval tightly abutting a huge solid black schoolbag/hair mass ---
    float overhang2 = 999.0f;
    {
        TestImage guide, fgOut;
        CHECK(guide.init(S, S, 238), "anti2 init failed");
        guide.fillRect(230, 96, 116, 196, 10);  // Huge solid black schoolbag / hair block
        guide.ellipse(156, 192, 78, 88, 12, 0);
        guide.ellipse(156, 192, 75, 85, 252, 0);
        guide.drawText(156, 192, 3, 4, 10, 14, 14, 7, 7);

        memset(gtWhite, 0, N);
        for (int32_t y = 0; y < S; ++y) {
            for (int32_t x = 0; x < S; ++x) {
                const float dxIn = static_cast<float>(x - 156) / 75.0f;
                const float dyIn = static_cast<float>(y - 192) / 85.0f;
                const float dxOut = static_cast<float>(x - 156) / 78.0f;
                const float dyOut = static_cast<float>(y - 192) / 88.0f;
                const float dxSpill = static_cast<float>(x - 156) / 103.0f;
                const float dySpill = static_cast<float>(y - 192) / 113.0f;
                const size_t i = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
                if (dxIn * dxIn + dyIn * dyIn <= 1.0f) gtWhite[i] = 1u;
                const bool inOval = (dxOut * dxOut + dyOut * dyOut <= 1.0f);
                const bool inSpill25 = (dxSpill * dxSpill + dySpill * dySpill <= 1.0f);
                if (inOval) {
                    probIn[i] = 0.94f;
                    rimIn[i] = (dxIn * dxIn + dyIn * dyIn >= 0.85f) ? 0.70f : 0.12f;
                } else if (inSpill25) {
                    probIn[i] = 0.82f;
                    rimIn[i] = 0.60f;
                } else {
                    probIn[i] = 0.02f;
                    rimIn[i] = 0.02f;
                }
            }
        }
        BubbleMaskBoundsC bnd{};
        CHECK(runFullStage3And4Pipeline(guide, probIn, rimIn, nullptr, S, 156.0f, 192.0f,
                                        probOut, rimOut, &bnd, &fgOut) == BUBBLE_STATUS_OK,
              "Gate 1 anti2 pipeline failed");
        overhang2 = computeMaxDarkOverhangPx(guide, fgOut, gtWhite, S);
        CHECK(overhang2 <= 8.5f, "Gate 1 anti2 (abutting black bag/hair) max_overhang_px=%.2f > 8.5", overhang2);
    }

    // --- Anti-case 3: Smooth twin round bubble on pure black night sky with deterministic star dots (isBlackSurround==true) ---
    float overhang3 = 999.0f;
    {
        TestImage guide, fgOut;
        CHECK(guide.init(S, S, 10), "anti3 init failed");
        // Deterministic star dots in night sky (sparse so surround stays > 90% black -> isBlackSurround == true)
        uint32_t rng = 0x20261215u;
        for (int32_t sIdx = 0; sIdx < 90; ++sIdx) {
            rng = rng * 1664525u + 1013904223u;
            const int32_t sx = 8 + static_cast<int32_t>((rng >> 16) % 368u);
            rng = rng * 1664525u + 1013904223u;
            const int32_t sy = 8 + static_cast<int32_t>((rng >> 16) % 368u);
            guide.fillRect(sx, sy, 2, 2, 240);
        }
        // Smooth twin round white bubble (open white bridge connecting left & right lobes)
        guide.ellipse(144, 192, 76, 76, 10, 0);
        guide.ellipse(244, 192, 68, 68, 10, 0);
        guide.ellipse(144, 192, 72, 72, 252, 0);
        guide.ellipse(244, 192, 64, 64, 252, 0);
        guide.fillRect(184, 160, 28, 64, 252);
        guide.drawText(144, 192, 3, 4, 10, 8, 12, 6, 6);
        guide.drawText(244, 192, 3, 4, 10, 8, 12, 6, 6);

        // Verify pure-black surround ratio >= 45% in [6..21]px ring around bubble
        int32_t ringTot = 0, ringBlk = 0;
        memset(gtWhite, 0, N);
        for (int32_t y = 0; y < S; ++y) {
            const uint8_t* gRow = guide.rgba + static_cast<size_t>(y) * static_cast<size_t>(guide.stride);
            for (int32_t x = 0; x < S; ++x) {
                const float dL = hypotf(static_cast<float>(x - 144), static_cast<float>(y - 192));
                const float dR = hypotf(static_cast<float>(x - 244), static_cast<float>(y - 192));
                const bool inBridge = (x >= 184 && x < 212 && y >= 160 && y < 224);
                const size_t i = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
                const bool inGt = (dL <= 72.0f) || (dR <= 64.0f) || inBridge;
                if (inGt) gtWhite[i] = 1u;
                const float dExt = (dL - 76.0f < dR - 68.0f) ? (dL - 76.0f) : (dR - 68.0f);
                if (!inGt && dExt >= 6.0f && dExt <= 21.0f) {
                    ++ringTot;
                    if (gRow[x * 4] < 68u) ++ringBlk;
                }
                const bool inBubble = (dL <= 76.0f) || (dR <= 68.0f) || inBridge;
                const bool inSpill25 = (dL <= 101.0f) || (dR <= 93.0f);
                if (inBubble) {
                    probIn[i] = 0.94f;
                    rimIn[i] = (!inGt) ? 0.72f : 0.12f;
                } else if (inSpill25) {
                    probIn[i] = 0.82f;
                    rimIn[i] = 0.60f;
                } else {
                    probIn[i] = 0.02f;
                    rimIn[i] = 0.02f;
                }
            }
        }
        CHECK(ringTot >= 16 && ringBlk * 100 >= ringTot * 45,
              "Gate 1 anti3 must genuinely satisfy isBlackSurround (blk=%d / tot=%d)", ringBlk, ringTot);
        BubbleMaskBoundsC bnd{};
        CHECK(runFullStage3And4Pipeline(guide, probIn, rimIn, nullptr, S, 144.0f, 192.0f,
                                        probOut, rimOut, &bnd, &fgOut) == BUBBLE_STATUS_OK,
              "Gate 1 anti3 pipeline failed");
        CHECK(bnd.isDarkBubble == 0u, "Gate 1 anti3 white twin bubble on night sky must stay isDarkBubble==0");
        overhang3 = computeMaxDarkOverhangPx(guide, fgOut, gtWhite, S);
        CHECK(overhang3 <= 8.5f, "Gate 1 anti3 (night-sky smooth twin bubble) max_overhang_px=%.2f > 8.5", overhang3);
    }

    // --- Anti-case 4 (Architect #1): 1px ultra-thin black-line shojo round bubble on white page ---
    float thinFrameRecall = 0.0f;
    {
        TestImage guide, fgOut;
        CHECK(guide.init(S, S, 248), "anti4 init failed");
        int32_t frameTotal = 0;
        for (int32_t y = 0; y < S; ++y) {
            for (int32_t x = 0; x < S; ++x) {
                const float d = hypotf(static_cast<float>(x - 192), static_cast<float>(y - 192));
                const size_t i = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
                if (fabsf(d - 82.0f) <= 0.55f) {
                    guide.setPixel(x, y, 16u, 16u, 16u, 255u);
                    ++frameTotal;
                } else if (d < 81.45f) {
                    guide.setPixel(x, y, 252u, 252u, 252u, 255u);
                }
                if (d <= 83.5f) {
                    probIn[i] = 0.92f;
                    rimIn[i] = (fabsf(d - 82.0f) <= 2.5f) ? 0.72f : 0.10f;
                } else if (d <= 88.0f) {
                    probIn[i] = 0.25f;
                    rimIn[i] = 0.15f;
                } else {
                    probIn[i] = 0.02f;
                    rimIn[i] = 0.02f;
                }
            }
        }
        guide.drawText(192, 192, 3, 3, 12, 14, 14, 7, 7);
        BubbleMaskBoundsC bnd{};
        CHECK(runFullStage3And4Pipeline(guide, probIn, rimIn, nullptr, S, 192.0f, 192.0f,
                                        probOut, rimOut, &bnd, &fgOut) == BUBBLE_STATUS_OK,
              "Gate 1 anti4 pipeline failed");
        // Verify NOT misclassified as FRAMELESS_TEXT (rimOut on own 1px frame must stay > 0, capped <= 0.52f)
        float maxFrameRim = 0.0f;
        int32_t frameHit = 0;
        for (int32_t y = 0; y < S; ++y) {
            const uint8_t* fRow = fgOut.rgba + static_cast<size_t>(y) * static_cast<size_t>(fgOut.stride);
            for (int32_t x = 0; x < S; ++x) {
                const float d = hypotf(static_cast<float>(x - 192), static_cast<float>(y - 192));
                if (fabsf(d - 82.0f) <= 0.55f) {
                    const size_t i = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
                    if (rimOut[i] > maxFrameRim) maxFrameRim = rimOut[i];
                    if (fRow[x * 4 + 3] >= 128u) ++frameHit;
                }
            }
        }
        thinFrameRecall = (frameTotal > 0) ? (static_cast<float>(frameHit) / static_cast<float>(frameTotal)) : 0.0f;
        CHECK(maxFrameRim > 0.20f && maxFrameRim <= 0.5201f,
              "Gate 1 anti4 1px shojo bubble must classify SMOOTH_CONTOUR (not FRAMELESS_TEXT), maxFrameRim=%.3f",
              maxFrameRim);
        CHECK(thinFrameRecall >= 0.90f,
              "Gate 1 anti4 1px thin shojo frame recall=%.4f < 0.90 (%d/%d)",
              thinFrameRecall, frameHit, frameTotal);
    }

    // --- Positive Case 5a: Half-flat frame + left-arc jagged white-bg burst bubble (with right T-rail spill test) ---
    float jaggedSpikeRecall = 0.0f;
    int32_t flatRailSpillPx = 0;
    {
        TestImage guide, fgOut;
        CHECK(guide.init(S, S, 244), "pos5a init failed");
        uint8_t* gtSpikeDark = static_cast<uint8_t*>(calloc(N, 1u));
        CHECK(gtSpikeDark != nullptr, "pos5a gtSpikeDark alloc failed");

        const float cx = 204.0f;
        const float cy = 192.0f;
        const int32_t nTeeth = 9;  // 9 sharp jagged teeth across left arc [92deg..268deg]
        for (int32_t y = 0; y < S; ++y) {
            const float dy = static_cast<float>(y) - cy;
            for (int32_t x = 0; x < S; ++x) {
                const float dx = static_cast<float>(x) - cx;
                const size_t i = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
                bool inOuter = false;
                bool inWhite = false;
                bool isLeftSpikeTip = false;
                if (dx >= 0.0f) {
                    // Right half: clean smooth flat rectangular/rounded box [204..292] x [118..266]
                    inOuter = (dx <= 88.0f && fabsf(dy) <= 74.0f);
                    inWhite = (dx <= 85.0f && fabsf(dy) <= 71.0f);
                } else {
                    // Left half: jagged spiky arc with triangular sawtooth radius oscillating 62 -> 114px
                    float ang = atan2f(dy, dx);  // (-pi..-pi/2] U [pi/2..pi]
                    if (ang < 0.0f) ang += 2.0f * kPiG;  // [pi/2 .. 3*pi/2]
                    const float u = (ang - 0.5f * kPiG) / kPiG;  // [0..1] across left semicircle
                    const float phase = fmodf(u * static_cast<float>(nTeeth), 1.0f);
                    const float tri = 1.0f - 2.0f * fabsf(phase - 0.5f);  // 0 at valley, 1 at spike tip
                    const float rOuter = 60.0f + 54.0f * tri;
                    // Black outline thickens at sharp spike apexes so tips extend ~12px as thin black darts
                    const float rWhite = 56.0f + 42.0f * tri;
                    const float r = hypotf(dx, dy);
                    inOuter = (r <= rOuter);
                    inWhite = (r <= rWhite);
                    if (inOuter && !inWhite && r >= 82.0f) {
                        isLeftSpikeTip = true;
                    }
                }
                if (inWhite) {
                    guide.setPixel(x, y, 252u, 252u, 252u, 255u);
                } else if (inOuter) {
                    guide.setPixel(x, y, 12u, 12u, 12u, 255u);
                    if (isLeftSpikeTip) gtSpikeDark[i] = 1u;
                }
                // Right-side tangent 5px horizontal black T-junction panel rail along top of flat frame
                const bool inRightRail = (y >= 114 && y <= 118 && x >= 206 && x <= 364);
                if (inRightRail) {
                    guide.setPixel(x, y, 10u, 10u, 10u, 255u);
                }
                const bool inRailSpill = (y >= 112 && y <= 121 && x >= 292 && x <= 345);
                if (inOuter) {
                    probIn[i] = 0.92f;
                    rimIn[i] = (!inWhite) ? 0.78f : 0.14f;
                } else if (inRailSpill) {
                    probIn[i] = 0.82f;
                    rimIn[i] = 0.60f;
                } else {
                    probIn[i] = 0.02f;
                    rimIn[i] = 0.02f;
                }
            }
        }
        guide.drawText(224, 192, 3, 4, 10, 14, 14, 7, 7);

        BubbleMaskBoundsC bnd{};
        CHECK(runFullStage3And4Pipeline(guide, probIn, rimIn, nullptr, S, 224.0f, 192.0f,
                                        probOut, rimOut, &bnd, &fgOut) == BUBBLE_STATUS_OK,
              "Gate 1 pos5a pipeline failed");

        int32_t spikeTot = 0, spikeHit = 0;
        for (int32_t y = 0; y < S; ++y) {
            const uint8_t* fRow = fgOut.rgba + static_cast<size_t>(y) * static_cast<size_t>(fgOut.stride);
            for (int32_t x = 0; x < S; ++x) {
                const size_t i = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
                if (gtSpikeDark[i]) {
                    ++spikeTot;
                    if (fRow[x * 4 + 3] >= 128u) ++spikeHit;
                }
                // Check T-junction horizontal rail beyond 10px past right flat frame (x >= 302)
                if (x >= 302 && x <= 360 && y >= 114 && y <= 118 && fRow[x * 4 + 3] >= 64u) {
                    ++flatRailSpillPx;
                }
            }
        }
        jaggedSpikeRecall = (spikeTot > 0) ? (static_cast<float>(spikeHit) / static_cast<float>(spikeTot)) : 0.0f;
        free(gtSpikeDark);
        CHECK(spikeTot >= 100 && jaggedSpikeRecall >= 0.95f,
              "Gate 1 pos5a left-arc jagged spike recall=%.4f < 0.95 (%d/%d)",
              jaggedSpikeRecall, spikeHit, spikeTot);
        CHECK(flatRailSpillPx == 0,
              "Gate 1 pos5a smooth flat-frame right T-rail must have 0 spilled px, got %d", flatRailSpillPx);
    }

    // --- Positive Case 5b: 360-deg sea-urchin dense radiating fine-bristle bubble on black background ---
    float urchinRecall = 0.0f;
    {
        TestImage guide, fgOut;
        CHECK(guide.init(S, S, 10), "pos5b init failed");
        guide.ellipse(192, 192, 66, 76, 252, 0);
        guide.drawText(192, 192, 3, 4, 10, 14, 14, 7, 7);

        uint8_t* gtBristle = static_cast<uint8_t*>(calloc(N, 1u));
        uint8_t* bristleProbEnv = static_cast<uint8_t*>(calloc(N, 1u));
        CHECK(gtBristle && bristleProbEnv, "pos5b alloc failed");

        const int32_t nRays = 48;
        for (int32_t k = 0; k < nRays; ++k) {
            const float ang = static_cast<float>(k) * (2.0f * kPiG / static_cast<float>(nRays));
            const float ca = cosf(ang);
            const float sa = sinf(ang);
            const float rBase = 1.0f / hypotf(ca / 66.0f, sa / 76.0f);
            for (float dr = -2.0f; dr <= 32.0f; dr += 0.5f) {
                const float r = rBase + dr;
                const int32_t ix = static_cast<int32_t>(floorf(192.0f + ca * r + 0.5f));
                const int32_t iy = static_cast<int32_t>(floorf(192.0f + sa * r + 0.5f));
                for (int32_t dy = -1; dy <= 1; ++dy) {
                    for (int32_t dx = -1; dx <= 1; ++dx) {
                        if (abs(dx) + abs(dy) > 1) continue;
                        const int32_t px = ix + dx;
                        const int32_t py = iy + dy;
                        if (px >= 8 && px < S - 8 && py >= 8 && py < S - 8) {
                            guide.setPixel(px, py, 248u, 248u, 248u, 255u);
                            if (dr >= 8.0f && dr <= 30.0f) {
                                gtBristle[py * S + px] = 1u;
                            }
                        }
                    }
                }
                for (int32_t dy = -2; dy <= 2; ++dy) {
                    for (int32_t dx = -2; dx <= 2; ++dx) {
                        const int32_t px = ix + dx;
                        const int32_t py = iy + dy;
                        if (px >= 4 && px < S - 4 && py >= 4 && py < S - 4) {
                            bristleProbEnv[py * S + px] = 1u;
                        }
                    }
                }
            }
        }

        for (int32_t y = 0; y < S; ++y) {
            for (int32_t x = 0; x < S; ++x) {
                const float ex = static_cast<float>(x - 192) / 67.0f;
                const float ey = static_cast<float>(y - 192) / 77.0f;
                const size_t i = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
                const bool inCore = (ex * ex + ey * ey <= 1.0f);
                if (inCore) {
                    probIn[i] = 0.94f;
                    rimIn[i] = 0.20f;
                } else if (bristleProbEnv[i]) {
                    probIn[i] = 0.90f;
                    rimIn[i] = 0.78f;
                } else {
                    probIn[i] = 0.02f;
                    rimIn[i] = 0.02f;
                }
            }
        }

        BubbleMaskBoundsC bnd{};
        CHECK(runFullStage3And4Pipeline(guide, probIn, rimIn, nullptr, S, 192.0f, 192.0f,
                                        probOut, rimOut, &bnd, &fgOut) == BUBBLE_STATUS_OK,
              "Gate 1 pos5b pipeline failed");
        int32_t brTot = 0, brHit = 0;
        for (int32_t y = 0; y < S; ++y) {
            const uint8_t* fRow = fgOut.rgba + static_cast<size_t>(y) * static_cast<size_t>(fgOut.stride);
            for (int32_t x = 0; x < S; ++x) {
                const size_t i = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
                if (gtBristle[i]) {
                    ++brTot;
                    if (fRow[x * 4 + 3] >= 128u) ++brHit;
                }
            }
        }
        urchinRecall = (brTot > 0) ? (static_cast<float>(brHit) / static_cast<float>(brTot)) : 0.0f;
        free(gtBristle);
        free(bristleProbEnv);
        CHECK(brTot >= 400 && urchinRecall >= 0.95f,
              "Gate 1 pos5b 360-deg sea-urchin bristle recall=%.4f < 0.95 (%d/%d)",
              urchinRecall, brHit, brTot);
    }

    printf("  [GATE-1] anti1_panel_overhang=%.2fpx anti2_bag_overhang=%.2fpx anti3_night_overhang=%.2fpx "
           "anti4_1px_recall=%.4f pos5a_jagged_recall=%.4f (rail_spill=%d) pos5b_urchin_recall=%.4f\n",
           overhang1, overhang2, overhang3, thinFrameRecall, jaggedSpikeRecall, flatRailSpillPx, urchinRecall);

    free(probIn);
    free(rimIn);
    free(probOut);
    free(rimOut);
    free(gtWhite);
    return true;
}

// 56. (v4.5.0 Wave 1 Gate 2) Gate-BrokenBubbleNoPanelSwallow:
//     Verifies (1) Surgery A panelWideLeak circuit breaker on broken-outline bubble leaking into [14..S-15]
//     panel corridor (both open-cavity tap & R8-a enclosed-'回' tap), and (2) Stage-3/4 bounded hole fill
//     rejects large low-prob character silhouette (alpha==0) and never swallows left/right neighbor bubbles.
static bool testGateBrokenBubbleNoPanelSwallow() {
    const int32_t S = 384;
    const size_t N = static_cast<size_t>(S) * static_cast<size_t>(S);

    // Build 3-bubble panel corridor scene inside [14..S-15] framed by thick black panel borders.
    TestImage scene;
    CHECK(scene.init(S, S, 12), "Gate 2 scene init failed");
    scene.fillRect(14, 14, S - 28, S - 28, 252);
    scene.outlineRect(14, 14, S - 28, S - 28, 4, 10);

    // Large manga character torso & furniture silhouettes inside lower/side panel interior
    // so the open white corridor snakes around characters & bubbles (cavFillRatio < 0.52 & low compactness,
    // reproducing real manga corridor frames 00:34 / 00:38 inside [14..S-15]).
    scene.fillRect(76, 174, 232, 162, 18);
    scene.fillRect(28, 220, 42, 118, 24);
    scene.fillRect(314, 210, 42, 128, 24);

    // Left and right closed neighbor bubbles
    scene.ellipse(72, 112, 42, 54, 10, 0);
    scene.ellipse(72, 112, 38, 50, 252, 0);
    scene.drawText(72, 112, 2, 3, 12, 12, 14, 6, 6);

    scene.ellipse(312, 112, 42, 54, 10, 0);
    scene.ellipse(312, 112, 38, 50, 252, 0);
    scene.drawText(312, 112, 2, 3, 12, 12, 14, 6, 6);

    // Middle small bubble with a 5px breach at its bottom-left opening into the white corridor!
    scene.ellipse(192, 90, 48, 38, 10, 0);
    scene.ellipse(192, 90, 44, 34, 252, 0);
    // Open a clean 5px breach at bottom-left outline around (166, 120)
    scene.fillRect(162, 114, 7, 20, 252);
    // Place an enclosed kanji '回' box symmetrically centered at (192, 90) inside the broken middle bubble
    scene.outlineRect(182, 80, 21, 21, 3, 10);

    float* inp5 = static_cast<float*>(malloc(5u * N * sizeof(float)));
    CHECK(inp5 != nullptr, "Gate 2 inp5 alloc failed");

    auto expectedPureGaussCh3 = [](float tapX, float tapY, int32_t px, int32_t py, int32_t sz) -> float {
        const float sRatio = static_cast<float>(sz) * (1.0f / 256.0f);
        const float sn = BUBBLE_MABM_TAP_SIGMA_NEAR * sRatio;
        const float sf = BUBBLE_MABM_TAP_SIGMA_FAR * sRatio;
        const float dx = static_cast<float>(px) - tapX;
        const float dy = static_cast<float>(py) - tapY;
        const float d2 = dx * dx + dy * dy;
        return BUBBLE_MABM_TAP_WEIGHT_NEAR * expf(-d2 / (2.0f * sn * sn)) +
               BUBBLE_MABM_TAP_WEIGHT_FAR * expf(-d2 / (2.0f * sf * sf));
    };

    // Part 1a: Tap open white interior (214, 90) of broken middle bubble -> panelWideLeak trips!
    CHECK(bubbleBuildMicroUNetInputRgbaV4(scene.rgba, scene.stride, S, 5, 214.0f, 90.0f, 0u, inp5) == BUBBLE_STATUS_OK,
          "Gate 2 ch4 open-tap failed");
    const float* ch3 = inp5 + 3u * N;
    const float ch3DistOpen = ch3[348 * S + 340];
    const float gaussDistOpen = expectedPureGaussCh3(214.0f, 90.0f, 340, 348, S);
    CHECK(fabsf(ch3DistOpen - gaussDistOpen) < 1e-5f,
          "Gate 2 Surgery A (open tap): corridor (340,348) must have 0 cavHint lift (got %.6f vs gauss %.6f)",
          ch3DistOpen, gaussDistOpen);
    const float ch3LeftCorridor = ch3[348 * S + 44];
    const float gaussLeftCorridor = expectedPureGaussCh3(214.0f, 90.0f, 44, 348, S);
    CHECK(fabsf(ch3LeftCorridor - gaussLeftCorridor) < 1e-5f,
          "Gate 2 Surgery A (open tap): corridor (44,348) must have 0 cavHint lift (got %.6f vs gauss %.6f)",
          ch3LeftCorridor, gaussLeftCorridor);

    // Part 1b: Tap enclosed kanji '回' center (192, 90) inside broken middle bubble -> R8-a must skip leaking corridor!
    CHECK(bubbleBuildMicroUNetInputRgbaV4(scene.rgba, scene.stride, S, 5, 192.0f, 90.0f, 0u, inp5) == BUBBLE_STATUS_OK,
          "Gate 2 ch4 kanji-tap failed");
    const float ch3DistKanji = ch3[348 * S + 340];
    const float gaussDistKanji = expectedPureGaussCh3(192.0f, 90.0f, 340, 348, S);
    CHECK(fabsf(ch3DistKanji - gaussDistKanji) < 1e-5f,
          "Gate 2 Surgery A (R8-a kanji tap): must NOT escape into leaking corridor (got %.6f vs gauss %.6f)",
          ch3DistKanji, gaussDistKanji);
    free(inp5);

    // Part 2: Stage-3/4 bounded hole fill refuses to paint over large low-prob character silhouette
    //         (area ~ 5200 > maxLowProbHoleArea = 4050) and does NOT swallow left/right neighbor bubbles!
    TestImage stage3Scene, fgOut;
    CHECK(stage3Scene.init(S, S, 12), "Gate 2 stage3Scene init failed");
    stage3Scene.fillRect(14, 14, S - 28, S - 28, 252);
    stage3Scene.outlineRect(14, 14, S - 28, S - 28, 4, 10);
    // Left and right independent closed bubbles
    stage3Scene.ellipse(72, 112, 42, 54, 10, 0);
    stage3Scene.ellipse(72, 112, 38, 50, 252, 0);
    stage3Scene.ellipse(312, 112, 42, 54, 10, 0);
    stage3Scene.ellipse(312, 112, 38, 50, 252, 0);
    // Middle broken bubble + corridor surrounding a 72x76 (5472 px > 4050) low-prob character silhouette
    stage3Scene.ellipse(192, 90, 48, 38, 10, 0);
    stage3Scene.ellipse(192, 90, 44, 34, 252, 0);
    stage3Scene.fillRect(162, 114, 7, 20, 252);
    stage3Scene.fillRect(156, 178, 72, 76, 18);  // Character silhouette (5472 px > 4050)

    float* probIn = static_cast<float*>(malloc(N * sizeof(float)));
    float* rimIn = static_cast<float*>(malloc(N * sizeof(float)));
    float* probOut = static_cast<float*>(malloc(N * sizeof(float)));
    float* rimOut = static_cast<float*>(malloc(N * sizeof(float)));
    CHECK(probIn && rimIn && probOut && rimOut, "Gate 2 Stage-3 alloc failed");

    for (int32_t y = 0; y < S; ++y) {
        for (int32_t x = 0; x < S; ++x) {
            const size_t i = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
            const bool inChar = (x >= 156 && x < 228 && y >= 178 && y < 254);
            const bool inCorridorBand = (x >= 122 && x < 262 && y >= 50 && y < 292);
            const float dL = hypotf(static_cast<float>(x - 72) / 42.0f, static_cast<float>(y - 112) / 54.0f);
            const float dR = hypotf(static_cast<float>(x - 312) / 42.0f, static_cast<float>(y - 112) / 54.0f);
            if (inChar) {
                probIn[i] = 0.08f;
                rimIn[i] = 0.04f;
            } else if (inCorridorBand || dL <= 1.0f || dR <= 1.0f) {
                probIn[i] = 0.90f;
                rimIn[i] = 0.25f;
            } else {
                probIn[i] = 0.02f;
                rimIn[i] = 0.02f;
            }
        }
    }

    BubbleMaskBoundsC bnd{};
    const BubbleStatusC st2 = runFullStage3And4Pipeline(
        stage3Scene, probIn, rimIn, nullptr, S, 192.0f, 90.0f, probOut, rimOut, &bnd, &fgOut);
    CHECK(st2 == BUBBLE_STATUS_OK, "Gate 2 Stage-3/4 silhouette-ring test expected OK, got %d", st2);
    const float charCenterProb = probOut[216 * S + 192];
    const uint8_t charCenterAlpha = fgOut.rgba[216 * fgOut.stride + 192 * 4 + 3];
    const uint8_t leftNbrAlpha = fgOut.rgba[112 * fgOut.stride + 72 * 4 + 3];
    const uint8_t rightNbrAlpha = fgOut.rgba[112 * fgOut.stride + 312 * 4 + 3];
    CHECK(charCenterProb < 0.15f && charCenterAlpha == 0u,
          "Gate 2 bounded hole fill must keep large low-prob character center empty (prob=%.3f alpha=%u)",
          charCenterProb, charCenterAlpha);
    CHECK(leftNbrAlpha == 0u && rightNbrAlpha == 0u,
          "Gate 2 must NOT swallow left/right neighbor bubbles (L=%u R=%u)", leftNbrAlpha, rightNbrAlpha);

    printf("  [GATE-2] open_corridor_ch3_diff=%.2e kanji_r8a_corridor_diff=%.2e "
           "char_center_prob=%.3f char_center_alpha=%u nbr_L=%u nbr_R=%u\n",
           fabsf(ch3DistOpen - gaussDistOpen), fabsf(ch3DistKanji - gaussDistKanji),
           charCenterProb, charCenterAlpha, leftNbrAlpha, rightNbrAlpha);

    free(probIn);
    free(rimIn);
    free(probOut);
    free(rimOut);
    return true;
}

// 57. (v4.5.0 Wave 1 Gate 3) Gate-FramelessNoForeignBarAndInteriorRescue:
//     Verifies (A) open frameless text between top black panel bar & bottom black roof classifies as
//     FRAMELESS_TEXT with 0 foreign dark bar/roof pixels >= 64 alpha, and (B) bold kanji interior ink core
//     with local heatmap dip to 0.30 is rescued by Surgery C >= 0.75f floor -> alpha == 255, 0 pinholes!
static bool testGateFramelessNoForeignBarAndBoldKanjiNoPinhole() {
    const int32_t S = 384;
    const size_t N = static_cast<size_t>(S) * static_cast<size_t>(S);
    float* probIn = static_cast<float*>(malloc(N * sizeof(float)));
    float* rimIn = static_cast<float*>(malloc(N * sizeof(float)));
    float* probOut = static_cast<float*>(malloc(N * sizeof(float)));
    float* rimOut = static_cast<float*>(malloc(N * sizeof(float)));
    CHECK(probIn && rimIn && probOut && rimOut, "Gate 3 alloc failed");

    // Part A: Frameless text adjacent to top black panel bar & bottom black roof
    int32_t foreignDarkBarRoofPx = 0;
    float maxFramelessRim = 0.0f;
    {
        TestImage guide, fgOut;
        CHECK(guide.init(S, S, 252), "Gate 3A guide init failed");
        // Top black panel bar y in [76..86] & bottom black roof y in [278..356]
        guide.fillRect(0, 76, S, 11, 10);
        guide.fillRect(0, 278, S, 78, 12);
        // Open frameless dialogue strokes in [136..248] x [108..256] (NO enclosing frame!)
        guide.drawText(192, 182, 4, 5, 14, 16, 16, 8, 8);

        for (int32_t y = 0; y < S; ++y) {
            for (int32_t x = 0; x < S; ++x) {
                const size_t i = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
                const float ex = static_cast<float>(x - 192) / 76.0f;
                const float ey = static_cast<float>(y - 182) / 96.0f;
                const float e2 = ex * ex + ey * ey;
                const bool inTextRegion = (e2 <= 1.0f) && (y >= 87 && y <= 277);
                const bool inBarRoofSpill = (x >= 132 && x <= 252) &&
                                            ((y >= 74 && y < 87) || (y > 277 && y <= 298));
                if (inTextRegion) {
                    probIn[i] = 0.90f;
                    rimIn[i] = 0.35f;
                } else if (inBarRoofSpill) {
                    probIn[i] = 0.80f;
                    rimIn[i] = 0.55f;
                } else {
                    probIn[i] = 0.02f;
                    rimIn[i] = 0.02f;
                }
            }
        }
        BubbleMaskBoundsC bnd{};
        CHECK(runFullStage3And4Pipeline(guide, probIn, rimIn, nullptr, S, 192.0f, 182.0f,
                                        probOut, rimOut, &bnd, &fgOut) == BUBBLE_STATUS_OK,
              "Gate 3A frameless pipeline failed");

        for (size_t i = 0u; i < N; ++i) {
            if (rimOut[i] > maxFramelessRim) maxFramelessRim = rimOut[i];
        }
        for (int32_t y = 0; y < S; ++y) {
            const bool inForeignBarOrRoof = (y >= 76 && y <= 86) || (y >= 278 && y <= 356);
            if (!inForeignBarOrRoof) continue;
            const uint8_t* fRow = fgOut.rgba + static_cast<size_t>(y) * static_cast<size_t>(fgOut.stride);
            for (int32_t x = 0; x < S; ++x) {
                if (fRow[x * 4 + 3] >= 64u) ++foreignDarkBarRoofPx;
            }
        }
        CHECK(maxFramelessRim == 0.0f,
              "Gate 3A must classify as FRAMELESS_TEXT (all outRim == 0.0f), got max=%.3f", maxFramelessRim);
        CHECK(foreignDarkBarRoofPx == 0,
              "Gate 3A frameless text must have 0 pixels >= 64 alpha on top bar / bottom roof, got %d",
              foreignDarkBarRoofPx);
        CHECK(fgOut.rgba[182 * fgOut.stride + 192 * 4 + 3] == 255u,
              "Gate 3A frameless text center must stay opaque");
    }

    // Part B: Bold kanji crossed black ink core with heatmap dipping locally to 0.30 -> 0 transparent pinholes!
    int32_t pinholeCount = 0;
    float minKanjiStage3Prob = 1.0f;
    {
        TestImage guide, fgOut;
        CHECK(guide.init(S, S, 190), "Gate 3B guide init failed");
        guide.ellipse(192, 192, 98, 110, 12, 0);
        guide.ellipse(192, 192, 94, 106, 252, 0);
        // Large bold kanji crossed block: 52x52 cross + 36x36 dense core (area ~ 1680 px: > maxGlyphArea=945
        // so it enters fillBoundedBubbleHolesSq, and <= maxLowProbHoleArea=4050 so it gets rescued & floored >= 0.75f!)
        guide.fillRect(166, 180, 52, 24, 10);
        guide.fillRect(180, 166, 24, 52, 10);
        guide.fillRect(174, 174, 36, 36, 10);

        for (int32_t y = 0; y < S; ++y) {
            for (int32_t x = 0; x < S; ++x) {
                const float dx = static_cast<float>(x - 192) / 98.0f;
                const float dy = static_cast<float>(y - 192) / 110.0f;
                const size_t i = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
                const bool inOval = (dx * dx + dy * dy <= 1.0f);
                const bool inBoldCore = (x >= 176 && x < 208 && y >= 176 && y < 208);
                if (inBoldCore) {
                    probIn[i] = 0.30f;  // Simulated raw heatmap dip inside dense bold kanji ink core
                    rimIn[i] = 0.08f;
                } else if (inOval) {
                    probIn[i] = 0.92f;
                    rimIn[i] = (dx * dx + dy * dy >= 0.85f) ? 0.65f : 0.12f;
                } else {
                    probIn[i] = 0.02f;
                    rimIn[i] = 0.02f;
                }
            }
        }
        BubbleMaskBoundsC bnd{};
        CHECK(runFullStage3And4Pipeline(guide, probIn, rimIn, nullptr, S, 192.0f, 130.0f,
                                        probOut, rimOut, &bnd, &fgOut) == BUBBLE_STATUS_OK,
              "Gate 3B bold kanji pipeline failed");

        for (int32_t y = 178; y < 206; ++y) {
            const uint8_t* fRow = fgOut.rgba + static_cast<size_t>(y) * static_cast<size_t>(fgOut.stride);
            for (int32_t x = 178; x < 206; ++x) {
                const float p3 = probOut[static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x)];
                if (p3 < minKanjiStage3Prob) minKanjiStage3Prob = p3;
                if (fRow[x * 4 + 3] != 255u) ++pinholeCount;
            }
        }
        CHECK(minKanjiStage3Prob >= 0.75f,
              "Gate 3B Stage-3 bounded hole fill must floor bold kanji core prob >= 0.75, got %.3f",
              minKanjiStage3Prob);
        CHECK(pinholeCount == 0,
              "Gate 3B bold kanji core must have 0 transparent pinholes (alpha != 255), got %d",
              pinholeCount);
    }

    printf("  [GATE-3] frameless_max_rim=%.3f foreign_bar_roof_px=%d bold_kanji_min_stage3_p=%.3f pinholes=%d\n",
           maxFramelessRim, foreignDarkBarRoofPx, minKanjiStage3Prob, pinholeCount);

    free(probIn);
    free(rimIn);
    free(probOut);
    free(rimOut);
    return true;
}

// 58. (v4.5.0-rc P2-2) Weak activation ring wrapping a bounded (< 1800 * sRatio^2) dark core must
//     still be rejected by Step 5 meanProb >= 0.62f / highConfRatio >= 0.40f (never bypassed by
//     pre-gate 0.75f hole-fill lifting), while genuine strong bubbles still floor admitted holes >= 0.75f.
static bool testV450RcWeakActivationRingHoleFillCannotBypassStep5() {
    const int32_t S = 256;
    const size_t N = static_cast<size_t>(S) * static_cast<size_t>(S);
    float* probIn = static_cast<float*>(malloc(N * sizeof(float)));
    float* rimIn = static_cast<float*>(malloc(N * sizeof(float)));
    float* probOut = static_cast<float*>(malloc(N * sizeof(float)));
    float* rimOut = static_cast<float*>(malloc(N * sizeof(float)));
    CHECK(probIn && rimIn && probOut && rimOut, "P2-2 alloc failed");

    // Case A (adversarial): Uniform 0.52f weak activation over a 48x48 white region enclosing a
    // 40x40 (1600 px < 1800 * sRatio^2, > maxGlyphArea=420) dark core. Before P2-2 fix, in-place
    // 0.75f lifting over the ~1156 px hole pushed meanProb >= 0.62f and highConfRatio >= 0.40f!
    {
        TestImage guide;
        CHECK(guide.init(S, S, 180), "P2-2 Case A guide init failed");
        guide.fillRect(104, 104, 48, 48, 252);
        guide.fillRect(108, 108, 40, 40, 10);

        for (int32_t y = 0; y < S; ++y) {
            for (int32_t x = 0; x < S; ++x) {
                const size_t i = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
                const bool inBox = (x >= 104 && x < 152 && y >= 104 && y < 152);
                probIn[i] = inBox ? 0.52f : 0.02f;
                rimIn[i] = inBox ? 0.20f : 0.02f;
            }
        }
        BubbleMaskBoundsC bnd{};
        const BubbleStatusC st = extractTightBubbleBoundsWithBarrierV4(
            probIn, rimIn, nullptr, guide.rgba, guide.stride, S, 0u, 0u,
            106.0f, 128.0f, 0.45f, 4, 1u, 0, 0, S, S, probOut, rimOut, &bnd);
        CHECK(st == BUBBLE_STATUS_NOT_FOUND,
              "P2-2 Case A: uniform 0.52f weak activation ring with bounded dark core must be rejected by Step 5, got st=%d",
              static_cast<int>(st));
    }

    // Case B (auto-detect isDarkBubble=2): 0.52f white ring + 0.48f dark core (bin50 sees only
    // white ring -> autoDark=false -> light barrier path; bin sees whole 48x48 -> preFillSolidity=1.0).
    {
        TestImage guide;
        CHECK(guide.init(S, S, 180), "P2-2 Case B guide init failed");
        guide.fillRect(104, 104, 48, 48, 252);
        guide.fillRect(108, 108, 40, 40, 10);

        for (int32_t y = 0; y < S; ++y) {
            for (int32_t x = 0; x < S; ++x) {
                const size_t i = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
                const bool inBox = (x >= 104 && x < 152 && y >= 104 && y < 152);
                const bool inDarkCore = (x >= 108 && x < 148 && y >= 108 && y < 148);
                probIn[i] = inDarkCore ? 0.48f : (inBox ? 0.52f : 0.02f);
                rimIn[i] = inBox ? 0.20f : 0.02f;
            }
        }
        BubbleMaskBoundsC bnd{};
        const BubbleStatusC st = extractTightBubbleBoundsWithBarrierV4(
            probIn, rimIn, nullptr, guide.rgba, guide.stride, S, 0u, 2u,
            106.0f, 128.0f, 0.45f, 4, 1u, 0, 0, S, S, probOut, rimOut, &bnd);
        CHECK(st == BUBBLE_STATUS_NOT_FOUND,
              "P2-2 Case B: auto-detect weak activation ring (0.52f/0.48f) must be rejected by Step 5, got st=%d",
              static_cast<int>(st));
    }

    // Case C (low-prob dark core inside weak ring): 0.52f white ring + 0.25f 28x28 dark core -> rejected.
    {
        TestImage guide;
        CHECK(guide.init(S, S, 180), "P2-2 Case C guide init failed");
        guide.fillRect(100, 100, 56, 56, 252);
        guide.fillRect(114, 114, 28, 28, 10);

        for (int32_t y = 0; y < S; ++y) {
            for (int32_t x = 0; x < S; ++x) {
                const size_t i = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
                const bool inBox = (x >= 100 && x < 156 && y >= 100 && y < 156);
                const bool inDarkCore = (x >= 114 && x < 142 && y >= 114 && y < 142);
                probIn[i] = inDarkCore ? 0.25f : (inBox ? 0.52f : 0.02f);
                rimIn[i] = inBox ? 0.20f : 0.02f;
            }
        }
        BubbleMaskBoundsC bnd{};
        const BubbleStatusC st = extractTightBubbleBoundsWithBarrierV4(
            probIn, rimIn, nullptr, guide.rgba, guide.stride, S, 0u, 2u,
            106.0f, 128.0f, 0.45f, 4, 1u, 0, 0, S, S, probOut, rimOut, &bnd);
        CHECK(st == BUBBLE_STATUS_NOT_FOUND,
              "P2-2 Case C: weak ring (0.52f) + low-prob dark core (0.25f) must be rejected by Step 5, got st=%d",
              static_cast<int>(st));
    }

    // Case D (positive control): Genuine strong bubble (0.90f white ring) wrapping a bounded 30x30
    // dark core dipping to 0.30f still passes Step 5 and floors the admitted interior hole to >= 0.75f.
    {
        TestImage guide;
        CHECK(guide.init(S, S, 180), "P2-2 Case D guide init failed");
        guide.fillRect(92, 92, 72, 72, 252);
        guide.fillRect(113, 113, 30, 30, 10);

        for (int32_t y = 0; y < S; ++y) {
            for (int32_t x = 0; x < S; ++x) {
                const size_t i = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
                const bool inBox = (x >= 92 && x < 164 && y >= 92 && y < 164);
                const bool inDarkCore = (x >= 113 && x < 143 && y >= 113 && y < 143);
                probIn[i] = inDarkCore ? 0.30f : (inBox ? 0.90f : 0.02f);
                rimIn[i] = inBox ? 0.25f : 0.02f;
            }
        }
        BubbleMaskBoundsC bnd{};
        const BubbleStatusC st = extractTightBubbleBoundsWithBarrierV4(
            probIn, rimIn, nullptr, guide.rgba, guide.stride, S, 0u, 2u,
            100.0f, 128.0f, 0.45f, 4, 1u, 0, 0, S, S, probOut, rimOut, &bnd);
        CHECK(st == BUBBLE_STATUS_OK,
              "P2-2 Case D: genuine strong bubble (0.90f) with 30x30 dark core must pass Step 5, got st=%d",
              static_cast<int>(st));
        const float coreCenterProb = probOut[128u * static_cast<size_t>(S) + 128u];
        CHECK(coreCenterProb >= 0.75f,
              "P2-2 Case D: admitted hole center must be floored >= 0.75f after Step 5 passes, got %.3f",
              coreCenterProb);
    }

    free(probIn);
    free(rimIn);
    free(probOut);
    free(rimOut);
    return true;
}

// 59. (WP3 Behavior #1) Out-of-page / edge-touching ROI valid bounds [vx0..vx1) x [vy0..vy1) strictly zero
//     all 4 margins (top/left/right/bottom) across probOut, rimOut, and Stage-4 RGBA cutout with zero spill.
static bool testWp3OutOfPageAllFourEdgesProbZeroingNoSpill() {
    const int32_t S = 384;
    const size_t N = static_cast<size_t>(S) * static_cast<size_t>(S);
    const int32_t vx0 = 48;
    const int32_t vy0 = 36;
    const int32_t vx1 = 336;
    const int32_t vy1 = 348;

    TestImage guide;
    CHECK(guide.init(S, S, 252), "WP3 #1 guide init failed");
    // Draw a valid physical page interior with a dark border and a white speech bubble spanning close to edges.
    guide.fillRect(vx0, vy0, vx1 - vx0, vy1 - vy0, 180);
    guide.ellipse(192, 192, 134, 146, 12, 0);
    guide.ellipse(192, 192, 128, 140, 252, 0);
    guide.drawText(192, 192, 3, 4, 12, 14, 14, 7, 7);

    float* probIn = static_cast<float*>(malloc(N * sizeof(float)));
    float* rimIn = static_cast<float*>(malloc(N * sizeof(float)));
    float* neckIn = static_cast<float*>(malloc(N * sizeof(float)));
    float* probOut = static_cast<float*>(malloc(N * sizeof(float)));
    float* rimOut = static_cast<float*>(malloc(N * sizeof(float)));
    CHECK(probIn && rimIn && neckIn && probOut && rimOut, "WP3 #1 alloc failed");

    // Intentionally inject high probabilities spilling past ALL 4 out-of-page boundaries.
    for (int32_t y = 0; y < S; ++y) {
        for (int32_t x = 0; x < S; ++x) {
            const size_t i = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
            const float dx = static_cast<float>(x - 192) / 134.0f;
            const float dy = static_cast<float>(y - 192) / 146.0f;
            const bool inBubble = (dx * dx + dy * dy <= 1.0f);
            const bool outOfPage = (x < vx0 || x >= vx1 || y < vy0 || y >= vy1);
            if (outOfPage) {
                probIn[i] = 0.95f;
                rimIn[i] = 0.85f;
                neckIn[i] = 0.80f;
            } else if (inBubble) {
                probIn[i] = 0.92f;
                rimIn[i] = (dx * dx + dy * dy >= 0.82f) ? 0.68f : 0.12f;
                neckIn[i] = 0.02f;
            } else {
                probIn[i] = 0.02f;
                rimIn[i] = 0.02f;
                neckIn[i] = 0.02f;
            }
        }
    }

    BubbleMaskBoundsC bnd{};
    const BubbleStatusC st3 = extractTightBubbleBoundsWithBarrierV4(
        probIn, rimIn, neckIn, guide.rgba, guide.stride, S, 0u, 2u,
        192.0f, 192.0f, 0.45f, 4, 1u, vx0, vy0, vx1, vy1, probOut, rimOut, &bnd);
    CHECK(st3 == BUBBLE_STATUS_OK, "WP3 #1 Stage-3 expected OK, got %d", static_cast<int>(st3));
    CHECK(bnd.minX >= vx0 && bnd.minY >= vy0 && bnd.maxX <= vx1 && bnd.maxY <= vy1,
          "WP3 #1 bounds spilled out of valid rect [%d,%d..%d,%d): got [%d,%d..%d,%d)",
          vx0, vy0, vx1, vy1, bnd.minX, bnd.minY, bnd.maxX, bnd.maxY);

    TestImage fgOut;
    CHECK(fgOut.init(S, S, 0), "WP3 #1 fgOut init failed");
    memcpy(fgOut.rgba, guide.rgba, static_cast<size_t>(guide.stride) * static_cast<size_t>(S));
    const BubbleStatusC st4 = applyGuidedStickerCutoutRgbaDualClipped(
        guide.rgba, guide.stride, fgOut.rgba, fgOut.stride,
        nullptr, 0, S, S, probOut, rimOut, S,
        0.0f, 0.0f, static_cast<float>(S), static_cast<float>(S),
        4, 4, 3, 4, 2, 0u, bnd.isDarkBubble,
        vx0, vy0, vx1, vy1, nullptr, nullptr);
    CHECK(st4 == BUBBLE_STATUS_OK, "WP3 #1 Stage-4 expected OK, got %d", static_cast<int>(st4));

    int32_t outProbLeaks = 0;
    int32_t outRimLeaks = 0;
    int32_t outRgbaLeaks = 0;
    for (int32_t y = 0; y < S; ++y) {
        const uint8_t* fRow = fgOut.rgba + static_cast<size_t>(y) * static_cast<size_t>(fgOut.stride);
        for (int32_t x = 0; x < S; ++x) {
            if (x >= vx0 && x < vx1 && y >= vy0 && y < vy1) continue;
            const size_t i = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
            if (probOut[i] != 0.0f) ++outProbLeaks;
            if (rimOut[i] != 0.0f) ++outRimLeaks;
            const uint8_t* px = fRow + static_cast<size_t>(x) * 4u;
            if (px[0] != 0u || px[1] != 0u || px[2] != 0u || px[3] != 0u) ++outRgbaLeaks;
        }
    }
    CHECK(outProbLeaks == 0 && outRimLeaks == 0 && outRgbaLeaks == 0,
          "WP3 #1 out-of-page leaks detected (prob=%d rim=%d rgba=%d)",
          outProbLeaks, outRimLeaks, outRgbaLeaks);
    CHECK(probOut[192u * static_cast<size_t>(S) + 192u] >= 0.85f &&
              fgOut.rgba[192u * static_cast<size_t>(fgOut.stride) + 192u * 4u + 3u] == 255u,
          "WP3 #1 bubble center must stay solid opaque inside valid page rect");

    free(probIn);
    free(rimIn);
    free(neckIn);
    free(probOut);
    free(rimOut);
    return true;
}

// 60. (WP3 Behavior #2 / R1-P1-2) 384x384 input falling back to classic 256x256 algorithm via
//     production `bubblePrepareClassicFallback256` + `bubbleDownsampleSquareRgbaTo256`:
//     verifies bilinear 384->256 downsampling, premultiplied r/g/b <= a clamping, scaled valid bounds & tap
//     coordinates, zero off-page leak, and tight parity with direct 256x256 classic path.
static bool testWp3Grid384ClassicFallbackDownsampleClippingParity() {
    const int32_t kSrcSize = 384;
    const int32_t kDstSize = 256;
    const int32_t srcVx0 = 54;
    const int32_t srcVy0 = 36;
    const int32_t srcVx1 = kSrcSize;
    const int32_t srcVy1 = kSrcSize;

    // Part A: Verify production `bubbleDownsampleSquareRgbaTo256` enforces r/g/b <= a premultiplied clamping.
    {
        TestImage badPremul, out256;
        CHECK(badPremul.init(kSrcSize, kSrcSize, 0), "WP3 #2A badPremul init failed");
        CHECK(out256.init(kDstSize, kDstSize, 0), "WP3 #2A out256 init failed");
        for (int32_t y = 0; y < kSrcSize; ++y) {
            uint8_t* row = badPremul.rgba + static_cast<size_t>(y) * static_cast<size_t>(badPremul.stride);
            for (int32_t x = 0; x < kSrcSize; ++x) {
                const uint8_t alpha = static_cast<uint8_t>(((x + y) & 1) ? 40u : 80u);
                row[x * 4 + 0] = 250u;
                row[x * 4 + 1] = 210u;
                row[x * 4 + 2] = 175u;
                row[x * 4 + 3] = alpha;
            }
        }
        CHECK(bubbleDownsampleSquareRgbaTo256(badPremul.rgba, kSrcSize, out256.rgba) == BUBBLE_STATUS_OK,
              "WP3 #2A production bubbleDownsampleSquareRgbaTo256 failed");
        for (int32_t y = 0; y < kDstSize; ++y) {
            const uint8_t* row = out256.rgba + static_cast<size_t>(y) * static_cast<size_t>(out256.stride);
            for (int32_t x = 0; x < kDstSize; ++x) {
                const uint8_t r = row[x * 4 + 0];
                const uint8_t g = row[x * 4 + 1];
                const uint8_t b = row[x * 4 + 2];
                const uint8_t a = row[x * 4 + 3];
                CHECK(r <= a && g <= a && b <= a,
                      "WP3 #2A premultiplied clamp violated at (%d,%d): rgba=(%u,%u,%u,%u)", x, y, r, g, b, a);
            }
        }
        // Degenerate zero-width/right-edge valid rect must still produce non-empty [s3vx0, s3vx1) within [0..256].
        float degTapX = 0.0f, degTapY = 0.0f;
        int32_t dvx0 = 0, dvy0 = 0, dvx1 = 0, dvy1 = 0;
        CHECK(bubblePrepareClassicFallback256(
                  badPremul.rgba, kSrcSize, 400.0f, -12.0f, kSrcSize, 0, kSrcSize, 0,
                  out256.rgba, &degTapX, &degTapY, &dvx0, &dvy0, &dvx1, &dvy1) == BUBBLE_STATUS_OK,
              "WP3 #2A degenerate rect fallback prepare failed");
        CHECK(degTapX == 255.0f && degTapY == 0.0f,
              "WP3 #2A tap clamping mismatch: (%.2f, %.2f)", degTapX, degTapY);
        CHECK(dvx0 == 255 && dvx1 == 256 && dvy0 == 0 && dvy1 == 1,
              "WP3 #2A degenerate valid rect mismatch: [%d,%d..%d,%d)", dvx0, dvy0, dvx1, dvy1);
    }

    // Part B: 384x384 -> 256x256 via production `bubblePrepareClassicFallback256` + parity vs direct 256x256 classic run.
    TestImage src384;
    CHECK(src384.init(kSrcSize, kSrcSize, 252), "WP3 #2 src384 init failed");
    // Valid page interior has medium-dark tone; out-of-page margins x < 54 / y < 36 remain pure white padding (252).
    src384.fillRect(srcVx0, srcVy0, srcVx1 - srcVx0, srcVy1 - srcVy0, 150);
    // Genuine speech bubble inside physical page centered at (228, 210), rx=84, ry=72.
    src384.ellipse(228, 210, 84, 72, 12, 0);
    src384.ellipse(228, 210, 78, 66, 252, 0);
    src384.drawText(228, 210, 3, 3, 12, 12, 12, 6, 6);

    TestImage dst256;
    CHECK(dst256.init(kDstSize, kDstSize, 252), "WP3 #2 dst256 init failed");
    float tapX256 = 0.0f;
    float tapY256 = 0.0f;
    int32_t vx0 = 0, vy0 = 0, vx1 = 0, vy1 = 0;
    CHECK(bubblePrepareClassicFallback256(
              src384.rgba, kSrcSize, 228.0f, 210.0f,
              srcVx0, srcVy0, srcVx1, srcVy1,
              dst256.rgba, &tapX256, &tapY256, &vx0, &vy0, &vx1, &vy1) == BUBBLE_STATUS_OK,
          "WP3 #2 production bubblePrepareClassicFallback256 failed");
    CHECK(vx0 == 36 && vy0 == 24 && vx1 == 256 && vy1 == 256,
          "WP3 #2 scaled valid rect mismatch: got [%d,%d..%d,%d)", vx0, vy0, vx1, vy1);
    CHECK(fabsf(tapX256 - 152.0f) < 0.01f && fabsf(tapY256 - 140.0f) < 0.01f,
          "WP3 #2 scaled tap mismatch: got (%.3f, %.3f)", tapX256, tapY256);

    float classicProb[256 * 256];
    CHECK(predictClassicBubbleMask256Clipped(
              dst256.rgba, dst256.stride, tapX256, tapY256, 0u,
              vx0, vy0, vx1, vy1, classicProb, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "WP3 #2 predictClassicBubbleMask256Clipped failed");

    BubbleMaskBoundsC bnd{};
    CHECK(extractTightBubbleBoundsWithBarrierV4(
              classicProb, nullptr, nullptr, dst256.rgba, dst256.stride, kDstSize, 0u, 2u,
              tapX256, tapY256, 0.45f, 3, 1u, vx0, vy0, vx1, vy1, classicProb, nullptr, &bnd) == BUBBLE_STATUS_OK,
          "WP3 #2 Stage-3 on 384->256 classic fallback failed");

    CHECK(bnd.minX >= vx0 && bnd.minY >= vy0 && bnd.maxX <= vx1 && bnd.maxY <= vy1,
          "WP3 #2 scaled bounds out of valid rect [%d,%d..%d,%d): got [%d,%d..%d,%d)",
          vx0, vy0, vx1, vy1, bnd.minX, bnd.minY, bnd.maxX, bnd.maxY);

    for (int32_t y = 0; y < kDstSize; ++y) {
        for (int32_t x = 0; x < kDstSize; ++x) {
            if (x >= vx0 && x < vx1 && y >= vy0 && y < vy1) continue;
            CHECK(classicProb[y * kDstSize + x] == 0.0f,
                  "WP3 #2 384->256 fallback leaked out-of-page prob at (%d,%d): %.4f",
                  x, y, classicProb[y * kDstSize + x]);
        }
    }

    // Direct native 256x256 reference scene (exact 2/3 geometric scale) for parity verification.
    TestImage ref256;
    CHECK(ref256.init(kDstSize, kDstSize, 252), "WP3 #2 ref256 init failed");
    ref256.fillRect(36, 24, kDstSize - 36, kDstSize - 24, 150);
    ref256.ellipse(152, 140, 56, 48, 12, 0);
    ref256.ellipse(152, 140, 52, 44, 252, 0);
    ref256.drawText(152, 140, 3, 3, 8, 8, 8, 4, 4);
    float refProb[256 * 256];
    CHECK(predictClassicBubbleMask256Clipped(
              ref256.rgba, ref256.stride, 152.0f, 140.0f, 0u,
              36, 24, kDstSize, kDstSize, refProb, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "WP3 #2 direct 256 classic reference failed");
    BubbleMaskBoundsC refBnd{};
    CHECK(extractTightBubbleBoundsWithBarrierV4(
              refProb, nullptr, nullptr, ref256.rgba, ref256.stride, kDstSize, 0u, 2u,
              152.0f, 140.0f, 0.45f, 3, 1u, 36, 24, kDstSize, kDstSize, refProb, nullptr, &refBnd) == BUBBLE_STATUS_OK,
          "WP3 #2 Stage-3 on direct 256 reference failed");

    const float scaleDown = static_cast<float>(kDstSize) / static_cast<float>(kSrcSize);
    const float expectedX = (228.0f - 84.0f) * scaleDown;
    const float expectedY = (210.0f - 72.0f) * scaleDown;
    const float expectedW = 168.0f * scaleDown;
    const float expectedH = 144.0f * scaleDown;
    const float iou = rectIou(
        static_cast<float>(bnd.minX), static_cast<float>(bnd.minY),
        static_cast<float>(bnd.maxX - bnd.minX), static_cast<float>(bnd.maxY - bnd.minY),
        expectedX, expectedY, expectedW, expectedH);
    const float parityIou = rectIou(
        static_cast<float>(bnd.minX), static_cast<float>(bnd.minY),
        static_cast<float>(bnd.maxX - bnd.minX), static_cast<float>(bnd.maxY - bnd.minY),
        static_cast<float>(refBnd.minX), static_cast<float>(refBnd.minY),
        static_cast<float>(refBnd.maxX - refBnd.minX), static_cast<float>(refBnd.maxY - refBnd.minY));
    CHECK(iou >= 0.78f && parityIou >= 0.88f,
          "WP3 #2 384->256 classic fallback IoU/parity too low: iou=%.3f parity=%.3f got=[%d,%d,%d,%d] ref=[%d,%d,%d,%d]",
          iou, parityIou, bnd.minX, bnd.minY, bnd.maxX - bnd.minX, bnd.maxY - bnd.minY,
          refBnd.minX, refBnd.minY, refBnd.maxX - refBnd.minX, refBnd.maxY - refBnd.minY);
    CHECK(classicProb[static_cast<int32_t>(tapY256) * kDstSize + static_cast<int32_t>(tapX256)] >= 0.85f,
          "WP3 #2 scaled bubble center must remain foreground");
    return true;
}

// 61. (WP3 Behavior #3) Black-surrounded white bubble + internal bold black text never develops pinholes,
//     while exterior pure-black surround stays cleanly cut out (alpha == 0) and degenerate thin strips are rejected.
static bool testWp3BlackSurroundBubbleAndBoldInternalGlyphNoPinhole() {
    const int32_t S = 384;
    const size_t N = static_cast<size_t>(S) * static_cast<size_t>(S);
    float* probIn = static_cast<float*>(malloc(N * sizeof(float)));
    float* rimIn = static_cast<float*>(malloc(N * sizeof(float)));
    float* probOut = static_cast<float*>(malloc(N * sizeof(float)));
    float* rimOut = static_cast<float*>(malloc(N * sizeof(float)));
    CHECK(probIn && rimIn && probOut && rimOut, "WP3 #3 alloc failed");

    // Case A: White speech bubble on pure-black background (100% black surround ring >= 45%)
    //         containing dense bold black strokes whose raw probability dips to 0.32f.
    {
        TestImage guide, fgOut;
        CHECK(guide.init(S, S, 10), "WP3 #3A guide init failed");
        guide.ellipse(192, 192, 92, 106, 252, 0);
        // Dense internal bold black glyphs (staying well inside white cavity, not touching outer black surround)
        guide.fillRect(168, 178, 48, 22, 10);
        guide.fillRect(181, 162, 22, 54, 10);
        guide.fillRect(174, 174, 36, 36, 10);

        for (int32_t y = 0; y < S; ++y) {
            for (int32_t x = 0; x < S; ++x) {
                const float dx = static_cast<float>(x - 192) / 92.0f;
                const float dy = static_cast<float>(y - 192) / 106.0f;
                const float d2 = dx * dx + dy * dy;
                const size_t i = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
                const bool inBoldCore = (x >= 176 && x < 208 && y >= 176 && y < 208);
                if (inBoldCore) {
                    probIn[i] = 0.32f;
                    rimIn[i] = 0.08f;
                } else if (d2 <= 1.0f) {
                    probIn[i] = 0.93f;
                    rimIn[i] = (d2 >= 0.84f) ? 0.62f : 0.12f;
                } else {
                    probIn[i] = 0.02f;
                    rimIn[i] = 0.02f;
                }
            }
        }

        BubbleMaskBoundsC bnd{};
        CHECK(runFullStage3And4Pipeline(guide, probIn, rimIn, nullptr, S, 192.0f, 130.0f,
                                        probOut, rimOut, &bnd, &fgOut) == BUBBLE_STATUS_OK,
              "WP3 #3A black-surround bubble pipeline failed");

        // Bold internal glyph pixels must stay 100% opaque (0 transparent pinholes) and prob >= 0.75f.
        int32_t pinholePx = 0;
        float minBoldProb = 1.0f;
        for (int32_t y = 178; y < 206; ++y) {
            const uint8_t* fRow = fgOut.rgba + static_cast<size_t>(y) * static_cast<size_t>(fgOut.stride);
            for (int32_t x = 178; x < 206; ++x) {
                const float p = probOut[static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x)];
                if (p < minBoldProb) minBoldProb = p;
                if (fRow[x * 4 + 3] != 255u) ++pinholePx;
            }
        }
        CHECK(minBoldProb >= 0.75f, "WP3 #3A bold internal glyph min prob=%.3f < 0.75", minBoldProb);
        CHECK(pinholePx == 0, "WP3 #3A bold internal glyph developed %d transparent pinholes", pinholePx);

        // Exterior black surround outside bubble + 12px margin must stay fully transparent (alpha == 0).
        int32_t blackSurroundBleedPx = 0;
        for (int32_t y = 0; y < S; ++y) {
            const uint8_t* fRow = fgOut.rgba + static_cast<size_t>(y) * static_cast<size_t>(fgOut.stride);
            for (int32_t x = 0; x < S; ++x) {
                const float dx = static_cast<float>(x - 192) / 106.0f;
                const float dy = static_cast<float>(y - 192) / 120.0f;
                if (dx * dx + dy * dy > 1.0f && fRow[x * 4 + 3] > 0u) {
                    ++blackSurroundBleedPx;
                }
            }
        }
        CHECK(blackSurroundBleedPx == 0,
              "WP3 #3A black surround leaked %d non-transparent pixels outside bubble contour",
              blackSurroundBleedPx);
    }

    // Case B: Degenerate thin low-fill sieve strip (non-bubble) must be rejected by Stage-3 R5 compactness gate.
    {
        TestImage guide;
        CHECK(guide.init(S, S, 180), "WP3 #3B guide init failed");
        for (int32_t i = 0; i < static_cast<int32_t>(N); ++i) {
            probIn[i] = 0.02f;
            rimIn[i] = 0.02f;
        }
        // Thin L-shaped 3px ribbon spanning 160x160 (fillToBox ~ 0.037 << 0.24/0.34, shaved r=3 core == 0).
        guide.fillRect(112, 112, 160, 3, 252);
        guide.fillRect(112, 112, 3, 160, 252);
        for (int32_t x = 112; x < 272; ++x) {
            for (int32_t y = 112; y < 115; ++y) probIn[y * S + x] = 0.90f;
        }
        for (int32_t y = 112; y < 272; ++y) {
            for (int32_t x = 112; x < 115; ++x) probIn[y * S + x] = 0.90f;
        }
        BubbleMaskBoundsC bnd{};
        const BubbleStatusC st = extractTightBubbleBoundsWithBarrierV4(
            probIn, rimIn, nullptr, guide.rgba, guide.stride, S, 0u, 2u,
            113.0f, 113.0f, 0.45f, 4, 1u, 0, 0, S, S, probOut, rimOut, &bnd);
        CHECK(st == BUBBLE_STATUS_NOT_FOUND,
              "WP3 #3B degenerate thin ribbon must be rejected by Stage-3 R5 gate, got st=%d",
              static_cast<int>(st));
    }

    free(probIn);
    free(rimIn);
    free(probOut);
    free(rimOut);
    return true;
}

// 62. (v4.5.2 4-P1-3) Non-finite input (NaN / ±Inf) & MHSA Softmax overflow propagate explicit qNaN
//     while keeping normal finite weights strictly 0-LSB deterministic.
static bool testV452NonFiniteInputAndMhsaOverflowPropagatesQnan() {
    uint8_t* raw = nullptr;
    size_t rawSize = 0u;
    CHECK(buildSyntheticArch4Mabm(256, 8, 12, 16, 24, 32, 1, 12, 3, 5, 16, 4, 0, &raw, &rawSize),
          "build tiny arch=4 failed");

    BubbleMicroUNetModelC model;
    bubbleMicroUNetModelInit(&model);
    CHECK(bubbleMicroUNetModelLoad(&model, raw, rawSize) == BUBBLE_STATUS_OK, "load tiny arch=4 failed");
    free(raw);

    BubbleMicroUNetArenaC arena;
    bubbleMicroUNetArenaInit(&arena);
    CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK, "arena ensure failed");

    TestImage img;
    CHECK(img.init(256, 256, 235), "256x256 test img init failed");
    img.ellipse(128, 128, 64, 52, 12, 0);
    img.ellipse(128, 128, 59, 47, 252, 0);
    img.drawText(128, 128, 3, 2, 10, 14);

    const size_t nPix = 256u * 256u;
    float* in5 = static_cast<float*>(malloc(5u * nPix * sizeof(float)));
    float* inBad = static_cast<float*>(malloc(5u * nPix * sizeof(float)));
    float* s1 = static_cast<float*>(malloc(nPix * sizeof(float)));
    float* r1 = static_cast<float*>(malloc(nPix * sizeof(float)));
    float* n1 = static_cast<float*>(malloc(nPix * sizeof(float)));
    float* s4 = static_cast<float*>(malloc(nPix * sizeof(float)));
    float* r4 = static_cast<float*>(malloc(nPix * sizeof(float)));
    float* n4 = static_cast<float*>(malloc(nPix * sizeof(float)));
    CHECK(in5 && inBad && s1 && r1 && n1 && s4 && r4 && n4, "alloc failed");

    CHECK(bubbleBuildMicroUNetInputRgbaV4(img.rgba, img.stride, 256, 5, 128.0f, 128.0f, 0u, in5) == BUBBLE_STATUS_OK,
          "build 5-ch input failed");

    // 1. Normal finite weights: 1T vs 4T strictly 0-LSB identical and all outputs finite in [0, 1].
    bubbleMicroUNetSetThreadCount(1);
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s1, r1, n1, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "normal 1T forward failed");
    bubbleMicroUNetSetThreadCount(4);
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s4, r4, n4, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "normal 4T forward failed");
    CHECK(memcmp(s1, s4, nPix * sizeof(float)) == 0 &&
          memcmp(r1, r4, nPix * sizeof(float)) == 0 &&
          memcmp(n1, n4, nPix * sizeof(float)) == 0,
          "normal arch=4 1T vs 4T must be 0-LSB identical");
    for (size_t i = 0u; i < nPix; ++i) {
        CHECK(isfinite(s1[i]) && s1[i] >= 0.0f && s1[i] <= 1.0f, "normal s1[%zu]=%f invalid", i, s1[i]);
        CHECK(isfinite(r1[i]) && r1[i] >= 0.0f && r1[i] <= 1.0f, "normal r1[%zu]=%f invalid", i, r1[i]);
        CHECK(isfinite(n1[i]) && n1[i] >= 0.0f && n1[i] <= 1.0f, "normal n1[%zu]=%f invalid", i, n1[i]);
    }

    // 2. Non-finite inputs (qNaN, +Inf, -Inf) must propagate NaN through siluScalar/sigmoidScalar
    //    (Architect refinement #5: never silently washed to finite 0.0f / 1.0f / 80.0f).
    const float badInputs[3] = {
        __builtin_nanf(""),
        __builtin_inff(),
        -__builtin_inff(),
    };
    for (int bi = 0; bi < 3; ++bi) {
        memcpy(inBad, in5, 5u * nPix * sizeof(float));
        inBad[0] = badInputs[bi];
        CHECK(bubbleMicroUNetForwardV4(&model, &arena, inBad, s4, r4, n4, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "badInput[%d] forward must still return OK", bi);
        bool sawNan = false;
        for (size_t i = 0u; i < nPix; ++i) {
            if (isnan(s4[i])) {
                sawNan = true;
                break;
            }
        }
        CHECK(sawNan, "badInput[%d] must propagate explicit NaN to output sticker map", bi);
    }

    // 3. MHSA Softmax overflow (Q*K -> +Inf) must set nonFiniteDetected, return BUBBLE_STATUS_OK,
    //    and poison outProbSticker[0], ownRim[0], neckWall[0] with explicit qNaN.
    //    Bias offset of mhsa_qkv for (8, 12, 16, 24, 32, nBot=1):
    //      enc0(8)+res0(16)+down1(20)+res1(24)+down2(28)+res2(32)+down3(40)+res3(48)+down4(56)+bot0(64) = 336.
    const size_t qBiasOff = 336u;
    const size_t kBiasOff = 336u + 16u;
    for (size_t k = 0u; k < 16u; ++k) {
        model.biases[qBiasOff + k] = 1.0e20f;
        model.biases[kBiasOff + k] = 1.0e20f;
    }
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s4, r4, n4, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "MHSA overflow forward must return BUBBLE_STATUS_OK");
    CHECK(isnan(s4[0]) && isnan(r4[0]) && isnan(n4[0]),
          "MHSA overflow must write qNaN to sticker[0]/ownRim[0]/neckWall[0]");

    free(in5);
    free(inBad);
    free(s1);
    free(r1);
    free(n1);
    free(s4);
    free(r4);
    free(n4);
    bubbleMicroUNetArenaFree(&arena);
    bubbleMicroUNetModelFree(&model);
    return true;
}

// 63. (v4.5.2 4-P2-3) dotPlane 8-way + 4-way + tail reduction exact 0-LSB parity across
//     aligned and non-aligned vector lengths and pointer offsets.
static bool testV452DotPlaneNonAlignedZeroLsbParity() {
    constexpr size_t kMaxLen = 140u;
    float a[kMaxLen + 4u];
    float b[kMaxLen + 4u];
    uint32_t rng = 0x13579BDFu;
    for (size_t i = 0u; i < kMaxLen + 4u; ++i) {
        rng = rng * 1664525u + 1013904223u;
        a[i] = (static_cast<float>((rng >> 8) & 0xFFFFu) / 32768.0f) - 1.0f;
        rng = rng * 1664525u + 1013904223u;
        b[i] = (static_cast<float>((rng >> 8) & 0xFFFFu) / 32768.0f) - 1.0f;
    }

    auto refDot8Way = [](const float* pa, const float* pb, size_t n) -> float {
        float acc0[4] = {0.0f, 0.0f, 0.0f, 0.0f};
        float acc1[4] = {0.0f, 0.0f, 0.0f, 0.0f};
        size_t i = 0u;
        for (; i + 8u <= n; i += 8u) {
            for (size_t lane = 0u; lane < 4u; ++lane) {
                const float p0 = pa[i + lane] * pb[i + lane];
                const float p1 = pa[i + 4u + lane] * pb[i + 4u + lane];
                acc0[lane] = acc0[lane] + p0;
                acc1[lane] = acc1[lane] + p1;
            }
        }
        for (; i + 4u <= n; i += 4u) {
            for (size_t lane = 0u; lane < 4u; ++lane) {
                const float p0 = pa[i + lane] * pb[i + lane];
                acc0[lane] = acc0[lane] + p0;
            }
        }
        const float t0 = acc0[0] + acc1[0];
        const float t1 = acc0[1] + acc1[1];
        const float t2 = acc0[2] + acc1[2];
        const float t3 = acc0[3] + acc1[3];
        float sum = (t0 + t1) + (t2 + t3);
        for (; i < n; ++i) {
            const float p = pa[i] * pb[i];
            sum = sum + p;
        }
        return sum;
    };

    const size_t lengths[] = {0u, 1u, 2u, 3u, 4u, 5u, 6u, 7u, 8u, 9u, 11u, 12u, 13u, 15u, 16u, 17u, 23u, 31u, 37u, 64u, 129u, 133u};
    for (size_t li = 0u; li < sizeof(lengths) / sizeof(lengths[0]); ++li) {
        const size_t n = lengths[li];
        for (size_t offA = 0u; offA < 4u; ++offA) {
            for (size_t offB = 0u; offB < 4u; ++offB) {
                const float got = bubbleMicroUNetDotPlaneForTest(a + offA, b + offB, n);
                const float ref = refDot8Way(a + offA, b + offB, n);
                uint32_t gotBits = 0u, refBits = 0u;
                memcpy(&gotBits, &got, sizeof(gotBits));
                memcpy(&refBits, &ref, sizeof(refBits));
                CHECK(gotBits == refBits,
                      "dotPlane 0-LSB mismatch at n=%zu offA=%zu offB=%zu: got=0x%08X (%.8g) ref=0x%08X (%.8g)",
                      n, offA, offB, gotBits, got, refBits, ref);
            }
        }
    }
    return true;
}

#if defined(BUBBLE_ENABLE_PTHREAD_POOL)
struct PoolShutdownWorkerCtx {
    const BubbleMicroUNetModelC* model;
    const float* input;
    const float* refSticker;
    size_t nPix;
    int32_t iterations;
    int32_t* startedCount;
    int32_t failed;
};

static void* poolShutdownTestThread(void* raw) {
    PoolShutdownWorkerCtx* ctx = static_cast<PoolShutdownWorkerCtx*>(raw);
    BubbleMicroUNetArenaC arena;
    bubbleMicroUNetArenaInit(&arena);
    float* out = static_cast<float*>(malloc(ctx->nPix * sizeof(float)));
    if (!out || bubbleMicroUNetArenaEnsureForModel(&arena, ctx->model) != BUBBLE_STATUS_OK) {
        ctx->failed = 1;
        free(out);
        bubbleMicroUNetArenaFree(&arena);
        return nullptr;
    }
    for (int32_t iter = 0; iter < ctx->iterations; ++iter) {
        if (iter == 0) {
            __atomic_fetch_add(ctx->startedCount, 1, __ATOMIC_ACQ_REL);
        }
        const BubbleStatusC st = bubbleMicroUNetForwardV4(
            ctx->model, &arena, ctx->input, out, nullptr, nullptr, nullptr, nullptr, nullptr, 0);
        if (st != BUBBLE_STATUS_OK || memcmp(out, ctx->refSticker, ctx->nPix * sizeof(float)) != 0) {
            ctx->failed = 1;
            break;
        }
    }
    free(out);
    bubbleMicroUNetArenaFree(&arena);
    return nullptr;
}
#endif

// 64. (v4.5.2 4-P1-2) Concurrent pthread pool shutdown + re-entrant single-threaded fallback
//     + idempotent second shutdown (MUST run last in main() since shutdown permanently retires pool).
static bool testV452PthreadPoolConcurrentShutdownReentrantSerialAndIdempotent() {
#if !defined(BUBBLE_ENABLE_PTHREAD_POOL)
    bubbleMicroUNetShutdownThreadPool();
    bubbleMicroUNetShutdownThreadPool();
    return true;
#else
    uint8_t* raw = nullptr;
    size_t rawSize = 0u;
    CHECK(buildSyntheticArch4Mabm(256, 8, 12, 16, 24, 32, 1, 12, 1, 5, 16, 4, 0, &raw, &rawSize),
          "build tiny arch=4 failed");

    BubbleMicroUNetModelC model;
    bubbleMicroUNetModelInit(&model);
    CHECK(bubbleMicroUNetModelLoad(&model, raw, rawSize) == BUBBLE_STATUS_OK, "load tiny arch=4 failed");
    free(raw);

    BubbleMicroUNetArenaC arena;
    bubbleMicroUNetArenaInit(&arena);
    CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK, "arena ensure failed");

    TestImage img;
    CHECK(img.init(256, 256, 240), "256x256 test img init failed");
    img.ellipse(128, 128, 60, 48, 15, 0);
    img.ellipse(128, 128, 55, 43, 250, 0);

    const size_t nPix = 256u * 256u;
    float* in5 = static_cast<float*>(malloc(5u * nPix * sizeof(float)));
    float* refOut = static_cast<float*>(malloc(nPix * sizeof(float)));
    float* checkOut = static_cast<float*>(malloc(nPix * sizeof(float)));
    CHECK(in5 && refOut && checkOut, "alloc failed");
    CHECK(bubbleBuildMicroUNetInputRgbaV4(img.rgba, img.stride, 256, 5, 128.0f, 128.0f, 0u, in5) == BUBBLE_STATUS_OK,
          "build 5-ch input failed");

    // 1T reference output.
    bubbleMicroUNetSetThreadCount(1);
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, refOut, nullptr, nullptr, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "1T reference forward failed");

    // Warm up 4T worker pool.
    bubbleMicroUNetSetThreadCount(4);
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, checkOut, nullptr, nullptr, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "4T warmup forward failed");
    CHECK(memcmp(refOut, checkOut, nPix * sizeof(float)) == 0, "4T warmup must match 1T 0-LSB");

    // Race 2 concurrent callers running forward passes against bubbleMicroUNetShutdownThreadPool().
    int32_t startedCount = 0;
    PoolShutdownWorkerCtx wCtx[2] = {
        {&model, in5, refOut, nPix, 5, &startedCount, 0},
        {&model, in5, refOut, nPix, 5, &startedCount, 0},
    };
    pthread_t threads[2];
    CHECK(pthread_create(&threads[0], nullptr, &poolShutdownTestThread, &wCtx[0]) == 0, "create thread 0 failed");
    CHECK(pthread_create(&threads[1], nullptr, &poolShutdownTestThread, &wCtx[1]) == 0, "create thread 1 failed");

    // Wait until at least one caller has started executing before invoking shutdown.
    while (__atomic_load_n(&startedCount, __ATOMIC_ACQUIRE) < 1) {
        struct timespec ts = {0, 500000L};  // 0.5ms
        nanosleep(&ts, nullptr);
    }
    bubbleMicroUNetShutdownThreadPool();

    CHECK(pthread_join(threads[0], nullptr) == 0, "join thread 0 failed");
    CHECK(pthread_join(threads[1], nullptr) == 0, "join thread 1 failed");
    CHECK(wCtx[0].failed == 0 && wCtx[1].failed == 0,
          "concurrent callers must complete with 0-LSB parity across pool shutdown");

    // Post-shutdown re-entrant call with 4T requested must transparently fall back to serial execution.
    memset(checkOut, 0, nPix * sizeof(float));
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, checkOut, nullptr, nullptr, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "post-shutdown re-entrant serial fallback failed");
    CHECK(memcmp(refOut, checkOut, nPix * sizeof(float)) == 0,
          "post-shutdown serial fallback must match 1T reference 0-LSB");

    // Idempotent second shutdown must not double-join, hang, or corrupt state.
    bubbleMicroUNetShutdownThreadPool();
    memset(checkOut, 0, nPix * sizeof(float));
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, checkOut, nullptr, nullptr, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "post-second-shutdown forward failed");
    CHECK(memcmp(refOut, checkOut, nPix * sizeof(float)) == 0,
          "post-second-shutdown forward must match 1T reference 0-LSB");

    free(in5);
    free(refOut);
    free(checkOut);
    bubbleMicroUNetArenaFree(&arena);
    bubbleMicroUNetModelFree(&model);
    return true;
#endif
}

// 64. (3A-c02/c21) Heavy bold black kanji inside white bubble keeps light polarity, escapes wide stroke tap,
//     and Stage-4 shaving leaves strictly enclosed interior thick bold text 100% solid (0 hollow holes).
static bool testThickBoldTextPolarityAndInteriorAlphaNoHollowHoles() {
    const int32_t S = 256;
    const size_t N = static_cast<size_t>(S) * static_cast<size_t>(S);

    // (A) Stage-3 autoDark + wide-stroke tap escape: white oval bubble (128,128, rx=76, ry=76) packed with
    //     giant bold black calligraphy bars (~60% dark interior, clean bright white inner rim shell).
    TestImage guide;
    CHECK(guide.init(S, S, 180), "c02 guide init failed");
    guide.ellipse(128, 128, 80, 80, 12, 0);
    guide.ellipse(128, 128, 76, 76, 252, 0);
    // Dense bold black strokes covering central interior while leaving a clean white inner shell.
    guide.fillRect(88, 84, 80, 26, 8);
    guide.fillRect(88, 118, 80, 26, 8);
    guide.fillRect(88, 152, 80, 22, 8);
    guide.fillRect(114, 78, 28, 100, 8);

    float* probIn = static_cast<float*>(malloc(N * sizeof(float)));
    float* probOut = static_cast<float*>(malloc(N * sizeof(float)));
    CHECK(probIn && probOut, "c02 prob alloc failed");
    for (int32_t y = 0; y < S; ++y) {
        for (int32_t x = 0; x < S; ++x) {
            const double dx = (static_cast<double>(x) - 128.0) / 76.0;
            const double dy = (static_cast<double>(y) - 128.0) / 76.0;
            probIn[static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x)] =
                (dx * dx + dy * dy <= 1.0) ? 0.90f : 0.02f;
        }
    }

    BubbleMaskBoundsC bnd{};
    // Tap dead-center (128, 128) right on top of the 28px-wide bold black central kanji stroke!
    const BubbleStatusC st = extractTightBubbleBoundsWithBarrierV4(
        probIn, nullptr, nullptr, guide.rgba, guide.stride, S, 0u, 2u,
        128.0f, 128.0f, 0.45f, 4, 1u, 0, 0, S, S, probOut, nullptr, &bnd);
    CHECK(st == BUBBLE_STATUS_OK, "c02 tap on thick bold black stroke must succeed, got st=%d", static_cast<int>(st));
    CHECK(bnd.isDarkBubble == 0u,
          "c02 white bubble packed with bold black text must preserve isDarkBubble=0 (not flip dark), got %u",
          static_cast<unsigned>(bnd.isDarkBubble));
    CHECK(bnd.minX <= 54 && bnd.maxX >= 200 && bnd.minY <= 54 && bnd.maxY >= 200,
          "c02 bounds truncated: [%d,%d]x[%d,%d]", bnd.minX, bnd.maxX, bnd.minY, bnd.maxY);

    // (B) Stage-4 HD cutout: interior 26x30px bold black kanji stroke surrounded by white bubble paper must
    //     suffer ZERO hollow transparent holes after Step 1 shaving + Guided Filter, while an external dark
    //     overhang touching outside the bubble rim still gets shaved cleanly.
    TestImage hd;
    CHECK(hd.init(S, S, 185), "c02 hd init failed");
    // External dark hair overhang immediately left of the bubble rim.
    hd.fillRect(28, 108, 30, 40, 10);
    hd.ellipse(128, 128, 74, 74, 12, 0);
    hd.ellipse(128, 128, 70, 70, 252, 0);
    // Interior thick bold black kanji (26x30px, well beyond the 16px morphological close radius!).
    hd.fillRect(115, 113, 26, 30, 8);

    // Give probIn a slight external spill into the hair overhang (to prove external shave still works)
    // and full interior probability across the bubble + bold kanji.
    for (int32_t y = 0; y < S; ++y) {
        for (int32_t x = 0; x < S; ++x) {
            const double dx = (static_cast<double>(x) - 128.0) / 72.0;
            const double dy = (static_cast<double>(y) - 128.0) / 72.0;
            const bool inBubble = (dx * dx + dy * dy <= 1.0);
            const bool inHairSpill = (x >= 44 && x < 58 && y >= 114 && y < 142);
            probIn[static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x)] =
                (inBubble || inHairSpill) ? 0.92f : 0.02f;
        }
    }

    float* guideLuma01 = static_cast<float*>(malloc(N * sizeof(float)));
    uint8_t* alphaOut = static_cast<uint8_t*>(malloc(N));
    CHECK(guideLuma01 != nullptr && alphaOut != nullptr, "c02 stage4 alloc failed");
    for (size_t i = 0; i < N; ++i) {
        guideLuma01[i] = static_cast<float>(hd.rgba[i * 4u]) / 255.0f;
    }
    CHECK(guidedFilterSnapMaskToNativeCrop(guideLuma01, probIn, S, S, 4, 1e-3f, alphaOut, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "c02 guidedFilter failed");
    const BubbleStatusC st4 = refineStickerAlphaStage4Dual(
        guideLuma01, probIn, nullptr, alphaOut, S, S, 0u, nullptr, nullptr);
    CHECK(st4 == BUBBLE_STATUS_OK, "c02 stage4 failed: %d", static_cast<int>(st4));
    free(guideLuma01);

    int32_t hollowKanjiPx = 0;
    for (int32_t y = 115; y < 141; ++y) {
        for (int32_t x = 117; x < 139; ++x) {
            if (alphaOut[static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x)] < 200u) {
                ++hollowKanjiPx;
            }
        }
    }
    CHECK(hollowKanjiPx == 0,
          "c02/c21: interior 26x30 bold black kanji must have 0 hollow alpha pixels, got %d",
          hollowKanjiPx);

    // Verify external dark hair overhang at x=46..50 was still shaved cleanly (alpha < 64).
    int32_t shavedHairPx = 0;
    for (int32_t y = 118; y < 138; ++y) {
        for (int32_t x = 45; x < 51; ++x) {
            if (alphaOut[static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x)] < 64u) {
                ++shavedHairPx;
            }
        }
    }
    CHECK(shavedHairPx >= 90,
          "c02: external dark hair overhang must still shave cleanly, got shaved=%d/120",
          shavedHairPx);

    free(alphaOut);
    free(probIn);
    free(probOut);
    return true;
}

// 65. (3A-c41) Conjoined twin-lobe bubble at S=384 with narrow bright open waist & noisy probNeckWall=0.56f
//     preserves right lobe & text intact (while true high-confidence pNeck=0.90f touching seam still cuts).
static bool testConjoinedBubbleRightLobePreservedAt384WithoutOvercut() {
    const int32_t S = 384;
    const size_t N = static_cast<size_t>(S) * static_cast<size_t>(S);

    TestImage guide;
    CHECK(guide.init(S, S, 180), "c41 guide init failed");
    // Left lobe centered at (130, 192), right lobe centered at (254, 192) with a bright open 5px waist channel.
    guide.ellipse(130, 192, 68, 76, 12, 0);
    guide.ellipse(254, 192, 68, 76, 12, 0);
    guide.ellipse(130, 192, 64, 72, 252, 0);
    guide.ellipse(254, 192, 64, 72, 252, 0);
    // Open bright diagonal/horizontal connecting corridor across x=184..200, y=189..195 (3~5px diagonal open neck).
    guide.fillRect(184, 189, 17, 7, 252);
    // Text inside both left and right lobes.
    guide.drawText(130, 192, 3, 2, 10, 14, 14, 6, 8);
    guide.drawText(254, 192, 3, 2, 10, 14, 14, 6, 8);

    float* probIn = static_cast<float*>(malloc(N * sizeof(float)));
    float* neckNoisy = static_cast<float*>(malloc(N * sizeof(float)));
    float* neckStrong = static_cast<float*>(malloc(N * sizeof(float)));
    float* probOut = static_cast<float*>(malloc(N * sizeof(float)));
    CHECK(probIn && neckNoisy && neckStrong && probOut, "c41 alloc failed");

    for (int32_t y = 0; y < S; ++y) {
        for (int32_t x = 0; x < S; ++x) {
            const size_t i = static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x);
            const double d1x = (static_cast<double>(x) - 130.0) / 65.0;
            const double d1y = (static_cast<double>(y) - 192.0) / 73.0;
            const double d2x = (static_cast<double>(x) - 254.0) / 65.0;
            const double d2y = (static_cast<double>(y) - 192.0) / 73.0;
            const bool inL1 = (d1x * d1x + d1y * d1y <= 1.0);
            const bool inL2 = (d2x * d2x + d2y * d2y <= 1.0);
            const bool inWaist = (x >= 184 && x < 201 && y >= 189 && y < 196);
            probIn[i] = (inL1 || inL2 || inWaist) ? 0.90f : 0.02f;
            const bool atSeamBand = (x >= 190 && x <= 194 && y >= 160 && y <= 224);
            neckNoisy[i] = atSeamBand ? 0.56f : 0.02f;
            neckStrong[i] = atSeamBand ? 0.90f : 0.02f;
        }
    }

    // (A) Moderate noisy probNeckWall=0.56f over clean bright open waist -> BOTH lobes preserved!
    BubbleMaskBoundsC bndOpen{};
    const BubbleStatusC stOpen = extractTightBubbleBoundsWithBarrierV4(
        probIn, nullptr, neckNoisy, guide.rgba, guide.stride, S, 0u, 0u,
        130.0f, 192.0f, 0.45f, 4, 1u, 0, 0, S, S, probOut, nullptr, &bndOpen);
    CHECK(stOpen == BUBBLE_STATUS_OK, "c41 open conjoined waist failed: %d", static_cast<int>(stOpen));
    CHECK(bndOpen.maxX >= 310,
          "c41 conjoined bubble right lobe must stay intact across bright open waist (maxX>=310), got maxX=%d",
          bndOpen.maxX);

    // (B) True high-confidence touching-pair neck wall (probNeckWall=0.90f) -> cleanly separates left lobe only!
    BubbleMaskBoundsC bndCut{};
    const BubbleStatusC stCut = extractTightBubbleBoundsWithBarrierV4(
        probIn, nullptr, neckStrong, guide.rgba, guide.stride, S, 0u, 0u,
        130.0f, 192.0f, 0.45f, 4, 1u, 0, 0, S, S, probOut, nullptr, &bndCut);
    CHECK(stCut == BUBBLE_STATUS_OK, "c41 strong seam cut failed: %d", static_cast<int>(stCut));
    CHECK(bndCut.maxX <= 202,
          "c41 true strong probNeckWall=0.90f must still cut right lobe cleanly (maxX<=202), got maxX=%d",
          bndCut.maxX);

    free(probIn);
    free(neckNoisy);
    free(neckStrong);
    free(probOut);
    return true;
}

// 66. (3A-C4/C6) Negative black-hair specular ribbons & scattered woods/twigs on bright sky
//     are rejected by Stage-1 detectDarkBubbles and detectLocalBubbleRgba Tier-2.
static bool testNegativeBlackHairAndWoodsRejectedByStage1AndTier2() {
    // (A) Black hair mass with 5 razor-thin horizontal specular ribbons (aspect ~7.5) and tiny pinpricks
    //     on white paper -> must produce 0 dark-bubble false positives.
    TestImage hairImg;
    CHECK(hairImg.init(640, 800, 248), "C4/C6 hair init failed");
    hairImg.ellipse(320, 400, 120, 140, 14, 0);
    // Razor-thin horizontal shine ribbons (aspect 22/3 = 7.33 > 5.5) + tiny 2x2 pinpricks (< 0.8% area).
    hairImg.fillRect(250, 340, 22, 3, 245);
    hairImg.fillRect(300, 360, 24, 3, 245);
    hairImg.fillRect(280, 395, 21, 3, 245);
    hairImg.fillRect(330, 420, 23, 3, 245);
    hairImg.fillRect(265, 450, 20, 3, 245);
    hairImg.fillRect(310, 380, 2, 2, 245);
    hairImg.fillRect(325, 405, 2, 2, 245);
    hairImg.fillRect(295, 430, 2, 2, 245);

    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    cfg.scoreThreshold = 0.36f;
    BubbleCandidateC out[16];
    int32_t count = 0;
    CHECK(detectBubblesRgba(hairImg.rgba, hairImg.width, hairImg.height, hairImg.stride,
                            640.0f, 800.0f, &cfg, out, 16, &count, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "C4/C6 hair detect failed");
    CHECK(count == 0,
          "C4/C6 black hair mass with specular shine ribbons must yield 0 bubbles, got %d",
          count);

    // (B) Scattered woods / twigs / leaves of chaotic sizes around tap on bright sky ->
    //     detectLocalBubbleRgba(allowFallback=0) must return NOT_FOUND (never trigger Tier-2!).
    TestImage woodsImg;
    CHECK(woodsImg.init(640, 800, 248), "C4/C6 woods init failed");
    // Sparse scattered twigs/specks around (320, 400) with heterogeneous heights & tap outside cluster.
    woodsImg.fillRect(252, 336, 3, 28, 15);
    woodsImg.fillRect(274, 342, 4, 4, 15);
    woodsImg.fillRect(362, 345, 3, 32, 15);
    woodsImg.fillRect(378, 360, 4, 5, 15);
    woodsImg.fillRect(256, 444, 5, 4, 15);
    woodsImg.fillRect(370, 448, 3, 26, 15);

    BubbleLocalConfigC localCfg = bubbleLocalConfigDefault();
    localCfg.allowFallback = 0u;
    BubbleCandidateC localCand{};
    const BubbleStatusC stWoods = detectLocalBubbleRgba(
        woodsImg.rgba, woodsImg.width, woodsImg.height, woodsImg.stride,
        640.0f, 800.0f, 320.0f, 400.0f, &localCfg, &localCand, nullptr, nullptr);
    CHECK(stWoods == BUBBLE_STATUS_NOT_FOUND,
          "C4/C6 scattered woods/twigs around blank sky tap must return NOT_FOUND, got st=%d (score=%.2f)",
          static_cast<int>(stWoods), localCand.score);

    return true;
}

static inline float refExpfCw6Host(float x) {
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

static inline float refSiluHost(float x) {
    if (!isfinite(x)) return NAN;
    if (x <= -80.0f) return 0.0f;
    if (x >= 80.0f) return 80.0f;
    return x / (1.0f + refExpfCw6Host(-x));
}

static inline float refSigmoidHost(float x) {
    if (!isfinite(x)) return NAN;
    if (x <= -80.0f) return 0.0f;
    if (x >= 80.0f) return 1.0f;
    return 1.0f / (1.0f + refExpfCw6Host(-x));
}

static uint32_t floatUlpDiffHost(float a, float b) {
    uint32_t ua = 0u, ub = 0u;
    memcpy(&ua, &a, sizeof(ua));
    memcpy(&ub, &b, sizeof(ub));
    if (ua == ub) return 0u;
    const uint32_t ia = (ua & 0x80000000u) ? (0x80000000u - ua) : (ua + 0x80000000u);
    const uint32_t ib = (ub & 0x80000000u) ? (0x80000000u - ub) : (ub + 0x80000000u);
    return (ia > ib) ? (ia - ib) : (ib - ia);
}

// 67. 1x1 pointwise L1-Strip + 4ocx8px register microkernel 0-ULP bitwise parity vs naive scalar reference
//     across odd/even inC, oc%4 & planeN%8 & planeN%48 tails, large-weight loop order, segmented inputs,
//     packed/unpacked weights, 1T/4T, and all 5 activation modes (0..4).
static bool testWaveA1Pw1x1L1StripReg4x8ZeroUlpParity() {
    struct PwCase {
        int32_t c0;
        int32_t c1;
        int32_t c2;
        int32_t outC;
        size_t planeN;
        int32_t mode;
    };
    const PwCase cases[] = {
        {1, 0, 0, 3, 17u, 0},
        {5, 0, 0, 3, 64u, 2},
        {13, 0, 0, 4, 48u, 3},
        {13, 0, 0, 7, 100u, 1},
        {32, 0, 0, 20, 144u, 4},
        {57, 0, 0, 24, 576u, 0},
        {24, 20, 5, 24, 144u, 0},
        {16, 11, 5, 32, 97u, 1},
        {32, 0, 0, 64, 64u, 3},
        {256, 0, 0, 261, 55u, 4},  // Exercises largeWeights (oc*inC > 65536) + oc%4 & planeN%8 tails
    };

    uint32_t rng = 0x51A7F00Du;
    auto nextRandF = [&]() -> float {
        rng = rng * 1664525u + 1013904223u;
        return (static_cast<float>((rng >> 8) & 0xFFFFFFu) / 16777215.0f - 0.5f) * 0.75f;
    };

    for (size_t ci = 0u; ci < sizeof(cases) / sizeof(cases[0]); ++ci) {
        const PwCase& tc = cases[ci];
        const int32_t inC = tc.c0 + tc.c1 + tc.c2;
        const size_t planeN = tc.planeN;
        const bool needRes = (tc.mode == 1 || tc.mode == 4);

        float* seg0 = static_cast<float*>(malloc(static_cast<size_t>(tc.c0) * planeN * sizeof(float)));
        float* seg1 = (tc.c1 > 0) ? static_cast<float*>(malloc(static_cast<size_t>(tc.c1) * planeN * sizeof(float))) : nullptr;
        float* seg2 = (tc.c2 > 0) ? static_cast<float*>(malloc(static_cast<size_t>(tc.c2) * planeN * sizeof(float))) : nullptr;
        float* resX = needRes ? static_cast<float*>(malloc(static_cast<size_t>(tc.outC) * planeN * sizeof(float))) : nullptr;
        float* pwW = static_cast<float*>(malloc(static_cast<size_t>(tc.outC) * static_cast<size_t>(inC) * sizeof(float)));
        float* pwB = static_cast<float*>(malloc(static_cast<size_t>(tc.outC) * sizeof(float)));
        float* refOut = static_cast<float*>(malloc(static_cast<size_t>(tc.outC) * planeN * sizeof(float)));
        float* gotOut = static_cast<float*>(malloc(static_cast<size_t>(tc.outC) * planeN * sizeof(float)));
        CHECK(seg0 && (tc.c1 == 0 || seg1) && (tc.c2 == 0 || seg2) &&
                  (!needRes || resX) && pwW && pwB && refOut && gotOut,
              "pw case %zu alloc failed", ci);

        for (size_t i = 0u; i < static_cast<size_t>(tc.c0) * planeN; ++i) seg0[i] = nextRandF();
        for (size_t i = 0u; i < static_cast<size_t>(tc.c1) * planeN; ++i) seg1[i] = nextRandF();
        for (size_t i = 0u; i < static_cast<size_t>(tc.c2) * planeN; ++i) seg2[i] = nextRandF();
        if (needRes) {
            for (size_t i = 0u; i < static_cast<size_t>(tc.outC) * planeN; ++i) resX[i] = nextRandF();
        }
        for (size_t i = 0u; i < static_cast<size_t>(tc.outC) * static_cast<size_t>(inC); ++i) pwW[i] = nextRandF();
        for (int32_t oc = 0; oc < tc.outC; ++oc) pwB[oc] = nextRandF();

        // Exact naive scalar reference in strict ic = 0..inC-1 non-FMA order.
        for (int32_t oc = 0; oc < tc.outC; ++oc) {
            const float* wRow = pwW + static_cast<size_t>(oc) * static_cast<size_t>(inC);
            float* rDst = refOut + static_cast<size_t>(oc) * planeN;
            const float* rRes = needRes ? (resX + static_cast<size_t>(oc) * planeN) : nullptr;
            const float bias = pwB[oc];
            for (size_t p = 0u; p < planeN; ++p) {
                float acc = bias;
                for (int32_t ic = 0; ic < inC; ++ic) {
                    float sVal = 0.0f;
                    if (ic < tc.c0) {
                        sVal = seg0[static_cast<size_t>(ic) * planeN + p];
                    } else if (ic < tc.c0 + tc.c1) {
                        sVal = seg1[static_cast<size_t>(ic - tc.c0) * planeN + p];
                    } else {
                        sVal = seg2[static_cast<size_t>(ic - tc.c0 - tc.c1) * planeN + p];
                    }
                    const float prod = sVal * wRow[ic];
                    acc = acc + prod;
                }
                if (tc.mode == 1) {
                    rDst[p] = refSiluHost(rRes[p] + acc);
                } else if (tc.mode == 2) {
                    rDst[p] = refSigmoidHost(acc);
                } else if (tc.mode == 3) {
                    rDst[p] = acc;
                } else if (tc.mode == 4) {
                    rDst[p] = rRes[p] + acc;
                } else {
                    rDst[p] = refSiluHost(acc);
                }
            }
        }

        const int32_t threadCounts[2] = {1, 4};
        for (int32_t ti = 0; ti < 2; ++ti) {
            bubbleMicroUNetSetThreadCount(threadCounts[ti]);
            for (uint8_t packed = 0u; packed <= 1u; ++packed) {
                memset(gotOut, 0xCC, static_cast<size_t>(tc.outC) * planeN * sizeof(float));
                const BubbleStatusC st = bubbleMicroUNetRunPw1x1ForTest(
                    seg0, tc.c0, seg1, tc.c1, seg2, tc.c2, resX,
                    tc.outC, planeN, pwW, pwB, tc.mode, packed, gotOut);
                CHECK(st == BUBBLE_STATUS_OK,
                      "pw case %zu (T=%d packed=%u) failed: st=%d",
                      ci, threadCounts[ti], static_cast<unsigned>(packed), static_cast<int>(st));
                uint32_t maxUlp = 0u;
                size_t firstBad = 0u;
                const size_t total = static_cast<size_t>(tc.outC) * planeN;
                for (size_t i = 0u; i < total; ++i) {
                    const uint32_t u = floatUlpDiffHost(gotOut[i], refOut[i]);
                    if (u > maxUlp) {
                        maxUlp = u;
                        firstBad = i;
                    }
                }
                CHECK(maxUlp == 0u,
                      "pw case %zu (inC=%d outC=%d hw=%zu mode=%d T=%d packed=%u) ULP mismatch=%u at %zu (got=%.9g ref=%.9g)",
                      ci, inC, tc.outC, planeN, tc.mode, threadCounts[ti],
                      static_cast<unsigned>(packed), maxUlp, firstBad, gotOut[firstBad], refOut[firstBad]);
            }
        }

        free(seg0);
        free(seg1);
        free(seg2);
        free(resX);
        free(pwW);
        free(pwB);
        free(refOut);
        free(gotOut);
    }

    bubbleMicroUNetSetThreadCount(1);
    return true;
}

// 68. Dual-tier v4-Web-Fast (S=320, cb=416) & v4-App-Pro (S=384, cb=624) header/load/arena/forward
//     1T vs 4T 0-LSB parity smoke + native 1T/4T micro-benchmark (including production .mabm when present).
static bool testWaveA1DualTierWebFastAndAppProSmokeAndBench() {
    struct TierSpec {
        const char* name;
        uint32_t S;
        uint16_t c0, c1, c2, c3, cb, nBot, cr, outCh, inCh, dAttn, numHeads, quantMode;
    };
    const TierSpec tiers[2] = {
        {"v4-Web-Fast", 320u, 24u, 36u, 80u, 176u, 416u, 4u, 24u, 3u, 5u, 96u, 4u, 1u},
        {"v4-App-Pro", 384u, 28u, 48u, 112u, 256u, 624u, 4u, 32u, 3u, 5u, 128u, 8u, 1u},
    };

    for (int32_t t = 0; t < 2; ++t) {
        const TierSpec& sp = tiers[t];
        uint8_t* raw = nullptr;
        size_t rawSize = 0u;
        CHECK(buildSyntheticArch4Mabm(sp.S, sp.c0, sp.c1, sp.c2, sp.c3, sp.cb,
                                      sp.nBot, sp.cr, sp.outCh, sp.inCh, sp.dAttn, sp.numHeads,
                                      sp.quantMode, &raw, &rawSize),
              "%s buildSyntheticArch4Mabm failed", sp.name);

        BubbleMicroUNetModelC model;
        bubbleMicroUNetModelInit(&model);
        CHECK(bubbleMicroUNetModelLoad(&model, raw, rawSize) == BUBBLE_STATUS_OK && model.loaded == 1u,
              "%s model load failed", sp.name);
        CHECK(model.weightsPacked4 != nullptr, "%s weightsPacked4 must be allocated on load", sp.name);
        free(raw);

        BubbleMicroUNetArenaC arena;
        bubbleMicroUNetArenaInit(&arena);
        CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK,
              "%s arena ensure failed", sp.name);
        CHECK(arena.stripBuf != nullptr && arena.stripCap > 0u,
              "%s arena stripBuf must be allocated", sp.name);

        TestImage img;
        CHECK(img.init(static_cast<int32_t>(sp.S), static_cast<int32_t>(sp.S), 230), "%s img init failed", sp.name);
        const int32_t mid = static_cast<int32_t>(sp.S) / 2;
        img.ellipse(mid, mid, mid / 2, mid / 2 - 8, 12, 0);
        img.ellipse(mid, mid, mid / 2 - 5, mid / 2 - 13, 252, 0);
        img.drawText(mid, mid, 3, 3, 10, 18);

        const size_t nPix = static_cast<size_t>(sp.S) * static_cast<size_t>(sp.S);
        float* in5 = static_cast<float*>(malloc(5u * nPix * sizeof(float)));
        float* s1 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* r1 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* n1 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* s4 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* r4 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* n4 = static_cast<float*>(malloc(nPix * sizeof(float)));
        CHECK(in5 && s1 && r1 && n1 && s4 && r4 && n4, "%s io alloc failed", sp.name);

        CHECK(bubbleBuildMicroUNetInputRgbaV4(
                  img.rgba, img.stride, static_cast<int32_t>(sp.S), 5,
                  static_cast<float>(mid), static_cast<float>(mid), 0u, in5) == BUBBLE_STATUS_OK,
              "%s input build failed", sp.name);

        bubbleMicroUNetSetThreadCount(1);
        const double t1Start = nowMs();
        CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s1, r1, n1, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "%s 1T forward failed", sp.name);
        const double t1Ms = nowMs() - t1Start;

        bubbleMicroUNetSetThreadCount(4);
        const double t4Start = nowMs();
        CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s4, r4, n4, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "%s 4T forward failed", sp.name);
        const double t4Ms = nowMs() - t4Start;

        CHECK(memcmp(s1, s4, nPix * sizeof(float)) == 0 &&
                  memcmp(r1, r4, nPix * sizeof(float)) == 0 &&
                  memcmp(n1, n4, nPix * sizeof(float)) == 0,
              "%s 1T vs 4T output must be 0-LSB identical", sp.name);
        for (size_t i = 0u; i < nPix; ++i) {
            CHECK(isfinite(s1[i]) && s1[i] >= 0.0f && s1[i] <= 1.0f &&
                      isfinite(r1[i]) && r1[i] >= 0.0f && r1[i] <= 1.0f &&
                      isfinite(n1[i]) && n1[i] >= 0.0f && n1[i] <= 1.0f,
                  "%s non-finite/out-of-range output at %zu", sp.name, i);
        }
        printf("  [TIER-BENCH] %s (S=%u, bytes=%zu, W=%u): 1T=%.2f ms, 4T=%.2f ms\n",
               sp.name, sp.S, rawSize, model.weightCount, t1Ms, t4Ms);

        free(in5);
        free(s1);
        free(r1);
        free(n1);
        free(s4);
        free(r4);
        free(n4);
        bubbleMicroUNetArenaFree(&arena);
        bubbleMicroUNetModelFree(&model);
    }

    // Optional production .mabm dual-tier benchmark & 1T/4T 0-LSB parity when run from repo root.
    const char* prodPaths[2] = {
        "web/reader/public/models/bubble_micro_unet_v2.mabm",
        "android/app/src/standard/assets/bubble_micro_unet_v2.mabm",
    };
    const char* prodLabels[2] = {"prod-web-fast", "prod-app-pro"};
    for (int pi = 0; pi < 2; ++pi) {
        FILE* fp = fopen(prodPaths[pi], "rb");
        if (!fp) {
            continue;
        }
        fseek(fp, 0, SEEK_END);
        const long fsz = ftell(fp);
        fseek(fp, 0, SEEK_SET);
        if (fsz > 64 && fsz < 16 * 1024 * 1024) {
            uint8_t* raw = static_cast<uint8_t*>(malloc(static_cast<size_t>(fsz)));
            if (raw && fread(raw, 1u, static_cast<size_t>(fsz), fp) == static_cast<size_t>(fsz)) {
                BubbleMicroUNetModelC prod;
                bubbleMicroUNetModelInit(&prod);
                CHECK(bubbleMicroUNetModelLoad(&prod, raw, static_cast<size_t>(fsz)) == BUBBLE_STATUS_OK,
                      "production .mabm load failed");
                BubbleMicroUNetArenaC arena;
                bubbleMicroUNetArenaInit(&arena);
                CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &prod) == BUBBLE_STATUS_OK,
                      "production .mabm arena failed");
                const int32_t S = static_cast<int32_t>(prod.inputSize);
                const size_t nPix = static_cast<size_t>(S) * static_cast<size_t>(S);
                TestImage img;
                CHECK(img.init(S, S, 230), "prod img init failed");
                img.ellipse(S / 2, S / 2, S / 4, S / 4, 12, 0);
                img.ellipse(S / 2, S / 2, S / 4 - 4, S / 4 - 4, 252, 0);
                float* inBuf = static_cast<float*>(malloc(static_cast<size_t>(prod.inChannels) * nPix * sizeof(float)));
                float* o1 = static_cast<float*>(malloc(nPix * sizeof(float)));
                float* o4 = static_cast<float*>(malloc(nPix * sizeof(float)));
                CHECK(inBuf && o1 && o4, "prod io alloc failed");
                CHECK(bubbleBuildMicroUNetInputRgbaV4(
                          img.rgba, img.stride, S, static_cast<int32_t>(prod.inChannels),
                          static_cast<float>(S / 2), static_cast<float>(S / 2), 0u, inBuf) == BUBBLE_STATUS_OK,
                      "prod input build failed");

                bubbleMicroUNetSetThreadCount(1);
#if !defined(MA_BUBBLE_HAS_ASAN)
                CHECK(bubbleMicroUNetForwardV4(&prod, &arena, inBuf, o1, nullptr, nullptr, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
                      "prod 1T warmup failed");
#endif
                const double p1Start = nowMs();
                CHECK(bubbleMicroUNetForwardV4(&prod, &arena, inBuf, o1, nullptr, nullptr, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
                      "prod 1T bench failed");
                const double p1Ms = nowMs() - p1Start;

                bubbleMicroUNetSetThreadCount(4);
#if !defined(MA_BUBBLE_HAS_ASAN)
                CHECK(bubbleMicroUNetForwardV4(&prod, &arena, inBuf, o4, nullptr, nullptr, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
                      "prod 4T warmup failed");
#endif
                const double p4Start = nowMs();
                CHECK(bubbleMicroUNetForwardV4(&prod, &arena, inBuf, o4, nullptr, nullptr, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
                      "prod 4T bench failed");
                const double p4Ms = nowMs() - p4Start;

                CHECK(memcmp(o1, o4, nPix * sizeof(float)) == 0, "production .mabm 1T vs 4T must be 0-LSB identical");
                printf("  [TIER-BENCH] %s (S=%d, bytes=%ld, W=%u): 1T=%.2f ms, 4T=%.2f ms\n",
                       prodLabels[pi], S, fsz, prod.weightCount, p1Ms, p4Ms);
                free(inBuf);
                free(o1);
                free(o4);
                bubbleMicroUNetArenaFree(&arena);
                bubbleMicroUNetModelFree(&prod);
            }
            free(raw);
        }
        fclose(fp);
    }

    bubbleMicroUNetSetThreadCount(1);
    return true;
}

// 69. Color Page Chroma Barrier (P95(cMag) >= 28) seals isoluminant color bubbles in ch4 & ch3,
//     rescues darker colored bubbles (luma < 192) in ch3, and keeps pure B&W pages 0-LSB identical.
static bool testWaveA1ColorPageChromaBarrierAndBwZeroLsb() {
    const int32_t S = 256;
    const size_t N = static_cast<size_t>(S) * static_cast<size_t>(S);
    float* in5 = static_cast<float*>(malloc(5u * N * sizeof(float)));
    uint8_t* lumaBuf = static_cast<uint8_t*>(malloc(N));
    uint8_t* dilBuf = static_cast<uint8_t*>(malloc(N));
    uint8_t* closedBuf = static_cast<uint8_t*>(malloc(N));
    float* ch4LumaOnly = static_cast<float*>(malloc(N * sizeof(float)));
    CHECK(in5 && lumaBuf && dilBuf && closedBuf && ch4LumaOnly, "chroma test alloc failed");

    auto extractLumaFixed = [&](const TestImage& img, uint8_t inv) {
        for (int32_t y = 0; y < S; ++y) {
            const uint8_t* row = img.rgba + static_cast<size_t>(y) * static_cast<size_t>(img.stride);
            for (int32_t x = 0; x < S; ++x) {
                int32_t r = row[x * 4 + 0];
                int32_t g = row[x * 4 + 1];
                int32_t b = row[x * 4 + 2];
                if (inv) {
                    r = 255 - r;
                    g = 255 - g;
                    b = 255 - b;
                }
                lumaBuf[static_cast<size_t>(y) * static_cast<size_t>(S) + static_cast<size_t>(x)] =
                    static_cast<uint8_t>((54 * r + 183 * g + 19 * b + 128) >> 8);
            }
        }
    };

    // Part A: Pure B&W manga page (P95(cMag) == 0 < 28) -> 0-LSB exact parity with luma-only geodesic ch4.
    {
        TestImage bw;
        CHECK(bw.init(S, S, 180), "bw init failed");
        bw.ellipse(128, 128, 62, 54, 14, 0);
        bw.ellipse(128, 128, 58, 50, 250, 0);
        bw.drawText(128, 128, 3, 3, 12, 12);
        for (uint8_t inv = 0u; inv <= 1u; ++inv) {
            extractLumaFixed(bw, inv);
            CHECK(bubbleBuildMicroUNetInputRgbaV4(bw.rgba, bw.stride, S, 5, 128.0f, 128.0f, inv, in5) == BUBBLE_STATUS_OK,
                  "bw inv=%u input build failed", inv);
            bubbleComputeCornerSafeGeodesicCh4(lumaBuf, dilBuf, closedBuf, ch4LumaOnly, static_cast<uint32_t>(S), 128, 128);
            CHECK(memcmp(in5 + 4u * N, ch4LumaOnly, N * sizeof(float)) == 0,
                  "bw inv=%u ch4 must remain 0-LSB identical on B&W page", inv);
        }
    }

    // Part B: Isoluminant pink bubble RGB=(255,224,236) (luma=231 >= 220, cMag=43) on equal-luma sage bg
    //         RGB=(218,240,228) (luma=234 >= 220, cMag=34, |dCg|=77) with zero black outline.
    {
        TestImage iso;
        CHECK(iso.init(S, S, 232), "iso init failed");
        for (int32_t y = 0; y < S; ++y) {
            for (int32_t x = 0; x < S; ++x) {
                const int32_t dx = x - 128;
                const int32_t dy = y - 128;
                const bool inBubble = (dx * dx + dy * dy <= 64 * 64);
                if (inBubble) {
                    iso.setPixel(x, y, 255u, 224u, 236u, 255u);
                } else {
                    iso.setPixel(x, y, 218u, 240u, 228u, 255u);
                }
            }
        }
        extractLumaFixed(iso, 0u);
        bubbleComputeCornerSafeGeodesicCh4(lumaBuf, dilBuf, closedBuf, ch4LumaOnly, static_cast<uint32_t>(S), 128, 128);
        CHECK(bubbleBuildMicroUNetInputRgbaV4(iso.rgba, iso.stride, S, 5, 128.0f, 128.0f, 0u, in5) == BUBBLE_STATUS_OK,
              "isoluminant color bubble input build failed");

        const float* ch3 = in5 + 3u * N;
        const float* ch4 = in5 + 4u * N;
        const size_t idxIn = 128u * static_cast<size_t>(S) + 158u;       // 30px from center (inside bubble)
        const size_t idxJustIn = 128u * static_cast<size_t>(S) + 184u;   // 8px inside r=64 border
        const size_t idxJustOut = 128u * static_cast<size_t>(S) + 200u;  // 8px outside r=64 border
        const size_t idxOut = 128u * static_cast<size_t>(S) + 220u;      // 28px outside r=64 border

        // Without chroma barrier, luma-only ch4 decays smoothly with Euclidean distance across the isoluminant border.
        const float lumaDrop = ch4LumaOnly[idxJustIn] - ch4LumaOnly[idxJustOut];
        const float chromaDrop = ch4[idxJustIn] - ch4[idxJustOut];
        CHECK(ch4LumaOnly[idxJustOut] > 0.42f && lumaDrop < 0.12f,
              "luma-only ch4 baseline should leak smoothly across isoluminant border (out=%.3f, drop=%.3f)",
              ch4LumaOnly[idxJustOut], lumaDrop);
        // With chroma barrier, ch4 stays intact inside the pink bubble and drops sharply across the border.
        CHECK(ch4[idxIn] >= 0.65f && fabsf(ch4[idxIn] - ch4LumaOnly[idxIn]) < 0.01f,
              "chroma barrier ch4 inside pink bubble must stay intact (got %.3f vs luma %.3f)",
              ch4[idxIn], ch4LumaOnly[idxIn]);
        CHECK(chromaDrop > lumaDrop * 2.0f && ch4[idxJustOut] < ch4LumaOnly[idxJustOut] - 0.12f,
              "chroma barrier ch4 must drop sharply across isoluminant border (chromaOut=%.3f vs lumaOut=%.3f, drop=%.3f vs %.3f)",
              ch4[idxJustOut], ch4LumaOnly[idxJustOut], chromaDrop, lumaDrop);
        // ch3 cavity hint fires inside the pink bubble (+BUBBLE_MABM_TAP_WEIGHT_CAV) and stays off outside.
        const float gNear = 2.0f * BUBBLE_MABM_TAP_SIGMA_NEAR * BUBBLE_MABM_TAP_SIGMA_NEAR;
        const float gFar = 2.0f * BUBBLE_MABM_TAP_SIGMA_FAR * BUBBLE_MABM_TAP_SIGMA_FAR;
        const float gaussIn = BUBBLE_MABM_TAP_WEIGHT_NEAR * expf(-(30.0f * 30.0f) / gNear) +
                              BUBBLE_MABM_TAP_WEIGHT_FAR * expf(-(30.0f * 30.0f) / gFar);
        const float gaussOut = BUBBLE_MABM_TAP_WEIGHT_NEAR * expf(-(92.0f * 92.0f) / gNear) +
                               BUBBLE_MABM_TAP_WEIGHT_FAR * expf(-(92.0f * 92.0f) / gFar);
        CHECK(ch3[idxIn] >= gaussIn + BUBBLE_MABM_TAP_WEIGHT_CAV - 0.02f,
              "color ch3 inside pink bubble must receive cavity boost (got %.3f, expected >= %.3f)",
              ch3[idxIn], gaussIn + BUBBLE_MABM_TAP_WEIGHT_CAV - 0.02f);
        CHECK(ch3[idxOut] <= gaussOut + 0.01f,
              "color ch3 outside pink bubble must not receive cavity boost (got %.3f vs gauss %.3f)",
              ch3[idxOut], gaussOut);
    }

    // Part C: Darker colored bubble RGB=(240,175,120) (luma=185 < 192) on teal bg RGB=(120,185,210)
    //         (luma=173 < 192): color-page ch3 (luma >= 140) detects the colored bubble cavity cleanly.
    {
        TestImage darkColor;
        CHECK(darkColor.init(S, S, 180), "darkColor init failed");
        for (int32_t y = 0; y < S; ++y) {
            for (int32_t x = 0; x < S; ++x) {
                const int32_t dx = x - 128;
                const int32_t dy = y - 128;
                if (dx * dx + dy * dy <= 58 * 58) {
                    darkColor.setPixel(x, y, 240u, 175u, 120u, 255u);
                } else {
                    darkColor.setPixel(x, y, 120u, 185u, 210u, 255u);
                }
            }
        }
        CHECK(bubbleBuildMicroUNetInputRgbaV4(darkColor.rgba, darkColor.stride, S, 5, 128.0f, 128.0f, 0u, in5) == BUBBLE_STATUS_OK,
              "darker colored bubble input build failed");
        const float* ch3 = in5 + 3u * N;
        const size_t idxIn = 128u * static_cast<size_t>(S) + 168u;   // 40px from center (inside bubble)
        const size_t idxOut = 128u * static_cast<size_t>(S) + 216u;  // 88px from center (outside bubble)
        const float gNear = 2.0f * BUBBLE_MABM_TAP_SIGMA_NEAR * BUBBLE_MABM_TAP_SIGMA_NEAR;
        const float gFar = 2.0f * BUBBLE_MABM_TAP_SIGMA_FAR * BUBBLE_MABM_TAP_SIGMA_FAR;
        const float gaussIn = BUBBLE_MABM_TAP_WEIGHT_NEAR * expf(-(40.0f * 40.0f) / gNear) +
                              BUBBLE_MABM_TAP_WEIGHT_FAR * expf(-(40.0f * 40.0f) / gFar);
        const float gaussOut = BUBBLE_MABM_TAP_WEIGHT_NEAR * expf(-(88.0f * 88.0f) / gNear) +
                               BUBBLE_MABM_TAP_WEIGHT_FAR * expf(-(88.0f * 88.0f) / gFar);
        CHECK(ch3[idxIn] >= gaussIn + BUBBLE_MABM_TAP_WEIGHT_CAV - 0.02f,
              "darker colored bubble (luma=185) ch3 must get cavity boost (got %.3f, expected >= %.3f)",
              ch3[idxIn], gaussIn + BUBBLE_MABM_TAP_WEIGHT_CAV - 0.02f);
        CHECK(ch3[idxOut] <= gaussOut + 0.01f,
              "outside darker colored bubble ch3 must not get cavity boost (got %.3f vs gauss %.3f)",
              ch3[idxOut], gaussOut);

        // Also verify invertLuma=1 stays finite in [0, 1] on color pages.
        CHECK(bubbleBuildMicroUNetInputRgbaV4(darkColor.rgba, darkColor.stride, S, 5, 128.0f, 128.0f, 1u, in5) == BUBBLE_STATUS_OK,
              "darker colored bubble inv=1 failed");
        for (size_t i = 0u; i < 5u * N; ++i) {
            CHECK(isfinite(in5[i]) && in5[i] >= 0.0f && in5[i] <= 1.0f,
                  "color inv=1 in5[%zu] out of [0,1]: %f", i, in5[i]);
        }
    }

    free(in5);
    free(lumaBuf);
    free(dilBuf);
    free(closedBuf);
    free(ch4LumaOnly);
    return true;
}

// ---------------------------------------------------------------------------
// 70. M2-P1-Quality: Bubble Sticker 3D Edge Metrics (RoiBorderClipPixels == 0,
//     RimDarkBleedRatio <= 0.025, ContourJaggednessTV) + +/-5px 5-point tap
//     jitter pairwise IoU >= 0.90 across 4 morphologies (round, tall ellipse,
//     conjoined double bubble with thin neck, spiky burst/explosion).
// ---------------------------------------------------------------------------

static size_t queryBubbleAllocatedBytes() {
#if defined(MA_BUBBLE_HAS_ASAN)
    return __sanitizer_get_current_allocated_bytes();
#elif defined(__GLIBC__)
    return mallinfo2().uordblks;
#else
    return 0u;
#endif
}

struct Bubble3DEdgeMetricsC {
    int32_t roiBorderClipPixels = 0;
    double rimDarkBleedRatio = 0.0;
    double contourJaggednessTv = 0.0;
    int32_t fgPixels = 0;
    int32_t rimPixels = 0;
    int32_t contourLen = 0;
    double medianInteriorLuma = 0.0;
};

static Bubble3DEdgeMetricsC measureBubble3DEdgeMetrics(
    const uint8_t* rgba,
    int32_t w,
    int32_t h,
    int32_t stride,
    bool touchLeft,
    bool touchRight,
    bool touchTop,
    bool touchBottom,
    const uint8_t* expectedFgMaskOrNull = nullptr) {
    Bubble3DEdgeMetricsC m{};
    if (!rgba || w <= 2 || h <= 2) return m;

    // 1. RoiBorderClipPixels: outer 1px borders that are NOT physical page edges must have 0 pixels with alpha > 4.
    for (int32_t x = 0; x < w; ++x) {
        if (!touchTop && rgba[static_cast<size_t>(x) * 4u + 3u] > 4u) ++m.roiBorderClipPixels;
        if (!touchBottom && rgba[static_cast<size_t>(h - 1) * static_cast<size_t>(stride) + static_cast<size_t>(x) * 4u + 3u] > 4u) {
            ++m.roiBorderClipPixels;
        }
    }
    for (int32_t y = 1; y < h - 1; ++y) {
        const uint8_t* row = rgba + static_cast<size_t>(y) * static_cast<size_t>(stride);
        if (!touchLeft && row[3u] > 4u) ++m.roiBorderClipPixels;
        if (!touchRight && row[static_cast<size_t>(w - 1) * 4u + 3u] > 4u) ++m.roiBorderClipPixels;
    }

    const size_t n = static_cast<size_t>(w) * static_cast<size_t>(h);
    uint8_t* bin = static_cast<uint8_t*>(calloc(n, 1u));
    uint8_t* luma = static_cast<uint8_t*>(calloc(n, 1u));
    int32_t hist[256] = {0};
    for (int32_t y = 0; y < h; ++y) {
        const uint8_t* row = rgba + static_cast<size_t>(y) * static_cast<size_t>(stride);
        for (int32_t x = 0; x < w; ++x) {
            const size_t idx = static_cast<size_t>(y) * static_cast<size_t>(w) + static_cast<size_t>(x);
            const uint8_t a = row[x * 4 + 3];
            uint8_t sr = row[x * 4 + 0];
            uint8_t sg = row[x * 4 + 1];
            uint8_t sb = row[x * 4 + 2];
            if (a > 0u && a < 255u) {
                sr = static_cast<uint8_t>((static_cast<int32_t>(sr) * 255 + a / 2) / a > 255 ? 255 : (static_cast<int32_t>(sr) * 255 + a / 2) / a);
                sg = static_cast<uint8_t>((static_cast<int32_t>(sg) * 255 + a / 2) / a > 255 ? 255 : (static_cast<int32_t>(sg) * 255 + a / 2) / a);
                sb = static_cast<uint8_t>((static_cast<int32_t>(sb) * 255 + a / 2) / a > 255 ? 255 : (static_cast<int32_t>(sb) * 255 + a / 2) / a);
            }
            const uint8_t lv = static_cast<uint8_t>((54 * sr + 183 * sg + 19 * sb + 128) >> 8);
            luma[idx] = lv;
            if (a >= 128u) {
                bin[idx] = 1u;
                ++m.fgPixels;
                ++hist[lv];
            }
        }
    }

    if (m.fgPixels == 0) {
        free(bin);
        free(luma);
        return m;
    }

    // Median interior luma of alpha >= 128.
    int32_t cum = 0;
    const int32_t halfFg = m.fgPixels / 2;
    for (int32_t v = 0; v < 256; ++v) {
        cum += hist[v];
        if (cum >= halfFg) {
            m.medianInteriorLuma = static_cast<double>(v);
            break;
        }
    }

    // 2. RimDarkBleedRatio: pixels in the 2px inner rim of `alpha >= 128` that are dark
    //    (< medianInteriorLuma - 45) AND outside the bubble's own ground-truth foreground
    //    (or, when expectedFgMaskOrNull == nullptr, raw dark pixels in the 2px inner rim).
    const double darkThresh = m.medianInteriorLuma - 45.0;
    int32_t rimDarkCount = 0;
    for (int32_t y = 0; y < h; ++y) {
        for (int32_t x = 0; x < w; ++x) {
            const size_t idx = static_cast<size_t>(y) * static_cast<size_t>(w) + static_cast<size_t>(x);
            if (!bin[idx]) continue;
            bool nearOutside = false;
            for (int32_t dy = -2; dy <= 2 && !nearOutside; ++dy) {
                for (int32_t dx = -2; dx <= 2; ++dx) {
                    if (abs(dx) + abs(dy) > 2) continue;
                    const int32_t nx = x + dx;
                    const int32_t ny = y + dy;
                    if (nx < 0 || nx >= w || ny < 0 || ny >= h || !bin[static_cast<size_t>(ny) * static_cast<size_t>(w) + static_cast<size_t>(nx)]) {
                        nearOutside = true;
                        break;
                    }
                }
            }
            if (!nearOutside) continue;
            ++m.rimPixels;
            if (static_cast<double>(luma[idx]) < darkThresh) {
                if (!expectedFgMaskOrNull || expectedFgMaskOrNull[idx] == 0u) {
                    ++rimDarkCount;
                }
            }
        }
    }
    m.rimDarkBleedRatio = m.rimPixels > 0 ? static_cast<double>(rimDarkCount) / static_cast<double>(m.rimPixels) : 0.0;

    // 3. ContourJaggednessTV: Moore-neighbor outer contour trace + step-8 tangent turning TV / (2*pi).
    //    Start from leftmost foreground pixel near mid-height to avoid degree-1 spike tips.
    int32_t startX = -1, startY = -1;
    const int32_t midRow = h / 2;
    for (int32_t dr = 0; dr < h && startY < 0; ++dr) {
        const int32_t candY[2] = {midRow - dr, midRow + dr};
        const int32_t nCand = (dr == 0) ? 1 : 2;
        for (int32_t ci = 0; ci < nCand && startY < 0; ++ci) {
            const int32_t y = candY[ci];
            if (y < 0 || y >= h) continue;
            for (int32_t x = 0; x < w; ++x) {
                if (bin[static_cast<size_t>(y) * static_cast<size_t>(w) + static_cast<size_t>(x)]) {
                    startX = x;
                    startY = y;
                    break;
                }
            }
        }
    }
    if (startX >= 0) {
        static const int32_t ddx[8] = {1, 1, 0, -1, -1, -1, 0, 1};
        static const int32_t ddy[8] = {0, 1, 1, 1, 0, -1, -1, -1};
        const int32_t maxPts = (w + h) * 8 + 64;
        int32_t* cxArr = static_cast<int32_t*>(malloc(static_cast<size_t>(maxPts) * sizeof(int32_t)));
        int32_t* cyArr = static_cast<int32_t*>(malloc(static_cast<size_t>(maxPts) * sizeof(int32_t)));
        int32_t cnt = 0;
        int32_t curX = startX, curY = startY;
        int32_t backDir = 4; // came from left (outside)
        int32_t firstDir = -1;
        for (int32_t step = 0; step < maxPts; ++step) {
            cxArr[cnt] = curX;
            cyArr[cnt] = curY;
            ++cnt;
            int32_t foundDir = -1;
            for (int32_t k = 1; k <= 8; ++k) {
                const int32_t dir = (backDir + k) & 7;
                const int32_t nx = curX + ddx[dir];
                const int32_t ny = curY + ddy[dir];
                if (nx >= 0 && nx < w && ny >= 0 && ny < h &&
                    bin[static_cast<size_t>(ny) * static_cast<size_t>(w) + static_cast<size_t>(nx)]) {
                    foundDir = dir;
                    break;
                }
            }
            if (foundDir < 0) break;
            if (cnt == 1) {
                firstDir = foundDir;
            } else if (curX == startX && curY == startY && foundDir == firstDir) {
                --cnt;
                break;
            }
            curX += ddx[foundDir];
            curY += ddy[foundDir];
            backDir = (foundDir + 4) & 7;
        }
        m.contourLen = cnt;
        const int32_t strideK = 8;
        if (cnt >= strideK * 3) {
            double totalTurn = 0.0;
            for (int32_t i = 0; i < cnt; ++i) {
                const int32_t ip = (i - strideK + cnt) % cnt;
                const int32_t in = (i + strideK) % cnt;
                const double vx1 = static_cast<double>(cxArr[i] - cxArr[ip]);
                const double vy1 = static_cast<double>(cyArr[i] - cyArr[ip]);
                const double vx2 = static_cast<double>(cxArr[in] - cxArr[i]);
                const double vy2 = static_cast<double>(cyArr[in] - cyArr[i]);
                const double cross = vx1 * vy2 - vy1 * vx2;
                const double dot = vx1 * vx2 + vy1 * vy2;
                totalTurn += fabs(atan2(cross, dot));
            }
            // Scale by 1 / (strideK * 2*pi) because each discrete corner is traversed strideK times by the chord window.
            m.contourJaggednessTv = totalTurn / (static_cast<double>(strideK) * 2.0 * 3.14159265358979323846);
        }
        free(cxArr);
        free(cyArr);
    }

    free(bin);
    free(luma);
    return m;
}

static bool testM2Bubble3DEdgeMetricsAnd5PointJitterIou() {
    // Load production .mabm model:
    // - Non-ASan builds prefer App-Pro (S=384) to verify flagship quality.
    // - Single-threaded -O1 ASan/UBSan CI builds prefer Web-Fast (S=320) to stay well
    //   within fast-gates wall-clock budgets while keeping all 5 morphologies x 5 jitter taps.
#if defined(MA_BUBBLE_HAS_ASAN)
    const char* prodPaths[2] = {
        "web/reader/public/models/bubble_micro_unet_v2.mabm",
        "android/app/src/standard/assets/bubble_micro_unet_v2.mabm",
    };
#else
    const char* prodPaths[2] = {
        "android/app/src/standard/assets/bubble_micro_unet_v2.mabm",
        "web/reader/public/models/bubble_micro_unet_v2.mabm",
    };
#endif
    BubbleMicroUNetModelC model;
    bubbleMicroUNetModelInit(&model);
    for (int pi = 0; pi < 2 && !model.loaded; ++pi) {
        FILE* fp = fopen(prodPaths[pi], "rb");
        if (!fp) continue;
        fseek(fp, 0, SEEK_END);
        const long fsz = ftell(fp);
        fseek(fp, 0, SEEK_SET);
        if (fsz > 64 && fsz < 16 * 1024 * 1024) {
            uint8_t* raw = static_cast<uint8_t*>(malloc(static_cast<size_t>(fsz)));
            if (raw && fread(raw, 1u, static_cast<size_t>(fsz), fp) == static_cast<size_t>(fsz)) {
                (void)bubbleMicroUNetModelLoad(&model, raw, static_cast<size_t>(fsz));
            }
            free(raw);
        }
        fclose(fp);
    }
    CHECK(model.loaded == 1u, "M2-3D: production .mabm model must load cleanly");

    BubbleMicroUNetArenaC arena;
    bubbleMicroUNetArenaInit(&arena);
    CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK, "M2-3D: arena ensure failed");

    const int32_t S = static_cast<int32_t>(model.inputSize);
    const size_t gridN = static_cast<size_t>(S) * static_cast<size_t>(S);
    const int32_t pageW = 800;
    const int32_t pageH = 1000;
    const size_t pageN = static_cast<size_t>(pageW) * static_cast<size_t>(pageH);

    // Non-tautological self-checks for our 3D edge metric probe:
    // (a) Border-clipped box must report roiBorderClipPixels > 0.
    // (b) Dark-bleed patch attached to clean white circle must raise rimDarkBleedRatio > 0.08.
    // (c) Sawtooth staircase circle must produce much higher contourJaggednessTv than smooth circle.
    {
        TestImage smoothImg, jaggedImg, bleedImg, clipImg;
        CHECK(smoothImg.init(160, 160, 0) && jaggedImg.init(160, 160, 0) &&
                  bleedImg.init(160, 160, 0) && clipImg.init(160, 160, 0),
              "M2-3D sanity init failed");
        for (int32_t y = 0; y < 160; ++y) {
            for (int32_t x = 0; x < 160; ++x) {
                const double dx = static_cast<double>(x - 80);
                const double dy = static_cast<double>(y - 80);
                const double d = hypot(dx, dy);
                const double ang = atan2(dy, dx);
                if (d <= 50.0) {
                    smoothImg.setPixel(x, y, 252, 252, 252, 255);
                    bleedImg.setPixel(x, y, 252, 252, 252, 255);
                } else {
                    smoothImg.setPixel(x, y, 0, 0, 0, 0);
                    bleedImg.setPixel(x, y, 0, 0, 0, 0);
                }
                if (d <= 50.0 && d >= 47.0 && dx > 0.0) {
                    bleedImg.setPixel(x, y, 20, 20, 20, 255); // dark bleed along half the rim
                }
                const double sawR = 50.0 + ((static_cast<int32_t>(floor((ang + 4.0) * 16.0)) & 1) ? 8.0 : -8.0);
                if (d <= sawR) {
                    jaggedImg.setPixel(x, y, 252, 252, 252, 255);
                } else {
                    jaggedImg.setPixel(x, y, 0, 0, 0, 0);
                }
                if (x < 40 && y >= 40 && y < 120) {
                    clipImg.setPixel(x, y, 252, 252, 252, 255);
                } else {
                    clipImg.setPixel(x, y, 0, 0, 0, 0);
                }
            }
        }
        const Bubble3DEdgeMetricsC mSmooth = measureBubble3DEdgeMetrics(smoothImg.rgba, 160, 160, smoothImg.stride, false, false, false, false);
        const Bubble3DEdgeMetricsC mJagged = measureBubble3DEdgeMetrics(jaggedImg.rgba, 160, 160, jaggedImg.stride, false, false, false, false);
        const Bubble3DEdgeMetricsC mBleed = measureBubble3DEdgeMetrics(bleedImg.rgba, 160, 160, bleedImg.stride, false, false, false, false);
        const Bubble3DEdgeMetricsC mClip = measureBubble3DEdgeMetrics(clipImg.rgba, 160, 160, clipImg.stride, false, false, false, false);
        CHECK(mSmooth.roiBorderClipPixels == 0 && mClip.roiBorderClipPixels >= 70,
              "M2-3D sanity clip failed: smooth=%d clip=%d", mSmooth.roiBorderClipPixels, mClip.roiBorderClipPixels);
        CHECK(mSmooth.rimDarkBleedRatio == 0.0 && mBleed.rimDarkBleedRatio > 0.20,
              "M2-3D sanity bleed failed: smooth=%.4f bleed=%.4f", mSmooth.rimDarkBleedRatio, mBleed.rimDarkBleedRatio);
        CHECK(mSmooth.contourJaggednessTv < 1.5 && mJagged.contourJaggednessTv > mSmooth.contourJaggednessTv * 3.0,
              "M2-3D sanity jagged failed: smooth=%.3f jagged=%.3f", mSmooth.contourJaggednessTv, mJagged.contourJaggednessTv);
    }

    struct MorphSpec {
        const char* name;
        int32_t tapX;
        int32_t tapY;
        int32_t roiSpan;
        double maxTv;
        bool frameless;
    };
    const MorphSpec morphs[5] = {
        {"round", 400, 480, 380, 2.5, false},
        {"tall_ellipse", 400, 480, 520, 2.5, false},
        {"conjoined_double", 395, 420, 480, 4.5, false},
        {"spiky_burst", 400, 480, 460, 14.0, false},
        {"frameless_clean", 400, 480, 380, 2.5, true},
    };
    const int32_t jitterPts[5][2] = {{0, 0}, {-5, -5}, {5, -5}, {-5, 5}, {5, 5}};
    bubbleMicroUNetSetThreadCount(4);

    float* inBuf = static_cast<float*>(malloc(static_cast<size_t>(model.inChannels) * gridN * sizeof(float)));
    float* probSticker = static_cast<float*>(malloc(gridN * sizeof(float)));
    float* probRim = static_cast<float*>(malloc(gridN * sizeof(float)));
    float* probNeck = static_cast<float*>(malloc(gridN * sizeof(float)));
    float* cleanSticker = static_cast<float*>(malloc(gridN * sizeof(float)));
    float* cleanRim = static_cast<float*>(malloc(gridN * sizeof(float)));
    uint8_t* pageMasks[5] = {nullptr, nullptr, nullptr, nullptr, nullptr};
    for (int p = 0; p < 5; ++p) pageMasks[p] = static_cast<uint8_t*>(malloc(pageN));
    CHECK(inBuf && probSticker && probRim && probNeck && cleanSticker && cleanRim &&
              pageMasks[0] && pageMasks[1] && pageMasks[2] && pageMasks[3] && pageMasks[4],
          "M2-3D work alloc failed");

    bool allOk = true;
    for (int mi = 0; mi < 5; ++mi) {
        const MorphSpec& ms = morphs[mi];
        TestImage page;
        CHECK(page.init(pageW, pageH, ms.frameless ? 220u : 168u), "M2-3D page init failed");
        // Subtle screentone texture background outside bubble; for frameless bubble, light tone + nearby dark panel bars.
        for (int32_t y = 0; y < pageH; ++y) {
            for (int32_t x = 0; x < pageW; ++x) {
                const uint8_t bg = ms.frameless
                    ? (((x + y) % 4 == 0) ? 214u : 224u)
                    : (((x + y) % 4 == 0) ? 142u : 176u);
                page.setPixel(x, y, bg, bg, bg, 255u);
            }
        }
        if (ms.frameless) {
            page.fillRect(220, 320, 360, 16, 16u);
            page.fillRect(220, 624, 360, 16, 16u);
        }
        // Build ground-truth interior+outline mask for clean RimDarkBleed separation (bubble outline vs background bleed).
        uint8_t* gtPageMask = static_cast<uint8_t*>(calloc(pageN, 1u));
        CHECK(gtPageMask != nullptr, "M2-3D gtPageMask alloc failed");

        auto paintBubbleShape = [&](auto insideFn, auto outlineFn) {
            for (int32_t y = 80; y < pageH - 80; ++y) {
                for (int32_t x = 80; x < pageW - 80; ++x) {
                    const bool inOuter = outlineFn(x, y);
                    const bool inInner = insideFn(x, y);
                    if (inOuter) {
                        gtPageMask[static_cast<size_t>(y) * static_cast<size_t>(pageW) + static_cast<size_t>(x)] = 1u;
                        const uint8_t v = inInner ? 252u : 16u;
                        page.setPixel(x, y, v, v, v, 255u);
                    }
                }
            }
        };

        if (mi == 0) {
            // Round bubble
            paintBubbleShape(
                [](int32_t x, int32_t y) { return (x - 400) * (x - 400) + (y - 480) * (y - 480) <= 116 * 116; },
                [](int32_t x, int32_t y) { return (x - 400) * (x - 400) + (y - 480) * (y - 480) <= 120 * 120; });
            page.drawText(400, 480, 4, 4, 14, 14, 14, 7, 7);
        } else if (mi == 1) {
            // Tall vertical ellipse
            paintBubbleShape(
                [](int32_t x, int32_t y) {
                    const double dx = static_cast<double>(x - 400) / 86.0;
                    const double dy = static_cast<double>(y - 480) / 176.0;
                    return dx * dx + dy * dy <= 1.0;
                },
                [](int32_t x, int32_t y) {
                    const double dx = static_cast<double>(x - 400) / 90.0;
                    const double dy = static_cast<double>(y - 480) / 180.0;
                    return dx * dx + dy * dy <= 1.0;
                });
            page.drawText(400, 480, 3, 7, 14, 14, 14, 7, 7);
        } else if (mi == 2) {
            // Conjoined double bubble with thin open neck connecting upper & lower lobes
            auto inUnion = [](int32_t x, int32_t y, double shrink) {
                const double r1x = 94.0 - shrink, r1y = 86.0 - shrink;
                const double r2x = 94.0 - shrink, r2y = 86.0 - shrink;
                const double d1 = ((x - 385.0) * (x - 385.0)) / (r1x * r1x) + ((y - 405.0) * (y - 405.0)) / (r1y * r1y);
                const double d2 = ((x - 420.0) * (x - 420.0)) / (r2x * r2x) + ((y - 555.0) * (y - 555.0)) / (r2y * r2y);
                const bool inNeck = (y >= 465 && y <= 495 && fabs(static_cast<double>(x) - (385.0 + 35.0 * static_cast<double>(y - 405) / 150.0)) <= (24.0 - shrink));
                return d1 <= 1.0 || d2 <= 1.0 || inNeck;
            };
            paintBubbleShape(
                [&](int32_t x, int32_t y) { return inUnion(x, y, 4.0); },
                [&](int32_t x, int32_t y) { return inUnion(x, y, 0.0); });
            page.drawText(385, 405, 3, 3, 14, 14, 14, 7, 7);
            page.drawText(420, 555, 3, 3, 14, 14, 14, 7, 7);
        } else if (mi == 3) {
            // Spiky burst / explosion shout bubble (12 broad triangular flares with uniform 3px crisp outline).
            auto inStar = [](int32_t x, int32_t y) {
                const double dx = static_cast<double>(x - 400);
                const double dy = static_cast<double>(y - 480);
                const double d = hypot(dx, dy);
                double ang = atan2(dy, dx);
                if (ang < 0.0) ang += 2.0 * 3.14159265358979323846;
                const double sector = (ang / (2.0 * 3.14159265358979323846)) * 12.0;
                const double frac = fabs(sector - floor(sector) - 0.5) * 2.0;
                const double rLim = 104.0 + 44.0 * (1.0 - frac);
                return d <= rLim;
            };
            auto inStarInner = [&](int32_t x, int32_t y) {
                return inStar(x, y) &&
                       inStar(x - 3, y) && inStar(x + 3, y) &&
                       inStar(x, y - 3) && inStar(x, y + 3) &&
                       inStar(x - 2, y - 2) && inStar(x + 2, y - 2) &&
                       inStar(x - 2, y + 2) && inStar(x + 2, y + 2);
            };
            paintBubbleShape(inStarInner, inStar);
            page.drawText(400, 480, 3, 4, 14, 14, 14, 7, 7);
        } else {
            // Clean frameless white bubble on textured gray background (no ink outline: rawRimDark <= 0.025).
            paintBubbleShape(
                [](int32_t x, int32_t y) { return (x - 400) * (x - 400) + (y - 480) * (y - 480) <= 118 * 118; },
                [](int32_t x, int32_t y) { return (x - 400) * (x - 400) + (y - 480) * (y - 480) <= 118 * 118; });
            page.drawText(400, 480, 4, 4, 14, 14, 14, 7, 7);
        }

        // Run all 5 tap points (center + +/-5px corners) through full Stage-2 -> Model -> Stage-3 -> Stage-4.
        Bubble3DEdgeMetricsC centerMetrics{};
        double centerRawRimDark = 0.0;
        for (int pi = 0; pi < 5; ++pi) {
            const int32_t tx = ms.tapX + jitterPts[pi][0];
            const int32_t ty = ms.tapY + jitterPts[pi][1];
            const int32_t roiSpan = ms.roiSpan;
            const int32_t roiX = tx - roiSpan / 2;
            const int32_t roiY = ty - roiSpan / 2;
            const int32_t hdX = roiX < 0 ? 0 : roiX;
            const int32_t hdY = roiY < 0 ? 0 : roiY;
            const int32_t hdX1 = (roiX + roiSpan) > pageW ? pageW : (roiX + roiSpan);
            const int32_t hdY1 = (roiY + roiSpan) > pageH ? pageH : (roiY + roiSpan);
            const int32_t hdW = hdX1 - hdX;
            const int32_t hdH = hdY1 - hdY;

            // Sample SxS model crop bilinearly from page (matching Web/Android Stage-2 ROI prep).
            TestImage modelCrop;
            CHECK(modelCrop.init(S, S, 255), "M2-3D modelCrop init failed");
            for (int32_t gy = 0; gy < S; ++gy) {
                const double sy = static_cast<double>(roiY) + (static_cast<double>(gy) + 0.5) * static_cast<double>(roiSpan) / static_cast<double>(S);
                const int32_t iy = static_cast<int32_t>(floor(sy));
                for (int32_t gx = 0; gx < S; ++gx) {
                    const double sx = static_cast<double>(roiX) + (static_cast<double>(gx) + 0.5) * static_cast<double>(roiSpan) / static_cast<double>(S);
                    const int32_t ix = static_cast<int32_t>(floor(sx));
                    if (ix >= 0 && ix < pageW && iy >= 0 && iy < pageH) {
                        const uint8_t* sp = page.rgba + static_cast<size_t>(iy) * static_cast<size_t>(page.stride) + static_cast<size_t>(ix) * 4u;
                        modelCrop.setPixel(gx, gy, sp[0], sp[1], sp[2], 255u);
                    }
                }
            }
            const float tapMx = static_cast<float>(tx - roiX) * static_cast<float>(S) / static_cast<float>(roiSpan);
            const float tapMy = static_cast<float>(ty - roiY) * static_cast<float>(S) / static_cast<float>(roiSpan);

            CHECK(bubbleBuildMicroUNetInputRgbaV4(
                      modelCrop.rgba, modelCrop.stride, S, static_cast<int32_t>(model.inChannels),
                      tapMx, tapMy, 0u, inBuf) == BUBBLE_STATUS_OK,
                  "M2-3D [%s pt=%d] input build failed", ms.name, pi);
            CHECK(bubbleMicroUNetForwardV4(
                      &model, &arena, inBuf, probSticker, probRim, probNeck,
                      nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
                  "M2-3D [%s pt=%d] forward failed", ms.name, pi);

            BubbleMaskBoundsC bnd{};
            CHECK(extractTightBubbleBoundsWithBarrierV4(
                      probSticker, model.outChannels >= 2u ? probRim : nullptr,
                      model.outChannels >= 3u ? probNeck : nullptr,
                      modelCrop.rgba, modelCrop.stride, S, 0u, 2u,
                      tapMx, tapMy, 0.45f, 4, 1u, 0, 0, S, S,
                      cleanSticker, cleanRim, &bnd) == BUBBLE_STATUS_OK,
                  "M2-3D [%s pt=%d] Stage-3 failed", ms.name, pi);

            // Stage-4 HD cutout on [hdX, hdY, hdW, hdH] with guardMarginPx = 6 so clean outer border stays 0.
            TestImage hdGuide, hdFg;
            CHECK(hdGuide.init(hdW, hdH, 255) && hdFg.init(hdW, hdH, 255), "M2-3D hd init failed");
            for (int32_t y = 0; y < hdH; ++y) {
                memcpy(hdGuide.rgba + static_cast<size_t>(y) * static_cast<size_t>(hdGuide.stride),
                       page.rgba + static_cast<size_t>(hdY + y) * static_cast<size_t>(page.stride) + static_cast<size_t>(hdX) * 4u,
                       static_cast<size_t>(hdW) * 4u);
                memcpy(hdFg.rgba + static_cast<size_t>(y) * static_cast<size_t>(hdFg.stride),
                       hdGuide.rgba + static_cast<size_t>(y) * static_cast<size_t>(hdGuide.stride),
                       static_cast<size_t>(hdW) * 4u);
            }
            const float mLeft = static_cast<float>(hdX - roiX) * static_cast<float>(S) / static_cast<float>(roiSpan);
            const float mTop = static_cast<float>(hdY - roiY) * static_cast<float>(S) / static_cast<float>(roiSpan);
            const float mRight = static_cast<float>(hdX + hdW - roiX) * static_cast<float>(S) / static_cast<float>(roiSpan);
            const float mBot = static_cast<float>(hdY + hdH - roiY) * static_cast<float>(S) / static_cast<float>(roiSpan);
            CHECK(applyGuidedStickerCutoutRgbaDualClipped(
                      hdGuide.rgba, hdGuide.stride, hdFg.rgba, hdFg.stride,
                      nullptr, 0, hdW, hdH,
                      cleanSticker, model.outChannels >= 2u ? cleanRim : nullptr, S,
                      mLeft, mTop, mRight, mBot,
                      4, 0, 0, 0, 0, 0u, bnd.isDarkBubble,
                      0, 0, hdW, hdH, nullptr, nullptr) == BUBBLE_STATUS_OK,
                  "M2-3D [%s pt=%d] Stage-4 failed", ms.name, pi);

            // Project binary mask (alpha >= 128) back to natural page coordinates.
            memset(pageMasks[pi], 0, pageN);
            for (int32_t y = 0; y < hdH; ++y) {
                const uint8_t* fRow = hdFg.rgba + static_cast<size_t>(y) * static_cast<size_t>(hdFg.stride);
                for (int32_t x = 0; x < hdW; ++x) {
                    if (fRow[x * 4 + 3] >= 128u) {
                        pageMasks[pi][static_cast<size_t>(hdY + y) * static_cast<size_t>(pageW) + static_cast<size_t>(hdX + x)] = 1u;
                    }
                }
            }

            if (pi == 0) {
                // Build dilated GT mask (by 1px) so own bubble outline isn't conflated with exterior dark bleed,
                // and also inspect raw RimDarkBleedRatio on the cutout.
                uint8_t* hdGt = static_cast<uint8_t*>(calloc(static_cast<size_t>(hdW) * static_cast<size_t>(hdH), 1u));
                for (int32_t y = 0; y < hdH; ++y) {
                    for (int32_t x = 0; x < hdW; ++x) {
                        hdGt[static_cast<size_t>(y) * static_cast<size_t>(hdW) + static_cast<size_t>(x)] =
                            gtPageMask[static_cast<size_t>(hdY + y) * static_cast<size_t>(pageW) + static_cast<size_t>(hdX + x)];
                    }
                }
                centerMetrics = measureBubble3DEdgeMetrics(
                    hdFg.rgba, hdW, hdH, hdFg.stride,
                    hdX <= 0, hdX + hdW >= pageW, hdY <= 0, hdY + hdH >= pageH, hdGt);
                const Bubble3DEdgeMetricsC rawM = measureBubble3DEdgeMetrics(
                    hdFg.rgba, hdW, hdH, hdFg.stride,
                    hdX <= 0, hdX + hdW >= pageW, hdY <= 0, hdY + hdH >= pageH, nullptr);
                centerRawRimDark = rawM.rimDarkBleedRatio;
                free(hdGt);
            }
        }

        // Compute all 10 pairwise IoUs across the 5 jitter taps.
        double minPairIoU = 1.0;
        for (int a = 0; a < 5; ++a) {
            for (int b = a + 1; b < 5; ++b) {
                size_t inter = 0u, uni = 0u;
                for (size_t i = 0u; i < pageN; ++i) {
                    const uint8_t ma = pageMasks[a][i];
                    const uint8_t mb = pageMasks[b][i];
                    if (ma && mb) ++inter;
                    if (ma || mb) ++uni;
                }
                const double pairIoU = uni > 0u ? static_cast<double>(inter) / static_cast<double>(uni) : 0.0;
                if (pairIoU < minPairIoU) minPairIoU = pairIoU;
            }
        }

        printf("  [M2-3D] %-16s: clip=%d (==0) extDarkBleed=%.4f (<=0.025) rawRimDark=%.4f TV=%.3f (<=%.1f) min5ptIoU=%.4f (>=0.90) fg=%d\n",
               ms.name, centerMetrics.roiBorderClipPixels, centerMetrics.rimDarkBleedRatio,
               centerRawRimDark, centerMetrics.contourJaggednessTv, ms.maxTv, minPairIoU, centerMetrics.fgPixels);

        if (centerMetrics.roiBorderClipPixels != 0 ||
            centerMetrics.rimDarkBleedRatio > 0.025 ||
            (ms.frameless && centerRawRimDark > 0.025) ||
            centerMetrics.contourJaggednessTv <= 0.5 ||
            centerMetrics.contourJaggednessTv > ms.maxTv ||
            minPairIoU < 0.90) {
            fprintf(stderr, "  [FAIL] M2-3D [%s] threshold breach\n", ms.name);
            allOk = false;
        }
        free(gtPageMask);
    }
    bubbleMicroUNetSetThreadCount(1);

    for (int p = 0; p < 5; ++p) free(pageMasks[p]);
    free(inBuf);
    free(probSticker);
    free(probRim);
    free(probNeck);
    free(cleanSticker);
    free(cleanRim);
    bubbleMicroUNetArenaFree(&arena);
    bubbleMicroUNetModelFree(&model);
    return allOk;
}

// 71. M2-P1-Quality: 50-round large-image mid-flight cancel + immediate re-entry
//     zero-leak & stable arena capacity probe across Stage-1, MicroUNet v4, and Guided Filter.
static bool testM2Arena50RoundCancelReentryZeroLeak() {
    struct LocalCancelCtx {
        int32_t calls;
        int32_t triggerAt;
    };
    auto cancelFn = [](void* ctx) -> bool {
        LocalCancelCtx* c = static_cast<LocalCancelCtx*>(ctx);
        ++c->calls;
        return c->calls >= c->triggerAt;
    };

    const int32_t pageW = 1200, pageH = 1600;
    TestImage page;
    CHECK(page.init(pageW, pageH, 185), "M2-50R page init failed");
    page.ellipse(350, 420, 120, 140, 12, 0);
    page.ellipse(350, 420, 114, 134, 252, 0);
    page.drawText(350, 420, 4, 4, 14, 14, 14, 7, 7);
    page.ellipse(860, 1100, 130, 150, 12, 0);
    page.ellipse(860, 1100, 124, 144, 252, 0);
    page.drawText(860, 1100, 4, 4, 14, 14, 14, 7, 7);

    // Build compact synthetic arch=4 model (S=256, W8A32, TinyMHSA) for fast 50-round cancel+reentry.
    uint8_t* rawModel = nullptr;
    size_t rawSize = 0u;
    CHECK(buildSyntheticArch4Mabm(256u, 8u, 12u, 16u, 24u, 32u, 2u, 8u, 3u, 5u, 16u, 2u, 1u, &rawModel, &rawSize),
          "M2-50R synthetic arch4 build failed");
    BubbleMicroUNetModelC model;
    bubbleMicroUNetModelInit(&model);
    CHECK(bubbleMicroUNetModelLoad(&model, rawModel, rawSize) == BUBBLE_STATUS_OK, "M2-50R model load failed");
    free(rawModel);

    BubbleMicroUNetArenaC arena;
    bubbleMicroUNetArenaInit(&arena);
    CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK, "M2-50R arena ensure failed");

    const int32_t S = 256;
    const size_t n256 = static_cast<size_t>(S) * static_cast<size_t>(S);
    float* in5 = static_cast<float*>(malloc(5u * n256 * sizeof(float)));
    float* baseS = static_cast<float*>(malloc(n256 * sizeof(float)));
    float* baseR = static_cast<float*>(malloc(n256 * sizeof(float)));
    float* baseN = static_cast<float*>(malloc(n256 * sizeof(float)));
    float* curS = static_cast<float*>(malloc(n256 * sizeof(float)));
    float* curR = static_cast<float*>(malloc(n256 * sizeof(float)));
    float* curN = static_cast<float*>(malloc(n256 * sizeof(float)));

    const int32_t gfW = 320, gfH = 320;
    const size_t gfN = static_cast<size_t>(gfW) * static_cast<size_t>(gfH);
    float* gfGuide = static_cast<float*>(malloc(gfN * sizeof(float)));
    float* gfProb = static_cast<float*>(malloc(gfN * sizeof(float)));
    uint8_t* baseGf = static_cast<uint8_t*>(malloc(gfN));
    uint8_t* curGf = static_cast<uint8_t*>(malloc(gfN));
    CHECK(in5 && baseS && baseR && baseN && curS && curR && curN && gfGuide && gfProb && baseGf && curGf,
          "M2-50R buf alloc failed");

    for (size_t i = 0u; i < 5u * n256; ++i) in5[i] = static_cast<float>((i * 29u) & 255u) / 255.0f;
    for (int32_t y = 0; y < gfH; ++y) {
        for (int32_t x = 0; x < gfW; ++x) {
            const size_t i = static_cast<size_t>(y) * static_cast<size_t>(gfW) + static_cast<size_t>(x);
            const double d = hypot(static_cast<double>(x - 160), static_cast<double>(y - 160));
            gfGuide[i] = (d < 100.0) ? 0.98f : 0.45f;
            gfProb[i] = (d < 104.0) ? 0.92f : 0.05f;
        }
    }

    const BubbleDetectConfigC dCfg = bubbleDetectConfigDefault();
    BubbleCandidateC baseCands[32] = {};
    BubbleCandidateC curCands[32] = {};
    int32_t baseCandCount = 0;
    int32_t curCandCount = 0;

    auto candidatesEqual = [](const BubbleCandidateC* a, const BubbleCandidateC* b, int32_t n) -> bool {
        for (int32_t i = 0; i < n; ++i) {
            if (a[i].x != b[i].x || a[i].y != b[i].y || a[i].w != b[i].w ||
                a[i].h != b[i].h || a[i].score != b[i].score || a[i].kind != b[i].kind) {
                return false;
            }
        }
        return true;
    };

    // Warmup full pass across Stage-1, MicroUNet v4, and Guided Filter before recording baseline bytes.
    bubbleMicroUNetSetThreadCount(1);
    CHECK(detectBubblesRgba(page.rgba, pageW, pageH, page.stride, static_cast<float>(pageW), static_cast<float>(pageH),
                            &dCfg, baseCands, 32, &baseCandCount, nullptr, nullptr) == BUBBLE_STATUS_OK &&
              baseCandCount >= 2,
          "M2-50R warmup Stage-1 failed (count=%d)", baseCandCount);
    CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, baseS, baseR, baseN, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
          "M2-50R warmup forward failed");
    CHECK(guidedFilterSnapMaskToNativeCrop(gfGuide, gfProb, gfW, gfH, 4, 1.0e-3f, baseGf, nullptr, nullptr) == BUBBLE_STATUS_OK,
          "M2-50R warmup guided filter failed");

    const size_t initSkipCap = arena.skipCap;
    const size_t initWorkACap = arena.workACap;
    const size_t initWorkBCap = arena.workBCap;
    const size_t initUpCap = arena.upCap;
    const size_t initDwCap = arena.dwCap;
    const size_t initQkvCap = arena.mhsaQkvCap;
    const size_t initStripCap = arena.stripCap;

    fflush(stdout);
    const size_t warmupBytes = queryBubbleAllocatedBytes();
    size_t peakAfter5 = warmupBytes;
    bool ok = true;

    for (int32_t round = 0; round < 50; ++round) {
        // 1. Mid-flight cancel Stage-1 -> immediate re-entry.
        LocalCancelCtx c1{0, 1 + (round % 9)};
        const BubbleStatusC s1c = detectBubblesRgba(
            page.rgba, pageW, pageH, page.stride, static_cast<float>(pageW), static_cast<float>(pageH),
            &dCfg, curCands, 32, &curCandCount, cancelFn, &c1);
        if (s1c != BUBBLE_STATUS_CANCELED) {
            fprintf(stderr, "  [FAIL] M2-50R round %d Stage-1 cancel got %d\n", round, static_cast<int>(s1c));
            ok = false;
            break;
        }
        const BubbleStatusC s1ok = detectBubblesRgba(
            page.rgba, pageW, pageH, page.stride, static_cast<float>(pageW), static_cast<float>(pageH),
            &dCfg, curCands, 32, &curCandCount, nullptr, nullptr);
        if (s1ok != BUBBLE_STATUS_OK || curCandCount != baseCandCount ||
            !candidatesEqual(curCands, baseCands, baseCandCount)) {
            fprintf(stderr, "  [FAIL] M2-50R round %d Stage-1 reentry mismatch\n", round);
            ok = false;
            break;
        }

        // 2. Mid-flight cancel MicroUNet v4 -> immediate re-entry.
        LocalCancelCtx c2{0, 1 + (round % 13)};
        const BubbleStatusC s2c = bubbleMicroUNetForwardV4(
            &model, &arena, in5, curS, curR, curN, cancelFn, &c2, nullptr, 0);
        if (s2c != BUBBLE_STATUS_CANCELED) {
            fprintf(stderr, "  [FAIL] M2-50R round %d MicroUNet cancel got %d\n", round, static_cast<int>(s2c));
            ok = false;
            break;
        }
        const BubbleStatusC s2ok = bubbleMicroUNetForwardV4(
            &model, &arena, in5, curS, curR, curN, nullptr, nullptr, nullptr, 0);
        if (s2ok != BUBBLE_STATUS_OK ||
            memcmp(curS, baseS, n256 * sizeof(float)) != 0 ||
            memcmp(curR, baseR, n256 * sizeof(float)) != 0 ||
            memcmp(curN, baseN, n256 * sizeof(float)) != 0) {
            fprintf(stderr, "  [FAIL] M2-50R round %d MicroUNet reentry mismatch\n", round);
            ok = false;
            break;
        }

        // 3. Mid-flight cancel Guided Filter -> immediate re-entry.
        LocalCancelCtx c3{0, 1 + (round % 5)};
        const BubbleStatusC s3c = guidedFilterSnapMaskToNativeCrop(
            gfGuide, gfProb, gfW, gfH, 4, 1.0e-3f, curGf, cancelFn, &c3);
        if (s3c != BUBBLE_STATUS_CANCELED) {
            fprintf(stderr, "  [FAIL] M2-50R round %d GuidedFilter cancel got %d\n", round, static_cast<int>(s3c));
            ok = false;
            break;
        }
        const BubbleStatusC s3ok = guidedFilterSnapMaskToNativeCrop(
            gfGuide, gfProb, gfW, gfH, 4, 1.0e-3f, curGf, nullptr, nullptr);
        if (s3ok != BUBBLE_STATUS_OK || memcmp(curGf, baseGf, gfN) != 0) {
            fprintf(stderr, "  [FAIL] M2-50R round %d GuidedFilter reentry mismatch\n", round);
            ok = false;
            break;
        }

        // Arena capacities must remain strictly constant across all 50 rounds.
        if (arena.skipCap != initSkipCap || arena.workACap != initWorkACap ||
            arena.workBCap != initWorkBCap || arena.upCap != initUpCap ||
            arena.dwCap != initDwCap || arena.mhsaQkvCap != initQkvCap ||
            arena.stripCap != initStripCap) {
            fprintf(stderr, "  [FAIL] M2-50R round %d arena capacity drifted\n", round);
            ok = false;
            break;
        }

        const size_t liveNow = queryBubbleAllocatedBytes();
        if (round >= 5 && liveNow > peakAfter5) peakAfter5 = liveNow;
    }

    const size_t endBytes = queryBubbleAllocatedBytes();
    if (endBytes != warmupBytes || peakAfter5 != warmupBytes) {
        fprintf(stderr, "  [FAIL] M2-50R leak/growth detected: warmup=%zu end=%zu peak5..50=%zu\n",
                warmupBytes, endBytes, peakAfter5);
        ok = false;
    }
    printf("  [M2-50R] 50-round cancel+reentry zero-leak: warmup=%zu B end=%zu B peak5..50=%zu B delta=%lld B\n",
           warmupBytes, endBytes, peakAfter5,
           static_cast<long long>(endBytes) - static_cast<long long>(warmupBytes));

    free(in5);
    free(baseS);
    free(baseR);
    free(baseN);
    free(curS);
    free(curR);
    free(curN);
    free(gfGuide);
    free(gfProb);
    free(baseGf);
    free(curGf);
    bubbleMicroUNetArenaFree(&arena);
    bubbleMicroUNetModelFree(&model);
    return ok;
}

static bool buildSyntheticArch5Mabm(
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

// 70. (v5-1) arch=5 param counts, W8A8 header validation, strict -128 rejection, & >=70% RAM reduction
static bool testV5Arch5ParamCountsW8A8HeaderAndMinus128Reject() {
    // 1. Validate param counts & alias parity for v5-Unified (22,40,92,208,480, nBot=4, cr=24, dAttn=96/4h).
    uint32_t w5 = 0u, b5 = 0u, s5 = 0u;
    size_t bytes5 = 0u;
    CHECK(bubbleComputeArch5ParamCounts(22, 40, 92, 208, 480, 4, 24, 3, 5, 96, 4, 2,
                                        &w5, &b5, &s5, &bytes5) == BUBBLE_STATUS_OK,
          "v5-Unified (22,40,92,208,480) param counts failed");
    uint32_t wAlias = 0u, bAlias = 0u, sAlias = 0u;
    size_t bytesAlias = 0u;
    CHECK(bubbleMicroUNetComputeArch5ParamCounts(22, 40, 92, 208, 480, 4, 24, 3, 5, 96, 4, 2,
                                                 &wAlias, &bAlias, &sAlias, &bytesAlias) == BUBBLE_STATUS_OK &&
              wAlias == w5 && bAlias == b5 && sAlias == s5 && bytesAlias == bytes5,
          "bubbleMicroUNetComputeArch5ParamCounts alias mismatch");

    // Verify exact delta over arch=4 for a mod-4 config: +30*(c1+c2) weights, +2*(c1+c2) biases/scales.
    uint32_t w4 = 0u, b4 = 0u, s4 = 0u, w5m4 = 0u, b5m4 = 0u, s5m4 = 0u;
    size_t bytes4 = 0u, bytes5m4 = 0u;
    CHECK(bubbleComputeArch4ParamCounts(24, 40, 92, 208, 480, 4, 24, 3, 5, 96, 4, 1,
                                        &w4, &b4, &s4, &bytes4) == BUBBLE_STATUS_OK,
          "arch4 baseline param counts failed");
    CHECK(bubbleComputeArch5ParamCounts(24, 40, 92, 208, 480, 4, 24, 3, 5, 96, 4, 2,
                                        &w5m4, &b5m4, &s5m4, &bytes5m4) == BUBBLE_STATUS_OK,
          "arch5 wide param counts failed");
    const uint32_t stripW = 30u * (40u + 92u);
    const uint32_t stripB = 2u * (40u + 92u);
    CHECK(w5m4 == w4 + stripW && b5m4 == b4 + stripB && s5m4 == s4 + stripB,
          "arch5 delta vs arch4 mismatch: dW=%u (exp %u), dB=%u (exp %u)",
          w5m4 - w4, stripW, b5m4 - b4, stripB);

    // Reject invalid quantMode (0 or 3), odd channels, >768 channels, invalid dAttn/heads.
    CHECK(bubbleComputeArch5ParamCounts(24, 40, 92, 208, 480, 4, 24, 3, 5, 96, 4, 0,
                                        &w5, &b5, &s5, &bytes5) == BUBBLE_STATUS_INVALID_ARG,
          "arch=5 must reject quantMode=0");
    CHECK(bubbleComputeArch5ParamCounts(24, 40, 92, 208, 480, 4, 24, 3, 5, 96, 4, 3,
                                        &w5, &b5, &s5, &bytes5) == BUBBLE_STATUS_INVALID_ARG,
          "arch=5 must reject quantMode=3");
    CHECK(bubbleComputeArch5ParamCounts(21, 40, 92, 208, 480, 4, 24, 3, 5, 96, 4, 2,
                                        &w5, &b5, &s5, &bytes5) == BUBBLE_STATUS_INVALID_ARG,
          "arch=5 must reject odd c0=21");
    CHECK(bubbleComputeArch5ParamCounts(24, 40, 92, 208, 770, 4, 24, 3, 5, 96, 4, 2,
                                        &w5, &b5, &s5, &bytes5) == BUBBLE_STATUS_INVALID_ARG,
          "arch=5 must reject cb=770 (>768)");

    // 2. Load v5-Unified (22,40,92,208,480) in quantMode=2 (W8A8) vs quantMode=1 (W8A32 double-unpacked)
    //    and verify resident weight memory drops by >= 70%!
    uint8_t* rawQ2 = nullptr;
    size_t szQ2 = 0u;
    CHECK(buildSyntheticArch5Mabm(384, 22, 40, 92, 208, 480, 4, 24, 3, 5, 96, 4, 2, &rawQ2, &szQ2),
          "buildSyntheticArch5Mabm quantMode=2 failed");

    BubbleMicroUNetModelC modQ2;
    bubbleMicroUNetModelInit(&modQ2);
    CHECK(bubbleMicroUNetModelLoad(&modQ2, rawQ2, szQ2) == BUBBLE_STATUS_OK &&
              modQ2.loaded == 1u && modQ2.archId == BUBBLE_MABM_ARCH_V5_ID && modQ2.quantMode == 2u &&
              modQ2.weightsPacked4 == nullptr && modQ2.pwWeightsQ8 != nullptr && modQ2.pwScales != nullptr,
          "arch=5 quantMode=2 load or zero-bloat invariants failed");

    uint8_t* rawQ1 = nullptr;
    size_t szQ1 = 0u;
    CHECK(buildSyntheticArch5Mabm(384, 22, 40, 92, 208, 480, 4, 24, 3, 5, 96, 4, 1, &rawQ1, &szQ1),
          "buildSyntheticArch5Mabm quantMode=1 failed");
    BubbleMicroUNetModelC modQ1;
    bubbleMicroUNetModelInit(&modQ1);
    CHECK(bubbleMicroUNetModelLoad(&modQ1, rawQ1, szQ1) == BUBBLE_STATUS_OK &&
              modQ1.loaded == 1u && modQ1.weightsPacked4 != nullptr && modQ1.pwWeightsQ8 == nullptr,
          "arch=5 quantMode=1 load failed");

    const size_t ramQ1 = bubbleMicroUNetModelResidentWeightBytes(&modQ1);
    const size_t ramQ2 = bubbleMicroUNetModelResidentWeightBytes(&modQ2);
    const double savingsPct = (1.0 - static_cast<double>(ramQ2) / static_cast<double>(ramQ1)) * 100.0;
    printf("  [V5-RAM] (22,40,92,208,480): W8A32(double-FP32)=%zu B -> W8A8=%zu B (savings=%.1f%%)\n",
           ramQ1, ramQ2, savingsPct);
    CHECK(savingsPct >= 70.0,
          "arch=5 W8A8 resident weight RAM savings must be >= 70%%, got %.2f%% (Q1=%zu Q2=%zu)",
          savingsPct, ramQ1, ramQ2);

    // 3. Strictly reject INT8_MIN (-128 / 0x80) in BOTH FP32 non-PW layers and W8A8 PW layers!
    const size_t wDataStart = 64u + static_cast<size_t>(modQ2.scaleCount) * 2u;
    const size_t probeOffsets[4] = {
        0u,                                 // enc0_conv (FP32 non-PW layer)
        22u * 45u + 22u * 9u + 7u,          // enc0_res.pw (W8A8 PW layer)
        static_cast<size_t>(modQ2.weightCount) / 2u,  // bottleneck W8A8 PW layer
        static_cast<size_t>(modQ2.weightCount) - 1u,  // head (FP32 last layer)
    };
    for (size_t pi = 0u; pi < 4u; ++pi) {
        uint8_t* bad = static_cast<uint8_t*>(malloc(szQ2));
        CHECK(bad != nullptr, "bad alloc failed");
        memcpy(bad, rawQ2, szQ2);
        bad[wDataStart + probeOffsets[pi]] = 0x80u;  // -128
        writeLe32Host(bad + 24, bubbleComputeCrc32(bad + 64u, szQ2 - 64u));
        BubbleMicroUNetModelC badMod;
        bubbleMicroUNetModelInit(&badMod);
        CHECK(bubbleMicroUNetModelLoad(&badMod, bad, szQ2) == BUBBLE_STATUS_INVALID_ARG && badMod.loaded == 0u,
              "arch=5 quantMode=2 must strictly reject -128 byte at weight offset %zu", probeOffsets[pi]);
        bubbleMicroUNetModelFree(&badMod);
        free(bad);
    }

    // 4. Reject non-zero reserved byte [56..63].
    {
        uint8_t* badRes = static_cast<uint8_t*>(malloc(szQ2));
        CHECK(badRes != nullptr, "badRes alloc failed");
        memcpy(badRes, rawQ2, szQ2);
        badRes[60] = 1u;
        BubbleMicroUNetModelC badMod;
        bubbleMicroUNetModelInit(&badMod);
        CHECK(bubbleMicroUNetModelLoad(&badMod, badRes, szQ2) == BUBBLE_STATUS_INVALID_ARG,
              "arch=5 must reject non-zero reserved header byte");
        bubbleMicroUNetModelFree(&badMod);
        free(badRes);
    }

    bubbleMicroUNetModelFree(&modQ2);
    bubbleMicroUNetModelFree(&modQ1);
    free(rawQ2);
    free(rawQ1);
    return true;
}

// 71. (v5-1) W8A8 PW1x1 microkernel 0-ULP bitwise parity vs pure scalar int32 reference + qNaN pass-through
static bool testV5W8A8Pw1x1ZeroLsbAndQnanPassthrough() {
    struct Case {
        int32_t c0, c1, c2, outC;
        size_t planeN;
        int32_t mode;
    };
    const Case cases[] = {
        {8, 0, 0, 8, 17u, 0},
        {13, 0, 0, 7, 55u, 1},       // odd inC (<16), odd outC, non-4 & non-48 planeN
        {16, 0, 0, 16, 48u, 2},
        {22, 0, 0, 22, 100u, 3},
        {40, 22, 5, 24, 145u, 0},    // 3-segment refine_proj shape (inC=67, non-mult-16)
        {92, 0, 0, 41, 97u, 4},      // odd outC + residual linear
        {480, 0, 0, 64, 53u, 1},     // bottleneck width
    };

    uint32_t rng = 0x9E3779B9u;
    auto nextRandF = [&]() -> float {
        rng = rng * 1664525u + 1013904223u;
        return (static_cast<float>((rng >> 8) & 0xFFFFFFu) / 16777215.0f - 0.5f) * 2.5f;
    };
    auto nextRandQ8 = [&]() -> int8_t {
        rng = rng * 1664525u + 1013904223u;
        return static_cast<int8_t>(static_cast<int32_t>((rng >> 24) % 255u) - 127);
    };

    for (size_t ci = 0u; ci < sizeof(cases) / sizeof(cases[0]); ++ci) {
        const Case& tc = cases[ci];
        const int32_t inC = tc.c0 + tc.c1 + tc.c2;
        const size_t planeN = tc.planeN;
        const bool needRes = (tc.mode == 1 || tc.mode == 4);

        float* seg0 = static_cast<float*>(malloc(static_cast<size_t>(tc.c0) * planeN * sizeof(float)));
        float* seg1 = (tc.c1 > 0) ? static_cast<float*>(malloc(static_cast<size_t>(tc.c1) * planeN * sizeof(float))) : nullptr;
        float* seg2 = (tc.c2 > 0) ? static_cast<float*>(malloc(static_cast<size_t>(tc.c2) * planeN * sizeof(float))) : nullptr;
        float* resX = needRes ? static_cast<float*>(malloc(static_cast<size_t>(tc.outC) * planeN * sizeof(float))) : nullptr;
        int8_t* pwQ8 = static_cast<int8_t*>(malloc(static_cast<size_t>(tc.outC) * static_cast<size_t>(inC)));
        float* pwSc = static_cast<float*>(malloc(static_cast<size_t>(tc.outC) * sizeof(float)));
        float* pwB = static_cast<float*>(malloc(static_cast<size_t>(tc.outC) * sizeof(float)));
        float* refOut = static_cast<float*>(malloc(static_cast<size_t>(tc.outC) * planeN * sizeof(float)));
        float* gotOut = static_cast<float*>(malloc(static_cast<size_t>(tc.outC) * planeN * sizeof(float)));
        CHECK(seg0 && (tc.c1 == 0 || seg1) && (tc.c2 == 0 || seg2) &&
                  (!needRes || resX) && pwQ8 && pwSc && pwB && refOut && gotOut,
              "w8a8 case %zu alloc failed", ci);

        for (size_t i = 0u; i < static_cast<size_t>(tc.c0) * planeN; ++i) seg0[i] = nextRandF();
        for (size_t i = 0u; i < static_cast<size_t>(tc.c1) * planeN; ++i) seg1[i] = nextRandF();
        for (size_t i = 0u; i < static_cast<size_t>(tc.c2) * planeN; ++i) seg2[i] = nextRandF();
        if (needRes) {
            for (size_t i = 0u; i < static_cast<size_t>(tc.outC) * planeN; ++i) resX[i] = nextRandF();
        }
        // Exercise exact zero pixel & subnormal pixel edge cases at p=0 and p=1.
        for (int32_t ic = 0; ic < tc.c0; ++ic) {
            seg0[static_cast<size_t>(ic) * planeN + 0u] = 0.0f;
            if (planeN > 1u) seg0[static_cast<size_t>(ic) * planeN + 1u] = 1.0e-42f;
        }
        for (int32_t ic = 0; ic < tc.c1; ++ic) {
            seg1[static_cast<size_t>(ic) * planeN + 0u] = 0.0f;
            if (planeN > 1u) seg1[static_cast<size_t>(ic) * planeN + 1u] = 0.0f;
        }
        for (int32_t ic = 0; ic < tc.c2; ++ic) {
            seg2[static_cast<size_t>(ic) * planeN + 0u] = 0.0f;
            if (planeN > 1u) seg2[static_cast<size_t>(ic) * planeN + 1u] = 0.0f;
        }
        for (size_t i = 0u; i < static_cast<size_t>(tc.outC) * static_cast<size_t>(inC); ++i) pwQ8[i] = nextRandQ8();
        for (int32_t oc = 0; oc < tc.outC; ++oc) {
            pwSc[oc] = 0.001f + fabsf(nextRandF()) * 0.01f;
            pwB[oc] = nextRandF() * 0.25f;
        }

        auto readIn = [&](int32_t ic, size_t p) -> float {
            if (ic < tc.c0) return seg0[static_cast<size_t>(ic) * planeN + p];
            if (ic < tc.c0 + tc.c1) return seg1[static_cast<size_t>(ic - tc.c0) * planeN + p];
            return seg2[static_cast<size_t>(ic - tc.c0 - tc.c1) * planeN + p];
        };

        // Pure scalar int32 reference.
        int8_t* qCol = static_cast<int8_t*>(malloc(static_cast<size_t>(inC)));
        CHECK(qCol != nullptr, "qCol alloc failed");
        for (size_t p = 0u; p < planeN; ++p) {
            float maxAbs = 0.0f;
            bool nf = false;
            for (int32_t ic = 0; ic < inC; ++ic) {
                const float v = readIn(ic, p);
                if (!isfinite(v)) {
                    nf = true;
                } else {
                    const float a = fabsf(v);
                    if (a > maxAbs) maxAbs = a;
                }
            }
            float xScale = 0.0f;
            float invScale = 0.0f;
            if (!nf && maxAbs > 0.0f) {
                const float invS = 127.0f / maxAbs;
                if (isfinite(invS)) {
                    xScale = maxAbs / 127.0f;
                    invScale = invS;
                }
            }
            for (int32_t ic = 0; ic < inC; ++ic) {
                if (nf || invScale == 0.0f) {
                    qCol[ic] = 0;
                } else {
                    const float sc = readIn(ic, p) * invScale;
                    int32_t q = static_cast<int32_t>(sc >= 0.0f ? (sc + 0.5f) : (sc - 0.5f));
                    if (q > 127) q = 127;
                    if (q < -127) q = -127;
                    qCol[ic] = static_cast<int8_t>(q);
                }
            }
            for (int32_t oc = 0; oc < tc.outC; ++oc) {
                const int8_t* wRow = pwQ8 + static_cast<size_t>(oc) * static_cast<size_t>(inC);
                int32_t dot = 0;
                for (int32_t ic = 0; ic < inC; ++ic) {
                    dot += static_cast<int32_t>(qCol[ic]) * static_cast<int32_t>(wRow[ic]);
                }
                const float val = nf ? NAN : (pwB[oc] + static_cast<float>(dot) * (xScale * pwSc[oc]));
                float outV = 0.0f;
                const float rx = needRes ? resX[static_cast<size_t>(oc) * planeN + p] : 0.0f;
                if (tc.mode == 1) outV = refSiluHost(rx + val);
                else if (tc.mode == 2) outV = refSigmoidHost(val);
                else if (tc.mode == 3) outV = val;
                else if (tc.mode == 4) outV = rx + val;
                else outV = refSiluHost(val);
                refOut[static_cast<size_t>(oc) * planeN + p] = outV;
            }
        }
        free(qCol);

        const int32_t tCounts[2] = {1, 4};
        for (int32_t ti = 0; ti < 2; ++ti) {
            bubbleMicroUNetSetThreadCount(tCounts[ti]);
            memset(gotOut, 0xCC, static_cast<size_t>(tc.outC) * planeN * sizeof(float));
            CHECK(bubbleMicroUNetRunPw1x1W8A8ForTest(
                      seg0, tc.c0, seg1, tc.c1, seg2, tc.c2, resX,
                      tc.outC, planeN, pwQ8, pwSc, pwB, tc.mode, gotOut) == BUBBLE_STATUS_OK,
                  "w8a8 case %zu T=%d failed", ci, tCounts[ti]);
            const size_t total = static_cast<size_t>(tc.outC) * planeN;
            for (size_t i = 0u; i < total; ++i) {
                const uint32_t u = floatUlpDiffHost(gotOut[i], refOut[i]);
                CHECK(u == 0u,
                      "w8a8 case %zu (inC=%d outC=%d hw=%zu mode=%d T=%d) ULP=%u at %zu (got=%.9g ref=%.9g)",
                      ci, inC, tc.outC, planeN, tc.mode, tCounts[ti], u, i, gotOut[i], refOut[i]);
            }
        }

        // Verify qNaN / +Inf pass-through on pixel p=3 (and untouched neighbors!).
        if (planeN > 5u) {
            const float saved3 = seg0[3u];
            const float saved5 = seg0[5u];
            seg0[3u] = NAN;
            seg0[5u] = INFINITY;
            CHECK(bubbleMicroUNetRunPw1x1W8A8ForTest(
                      seg0, tc.c0, seg1, tc.c1, seg2, tc.c2, resX,
                      tc.outC, planeN, pwQ8, pwSc, pwB, tc.mode, gotOut) == BUBBLE_STATUS_OK,
                  "w8a8 qNaN case %zu failed", ci);
            for (int32_t oc = 0; oc < tc.outC; ++oc) {
                const float v3 = gotOut[static_cast<size_t>(oc) * planeN + 3u];
                const float v5 = gotOut[static_cast<size_t>(oc) * planeN + 5u];
                const float v4 = gotOut[static_cast<size_t>(oc) * planeN + 4u];
                CHECK(isnan(v3) && isnan(v5),
                      "w8a8 case %zu oc=%d must propagate qNaN on NaN/Inf input (v3=%.9g v5=%.9g)", ci, oc, v3, v5);
                CHECK(floatUlpDiffHost(v4, refOut[static_cast<size_t>(oc) * planeN + 4u]) == 0u,
                      "w8a8 case %zu oc=%d neighbor finite pixel must stay bit-exact", ci, oc);
            }
            seg0[3u] = saved3;
            seg0[5u] = saved5;
        }

        // Verify -128 weight rejection in test helper.
        pwQ8[0] = static_cast<int8_t>(-128);
        CHECK(bubbleMicroUNetRunPw1x1W8A8ForTest(
                  seg0, tc.c0, seg1, tc.c1, seg2, tc.c2, resX,
                  tc.outC, planeN, pwQ8, pwSc, pwB, tc.mode, gotOut) == BUBBLE_STATUS_INVALID_ARG,
              "w8a8 test helper must reject -128 weight");

        free(seg0);
        free(seg1);
        free(seg2);
        free(resX);
        free(pwQ8);
        free(pwSc);
        free(pwB);
        free(refOut);
        free(gotOut);
    }

    bubbleMicroUNetSetThreadCount(1);
    return true;
}

// 72. (v5-1) Vectorized 15x1 + 1x15 StripDW 0-ULP parity vs naive scalar reference + arch=4 zero-strip equivalence
static bool testV5StripDw15x1And1x15ZeroUlpParity() {
    struct DimCase {
        int32_t ch, h, w;
    };
    const DimCase dims[] = {
        {3, 5, 7},      // < 15 on both axes (border fallback)
        {4, 15, 15},    // exact 15x15 boundary
        {5, 19, 23},    // odd non-4-aligned dims
        {4, 96, 96},    // enc2 S=384 scale
        {2, 192, 192},  // enc1 S=384 scale
    };

    uint32_t rng = 0x31415926u;
    auto nextRandF = [&]() -> float {
        rng = rng * 1664525u + 1013904223u;
        return (static_cast<float>((rng >> 8) & 0xFFFFFFu) / 16777215.0f - 0.5f) * 1.25f;
    };

    for (size_t di = 0u; di < sizeof(dims) / sizeof(dims[0]); ++di) {
        const int32_t ch = dims[di].ch;
        const int32_t H = dims[di].h;
        const int32_t W = dims[di].w;
        const size_t planeN = static_cast<size_t>(H) * static_cast<size_t>(W);
        const size_t total = static_cast<size_t>(ch) * planeN;

        float* src = static_cast<float*>(malloc(total * sizeof(float)));
        float* initDst = static_cast<float*>(malloc(total * sizeof(float)));
        float* gotDst = static_cast<float*>(malloc(total * sizeof(float)));
        float* refDst = static_cast<float*>(malloc(total * sizeof(float)));
        float* svW = static_cast<float*>(malloc(static_cast<size_t>(ch) * 15u * sizeof(float)));
        float* svB = static_cast<float*>(malloc(static_cast<size_t>(ch) * sizeof(float)));
        float* shW = static_cast<float*>(malloc(static_cast<size_t>(ch) * 15u * sizeof(float)));
        float* shB = static_cast<float*>(malloc(static_cast<size_t>(ch) * sizeof(float)));
        CHECK(src && initDst && gotDst && refDst && svW && svB && shW && shB, "strip test alloc failed");

        for (size_t i = 0u; i < total; ++i) {
            src[i] = nextRandF();
            initDst[i] = nextRandF();
        }
        for (size_t i = 0u; i < static_cast<size_t>(ch) * 15u; ++i) {
            svW[i] = nextRandF();
            shW[i] = nextRandF();
        }
        for (int32_t c = 0; c < ch; ++c) {
            svB[c] = nextRandF();
            shB[c] = nextRandF();
        }

        memcpy(gotDst, initDst, total * sizeof(float));
        memcpy(refDst, initDst, total * sizeof(float));

        CHECK(bubbleMicroUNetRunStripDwForTest(src, ch, H, W, svW, svB, shW, shB, gotDst) == BUBBLE_STATUS_OK,
              "strip case %zu failed", di);

        // Exact scalar reference: dst += stripV(src), then dst += stripH(src), strictly in k = -7..+7 order.
        for (int32_t c = 0; c < ch; ++c) {
            const float* sPlane = src + static_cast<size_t>(c) * planeN;
            float* rPlane = refDst + static_cast<size_t>(c) * planeN;
            const float* kv = svW + static_cast<size_t>(c) * 15u;
            const float* kh = shW + static_cast<size_t>(c) * 15u;
            for (int32_t y = 0; y < H; ++y) {
                for (int32_t x = 0; x < W; ++x) {
                    float accV = svB[c];
                    for (int32_t ky = -7; ky <= 7; ++ky) {
                        const int32_t ry = y + ky;
                        if (ry >= 0 && ry < H) {
                            accV += sPlane[static_cast<size_t>(ry) * static_cast<size_t>(W) + static_cast<size_t>(x)] * kv[ky + 7];
                        }
                    }
                    rPlane[static_cast<size_t>(y) * static_cast<size_t>(W) + static_cast<size_t>(x)] += accV;
                }
            }
            for (int32_t y = 0; y < H; ++y) {
                for (int32_t x = 0; x < W; ++x) {
                    float accH = shB[c];
                    for (int32_t kx = -7; kx <= 7; ++kx) {
                        const int32_t rx = x + kx;
                        if (rx >= 0 && rx < W) {
                            accH += sPlane[static_cast<size_t>(y) * static_cast<size_t>(W) + static_cast<size_t>(rx)] * kh[kx + 7];
                        }
                    }
                    rPlane[static_cast<size_t>(y) * static_cast<size_t>(W) + static_cast<size_t>(x)] += accH;
                }
            }
        }

        for (size_t i = 0u; i < total; ++i) {
            const uint32_t u = floatUlpDiffHost(gotDst[i], refDst[i]);
            CHECK(u == 0u,
                  "strip case %zu (%dx%dx%d) ULP=%u at %zu (got=%.9g ref=%.9g)",
                  di, ch, H, W, u, i, gotDst[i], refDst[i]);
        }

        free(src);
        free(initDst);
        free(gotDst);
        free(refDst);
        free(svW);
        free(svB);
        free(shW);
        free(shB);
    }

    // Also verify arch=5 quantMode=1 with zero StripDW weights & biases produces 0-LSB identical
    // output to arch=4 quantMode=1 with identical shared weights (end-to-end layer order parity proof!).
    {
        const uint16_t S = 256u, c0 = 8u, c1 = 12u, c2 = 16u, c3 = 20u, cb = 24u, nBot = 2u, cr = 12u;
        const uint16_t outCh = 3u, inCh = 5u, dAttn = 16u, heads = 4u;
        uint8_t* raw4 = nullptr;
        size_t sz4 = 0u;
        CHECK(buildSyntheticArch4Mabm(S, c0, c1, c2, c3, cb, nBot, cr, outCh, inCh, dAttn, heads, 1u, &raw4, &sz4),
              "zero-strip arch4 build failed");

        uint32_t w4 = 0u, b4 = 0u, s4 = 0u, w5 = 0u, b5 = 0u, s5 = 0u;
        size_t f4 = 0u, f5 = 0u;
        CHECK(bubbleComputeArch4ParamCounts(c0, c1, c2, c3, cb, nBot, cr, outCh, inCh, dAttn, heads, 1u,
                                            &w4, &b4, &s4, &f4) == BUBBLE_STATUS_OK &&
                  bubbleComputeArch5ParamCounts(c0, c1, c2, c3, cb, nBot, cr, outCh, inCh, dAttn, heads, 1u,
                                                &w5, &b5, &s5, &f5) == BUBBLE_STATUS_OK,
              "zero-strip param counts failed");

        // Splice 0-valued StripDW layers right after enc1_res.dw and enc2_res.dw into an arch=5 W8A32 file.
        uint8_t* raw5 = static_cast<uint8_t*>(calloc(f5, 1u));
        CHECK(raw5 != nullptr, "raw5 alloc failed");
        memcpy(raw5, raw4, 64u);
        writeLe32Host(raw5 + 8, BUBBLE_MABM_ARCH_V5_ID);
        writeLe32Host(raw5 + 16, w5);
        writeLe32Host(raw5 + 20, b5);
        writeLe32Host(raw5 + 52, s5);

        // Compute exact bias & weight split points in arch=4 right after enc1_res.dw and enc2_res.dw:
        // enc0_conv(c0, 45) + enc0_res(c0 dw + c0 pw) + down1(c0 dw + c1 pw) + enc1_res.dw(c1, 9)
        const size_t bSplit1 = c0 + (c0 + c0) + (c0 + c1) + c1;
        const size_t wSplit1 = static_cast<size_t>(c0) * 45u + c0 * 9u + c0 * c0 + c0 * 9u + c1 * c0 + c1 * 9u;
        // + enc1_res.pw(c1, c1) + down2(c1 dw + c2 pw) + enc2_res.dw(c2, 9)
        const size_t bSplit2 = bSplit1 + c1 + (c1 + c2) + c2;
        const size_t wSplit2 = wSplit1 + static_cast<size_t>(c1) * c1 + c1 * 9u + c2 * c1 + c2 * 9u;

        const uint8_t* s4Ptr = raw4 + 64u;
        const uint8_t* w4Ptr = s4Ptr + static_cast<size_t>(s4) * 2u;
        const uint8_t* b4Ptr = w4Ptr + static_cast<size_t>(w4);
        uint8_t* s5Ptr = raw5 + 64u;
        uint8_t* w5Ptr = s5Ptr + static_cast<size_t>(s5) * 2u;
        uint8_t* b5Ptr = w5Ptr + static_cast<size_t>(w5);

        const uint16_t oneScaleFp16 = f32ToF16Host(0.001f);
        auto fillScale = [&](uint8_t* dst, size_t count) {
            for (size_t i = 0u; i < count; ++i) writeLe16Host(dst + i * 2u, oneScaleFp16);
        };

        // Scales (2 bytes each)
        memcpy(s5Ptr, s4Ptr, bSplit1 * 2u);
        fillScale(s5Ptr + bSplit1 * 2u, 2u * c1);
        memcpy(s5Ptr + (bSplit1 + 2u * c1) * 2u, s4Ptr + bSplit1 * 2u, (bSplit2 - bSplit1) * 2u);
        fillScale(s5Ptr + (bSplit2 + 2u * c1) * 2u, 2u * c2);
        memcpy(s5Ptr + (bSplit2 + 2u * c1 + 2u * c2) * 2u, s4Ptr + bSplit2 * 2u, (b4 - bSplit2) * 2u);

        // Weights (1 byte each; StripDW entries stay 0 from calloc)
        memcpy(w5Ptr, w4Ptr, wSplit1);
        memcpy(w5Ptr + wSplit1 + 30u * c1, w4Ptr + wSplit1, wSplit2 - wSplit1);
        memcpy(w5Ptr + wSplit2 + 30u * c1 + 30u * c2, w4Ptr + wSplit2, w4 - wSplit2);

        // Biases (4 bytes each; StripDW entries stay +0.0f from calloc)
        memcpy(b5Ptr, b4Ptr, bSplit1 * 4u);
        memcpy(b5Ptr + (bSplit1 + 2u * c1) * 4u, b4Ptr + bSplit1 * 4u, (bSplit2 - bSplit1) * 4u);
        memcpy(b5Ptr + (bSplit2 + 2u * c1 + 2u * c2) * 4u, b4Ptr + bSplit2 * 4u, (b4 - bSplit2) * 4u);

        writeLe32Host(raw5 + 24, bubbleComputeCrc32(raw5 + 64u, f5 - 64u));

        BubbleMicroUNetModelC m4, m5;
        bubbleMicroUNetModelInit(&m4);
        bubbleMicroUNetModelInit(&m5);
        CHECK(bubbleMicroUNetModelLoad(&m4, raw4, sz4) == BUBBLE_STATUS_OK &&
                  bubbleMicroUNetModelLoad(&m5, raw5, f5) == BUBBLE_STATUS_OK,
              "zero-strip arch4/arch5 load failed");

        const size_t nPix = static_cast<size_t>(S) * static_cast<size_t>(S);
        float* inp = static_cast<float*>(malloc(5u * nPix * sizeof(float)));
        float* o4s = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* o4r = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* o4n = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* o5s = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* o5r = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* o5n = static_cast<float*>(malloc(nPix * sizeof(float)));
        CHECK(inp && o4s && o4r && o4n && o5s && o5r && o5n, "zero-strip io alloc failed");
        for (size_t i = 0u; i < 5u * nPix; ++i) inp[i] = 0.5f + nextRandF() * 0.3f;

        bubbleMicroUNetSetThreadCount(1);
        CHECK(bubbleMicroUNetForwardV4(&m4, nullptr, inp, o4s, o4r, o4n, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK &&
                  bubbleMicroUNetForwardV4(&m5, nullptr, inp, o5s, o5r, o5n, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "zero-strip arch4/arch5 forward failed");
        CHECK(memcmp(o4s, o5s, nPix * sizeof(float)) == 0 &&
                  memcmp(o4r, o5r, nPix * sizeof(float)) == 0 &&
                  memcmp(o4n, o5n, nPix * sizeof(float)) == 0,
              "arch=5 with zero StripDW weights must be 0-LSB identical to arch=4");

        free(inp);
        free(o4s);
        free(o4r);
        free(o4n);
        free(o5s);
        free(o5r);
        free(o5n);
        bubbleMicroUNetModelFree(&m4);
        bubbleMicroUNetModelFree(&m5);
        free(raw4);
        free(raw5);
    }
    return true;
}

// 73. (v5-1) v5-Unified (S=384), v5-Unified-Wide (S=384), & v5-Fast (S=320) W8A8 determinism & C++ bench
static bool testV5Arch5UnifiedS384AndFastS320DeterminismAndBench() {
    struct V5Spec {
        const char* name;
        uint16_t S, c0, c1, c2, c3, cb, nBot, cr, outCh, inCh, dAttn, heads;
    };
    const V5Spec specs[3] = {
        {"v5-Unified-S384", 384u, 20u, 36u, 80u, 176u, 400u, 4u, 24u, 3u, 5u, 96u, 4u},
        {"v5-Unified-Wide-S384", 384u, 24u, 40u, 92u, 208u, 480u, 4u, 24u, 3u, 5u, 96u, 4u},
        {"v5-Fast-S320", 320u, 20u, 32u, 72u, 160u, 400u, 4u, 20u, 3u, 5u, 96u, 4u},
    };

    for (int32_t si = 0; si < 3; ++si) {
        const V5Spec& sp = specs[si];
        uint8_t* raw = nullptr;
        size_t rawSize = 0u;
        CHECK(buildSyntheticArch5Mabm(sp.S, sp.c0, sp.c1, sp.c2, sp.c3, sp.cb,
                                      sp.nBot, sp.cr, sp.outCh, sp.inCh, sp.dAttn, sp.heads, 2u,
                                      &raw, &rawSize),
              "%s buildSyntheticArch5Mabm failed", sp.name);

        BubbleMicroUNetModelC model;
        bubbleMicroUNetModelInit(&model);
        CHECK(bubbleMicroUNetModelLoad(&model, raw, rawSize) == BUBBLE_STATUS_OK && model.loaded == 1u,
              "%s load failed", sp.name);
        free(raw);

        BubbleMicroUNetArenaC arena;
        bubbleMicroUNetArenaInit(&arena);
        CHECK(bubbleMicroUNetArenaEnsureForModel(&arena, &model) == BUBBLE_STATUS_OK &&
                  arena.stripQ8Buf != nullptr && arena.stripQ8Scale != nullptr && arena.stripQ8NonFinite != nullptr,
              "%s arena ensure failed", sp.name);

        TestImage img;
        CHECK(img.init(static_cast<int32_t>(sp.S), static_cast<int32_t>(sp.S), 232), "%s img init failed", sp.name);
        const int32_t mid = static_cast<int32_t>(sp.S) / 2;
        img.ellipse(mid, mid, mid / 2, mid / 2 - 8, 12, 0);
        img.ellipse(mid, mid, mid / 2 - 5, mid / 2 - 13, 252, 0);
        img.drawText(mid, mid, 3, 3, 10, 18);

        const size_t nPix = static_cast<size_t>(sp.S) * static_cast<size_t>(sp.S);
        float* in5 = static_cast<float*>(malloc(5u * nPix * sizeof(float)));
        float* s1 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* r1 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* n1 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* s4 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* r4 = static_cast<float*>(malloc(nPix * sizeof(float)));
        float* n4 = static_cast<float*>(malloc(nPix * sizeof(float)));
        CHECK(in5 && s1 && r1 && n1 && s4 && r4 && n4, "%s io alloc failed", sp.name);

        CHECK(bubbleBuildMicroUNetInputRgbaV4(
                  img.rgba, img.stride, static_cast<int32_t>(sp.S), 5,
                  static_cast<float>(mid), static_cast<float>(mid), 0u, in5) == BUBBLE_STATUS_OK,
              "%s input build failed", sp.name);

        bubbleMicroUNetSetThreadCount(1);
        CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s1, r1, n1, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "%s 1T warmup failed", sp.name);
        const double t1Start = nowMs();
        CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s1, r1, n1, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "%s 1T forward failed", sp.name);
        const double t1Ms = nowMs() - t1Start;

        bubbleMicroUNetSetThreadCount(4);
        CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s4, r4, n4, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "%s 4T warmup failed", sp.name);
        const double t4Start = nowMs();
        CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s4, r4, n4, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
              "%s 4T forward failed", sp.name);
        const double t4Ms = nowMs() - t4Start;

        CHECK(memcmp(s1, s4, nPix * sizeof(float)) == 0 &&
                  memcmp(r1, r4, nPix * sizeof(float)) == 0 &&
                  memcmp(n1, n4, nPix * sizeof(float)) == 0,
              "%s 1T vs 4T output must be 0-LSB identical", sp.name);

        for (size_t i = 0u; i < nPix; ++i) {
            CHECK(isfinite(s1[i]) && s1[i] >= 0.0f && s1[i] <= 1.0f &&
                      isfinite(r1[i]) && r1[i] >= 0.0f && r1[i] <= 1.0f &&
                      isfinite(n1[i]) && n1[i] >= 0.0f && n1[i] <= 1.0f,
                  "%s non-finite/out-of-range output at %zu", sp.name, i);
        }

        const size_t ramBytes = bubbleMicroUNetModelResidentWeightBytes(&model);
        printf("  [V5-BENCH] %s (S=%u, file=%zu B, W=%u, RAM=%zu B): 1T=%.2f ms, 4T=%.2f ms\n",
               sp.name, sp.S, rawSize, model.weightCount, ramBytes, t1Ms, t4Ms);

        // Verify full-model qNaN pass-through on first spec.
        if (si == 0) {
            bubbleMicroUNetSetThreadCount(1);
            in5[0] = NAN;
            CHECK(bubbleMicroUNetForwardV4(&model, &arena, in5, s1, r1, n1, nullptr, nullptr, nullptr, 0) == BUBBLE_STATUS_OK,
                  "%s qNaN forward failed", sp.name);
            bool foundNan = false;
            for (size_t i = 0u; i < nPix; ++i) {
                if (isnan(s1[i])) {
                    foundNan = true;
                    break;
                }
            }
            CHECK(foundNan, "%s non-finite input must propagate qNaN through arch=5 W8A8 forward", sp.name);
        }

        free(in5);
        free(s1);
        free(r1);
        free(n1);
        free(s4);
        free(r4);
        free(n4);
        bubbleMicroUNetArenaFree(&arena);
        bubbleMicroUNetModelFree(&model);
    }

    bubbleMicroUNetSetThreadCount(1);
    return true;
}

static bool testV5ExactAreaResamplerZeroLsbStripAndRoiInvariance() {
    // 1. Non-integer area downscale (317x421 -> 109x145): full-image vs 5 horizontal strips MUST be 0-LSB identical.
    constexpr int32_t kSrcW = 317;
    constexpr int32_t kSrcH = 421;
    constexpr int32_t kDstW = 109;
    constexpr int32_t kDstH = 145;
    const size_t srcBytes = static_cast<size_t>(kSrcW) * kSrcH * 4u;
    const size_t dstBytes = static_cast<size_t>(kDstW) * kDstH * 4u;
    uint8_t* src = static_cast<uint8_t*>(malloc(srcBytes));
    uint8_t* fullDst = static_cast<uint8_t*>(malloc(dstBytes));
    uint8_t* stripDst = static_cast<uint8_t*>(malloc(dstBytes));
    CHECK(src != nullptr && fullDst != nullptr && stripDst != nullptr, "resampler test alloc failed");
    for (int32_t y = 0; y < kSrcH; ++y) {
        for (int32_t x = 0; x < kSrcW; ++x) {
            uint8_t* px = src + (static_cast<size_t>(y) * kSrcW + static_cast<size_t>(x)) * 4u;
            const bool border = (x == 111) || (y == 203);
            px[0] = border ? 0u : static_cast<uint8_t>((x * 7 + y * 3) & 255);
            px[1] = border ? 0u : static_cast<uint8_t>((x * 5 + y * 11) & 255);
            px[2] = border ? 0u : static_cast<uint8_t>((x * 13 + y * 2) & 255);
            px[3] = 255u;
        }
    }

    memset(fullDst, 0xCC, dstBytes);
    CHECK(bubbleResampleAreaRgbaStrip(
              src, kSrcW, kSrcH, kSrcW * 4, 0, kSrcH,
              kDstW, kDstH, 0, kDstH,
              fullDst, kDstW * 4) == BUBBLE_STATUS_OK,
          "full area strip resample failed");

    const int32_t expectedLineDx = static_cast<int32_t>((111LL * kDstW) / kSrcW);
    int32_t darkHits = 0;
    for (int32_t dy = 10; dy < kDstH - 10; ++dy) {
        const uint8_t* p = fullDst + (static_cast<size_t>(dy) * kDstW + static_cast<size_t>(expectedLineDx)) * 4u;
        const uint8_t* pL = fullDst + (static_cast<size_t>(dy) * kDstW + static_cast<size_t>(expectedLineDx - 1)) * 4u;
        if (p[0] < 180u || pL[0] < 180u) ++darkHits;
    }
    CHECK(darkHits > (kDstH - 20) / 2, "1px vertical border must survive >2x area downscale (darkHits=%d)", darkHits);

    memset(stripDst, 0x33, dstBytes);
    const int32_t bandRows = 29;
    for (int32_t dy0 = 0; dy0 < kDstH; dy0 += bandRows) {
        const int32_t dy1 = (dy0 + bandRows < kDstH) ? (dy0 + bandRows) : kDstH;
        const int32_t sy0 = static_cast<int32_t>((static_cast<int64_t>(dy0) * kSrcH) / kDstH);
        const int32_t sy1 = static_cast<int32_t>(((static_cast<int64_t>(dy1) * kSrcH) - 1LL) / kDstH) + 1;
        CHECK(bubbleResampleAreaRgbaStrip(
                  src + static_cast<size_t>(sy0) * kSrcW * 4u,
                  kSrcW, sy1 - sy0, kSrcW * 4, sy0, kSrcH,
                  kDstW, kDstH, dy0, dy1,
                  stripDst + static_cast<size_t>(dy0) * kDstW * 4u, kDstW * 4) == BUBBLE_STATUS_OK,
              "strip area resample failed at dy0=%d", dy0);
    }
    CHECK(memcmp(fullDst, stripDst, dstBytes) == 0,
          "area downscale full vs 5-strip MUST be 0-LSB identical");

    // 2. Bilinear upscale (97x83 -> 211x199): full vs 4-strip MUST be 0-LSB identical.
    constexpr int32_t kUpW = 211;
    constexpr int32_t kUpH = 199;
    const size_t upBytes = static_cast<size_t>(kUpW) * kUpH * 4u;
    uint8_t* upFull = static_cast<uint8_t*>(malloc(upBytes));
    uint8_t* upStrip = static_cast<uint8_t*>(malloc(upBytes));
    CHECK(upFull != nullptr && upStrip != nullptr, "upscale test alloc failed");
    CHECK(bubbleResampleAreaRgbaStrip(
              src, 97, 83, kSrcW * 4, 0, 83,
              kUpW, kUpH, 0, kUpH,
              upFull, kUpW * 4) == BUBBLE_STATUS_OK,
          "full upscale resample failed");
    for (int32_t dy0 = 0; dy0 < kUpH; dy0 += 50) {
        const int32_t dy1 = (dy0 + 50 < kUpH) ? (dy0 + 50) : kUpH;
        CHECK(bubbleResampleAreaRgbaStrip(
                  src, 97, 83, kSrcW * 4, 0, 83,
                  kUpW, kUpH, dy0, dy1,
                  upStrip + static_cast<size_t>(dy0) * kUpW * 4u, kUpW * 4) == BUBBLE_STATUS_OK,
              "strip upscale resample failed");
    }
    CHECK(memcmp(upFull, upStrip, upBytes) == 0,
          "upscale full vs strip MUST be 0-LSB identical");

    // 3. Square ROI resampler with off-page padding on left & top -> 320x320.
    constexpr int32_t kRoiSpan = 400;
    constexpr int32_t kDstSize = 320;
    constexpr int32_t kHdW = 317;
    constexpr int32_t kHdH = 367;
    const size_t roiBytes = static_cast<size_t>(kDstSize) * kDstSize * 4u;
    uint8_t* roiFull = static_cast<uint8_t*>(malloc(roiBytes));
    uint8_t* roiStrip = static_cast<uint8_t*>(malloc(roiBytes));
    CHECK(roiFull != nullptr && roiStrip != nullptr, "roi test alloc failed");
    CHECK(bubbleResampleAreaRgbaSquareRoi(
              src, kHdW, kHdH, kSrcW * 4, 0,
              -45, -33, kRoiSpan, 0, 0, kHdW, kHdH,
              kDstSize, 0, kDstSize,
              250u, 240u, 230u,
              roiFull, kDstSize * 4) == BUBBLE_STATUS_OK,
          "full square ROI resample failed");
    CHECK(roiFull[0] == 250u && roiFull[1] == 240u && roiFull[2] == 230u && roiFull[3] == 255u,
          "square ROI padding corner mismatch: (%u,%u,%u,%u)",
          roiFull[0], roiFull[1], roiFull[2], roiFull[3]);

    for (int32_t dy0 = 0; dy0 < kDstSize; dy0 += 80) {
        const int32_t dy1 = dy0 + 80;
        const int32_t vy0 = static_cast<int32_t>((static_cast<int64_t>(dy0) * kRoiSpan) / kDstSize);
        const int32_t vy1 = static_cast<int32_t>(((static_cast<int64_t>(dy1) * kRoiSpan) - 1LL) / kDstSize);
        int32_t sy0 = vy0 - 33;
        int32_t sy1 = vy1 - 33;
        if (sy0 < 0) sy0 = 0;
        if (sy1 >= kHdH) sy1 = kHdH - 1;
        if (sy0 > sy1) {
            sy0 = 0;
            sy1 = 0;
        }
        CHECK(bubbleResampleAreaRgbaSquareRoi(
                  src + static_cast<size_t>(sy0) * kSrcW * 4u,
                  kHdW, sy1 - sy0 + 1, kSrcW * 4, sy0,
                  -45, -33, kRoiSpan, 0, 0, kHdW, kHdH,
                  kDstSize, dy0, dy1,
                  250u, 240u, 230u,
                  roiStrip + static_cast<size_t>(dy0) * kDstSize * 4u, kDstSize * 4) == BUBBLE_STATUS_OK,
              "strip square ROI resample failed at dy0=%d", dy0);
    }
    CHECK(memcmp(roiFull, roiStrip, roiBytes) == 0,
          "square ROI full vs 4-strip MUST be 0-LSB identical");

    // 4. Invalid-arg defenses.
    CHECK(bubbleResampleAreaRgbaStrip(
              src, kSrcW, 10, kSrcW * 4, 0, kSrcH,
              kDstW, kDstH, 50, 60,
              fullDst, kDstW * 4) == BUBBLE_STATUS_INVALID_ARG,
          "uncovered strip rows must return INVALID_ARG");
    CHECK(bubbleResampleAreaRgbaSquareRoi(
              src, kHdW, 10, kSrcW * 4, 0,
              0, 0, kRoiSpan, 0, 0, kHdW, kHdH,
              kDstSize, 100, 120,
              255u, 255u, 255u,
              roiFull, kDstSize * 4) == BUBBLE_STATUS_INVALID_ARG,
          "uncovered ROI strip rows must return INVALID_ARG");

    free(roiStrip);
    free(roiFull);
    free(upStrip);
    free(upFull);
    free(stripDst);
    free(fullDst);
    free(src);
    return true;
}

static bool testS13F03RoundToI32SaturationBounds() {
    // 1. computeLocalBubbleBounds with extreme finite ratio=1e20f, NaN, +Inf, and extreme coordinates.
    const float nanVal = 0.0f / 0.0f;
    const float infVal = 1.0f / 0.0f;
    const BubbleRegionC hugeRatioReg = computeLocalBubbleBounds(1000.0f, 1400.0f, 2000, 2800, 280, 720, 1.0e20f);
    CHECK(hugeRatioReg.sw == 1440 && hugeRatioReg.sh == 1440,
          "huge finite ratio must saturate cleanly to maxRadius*2 (got %dx%d)", hugeRatioReg.sw, hugeRatioReg.sh);
    CHECK(hugeRatioReg.sx >= 0 && hugeRatioReg.sy >= 0 &&
              hugeRatioReg.sx + hugeRatioReg.sw <= 2000 && hugeRatioReg.sy + hugeRatioReg.sh <= 2800,
          "huge finite ratio region out of page bounds");

    const BubbleRegionC nanRatioReg = computeLocalBubbleBounds(nanVal, infVal, 2000, 2800, 280, 720, nanVal);
    CHECK(nanRatioReg.sw > 0 && nanRatioReg.sh > 0 &&
              nanRatioReg.sx >= 0 && nanRatioReg.sy >= 0 &&
              nanRatioReg.sx + nanRatioReg.sw <= 2000 && nanRatioReg.sy + nanRatioReg.sh <= 2800,
          "NaN/Inf local bounds must clamp safely");

    const BubbleRegionC hugeCoordReg = computeLocalBubbleBounds(1.0e20f, -1.0e20f, 2000, 2800, 280, 720, infVal);
    CHECK(hugeCoordReg.sw > 0 && hugeCoordReg.sh > 0 &&
              hugeCoordReg.sx >= 0 && hugeCoordReg.sy >= 0 &&
              hugeCoordReg.sx + hugeCoordReg.sw <= 2000 && hugeCoordReg.sy + hugeCoordReg.sh <= 2800,
          "huge coordinate local bounds must clamp safely");

    // 2. planBubbleBands with INT32_MAX / 2 width AND with ratio > 2.2 where 2.5 * width > INT32_MAX.
    BubbleBandC bands[BUBBLE_MAX_BANDS];
    const int32_t halfMaxW = INT32_MAX / 2;
    const int32_t singleCount = planBubbleBands(halfMaxW, INT32_MAX, bands, BUBBLE_MAX_BANDS);
    CHECK(singleCount == 1 && bands[0].sw == halfMaxW && bands[0].sh == INT32_MAX,
          "planBubbleBands(INT32_MAX/2, INT32_MAX) expected 1 band, got %d", singleCount);

    const int32_t overflowBandW = 900000000;  // 2.5 * width = 2.25e9 > INT32_MAX, height/width = 2.386 > 2.2
    const int32_t multiCount = planBubbleBands(overflowBandW, INT32_MAX, bands, BUBBLE_MAX_BANDS);
    CHECK(multiCount >= 2 && multiCount <= BUBBLE_MAX_BANDS,
          "planBubbleBands(9e8, INT32_MAX) expected 2..%d bands, got %d", BUBBLE_MAX_BANDS, multiCount);
    for (int32_t i = 0; i < multiCount; ++i) {
        CHECK(bands[i].sx == 0 && bands[i].sw == overflowBandW &&
                  bands[i].sy >= 0 && bands[i].sh > 0 &&
                  static_cast<int64_t>(bands[i].sy) + static_cast<int64_t>(bands[i].sh) <= static_cast<int64_t>(INT32_MAX),
              "invalid band %d: sy=%d sh=%d", i, bands[i].sy, bands[i].sh);
    }
    CHECK(static_cast<int64_t>(bands[multiCount - 1].sy) + static_cast<int64_t>(bands[multiCount - 1].sh) ==
              static_cast<int64_t>(INT32_MAX),
          "last band must cover full height");
    return true;
}

static void runTest(const char* name, bool (*fn)()) {
    gTestsRun += 1;
    const double t0 = nowMs();
    if (fn()) {
        printf("[PASS] %s (%.1f ms)\n", name, nowMs() - t0);
        fflush(stdout);
    } else {
        gTestsFailed += 1;
        fprintf(stderr, "[FAIL] %s (%.1f ms)\n", name, nowMs() - t0);
        fflush(stderr);
    }
}

}  // namespace

int main() {
    runTest("white_bubble_with_text", testWhiteBubbleWithText);
    runTest("dark_inverted_bubble", testDarkInvertedBubble);
    runTest("narration_box", testNarrationBox);
    runTest("panel_containing_bubble_rejected", testPanelContainingBubbleRejected);
    runTest("clothing_folds_rejected", testClothingFoldsRejected);
    runTest("outline_gaps_1_to_3px_sealed", testOutlineGapsSealed);
    runTest("tinted_gradient_background", testTintedGradientBackground);
    runTest("long_strip_bands_and_dedupe", testLongStripBandsAndDedupe);
    runTest("local_seed_floating_text", testLocalSeedFloatingText);
    runTest("local_edge_clamp_and_256_low_mem", testLocalEdgeClampAndLowMemMode);
    runTest("reading_order_rtl_ltr_vertical", testReadingOrderSorting);
    runTest("premul_alpha_stride_logical_and_invert", testPremulAlphaStrideLogicalAndInvert);
    runTest("cooperative_cancellation", testCooperativeCancellation);
    runTest("invalid_and_edge_inputs", testInvalidAndEdgeInputs);
    runTest("full_page_1600x2400_and_benchmark", testFullPage1600x2400AndBenchmark);
    runTest("micro_unet_and_guided_filter_golden_parity", testMicroUNetAndGuidedFilterGoldenParity);
    runTest("mabm_safety_validation_and_epoch_cancel", testMabmSafetyValidationAndEpochCancel);
    runTest("classic_fallback_shadow_and_eink_sticker", testClassicFallbackShadowAndEinkSticker);
    runTest("ds_res_block_dilation2_boundary", testDSResBlockDilation2Boundary);
    runTest("stage3_barrier_neck_cut_vs_twin_merged_bubble", testStage3BarrierNeckCutVsTwinMergedBubble);
    runTest("stage3_sieve_and_quality_gates", testStage3SieveAndQualityGates);
    runTest("stage4_white_core_shave_dark_spikes", testStage4WhiteCoreShaveDarkSpikes);
    runTest("stage4_aa_preserving_hole_fill", testStage4AaPreservingHoleFill);
    runTest("arena_repeated_init_forward_free_zero_leaks", testArenaRepeatedInitForwardFreeZeroLeaks);
    runTest("stage1_false_positive_rejections", testStage1FalsePositiveRejections);
    runTest("stage4_dark_bubble_bold_white_text_preserves_outer_rim", testStage4DarkBubbleBoldWhiteTextPreservesOuterRim);
    runTest("stage3_gray_halftone_thought_bubble_tolerance", testStage3GrayHalftoneThoughtBubbleTolerance);
    runTest("stage1_single_symbol_low_ram_exclamation_and_gray_collar", testStage1SingleSymbolLowRamExclamationAndGrayCollar);
    runTest("1a_left_bleed_bubble_and_off_page_mask_zeroing", test1ALeftBleedBubbleAndOffPageMaskZeroing);
    runTest("1b_one_px_flush_border_at_x0_survives_closing", test1BOnePxFlushBorderAtX0SurvivesClosing);
    runTest("1c_fast_roi_sliced_tall_narrow_bubble", test1CFastRoiSlicedTallNarrowBubble);
    runTest("1d_edge_medium_large_bubble_and_long_strip_small_bubble_cap", test1DEdgeMediumLargeBubbleAndLongStripSmallBubbleCap);
    runTest("1e_white_page_margins_and_bottom_page_number_zero_fp", test1EWhitePageMarginsAndBottomPageNumberZeroFalsePositives);
    runTest("default_allow_silent_zero_rejects_hollow_keeps_single_symbol", testDefaultAllowSilentZeroRejectsHollowCircleKeepsSingleSymbol);
    runTest("stage1_single_centered_symbol_closure_and_score_order_parity", testStage1SingleCenteredSymbolClosureAndScoreOrderParity);
    runTest("v442_same_bubble_dual_tap_consistency", testV442SameBubbleDualTapConsistency);
    runTest("v442_diagonal_45deg_anti_bleed_patch1_and_2", testV442Diagonal45DegAntiBleedPatch1And2);
    runTest("v442_r5_spiky_burst_24_and_thin_sieve_rejection", testV442R5SpikyBurst24AndThinSieveRejection);
    runTest("v442_r4_hardened_internal_bold_glyph_vs_long_divider", testV442R4HardenedInternalBoldGlyphExemptionVsLongDivider);
    runTest("v442_r1_inner_roi_vs_physical_edge_split", testV442R1InnerRoiVsPhysicalEdgeSplit);
    runTest("v443_arch3_dynamic_header_load_validation", testV443Arch3DynamicHeaderLoadValidation);
    runTest("v443_pthread_pool_zero_lsb_determinism_and_benchmark", testV443PthreadPoolZeroLsbDeterminismAndBenchmark);
    runTest("v443_r7_diagonal_neck_connectivity_and_zero_black_line_leak", testV443R7DiagonalNeckConnectivityAndZeroBlackLineLeak);
    runTest("v443_r8a_enclosed_kanji_parent_cavity_escape", testV443R8aEnclosedKanjiParentCavityEscape);
    runTest("v443_r8b_concave_bay_topology_containment", testV443R8bConcaveBayTopologyContainment);
    runTest("v443_r9_guardrail_a_black_surround_vs_white_bg_hair", testV443R9GuardrailABlackSurroundVsWhiteBgHair);
    runTest("v443_r10_r11_guardrail_b_dual_head_stage4", testV443R10R11GuardrailBDualHeadStage4);
    runTest("v443_arch3_odd_nbot_large_c2_arena_workb_no_overflow", testV443Arch3OddNbotLargeC2ArenaWorkBNoOverflow);
    runTest("v450_arch4_param_counts_w8a32_and_malformed_headers", testV450Arch4ParamCountsW8A32AndMalformedHeaders);
    runTest("v450_arch4_w8a32_and_tinymhsa_forward_zero_lsb_determinism", testV450Arch4W8A32AndTinyMhsaForwardZeroLsbDeterminism);
    runTest("v450_ch4_corner_safe_geodesic_diagonal_wall_blocking", testV450Ch4CornerSafeGeodesicDiagonalWallBlocking);
    runTest("v450_stage3_prob_neck_wall_45deg_touching_pair_zero_leak_cut", testV450Stage3ProbNeckWall45DegTouchingPairZeroLeakCut);
    runTest("v450_extreme_tap_coords_zero_ub_and_determinism", testV450ExtremeTapCoordsZeroUbAndDeterminism);
    runTest("v450_ch4_color_fixed_point_luma_zero_lsb_parity", testV450Ch4ColorFixedPointLumaZeroLsbParity);
    runTest("gate1_smooth_dark_overhang_vs_spiky_recall", testGateSmoothDarkOverhangVsSpikyRecall);
    runTest("gate2_broken_bubble_no_panel_swallow", testGateBrokenBubbleNoPanelSwallow);
    runTest("gate3_frameless_no_foreign_bar_and_bold_kanji_no_pinhole", testGateFramelessNoForeignBarAndBoldKanjiNoPinhole);
    runTest("v450_rc_weak_activation_ring_hole_fill_cannot_bypass_step5", testV450RcWeakActivationRingHoleFillCannotBypassStep5);
    runTest("wp3_out_of_page_all_four_edges_prob_zeroing_no_spill", testWp3OutOfPageAllFourEdgesProbZeroingNoSpill);
    runTest("wp3_grid_384_classic_fallback_downsample_clipping_parity", testWp3Grid384ClassicFallbackDownsampleClippingParity);
    runTest("wp3_black_surround_bubble_and_bold_internal_glyph_no_pinhole", testWp3BlackSurroundBubbleAndBoldInternalGlyphNoPinhole);
    runTest("v452_non_finite_input_and_mhsa_overflow_propagates_qnan", testV452NonFiniteInputAndMhsaOverflowPropagatesQnan);
    runTest("v452_dot_plane_non_aligned_zero_lsb_parity", testV452DotPlaneNonAlignedZeroLsbParity);
    runTest("3a_thick_bold_text_polarity_and_interior_alpha_no_hollow_holes", testThickBoldTextPolarityAndInteriorAlphaNoHollowHoles);
    runTest("3a_conjoined_bubble_right_lobe_preserved_at_384_without_overcut", testConjoinedBubbleRightLobePreservedAt384WithoutOvercut);
    runTest("3a_negative_black_hair_and_woods_rejected_by_stage1_and_tier2", testNegativeBlackHairAndWoodsRejectedByStage1AndTier2);
    runTest("wave_a1_pw1x1_l1_strip_reg4x8_zero_ulp_parity", testWaveA1Pw1x1L1StripReg4x8ZeroUlpParity);
    runTest("wave_a1_dual_tier_web_fast_and_app_pro_smoke_and_bench", testWaveA1DualTierWebFastAndAppProSmokeAndBench);
    runTest("wave_a1_color_page_chroma_barrier_and_bw_zero_lsb", testWaveA1ColorPageChromaBarrierAndBwZeroLsb);
    runTest("m2_bubble_3d_edge_metrics_and_5pt_jitter_iou", testM2Bubble3DEdgeMetricsAnd5PointJitterIou);
    runTest("m2_arena_50round_cancel_reentry_zero_leak", testM2Arena50RoundCancelReentryZeroLeak);
    runTest("v5_arch5_param_counts_w8a8_header_and_minus128_reject", testV5Arch5ParamCountsW8A8HeaderAndMinus128Reject);
    runTest("v5_w8a8_pw1x1_zero_lsb_and_qnan_passthrough", testV5W8A8Pw1x1ZeroLsbAndQnanPassthrough);
    runTest("v5_strip_dw_15x1_1x15_zero_ulp_parity", testV5StripDw15x1And1x15ZeroUlpParity);
    runTest("v5_arch5_unified_s384_and_fast_s320_determinism_and_bench", testV5Arch5UnifiedS384AndFastS320DeterminismAndBench);
    runTest("v5_exact_area_resampler_zero_lsb_strip_and_roi_invariance", testV5ExactAreaResamplerZeroLsbStripAndRoiInvariance);
    runTest("s13_f03_round_to_i32_saturation_bounds", testS13F03RoundToI32SaturationBounds);
    // MUST remain last: shuts down process-global pthread pool permanently.
    runTest("v452_pthread_pool_concurrent_shutdown_reentrant_serial_and_idempotent", testV452PthreadPoolConcurrentShutdownReentrantSerialAndIdempotent);

    printf("\nSummary: %d/%d tests passed.\n", gTestsRun - gTestsFailed, gTestsRun);
    return gTestsFailed == 0 ? 0 : 1;
}
