/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// Entry point for MangaAlpha C++17 host bubble detector & MicroUNet test suites.
// Orchestrates all 6 semantic suites (78 tests total) in deterministic order.

#include "host_bubble_test_common.h"

namespace bubble_host_test {

int gTestsRun = 0;
int gTestsFailed = 0;
uint64_t gAssertionsRun = 0u;

void runTest(const char* name, bool (*fn)()) {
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

}  // namespace bubble_host_test

int main() {
    using namespace bubble_host_test;

    int executedSuites = 0;

    runBubbleConnectedComponentsSuite();
    ++executedSuites;
    bubbleMicroUNetSetThreadCount(0);

    runBubbleFloodPriorSuite();
    ++executedSuites;
    bubbleMicroUNetSetThreadCount(0);

    runBubbleMaskRefineSuite();
    ++executedSuites;
    bubbleMicroUNetSetThreadCount(0);

    runBubbleUnetInferSuite();
    ++executedSuites;
    bubbleMicroUNetSetThreadCount(0);

    runBubbleRegressionCorpusSuite();
    ++executedSuites;
    bubbleMicroUNetSetThreadCount(0);

    // MUST remain last: shuts down process-global pthread pool permanently in its final test.
    runBubbleThreadpoolArenaSuite();
    ++executedSuites;

    printf("\nSuites: executed_suites=%d, executed_tests=%d, passed=%d, failed=%d, assertions=%llu\n",
           executedSuites, gTestsRun, gTestsRun - gTestsFailed, gTestsFailed,
           static_cast<unsigned long long>(gAssertionsRun));
    printf("Summary: %d/%d tests passed.\n", gTestsRun - gTestsFailed, gTestsRun);
    return gTestsFailed == 0 ? 0 : 1;
}
