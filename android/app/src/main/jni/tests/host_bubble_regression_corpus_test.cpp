/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// Host bubble test suite: Full-page 1600x2400 benchmark, Gate 1-3 synthetic morphology & anti-case suites, and M2 3D edge metrics + 5-point tap jitter IoU corpus.

#include "host_bubble_test_common.h"

namespace bubble_host_test {

namespace {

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

// ---------------------------------------------------------------------------
// 70. M2-P1-Quality: Bubble Sticker 3D Edge Metrics (RoiBorderClipPixels == 0,
//     RimDarkBleedRatio <= 0.025, ContourJaggednessTV) + +/-5px 5-point tap
//     jitter pairwise IoU >= 0.90 across 4 morphologies (round, tall ellipse,
//     conjoined double bubble with thin neck, spiky burst/explosion).
// ---------------------------------------------------------------------------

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

}  // namespace

void runBubbleRegressionCorpusSuite() {
    runTest("full_page_1600x2400_and_benchmark", testFullPage1600x2400AndBenchmark);
    runTest("gate1_smooth_dark_overhang_vs_spiky_recall", testGateSmoothDarkOverhangVsSpikyRecall);
    runTest("gate2_broken_bubble_no_panel_swallow", testGateBrokenBubbleNoPanelSwallow);
    runTest("gate3_frameless_no_foreign_bar_and_bold_kanji_no_pinhole", testGateFramelessNoForeignBarAndBoldKanjiNoPinhole);
    runTest("m2_bubble_3d_edge_metrics_and_5pt_jitter_iou", testM2Bubble3DEdgeMetricsAnd5PointJitterIou);
}

}  // namespace bubble_host_test
