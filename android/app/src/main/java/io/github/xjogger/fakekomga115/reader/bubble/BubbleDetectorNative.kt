/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */
package io.github.xjogger.fakekomga115.reader.bubble

import android.graphics.Bitmap
import android.graphics.Rect
import java.nio.ByteBuffer
import java.nio.ByteOrder
import java.util.concurrent.atomic.AtomicInteger

/**
 * Safe JNI bridge to `libmangaresample.so` for native C++17 speech-bubble detection.
 *
 * - Lazy-loads `mangaresample` with `UnsatisfiedLinkError` / `LinkageError` protection so
 *   pure-JVM tests or unsupported ABIs degrade safely instead of crashing.
 * - Shares a 4-byte native-order [ByteBuffer] carrying a monotonic `activeEpoch` checked
 *   every <= 64 rows in C++ for `< 1ms` cooperative cancellation via [bumpEpoch].
 */
internal object BubbleDetectorNative {
    private const val FLOATS_PER_BUBBLE = 6

    private val epochLock = Any()
    private val epochCounter = AtomicInteger(1)
    private val epochDirectBuf: ByteBuffer =
        ByteBuffer.allocateDirect(4).order(ByteOrder.nativeOrder()).apply {
            putInt(0, epochCounter.get())
        }

    private val nativeLoaded: Boolean by lazy {
        try {
            System.loadLibrary("mangaresample")
            true
        } catch (_: UnsatisfiedLinkError) {
            false
        } catch (_: LinkageError) {
            false
        } catch (_: SecurityException) {
            false
        }
    }

    @Volatile
    internal var nativeAvailableOverrideForTest: Boolean? = null

    @Volatile
    internal var detectPageOverrideForTest: (
        (
            bitmap: Bitmap,
            logicalWidth: Float,
            logicalHeight: Float,
            roi: Rect?,
            maxWorkingSide: Int,
            readingDirection: BubbleReadingDirection,
            invertLuma: Boolean,
            jobEpoch: Int,
        ) -> List<BubbleCandidate>?
    )? = null

    @Volatile
    internal var detectLocalOverrideForTest: (
        (
            bitmap: Bitmap,
            logicalWidth: Float,
            logicalHeight: Float,
            tapX: Float,
            tapY: Float,
            maxWorkingSide: Int,
            invertLuma: Boolean,
            jobEpoch: Int,
        ) -> BubbleCandidate?
    )? = null

    val isNativeAvailable: Boolean
        get() = nativeAvailableOverrideForTest ?: nativeLoaded

    val activeEpoch: Int
        get() = epochCounter.get()

    /**
     * Atomically advances `activeEpoch` and publishes it to the shared direct ByteBuffer so
     * any in-flight native scan aborts cooperatively on its next row-block boundary.
     */
    fun bumpEpoch(): Int = synchronized(epochLock) {
        val next = epochCounter.incrementAndGet()
        epochDirectBuf.putInt(0, next)
        next
    }

    internal fun isEpochCancelled(jobEpoch: Int): Boolean =
        jobEpoch != 0 && epochCounter.get() != jobEpoch

    fun detectPage(
        bitmap: Bitmap,
        logicalWidth: Float,
        logicalHeight: Float,
        roi: Rect? = null,
        maxWorkingSide: Int = 960,
        readingDirection: BubbleReadingDirection = BubbleReadingDirection.RTL,
        invertLuma: Boolean = false,
        jobEpoch: Int = activeEpoch,
    ): List<BubbleCandidate>? {
        if (bitmap.isRecycled || bitmap.width <= 0 || bitmap.height <= 0) return null
        if (isEpochCancelled(jobEpoch)) return null

        detectPageOverrideForTest?.let { override ->
            return override(
                bitmap,
                logicalWidth,
                logicalHeight,
                roi,
                maxWorkingSide,
                readingDirection,
                invertLuma,
                jobEpoch,
            )
        }

        if (!isNativeAvailable) return null
        if (!isCompatibleBitmap(bitmap)) return null

        val roiX = roi?.left ?: 0
        val roiY = roi?.top ?: 0
        val roiW = roi?.width() ?: 0
        val roiH = roi?.height() ?: 0

        val raw = try {
            detectBitmapNative(
                bitmap = bitmap,
                srcLogicalW = logicalWidth,
                srcLogicalH = logicalHeight,
                roiX = roiX,
                roiY = roiY,
                roiW = roiW,
                roiH = roiH,
                maxWorkingSide = maxWorkingSide,
                readingDirection = readingDirection.nativeCode,
                invertLuma = invertLuma,
                epochDirectBuf = epochDirectBuf,
                jobEpoch = jobEpoch,
            )
        } catch (_: UnsatisfiedLinkError) {
            return null
        } catch (_: LinkageError) {
            return null
        } ?: return null

        if (isEpochCancelled(jobEpoch)) return null
        return unpackCandidates(raw)
    }

    fun detectLocal(
        bitmap: Bitmap,
        logicalWidth: Float,
        logicalHeight: Float,
        tapX: Float,
        tapY: Float,
        maxWorkingSide: Int = 768,
        invertLuma: Boolean = false,
        jobEpoch: Int = activeEpoch,
    ): BubbleCandidate? {
        if (bitmap.isRecycled || bitmap.width <= 0 || bitmap.height <= 0) return null
        if (!tapX.isFinite() || !tapY.isFinite()) return null
        if (isEpochCancelled(jobEpoch)) return null

        detectLocalOverrideForTest?.let { override ->
            return override(
                bitmap,
                logicalWidth,
                logicalHeight,
                tapX,
                tapY,
                maxWorkingSide,
                invertLuma,
                jobEpoch,
            )
        }

        if (!isNativeAvailable) return null
        if (!isCompatibleBitmap(bitmap)) return null

        val raw = try {
            detectLocalNative(
                bitmap = bitmap,
                srcLogicalW = logicalWidth,
                srcLogicalH = logicalHeight,
                tapX = tapX,
                tapY = tapY,
                maxWorkingSide = maxWorkingSide,
                invertLuma = invertLuma,
                epochDirectBuf = epochDirectBuf,
                jobEpoch = jobEpoch,
            )
        } catch (_: UnsatisfiedLinkError) {
            return null
        } catch (_: LinkageError) {
            return null
        } ?: return null

        if (isEpochCancelled(jobEpoch)) return null
        return unpackCandidates(raw).firstOrNull()
    }

    internal fun resetTestOverrides() {
        nativeAvailableOverrideForTest = null
        detectPageOverrideForTest = null
        detectLocalOverrideForTest = null
    }

    private fun isCompatibleBitmap(bitmap: Bitmap): Boolean =
        bitmap.config == Bitmap.Config.ARGB_8888 && (!bitmap.hasAlpha() || bitmap.isPremultiplied)

    internal fun unpackCandidates(packed: FloatArray): List<BubbleCandidate> {
        val count = packed.size / FLOATS_PER_BUBBLE
        if (count <= 0) return emptyList()
        val result = ArrayList<BubbleCandidate>(count)
        for (i in 0 until count) {
            val base = i * FLOATS_PER_BUBBLE
            val x = packed[base + 0]
            val y = packed[base + 1]
            val w = packed[base + 2]
            val h = packed[base + 3]
            val score = packed[base + 4]
            val kindCode = packed[base + 5]
            if (!x.isFinite() || !y.isFinite() || !w.isFinite() || !h.isFinite() ||
                !score.isFinite() || !kindCode.isFinite()
            ) {
                continue
            }
            if (w <= 0f || h <= 0f) continue
            result.add(
                BubbleCandidate(
                    x = x,
                    y = y,
                    width = w,
                    height = h,
                    score = score,
                    kind = BubbleKind.fromNativeCode(kindCode.toInt()),
                ),
            )
        }
        return result
    }

    private external fun detectBitmapNative(
        bitmap: Bitmap,
        srcLogicalW: Float,
        srcLogicalH: Float,
        roiX: Int,
        roiY: Int,
        roiW: Int,
        roiH: Int,
        maxWorkingSide: Int,
        readingDirection: Int,
        invertLuma: Boolean,
        epochDirectBuf: ByteBuffer,
        jobEpoch: Int,
    ): FloatArray?

    private external fun detectLocalNative(
        bitmap: Bitmap,
        srcLogicalW: Float,
        srcLogicalH: Float,
        tapX: Float,
        tapY: Float,
        maxWorkingSide: Int,
        invertLuma: Boolean,
        epochDirectBuf: ByteBuffer,
        jobEpoch: Int,
    ): FloatArray?
}
