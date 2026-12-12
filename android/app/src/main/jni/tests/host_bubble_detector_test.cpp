/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

#include "bubble_detector_core.h"
#include "bubble_micro_unet_core.h"

#include <math.h>
#include <stddef.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>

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

static void buildAnalyticGoldenInput256(float* inp4x256x256) {
    constexpr size_t kPlane = 256u * 256u;
    float* chR = inp4x256x256 + 0u * kPlane;
    float* chG = inp4x256x256 + 1u * kPlane;
    float* chB = inp4x256x256 + 2u * kPlane;
    float* chT = inp4x256x256 + 3u * kPlane;
    const float inv255 = 1.0f / 255.0f;
    const float inv2Sigma2 = -1.0f / (2.0f * 28.0f * 28.0f);

    for (int32_t y = 0; y < 256; ++y) {
        const float yf = static_cast<float>(y);
        const float dyEll = (yf - 124.0f) / 92.0f;
        const float dyTap = yf - 124.0f;
        for (int32_t x = 0; x < 256; ++x) {
            const float xf = static_cast<float>(x);
            const float dxEll = (xf - 128.0f) / 72.0f;
            const float dist2 = dxEll * dxEll + dyEll * dyEll;
            uint8_t val = 255u;
            if (dist2 >= 0.94f && dist2 <= 1.06f) {
                val = 0u;
            }
            const bool inStrokeCol = ((x >= 106 && x <= 114) || (x >= 138 && x <= 146));
            if (inStrokeCol && y >= 74 && y <= 172 && ((y - 74) % 14) < 10) {
                val = 20u;
            }
            const size_t idx = static_cast<size_t>(y) * 256u + static_cast<size_t>(x);
            const float fv = static_cast<float>(val) * inv255;
            chR[idx] = fv;
            chG[idx] = fv;
            chB[idx] = fv;
            const float dxTap = xf - 128.0f;
            chT[idx] = expf((dxTap * dxTap + dyTap * dyTap) * inv2Sigma2);
        }
    }
}

// 16. BubbleMicroUNet .mabm v1 golden parity (<= 1 LSB, IoU >= 0.999) + Guided Filter golden parity
static bool testMicroUNetAndGuidedFilterGoldenParity() {
    static const char* kMabmPaths[] = {
        "android/app/src/standard/assets/bubble_micro_unet_v1.mabm",
        "app/src/standard/assets/bubble_micro_unet_v1.mabm",
        "../app/src/standard/assets/bubble_micro_unet_v1.mabm",
    };
    static const char* kGoldenPaths[] = {
        "tests/fixtures/manga-bubble-mask-golden.json",
        "../tests/fixtures/manga-bubble-mask-golden.json",
        "../../tests/fixtures/manga-bubble-mask-golden.json",
    };

    size_t mabmSize = 0u;
    uint8_t* mabmBytes = readFileBytes(kMabmPaths, 3, &mabmSize);
    CHECK(mabmBytes != nullptr, "unable to locate bubble_micro_unet_v1.mabm");
    CHECK(mabmSize == BUBBLE_MABM_FILE_BYTES, "unexpected .mabm size %zu", mabmSize);

    size_t goldenSize = 0u;
    uint8_t* goldenBytes = readFileBytes(kGoldenPaths, 3, &goldenSize);
    CHECK(goldenBytes != nullptr, "unable to locate tests/fixtures/manga-bubble-mask-golden.json");
    const char* goldenJson = reinterpret_cast<const char*>(goldenBytes);

    uint8_t expectedGrid16[256];
    uint8_t expectedGf8[64];
    int32_t expectedFgArea = 0;
    CHECK(parseJson2DGridU8(goldenJson, "\"expectedGrid16x16U8\"", 16, 16, expectedGrid16),
          "failed to parse expectedGrid16x16U8");
    CHECK(parseJsonIntAfterKey(goldenJson, "\"expectedForegroundArea\"", &expectedFgArea),
          "failed to parse expectedForegroundArea");
    CHECK(parseJson2DGridU8(goldenJson, "\"expectedGrid8x8U8\"", 8, 8, expectedGf8),
          "failed to parse expectedGrid8x8U8");

    BubbleMicroUNetModelC model;
    bubbleMicroUNetModelInit(&model);
    BubbleMicroUNetArenaC arena;
    bubbleMicroUNetArenaInit(&arena);

    const BubbleStatusC loadSt = bubbleMicroUNetModelLoad(&model, mabmBytes, mabmSize);
    CHECK(loadSt == BUBBLE_STATUS_OK, "model load failed: %d", loadSt);
    CHECK(model.loaded == 1u && model.crc32 == 0x3eb94a10u,
          "unexpected CRC32 0x%08x (expected 0x3eb94a10)", model.crc32);

    float* inp = static_cast<float*>(malloc(4u * 256u * 256u * sizeof(float)));
    float* prob = static_cast<float*>(malloc(256u * 256u * sizeof(float)));
    CHECK(inp != nullptr && prob != nullptr, "alloc failed");

    buildAnalyticGoldenInput256(inp);

    const double t0 = nowMs();
    const BubbleStatusC fwdSt = bubbleMicroUNetForward(
        &model, &arena, inp, prob, nullptr, nullptr, nullptr, 0);
    const double dtMs = nowMs() - t0;
    CHECK(fwdSt == BUBBLE_STATUS_OK, "forward pass failed: %d", fwdSt);

    int32_t maxAbsDiff = 0;
    int32_t inter16 = 0;
    int32_t union16 = 0;
    for (int32_t r = 0; r < 16; ++r) {
        for (int32_t c = 0; c < 16; ++c) {
            const float p = prob[(8 + r * 16) * 256 + (8 + c * 16)];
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
    for (size_t i = 0u; i < 256u * 256u; ++i) {
        if (prob[i] >= 0.5f) ++fgArea;
    }
    const int32_t areaDelta = abs(fgArea - expectedFgArea);
    const double areaRatio = 1.0 - static_cast<double>(areaDelta) / static_cast<double>(expectedFgArea);

    printf("  [GOLDEN] BubbleMicroUNet: maxAbsErr=%d LSB, grid16_IoU=%.6f, fgArea=%d (expected=%d, match=%.6f), time=%.2f ms\n",
           maxAbsDiff, gridIou, fgArea, expectedFgArea, areaRatio, dtMs);

    CHECK(maxAbsDiff <= 1, "BubbleMicroUNet maxAbsDiff=%d > 1 LSB", maxAbsDiff);
    CHECK(gridIou >= 0.999, "BubbleMicroUNet binary IoU=%.6f < 0.999", gridIou);
    CHECK(areaRatio >= 0.999, "BubbleMicroUNet fgArea mismatch: got %d vs expected %d", fgArea, expectedFgArea);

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
        "android/app/src/standard/assets/bubble_micro_unet_v1.mabm",
        "app/src/standard/assets/bubble_micro_unet_v1.mabm",
        "../app/src/standard/assets/bubble_micro_unet_v1.mabm",
    };
    size_t mabmSize = 0u;
    uint8_t* validBytes = readFileBytes(kMabmPaths, 3, &mabmSize);
    CHECK(validBytes != nullptr && mabmSize == BUBBLE_MABM_FILE_BYTES, "load valid .mabm failed");

    BubbleMicroUNetModelC model;
    bubbleMicroUNetModelInit(&model);

    // Null / truncated / oversized rejected safely
    CHECK(bubbleMicroUNetModelLoad(&model, nullptr, BUBBLE_MABM_FILE_BYTES) == BUBBLE_STATUS_INVALID_ARG, "null rejected");
    CHECK(bubbleMicroUNetModelLoad(&model, validBytes, 64u) == BUBBLE_STATUS_INVALID_ARG, "truncated rejected");
    CHECK(bubbleMicroUNetModelLoad(&model, validBytes, BUBBLE_MABM_FILE_BYTES - 1u) == BUBBLE_STATUS_INVALID_ARG, "short rejected");
    CHECK(model.loaded == 0u, "model must remain unloaded");

    // Corrupted magic rejected
    uint8_t* badBuf = static_cast<uint8_t*>(malloc(BUBBLE_MABM_FILE_BYTES));
    CHECK(badBuf != nullptr, "alloc failed");
    memcpy(badBuf, validBytes, BUBBLE_MABM_FILE_BYTES);
    badBuf[0] = 'X';
    CHECK(bubbleMicroUNetModelLoad(&model, badBuf, BUBBLE_MABM_FILE_BYTES) == BUBBLE_STATUS_INVALID_ARG, "bad magic rejected");

    // Corrupted payload CRC mismatch rejected
    memcpy(badBuf, validBytes, BUBBLE_MABM_FILE_BYTES);
    badBuf[BUBBLE_MABM_FILE_BYTES - 1u] ^= 0x01u;
    CHECK(bubbleMicroUNetModelLoad(&model, badBuf, BUBBLE_MABM_FILE_BYTES) == BUBBLE_STATUS_INVALID_ARG, "bad crc rejected");
    CHECK(model.loaded == 0u, "model must stay unloaded on bad crc");

    // Valid load then test epoch cooperative cancellation
    CHECK(bubbleMicroUNetModelLoad(&model, validBytes, BUBBLE_MABM_FILE_BYTES) == BUBBLE_STATUS_OK, "valid load failed");
    float* inp = static_cast<float*>(calloc(4u * 256u * 256u, sizeof(float)));
    float* prob = static_cast<float*>(calloc(256u * 256u, sizeof(float)));
    CHECK(inp != nullptr && prob != nullptr, "alloc failed");

    BubbleMicroUNetArenaC arena;
    bubbleMicroUNetArenaInit(&arena);
    CHECK(bubbleMicroUNetArenaEnsure(&arena) == BUBBLE_STATUS_OK, "arena ensure failed");

    int32_t epoch = 42;
    CHECK(bubbleMicroUNetForward(&model, &arena, inp, prob, nullptr, nullptr, &epoch, 41) == BUBBLE_STATUS_CANCELED,
          "mismatched activeEpoch must immediately cancel");

    CancelState mid = {0, 6, 0.0};
    const BubbleStatusC midSt = bubbleMicroUNetForward(&model, &arena, inp, prob, cancelCallback, &mid, &epoch, 42);
    const double cancelLatencyMs = nowMs() - mid.cancelTimestampMs;
    printf("  [INFO] UNet mid-flight cancel latency = %.4f ms (triggered at check #%d)\n",
           cancelLatencyMs, mid.calls);
    const bool midOk = (midSt == BUBBLE_STATUS_CANCELED) &&
                       (mid.cancelTimestampMs > 0.0) &&
                       (cancelLatencyMs < 15.0);

    bubbleMicroUNetArenaFree(&arena);
    free(inp);
    free(prob);
    free(badBuf);
    free(validBytes);
    bubbleMicroUNetModelFree(&model);
    CHECK(midSt == BUBBLE_STATUS_CANCELED, "mid-flight UNet cancel expected CANCELED, got %d", midSt);
    CHECK(midOk, "UNet cancel latency %.3f ms >= 15.0 ms", cancelLatencyMs);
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
        0u, nullptr, nullptr);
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
        1u, nullptr, nullptr);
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

static void runTest(const char* name, bool (*fn)()) {
    gTestsRun += 1;
    if (fn()) {
        printf("[PASS] %s\n", name);
    } else {
        gTestsFailed += 1;
        fprintf(stderr, "[FAIL] %s\n", name);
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

    printf("\nSummary: %d/%d tests passed.\n", gTestsRun - gTestsFailed, gTestsRun);
    return gTestsFailed == 0 ? 0 : 1;
}
