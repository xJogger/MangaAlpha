/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// Host bubble test suite: Stage-1 connected-components detection, polarity, sorting, bounds clamping, false-positive rejections, and exact area resampler parity.

#include "host_bubble_test_common.h"

namespace bubble_host_test {

namespace {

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

}  // namespace

void runBubbleConnectedComponentsSuite() {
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
    runTest("invalid_and_edge_inputs", testInvalidAndEdgeInputs);
    runTest("stage1_false_positive_rejections", testStage1FalsePositiveRejections);
    runTest("stage1_single_symbol_low_ram_exclamation_and_gray_collar", testStage1SingleSymbolLowRamExclamationAndGrayCollar);
    runTest("1b_one_px_flush_border_at_x0_survives_closing", test1BOnePxFlushBorderAtX0SurvivesClosing);
    runTest("1c_fast_roi_sliced_tall_narrow_bubble", test1CFastRoiSlicedTallNarrowBubble);
    runTest("1d_edge_medium_large_bubble_and_long_strip_small_bubble_cap", test1DEdgeMediumLargeBubbleAndLongStripSmallBubbleCap);
    runTest("1e_white_page_margins_and_bottom_page_number_zero_fp", test1EWhitePageMarginsAndBottomPageNumberZeroFalsePositives);
    runTest("default_allow_silent_zero_rejects_hollow_keeps_single_symbol", testDefaultAllowSilentZeroRejectsHollowCircleKeepsSingleSymbol);
    runTest("stage1_single_centered_symbol_closure_and_score_order_parity", testStage1SingleCenteredSymbolClosureAndScoreOrderParity);
    runTest("v443_r8a_enclosed_kanji_parent_cavity_escape", testV443R8aEnclosedKanjiParentCavityEscape);
    runTest("v443_r8b_concave_bay_topology_containment", testV443R8bConcaveBayTopologyContainment);
    runTest("v443_r9_guardrail_a_black_surround_vs_white_bg_hair", testV443R9GuardrailABlackSurroundVsWhiteBgHair);
    runTest("3a_negative_black_hair_and_woods_rejected_by_stage1_and_tier2", testNegativeBlackHairAndWoodsRejectedByStage1AndTier2);
    runTest("v5_exact_area_resampler_zero_lsb_strip_and_roi_invariance", testV5ExactAreaResamplerZeroLsbStripAndRoiInvariance);
    runTest("s13_f03_round_to_i32_saturation_bounds", testS13F03RoundToI32SaturationBounds);
}

}  // namespace bubble_host_test
