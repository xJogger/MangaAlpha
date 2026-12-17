package io.github.xjogger.fakekomga115.reader.viewer

import android.graphics.Bitmap
import java.util.concurrent.atomic.AtomicInteger

/**
 * Lock-free atomic reference-counted lease wrapper around an Android [Bitmap].
 *
 * State layout in a single [AtomicInteger]:
 * - Bit 0 (`1`): `releasedByOwner` flag (monotonically `0 -> 1`, never reset).
 * - Bits 1..30 (step `+2`): count of active reader leases.
 *
 * [bitmap] is recycled exactly once when both `releasedByOwner == true` and all active
 * reader leases have been released. All reader accesses strictly happen-before [Bitmap.recycle]. INVARIANT(§6.11)
 */
internal class RetainedBitmap internal constructor(
    private val bitmap: Bitmap,
    private val onRecycle: (Bitmap) -> Unit,
) {
    constructor(bitmap: Bitmap) : this(bitmap, { if (!it.isRecycled) it.recycle() })

    private val state = AtomicInteger(0)

    val width: Int = bitmap.width
    val height: Int = bitmap.height

    val isOwnerReleased: Boolean
        get() = (state.get() and OWNER_RELEASED_BIT) != 0

    internal val activeLeaseCount: Int
        get() = state.get() ushr 1

    /**
     * Attempts to acquire a reader lease on the underlying [Bitmap].
     * Returns `null` once [releaseOwner] has been called or if the bitmap is already recycled.
     * Every non-null return MUST be paired with exactly one call to [releaseLease].
     */
    fun tryAcquireLease(): Bitmap? {
        while (true) {
            val current = state.get()
            if ((current and OWNER_RELEASED_BIT) != 0) return null
            val next = current + LEASE_STEP
            if (next < 0) return null
            if (state.compareAndSet(current, next)) {
                if (bitmap.isRecycled) {
                    releaseLease()
                    return null
                }
                return bitmap
            }
        }
    }

    /**
     * Releases a lease previously acquired via [tryAcquireLease].
     * Recycles the bitmap if the owner has already released and this was the final active lease.
     */
    fun releaseLease() {
        while (true) {
            val current = state.get()
            val leases = current ushr 1
            check(leases > 0) { "RetainedBitmap.releaseLease() called without an active lease" }
            val next = current - LEASE_STEP
            if (state.compareAndSet(current, next)) {
                if (next == OWNER_RELEASED_BIT) {
                    onRecycle(bitmap)
                }
                return
            }
        }
    }

    /**
     * Runs [block] while holding a reader lease and guarantees release even on exception.
     * Returns `null` if the owner has already released the bitmap.
     */
    inline fun <R> withBitmap(block: (Bitmap) -> R): R? {
        val leased = tryAcquireLease() ?: return null
        return try {
            block(leased)
        } finally {
            releaseLease()
        }
    }

    /**
     * Marks the bitmap as released by its owner (idempotent).
     * If no reader leases are active, recycles immediately; otherwise defers recycling to the
     * final [releaseLease] call.
     */
    fun releaseOwner() {
        while (true) {
            val current = state.get()
            if ((current and OWNER_RELEASED_BIT) != 0) return
            val next = current or OWNER_RELEASED_BIT
            if (state.compareAndSet(current, next)) {
                if (next == OWNER_RELEASED_BIT) {
                    onRecycle(bitmap)
                }
                return
            }
        }
    }

    companion object {
        private const val OWNER_RELEASED_BIT = 1
        private const val LEASE_STEP = 2
    }
}
