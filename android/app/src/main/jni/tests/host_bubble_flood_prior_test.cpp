/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// Host bubble test suite: Geodesic ch4 prior, color fixed-point luma & chroma barrier, Stage-3 barrier/neck cuts, sieve & quality gates, 45-deg anti-bleed, and tap invariance.

#include "host_bubble_test_common.h"

namespace bubble_host_test {

namespace {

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

}  // namespace

void runBubbleFloodPriorSuite() {
    runTest("stage3_barrier_neck_cut_vs_twin_merged_bubble", testStage3BarrierNeckCutVsTwinMergedBubble);
    runTest("stage3_sieve_and_quality_gates", testStage3SieveAndQualityGates);
    runTest("stage3_gray_halftone_thought_bubble_tolerance", testStage3GrayHalftoneThoughtBubbleTolerance);
    runTest("v442_same_bubble_dual_tap_consistency", testV442SameBubbleDualTapConsistency);
    runTest("v442_diagonal_45deg_anti_bleed_patch1_and_2", testV442Diagonal45DegAntiBleedPatch1And2);
    runTest("v442_r5_spiky_burst_24_and_thin_sieve_rejection", testV442R5SpikyBurst24AndThinSieveRejection);
    runTest("v442_r4_hardened_internal_bold_glyph_vs_long_divider", testV442R4HardenedInternalBoldGlyphExemptionVsLongDivider);
    runTest("v442_r1_inner_roi_vs_physical_edge_split", testV442R1InnerRoiVsPhysicalEdgeSplit);
    runTest("v443_r7_diagonal_neck_connectivity_and_zero_black_line_leak", testV443R7DiagonalNeckConnectivityAndZeroBlackLineLeak);
    runTest("v450_ch4_corner_safe_geodesic_diagonal_wall_blocking", testV450Ch4CornerSafeGeodesicDiagonalWallBlocking);
    runTest("v450_stage3_prob_neck_wall_45deg_touching_pair_zero_leak_cut", testV450Stage3ProbNeckWall45DegTouchingPairZeroLeakCut);
    runTest("v450_extreme_tap_coords_zero_ub_and_determinism", testV450ExtremeTapCoordsZeroUbAndDeterminism);
    runTest("v450_ch4_color_fixed_point_luma_zero_lsb_parity", testV450Ch4ColorFixedPointLumaZeroLsbParity);
    runTest("wave_a1_color_page_chroma_barrier_and_bw_zero_lsb", testWaveA1ColorPageChromaBarrierAndBwZeroLsb);
}

}  // namespace bubble_host_test
