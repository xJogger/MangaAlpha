package io.github.xjogger.fakekomga115.reader.ui

import android.view.View
import androidx.compose.ui.graphics.Color
import io.github.xjogger.fakekomga115.reader.ui.EinkRefreshHelper.Probe
import io.github.xjogger.fakekomga115.reader.ui.EinkRefreshHelper.Strategy
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class EinkRefreshHelperTest {
    class FakeEpdView : View(RuntimeEnvironment.getApplication()) {
        var refreshes = 0
        var invalidations = 0
        fun fullRefresh(): Boolean {
            refreshes++
            return true
        }

        override fun invalidate() {
            invalidations++
            super.invalidate()
        }
    }

    class FakeStaticEpdHint {
        companion object {
            var lastHint: Int = -1
            var calls: Int = 0

            @JvmStatic
            fun refresh(hint: Int) {
                lastHint = hint
                calls++
            }
        }
    }

    class FakeSingletonEpdHint private constructor() {
        var lastHint: Int = -1
        var calls: Int = 0

        fun refresh(hint: Int): Boolean {
            lastHint = hint
            calls++
            return true
        }

        companion object {
            val shared = FakeSingletonEpdHint()

            @JvmStatic
            fun getInstance(): FakeSingletonEpdHint = shared
        }
    }

    class FakeNoArgCtorEpdHint {
        fun refresh(hint: Int) {
            lastHint = hint
            calls++
        }

        companion object {
            var lastHint: Int = -1
            var calls: Int = 0
        }
    }

    @Test
    fun cachesSuccessfulReflectionAndInvokesWithEachCurrentView() {
        var resolutions = 0
        val helper = EinkRefreshHelper(listOf(
            Probe(Strategy.HARDWARE_ONYX) { throw NoClassDefFoundError("simulated missing firmware") },
            Probe(Strategy.HARDWARE_VIEW_METHOD) {
                resolutions++
                val method = FakeEpdView::class.java.getMethod("fullRefresh")
                val refresh: (View) -> Boolean = { view -> method.invoke(view) == true }
                refresh
            },
            Probe(Strategy.HARDWARE_EINK_MANAGER) { error("unused") },
        ))
        val first = FakeEpdView()
        val second = FakeEpdView()
        assertEquals(Strategy.HARDWARE_VIEW_METHOD, helper.refresh(first))
        assertEquals(Strategy.HARDWARE_VIEW_METHOD, helper.refresh(second))
        assertEquals(1, resolutions)
        assertEquals(1, first.refreshes)
        assertEquals(1, second.refreshes)
    }

    @Test
    fun cachesSoftwareFallbackAfterMissingOrFailingMethods() {
        var resolutions = 0
        val helper = EinkRefreshHelper(listOf(
            Probe(Strategy.HARDWARE_ONYX) {
                resolutions++
                throw NoSuchMethodException("simulated missing method")
            },
            Probe(Strategy.HARDWARE_VIEW_METHOD) { { _ -> false } },
            Probe(Strategy.HARDWARE_EINK_MANAGER) { { _ -> throw LinkageError("simulated invocation failure") } },
        ))
        val view = FakeEpdView()
        repeat(2) { assertEquals(Strategy.SOFTWARE_DOUBLE_FLASH, helper.refresh(view)) }
        assertEquals(1, resolutions)
        assertEquals(Strategy.SOFTWARE_DOUBLE_FLASH, EinkRefreshHelper().refresh(view))
    }

    @Test
    fun fallsBackIfACachedVendorMethodStopsWorking() {
        var calls = 0
        val helper = EinkRefreshHelper(listOf(Probe(Strategy.HARDWARE_ONYX) {
            { _ -> if (++calls == 1) true else throw SecurityException() }
        }))
        val view = FakeEpdView()
        assertEquals(Strategy.HARDWARE_ONYX, helper.refresh(view))
        assertEquals(Strategy.SOFTWARE_DOUBLE_FLASH, helper.refresh(view))
        assertEquals(Strategy.SOFTWARE_DOUBLE_FLASH, helper.refresh(view))
        assertEquals(2, calls)
    }

    @Test
    fun softwareFlashShowsWhiteThenBlackAndClearsAt250Millis() = runBlocking {
        var time = 0L
        val frames = mutableListOf<Pair<Long, Color?>>()
        val helper = EinkRefreshHelper(emptyList()) { time += it }
        helper.doubleFlash { frames += time to it }
        assertEquals(listOf(0L to Color.White, 125L to Color.Black, 250L to null), frames)
    }

    @Test
    fun cancellationClearsFlashImmediately() = runBlocking {
        val frames = mutableListOf<Color?>()
        val helper = EinkRefreshHelper(emptyList()) { throw CancellationException() }
        try {
            helper.doubleFlash { frames += it }
            fail("expected cancellation")
        } catch (_: CancellationException) {
            assertEquals(listOf(Color.White, null), frames)
        }
    }

    @Test
    fun veradroidEpdHintRefreshInvokes0x12AcrossStaticSingletonAndNoArgCtorAndInvalidatesView() {
        // 1. Static refresh(int)
        FakeStaticEpdHint.lastHint = -1
        FakeStaticEpdHint.calls = 0
        val staticLoader: (String) -> Class<*> = { name ->
            if (name == "android.eink.EpdHint") FakeStaticEpdHint::class.java
            else throw ClassNotFoundException(name)
        }
        val staticView = FakeEpdView()
        val staticHelper = EinkRefreshHelper(EinkRefreshHelper.vendorProbes(staticLoader))
        assertEquals(Strategy.HARDWARE_VERADROID, staticHelper.refresh(staticView))
        assertEquals(Strategy.HARDWARE_VERADROID, staticHelper.currentStrategy())
        assertEquals(0x12, FakeStaticEpdHint.lastHint)
        assertEquals(EinkRefreshHelper.VERADROID_FULL_REFRESH_HINT, FakeStaticEpdHint.lastHint)
        assertEquals(1, FakeStaticEpdHint.calls)
        assertEquals(1, staticView.invalidations)

        // 2. Singleton getInstance().refresh(int)
        FakeSingletonEpdHint.shared.lastHint = -1
        FakeSingletonEpdHint.shared.calls = 0
        val singletonLoader: (String) -> Class<*> = { name ->
            if (name == "android.eink.EpdHint") FakeSingletonEpdHint::class.java
            else throw ClassNotFoundException(name)
        }
        val singletonView = FakeEpdView()
        val singletonHelper = EinkRefreshHelper(EinkRefreshHelper.vendorProbes(singletonLoader))
        assertEquals(Strategy.HARDWARE_VERADROID, singletonHelper.refresh(singletonView))
        assertEquals(0x12, FakeSingletonEpdHint.shared.lastHint)
        assertEquals(1, FakeSingletonEpdHint.shared.calls)
        assertEquals(1, singletonView.invalidations)

        // 3. No-arg constructor refresh(int)
        FakeNoArgCtorEpdHint.lastHint = -1
        FakeNoArgCtorEpdHint.calls = 0
        val ctorLoader: (String) -> Class<*> = { name ->
            if (name == "android.eink.EpdHint") FakeNoArgCtorEpdHint::class.java
            else throw ClassNotFoundException(name)
        }
        val ctorView = FakeEpdView()
        val ctorHelper = EinkRefreshHelper(EinkRefreshHelper.vendorProbes(ctorLoader))
        assertEquals(Strategy.HARDWARE_VERADROID, ctorHelper.refresh(ctorView))
        assertEquals(0x12, FakeNoArgCtorEpdHint.lastHint)
        assertEquals(1, FakeNoArgCtorEpdHint.calls)
        assertEquals(1, ctorView.invalidations)
    }

    @Test
    fun veradroidEpdHintProbeRanksStrictlyBeforeOnyxRegionRefreshAndAfterOnyxFrameworkRefresh() {
        val requested = mutableListOf<String>()
        val probes = EinkRefreshHelper.vendorProbes { name ->
            requested.add(name)
            if (name == "android.eink.EpdHint") FakeStaticEpdHint::class.java
            else throw ClassNotFoundException(name)
        }

        val veradroidIdx = probes.indexOfFirst { it.strategy == Strategy.HARDWARE_VERADROID }
        assertTrue("HARDWARE_VERADROID must be registered in vendorProbes", veradroidIdx > 0)
        assertEquals(
            "Probe immediately before HARDWARE_VERADROID must be onyxFrameworkRefresh (HARDWARE_ONYX)",
            Strategy.HARDWARE_ONYX,
            probes[veradroidIdx - 1].strategy,
        )
        assertEquals(
            "Probe immediately after HARDWARE_VERADROID must be onyxRegionRefresh (HARDWARE_ONYX)",
            Strategy.HARDWARE_ONYX,
            probes[veradroidIdx + 1].strategy,
        )
        assertEquals(
            "Probe after onyxRegionRefresh must be rockchipViewUpdate (HARDWARE_VIEW_METHOD)",
            Strategy.HARDWARE_VIEW_METHOD,
            probes[veradroidIdx + 2].strategy,
        )

        // Verify exact execution order: onyxFrameworkRefresh is attempted before VeraDroid,
        // and once VeraDroid resolves, later probes (including onyxRegionRefresh) are skipped.
        FakeStaticEpdHint.lastHint = -1
        FakeStaticEpdHint.calls = 0
        var regionProbeInvoked = false
        val wrappedProbes = probes.mapIndexed { idx, probe ->
            if (idx == veradroidIdx + 1) {
                Probe(probe.strategy) {
                    regionProbeInvoked = true
                    { _ -> true }
                }
            } else {
                probe
            }
        }
        val helper = EinkRefreshHelper(wrappedProbes)
        val view = FakeEpdView()
        assertEquals(Strategy.HARDWARE_VERADROID, helper.refresh(view))
        assertEquals(0x12, FakeStaticEpdHint.lastHint)
        assertEquals(false, regionProbeInvoked)
        val frameworkReqIdx = requested.indexOf("android.onyx.ViewUpdateHelper")
        val veradroidReqIdx = requested.indexOf("android.eink.EpdHint")
        assertNotNull(Strategy.HARDWARE_VERADROID.label)
        assertTrue(
            "android.onyx.ViewUpdateHelper must be probed before android.eink.EpdHint",
            frameworkReqIdx in 0 until veradroidReqIdx,
        )
    }
}
