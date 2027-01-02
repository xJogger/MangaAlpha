/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// Host bubble test suite: Stage-4 mask refinement, hole fill, dark rim & bold text preservation, dual-head Stage-4, out-of-page mask zeroing, classic fallback shadow, and conjoined lobes.

#include "host_bubble_test_common.h"

namespace bubble_host_test {

namespace {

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

}  // namespace

void runBubbleMaskRefineSuite() {
    runTest("classic_fallback_shadow_and_eink_sticker", testClassicFallbackShadowAndEinkSticker);
    runTest("stage4_white_core_shave_dark_spikes", testStage4WhiteCoreShaveDarkSpikes);
    runTest("stage4_aa_preserving_hole_fill", testStage4AaPreservingHoleFill);
    runTest("stage4_dark_bubble_bold_white_text_preserves_outer_rim", testStage4DarkBubbleBoldWhiteTextPreservesOuterRim);
    runTest("1a_left_bleed_bubble_and_off_page_mask_zeroing", test1ALeftBleedBubbleAndOffPageMaskZeroing);
    runTest("v443_r10_r11_guardrail_b_dual_head_stage4", testV443R10R11GuardrailBDualHeadStage4);
    runTest("v450_rc_weak_activation_ring_hole_fill_cannot_bypass_step5", testV450RcWeakActivationRingHoleFillCannotBypassStep5);
    runTest("wp3_out_of_page_all_four_edges_prob_zeroing_no_spill", testWp3OutOfPageAllFourEdgesProbZeroingNoSpill);
    runTest("wp3_grid_384_classic_fallback_downsample_clipping_parity", testWp3Grid384ClassicFallbackDownsampleClippingParity);
    runTest("wp3_black_surround_bubble_and_bold_internal_glyph_no_pinhole", testWp3BlackSurroundBubbleAndBoldInternalGlyphNoPinhole);
    runTest("3a_thick_bold_text_polarity_and_interior_alpha_no_hollow_holes", testThickBoldTextPolarityAndInteriorAlphaNoHollowHoles);
    runTest("3a_conjoined_bubble_right_lobe_preserved_at_384_without_overcut", testConjoinedBubbleRightLobePreservedAt384WithoutOvercut);
}

}  // namespace bubble_host_test
