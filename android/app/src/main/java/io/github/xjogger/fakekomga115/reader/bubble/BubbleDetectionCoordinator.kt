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
import io.github.xjogger.fakekomga115.reader.model.BubbleTriggerMode
import io.github.xjogger.fakekomga115.reader.model.ReaderBubbleConfig
import io.github.xjogger.fakekomga115.reader.viewer.RetainedBitmap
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
import kotlin.math.max
import kotlin.math.min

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
)

/**
 * Immutable UI snapshot consumed by [io.github.xjogger.fakekomga115.reader.ui.ReaderBubbleMagnifierOverlay].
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
    private val onCircuitBreakerTripped: ((String) -> Unit)? = null,
) {
    /** Pure geometry cache only — NEVER stores any [Bitmap] reference. */
    private val geometryCache = LruCache<String, List<BubbleCandidate>>(max(1, cacheCapacity))

    private val circuitBroken = AtomicBoolean(!budget.enabled)
    private val circuitNotified = AtomicBoolean(false)

    val isCircuitBroken: Boolean
        get() = circuitBroken.get()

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

            // Double-page / continuous mode: allow one-step switch to a sibling page's bubble.
            val siblingBubbles = coordinator.getCachedBubbles(hit.slotKey)
                ?: coordinator.detectFastRoi(hit, BubbleDetectorNative.activeEpoch)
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
                    val fromCache = coordinator.getCachedBubbles(hit.slotKey) != null
                    openPopup(
                        hit = hit,
                        bubbles = siblingBubbles,
                        index = idx,
                        triggerMode = config.triggerMode,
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
     * Toggles the popup magnification between `Auto` (`0f`) and `2.5x`.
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
            zoom = nextZoom,
            isRefining = current.isRefining,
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
        val ok = updatePopupGeometryAndCrop(
            sessionId = sessionId,
            hit = hit,
            bubbles = bubbles,
            index = index,
            localOnly = localOnly,
            triggerMode = triggerMode,
            zoom = zoom,
            isRefining = needsFullPageRefinement && !localOnly,
        )
        if (!ok) return false

        if (needsFullPageRefinement && !localOnly) {
            val refineEpoch = BubbleDetectorNative.bumpEpoch()
            refineJob = scope.launch {
                val fullBubbles = coordinator.detectFullPage(hit, refineEpoch)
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
                _popupState.value = live.copy(
                    bubbles = fullBubbles,
                    currentIndex = newIndex,
                    isRefining = false,
                )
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
            zoom = current.activeZoom,
            isRefining = current.isRefining,
        )
    }

    private fun updatePopupGeometryAndCrop(
        sessionId: Long,
        hit: BubbleTapHit,
        bubbles: List<BubbleCandidate>,
        index: Int,
        localOnly: Boolean,
        triggerMode: BubbleTriggerMode,
        zoom: Float,
        isRefining: Boolean,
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
        )

        if (coordinator.budget.allowHighResDecodeRegion) {
            cropJob?.cancel()
            cropJob = scope.launch {
                val hdBitmap = coordinator.cropFromCachedDisk(hit, bubble, scaleResult)
                if (coordinator.isCircuitBroken) {
                    if (hdBitmap != null && !hdBitmap.isRecycled) hdBitmap.recycle()
                    if (_popupState.value?.sessionId == sessionId) dismiss()
                    return@launch
                }
                if (hdBitmap == null) return@launch
                val live = _popupState.value
                if (live == null ||
                    live.sessionId != sessionId ||
                    live.slotKey != hit.slotKey ||
                    live.currentBubble != bubble ||
                    live.activeZoom != zoom
                ) {
                    if (!hdBitmap.isRecycled) hdBitmap.recycle()
                    return@launch
                }
                _popupState.value = live.copy(
                    cropBitmap = hdBitmap,
                    isHighResCrop = true,
                )
            }
        }
        return true
    }

    companion object {
        const val MANUAL_ZOOM_BYPASS_THRESHOLD: Float = 1.65f
        const val FIXED_TOGGLE_ZOOM: Float = 2.5f
        private const val SYNTHETIC_FALLBACK_SCORE_CEILING: Float = 0.24f
    }
}
