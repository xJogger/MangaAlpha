/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */
package io.github.xjogger.fakekomga115.reader.bubble

import android.content.Context
import android.graphics.Bitmap
import android.graphics.Rect
import java.io.FileNotFoundException
import java.nio.ByteBuffer
import java.nio.ByteOrder
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger

internal data class BubbleMaskPrediction(
    val mask256: FloatArray,
    val minX: Int,
    val minY: Int,
    val maxX: Int,
    val maxY: Int,
    val area: Int,
    val usedMicroUNet: Boolean,
    val isDarkBubble: Boolean = false,
)

/**
 * Safe JNI bridge to `libmangaresample.so` for native C++17 speech-bubble detection,
 * BubbleMicroUNet v2 mask inference, Fast Guided Filter cutout, contour shadow, and
 * e-ink pure B&W moat composition.
 *
 * - Lazy-loads `mangaresample` with `UnsatisfiedLinkError` / `LinkageError` protection so
 *   pure-JVM tests or unsupported ABIs degrade safely instead of crashing.
 * - Shares a 4-byte native-order [ByteBuffer] carrying a monotonic `activeEpoch` checked
 *   every <= 64 rows in C++ for `< 1ms` cooperative cancellation via [bumpEpoch].
 */
internal object BubbleDetectorNative {
    private const val FLOATS_PER_BUBBLE = 6
    const val MICRO_UNET_ASSET_NAME = "bubble_micro_unet_v2.mabm"
    const val MICRO_UNET_EXPECTED_BYTES = 221_508
    const val MASK_SIDE = 256
    const val MASK_PIXELS = MASK_SIDE * MASK_SIDE

    private val modelLoadAttempted = AtomicBoolean(false)
    private val modelLoadLock = Any()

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

    @Volatile
    internal var isMicroUNetLoadedOverrideForTest: Boolean? = null

    @Volatile
    internal var predictMaskOverrideForTest: (
        (
            roiBitmap256: Bitmap,
            tapX256: Float,
            tapY256: Float,
            invertLuma: Boolean,
            allowModel: Boolean,
            jobEpoch: Int,
        ) -> BubbleMaskPrediction?
    )? = null

    @Volatile
    internal var predictMaskWithValidBoundsOverrideForTest: (
        (
            roiBitmap256: Bitmap,
            tapX256: Float,
            tapY256: Float,
            invertLuma: Boolean,
            allowModel: Boolean,
            jobEpoch: Int,
            validX0: Int,
            validY0: Int,
            validX1: Int,
            validY1: Int,
        ) -> BubbleMaskPrediction?
    )? = null

    @Volatile
    internal var applyGuidedCutoutOverrideForTest: (
        (
            guideUncoloredBitmap: Bitmap,
            foregroundBitmap: Bitmap,
            shadowBitmapOrNull: Bitmap?,
            mask256: FloatArray,
            maskLeft: Float,
            maskTop: Float,
            maskRight: Float,
            maskBottom: Float,
            guardMarginPx: Int,
            shadowOffsetY: Int,
            shadowBlurRadius: Int,
            einkMoatRadiusPx: Int,
            einkBorderRadiusPx: Int,
            einkMode: Boolean,
            isDarkBubble: Boolean,
            jobEpoch: Int,
        ) -> Boolean
    )? = null

    @Volatile
    internal var applyGuidedCutoutWithValidBoundsOverrideForTest: (
        (
            guideUncoloredBitmap: Bitmap,
            foregroundBitmap: Bitmap,
            shadowBitmapOrNull: Bitmap?,
            mask256: FloatArray,
            maskLeft: Float,
            maskTop: Float,
            maskRight: Float,
            maskBottom: Float,
            guardMarginPx: Int,
            shadowOffsetY: Int,
            shadowBlurRadius: Int,
            einkMoatRadiusPx: Int,
            einkBorderRadiusPx: Int,
            einkMode: Boolean,
            isDarkBubble: Boolean,
            validX0: Int,
            validY0: Int,
            validX1: Int,
            validY1: Int,
            jobEpoch: Int,
        ) -> Boolean
    )? = null

    @Volatile
    internal var releaseMicroUNetArenaOverrideForTest: (() -> Unit)? = null

    val isNativeAvailable: Boolean
        get() = nativeAvailableOverrideForTest ?: nativeLoaded

    val isMicroUNetLoaded: Boolean
        get() {
            isMicroUNetLoadedOverrideForTest?.let { return it }
            if (!isNativeAvailable) return false
            return try {
                isMicroUNetLoadedNative()
            } catch (_: UnsatisfiedLinkError) {
                false
            } catch (_: LinkageError) {
                false
            }
        }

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

    /**
     * Loads and validates `bubble_micro_unet_v2.mabm` into the native process-wide singleton.
     * Silently returns `false` on `eink` builds (where the asset is intentionally excluded) or
     * when native libraries are unavailable.
     */
    fun loadMicroUNetBytes(modelBytes: ByteArray): Boolean {
        if (modelBytes.size != MICRO_UNET_EXPECTED_BYTES) return false
        if (!isNativeAvailable) return false
        return try {
            loadMicroUNetNative(modelBytes)
        } catch (_: UnsatisfiedLinkError) {
            false
        } catch (_: LinkageError) {
            false
        }
    }

    /**
     * Lazy single-attempt loader reading `assets/bubble_micro_unet_v2.mabm` on `standard` builds.
     * Safely ignores `FileNotFoundException` on `eink` variants so fallback stays 0ms and silent.
     */
    fun ensureMicroUNetLoadedFromAssets(context: Context): Boolean {
        if (isMicroUNetLoaded) return true
        if (!isNativeAvailable) return false
        if (modelLoadAttempted.get()) return isMicroUNetLoaded
        synchronized(modelLoadLock) {
            if (isMicroUNetLoaded) return true
            if (modelLoadAttempted.get()) return false
            modelLoadAttempted.set(true)
            val bytes = try {
                context.assets.open(MICRO_UNET_ASSET_NAME).use { it.readBytes() }
            } catch (_: FileNotFoundException) {
                return false
            } catch (_: Exception) {
                return false
            }
            return loadMicroUNetBytes(bytes)
        }
    }

    /**
     * Runs 256x256 bubble mask prediction via BubbleMicroUNet (when `allowModel == true` and
     * loaded) or the upgraded classic CV zero-weight fallback kernel.
     */
    fun predictBubbleMask256(
        roiBitmap256: Bitmap,
        tapX256: Float,
        tapY256: Float,
        invertLuma: Boolean = false,
        allowModel: Boolean = true,
        jobEpoch: Int = activeEpoch,
        validX0: Int = 0,
        validY0: Int = 0,
        validX1: Int = MASK_SIDE,
        validY1: Int = MASK_SIDE,
    ): BubbleMaskPrediction? {
        if (roiBitmap256.isRecycled || roiBitmap256.width != MASK_SIDE || roiBitmap256.height != MASK_SIDE) {
            return null
        }
        if (isEpochCancelled(jobEpoch)) return null

        val vx0 = validX0.coerceIn(0, MASK_SIDE)
        val vy0 = validY0.coerceIn(0, MASK_SIDE)
        val vx1 = validX1.coerceIn(vx0, MASK_SIDE)
        val vy1 = validY1.coerceIn(vy0, MASK_SIDE)

        predictMaskWithValidBoundsOverrideForTest?.let { override ->
            return override(roiBitmap256, tapX256, tapY256, invertLuma, allowModel, jobEpoch, vx0, vy0, vx1, vy1)
        }
        predictMaskOverrideForTest?.let { override ->
            return override(roiBitmap256, tapX256, tapY256, invertLuma, allowModel, jobEpoch)
        }

        if (vx1 <= vx0 || vy1 <= vy0) return null
        if (!isNativeAvailable) return null
        if (!isCompatibleBitmap(roiBitmap256)) return null

        val outMask = FloatArray(MASK_PIXELS)
        val outBounds = IntArray(6)
        val mode = try {
            predictBubbleMask256Native(
                roiBitmap256 = roiBitmap256,
                tapX256 = tapX256,
                tapY256 = tapY256,
                invertLuma = invertLuma,
                allowModel = allowModel,
                validX0 = vx0,
                validY0 = vy0,
                validX1 = vx1,
                validY1 = vy1,
                epochDirectBuf = epochDirectBuf,
                jobEpoch = jobEpoch,
                outMask256 = outMask,
                outBounds6 = outBounds,
            )
        } catch (_: UnsatisfiedLinkError) {
            return null
        } catch (_: LinkageError) {
            return null
        }

        if (mode <= 0 || isEpochCancelled(jobEpoch)) return null
        return BubbleMaskPrediction(
            mask256 = outMask,
            minX = outBounds[0],
            minY = outBounds[1],
            maxX = outBounds[2],
            maxY = outBounds[3],
            area = outBounds[4],
            usedMicroUNet = (mode == 1),
            isDarkBubble = (outBounds[5] != 0),
        )
    }

    /**
     * Runs Fast Guided Filter (`r=4, eps=1e-3`) strictly using [guideUncoloredBitmap] as guide,
     * writes snapped premultiplied alpha into [foregroundBitmap] (guaranteed `alpha == 0` outside
     * bubble silhouette), and generates either [shadowBitmapOrNull] (color screen, 3-pass separable
     * box shadow) or pure B&W `#FFFFFF` moat + `#000000` outline (`einkMode == true`).
     */
    fun applyGuidedStickerCutout(
        guideUncoloredBitmap: Bitmap,
        foregroundBitmap: Bitmap,
        shadowBitmapOrNull: Bitmap?,
        mask256: FloatArray,
        maskLeft: Float,
        maskTop: Float,
        maskRight: Float,
        maskBottom: Float,
        guardMarginPx: Int,
        shadowOffsetY: Int,
        shadowBlurRadius: Int,
        einkMoatRadiusPx: Int = 4,
        einkBorderRadiusPx: Int = 2,
        einkMode: Boolean = false,
        isDarkBubble: Boolean = false,
        jobEpoch: Int = activeEpoch,
        validX0: Int = 0,
        validY0: Int = 0,
        validX1: Int = foregroundBitmap.width,
        validY1: Int = foregroundBitmap.height,
    ): Boolean {
        if (guideUncoloredBitmap.isRecycled || foregroundBitmap.isRecycled) return false
        if (mask256.size < MASK_PIXELS) return false
        if (isEpochCancelled(jobEpoch)) return false

        val vx0 = validX0.coerceIn(0, foregroundBitmap.width)
        val vy0 = validY0.coerceIn(0, foregroundBitmap.height)
        val vx1 = validX1.coerceIn(vx0, foregroundBitmap.width)
        val vy1 = validY1.coerceIn(vy0, foregroundBitmap.height)

        applyGuidedCutoutWithValidBoundsOverrideForTest?.let { override ->
            return override(
                guideUncoloredBitmap,
                foregroundBitmap,
                shadowBitmapOrNull,
                mask256,
                maskLeft,
                maskTop,
                maskRight,
                maskBottom,
                guardMarginPx,
                shadowOffsetY,
                shadowBlurRadius,
                einkMoatRadiusPx,
                einkBorderRadiusPx,
                einkMode,
                isDarkBubble,
                vx0,
                vy0,
                vx1,
                vy1,
                jobEpoch,
            )
        }
        applyGuidedCutoutOverrideForTest?.let { override ->
            return override(
                guideUncoloredBitmap,
                foregroundBitmap,
                shadowBitmapOrNull,
                mask256,
                maskLeft,
                maskTop,
                maskRight,
                maskBottom,
                guardMarginPx,
                shadowOffsetY,
                shadowBlurRadius,
                einkMoatRadiusPx,
                einkBorderRadiusPx,
                einkMode,
                isDarkBubble,
                jobEpoch,
            )
        }

        if (vx1 <= vx0 || vy1 <= vy0) return false
        if (!isNativeAvailable) return false
        if (!isCompatibleBitmap(guideUncoloredBitmap) || !isCompatibleBitmap(foregroundBitmap)) return false
        if (!einkMode && shadowBitmapOrNull != null && !isCompatibleBitmap(shadowBitmapOrNull)) return false

        return try {
            applyGuidedStickerCutoutNative(
                guideUncoloredBitmap = guideUncoloredBitmap,
                foregroundBitmap = foregroundBitmap,
                shadowBitmapOrNull = if (einkMode) null else shadowBitmapOrNull,
                mask256 = mask256,
                maskLeft = maskLeft,
                maskTop = maskTop,
                maskRight = maskRight,
                maskBottom = maskBottom,
                guardMarginPx = guardMarginPx,
                shadowOffsetY = shadowOffsetY,
                shadowBlurRadius = shadowBlurRadius,
                einkMoatRadiusPx = einkMoatRadiusPx,
                einkBorderRadiusPx = einkBorderRadiusPx,
                einkMode = einkMode,
                isDarkBubble = isDarkBubble,
                validX0 = vx0,
                validY0 = vy0,
                validX1 = vx1,
                validY1 = vy1,
                epochDirectBuf = epochDirectBuf,
                jobEpoch = jobEpoch,
            )
        } catch (_: UnsatisfiedLinkError) {
            false
        } catch (_: LinkageError) {
            false
        }
    }

    /**
     * Atomically cancels any in-flight MicroUNet forward pass and releases the reusable native
     * inference arena heap back to `0 B` (Rev44-P2-4 lifecycle / trim-memory / circuit-breaker hook).
     */
    fun releaseMicroUNetArena() {
        releaseMicroUNetArenaOverrideForTest?.let { override ->
            override()
            return
        }
        if (!isNativeAvailable) return
        try {
            releaseMicroUNetArenaNative()
        } catch (_: UnsatisfiedLinkError) {
            // Ignore when native library is unavailable.
        } catch (_: LinkageError) {
            // Ignore when native library is unavailable.
        }
    }

    internal fun resetTestOverrides() {
        nativeAvailableOverrideForTest = null
        detectPageOverrideForTest = null
        detectLocalOverrideForTest = null
        isMicroUNetLoadedOverrideForTest = null
        predictMaskOverrideForTest = null
        predictMaskWithValidBoundsOverrideForTest = null
        applyGuidedCutoutOverrideForTest = null
        applyGuidedCutoutWithValidBoundsOverrideForTest = null
        releaseMicroUNetArenaOverrideForTest = null
        modelLoadAttempted.set(false)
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

    private external fun loadMicroUNetNative(modelBytes: ByteArray): Boolean

    private external fun isMicroUNetLoadedNative(): Boolean

    private external fun releaseMicroUNetArenaNative()

    private external fun predictBubbleMask256Native(
        roiBitmap256: Bitmap,
        tapX256: Float,
        tapY256: Float,
        invertLuma: Boolean,
        allowModel: Boolean,
        validX0: Int,
        validY0: Int,
        validX1: Int,
        validY1: Int,
        epochDirectBuf: ByteBuffer,
        jobEpoch: Int,
        outMask256: FloatArray,
        outBounds6: IntArray,
    ): Int

    private external fun applyGuidedStickerCutoutNative(
        guideUncoloredBitmap: Bitmap,
        foregroundBitmap: Bitmap,
        shadowBitmapOrNull: Bitmap?,
        mask256: FloatArray,
        maskLeft: Float,
        maskTop: Float,
        maskRight: Float,
        maskBottom: Float,
        guardMarginPx: Int,
        shadowOffsetY: Int,
        shadowBlurRadius: Int,
        einkMoatRadiusPx: Int,
        einkBorderRadiusPx: Int,
        einkMode: Boolean,
        isDarkBubble: Boolean,
        validX0: Int,
        validY0: Int,
        validX1: Int,
        validY1: Int,
        epochDirectBuf: ByteBuffer,
        jobEpoch: Int,
    ): Boolean
}
