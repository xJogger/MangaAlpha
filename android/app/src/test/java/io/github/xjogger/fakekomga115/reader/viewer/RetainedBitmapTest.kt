package io.github.xjogger.fakekomga115.reader.viewer

import android.graphics.Bitmap
import android.graphics.Color
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class RetainedBitmapTest {

    @Test
    fun ownerReleaseWithoutActiveLeasesRecyclesImmediatelyAndIdempotently() {
        val bitmap = Bitmap.createBitmap(8, 8, Bitmap.Config.ARGB_8888)
        val recycleCount = AtomicInteger(0)
        val retained = RetainedBitmap(bitmap) {
            recycleCount.incrementAndGet()
            it.recycle()
        }

        assertFalse(retained.isOwnerReleased)
        assertEquals(0, retained.activeLeaseCount)
        assertFalse(bitmap.isRecycled)

        retained.releaseOwner()
        assertTrue(retained.isOwnerReleased)
        assertTrue(bitmap.isRecycled)
        assertEquals(1, recycleCount.get())

        // Repeated owner releases and subsequent lease attempts are strictly no-op / null.
        retained.releaseOwner()
        retained.releaseOwner()
        assertEquals(1, recycleCount.get())
        assertNull(retained.tryAcquireLease())
        assertNull(retained.withBitmap { it.width })
    }

    @Test
    fun ownerReleaseDefersRecycleUntilFinalReaderLeaseReleases() {
        val bitmap = Bitmap.createBitmap(12, 16, Bitmap.Config.ARGB_8888).apply {
            eraseColor(Color.RED)
        }
        val recycleCount = AtomicInteger(0)
        val retained = RetainedBitmap(bitmap) {
            recycleCount.incrementAndGet()
            it.recycle()
        }

        val lease1 = retained.tryAcquireLease()
        val lease2 = retained.tryAcquireLease()
        assertNotNull(lease1)
        assertNotNull(lease2)
        assertEquals(2, retained.activeLeaseCount)

        retained.releaseOwner()
        assertTrue(retained.isOwnerReleased)
        assertFalse("Bitmap must stay alive while reader leases are active", bitmap.isRecycled)
        assertEquals(0, recycleCount.get())
        // New leases are rejected once owner has released.
        assertNull(retained.tryAcquireLease())
        assertEquals(Color.RED, lease1!!.getPixel(0, 0))

        retained.releaseLease()
        assertFalse("Bitmap must stay alive until the last lease releases", bitmap.isRecycled)
        assertEquals(0, recycleCount.get())
        assertEquals(Color.RED, lease2!!.getPixel(11, 15))

        retained.releaseLease()
        assertTrue(bitmap.isRecycled)
        assertEquals(1, recycleCount.get())
        assertEquals(0, retained.activeLeaseCount)

        // Idempotent after final recycle.
        retained.releaseOwner()
        assertEquals(1, recycleCount.get())
    }

    @Test
    fun withBitmapReleasesLeaseEvenWhenBlockThrows() {
        val bitmap = Bitmap.createBitmap(4, 4, Bitmap.Config.ARGB_8888)
        val recycleCount = AtomicInteger(0)
        val retained = RetainedBitmap(bitmap) {
            recycleCount.incrementAndGet()
            it.recycle()
        }

        val caught = runCatching {
            retained.withBitmap {
                assertEquals(1, retained.activeLeaseCount)
                throw IllegalStateException("boom")
            }
        }.exceptionOrNull()
        assertTrue(caught is IllegalStateException)
        assertEquals(0, retained.activeLeaseCount)
        assertFalse(bitmap.isRecycled)

        retained.releaseOwner()
        assertTrue(bitmap.isRecycled)
        assertEquals(1, recycleCount.get())
    }

    @Test
    fun releaseLeaseWithoutActiveLeaseThrows() {
        val bitmap = Bitmap.createBitmap(4, 4, Bitmap.Config.ARGB_8888)
        val retained = RetainedBitmap(bitmap)
        try {
            val failure = runCatching { retained.releaseLease() }.exceptionOrNull()
            assertTrue(failure is IllegalStateException)
        } finally {
            retained.releaseOwner()
        }
    }

    @Test
    fun highConcurrencyStressRecyclesExactlyOnceAndNeverExposesRecycledBitmap() {
        val workerCount = 8
        val rounds = 200
        val pool = Executors.newFixedThreadPool(workerCount + 2)
        val failure = AtomicReference<Throwable?>(null)
        val totalSuccessfulReads = AtomicInteger(0)

        try {
            repeat(rounds) { round ->
                val bitmap = Bitmap.createBitmap(8, 8, Bitmap.Config.ARGB_8888).apply {
                    eraseColor(Color.rgb(round % 256, 128, 64))
                }
                val recycleCount = AtomicInteger(0)
                val retained = RetainedBitmap(bitmap) {
                    recycleCount.incrementAndGet()
                    it.recycle()
                }
                val startGate = CountDownLatch(1)
                val doneGate = CountDownLatch(workerCount + 2)

                repeat(workerCount) {
                    pool.execute {
                        try {
                            startGate.await()
                            repeat(64) {
                                val pixel = retained.withBitmap { leased ->
                                    if (leased.isRecycled) {
                                        throw AssertionError("Observed recycled bitmap during active lease")
                                    }
                                    // Busy tiny read to widen overlap window with concurrent releaseOwner().
                                    leased.getPixel(3, 3)
                                }
                                if (pixel != null) {
                                    totalSuccessfulReads.incrementAndGet()
                                }
                            }
                        } catch (t: Throwable) {
                            failure.compareAndSet(null, t)
                        } finally {
                            doneGate.countDown()
                        }
                    }
                }

                // Two concurrent owner-release contenders to prove releaseOwner() idempotency under race.
                repeat(2) { contender ->
                    pool.execute {
                        try {
                            startGate.await()
                            if (contender == 0 && round % 3 == 0) {
                                Thread.yield()
                            }
                            retained.releaseOwner()
                        } catch (t: Throwable) {
                            failure.compareAndSet(null, t)
                        } finally {
                            doneGate.countDown()
                        }
                    }
                }

                startGate.countDown()
                assertTrue("Stress round $round timed out", doneGate.await(15, TimeUnit.SECONDS))
                failure.get()?.let { throw AssertionError("Failure in round $round", it) }
                assertTrue("Owner must be marked released in round $round", retained.isOwnerReleased)
                assertEquals("Active leases must drain to zero in round $round", 0, retained.activeLeaseCount)
                assertTrue("Bitmap must be recycled in round $round", bitmap.isRecycled)
                assertEquals("recycle() must execute exactly once in round $round", 1, recycleCount.get())
                assertNull("No lease may succeed after stress round $round", retained.tryAcquireLease())
            }
            assertTrue("Expected concurrent readers to observe active leases", totalSuccessfulReads.get() > 0)
        } finally {
            pool.shutdownNow()
        }
    }

    @Test
    fun fiftyRoundRotationAndInterruptedAsyncDecodeDrainsAllLeasesAndRecycles() {
        val rounds = 50
        val workersPerBitmap = 3
        val pool = Executors.newFixedThreadPool(workersPerBitmap * 3 + 2)
        val failure = AtomicReference<Throwable?>(null)
        val totalInterruptedReads = AtomicInteger(0)

        data class TrackedSlot(
            val label: String,
            val retained: RetainedBitmap,
            val bitmap: Bitmap,
            val recycleCount: AtomicInteger,
        )

        val tracked = ArrayList<TrackedSlot>(rounds * 3)
        var activeFreeLoupeCache: TrackedSlot? = null

        try {
            repeat(rounds) { round ->
                val spatialBmp = Bitmap.createBitmap(16, 16, Bitmap.Config.ARGB_8888).apply {
                    eraseColor(Color.rgb((round * 5) % 256, 90, 180))
                }
                val bubbleBmp = Bitmap.createBitmap(12, 12, Bitmap.Config.ARGB_8888).apply {
                    eraseColor(Color.rgb(200, (round * 7) % 256, 64))
                }
                val loupeBmp = Bitmap.createBitmap(16, 20, Bitmap.Config.ARGB_8888).apply {
                    eraseColor(Color.rgb(64, 140, (round * 9) % 256))
                }

                val spatialRecycles = AtomicInteger(0)
                val bubbleRecycles = AtomicInteger(0)
                val loupeRecycles = AtomicInteger(0)

                val spatialSlot = TrackedSlot(
                    label = "round-$round-spatialBase",
                    retained = RetainedBitmap(spatialBmp) {
                        spatialRecycles.incrementAndGet()
                        it.recycle()
                    },
                    bitmap = spatialBmp,
                    recycleCount = spatialRecycles,
                )
                val bubbleSlot = TrackedSlot(
                    label = "round-$round-fallbackBubble",
                    retained = RetainedBitmap(bubbleBmp) {
                        bubbleRecycles.incrementAndGet()
                        it.recycle()
                    },
                    bitmap = bubbleBmp,
                    recycleCount = bubbleRecycles,
                )
                val loupeSlot = TrackedSlot(
                    label = "round-$round-freeLoupeHd",
                    retained = RetainedBitmap(loupeBmp) {
                        loupeRecycles.incrementAndGet()
                        it.recycle()
                    },
                    bitmap = loupeBmp,
                    recycleCount = loupeRecycles,
                )
                tracked.add(spatialSlot)
                tracked.add(bubbleSlot)
                tracked.add(loupeSlot)

                // Simulate portrait <-> landscape rotation swapping the previous cached loupe bitmap.
                activeFreeLoupeCache?.retained?.releaseOwner()
                activeFreeLoupeCache = loupeSlot

                val enteredLease = CountDownLatch(workersPerBitmap * 2)
                val interruptGate = CountDownLatch(1)
                val roundDone = CountDownLatch(workersPerBitmap * 3)

                // Concurrent async bubble/magnifier readers interrupted mid-flight by rotation.
                for (slot in listOf(spatialSlot, bubbleSlot)) {
                    repeat(workersPerBitmap) {
                        pool.execute {
                            try {
                                slot.retained.withBitmap { leased ->
                                    if (leased.isRecycled) {
                                        throw AssertionError("Observed recycled bitmap in ${slot.label}")
                                    }
                                    leased.getPixel(0, 0)
                                    enteredLease.countDown()
                                    interruptGate.await(5, TimeUnit.SECONDS)
                                    if (leased.isRecycled) {
                                        throw AssertionError("Bitmap recycled before lease release in ${slot.label}")
                                    }
                                    totalInterruptedReads.incrementAndGet()
                                }
                            } catch (t: Throwable) {
                                failure.compareAndSet(null, t)
                            } finally {
                                roundDone.countDown()
                            }
                        }
                    }
                }

                // Concurrent free-loupe async pan readers racing with slot replacement & onDestroy.
                repeat(workersPerBitmap) {
                    pool.execute {
                        try {
                            interruptGate.await(5, TimeUnit.SECONDS)
                            loupeSlot.retained.withBitmap { leased ->
                                if (leased.isRecycled) {
                                    throw AssertionError("Observed recycled bitmap in ${loupeSlot.label}")
                                }
                                leased.getPixel(4, 4)
                            }
                        } catch (t: Throwable) {
                            failure.compareAndSet(null, t)
                        } finally {
                            roundDone.countDown()
                        }
                    }
                }

                assertTrue("Round $round workers failed to enter lease", enteredLease.await(5, TimeUnit.SECONDS))
                assertTrue(spatialSlot.retained.activeLeaseCount > 0)
                assertTrue(bubbleSlot.retained.activeLeaseCount > 0)

                // Rotation triggers owner release while async decodes still hold leases -> must defer recycle.
                spatialSlot.retained.releaseOwner()
                bubbleSlot.retained.releaseOwner()
                assertFalse("Spatial bitmap recycled while lease active in round $round", spatialBmp.isRecycled)
                assertFalse("Bubble bitmap recycled while lease active in round $round", bubbleBmp.isRecycled)

                // Interrupt / cancel in-flight async tasks so their finally blocks release leases.
                interruptGate.countDown()
                assertTrue("Round $round async workers timed out", roundDone.await(10, TimeUnit.SECONDS))
                failure.get()?.let { throw AssertionError("Failure in round $round", it) }

                assertEquals(0, spatialSlot.retained.activeLeaseCount)
                assertTrue(spatialSlot.retained.isOwnerReleased)
                assertTrue(spatialBmp.isRecycled)
                assertEquals(1, spatialSlot.recycleCount.get())

                assertEquals(0, bubbleSlot.retained.activeLeaseCount)
                assertTrue(bubbleSlot.retained.isOwnerReleased)
                assertTrue(bubbleBmp.isRecycled)
                assertEquals(1, bubbleSlot.recycleCount.get())
            }

            // Final onDestroy tears down the last surviving free-loupe HD bitmap.
            activeFreeLoupeCache?.retained?.releaseOwner()
            activeFreeLoupeCache = null

            assertEquals(rounds * 3, tracked.size)
            assertTrue("Expected interrupted async decode leases to execute", totalInterruptedReads.get() >= rounds * workersPerBitmap * 2)
            for (slot in tracked) {
                assertEquals("${slot.label}: activeLeaseCount must be 0", 0, slot.retained.activeLeaseCount)
                assertTrue("${slot.label}: isOwnerReleased must be true", slot.retained.isOwnerReleased)
                assertTrue("${slot.label}: underlying Bitmap must be recycled", slot.bitmap.isRecycled)
                assertEquals("${slot.label}: recycle must run exactly once", 1, slot.recycleCount.get())
                assertNull("${slot.label}: tryAcquireLease must return null after teardown", slot.retained.tryAcquireLease())
            }
        } finally {
            pool.shutdownNow()
        }
    }
}
