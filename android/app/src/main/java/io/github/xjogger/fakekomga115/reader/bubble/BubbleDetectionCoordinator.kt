/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */
package io.github.xjogger.fakekomga115.reader.bubble

import android.app.ActivityManager
import android.content.Context
import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Matrix
import android.graphics.Paint
import android.graphics.Rect
import android.graphics.RectF
import android.util.LruCache
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.model.BubbleDisplayStyle
import io.github.xjogger.fakekomga115.reader.model.BubbleTriggerMode
import io.github.xjogger.fakekomga115.reader.model.ReaderBubbleConfig
import io.github.xjogger.fakekomga115.reader.viewer.RetainedBitmap
import io.github.xjogger.fakekomga115.reader.viewer.ViewerStripTileSlice
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import tachiyomi.decoder.ImageDecoder
import java.io.InputStream
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicLong
import kotlin.math.ceil
import kotlin.math.floor
import kotlin.math.max
import kotlin.math.min
import kotlin.math.roundToInt

/**
 * Hardware / memory capability tier for speech-bubble detection and high-res cropping.
 */
internal enum class BubbleBudgetTier {
    /** `< 512 MiB` device RAM: session circuit breaker tripped immediately, feature disabled. */
    DISABLED_INSUFFICIENT_RAM,

    /** `isLowRamDevice` or `< 1 GiB` RAM: local-only (`maxWorkingSide = 256`), memory-bitmap crop only. */
    LOW_RAM_LOCAL_ONLY,

    /** E-ink mode: `maxWorkingSide = 768`, strictly on-demand with zero background pre-scan. */
    EINK_ON_DEMAND,

    /** Modern device: `maxWorkingSide = 960`, local fast pass + background full-page refinement + HD cached decodeRegion. */
    STANDARD,
}

internal data class BubbleRuntimeBudget(
    val tier: BubbleBudgetTier,
    val maxWorkingSide: Int,
    val localWorkingSide: Int,
    val localOnly: Boolean,
    val allowFullPageRefinement: Boolean,
    val allowHighResDecodeRegion: Boolean,
    val allowBackgroundPrescan: Boolean,
    val enabled: Boolean = tier != BubbleBudgetTier.DISABLED_INSUFFICIENT_RAM,
) {
    companion object {
        const val MIN_RAM_BYTES: Long = 512L * 1024L * 1024L
        const val LOW_RAM_BYTES: Long = 1024L * 1024L * 1024L

        val STANDARD = resolve(totalMemBytes = 4L * LOW_RAM_BYTES, isLowRamDevice = false, einkMode = false)
        val EINK = resolve(totalMemBytes = 2L * LOW_RAM_BYTES, isLowRamDevice = false, einkMode = true)
        val LOW_RAM = resolve(totalMemBytes = 768L * 1024L * 1024L, isLowRamDevice = true, einkMode = false)
        val DISABLED = resolve(totalMemBytes = 256L * 1024L * 1024L, isLowRamDevice = true, einkMode = false)

        fun resolve(
            totalMemBytes: Long,
            isLowRamDevice: Boolean,
            einkMode: Boolean,
        ): BubbleRuntimeBudget = when {
            totalMemBytes in 1L until MIN_RAM_BYTES -> BubbleRuntimeBudget(
                tier = BubbleBudgetTier.DISABLED_INSUFFICIENT_RAM,
                maxWorkingSide = 0,
                localWorkingSide = 0,
                localOnly = true,
                allowFullPageRefinement = false,
                allowHighResDecodeRegion = false,
                allowBackgroundPrescan = false,
                enabled = false,
            )
            isLowRamDevice || (totalMemBytes in MIN_RAM_BYTES until LOW_RAM_BYTES) -> BubbleRuntimeBudget(
                tier = BubbleBudgetTier.LOW_RAM_LOCAL_ONLY,
                maxWorkingSide = 256,
                localWorkingSide = 256,
                localOnly = true,
                allowFullPageRefinement = false,
                allowHighResDecodeRegion = false,
                allowBackgroundPrescan = false,
                enabled = true,
            )
            einkMode -> BubbleRuntimeBudget(
                tier = BubbleBudgetTier.EINK_ON_DEMAND,
                maxWorkingSide = 768,
                localWorkingSide = 768,
                localOnly = false,
                allowFullPageRefinement = true,
                allowHighResDecodeRegion = true,
                allowBackgroundPrescan = false,
                enabled = true,
            )
            else -> BubbleRuntimeBudget(
                tier = BubbleBudgetTier.STANDARD,
                maxWorkingSide = 960,
                localWorkingSide = 768,
                localOnly = false,
                allowFullPageRefinement = true,
                allowHighResDecodeRegion = true,
                allowBackgroundPrescan = true,
                enabled = true,
            )
        }

        fun fromContext(context: Context, einkMode: Boolean): BubbleRuntimeBudget {
            val am = runCatching {
                context.getSystemService(Context.ACTIVITY_SERVICE) as? ActivityManager
            }.getOrNull()
            if (am == null) {
                return resolve(totalMemBytes = 0L, isLowRamDevice = false, einkMode = einkMode)
            }
            val info = ActivityManager.MemoryInfo()
            runCatching { am.getMemoryInfo(info) }
            val lowRam = runCatching { am.isLowRamDevice }.getOrDefault(false)
            return resolve(
                totalMemBytes = info.totalMem,
                isLowRamDevice = lowRam,
                einkMode = einkMode,
            )
        }
    }
}

/**
 * Self-contained tap / long-press payload passed by viewer adapters (PagerViewer / WebtoonViewer)
 * without coupling this module to viewer internals.
 */
internal data class BubbleTapHit(
    val book: ReaderBook,
    val page: ReaderPage,
    val slotKey: BubblePageSlotKey,
    /** Effective logical page coordinate of the gesture (Layer 2). */
    val effectiveX: Float,
    val effectiveY: Float,
    /** Rendered page content box in viewport px (Layer 3). */
    val contentRectPx: RectF,
    val viewportWidthPx: Int,
    val viewportHeightPx: Int,
    val density: Float = 1f,
    val safeInsetsPx: Rect = Rect(),
    /** Current manual page zoom ratio (`scale / minScale`). `>= 1.65f` bypasses single-tap bubble interception. */
    val currentZoomRatio: Float = 1f,
    /** Optional unrotated sub-region in decoder space (split spread / cropped half). */
    val sourceRegion: Rect? = null,
    val readingDirection: BubbleReadingDirection = BubbleReadingDirection.RTL,
    val invertLuma: Boolean = false,
    /** Optional ref-counted lease to the currently displayed page bitmap (zero re-download). */
    val displayBitmap: RetainedBitmap? = null,
    /** Optional resident WebtoonViewer strip tiles for seamless cross-tile bubble stitching. */
    val stripTiles: List<ViewerStripTileSlice> = emptyList(),
)

/**
 * Result of 256x256 MicroUNet / classic CV mask prediction over an adaptive square ROI.
 */
internal data class NaturalStickerMaskData(
    val mask256: FloatArray,
    val roiEffective: RectF,
    val tightEffective: RectF,
    val usedMicroUNet: Boolean,
)

/**
 * Composed die-cut sticker layers:
 * - [foreground]: color-graded (API 26-32) or uncolored (API 33+ AGSL) premultiplied RGBA
 *   with guided-filter snapped alpha (strictly `alpha == 0` outside silhouette), OR pure
 *   B&W `#FFFFFF` moat + `#000000` outline in e-ink mode.
 * - [shadow]: independent pure-black translucent 3-pass box-blur contour shadow (color mode
 *   only; strictly `null` in e-ink mode, NEVER attached to AGSL `RenderEffect`).
 */
internal data class NaturalStickerBitmaps(
    val foreground: Bitmap,
    val shadow: Bitmap?,
)

/**
 * Immutable UI snapshot consumed by [io.github.xjogger.fakekomga115.reader.ui.ReaderBubbleMagnifierOverlay]
 * and [io.github.xjogger.fakekomga115.reader.ui.NaturalBubbleStickerOverlay].
 */
internal data class BubblePopupState(
    val sessionId: Long,
    val slotKey: BubblePageSlotKey,
    val bubbles: List<BubbleCandidate>,
    val currentIndex: Int,
    val localOnly: Boolean,
    val triggerMode: BubbleTriggerMode,
    /** `0f` = Auto (`1.95x` dynamic), `2.5f` = fixed `2.5x`. */
    val activeZoom: Float,
    val sourceRectDp: RectF,
    val scaleResult: BubblePopupScaleResult,
    val placementResult: BubblePopupPlacementResult,
    val cropBitmap: Bitmap?,
    val isRefining: Boolean = false,
    val isHighResCrop: Boolean = false,
    val displayStyle: BubbleDisplayStyle = BubbleDisplayStyle.NATURAL_STICKER,
    val stickerPlacement: InPlaceStickerPlacement? = null,
    val stickerForegroundBitmap: Bitmap? = null,
    val stickerShadowBitmap: Bitmap? = null,
) {
    val currentBubble: BubbleCandidate
        get() = bubbles[currentIndex.coerceIn(0, bubbles.lastIndex)]

    val isAutoZoom: Boolean
        get() = !activeZoom.isFinite() || activeZoom <= 0f

    val canStepPrevious: Boolean
        get() = !localOnly && currentIndex > 0

    val canStepNext: Boolean
        get() = !localOnly && currentIndex < bubbles.lastIndex
}

/**
 * Coordinates zero-secondary-streaming bubble detection, pure-geometry LRU caching,
 * hardware-budgeted cropping, and session-level OOM/LinkageError circuit breaking.
 *
 * Strictly forbids any network / HTTP / uncached archive fetch: reads pixels ONLY from
 * a leased [RetainedBitmap] or an already-cached local stream supplied via [openCachedOnly].
 */
internal class BubbleDetectionCoordinator(
    private val openCachedOnly: suspend (ReaderBook, ReaderPage) -> InputStream?,
    val budget: BubbleRuntimeBudget = BubbleRuntimeBudget.STANDARD,
    private val detectorProvider: () -> BubbleDetectorProvider = BubbleDetectorRegistry::active,
    private val workerDispatcher: CoroutineDispatcher = Dispatchers.Default.limitedParallelism(1),
    private val ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
    cacheCapacity: Int = DEFAULT_CACHE_CAPACITY,
    private val decodeRegionCrop: (
        (
            stream: InputStream,
            decoderRegion: Rect,
            cropBorders: Boolean,
            rotation: Int,
            targetW: Int,
            targetH: Int,
        ) -> Bitmap?
    )? = null,
    @Volatile var colorizeCropBitmap: ((Bitmap) -> Unit)? = null,
    @Volatile var applyStickerRgbaTint: ((Bitmap) -> Unit)? = null,
    val einkMode: Boolean = budget.tier == BubbleBudgetTier.EINK_ON_DEMAND,
    private val loadMicroUNetModel: (suspend () -> Boolean)? = null,
    private val onCircuitBreakerTripped: ((String) -> Unit)? = null,
) {
    /** Pure geometry cache only — NEVER stores any [Bitmap] reference. */
    private val geometryCache = LruCache<String, List<BubbleCandidate>>(max(1, cacheCapacity))

    private val circuitBroken = AtomicBoolean(!budget.enabled)
    private val circuitNotified = AtomicBoolean(false)
    private val modelLoadAttempted = AtomicBoolean(false)

    val isCircuitBroken: Boolean
        get() = circuitBroken.get()

    internal fun shouldUseMicroUNet(): Boolean =
        !einkMode && !budget.localOnly && budget.tier == BubbleBudgetTier.STANDARD

    internal fun canUseNativeStickerPipeline(): Boolean =
        BubbleDetectorNative.isNativeAvailable || BubbleDetectorNative.predictMaskOverrideForTest != null

    /**
     * Lazily loads `bubble_micro_unet_v1.mabm` on `standard` non-low-RAM builds once.
     * Strictly no-op on `eink` edition and `LOW_RAM_LOCAL_ONLY` tier (0ms classic CV fallback).
     */
    suspend fun ensureMicroUNetLoadedIfEligible(): Boolean {
        if (isCircuitBroken || !shouldUseMicroUNet()) return false
        if (BubbleDetectorNative.isMicroUNetLoaded) return true
        val loader = loadMicroUNetModel ?: return false
        if (!modelLoadAttempted.compareAndSet(false, true)) {
            return BubbleDetectorNative.isMicroUNetLoaded
        }
        return withContext(ioDispatcher) {
            try {
                loader()
            } catch (cancel: CancellationException) {
                modelLoadAttempted.set(false)
                throw cancel
            } catch (oom: OutOfMemoryError) {
                tripCircuitBreaker(oom)
                false
            } catch (link: LinkageError) {
                tripCircuitBreaker(link)
                false
            } catch (_: Exception) {
                false
            }
        }
    }

    internal fun notifyCircuitBrokenIfNeeded() {
        if (circuitBroken.get() && circuitNotified.compareAndSet(false, true)) {
            val message = if (!budget.enabled) {
                MSG_INSUFFICIENT_RAM
            } else {
                MSG_RUNTIME_DEGRADED
            }
            onCircuitBreakerTripped?.invoke(message)
        }
    }

    internal fun tripCircuitBreaker(reason: Throwable? = null) {
        circuitBroken.set(true)
        BubbleDetectorNative.bumpEpoch()
        geometryCache.evictAll()
        if (circuitNotified.compareAndSet(false, true)) {
            val message = when (reason) {
                is OutOfMemoryError -> MSG_OOM_DEGRADED
                is LinkageError -> MSG_NATIVE_UNAVAILABLE
                else -> MSG_RUNTIME_DEGRADED
            }
            onCircuitBreakerTripped?.invoke(message)
        }
    }

    fun cacheTokenFor(slotKey: BubblePageSlotKey): String {
        val provider = detectorProvider()
        return slotKey.toSourceToken(provider.id, provider.version)
    }

    fun getCachedBubbles(slotKey: BubblePageSlotKey): List<BubbleCandidate>? {
        if (isCircuitBroken) return null
        return geometryCache.get(cacheTokenFor(slotKey))
    }

    fun putCachedBubbles(slotKey: BubblePageSlotKey, bubbles: List<BubbleCandidate>) {
        if (isCircuitBroken) return
        geometryCache.put(cacheTokenFor(slotKey), bubbles)
    }

    fun clearCache() {
        geometryCache.evictAll()
    }

    /**
     * Runs a fast local ROI bubble scan around the tap point on the leased [RetainedBitmap].
     * Uses `detectPage` with a bounded ROI (no synthetic blank-area fallback box) so tapping
     * blank background cleanly misses and passes through to page turns.
     */
    suspend fun detectFastRoi(hit: BubbleTapHit, jobEpoch: Int): List<BubbleCandidate>? {
        if (isCircuitBroken) return null
        val display = hit.displayBitmap ?: return null
        val provider = detectorProvider()
        return withContext(workerDispatcher) {
            try {
                display.withBitmap { bitmap ->
                    if (BubbleDetectorNative.isEpochCancelled(jobEpoch)) return@withBitmap null
                    val roi = BubbleGeometry.computeLocalSearchRoi(
                        tapEffectiveX = hit.effectiveX,
                        tapEffectiveY = hit.effectiveY,
                        effectiveW = hit.slotKey.effectiveW,
                        effectiveH = hit.slotKey.effectiveH,
                        bitmapW = bitmap.width,
                        bitmapH = bitmap.height,
                    )
                    provider.detectPage(
                        bitmap = bitmap,
                        logicalWidth = hit.slotKey.effectiveW.toFloat(),
                        logicalHeight = hit.slotKey.effectiveH.toFloat(),
                        roi = roi,
                        maxWorkingSide = budget.localWorkingSide,
                        readingDirection = hit.readingDirection,
                        invertLuma = hit.invertLuma,
                        jobEpoch = jobEpoch,
                    )
                }
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (oom: OutOfMemoryError) {
                tripCircuitBreaker(oom)
                null
            } catch (link: LinkageError) {
                tripCircuitBreaker(link)
                null
            } catch (_: Exception) {
                null
            }
        }
    }

    /**
     * Runs local seed detection around the tap point (for `LONG_PRESS_BUBBLE` fallback or
     * text-cluster recovery).
     */
    suspend fun detectLocalSeed(hit: BubbleTapHit, jobEpoch: Int): BubbleCandidate? {
        if (isCircuitBroken) return null
        val display = hit.displayBitmap ?: return null
        val provider = detectorProvider()
        return withContext(workerDispatcher) {
            try {
                display.withBitmap { bitmap ->
                    if (BubbleDetectorNative.isEpochCancelled(jobEpoch)) return@withBitmap null
                    provider.detectLocal(
                        bitmap = bitmap,
                        logicalWidth = hit.slotKey.effectiveW.toFloat(),
                        logicalHeight = hit.slotKey.effectiveH.toFloat(),
                        tapX = hit.effectiveX,
                        tapY = hit.effectiveY,
                        maxWorkingSide = budget.localWorkingSide,
                        invertLuma = hit.invertLuma,
                        jobEpoch = jobEpoch,
                    )
                }
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (oom: OutOfMemoryError) {
                tripCircuitBreaker(oom)
                null
            } catch (link: LinkageError) {
                tripCircuitBreaker(link)
                null
            } catch (_: Exception) {
                null
            }
        }
    }

    /**
     * Runs full-page bubble detection on the leased [RetainedBitmap] and populates the pure-geometry
     * 32-entry LRU cache on success. Respects [BubbleRuntimeBudget.allowFullPageRefinement].
     */
    suspend fun detectFullPage(hit: BubbleTapHit, jobEpoch: Int): List<BubbleCandidate>? {
        if (isCircuitBroken || !budget.allowFullPageRefinement) return null
        val provider = detectorProvider()
        val token = hit.slotKey.toSourceToken(provider.id, provider.version)
        geometryCache.get(token)?.let { return it }

        val display = hit.displayBitmap ?: return null
        return withContext(workerDispatcher) {
            try {
                val detected = display.withBitmap { bitmap ->
                    if (BubbleDetectorNative.isEpochCancelled(jobEpoch)) return@withBitmap null
                    provider.detectPage(
                        bitmap = bitmap,
                        logicalWidth = hit.slotKey.effectiveW.toFloat(),
                        logicalHeight = hit.slotKey.effectiveH.toFloat(),
                        roi = null,
                        maxWorkingSide = budget.maxWorkingSide,
                        readingDirection = hit.readingDirection,
                        invertLuma = hit.invertLuma,
                        jobEpoch = jobEpoch,
                    )
                } ?: return@withContext null

                if (BubbleDetectorNative.isEpochCancelled(jobEpoch) || isCircuitBroken) {
                    return@withContext null
                }
                if (detectorProvider().let { hit.slotKey.toSourceToken(it.id, it.version) } == token) {
                    geometryCache.put(token, detected)
                }
                detected
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (oom: OutOfMemoryError) {
                tripCircuitBreaker(oom)
                null
            } catch (link: LinkageError) {
                tripCircuitBreaker(link)
                null
            } catch (_: Exception) {
                null
            }
        }
    }

    /**
     * Produces a cropped mutable `ARGB_8888` bitmap directly from the leased in-memory
     * [RetainedBitmap], applying [colorizeCropBitmap] in-place before returning so the popup
     * first frame matches page colors with zero flicker.
     */
    fun cropFromDisplayBitmap(
        hit: BubbleTapHit,
        bubble: BubbleCandidate,
        scaleResult: BubblePopupScaleResult,
    ): Bitmap? {
        if (isCircuitBroken) return null
        val display = hit.displayBitmap ?: return null
        val cropRect = BubbleGeometry.computeBubbleCropRect(
            bubble = bubble,
            effectiveW = hit.slotKey.effectiveW,
            effectiveH = hit.slotKey.effectiveH,
        ) ?: return null

        return try {
            display.withBitmap { source ->
                if (source.isRecycled || source.width <= 0 || source.height <= 0) return@withBitmap null
                val srcRect = BubbleGeometry.effectiveRectToBitmapRect(
                    crop = cropRect,
                    effectiveW = hit.slotKey.effectiveW,
                    effectiveH = hit.slotKey.effectiveH,
                    bitmapW = source.width,
                    bitmapH = source.height,
                )
                if (srcRect.isEmpty) return@withBitmap null
                val outW = scaleResult.canvasWidthPx.coerceIn(1, BubbleGeometry.MAX_CANVAS_LONG_SIDE_PX)
                val outH = scaleResult.canvasHeightPx.coerceIn(1, BubbleGeometry.MAX_CANVAS_LONG_SIDE_PX)
                val output = Bitmap.createBitmap(outW, outH, Bitmap.Config.ARGB_8888)
                try {
                    val canvas = Canvas(output)
                    canvas.drawColor(Color.WHITE)
                    val paint = Paint(Paint.FILTER_BITMAP_FLAG or Paint.DITHER_FLAG)
                    canvas.drawBitmap(source, srcRect, Rect(0, 0, outW, outH), paint)
                    colorizeCropBitmap?.invoke(output)
                    output
                } catch (t: Throwable) {
                    output.recycle()
                    throw t
                }
            }
        } catch (oom: OutOfMemoryError) {
            tripCircuitBreaker(oom)
            null
        } catch (link: LinkageError) {
            tripCircuitBreaker(link)
            null
        } catch (_: Exception) {
            null
        }
    }

    /**
     * Decodes a print-grade HD crop solely from an already-cached local stream via [openCachedOnly].
     * Strictly skipped on Low-RAM devices (`!budget.allowHighResDecodeRegion`) and returns `null`
     * on cache miss without ever triggering a network fetch.
     */
    suspend fun cropFromCachedDisk(
        hit: BubbleTapHit,
        bubble: BubbleCandidate,
        scaleResult: BubblePopupScaleResult,
    ): Bitmap? {
        if (isCircuitBroken || !budget.allowHighResDecodeRegion) return null
        val cropRect = BubbleGeometry.computeBubbleCropRect(
            bubble = bubble,
            effectiveW = hit.slotKey.effectiveW,
            effectiveH = hit.slotKey.effectiveH,
        ) ?: return null
        val decoderRegion = BubbleGeometry.effectiveCropToDecoderRegion(
            crop = cropRect,
            sourceRegion = hit.sourceRegion,
            effectiveW = hit.slotKey.effectiveW,
            effectiveH = hit.slotKey.effectiveH,
            rotation = hit.slotKey.rotation,
        )
        if (decoderRegion.isEmpty) return null

        val outW = scaleResult.canvasWidthPx.coerceIn(1, BubbleGeometry.MAX_CANVAS_LONG_SIDE_PX)
        val outH = scaleResult.canvasHeightPx.coerceIn(1, BubbleGeometry.MAX_CANVAS_LONG_SIDE_PX)
        val cropBordersForDecoder = hit.slotKey.cropBorders && hit.sourceRegion == null

        return withContext(ioDispatcher) {
            val stream = try {
                openCachedOnly(hit.book, hit.page)
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (_: Exception) {
                null
            } ?: return@withContext null

            try {
                stream.use { input ->
                    val decoded = decodeRegionCrop?.invoke(
                        input,
                        decoderRegion,
                        cropBordersForDecoder,
                        hit.slotKey.rotation,
                        outW,
                        outH,
                    ) ?: defaultDecodeRegionCrop(
                        input = input,
                        cropRect = cropRect,
                        sourceRegion = hit.sourceRegion,
                        effectiveW = hit.slotKey.effectiveW,
                        effectiveH = hit.slotKey.effectiveH,
                        decoderRegion = decoderRegion,
                        cropBorders = cropBordersForDecoder,
                        rotation = hit.slotKey.rotation,
                        targetW = outW,
                        targetH = outH,
                    ) ?: return@withContext null

                    try {
                        colorizeCropBitmap?.invoke(decoded)
                        decoded
                    } catch (t: Throwable) {
                        decoded.recycle()
                        throw t
                    }
                }
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (oom: OutOfMemoryError) {
                tripCircuitBreaker(oom)
                null
            } catch (link: LinkageError) {
                tripCircuitBreaker(link)
                null
            } catch (_: Exception) {
                null
            }
        }
    }

    private fun defaultDecodeRegionCrop(
        input: InputStream,
        cropRect: Rect,
        sourceRegion: Rect?,
        effectiveW: Int,
        effectiveH: Int,
        decoderRegion: Rect,
        cropBorders: Boolean,
        rotation: Int,
        targetW: Int,
        targetH: Int,
    ): Bitmap? {
        val decoder = ImageDecoder.newInstance(input, cropBorders) ?: return null
        try {
            if (decoder.width <= 0 || decoder.height <= 0) return null
            val rot = BubbleGeometry.normalizeRotation(rotation)
            val expectedRawW = if (rot == 90 || rot == 270) effectiveH else effectiveW
            val expectedRawH = if (rot == 90 || rot == 270) effectiveW else effectiveH
            val resolvedRegion = if (sourceRegion == null &&
                (decoder.width != expectedRawW || decoder.height != expectedRawH)
            ) {
                BubbleGeometry.effectiveCropToDecoderRegion(
                    crop = cropRect,
                    sourceRegion = Rect(0, 0, decoder.width, decoder.height),
                    effectiveW = effectiveW,
                    effectiveH = effectiveH,
                    rotation = rot,
                )
            } else {
                decoderRegion
            }
            val clampedLeft = resolvedRegion.left.coerceIn(0, decoder.width - 1)
            val clampedTop = resolvedRegion.top.coerceIn(0, decoder.height - 1)
            val clamped = Rect(
                clampedLeft,
                clampedTop,
                max(clampedLeft + 1, resolvedRegion.right.coerceIn(0, decoder.width)),
                max(clampedTop + 1, resolvedRegion.bottom.coerceIn(0, decoder.height)),
            )
            if (clamped.isEmpty) return null

            var sample = 1
            while ((clamped.width() / sample > targetW * 2 && clamped.height() / sample > targetH * 2) ||
                (clamped.width().toLong() * clamped.height().toLong()) / (sample.toLong() * sample.toLong()) > MAX_HD_DECODE_PIXELS
            ) {
                sample *= 2
            }

            val raw = decoder.decode(clamped, sample) ?: return null
            var oriented = raw
            try {
                if (rot != 0) {
                    val matrix = Matrix().apply { setRotate(rot.toFloat()) }
                    oriented = Bitmap.createBitmap(raw, 0, 0, raw.width, raw.height, matrix, false)
                }
                val output = Bitmap.createBitmap(targetW, targetH, Bitmap.Config.ARGB_8888)
                try {
                    val canvas = Canvas(output)
                    canvas.drawColor(Color.WHITE)
                    val paint = Paint(Paint.FILTER_BITMAP_FLAG or Paint.DITHER_FLAG)
                    canvas.drawBitmap(
                        oriented,
                        Rect(0, 0, oriented.width, oriented.height),
                        Rect(0, 0, targetW, targetH),
                        paint,
                    )
                    return output
                } catch (t: Throwable) {
                    output.recycle()
                    throw t
                }
            } finally {
                if (oriented !== raw && !oriented.isRecycled) oriented.recycle()
                if (!raw.isRecycled) raw.recycle()
            }
        } finally {
            decoder.recycle()
        }
    }

    /**
     * Renders an uncolored effective-page rectangle [effectiveRect] (which may extend past
     * `[0, effectiveW] x [0, effectiveH]`; out-of-bounds areas are padded with pure white paper)
     * into an `outW x outH` ARGB_8888 bitmap using ONLY resident in-memory pixels.
     *
     * In long-strip Webtoon mode (`hit.stripTiles`), when [effectiveRect] spans across two
     * adjacent resident [ViewerStripTileSlice]s, acquires read leases on ALL intersecting
     * uncolored tiles simultaneously and stitches them at their exact vertical offsets so
     * cross-tile bubbles are never sliced in half. Falls back cleanly to `hit.displayBitmap`.
     */
    internal fun renderUncoloredEffectiveRegionFromMemory(
        hit: BubbleTapHit,
        effectiveRect: RectF,
        outW: Int,
        outH: Int,
    ): Bitmap? {
        if (isCircuitBroken || outW <= 0 || outH <= 0) return null
        val effW = hit.slotKey.effectiveW.toFloat()
        val effH = hit.slotKey.effectiveH.toFloat()
        if (effW <= 0f || effH <= 0f || effectiveRect.width() <= 0f || effectiveRect.height() <= 0f) {
            return null
        }

        // Try Webtoon cross-tile simultaneous read-lease stitching first when uncolored resident tiles cover the ROI.
        val stitched = stitchUncoloredWebtoonTiles(hit, effectiveRect, outW, outH)
        if (stitched != null) return stitched

        val display = hit.displayBitmap ?: return null
        return try {
            display.withBitmap { source ->
                if (source.isRecycled || source.width <= 0 || source.height <= 0) return@withBitmap null
                val interLeft = effectiveRect.left.coerceIn(0f, effW)
                val interTop = effectiveRect.top.coerceIn(0f, effH)
                val interRight = effectiveRect.right.coerceIn(interLeft, effW)
                val interBottom = effectiveRect.bottom.coerceIn(interTop, effH)
                if (interRight <= interLeft || interBottom <= interTop) return@withBitmap null

                val output = Bitmap.createBitmap(outW, outH, Bitmap.Config.ARGB_8888)
                try {
                    val canvas = Canvas(output)
                    canvas.drawColor(Color.WHITE)
                    val sx = source.width.toFloat() / effW
                    val sy = source.height.toFloat() / effH
                    val srcRect = Rect(
                        floor(interLeft * sx).toInt().coerceIn(0, source.width - 1),
                        floor(interTop * sy).toInt().coerceIn(0, source.height - 1),
                        ceil(interRight * sx).toInt().coerceIn(1, source.width),
                        ceil(interBottom * sy).toInt().coerceIn(1, source.height),
                    )
                    val dstScaleX = outW.toFloat() / effectiveRect.width()
                    val dstScaleY = outH.toFloat() / effectiveRect.height()
                    val dstRect = RectF(
                        (interLeft - effectiveRect.left) * dstScaleX,
                        (interTop - effectiveRect.top) * dstScaleY,
                        (interRight - effectiveRect.left) * dstScaleX,
                        (interBottom - effectiveRect.top) * dstScaleY,
                    )
                    val paint = Paint(Paint.FILTER_BITMAP_FLAG or Paint.DITHER_FLAG)
                    canvas.drawBitmap(source, srcRect, dstRect, paint)
                    output
                } catch (t: Throwable) {
                    output.recycle()
                    throw t
                }
            }
        } catch (oom: OutOfMemoryError) {
            tripCircuitBreaker(oom)
            null
        } catch (link: LinkageError) {
            tripCircuitBreaker(link)
            null
        } catch (_: Exception) {
            null
        }
    }

    private fun stitchUncoloredWebtoonTiles(
        hit: BubbleTapHit,
        effectiveRect: RectF,
        outW: Int,
        outH: Int,
    ): Bitmap? {
        if (hit.stripTiles.isEmpty()) return null
        val effW = hit.slotKey.effectiveW.toFloat()
        val effH = hit.slotKey.effectiveH.toFloat()
        val reqTop = effectiveRect.top.coerceIn(0f, effH)
        val reqBottom = effectiveRect.bottom.coerceIn(reqTop, effH)
        val reqLeft = effectiveRect.left.coerceIn(0f, effW)
        val reqRight = effectiveRect.right.coerceIn(reqLeft, effW)
        if (reqBottom <= reqTop || reqRight <= reqLeft) return null

        val intersecting = ArrayList<ViewerStripTileSlice>(2)
        for (tile in hit.stripTiles) {
            if (tile.isColored || tile.retained.isOwnerReleased) continue
            if (tile.effectiveBottom > reqTop && tile.effectiveTop < reqBottom) {
                intersecting.add(tile)
            }
        }
        if (intersecting.isEmpty()) return null

        // Verify contiguous vertical coverage across intersecting resident tiles.
        intersecting.sortBy { it.effectiveTop }
        var coveredUntil = reqTop
        for (tile in intersecting) {
            if (tile.effectiveTop > coveredUntil + 2f) return null
            if (tile.effectiveBottom > coveredUntil) {
                coveredUntil = tile.effectiveBottom
            }
        }
        if (coveredUntil + 2f < reqBottom) return null

        // Simultaneously acquire read leases on ALL intersecting tiles before drawing.
        val leased = ArrayList<Pair<ViewerStripTileSlice, Bitmap>>(intersecting.size)
        try {
            for (tile in intersecting) {
                val bmp = tile.retained.tryAcquireLease() ?: return null
                leased.add(tile to bmp)
            }
            val output = Bitmap.createBitmap(outW, outH, Bitmap.Config.ARGB_8888)
            try {
                val canvas = Canvas(output)
                canvas.drawColor(Color.WHITE)
                val paint = Paint(Paint.FILTER_BITMAP_FLAG or Paint.DITHER_FLAG)
                val dstScaleX = outW.toFloat() / effectiveRect.width()
                val dstScaleY = outH.toFloat() / effectiveRect.height()

                for ((tile, bmp) in leased) {
                    if (bmp.isRecycled || bmp.width <= 0 || bmp.height <= 0) {
                        output.recycle()
                        return null
                    }
                    val bandTop = max(reqTop, tile.effectiveTop)
                    val bandBottom = min(reqBottom, tile.effectiveBottom)
                    if (bandBottom <= bandTop) continue

                    val tileSpanH = max(1f, tile.bitmapEffectiveBottom - tile.bitmapEffectiveTop)
                    val srcLeft = floor(reqLeft * bmp.width / effW).toInt().coerceIn(0, bmp.width - 1)
                    val srcRight = max(srcLeft + 1, ceil(reqRight * bmp.width / effW).toInt().coerceIn(1, bmp.width))
                    val srcTop = floor((bandTop - tile.bitmapEffectiveTop) * bmp.height / tileSpanH)
                        .toInt().coerceIn(0, bmp.height - 1)
                    val srcBottom = max(
                        srcTop + 1,
                        ceil((bandBottom - tile.bitmapEffectiveTop) * bmp.height / tileSpanH)
                            .toInt().coerceIn(1, bmp.height),
                    )
                    val srcRect = Rect(srcLeft, srcTop, srcRight, srcBottom)
                    val dstRect = RectF(
                        (reqLeft - effectiveRect.left) * dstScaleX,
                        (bandTop - effectiveRect.top) * dstScaleY,
                        (reqRight - effectiveRect.left) * dstScaleX,
                        (bandBottom - effectiveRect.top) * dstScaleY,
                    )
                    canvas.drawBitmap(bmp, srcRect, dstRect, paint)
                }
                return output
            } catch (t: Throwable) {
                output.recycle()
                throw t
            }
        } catch (oom: OutOfMemoryError) {
            tripCircuitBreaker(oom)
            return null
        } finally {
            for ((tile, _) in leased) {
                tile.retained.releaseLease()
            }
        }
    }

    /**
     * Predicts the 256x256 irregular speech-bubble mask via BubbleMicroUNet (on `standard`
     * non-low-RAM builds) or the upgraded classic CV fallback kernel (on `eink` / Low-RAM /
     * missing `.mabm`), returning tight effective page bounds `R_tight`.
     */
    suspend fun predictNaturalStickerMask(
        hit: BubbleTapHit,
        bubble: BubbleCandidate,
        jobEpoch: Int,
    ): NaturalStickerMaskData? {
        if (isCircuitBroken || !canUseNativeStickerPipeline()) return null
        if (BubbleDetectorNative.isEpochCancelled(jobEpoch)) return null

        if (shouldUseMicroUNet()) {
            ensureMicroUNetLoadedIfEligible()
        }
        if (isCircuitBroken || BubbleDetectorNative.isEpochCancelled(jobEpoch)) return null

        val effW = hit.slotKey.effectiveW
        val effH = hit.slotKey.effectiveH
        if (effW <= 0 || effH <= 0) return null

        return withContext(workerDispatcher) {
            val roiEffective = BubbleGeometry.computeAdaptiveStickerRoi(bubble, effW, effH)
            val roi256 = renderUncoloredEffectiveRegionFromMemory(
                hit = hit,
                effectiveRect = roiEffective,
                outW = BubbleDetectorNative.MASK_SIDE,
                outH = BubbleDetectorNative.MASK_SIDE,
            ) ?: return@withContext null

            try {
                if (BubbleDetectorNative.isEpochCancelled(jobEpoch)) return@withContext null
                val seedX = if (bubble.contains(hit.effectiveX, hit.effectiveY)) hit.effectiveX else bubble.centerX
                val seedY = if (bubble.contains(hit.effectiveX, hit.effectiveY)) hit.effectiveY else bubble.centerY
                val tapX256 = ((seedX - roiEffective.left) * BubbleDetectorNative.MASK_SIDE / roiEffective.width())
                    .coerceIn(0f, (BubbleDetectorNative.MASK_SIDE - 1).toFloat())
                val tapY256 = ((seedY - roiEffective.top) * BubbleDetectorNative.MASK_SIDE / roiEffective.height())
                    .coerceIn(0f, (BubbleDetectorNative.MASK_SIDE - 1).toFloat())

                val pred = BubbleDetectorNative.predictBubbleMask256(
                    roiBitmap256 = roi256,
                    tapX256 = tapX256,
                    tapY256 = tapY256,
                    invertLuma = hit.invertLuma,
                    allowModel = shouldUseMicroUNet(),
                    jobEpoch = jobEpoch,
                ) ?: return@withContext null

                if (pred.area < 24 || pred.maxX <= pred.minX || pred.maxY <= pred.minY) {
                    return@withContext null
                }

                val scaleX = roiEffective.width() / BubbleDetectorNative.MASK_SIDE.toFloat()
                val scaleY = roiEffective.height() / BubbleDetectorNative.MASK_SIDE.toFloat()
                val tightLeft = (roiEffective.left + pred.minX * scaleX).coerceIn(0f, effW.toFloat())
                val tightTop = (roiEffective.top + pred.minY * scaleY).coerceIn(0f, effH.toFloat())
                val tightRight = (roiEffective.left + pred.maxX * scaleX).coerceIn(tightLeft + 1f, effW.toFloat())
                val tightBottom = (roiEffective.top + pred.maxY * scaleY).coerceIn(tightTop + 1f, effH.toFloat())

                NaturalStickerMaskData(
                    mask256 = pred.mask256,
                    roiEffective = roiEffective,
                    tightEffective = RectF(tightLeft, tightTop, tightRight, tightBottom),
                    usedMicroUNet = pred.usedMicroUNet,
                )
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (oom: OutOfMemoryError) {
                tripCircuitBreaker(oom)
                null
            } catch (link: LinkageError) {
                tripCircuitBreaker(link)
                null
            } catch (_: Exception) {
                null
            } finally {
                if (!roi256.isRecycled) roi256.recycle()
            }
        }
    }

    /**
     * Composes an immediate in-memory die-cut sticker strictly enforcing:
     *   1. Uncolored guide bitmap extracted from memory (with Webtoon cross-tile stitching).
     *   2. Color grading FIRST on foreground (API 26-32 LUT + RGBA tint; API 33+ AGSL stays uncolored).
     *   3. Guided Filter alpha snap (`r=4, eps=1e-3`) SECOND using the UNCOLORED guide bitmap,
     *      emitting independent `shadowBitmap` (color) or pure B&W moat+outline (`einkMode`).
     */
    suspend fun composeNaturalStickerFromMemory(
        hit: BubbleTapHit,
        maskData: NaturalStickerMaskData,
        placement: InPlaceStickerPlacement,
        jobEpoch: Int,
    ): NaturalStickerBitmaps? {
        if (isCircuitBroken || BubbleDetectorNative.isEpochCancelled(jobEpoch)) return null
        return withContext(workerDispatcher) {
            val expandedEffective = computeExpandedEffectiveRect(maskData.tightEffective, placement)
            val guideUncolored = renderUncoloredEffectiveRegionFromMemory(
                hit = hit,
                effectiveRect = expandedEffective,
                outW = placement.canvasWidthPx,
                outH = placement.canvasHeightPx,
            ) ?: return@withContext null
            try {
                composeStickerFromUncoloredGuide(
                    guideUncolored = guideUncolored,
                    maskData = maskData,
                    expandedEffective = expandedEffective,
                    placement = placement,
                    jobEpoch = jobEpoch,
                )
            } finally {
                if (!guideUncolored.isRecycled) guideUncolored.recycle()
            }
        }
    }

    /**
     * Composes an HD print-grade die-cut sticker solely from `openCachedOnly` local disk cache,
     * keeping the exact same colorize-before-guided-cutout invariant with zero network calls.
     */
    suspend fun composeNaturalStickerFromCachedDisk(
        hit: BubbleTapHit,
        maskData: NaturalStickerMaskData,
        placement: InPlaceStickerPlacement,
        jobEpoch: Int,
    ): NaturalStickerBitmaps? {
        if (isCircuitBroken || !budget.allowHighResDecodeRegion || BubbleDetectorNative.isEpochCancelled(jobEpoch)) {
            return null
        }
        val expandedEffective = computeExpandedEffectiveRect(maskData.tightEffective, placement)
        val guideUncolored = decodeUncoloredEffectiveRegionFromCachedDisk(
            hit = hit,
            expandedEffective = expandedEffective,
            outW = placement.canvasWidthPx,
            outH = placement.canvasHeightPx,
        ) ?: return null

        return withContext(workerDispatcher) {
            try {
                if (BubbleDetectorNative.isEpochCancelled(jobEpoch)) return@withContext null
                composeStickerFromUncoloredGuide(
                    guideUncolored = guideUncolored,
                    maskData = maskData,
                    expandedEffective = expandedEffective,
                    placement = placement,
                    jobEpoch = jobEpoch,
                )
            } finally {
                if (!guideUncolored.isRecycled) guideUncolored.recycle()
            }
        }
    }

    private suspend fun decodeUncoloredEffectiveRegionFromCachedDisk(
        hit: BubbleTapHit,
        expandedEffective: RectF,
        outW: Int,
        outH: Int,
    ): Bitmap? {
        val effW = hit.slotKey.effectiveW
        val effH = hit.slotKey.effectiveH
        if (effW <= 0 || effH <= 0 || outW <= 0 || outH <= 0) return null

        val clampedLeft = floor(expandedEffective.left).toInt().coerceIn(0, effW - 1)
        val clampedTop = floor(expandedEffective.top).toInt().coerceIn(0, effH - 1)
        val clampedRight = max(clampedLeft + 1, ceil(expandedEffective.right).toInt().coerceIn(1, effW))
        val clampedBottom = max(clampedTop + 1, ceil(expandedEffective.bottom).toInt().coerceIn(1, effH))
        val clampedEffRect = Rect(clampedLeft, clampedTop, clampedRight, clampedBottom)

        val decoderRegion = BubbleGeometry.effectiveCropToDecoderRegion(
            crop = clampedEffRect,
            sourceRegion = hit.sourceRegion,
            effectiveW = effW,
            effectiveH = effH,
            rotation = hit.slotKey.rotation,
        )
        if (decoderRegion.isEmpty) return null

        val dstScaleX = outW.toFloat() / max(1f, expandedEffective.width())
        val dstScaleY = outH.toFloat() / max(1f, expandedEffective.height())
        val innerDstW = max(1, (clampedEffRect.width() * dstScaleX).roundToInt()).coerceAtMost(outW)
        val innerDstH = max(1, (clampedEffRect.height() * dstScaleY).roundToInt()).coerceAtMost(outH)
        val cropBordersForDecoder = hit.slotKey.cropBorders && hit.sourceRegion == null

        return withContext(ioDispatcher) {
            val stream = try {
                openCachedOnly(hit.book, hit.page)
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (_: Exception) {
                null
            } ?: return@withContext null

            try {
                stream.use { input ->
                    val decoded = decodeRegionCrop?.invoke(
                        input,
                        decoderRegion,
                        cropBordersForDecoder,
                        hit.slotKey.rotation,
                        innerDstW,
                        innerDstH,
                    ) ?: defaultDecodeRegionCrop(
                        input = input,
                        cropRect = clampedEffRect,
                        sourceRegion = hit.sourceRegion,
                        effectiveW = effW,
                        effectiveH = effH,
                        decoderRegion = decoderRegion,
                        cropBorders = cropBordersForDecoder,
                        rotation = hit.slotKey.rotation,
                        targetW = innerDstW,
                        targetH = innerDstH,
                    ) ?: return@withContext null

                    // Embed decoded region into white-padded full sticker canvas at exact sub-pixel offset.
                    if (decoded.width == outW && decoded.height == outH &&
                        clampedLeft.toFloat() == expandedEffective.left &&
                        clampedTop.toFloat() == expandedEffective.top
                    ) {
                        return@withContext decoded
                    }
                    val canvasBmp = Bitmap.createBitmap(outW, outH, Bitmap.Config.ARGB_8888)
                    try {
                        val canvas = Canvas(canvasBmp)
                        canvas.drawColor(Color.WHITE)
                        val dstRect = RectF(
                            (clampedLeft - expandedEffective.left) * dstScaleX,
                            (clampedTop - expandedEffective.top) * dstScaleY,
                            (clampedRight - expandedEffective.left) * dstScaleX,
                            (clampedBottom - expandedEffective.top) * dstScaleY,
                        )
                        val paint = Paint(Paint.FILTER_BITMAP_FLAG or Paint.DITHER_FLAG)
                        canvas.drawBitmap(decoded, Rect(0, 0, decoded.width, decoded.height), dstRect, paint)
                        canvasBmp
                    } catch (t: Throwable) {
                        canvasBmp.recycle()
                        throw t
                    } finally {
                        if (!decoded.isRecycled) decoded.recycle()
                    }
                }
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (oom: OutOfMemoryError) {
                tripCircuitBreaker(oom)
                null
            } catch (link: LinkageError) {
                tripCircuitBreaker(link)
                null
            } catch (_: Exception) {
                null
            }
        }
    }

    private fun composeStickerFromUncoloredGuide(
        guideUncolored: Bitmap,
        maskData: NaturalStickerMaskData,
        expandedEffective: RectF,
        placement: InPlaceStickerPlacement,
        jobEpoch: Int,
    ): NaturalStickerBitmaps? {
        if (guideUncolored.isRecycled || BubbleDetectorNative.isEpochCancelled(jobEpoch)) return null
        val foreground = try {
            guideUncolored.copy(Bitmap.Config.ARGB_8888, true)
        } catch (oom: OutOfMemoryError) {
            tripCircuitBreaker(oom)
            return null
        } ?: return null

        var shadow: Bitmap? = null
        try {
            // 1. Color grade FIRST (API 26-32 LUT + software RGBA paper tint; API 33+ AGSL keeps uncolored).
            colorizeCropBitmap?.invoke(foreground)
            applyStickerRgbaTint?.invoke(foreground)

            if (!einkMode) {
                shadow = Bitmap.createBitmap(foreground.width, foreground.height, Bitmap.Config.ARGB_8888)
            }

            // 2. Map expandedEffective into mask256 coordinate space.
            val roiW = max(1f, maskData.roiEffective.width())
            val roiH = max(1f, maskData.roiEffective.height())
            val maskLeft = (expandedEffective.left - maskData.roiEffective.left) * BubbleDetectorNative.MASK_SIDE / roiW
            val maskTop = (expandedEffective.top - maskData.roiEffective.top) * BubbleDetectorNative.MASK_SIDE / roiH
            val maskRight = (expandedEffective.right - maskData.roiEffective.left) * BubbleDetectorNative.MASK_SIDE / roiW
            val maskBottom = (expandedEffective.bottom - maskData.roiEffective.top) * BubbleDetectorNative.MASK_SIDE / roiH

            val padPx = placement.padPx
            val guardMarginPx = max(2, (padPx * 0.65f).roundToInt()).coerceAtMost(max(2, padPx))
            val shadowOffsetY = max(2, (5f * placement.density).roundToInt().coerceAtMost(max(2, padPx)))
            val shadowBlurRadius = max(2, (4.5f * placement.density).roundToInt().coerceAtMost(max(2, padPx)))
            val einkMoatRadiusPx = max(2, (3.5f * placement.density).roundToInt().coerceAtMost(max(2, padPx / 2)))
            val einkBorderRadiusPx = max(1, (2f * placement.density).roundToInt().coerceAtMost(max(1, padPx / 3)))

            // 3. Guided Filter alpha cutout SECOND using strictly UNCOLORED guideUncolored bitmap!
            val ok = BubbleDetectorNative.applyGuidedStickerCutout(
                guideUncoloredBitmap = guideUncolored,
                foregroundBitmap = foreground,
                shadowBitmapOrNull = shadow,
                mask256 = maskData.mask256,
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
                jobEpoch = jobEpoch,
            )
            if (!ok || BubbleDetectorNative.isEpochCancelled(jobEpoch)) {
                if (!foreground.isRecycled) foreground.recycle()
                if (shadow != null && !shadow.isRecycled) shadow.recycle()
                return null
            }
            return NaturalStickerBitmaps(foreground = foreground, shadow = shadow)
        } catch (oom: OutOfMemoryError) {
            if (!foreground.isRecycled) foreground.recycle()
            if (shadow != null && !shadow.isRecycled) shadow.recycle()
            tripCircuitBreaker(oom)
            return null
        } catch (link: LinkageError) {
            if (!foreground.isRecycled) foreground.recycle()
            if (shadow != null && !shadow.isRecycled) shadow.recycle()
            tripCircuitBreaker(link)
            return null
        } catch (_: Throwable) {
            if (!foreground.isRecycled) foreground.recycle()
            if (shadow != null && !shadow.isRecycled) shadow.recycle()
            return null
        }
    }

    private fun computeExpandedEffectiveRect(
        tightEffective: RectF,
        placement: InPlaceStickerPlacement,
    ): RectF {
        val innerW = max(1, placement.canvasWidthPx - 2 * placement.padPx)
        val innerH = max(1, placement.canvasHeightPx - 2 * placement.padPx)
        val effPerPxX = max(1e-3f, tightEffective.width()) / innerW.toFloat()
        val effPerPxY = max(1e-3f, tightEffective.height()) / innerH.toFloat()
        val padEffX = placement.padPx * effPerPxX
        val padEffY = placement.padPx * effPerPxY
        return RectF(
            tightEffective.left - padEffX,
            tightEffective.top - padEffY,
            tightEffective.right + padEffX,
            tightEffective.bottom + padEffY,
        )
    }

    companion object {
        const val DEFAULT_CACHE_CAPACITY: Int = 32
        private const val MAX_HD_DECODE_PIXELS: Long = 4_000_000L

        const val MSG_INSUFFICIENT_RAM = "设备可用内存不足，已自动关闭气泡放大"
        const val MSG_OOM_DEGRADED = "内存紧张，已自动关闭气泡放大以保障阅读流畅"
        const val MSG_NATIVE_UNAVAILABLE = "当前设备暂不支持原生气泡检测，已自动关闭气泡放大"
        const val MSG_RUNTIME_DEGRADED = "气泡检测暂时不可用，已自动关闭气泡放大"
    }
}

/**
 * Stateful interaction controller bridging touch / long-press / volume-key gestures and
 * [BubbleDetectionCoordinator] to [BubblePopupState] for Compose rendering.
 */
internal class BubbleSessionController(
    private val coordinator: BubbleDetectionCoordinator,
    private val scope: CoroutineScope,
) {
    private data class ActivePopupContext(
        val sessionId: Long,
        val hit: BubbleTapHit,
        val tapX: Float,
        val tapY: Float,
    )

    private val sessionCounter = AtomicLong(0L)
    private val _popupState = MutableStateFlow<BubblePopupState?>(null)
    val popupState: StateFlow<BubblePopupState?> = _popupState.asStateFlow()

    private var activeContext: ActivePopupContext? = null
    private var refineJob: Job? = null
    private var cropJob: Job? = null

    val isOpen: Boolean
        get() = _popupState.value != null

    val isCircuitBroken: Boolean
        get() = coordinator.isCircuitBroken

    val budget: BubbleRuntimeBudget
        get() = coordinator.budget

    var colorizeCropBitmap: ((Bitmap) -> Unit)?
        get() = coordinator.colorizeCropBitmap
        set(value) {
            coordinator.colorizeCropBitmap = value
        }

    var applyStickerRgbaTint: ((Bitmap) -> Unit)?
        get() = coordinator.applyStickerRgbaTint
        set(value) {
            coordinator.applyStickerRgbaTint = value
        }

    /**
     * Handles a single tap on the page surface.
     *
     * Returns `true` when the gesture was consumed by the bubble magnifier (opening, switching,
     * or closing the popup without flipping the page), or `false` when it should pass through
     * 100% untouched to existing tap-zone / page-turn logic.
     */
    suspend fun onSingleTap(
        hit: BubbleTapHit,
        config: ReaderBubbleConfig,
        hudVisible: Boolean,
    ): Boolean {
        if (!config.enabled) {
            if (isOpen) dismiss()
            return false
        }
        if (coordinator.isCircuitBroken) {
            if (isOpen) dismiss()
            coordinator.notifyCircuitBrokenIfNeeded()
            return false
        }
        if (hudVisible || hit.currentZoomRatio >= MANUAL_ZOOM_BYPASS_THRESHOLD) {
            if (isOpen) dismiss()
            return false
        }

        val current = _popupState.value
        val toleranceEffectivePx = BubbleGeometry.toleranceDpToEffectivePx(
            toleranceDp = BubbleGeometry.TAP_BORDER_TOLERANCE_DP,
            contentRectPx = hit.contentRectPx,
            effectiveW = hit.slotKey.effectiveW,
            effectiveH = hit.slotKey.effectiveH,
            density = hit.density,
        )

        // Popup already open: tap another bubble -> seamless one-step switch;
        // tap blank or same bubble -> close AND consume tap (prevent accidental page turn).
        if (current != null) {
            if (hit.slotKey == current.slotKey) {
                val tapped = BubbleGeometry.findBubbleAt(
                    bubbles = current.bubbles,
                    px = hit.effectiveX,
                    py = hit.effectiveY,
                    tolerancePx = toleranceEffectivePx,
                )
                if (tapped != null) {
                    val idx = current.bubbles.indexOf(tapped)
                    if (idx >= 0 && idx != current.currentIndex) {
                        switchBubbleInOpenSession(hit, current, idx)
                        return true
                    }
                }
                dismiss()
                return true
            }

            // Rev-P2-4 #2: Double-page / continuous mode sibling page tap cache-miss branch MUST
            // cancel any in-flight previous-page refineJob and bump activeEpoch BEFORE calling
            // detectFastRoi so the old full-page scan aborts cooperatively in < 1ms.
            val cachedSibling = coordinator.getCachedBubbles(hit.slotKey)
            val siblingBubbles = if (cachedSibling != null) {
                cachedSibling
            } else {
                refineJob?.cancel()
                refineJob = null
                val siblingEpoch = BubbleDetectorNative.bumpEpoch()
                coordinator.detectFastRoi(hit, siblingEpoch)
            }
            if (coordinator.isCircuitBroken) {
                dismiss()
                return true
            }
            if (!siblingBubbles.isNullOrEmpty()) {
                val tapped = BubbleGeometry.findBubbleAt(
                    bubbles = siblingBubbles,
                    px = hit.effectiveX,
                    py = hit.effectiveY,
                    tolerancePx = toleranceEffectivePx,
                )
                if (tapped != null) {
                    val idx = siblingBubbles.indexOf(tapped).coerceAtLeast(0)
                    val fromCache = cachedSibling != null
                    openPopup(
                        hit = hit,
                        bubbles = siblingBubbles,
                        index = idx,
                        triggerMode = config.triggerMode,
                        displayStyle = config.displayStyle,
                        zoom = current.activeZoom,
                        needsFullPageRefinement = !fromCache && coordinator.budget.allowFullPageRefinement,
                    )
                    return true
                }
            }
            dismiss()
            return true
        }

        // Popup currently closed: single tap only activates in TAP_WHEN_ENABLED mode.
        if (config.triggerMode != BubbleTriggerMode.TAP_WHEN_ENABLED) {
            return false
        }

        val cached = coordinator.getCachedBubbles(hit.slotKey)
        if (cached != null) {
            val matched = BubbleGeometry.findBubbleAt(
                bubbles = cached,
                px = hit.effectiveX,
                py = hit.effectiveY,
                tolerancePx = toleranceEffectivePx,
            ) ?: return false
            val idx = cached.indexOf(matched).coerceAtLeast(0)
            return openPopup(
                hit = hit,
                bubbles = cached,
                index = idx,
                triggerMode = config.triggerMode,
                displayStyle = config.displayStyle,
                zoom = config.sanitize().zoom,
                needsFullPageRefinement = false,
            )
        }

        val jobEpoch = BubbleDetectorNative.bumpEpoch()
        val localBubbles = coordinator.detectFastRoi(hit, jobEpoch)
        if (coordinator.isCircuitBroken || localBubbles.isNullOrEmpty()) {
            return false
        }
        val matched = BubbleGeometry.findBubbleAt(
            bubbles = localBubbles,
            px = hit.effectiveX,
            py = hit.effectiveY,
            tolerancePx = toleranceEffectivePx,
        ) ?: return false
        val idx = localBubbles.indexOf(matched).coerceAtLeast(0)
        return openPopup(
            hit = hit,
            bubbles = localBubbles,
            index = idx,
            triggerMode = config.triggerMode,
            displayStyle = config.displayStyle,
            zoom = config.sanitize().zoom,
            needsFullPageRefinement = coordinator.budget.allowFullPageRefinement,
        )
    }

    /**
     * Handles a long-press gesture on the page surface.
     *
     * In [BubbleTriggerMode.LONG_PRESS_BUBBLE], opens the magnifier directly when hitting a
     * genuine bubble and passes through (`false`) to the original page actions menu otherwise.
     */
    suspend fun onLongPress(
        hit: BubbleTapHit,
        config: ReaderBubbleConfig,
    ): Boolean {
        if (!config.enabled || config.triggerMode != BubbleTriggerMode.LONG_PRESS_BUBBLE) {
            return false
        }
        if (coordinator.isCircuitBroken) {
            if (isOpen) dismiss()
            coordinator.notifyCircuitBrokenIfNeeded()
            return false
        }

        val toleranceEffectivePx = BubbleGeometry.toleranceDpToEffectivePx(
            toleranceDp = BubbleGeometry.TAP_BORDER_TOLERANCE_DP,
            contentRectPx = hit.contentRectPx,
            effectiveW = hit.slotKey.effectiveW,
            effectiveH = hit.slotKey.effectiveH,
            density = hit.density,
        )

        val cached = coordinator.getCachedBubbles(hit.slotKey)
        if (cached != null) {
            val matched = BubbleGeometry.findBubbleAt(
                bubbles = cached,
                px = hit.effectiveX,
                py = hit.effectiveY,
                tolerancePx = toleranceEffectivePx,
            )
            if (matched != null) {
                val idx = cached.indexOf(matched).coerceAtLeast(0)
                return openPopup(
                    hit = hit,
                    bubbles = cached,
                    index = idx,
                    triggerMode = config.triggerMode,
                    displayStyle = config.displayStyle,
                    zoom = config.sanitize().zoom,
                    needsFullPageRefinement = false,
                )
            }
        }

        val jobEpoch = BubbleDetectorNative.bumpEpoch()
        val roiBubbles = coordinator.detectFastRoi(hit, jobEpoch)
        if (coordinator.isCircuitBroken) return false
        if (!roiBubbles.isNullOrEmpty()) {
            val matched = BubbleGeometry.findBubbleAt(
                bubbles = roiBubbles,
                px = hit.effectiveX,
                py = hit.effectiveY,
                tolerancePx = toleranceEffectivePx,
            )
            if (matched != null) {
                val idx = roiBubbles.indexOf(matched).coerceAtLeast(0)
                return openPopup(
                    hit = hit,
                    bubbles = roiBubbles,
                    index = idx,
                    triggerMode = config.triggerMode,
                    displayStyle = config.displayStyle,
                    zoom = config.sanitize().zoom,
                    needsFullPageRefinement = coordinator.budget.allowFullPageRefinement,
                )
            }
        }

        // Second-chance local text-cluster detection: reject synthetic blank-area fallback boxes
        // (score <= 0.20 in bubble_detector_core.cpp) so long-pressing blank artwork still opens
        // the original page actions menu.
        val localCandidate = coordinator.detectLocalSeed(hit, jobEpoch)
        if (coordinator.isCircuitBroken || localCandidate == null) return false
        if (localCandidate.score <= SYNTHETIC_FALLBACK_SCORE_CEILING) return false
        if (localCandidate.borderDistanceTo(hit.effectiveX, hit.effectiveY) > toleranceEffectivePx) {
            return false
        }
        return openPopup(
            hit = hit,
            bubbles = listOf(localCandidate),
            index = 0,
            triggerMode = config.triggerMode,
            displayStyle = config.displayStyle,
            zoom = config.sanitize().zoom,
            needsFullPageRefinement = coordinator.budget.allowFullPageRefinement,
        )
    }

    /**
     * Dismisses the open popup when tapping empty backdrop margin outside any page rect.
     * Returns `true` if a popup was open and consumed the tap.
     */
    fun onBackdropBlankTap(): Boolean {
        if (!isOpen) return false
        dismiss()
        return true
    }

    /**
     * Steps intra-page bubble selection (`◀ / ▶` buttons and hardware volume keys).
     *
     * Strictly clamps at index `0` and `bubbles.lastIndex` so volume keys NEVER cross pages
     * while the magnifier popup is open.
     *
     * Returns `true` if the popup is open (key/action consumed), `false` if closed.
     */
    fun stepBubble(delta: Int): Boolean {
        val current = _popupState.value ?: return false
        if (current.localOnly || current.bubbles.size <= 1 || delta == 0) {
            return true
        }
        val target = (current.currentIndex + delta).coerceIn(0, current.bubbles.lastIndex)
        if (target == current.currentIndex) {
            return true
        }
        return selectBubble(target)
    }

    fun selectBubble(index: Int): Boolean {
        val current = _popupState.value ?: return false
        val ctx = activeContext ?: return false
        if (index !in current.bubbles.indices) return false
        if (index == current.currentIndex) return true
        switchBubbleInOpenSession(ctx.hit, current, index)
        return true
    }

    /**
     * Toggles the popup magnification between `Auto` (`0f` -> `1.95x`) and `2.5x`.
     */
    fun toggleZoomMode() {
        val current = _popupState.value ?: return
        val ctx = activeContext ?: return
        val nextZoom = if (current.isAutoZoom) FIXED_TOGGLE_ZOOM else ReaderBubbleConfig.AUTO_ZOOM
        updatePopupGeometryAndCrop(
            sessionId = current.sessionId,
            hit = ctx.hit,
            bubbles = current.bubbles,
            index = current.currentIndex,
            localOnly = current.localOnly,
            triggerMode = current.triggerMode,
            displayStyle = current.displayStyle,
            zoom = nextZoom,
            isRefining = current.isRefining,
            jobEpoch = if (current.isRefining) {
                BubbleDetectorNative.activeEpoch
            } else {
                BubbleDetectorNative.bumpEpoch()
            },
        )
    }

    fun dismiss() {
        sessionCounter.incrementAndGet()
        refineJob?.cancel()
        refineJob = null
        cropJob?.cancel()
        cropJob = null
        activeContext = null
        _popupState.value = null
        BubbleDetectorNative.bumpEpoch()
    }

    fun onPageChanged() {
        dismiss()
    }

    fun onZoomChanged(zoomRatio: Float) {
        if (zoomRatio >= MANUAL_ZOOM_BYPASS_THRESHOLD && isOpen) {
            dismiss()
        }
    }

    fun onConfigChanged(config: ReaderBubbleConfig) {
        if (!config.enabled) {
            dismiss()
        } else {
            val live = _popupState.value
            val ctx = activeContext
            if (live != null && ctx != null && live.displayStyle != config.displayStyle) {
                updatePopupGeometryAndCrop(
                    sessionId = live.sessionId,
                    hit = ctx.hit,
                    bubbles = live.bubbles,
                    index = live.currentIndex,
                    localOnly = live.localOnly,
                    triggerMode = config.triggerMode,
                    displayStyle = config.displayStyle,
                    zoom = live.activeZoom,
                    isRefining = live.isRefining,
                    jobEpoch = if (live.isRefining) {
                        BubbleDetectorNative.activeEpoch
                    } else {
                        BubbleDetectorNative.bumpEpoch()
                    },
                )
            }
        }
    }

    fun close() {
        dismiss()
        coordinator.clearCache()
    }

    internal suspend fun awaitPendingJobsForTest() {
        refineJob?.join()
        cropJob?.join()
    }

    private fun openPopup(
        hit: BubbleTapHit,
        bubbles: List<BubbleCandidate>,
        index: Int,
        triggerMode: BubbleTriggerMode,
        displayStyle: BubbleDisplayStyle,
        zoom: Float,
        needsFullPageRefinement: Boolean,
    ): Boolean {
        if (bubbles.isEmpty() || index !in bubbles.indices) return false
        val sessionId = sessionCounter.incrementAndGet()
        refineJob?.cancel()
        cropJob?.cancel()
        activeContext = ActivePopupContext(
            sessionId = sessionId,
            hit = hit,
            tapX = hit.effectiveX,
            tapY = hit.effectiveY,
        )
        val localOnly = coordinator.budget.localOnly
        // Always bump epoch ONCE before launching cropJob and optional refineJob so both share
        // one epoch while immediately preempting any cancelled prior page/sticker C++ work,
        // even when hitting a cached sibling page or running in localOnly tier.
        val sessionEpoch = BubbleDetectorNative.bumpEpoch()
        val ok = updatePopupGeometryAndCrop(
            sessionId = sessionId,
            hit = hit,
            bubbles = bubbles,
            index = index,
            localOnly = localOnly,
            triggerMode = triggerMode,
            displayStyle = displayStyle,
            zoom = zoom,
            isRefining = needsFullPageRefinement && !localOnly,
            jobEpoch = sessionEpoch,
        )
        if (!ok) return false

        if (needsFullPageRefinement && !localOnly) {
            refineJob = scope.launch {
                val fullBubbles = coordinator.detectFullPage(hit, sessionEpoch)
                if (coordinator.isCircuitBroken) {
                    if (_popupState.value?.sessionId == sessionId) dismiss()
                    return@launch
                }
                val live = _popupState.value ?: return@launch
                if (live.sessionId != sessionId || live.slotKey != hit.slotKey) return@launch
                if (fullBubbles.isNullOrEmpty()) {
                    _popupState.value = live.copy(isRefining = false)
                    return@launch
                }
                val tolerancePx = BubbleGeometry.toleranceDpToEffectivePx(
                    toleranceDp = BubbleGeometry.TAP_BORDER_TOLERANCE_DP,
                    contentRectPx = hit.contentRectPx,
                    effectiveW = hit.slotKey.effectiveW,
                    effectiveH = hit.slotKey.effectiveH,
                    density = hit.density,
                )
                val anchorX = live.currentBubble.centerX
                val anchorY = live.currentBubble.centerY
                val matched = if (live.currentIndex == index) {
                    BubbleGeometry.findBubbleAt(fullBubbles, hit.effectiveX, hit.effectiveY, tolerancePx)
                        ?: BubbleGeometry.findBubbleAt(fullBubbles, anchorX, anchorY, tolerancePx)
                } else {
                    BubbleGeometry.findBubbleAt(fullBubbles, anchorX, anchorY, tolerancePx)
                        ?: BubbleGeometry.findBubbleAt(fullBubbles, hit.effectiveX, hit.effectiveY, tolerancePx)
                }
                if (matched == null) {
                    _popupState.value = live.copy(isRefining = false)
                    return@launch
                }
                val newIndex = fullBubbles.indexOf(matched).coerceAtLeast(0)
                // Rev-P2-4 #1: When refined bubble geometry/merged box changed (`matched != live.currentBubble`),
                // synchronously refresh geometry, HD crop, and natural sticker mask so a late cropJob
                // does not drop its HD bitmap or leave the popup stuck on the old low-res small box!
                if (matched != live.currentBubble) {
                    updatePopupGeometryAndCrop(
                        sessionId = live.sessionId,
                        hit = activeContext?.hit ?: hit,
                        bubbles = fullBubbles,
                        index = newIndex,
                        localOnly = live.localOnly,
                        triggerMode = live.triggerMode,
                        displayStyle = live.displayStyle,
                        zoom = live.activeZoom,
                        isRefining = false,
                        jobEpoch = sessionEpoch,
                    )
                } else {
                    _popupState.value = live.copy(
                        bubbles = fullBubbles,
                        currentIndex = newIndex,
                        isRefining = false,
                    )
                }
            }
        }
        return true
    }

    private fun switchBubbleInOpenSession(
        hit: BubbleTapHit,
        current: BubblePopupState,
        newIndex: Int,
    ) {
        cropJob?.cancel()
        activeContext = ActivePopupContext(
            sessionId = current.sessionId,
            hit = hit,
            tapX = hit.effectiveX,
            tapY = hit.effectiveY,
        )
        updatePopupGeometryAndCrop(
            sessionId = current.sessionId,
            hit = hit,
            bubbles = current.bubbles,
            index = newIndex,
            localOnly = current.localOnly,
            triggerMode = current.triggerMode,
            displayStyle = current.displayStyle,
            zoom = current.activeZoom,
            isRefining = current.isRefining,
            jobEpoch = if (current.isRefining) {
                BubbleDetectorNative.activeEpoch
            } else {
                BubbleDetectorNative.bumpEpoch()
            },
        )
    }

    private fun updatePopupGeometryAndCrop(
        sessionId: Long,
        hit: BubbleTapHit,
        bubbles: List<BubbleCandidate>,
        index: Int,
        localOnly: Boolean,
        triggerMode: BubbleTriggerMode,
        displayStyle: BubbleDisplayStyle,
        zoom: Float,
        isRefining: Boolean,
        jobEpoch: Int,
    ): Boolean {
        val bubble = bubbles.getOrNull(index) ?: return false
        val cropRect = BubbleGeometry.computeBubbleCropRect(
            bubble = bubble,
            effectiveW = hit.slotKey.effectiveW,
            effectiveH = hit.slotKey.effectiveH,
        ) ?: return false

        val density = hit.density.takeIf { it.isFinite() && it > 0f } ?: 1f
        val viewportWidthDp = max(1f, hit.viewportWidthPx / density)
        val viewportHeightDp = max(1f, hit.viewportHeightPx / density)
        val insetsDp = BubblePopupInsets.fromPx(hit.safeInsetsPx, density)
        val contentScaleDpPerEffectivePx = if (hit.slotKey.effectiveW > 0 && hit.slotKey.effectiveH > 0) {
            min(
                hit.contentRectPx.width() / hit.slotKey.effectiveW,
                hit.contentRectPx.height() / hit.slotKey.effectiveH,
            ) / density
        } else {
            1f / density
        }

        val scaleResult = BubbleGeometry.computeBubblePopupScale(
            cropWidth = cropRect.width().toFloat(),
            cropHeight = cropRect.height().toFloat(),
            contentScale = contentScaleDpPerEffectivePx,
            viewportWidthDp = viewportWidthDp,
            viewportHeightDp = viewportHeightDp,
            insetsDp = insetsDp,
            zoom = zoom,
            density = density,
        )

        val sourceRectDp = BubbleGeometry.effectiveBubbleToViewportDp(
            bubble = bubble,
            contentRectPx = hit.contentRectPx,
            effectiveW = hit.slotKey.effectiveW,
            effectiveH = hit.slotKey.effectiveH,
            density = density,
        )

        val placementResult = BubbleGeometry.chooseBubblePopupPlacement(
            sourceDp = sourceRectDp,
            cardWidthDp = scaleResult.cardWidthDp,
            cardHeightDp = scaleResult.cardHeightDp,
            viewportWidthDp = viewportWidthDp,
            viewportHeightDp = viewportHeightDp,
            insetsDp = insetsDp,
        )

        val initialStickerPlacement = if (displayStyle == BubbleDisplayStyle.NATURAL_STICKER) {
            BubbleGeometry.computeInPlaceStickerPlacement(
                tightRectDp = sourceRectDp,
                viewportWidthDp = viewportWidthDp,
                viewportHeightDp = viewportHeightDp,
                insetsDp = insetsDp,
                zoom = zoom,
                density = density,
                einkMode = coordinator.einkMode,
            )
        } else {
            null
        }

        val fastMemoryCrop = coordinator.cropFromDisplayBitmap(hit, bubble, scaleResult)
        if (coordinator.isCircuitBroken) {
            dismiss()
            return false
        }

        _popupState.value = BubblePopupState(
            sessionId = sessionId,
            slotKey = hit.slotKey,
            bubbles = bubbles,
            currentIndex = index,
            localOnly = localOnly,
            triggerMode = triggerMode,
            activeZoom = zoom,
            sourceRectDp = sourceRectDp,
            scaleResult = scaleResult,
            placementResult = placementResult,
            cropBitmap = fastMemoryCrop,
            isRefining = isRefining,
            isHighResCrop = false,
            displayStyle = displayStyle,
            stickerPlacement = initialStickerPlacement,
            stickerForegroundBitmap = null,
            stickerShadowBitmap = null,
        )

        val useNaturalStickerNative =
            displayStyle == BubbleDisplayStyle.NATURAL_STICKER && coordinator.canUseNativeStickerPipeline()

        if (useNaturalStickerNative) {
            cropJob?.cancel()
            cropJob = scope.launch {
                val maskData = coordinator.predictNaturalStickerMask(hit, bubble, jobEpoch)
                if (coordinator.isCircuitBroken) {
                    if (_popupState.value?.sessionId == sessionId) dismiss()
                    return@launch
                }
                if (maskData == null) {
                    // Fallback cleanly to HD rectangular crop if native mask prediction yielded nothing.
                    if (coordinator.budget.allowHighResDecodeRegion) {
                        upgradeClassicHdCrop(sessionId, hit, bubble, zoom, scaleResult)
                    }
                    return@launch
                }

                val tightRectDp = BubbleGeometry.effectiveRectToViewportDp(
                    rect = maskData.tightEffective,
                    contentRectPx = hit.contentRectPx,
                    effectiveW = hit.slotKey.effectiveW,
                    effectiveH = hit.slotKey.effectiveH,
                    density = density,
                )
                val refinedPlacement = BubbleGeometry.computeInPlaceStickerPlacement(
                    tightRectDp = if (tightRectDp.width() > 0f && tightRectDp.height() > 0f) tightRectDp else sourceRectDp,
                    viewportWidthDp = viewportWidthDp,
                    viewportHeightDp = viewportHeightDp,
                    insetsDp = insetsDp,
                    zoom = zoom,
                    density = density,
                    einkMode = coordinator.einkMode,
                )

                val memSticker = coordinator.composeNaturalStickerFromMemory(
                    hit = hit,
                    maskData = maskData,
                    placement = refinedPlacement,
                    jobEpoch = jobEpoch,
                )
                if (coordinator.isCircuitBroken) {
                    memSticker?.let {
                        if (!it.foreground.isRecycled) it.foreground.recycle()
                        if (it.shadow != null && !it.shadow.isRecycled) it.shadow.recycle()
                    }
                    if (_popupState.value?.sessionId == sessionId) dismiss()
                    return@launch
                }
                if (memSticker != null) {
                    val live = _popupState.value
                    if (live == null ||
                        live.sessionId != sessionId ||
                        live.slotKey != hit.slotKey ||
                        live.currentBubble != bubble ||
                        live.activeZoom != zoom ||
                        live.displayStyle != BubbleDisplayStyle.NATURAL_STICKER
                    ) {
                        if (!memSticker.foreground.isRecycled) memSticker.foreground.recycle()
                        if (memSticker.shadow != null && !memSticker.shadow.isRecycled) memSticker.shadow.recycle()
                        return@launch
                    }
                    _popupState.value = live.copy(
                        stickerPlacement = refinedPlacement,
                        stickerForegroundBitmap = memSticker.foreground,
                        stickerShadowBitmap = memSticker.shadow,
                        cropBitmap = memSticker.foreground,
                    )
                }

                if (coordinator.budget.allowHighResDecodeRegion) {
                    val hdSticker = coordinator.composeNaturalStickerFromCachedDisk(
                        hit = hit,
                        maskData = maskData,
                        placement = refinedPlacement,
                        jobEpoch = jobEpoch,
                    )
                    if (coordinator.isCircuitBroken) {
                        hdSticker?.let {
                            if (!it.foreground.isRecycled) it.foreground.recycle()
                            if (it.shadow != null && !it.shadow.isRecycled) it.shadow.recycle()
                        }
                        if (_popupState.value?.sessionId == sessionId) dismiss()
                        return@launch
                    }
                    if (hdSticker != null) {
                        val live = _popupState.value
                        if (live == null ||
                            live.sessionId != sessionId ||
                            live.slotKey != hit.slotKey ||
                            live.currentBubble != bubble ||
                            live.activeZoom != zoom ||
                            live.displayStyle != BubbleDisplayStyle.NATURAL_STICKER
                        ) {
                            if (!hdSticker.foreground.isRecycled) hdSticker.foreground.recycle()
                            if (hdSticker.shadow != null && !hdSticker.shadow.isRecycled) hdSticker.shadow.recycle()
                            return@launch
                        }
                        _popupState.value = live.copy(
                            stickerPlacement = refinedPlacement,
                            stickerForegroundBitmap = hdSticker.foreground,
                            stickerShadowBitmap = hdSticker.shadow,
                            cropBitmap = hdSticker.foreground,
                            isHighResCrop = true,
                        )
                    }
                }
            }
        } else if (coordinator.budget.allowHighResDecodeRegion) {
            cropJob?.cancel()
            cropJob = scope.launch {
                upgradeClassicHdCrop(sessionId, hit, bubble, zoom, scaleResult)
            }
        }
        return true
    }

    private suspend fun upgradeClassicHdCrop(
        sessionId: Long,
        hit: BubbleTapHit,
        bubble: BubbleCandidate,
        zoom: Float,
        scaleResult: BubblePopupScaleResult,
    ) {
        val hdBitmap = coordinator.cropFromCachedDisk(hit, bubble, scaleResult)
        if (coordinator.isCircuitBroken) {
            if (hdBitmap != null && !hdBitmap.isRecycled) hdBitmap.recycle()
            if (_popupState.value?.sessionId == sessionId) dismiss()
            return
        }
        if (hdBitmap == null) return
        val live = _popupState.value
        if (live == null ||
            live.sessionId != sessionId ||
            live.slotKey != hit.slotKey ||
            live.currentBubble != bubble ||
            live.activeZoom != zoom
        ) {
            if (!hdBitmap.isRecycled) hdBitmap.recycle()
            return
        }
        _popupState.value = live.copy(
            cropBitmap = hdBitmap,
            isHighResCrop = true,
        )
    }

    companion object {
        const val MANUAL_ZOOM_BYPASS_THRESHOLD: Float = 1.65f
        const val FIXED_TOGGLE_ZOOM: Float = 2.5f
        private const val SYNTHETIC_FALLBACK_SCORE_CEILING: Float = 0.24f
    }
}
