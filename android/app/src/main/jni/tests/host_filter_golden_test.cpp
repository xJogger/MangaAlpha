// Zero-STL host verification suite against `tests/fixtures/manga-filter-golden.json`.
// Entry point orchestrating all 3 semantic suites (14 test sections total):
//   Suite 1 (this file): CoreArena, cooperative cancellation, <2 MB scratch budget
//                        & column tiling, 50-round cancel+reentry zero-leak, and
//                        ultra-thin subrect radius clamping.
//   Suite 2 (host_filter_color_lut_golden_test.cpp): Level LUT, 1D/3D Color LUT
//                        golden parity, and non-finite RGB guard.
//   Suite 3 (host_filter_spatial_kernels_test.cpp): Spatial kernels, Webtoon seams,
//                        scale-adaptive 3-zone sharpness gate, Furigana/knife-edge,
//                        and 200 odd-prime geometry parity.

#include "host_filter_test_common.h"

namespace manga_filter_host_test {

namespace {

int testCoreArena() noexcept {
    printf("[1/7] Testing core_arena.h (UniqueBuf overflow safety & sortPod)...\n");
    int failures = 0;

    // Overflow guard must reject count * sizeof(T) overflow without allocating.
    UniqueBuf<uint32_t> overflowBuf;
    const size_t hugeCount = (SIZE_MAX / sizeof(uint32_t)) + 1u;
    if (overflowBuf.alloc(hugeCount) || overflowBuf.allocZeroed(hugeCount) || overflowBuf) {
        printf("  FAIL: UniqueBuf failed to reject multiplication overflow\n");
        ++failures;
    }

    // Move semantics & zeroed allocation.
    UniqueBuf<int32_t> a = UniqueBuf<int32_t>::makeZeroed(32);
    if (!a || a.size() != 32 || a[0] != 0 || a[31] != 0) {
        printf("  FAIL: UniqueBuf::makeZeroed failed\n");
        ++failures;
    }
    a[7] = 42;
    UniqueBuf<int32_t> b(static_cast<UniqueBuf<int32_t>&&>(a));
    if (a || !b || b.size() != 32 || b[7] != 42) {
        printf("  FAIL: UniqueBuf move construction failed\n");
        ++failures;
    }

    // sortPod: small (<= 24) and large (> 24) arrays.
    int32_t smallArr[11] = {9, -3, 4, 4, 0, 12, -100, 7, 1, 8, 2};
    sortPod(smallArr, 11);
    for (size_t i = 1; i < 11; ++i) {
        if (smallArr[i - 1] > smallArr[i]) {
            printf("  FAIL: sortPod small array out of order\n");
            ++failures;
            break;
        }
    }

    int32_t largeArr[64];
    uint32_t rng = 0x12345678u;
    for (int i = 0; i < 64; ++i) {
        rng = rng * 1664525u + 1013904223u;
        largeArr[i] = static_cast<int32_t>(rng % 1000u) - 500;
    }
    sortPod(largeArr, 64);
    for (size_t i = 1; i < 64; ++i) {
        if (largeArr[i - 1] > largeArr[i]) {
            printf("  FAIL: sortPod large array out of order\n");
            ++failures;
            break;
        }
    }

    // NaN-safe clamps.
    const float nanVal = 0.0f / 0.0f;
    if (clampF(nanVal, 0.0f, 1.0f) != 0.0f || unitToU8(nanVal) != 0u) {
        printf("  FAIL: NaN-safe clamp failed\n");
        ++failures;
    }

    if (failures == 0) {
        printf("  PASS: UniqueBuf overflow/move & sortPod verified\n");
    }
    return failures;
}

int testCancellation() noexcept {
    printf("[6/7] Testing cooperative row-level CancelCheckFn...\n");
    int failures = 0;

    // Spatial cancel mid-flight on 128x128 -> 64x64 full 3-pass pipeline.
    {
        const int32_t srcW = 128, srcH = 128, dstW = 64, dstH = 64;
        UniqueBuf<uint8_t> src = UniqueBuf<uint8_t>::make(static_cast<size_t>(srcW * srcH * 4));
        UniqueBuf<uint8_t> dst = UniqueBuf<uint8_t>::makeZeroed(static_cast<size_t>(dstW * dstH * 4));
        buildSyntheticMangaStrip(src.data(), srcW, srcH);

        SpatialFilterParams p{};
        p.descreen = 45.0f;
        p.kernel = KERNEL_LANCZOS3;
        p.sharpenEnabled = true;
        p.sharpenAmount = 80.0f;
        p.sharpenRadius = 1.4f;
        p.sharpenThreshold = 4.0f;

        CancelCounter immediate{0, 1};
        const FilterStatus stImm = runSpatialFilter(
            src.data(), srcW, srcH, srcW * 4,
            dst.data(), dstW, dstH, dstW * 4,
            p, cancelAfterN, &immediate);

        CancelCounter midFlight{0, 3};
        const FilterStatus stMid = runSpatialFilter(
            src.data(), srcW, srcH, srcW * 4,
            dst.data(), dstW, dstH, dstW * 4,
            p, cancelAfterN, &midFlight);

        const bool ok = (stImm == FILTER_ERR_CANCELLED && immediate.calls == 1 &&
                         stMid == FILTER_ERR_CANCELLED && midFlight.calls == 3);
        printf("  spatial cancel (immediate=%d calls, mid=%d calls): %s\n",
               immediate.calls, midFlight.calls, ok ? "PASS" : "FAIL");
        if (!ok) ++failures;
    }

    // Color LUT cancel (1D and 3D modes).
    {
        const int32_t w = 64, h = 64;
        UniqueBuf<uint8_t> buf = UniqueBuf<uint8_t>::make(static_cast<size_t>(w * h * 4));
        buildSyntheticMangaStrip(buf.data(), w, h);

        ColorFilterParams p1d{};
        p1d.levelEnabled = true;
        p1d.levelBlack = 10.0f;
        p1d.levelWhite = 90.0f;
        PrecomputedColorLut lut1d;
        (void)buildPrecomputedColorLut(p1d, &lut1d);
        CancelCounter c1{0, 2};
        const FilterStatus st1 = applyColorLut(buf.data(), buf.data(), w, h, w * 4, w * 4, lut1d, cancelAfterN, &c1);

        ColorFilterParams p3d{};
        p3d.colorToneEnabled = true;
        PrecomputedColorLut lut3d;
        (void)buildPrecomputedColorLut(p3d, &lut3d);
        CancelCounter c3{0, 2};
        const FilterStatus st3 = applyColorLut(buf.data(), buf.data(), w, h, w * 4, w * 4, lut3d, cancelAfterN, &c3);

        const bool ok = (st1 == FILTER_ERR_CANCELLED && c1.calls == 2 &&
                         st3 == FILTER_ERR_CANCELLED && c3.calls == 2);
        printf("  colorLut cancel (1D calls=%d, 3D calls=%d): %s\n",
               c1.calls, c3.calls, ok ? "PASS" : "FAIL");
        if (!ok) ++failures;
    }

    return failures;
}

int testScratchBudgetAndColumnTiling() noexcept {
    printf("[7/7] Testing < 2 MB scratch heap ceiling & ultra-wide column tiling parity...\n");
    int failures = 0;

    SpatialFilterParams heavy{};
    heavy.descreen = 100.0f;
    heavy.kernel = KERNEL_LANCZOS3;
    heavy.sharpenEnabled = true;
    heavy.sharpenAmount = 120.0f;
    heavy.sharpenRadius = 3.0f;
    heavy.sharpenThreshold = 4.0f;

    struct BudgetScenario {
        const char* name;
        int32_t sw, sh, dw, dh;
    };
    const BudgetScenario scenarios[] = {
        {"phone_1600x2400->1080x1620", 1600, 2400, 1080, 1620},
        {"tablet_2560x3600->1600x2250", 2560, 3600, 1600, 2250},
        {"4k_4096x6000->2048x3000", 4096, 6000, 2048, 3000},
        {"8k_extreme_8192x8192->8192x1024", 8192, 8192, 8192, 1024},
        {"16k_wide_16384x2000->2048x1000", 16384, 2000, 2048, 1000},
    };

    const size_t hardLimit = 2u * 1024u * 1024u;
    for (size_t i = 0; i < sizeof(scenarios) / sizeof(scenarios[0]); ++i) {
        const BudgetScenario& sc = scenarios[i];
        const size_t bytes = estimateSpatialScratchBytes(sc.sw, sc.sh, sc.dw, sc.dh, heavy);
        const bool ok = (bytes > 0u && bytes < hardLimit);
        printf("  budget %-34s: %7zu B (%.2f MB) %s\n",
               sc.name,
               bytes,
               static_cast<double>(bytes) / (1024.0 * 1024.0),
               ok ? "PASS" : "FAIL");
        if (!ok) ++failures;
    }

    // Exercise actual multi-tile horizontal column striping on an 8192-wide strip
    // with extreme vertical downscale (ratioY = 8, resRadiusY = 23 -> 47 ring rows),
    // ensuring zero OOM, zero premul violations, and strict symmetry across column boundaries.
    {
        const int32_t srcW = 8192;
        const int32_t srcH = 32;
        const int32_t dstW = 8192;
        const int32_t dstH = 4;
        UniqueBuf<uint8_t> src = UniqueBuf<uint8_t>::make(static_cast<size_t>(srcW * srcH * 4));
        UniqueBuf<uint8_t> dst = UniqueBuf<uint8_t>::makeZeroed(static_cast<size_t>(dstW * dstH * 4));

        // Horizontally uniform per-row pattern: any column-tile seam bug would break uniformity!
        for (int32_t y = 0; y < srcH; ++y) {
            const uint8_t v = static_cast<uint8_t>((y & 1) ? 230 : 30);
            uint8_t* row = src.data() + static_cast<size_t>(y * srcW * 4);
            for (int32_t x = 0; x < srcW; ++x) {
                row[x * 4 + 0] = v;
                row[x * 4 + 1] = v;
                row[x * 4 + 2] = v;
                row[x * 4 + 3] = 255u;
            }
        }

        const size_t scratch = estimateSpatialScratchBytes(srcW, srcH, dstW, dstH, heavy);
        const FilterStatus st = runSpatialFilter(
            src.data(), srcW, srcH, srcW * 4,
            dst.data(), dstW, dstH, dstW * 4,
            heavy);
        int32_t seamMismatches = 0;
        for (int32_t y = 0; y < dstH; ++y) {
            const uint8_t* row = dst.data() + static_cast<size_t>(y * dstW * 4);
            for (int32_t x = 1; x < dstW; ++x) {
                if (memcmp(row + x * 4, row, 4) != 0) {
                    ++seamMismatches;
                }
            }
        }
        const bool ok = (st == FILTER_OK && scratch < hardLimit && seamMismatches == 0);
        printf("  column-tiled 8192x32->8192x4           : scratch=%.2f MB seamMismatches=%d %s\n",
               static_cast<double>(scratch) / (1024.0 * 1024.0),
               seamMismatches,
               ok ? "PASS" : "FAIL");
        if (!ok) ++failures;
    }

    return failures;
}

int testCoreArena50RoundCancelReentryZeroLeak() noexcept {
    printf("[13/13] Testing 50-round large-image mid-flight cancel + immediate re-entry zero-leak...\n");
    constexpr int32_t srcW = 1200, srcH = 1600, dstW = 600, dstH = 800;
    const size_t srcBytes = static_cast<size_t>(srcW) * static_cast<size_t>(srcH) * 4u;
    const size_t dstBytes = static_cast<size_t>(dstW) * static_cast<size_t>(dstH) * 4u;
    UniqueBuf<uint8_t> src = UniqueBuf<uint8_t>::make(srcBytes);
    UniqueBuf<uint8_t> baselineSpatial = UniqueBuf<uint8_t>::make(dstBytes);
    UniqueBuf<uint8_t> baselineColor = UniqueBuf<uint8_t>::make(dstBytes);
    UniqueBuf<uint8_t> workSpatial = UniqueBuf<uint8_t>::make(dstBytes);
    UniqueBuf<uint8_t> workColor = UniqueBuf<uint8_t>::make(dstBytes);
    buildSyntheticMangaStrip(src.data(), srcW, srcH);

    SpatialFilterParams sp{};
    sp.descreen = 40.0f;
    sp.kernel = KERNEL_LANCZOS3;
    sp.sharpenEnabled = true;
    sp.sharpenAmount = 60.0f;
    sp.sharpenRadius = 1.4f;
    sp.sharpenThreshold = 4.0f;
    sp.scaleAdaptive = true;

    ColorFilterParams cp{};
    cp.levelEnabled = true;
    cp.levelBlack = 5.0f;
    cp.levelWhite = 95.0f;
    cp.hsvEnabled = true;
    cp.hsvSaturation = 15.0f;
    cp.colorToneEnabled = true;
    cp.colorToneAmount = 35.0f;
    PrecomputedColorLut lut;
    if (buildPrecomputedColorLut(cp, &lut) != FILTER_OK || lut.mode != MODE_3D_TETRA) {
        printf("  FAIL: buildPrecomputedColorLut failed\n");
        return 1;
    }

    // Warmup pass so libc/allocator pools settle before recording baseline live bytes.
    if (runSpatialFilter(src.data(), srcW, srcH, srcW * 4, baselineSpatial.data(), dstW, dstH, dstW * 4, sp) != FILTER_OK ||
        applyColorLut(baselineSpatial.data(), baselineColor.data(), dstW, dstH, dstW * 4, dstW * 4, lut) != FILTER_OK) {
        printf("  FAIL: warmup pass failed\n");
        return 1;
    }
    fflush(stdout);
    const size_t warmupBytes = queryCurrentAllocatedBytes();
    size_t peakAfterRound5 = warmupBytes;
    int failures = 0;

    for (int32_t round = 0; round < 50; ++round) {
        CancelCounter sc{0, 1 + (round % 11)};
        const FilterStatus stCancelSp = runSpatialFilter(
            src.data(), srcW, srcH, srcW * 4,
            workSpatial.data(), dstW, dstH, dstW * 4,
            sp, &cancelAfterN, &sc);
        if (stCancelSp != FILTER_ERR_CANCELLED) {
            printf("  FAIL round %d spatial cancel returned %d\n", round, static_cast<int>(stCancelSp));
            ++failures;
            break;
        }

        CancelCounter cc{0, 1 + (round % 7)};
        const FilterStatus stCancelCl = applyColorLut(
            baselineSpatial.data(), workColor.data(),
            dstW, dstH, dstW * 4, dstW * 4,
            lut, &cancelAfterN, &cc);
        if (stCancelCl != FILTER_ERR_CANCELLED) {
            printf("  FAIL round %d color cancel returned %d\n", round, static_cast<int>(stCancelCl));
            ++failures;
            break;
        }

        // Immediate uncancelled re-entry must succeed and be bit-identical to baseline.
        const FilterStatus stOkSp = runSpatialFilter(
            src.data(), srcW, srcH, srcW * 4,
            workSpatial.data(), dstW, dstH, dstW * 4, sp);
        const FilterStatus stOkCl = applyColorLut(
            workSpatial.data(), workColor.data(),
            dstW, dstH, dstW * 4, dstW * 4, lut);
        if (stOkSp != FILTER_OK || stOkCl != FILTER_OK ||
            memcmp(workSpatial.data(), baselineSpatial.data(), dstBytes) != 0 ||
            memcmp(workColor.data(), baselineColor.data(), dstBytes) != 0) {
            printf("  FAIL round %d re-entry mismatch (stSp=%d stCl=%d)\n",
                   round, static_cast<int>(stOkSp), static_cast<int>(stOkCl));
            ++failures;
            break;
        }

        const size_t liveNow = queryCurrentAllocatedBytes();
        if (round >= 5 && liveNow > peakAfterRound5) {
            peakAfterRound5 = liveNow;
        }
    }

    const size_t endBytes = queryCurrentAllocatedBytes();
    const bool leakOk = (endBytes == warmupBytes && peakAfterRound5 == warmupBytes);
    if (!leakOk) ++failures;
    printf("  50-round cancel+reentry zero-leak     : warmup=%zu B end=%zu B peak5..50=%zu B delta=%lld B %s\n",
           warmupBytes, endBytes, peakAfterRound5,
           static_cast<long long>(endBytes) - static_cast<long long>(warmupBytes),
           (failures == 0) ? "PASS" : "FAIL");
    return failures;
}

int testUltraThinSubrectUsmHaloAndRadiusClamping() noexcept {
    printf("[14/14] Testing ultra-thin subrect USM halo & computeAxisRadius float-cast-overflow defense (S13-F01)...\n");
    constexpr int32_t srcW = 32;
    constexpr int32_t srcH = 2000;
    constexpr int32_t dstW = 32;
    constexpr int32_t dstH = 2;
    UniqueBuf<uint8_t> src = UniqueBuf<uint8_t>::make(static_cast<size_t>(srcW) * static_cast<size_t>(srcH) * 4u);
    UniqueBuf<uint8_t> dst = UniqueBuf<uint8_t>::make(static_cast<size_t>(dstW) * static_cast<size_t>(dstH) * 4u);
    if (!src || !dst) {
        printf("  FAIL: buffer allocation failed\n");
        return 1;
    }
    buildSyntheticMangaStrip(src.data(), srcW, srcH);

    int failures = 0;
    const ResizeKernel kernels[3] = {KERNEL_LANCZOS3, KERNEL_AREA, KERNEL_BILINEAR};
    for (int k = 0; k < 3; ++k) {
        memset(dst.data(), 0xAA, dst.byteSize());
        SpatialFilterParams p{};
        p.kernel = kernels[k];
        p.descreen = 0.0f;
        p.sharpenEnabled = true;
        p.sharpenAmount = 80.0f;
        p.sharpenRadius = 1.5f;
        p.sharpenThreshold = 2.0f;
        p.scaleAdaptive = false;
        p.subrectTop = 1000.0;
        p.subrectBottom = 1000.0 + 1.0e-10;

        const FilterStatus st = runSpatialFilter(
            src.data(), srcW, srcH, srcW * 4,
            dst.data(), dstW, dstH, dstW * 4,
            p);
        if (st != FILTER_OK) {
            printf("  FAIL: ultra-thin subrect kernel=%d returned status=%d\n", static_cast<int>(kernels[k]), static_cast<int>(st));
            ++failures;
            continue;
        }
        int32_t premulBad = 0;
        for (size_t i = 0; i < static_cast<size_t>(dstW) * static_cast<size_t>(dstH); ++i) {
            const uint8_t* px = dst.data() + i * 4u;
            if (px[0] > px[3] || px[1] > px[3] || px[2] > px[3] || px[3] == 0u) {
                ++premulBad;
            }
        }
        if (premulBad != 0) {
            printf("  FAIL: ultra-thin subrect kernel=%d produced %d invalid premul pixels\n",
                   static_cast<int>(kernels[k]), premulBad);
            ++failures;
        }
    }

    // Extreme downscale ratio (scale > kMaxTaps) must saturate axis radius cleanly without UB.
    UniqueBuf<uint8_t> dst1x1 = UniqueBuf<uint8_t>::make(4u);
    for (int k = 0; k < 2; ++k) {
        SpatialFilterParams p{};
        p.kernel = (k == 0) ? KERNEL_AREA : KERNEL_LANCZOS3;
        p.sharpenEnabled = true;
        p.sharpenAmount = 50.0f;
        p.scaleAdaptive = false;
        const FilterStatus st = runSpatialFilter(
            src.data(), srcW, srcH, srcW * 4,
            dst1x1.data(), 1, 1, 4,
            p);
        if (st != FILTER_OK || dst1x1[0] > dst1x1[3] || dst1x1[1] > dst1x1[3] || dst1x1[2] > dst1x1[3]) {
            printf("  FAIL: extreme downscale kernel=%d st=%d\n", static_cast<int>(p.kernel), static_cast<int>(st));
            ++failures;
        }
    }

    printf("  ultra-thin subrect + radius clamp     : %s\n", failures == 0 ? "PASS" : "FAIL");
    return failures;
}

int runFilterArenaAndSafetySuite(int* executedTests) noexcept {
    int failures = 0;
    failures += testCoreArena();
    ++(*executedTests);
    failures += testCancellation();
    ++(*executedTests);
    failures += testScratchBudgetAndColumnTiling();
    ++(*executedTests);
    failures += testCoreArena50RoundCancelReentryZeroLeak();
    ++(*executedTests);
    failures += testUltraThinSubrectUsmHaloAndRadiusClamping();
    ++(*executedTests);
    return failures;
}

} // namespace

} // namespace manga_filter_host_test

int main(int argc, char** argv) {
    using namespace manga_filter;
    using namespace manga_filter_host_test;

    const char* goldenPath = (argc >= 2) ? argv[1] : "tests/fixtures/manga-filter-golden.json";
    printf("MangaAlpha C++17 Filter Golden Verification\n");
    printf("Fixture: %s\n\n", goldenPath);

    UniqueBuf<char> rawJson;
    size_t rawLen = 0;
    if (!readEntireFile(goldenPath, &rawJson, &rawLen)) {
        fprintf(stderr, "ERROR: unable to read fixture file: %s\n", goldenPath);
        return 2;
    }

    JsonParser parser{rawJson.data(), rawLen, 0, 0};
    JsonValue* root = parser.parseValue();
    if (!root || root->type != JSON_OBJECT) {
        fprintf(stderr, "ERROR: failed to parse JSON fixture at offset %zu\n", parser.pos);
        JsonValue::destroy(root);
        return 2;
    }

    int executedSuites = 0;
    int executedTests = 0;
    int failures = 0;

    failures += runFilterArenaAndSafetySuite(&executedTests);
    ++executedSuites;
    failures += runFilterColorLutGoldenSuite(root, &executedTests);
    ++executedSuites;
    failures += runFilterSpatialKernelsSuite(root, &executedTests);
    ++executedSuites;

    JsonValue::destroy(root);

    printf("\nSuites: executed_suites=%d, executed_tests=%d, failures=%d\n",
           executedSuites, executedTests, failures);
    printf("============================================================\n");
    if (failures == 0) {
        printf("ALL GOLDEN & SELF TESTS PASSED (0 failures)\n");
        return 0;
    }
    printf("FAILED: %d check(s) failed\n", failures);
    return 1;
}
