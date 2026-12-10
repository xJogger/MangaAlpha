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
}
