// Zero-STL host verification suite: Level LUT, 1D/3D tetrahedral Color LUT
// golden parity, Identity/Invert/Grayscale modes, and non-finite RGB safety.

#include "host_filter_test_common.h"

namespace manga_filter_host_test {

namespace {

int testLevelLutCases(const JsonValue* root) noexcept {
    printf("[2/7] Testing levelLutCases (expect == 0 LSB exact parity)...\n");
    const JsonValue* cases = root->get("levelLutCases");
    if (!cases || cases->type != JSON_ARRAY || cases->count == 0) {
        printf("  FAIL: missing levelLutCases\n");
        return 1;
    }

    int failures = 0;
    for (size_t i = 0; i < cases->count; ++i) {
        const JsonValue* tc = cases->at(i);
        const char* id = tc->get("id")->asString();
        const JsonValue* lv = tc->get("level");
        const JsonValue* expected = tc->get("lut");
        if (!lv || !expected || expected->count != 256) {
            printf("  FAIL: malformed levelLutCase %s\n", id);
            ++failures;
            continue;
        }

        ColorFilterParams p{};
        p.levelEnabled = lv->get("enabled")->asBool(true);
        p.levelBlack = static_cast<float>(lv->get("black")->asNumber(0.0));
        p.levelWhite = static_cast<float>(lv->get("white")->asNumber(100.0));
        p.levelCenter = static_cast<float>(lv->get("center")->asNumber(50.0));
        p.levelMinimum = static_cast<float>(lv->get("minimum")->asNumber(0.0));
        p.levelMaximum = static_cast<float>(lv->get("maximum")->asNumber(100.0));

        uint8_t actual[256];
        computeLevelCurveLut256(p, actual);

        int32_t maxDiff = 0;
        for (int j = 0; j < 256; ++j) {
            const int32_t expVal = static_cast<int32_t>(expected->at(static_cast<size_t>(j))->asNumber());
            const int32_t diff = abs(static_cast<int32_t>(actual[j]) - expVal);
            if (diff > maxDiff) maxDiff = diff;
        }
        printf("  levelLut %-22s: maxAbsDiff=%d LSB %s\n", id, maxDiff, maxDiff == 0 ? "PASS" : "FAIL");
        if (maxDiff != 0) ++failures;
    }
    return failures;
}

int testColorCases(const JsonValue* root) noexcept {
    printf("[3/7] Testing colorCases (exact <= 1 LSB, 1D <= 1 LSB, 33^3 Tetra 3D <= 2 LSB, gray drift == 0)...\n");
    const JsonValue* samples = root->get("colorSamples");
    const JsonValue* cases = root->get("colorCases");
    if (!samples || !cases || samples->count == 0 || cases->count == 0) {
        printf("  FAIL: missing colorSamples or colorCases\n");
        return 1;
    }

    int failures = 0;
    const size_t numSamples = samples->count;
    UniqueBuf<uint8_t> srcStraight = UniqueBuf<uint8_t>::make(numSamples * 4u);
    UniqueBuf<uint8_t> srcPremul = UniqueBuf<uint8_t>::make(numSamples * 4u);
    UniqueBuf<uint8_t> dstPremul = UniqueBuf<uint8_t>::make(numSamples * 4u);
    UniqueBuf<uint8_t> inPlacePremul = UniqueBuf<uint8_t>::make(numSamples * 4u);
    UniqueBuf<uint8_t> expPremul = UniqueBuf<uint8_t>::make(numSamples * 4u);

    for (size_t s = 0; s < numSamples; ++s) {
        const JsonValue* rgba = samples->at(s)->get("rgba");
        for (int c = 0; c < 4; ++c) {
            srcStraight[s * 4u + static_cast<size_t>(c)] =
                static_cast<uint8_t>(rgba->at(static_cast<size_t>(c))->asNumber());
        }
    }
    straightToPremulRgba(srcStraight.data(), srcPremul.data(), numSamples);

    for (size_t i = 0; i < cases->count; ++i) {
        const JsonValue* tc = cases->at(i);
        const char* id = tc->get("id")->asString();
        const JsonValue* mf = tc->get("mangaFilter");
        const JsonValue* expArr = tc->get("expectedRgba");
        if (!mf || !expArr || expArr->count != numSamples) {
            printf("  FAIL: malformed colorCase %s\n", id);
            ++failures;
            continue;
        }

        const ColorFilterParams params = parseColorFilterParams(mf);
        PrecomputedColorLut lut;
        const FilterStatus buildSt = buildPrecomputedColorLut(params, &lut);
        if (buildSt != FILTER_OK) {
            printf("  FAIL: buildPrecomputedColorLut failed for %s (%d)\n", id, buildSt);
            ++failures;
            continue;
        }

        // Verify expected LUT mode selection.
        const bool expect1D = (strcmp(id, "preset_nightSoft") == 0 || strcmp(id, "custom_level") == 0);
        if (expect1D && lut.mode != MODE_1D_LUT) {
            printf("  FAIL: %s expected MODE_1D_LUT, got %d\n", id, lut.mode);
            ++failures;
        }
        if (!expect1D && lut.mode != MODE_3D_TETRA) {
            printf("  FAIL: %s expected MODE_3D_TETRA, got %d\n", id, lut.mode);
            ++failures;
        }

        // Compare exact evaluateNeeViewColor and sampleColorLutUnit on Straight RGB.
        int32_t maxExactDiff = 0;
        int32_t maxLutStraightDiff = 0;
        int32_t maxGrayChromaDrift = 0;
        const bool preservesNeutralGray =
            !params.colorToneEnabled && (!params.monochromeEnabled || params.monochromeTintRgb == 0xFFFFFFu);

        UniqueBuf<uint8_t> expStraight = UniqueBuf<uint8_t>::make(numSamples * 4u);
        for (size_t s = 0; s < numSamples; ++s) {
            const JsonValue* expPx = expArr->at(s);
            const uint8_t eR = static_cast<uint8_t>(expPx->at(0)->asNumber());
            const uint8_t eG = static_cast<uint8_t>(expPx->at(1)->asNumber());
            const uint8_t eB = static_cast<uint8_t>(expPx->at(2)->asNumber());
            const uint8_t eA = static_cast<uint8_t>(expPx->at(3)->asNumber());
            expStraight[s * 4u + 0] = eR;
            expStraight[s * 4u + 1] = eG;
            expStraight[s * 4u + 2] = eB;
            expStraight[s * 4u + 3] = eA;

            const float rIn = static_cast<float>(srcStraight[s * 4u + 0]) / 255.0f;
            const float gIn = static_cast<float>(srcStraight[s * 4u + 1]) / 255.0f;
            const float bIn = static_cast<float>(srcStraight[s * 4u + 2]) / 255.0f;

            float exR = 0.0f, exG = 0.0f, exB = 0.0f;
            evaluateNeeViewColor(rIn, gIn, bIn, params, &exR, &exG, &exB);
            maxExactDiff = maxVal(maxExactDiff, abs(static_cast<int32_t>(unitToU8(exR)) - static_cast<int32_t>(eR)));
            maxExactDiff = maxVal(maxExactDiff, abs(static_cast<int32_t>(unitToU8(exG)) - static_cast<int32_t>(eG)));
            maxExactDiff = maxVal(maxExactDiff, abs(static_cast<int32_t>(unitToU8(exB)) - static_cast<int32_t>(eB)));

            float luR = 0.0f, luG = 0.0f, luB = 0.0f;
            sampleColorLutUnit(lut, rIn, gIn, bIn, &luR, &luG, &luB);
            const uint8_t lR = unitToU8(luR);
            const uint8_t lG = unitToU8(luG);
            const uint8_t lB = unitToU8(luB);
            maxLutStraightDiff = maxVal(maxLutStraightDiff, abs(static_cast<int32_t>(lR) - static_cast<int32_t>(eR)));
            maxLutStraightDiff = maxVal(maxLutStraightDiff, abs(static_cast<int32_t>(lG) - static_cast<int32_t>(eG)));
            maxLutStraightDiff = maxVal(maxLutStraightDiff, abs(static_cast<int32_t>(lB) - static_cast<int32_t>(eB)));

            if (preservesNeutralGray &&
                srcStraight[s * 4u + 0] == srcStraight[s * 4u + 1] &&
                srcStraight[s * 4u + 1] == srcStraight[s * 4u + 2]) {
                const int32_t dRG = abs(static_cast<int32_t>(lR) - static_cast<int32_t>(lG));
                const int32_t dGB = abs(static_cast<int32_t>(lG) - static_cast<int32_t>(lB));
                const int32_t dRB = abs(static_cast<int32_t>(lR) - static_cast<int32_t>(lB));
                maxGrayChromaDrift = maxVal(maxGrayChromaDrift, maxVal(dRG, maxVal(dGB, dRB)));
            }
        }

        // Also test applyColorLut on Premultiplied RGBA buffer (both out-of-place and in-place).
        straightToPremulRgba(expStraight.data(), expPremul.data(), numSamples);
        const int32_t stride = static_cast<int32_t>(numSamples) * 4;
        const FilterStatus stOut = applyColorLut(
            srcPremul.data(), dstPremul.data(), static_cast<int32_t>(numSamples), 1, stride, stride, lut);
        memcpy(inPlacePremul.data(), srcPremul.data(), numSamples * 4u);
        const FilterStatus stIn = applyColorLut(
            inPlacePremul.data(), inPlacePremul.data(), static_cast<int32_t>(numSamples), 1, stride, stride, lut);

        const ImageDiffStats pmStats = comparePremulImages(dstPremul.data(), expPremul.data(), numSamples);
        const bool inPlaceExact = (memcmp(dstPremul.data(), inPlacePremul.data(), numSamples * 4u) == 0);

        const int32_t lutLimit = (lut.mode == MODE_1D_LUT) ? 1 : 2;
        const bool ok = (stOut == FILTER_OK && stIn == FILTER_OK && inPlaceExact &&
                         maxExactDiff <= 1 && maxLutStraightDiff <= lutLimit &&
                         pmStats.maxAbsDiff <= lutLimit && pmStats.premulViolations == 0 &&
                         maxGrayChromaDrift == 0);

        printf(
            "  color %-24s [%s]: exact=%d lutStraight=%d premul=%d grayDrift=%d heap=%zu KB %s\n",
            id,
            lut.mode == MODE_1D_LUT ? "1D   " : "3D-33",
            maxExactDiff,
            maxLutStraightDiff,
            pmStats.maxAbsDiff,
            maxGrayChromaDrift,
            lut.heapBytes() / 1024u,
            ok ? "PASS" : "FAIL");

        if (!ok) ++failures;
    }

    // Test MODE_IDENTITY and A==0 dirty magenta zeroing + Invert/Grayscale.
    {
        ColorFilterParams idParams{};
        PrecomputedColorLut idLut;
        if (buildPrecomputedColorLut(idParams, &idLut) != FILTER_OK ||
            idLut.mode != MODE_IDENTITY || idLut.heapBytes() != 0) {
            printf("  FAIL: MODE_IDENTITY check failed\n");
            ++failures;
        }
        uint8_t px[8] = {10, 20, 30, 255, 255, 0, 255, 0};
        uint8_t out[8] = {0};
        if (applyColorLut(px, out, 2, 1, 8, 8, idLut) != FILTER_OK || memcmp(px, out, 8) != 0) {
            printf("  FAIL: MODE_IDENTITY out-of-place copy failed\n");
            ++failures;
        }
        // Invert uses MODE_1D_LUT and zeroes A==0 dirty pixel.
        ColorFilterParams invParams{};
        invParams.invert = true;
        PrecomputedColorLut invLut;
        if (buildPrecomputedColorLut(invParams, &invLut) != FILTER_OK || invLut.mode != MODE_1D_LUT) {
            printf("  FAIL: invert should use MODE_1D_LUT\n");
            ++failures;
        }
        if (applyColorLut(px, out, 2, 1, 8, 8, invLut) != FILTER_OK ||
            out[0] != 245u || out[1] != 235u || out[2] != 225u || out[3] != 255u ||
            out[4] != 0u || out[5] != 0u || out[6] != 0u || out[7] != 0u) {
            printf("  FAIL: invert + A==0 zeroing failed\n");
            ++failures;
        }
        // Grayscale uses MODE_3D_TETRA with 0 chroma drift.
        ColorFilterParams grayParams{};
        grayParams.grayscale = true;
        PrecomputedColorLut grayLut;
        if (buildPrecomputedColorLut(grayParams, &grayLut) != FILTER_OK || grayLut.mode != MODE_3D_TETRA) {
            printf("  FAIL: grayscale should use MODE_3D_TETRA\n");
            ++failures;
        }
        uint8_t rgbPx[4] = {200, 100, 50, 255};
        uint8_t grayOut[4] = {0};
        const uint8_t expGray = roundClampU8D(0.2126 * 200.0 + 0.7152 * 100.0 + 0.0722 * 50.0);
        if (applyColorLut(rgbPx, grayOut, 1, 1, 4, 4, grayLut) != FILTER_OK ||
            grayOut[0] != grayOut[1] || grayOut[1] != grayOut[2] ||
            abs(static_cast<int32_t>(grayOut[0]) - static_cast<int32_t>(expGray)) > 1) {
            printf("  FAIL: grayscale 3D LUT output mismatch (%u,%u,%u vs %u)\n",
                   grayOut[0], grayOut[1], grayOut[2], expGray);
            ++failures;
        }
    }

    return failures;
}

int testNonFiniteColorInputs() {
    printf("[Test] Non-finite RGB inputs (NaN / +-Inf) in evaluateNeeViewColor\n");
    int failures = 0;
    ColorFilterParams p{};
    p.hsvEnabled = true;
    p.hsvHue = 45.0f;
    p.hsvSaturation = 25.0f;
    p.hsvValue = 15.0f;
    p.colorSelectEnabled = true;
    p.colorSelectHue = 120.0f;
    p.colorSelectRange = 30.0f;
    p.colorSelectCurve = 10.0f;
    p.monochromeEnabled = true;
    p.colorToneEnabled = true;

    const float badVals[5] = {
        NAN,
        INFINITY,
        -INFINITY,
        -1.0e30f,
        1.0e30f,
    };
    for (int i = 0; i < 5; ++i) {
        for (int j = 0; j < 5; ++j) {
            float outR = -1.0f, outG = -1.0f, outB = -1.0f;
            evaluateNeeViewColor(badVals[i], badVals[j], 0.5f, p, &outR, &outG, &outB);
            if (!(outR >= 0.0f && outR <= 1.0f && outG >= 0.0f && outG <= 1.0f && outB >= 0.0f && outB <= 1.0f)) {
                fprintf(stderr, "  FAIL non-finite RGB (%d,%d) -> (%f,%f,%f)\n", i, j, outR, outG, outB);
                ++failures;
            }
        }
    }
    // Also test ColorSelect-only (levelEnabled=false, hsvEnabled=false), the exact fuzzer crash path.
    ColorFilterParams csOnly{};
    csOnly.colorSelectEnabled = true;
    csOnly.colorSelectHue = 15.0f;
    csOnly.colorSelectRange = 10.0f;
    csOnly.colorSelectCurve = 10.0f;
    for (int i = 0; i < 5; ++i) {
        float outR = -1.0f, outG = -1.0f, outB = -1.0f;
        evaluateNeeViewColor(badVals[i], INFINITY, 0.0f, csOnly, &outR, &outG, &outB);
        if (!(outR >= 0.0f && outR <= 1.0f && outG >= 0.0f && outG <= 1.0f && outB >= 0.0f && outB <= 1.0f)) {
            fprintf(stderr, "  FAIL colorSelect non-finite RGB (%d) -> (%f,%f,%f)\n", i, outR, outG, outB);
            ++failures;
        }
    }
    printf("  non-finite RGB guard                   : %s\n", failures == 0 ? "PASS" : "FAIL");
    return failures;
}

} // namespace

int runFilterColorLutGoldenSuite(const JsonValue* root, int* executedTests) noexcept {
    int failures = 0;
    failures += testLevelLutCases(root);
    ++(*executedTests);
    failures += testColorCases(root);
    ++(*executedTests);
    failures += testNonFiniteColorInputs();
    ++(*executedTests);
    return failures;
}

} // namespace manga_filter_host_test
