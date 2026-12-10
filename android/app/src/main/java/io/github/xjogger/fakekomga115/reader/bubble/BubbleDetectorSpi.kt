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
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import kotlin.math.hypot
import kotlin.math.max
import kotlin.math.min

/**
 * Semantic category of a detected speech bubble / narration box.
 * Wire codes match `BubbleKindC` in `bubble_detector_core.h`.
 */
internal enum class BubbleKind(val nativeCode: Int) {
    NORMAL_LIGHT(0),
    INVERTED_DARK(1),
    BOX_NARRATION(2),
    ;

    companion object {
        fun fromNativeCode(code: Int): BubbleKind = when (code) {
            1 -> INVERTED_DARK
            2 -> BOX_NARRATION
            else -> NORMAL_LIGHT
        }
    }
}

/**
 * Reading order used to sort detected bubbles for intra-page navigation (`◀ / ▶` and volume keys).
 * Wire codes match `BubbleReadingDirectionC` in `bubble_detector_core.h`.
 */
internal enum class BubbleReadingDirection(val nativeCode: Int) {
    RTL(0),
    LTR(1),
    VERTICAL(2),
    ;

    companion object {
        fun fromReadingMode(mode: ReadingMode): BubbleReadingDirection = when (mode) {
            ReadingMode.LEFT_TO_RIGHT -> LTR
            ReadingMode.VERTICAL,
            ReadingMode.WEBTOON,
            ReadingMode.CONTINUOUS_VERTICAL,
            -> VERTICAL
            ReadingMode.RIGHT_TO_LEFT,
            ReadingMode.DEFAULT,
            -> RTL
        }
    }
}

/**
 * Detected speech bubble candidate expressed in effective (post-split, post-rotation) logical
 * page coordinates.
 */
internal data class BubbleCandidate(
    val x: Float,
    val y: Float,
    val width: Float,
    val height: Float,
    val score: Float,
    val kind: BubbleKind,
) {
    val right: Float get() = x + width
    val bottom: Float get() = y + height
    val centerX: Float get() = x + width * 0.5f
    val centerY: Float get() = y + height * 0.5f
    val area: Float get() = max(0f, width) * max(0f, height)

    fun contains(px: Float, py: Float): Boolean =
        px >= x && px <= x + width && py >= y && py <= y + height

    /**
     * Signed shortest Euclidean distance from ([px], [py]) to this rectangle's border:
     * - `< 0f`: strictly inside the rectangle (magnitude equals distance to nearest edge)
     * - `0f`: directly on the rectangle border
     * - `> 0f`: strictly outside the rectangle (shortest Euclidean distance to nearest edge/corner)
     */
    fun borderDistanceTo(px: Float, py: Float): Float {
        val r = x + width
        val b = y + height
        val dx = max(x - px, max(0f, px - r))
        val dy = max(y - py, max(0f, py - b))
        if (dx > 0f || dy > 0f) {
            return hypot(dx, dy)
        }
        val minEdge = min(min(px - x, r - px), min(py - y, b - py))
        return if (minEdge <= 0f) 0f else -minEdge
    }
}

/**
 * Pluggable speech-bubble detection SPI (mirrors §6.9 custom provider contract).
 */
internal interface BubbleDetectorProvider {
    val id: String
    val version: String

    /**
     * Runs full-page or ROI detection on [bitmap] (premultiplied ARGB_8888).
     * Returns `null` if cancelled or failed; returns an empty list if detection succeeded
     * with no bubbles found.
     */
    fun detectPage(
        bitmap: Bitmap,
        logicalWidth: Float,
        logicalHeight: Float,
        roi: Rect? = null,
        maxWorkingSide: Int = 960,
        readingDirection: BubbleReadingDirection = BubbleReadingDirection.RTL,
        invertLuma: Boolean = false,
        jobEpoch: Int = 0,
    ): List<BubbleCandidate>?

    /**
     * Runs fast local detection around ([tapX], [tapY]) in effective logical page coordinates.
     * Returns `null` when nothing matched, cancelled, or execution failed.
     */
    fun detectLocal(
        bitmap: Bitmap,
        logicalWidth: Float,
        logicalHeight: Float,
        tapX: Float,
        tapY: Float,
        maxWorkingSide: Int = 768,
        invertLuma: Boolean = false,
        jobEpoch: Int = 0,
    ): BubbleCandidate?
}

/**
 * Built-in classic CV bubble detector backed by `libmangaresample.so` (`BubbleDetectorNative`).
 */
internal object ClassicCvBubbleDetectorProvider : BubbleDetectorProvider {
    override val id: String = BubbleDetectorRegistry.BUILTIN_ID
    override val version: String = BubbleDetectorRegistry.BUILTIN_VERSION

    override fun detectPage(
        bitmap: Bitmap,
        logicalWidth: Float,
        logicalHeight: Float,
        roi: Rect?,
        maxWorkingSide: Int,
        readingDirection: BubbleReadingDirection,
        invertLuma: Boolean,
        jobEpoch: Int,
    ): List<BubbleCandidate>? = BubbleDetectorNative.detectPage(
        bitmap = bitmap,
        logicalWidth = logicalWidth,
        logicalHeight = logicalHeight,
        roi = roi,
        maxWorkingSide = maxWorkingSide,
        readingDirection = readingDirection,
        invertLuma = invertLuma,
        jobEpoch = jobEpoch,
    )

    override fun detectLocal(
        bitmap: Bitmap,
        logicalWidth: Float,
        logicalHeight: Float,
        tapX: Float,
        tapY: Float,
        maxWorkingSide: Int,
        invertLuma: Boolean,
        jobEpoch: Int,
    ): BubbleCandidate? = BubbleDetectorNative.detectLocal(
        bitmap = bitmap,
        logicalWidth = logicalWidth,
        logicalHeight = logicalHeight,
        tapX = tapX,
        tapY = tapY,
        maxWorkingSide = maxWorkingSide,
        invertLuma = invertLuma,
        jobEpoch = jobEpoch,
    )
}

/**
 * Global pluggable detector registry aligned with §6.9:
 * the most recently registered provider is active; unregistering it restores the previous
 * provider or falls back automatically to the built-in `'classic-cv'` detector.
 */
internal object BubbleDetectorRegistry {
    const val BUILTIN_ID: String = "classic-cv"
    const val BUILTIN_VERSION: String = "classic-cv-1"

    private val lock = Any()
    private val customProviders = mutableListOf<BubbleDetectorProvider>()

    val builtin: BubbleDetectorProvider = ClassicCvBubbleDetectorProvider

    fun active(): BubbleDetectorProvider = synchronized(lock) {
        customProviders.lastOrNull() ?: builtin
    }

    /**
     * Registers [provider] at the top of the provider stack and returns an idempotent
     * unregister callback.
     */
    fun register(provider: BubbleDetectorProvider): () -> Unit {
        require(provider.id.isNotBlank()) { "BubbleDetectorProvider.id must not be blank" }
        synchronized(lock) {
            customProviders.removeAll { it === provider }
            customProviders.add(provider)
        }
        return { unregister(provider) }
    }

    fun unregister(provider: BubbleDetectorProvider): Boolean = synchronized(lock) {
        customProviders.removeAll { it === provider }
    }

    fun unregisterById(id: String): Boolean = synchronized(lock) {
        customProviders.removeAll { it.id == id }
    }

    fun resetToBuiltin() {
        synchronized(lock) {
            customProviders.clear()
        }
    }
}
