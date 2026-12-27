/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// INVARIANT(§6.11)

package io.github.xjogger.fakekomga115.reader.bubble

import android.app.ActivityManager
import android.content.Context
import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Matrix
import android.graphics.Paint
import android.graphics.PointF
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
import java.util.concurrent.atomic.AtomicReference
import kotlin.math.abs
import kotlin.math.ceil
import kotlin.math.floor
import kotlin.math.max
import kotlin.math.min
import kotlin.math.roundToInt

/**
 * Hardware / memory capability tier for speech-bubble detection and high-res cropping.
 */
internal enum class BubbleBudgetTier {
    /**
     * Insufficient RAM for the target edition:
     * - Standard edition (`!einkMode`): `< 3686 MiB` (4 GiB nominal) or `isLowRamDevice == true`
     * - E-ink edition (`einkMode`): `< 512 MiB`
     * Session circuit breaker tripped immediately, feature disabled.
     */
    DISABLED_INSUFFICIENT_RAM,

    /** Legacy retained enum value (retired for standard edition in v4.4.3; see 4 GiB gate). */
    LOW_RAM_LOCAL_ONLY,

    /** E-ink mode (`>= 512 MiB`): `maxWorkingSide = 768`, zero `.mabm` classic CV, strictly on-demand. */
    EINK_ON_DEMAND,

    /** Standard device (`>= 3686 MiB && !isLowRamDevice`): `maxWorkingSide = 960`, U-Net v2/v3 + HD cached decodeRegion. */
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
        /** E-ink lightweight B&W floor (`512 MiB`). */
        const val MIN_RAM_BYTES: Long = 512L * 1024L * 1024L
        const val LOW_RAM_BYTES: Long = 1024L * 1024L * 1024L

        /** Standard-edition neural bubble gate (`3686 MiB` = 3.6 GiB, compatible with 4 GiB kernel-carved RAM). */
        const val STANDARD_MIN_RAM_BYTES: Long = 3686L * 1024L * 1024L

        val STANDARD = resolve(totalMemBytes = 4L * LOW_RAM_BYTES, isLowRamDevice = false, einkMode = false)
        val EINK = resolve(totalMemBytes = 2L * LOW_RAM_BYTES, isLowRamDevice = false, einkMode = true)
        val LOW_RAM = resolve(totalMemBytes = 768L * 1024L * 1024L, isLowRamDevice = true, einkMode = false)
        val DISABLED = resolve(totalMemBytes = 256L * 1024L * 1024L, isLowRamDevice = true, einkMode = false)

        fun resolve(
            totalMemBytes: Long,
            isLowRamDevice: Boolean,
            einkMode: Boolean,
        ): BubbleRuntimeBudget = when {
            einkMode -> when {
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
                else -> BubbleRuntimeBudget(
                    tier = BubbleBudgetTier.EINK_ON_DEMAND,
                    maxWorkingSide = 768,
                    localWorkingSide = 768,
                    localOnly = false,
                    allowFullPageRefinement = true,
                    allowHighResDecodeRegion = true,
                    allowBackgroundPrescan = false,
                    enabled = true,
                )
            }
            isLowRamDevice || (totalMemBytes in 1L until STANDARD_MIN_RAM_BYTES) -> BubbleRuntimeBudget(
                tier = BubbleBudgetTier.DISABLED_INSUFFICIENT_RAM,
                maxWorkingSide = 0,
                localWorkingSide = 0,
                localOnly = true,
                allowFullPageRefinement = false,
                allowHighResDecodeRegion = false,
                allowBackgroundPrescan = false,
                enabled = false,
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
    /* * Current manual page zoom ratio (`scale / minScale`). `>= 1.65f` bypasses single-tap bubble interception. */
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

internal data class Stage1BoxSanityResult(
    val isBloated: Boolean,
    val effectiveRect: RectF,
    val lockSeedToExactTap: Boolean,
)

/**
 * Result of dynamic `gridSize x gridSize` (`256`, `320`, or `384`) MicroUNet / classic CV mask prediction
 * over an adaptive square ROI, optionally carrying own-rim probabilities (`rimMask`).
 */
internal data class NaturalStickerMaskData(
    val mask256: FloatArray,
    val roiEffective: RectF,
    val tightEffective: RectF,
    val usedMicroUNet: Boolean,
    val isDarkBubble: Boolean = false,
    val rimMask: FloatArray? = null,
    val gridSize: Int = BubbleDetectorNative.MASK_SIDE,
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
        BubbleDetectorNative.isNativeAvailable ||
            BubbleDetectorNative.predictMaskOverrideForTest != null ||
            BubbleDetectorNative.predictMaskWithValidBoundsOverrideForTest != null

    /**
     * Lazily loads `bubble_micro_unet_v2.mabm` on `standard` non-low-RAM builds once.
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
                if (!einkMode) MSG_INSUFFICIENT_RAM_STANDARD else MSG_INSUFFICIENT_RAM
            } else {
                MSG_RUNTIME_DEGRADED
            }
            onCircuitBreakerTripped?.invoke(message)
        }
    }

    internal fun tripCircuitBreaker(reason: Throwable? = null) {
        circuitBroken.set(true)
        BubbleDetectorNative.bumpEpoch()
        BubbleDetectorNative.releaseMicroUNetArena()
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

        val pending = AtomicReference<Bitmap?>(null)
        return try {
            withContext(ioDispatcher) {
                val stream = try {
                    openCachedOnly(hit.book, hit.page)
                } catch (cancel: CancellationException) {
                    throw cancel
                } catch (_: Exception) {
                    null
                } ?: return@withContext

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
                        ) ?: return@withContext

                        try {
                            colorizeCropBitmap?.invoke(decoded)
                        } catch (t: Throwable) {
                            if (!decoded.isRecycled) decoded.recycle()
                            throw t
                        }
                        pending.getAndSet(decoded)?.let { stale -> if (!stale.isRecycled) stale.recycle() }
                    }
                } catch (cancel: CancellationException) {
                    throw cancel
                } catch (oom: OutOfMemoryError) {
                    tripCircuitBreaker(oom)
                } catch (link: LinkageError) {
                    tripCircuitBreaker(link)
                } catch (_: Exception) {
                    // Best-effort HD upgrade; keep fast memory crop.
                }
            }
            pending.getAndSet(null)
        } finally {
            pending.getAndSet(null)?.let { leaked -> if (!leaked.isRecycled) leaked.recycle() }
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
     * Predicts the dynamic `S x S` (`S in {256, 320, 384}`) irregular speech-bubble mask (and optional
     * `rimMask`, with v4 Stage-3 `probNeckWall` integration) via BubbleMicroUNet v2/v3/v4 (on `standard`
     * >= 4 GiB devices) or the classic CV zero-weight fallback kernel (automatically downsampling
     * `384/320 -> 256`), returning tight effective page bounds `R_tight` with Stage-2 (R6) anchored
     * 2-hop inner-wall expansion.
     */
    suspend fun predictNaturalStickerMask(
        hit: BubbleTapHit,
        bubble: BubbleCandidate,
        jobEpoch: Int,
        forceTapCenteredRoi: Boolean = false,
        requireMicroUNet: Boolean = false,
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

        val hasLoadedNeural = shouldUseMicroUNet() &&
            (BubbleDetectorNative.isMicroUNetLoaded || BubbleDetectorNative.microUNetInputSizeOverrideForTest != null)
        if (requireMicroUNet && !hasLoadedNeural) return null

        val activeModelSize = if (hasLoadedNeural) {
            BubbleDetectorNative.microUNetInputSize.takeIf {
                BubbleDetectorNative.isSupportedMaskSide(it)
            } ?: BubbleDetectorNative.MASK_SIDE
        } else {
            BubbleDetectorNative.MASK_SIDE
        }
        fun minAreaForGrid(gridSide: Int): Int =
            floor(24.0 * (gridSide / 256.0) * (gridSide / 256.0) + 0.5).toInt()

        fun roisNearlySame(a: RectF, b: RectF): Boolean =
            abs(a.left - b.left) <= 2f &&
                abs(a.top - b.top) <= 2f &&
                abs(a.width() - b.width()) <= 4f

        return withContext(workerDispatcher) {
            val tapFallbackRoi = BubbleGeometry.computeTapCenteredFallbackRoi(
                tapX = hit.effectiveX,
                tapY = hit.effectiveY,
                effectiveW = effW,
                effectiveH = effH,
            )
            val hasValidTap = hit.effectiveX.isFinite() && hit.effectiveY.isFinite()
            val margin = max(16f, min(bubble.width, bubble.height) * 0.20f)
            val nearBubble = hasValidTap &&
                hit.effectiveX >= bubble.x - margin &&
                hit.effectiveX <= bubble.x + bubble.width + margin &&
                hit.effectiveY >= bubble.y - margin &&
                hit.effectiveY <= bubble.y + bubble.height + margin
            val rawBubbleRect = RectF(bubble.x, bubble.y, bubble.x + bubble.width, bubble.y + bubble.height)
            val sanity = if (!forceTapCenteredRoi && nearBubble) {
                sanitizeStage1CandidateForTapRoi(
                    rect = rawBubbleRect,
                    pageWidth = effW,
                    pageHeight = effH,
                    tapX = hit.effectiveX,
                    tapY = hit.effectiveY,
                )
            } else {
                Stage1BoxSanityResult(
                    isBloated = false,
                    effectiveRect = rawBubbleRect,
                    lockSeedToExactTap = false,
                )
            }
            val effectiveBubble = if (sanity.isBloated) {
                bubble.copy(
                    x = sanity.effectiveRect.left,
                    y = sanity.effectiveRect.top,
                    width = sanity.effectiveRect.width(),
                    height = sanity.effectiveRect.height(),
                )
            } else if (
                !forceTapCenteredRoi &&
                nearBubble &&
                hit.displayBitmap != null &&
                shouldRefineOffCenterMultiLobeStage1TapBox(
                    rect = rawBubbleRect,
                    pageWidth = effW,
                    pageHeight = effH,
                    tapX = hit.effectiveX,
                    tapY = hit.effectiveY,
                )
            ) {
                val localSeed = detectLocalSeed(hit, jobEpoch)
                val refinedRect = selectRefinedStage1TapBox(
                    origRect = rawBubbleRect,
                    localSeedRect = localSeed?.let { RectF(it.x, it.y, it.x + it.width, it.y + it.height) },
                    tapX = hit.effectiveX,
                    tapY = hit.effectiveY,
                )
                if (refinedRect != rawBubbleRect) {
                    bubble.copy(
                        x = refinedRect.left,
                        y = refinedRect.top,
                        width = refinedRect.width(),
                        height = refinedRect.height(),
                    )
                } else {
                    bubble
                }
            } else {
                bubble
            }
            val seed = if ((forceTapCenteredRoi || sanity.lockSeedToExactTap) && hasValidTap) {
                PointF(
                    hit.effectiveX.coerceIn(0f, effW.toFloat()),
                    hit.effectiveY.coerceIn(0f, effH.toFloat()),
                )
            } else {
                BubbleGeometry.computeStickerSeed(
                    bubble = effectiveBubble,
                    tapX = hit.effectiveX,
                    tapY = hit.effectiveY,
                    effectiveW = effW,
                    effectiveH = effH,
                )
            }
            var roiEffective = if (forceTapCenteredRoi && tapFallbackRoi != null) {
                tapFallbackRoi
            } else {
                BubbleGeometry.computeAdaptiveStickerRoi(
                    bubble = effectiveBubble,
                    effectiveW = effW,
                    effectiveH = effH,
                    tapX = if (nearBubble) hit.effectiveX else Float.NaN,
                    tapY = if (nearBubble) hit.effectiveY else Float.NaN,
                )
            }
            var runModelSize = activeModelSize

            fun runMaskPass(
                roiRect: RectF,
                targetSize: Int,
                seedX: Float = seed.x,
                seedY: Float = seed.y,
            ): BubbleMaskPrediction? {
                val roiBitmap = renderUncoloredEffectiveRegionFromMemory(
                    hit = hit,
                    effectiveRect = roiRect,
                    outW = targetSize,
                    outH = targetSize,
                ) ?: return null
                return try {
                    if (BubbleDetectorNative.isEpochCancelled(jobEpoch)) return null
                    val tapXGrid = ((seedX - roiRect.left) * targetSize / roiRect.width())
                        .coerceIn(0f, (targetSize - 1).toFloat())
                    val tapYGrid = ((seedY - roiRect.top) * targetSize / roiRect.height())
                        .coerceIn(0f, (targetSize - 1).toFloat())
                    val validBounds = BubbleGeometry.computeValidMaskBounds(
                        roiRect = roiRect,
                        effectiveW = effW,
                        effectiveH = effH,
                        modelSize = targetSize,
                    )
                    BubbleDetectorNative.predictBubbleMask(
                        roiBitmap = roiBitmap,
                        tapX = tapXGrid,
                        tapY = tapYGrid,
                        invertLuma = hit.invertLuma,
                        allowModel = shouldUseMicroUNet(),
                        jobEpoch = jobEpoch,
                        validX0 = validBounds.left,
                        validY0 = validBounds.top,
                        validX1 = validBounds.right,
                        validY1 = validBounds.bottom,
                    )
                } finally {
                    if (!roiBitmap.isRecycled) roiBitmap.recycle()
                }
            }

            fun isValidPrediction(candidatePred: BubbleMaskPrediction?, roiRect: RectF): Boolean {
                if (candidatePred == null) return false
                val gridSide = candidatePred.gridSize.takeIf {
                    BubbleDetectorNative.isSupportedMaskSide(it)
                } ?: runModelSize
                return candidatePred.area >= minAreaForGrid(gridSide) &&
                    candidatePred.maxX > candidatePred.minX &&
                    candidatePred.maxY > candidatePred.minY &&
                    roiRect.width() > 0f &&
                    roiRect.height() > 0f
            }

            fun isPredictionHalfPanelSwallow(candidatePred: BubbleMaskPrediction, roiRect: RectF): Boolean {
                val gridSide = candidatePred.gridSize.takeIf {
                    BubbleDetectorNative.isSupportedMaskSide(it)
                } ?: runModelSize
                val sx = roiRect.width() / gridSide.toFloat()
                val sy = roiRect.height() / gridSide.toFloat()
                val tw = (candidatePred.maxX - candidatePred.minX).coerceAtLeast(1) * sx
                val th = (candidatePred.maxY - candidatePred.minY).coerceAtLeast(1) * sy
                return isHalfPanelSwallow(tw, th, effW, effH)
            }

            try {
                var usedTapCenteredFallback = forceTapCenteredRoi
                var pred = runMaskPass(roiEffective, runModelSize)
                var predValid = isValidPrediction(pred, roiEffective)
                if (predValid && requireMicroUNet && !pred!!.usedMicroUNet) {
                    predValid = false
                }
                val oversizedHalfPanel = predValid &&
                    !forceTapCenteredRoi &&
                    (sanity.isBloated || BubbleGeometry.isOversizedBubble(bubble, effW, effH)) &&
                    isPredictionHalfPanelSwallow(pred!!, roiEffective)

                if (forceTapCenteredRoi) {
                    if (!predValid || isPredictionHalfPanelSwallow(pred!!, roiEffective)) {
                        return@withContext null
                    }
                } else if (!predValid || oversizedHalfPanel) {
                    // Unified 384px tap-centered neural fallback: when an offset/oversized CV box
                    // fails Stage-3 or swallows half a panel, retry ONCE centered directly on tap.
                    var rescued: BubbleMaskPrediction? = null
                    if (hasLoadedNeural &&
                        tapFallbackRoi != null &&
                        hit.effectiveX.isFinite() &&
                        hit.effectiveY.isFinite() &&
                        !isCircuitBroken &&
                        !BubbleDetectorNative.isEpochCancelled(jobEpoch) &&
                        !roisNearlySame(roiEffective, tapFallbackRoi)
                    ) {
                        val fbPred = runMaskPass(
                            roiRect = tapFallbackRoi,
                            targetSize = activeModelSize,
                            seedX = hit.effectiveX.coerceIn(0f, effW.toFloat()),
                            seedY = hit.effectiveY.coerceIn(0f, effH.toFloat()),
                        )
                        if (isValidPrediction(fbPred, tapFallbackRoi) &&
                            fbPred!!.usedMicroUNet &&
                            !isPredictionHalfPanelSwallow(fbPred, tapFallbackRoi)
                        ) {
                            rescued = fbPred
                        }
                    }
                    if (rescued != null) {
                        roiEffective = tapFallbackRoi!!
                        pred = rescued
                        usedTapCenteredFallback = true
                    } else {
                        return@withContext null
                    }
                }

                var activePred = pred ?: return@withContext null
                var curGridSize = activePred.gridSize.takeIf {
                    BubbleDetectorNative.isSupportedMaskSide(it)
                } ?: runModelSize
                if (!activePred.usedMicroUNet && curGridSize == BubbleDetectorNative.MASK_SIDE) {
                    runModelSize = BubbleDetectorNative.MASK_SIDE
                }

                // Stage-2 (R6): Anchored 2-hop inner-wall hit expansion (hop < 2) with v4.5.0-rc
                // hard breakers: Hop 2 requires an elongated strip (aspect >= 2.2f), and any hop
                // causing area blowup (> 2.35x) or half-panel swallow (> 62% W && > 42% H) is
                // rejected so the previous hop's clean single-bubble prediction is preserved.
                var hop = 0
                while (!usedTapCenteredFallback && hop < MAX_WALL_HIT_EXPANSION_HOPS) {
                    curGridSize = activePred.gridSize.takeIf {
                        BubbleDetectorNative.isSupportedMaskSide(it)
                    } ?: runModelSize
                    val prevScaleX = roiEffective.width() / curGridSize.toFloat()
                    val prevScaleY = roiEffective.height() / curGridSize.toFloat()
                    val prevTightW = (activePred.maxX - activePred.minX).coerceAtLeast(1) * prevScaleX
                    val prevTightH = (activePred.maxY - activePred.minY).coerceAtLeast(1) * prevScaleY
                    val prevEffArea = activePred.area.toFloat() * prevScaleX * prevScaleY
                    if (hop >= 1 && !canAttemptSecondR6Hop(prevTightW, prevTightH)) {
                        break
                    }
                    val expandedRoi = BubbleGeometry.computeExpandedRoiOnWallHit(
                        roiEffective = roiEffective,
                        minX = activePred.minX,
                        minY = activePred.minY,
                        maxX = activePred.maxX,
                        maxY = activePred.maxY,
                        effectiveW = effW,
                        effectiveH = effH,
                        bubbleCenterX = effectiveBubble.centerX,
                        bubbleCenterY = effectiveBubble.centerY,
                        modelSize = curGridSize,
                    ) ?: break
                    if (isCircuitBroken || BubbleDetectorNative.isEpochCancelled(jobEpoch)) {
                        return@withContext null
                    }
                    val retryPred = runMaskPass(expandedRoi, runModelSize)
                    if (isCircuitBroken || BubbleDetectorNative.isEpochCancelled(jobEpoch)) {
                        return@withContext null
                    }
                    if (retryPred == null) {
                        break
                    }
                    val retryGridSize = retryPred.gridSize.takeIf {
                        BubbleDetectorNative.isSupportedMaskSide(it)
                    } ?: runModelSize
                    if (retryPred.area < minAreaForGrid(retryGridSize) ||
                        retryPred.maxX <= retryPred.minX ||
                        retryPred.maxY <= retryPred.minY
                    ) {
                        break
                    }
                    val retryScaleX = expandedRoi.width() / retryGridSize.toFloat()
                    val retryScaleY = expandedRoi.height() / retryGridSize.toFloat()
                    val retryTightW = (retryPred.maxX - retryPred.minX).coerceAtLeast(1) * retryScaleX
                    val retryTightH = (retryPred.maxY - retryPred.minY).coerceAtLeast(1) * retryScaleY
                    val retryEffArea = retryPred.area.toFloat() * retryScaleX * retryScaleY
                    if (!shouldAcceptR6ExpandedHop(
                            prevEffArea = prevEffArea,
                            retryEffArea = retryEffArea,
                            retryTightW = retryTightW,
                            retryTightH = retryTightH,
                            effectiveW = effW,
                            effectiveH = effH,
                        )
                    ) {
                        break
                    }
                    roiEffective = expandedRoi
                    activePred = retryPred
                    if (!activePred.usedMicroUNet && retryGridSize == BubbleDetectorNative.MASK_SIDE) {
                        runModelSize = BubbleDetectorNative.MASK_SIDE
                    }
                    hop++
                }

                val finalGridSize = activePred.gridSize.takeIf {
                    BubbleDetectorNative.isSupportedMaskSide(it)
                } ?: runModelSize
                val scaleX = roiEffective.width() / finalGridSize.toFloat()
                val scaleY = roiEffective.height() / finalGridSize.toFloat()
                val tightLeft = (roiEffective.left + activePred.minX * scaleX).coerceIn(0f, effW.toFloat())
                val tightTop = (roiEffective.top + activePred.minY * scaleY).coerceIn(0f, effH.toFloat())
                val tightRight = (roiEffective.left + activePred.maxX * scaleX).coerceIn(tightLeft + 1f, effW.toFloat())
                val tightBottom = (roiEffective.top + activePred.maxY * scaleY).coerceIn(tightTop + 1f, effH.toFloat())

                NaturalStickerMaskData(
                    mask256 = activePred.mask256,
                    roiEffective = roiEffective,
                    tightEffective = RectF(tightLeft, tightTop, tightRight, tightBottom),
                    usedMicroUNet = activePred.usedMicroUNet,
                    isDarkBubble = activePred.isDarkBubble || bubble.kind == BubbleKind.INVERTED_DARK,
                    rimMask = activePred.rimMask,
                    gridSize = finalGridSize,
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
        val pending = AtomicReference<NaturalStickerBitmaps?>(null)
        return try {
            withContext(workerDispatcher) {
                val expandedEffective = computeExpandedEffectiveRect(maskData.tightEffective, placement)
                val guideUncolored = renderUncoloredEffectiveRegionFromMemory(
                    hit = hit,
                    effectiveRect = expandedEffective,
                    outW = placement.canvasWidthPx,
                    outH = placement.canvasHeightPx,
                ) ?: return@withContext
                try {
                    val composed = composeStickerFromUncoloredGuide(
                        guideUncolored = guideUncolored,
                        maskData = maskData,
                        expandedEffective = expandedEffective,
                        effectiveW = hit.slotKey.effectiveW,
                        effectiveH = hit.slotKey.effectiveH,
                        placement = placement,
                        jobEpoch = jobEpoch,
                    )
                    if (composed != null) {
                        pending.getAndSet(composed)?.let(::recycleStickerBitmaps)
                    }
                } finally {
                    if (!guideUncolored.isRecycled) guideUncolored.recycle()
                }
            }
            pending.getAndSet(null)
        } finally {
            pending.getAndSet(null)?.let(::recycleStickerBitmaps)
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

        val pending = AtomicReference<NaturalStickerBitmaps?>(null)
        return try {
            withContext(workerDispatcher) {
                if (BubbleDetectorNative.isEpochCancelled(jobEpoch)) return@withContext
                val composed = composeStickerFromUncoloredGuide(
                    guideUncolored = guideUncolored,
                    maskData = maskData,
                    expandedEffective = expandedEffective,
                    effectiveW = hit.slotKey.effectiveW,
                    effectiveH = hit.slotKey.effectiveH,
                    placement = placement,
                    jobEpoch = jobEpoch,
                )
                if (composed != null) {
                    pending.getAndSet(composed)?.let(::recycleStickerBitmaps)
                }
            }
            pending.getAndSet(null)
        } finally {
            if (!guideUncolored.isRecycled) guideUncolored.recycle()
            pending.getAndSet(null)?.let(::recycleStickerBitmaps)
        }
    }

    private fun recycleStickerBitmaps(sticker: NaturalStickerBitmaps) {
        if (!sticker.foreground.isRecycled) sticker.foreground.recycle()
        val shadow = sticker.shadow
        if (shadow != null && !shadow.isRecycled) shadow.recycle()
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

        val pending = AtomicReference<Bitmap?>(null)
        return try {
            withContext(ioDispatcher) {
                val stream = try {
                    openCachedOnly(hit.book, hit.page)
                } catch (cancel: CancellationException) {
                    throw cancel
                } catch (_: Exception) {
                    null
                } ?: return@withContext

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
                        ) ?: return@withContext

                        // Embed decoded region into white-padded full sticker canvas at exact sub-pixel offset.
                        if (decoded.width == outW && decoded.height == outH &&
                            clampedLeft.toFloat() == expandedEffective.left &&
                            clampedTop.toFloat() == expandedEffective.top
                        ) {
                            pending.getAndSet(decoded)?.let { stale -> if (!stale.isRecycled) stale.recycle() }
                            return@withContext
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
                            pending.getAndSet(canvasBmp)?.let { stale -> if (!stale.isRecycled) stale.recycle() }
                        } catch (t: Throwable) {
                            if (!canvasBmp.isRecycled) canvasBmp.recycle()
                            throw t
                        } finally {
                            if (!decoded.isRecycled) decoded.recycle()
                        }
                    }
                } catch (cancel: CancellationException) {
                    throw cancel
                } catch (oom: OutOfMemoryError) {
                    tripCircuitBreaker(oom)
                } catch (link: LinkageError) {
                    tripCircuitBreaker(link)
                } catch (_: Exception) {
                    // Best-effort HD guide decode; caller falls back cleanly.
                }
            }
            pending.getAndSet(null)
        } finally {
            pending.getAndSet(null)?.let { leaked -> if (!leaked.isRecycled) leaked.recycle() }
        }
    }

    private fun composeStickerFromUncoloredGuide(
        guideUncolored: Bitmap,
        maskData: NaturalStickerMaskData,
        expandedEffective: RectF,
        effectiveW: Int,
        effectiveH: Int,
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

            // 2. Map expandedEffective into dynamic mask grid (`256`, `320`, or `384`) coordinate space.
            val gridSide = maskData.gridSize.takeIf {
                BubbleDetectorNative.isSupportedMaskSide(it)
            } ?: BubbleDetectorNative.MASK_SIDE
            val roiW = max(1f, maskData.roiEffective.width())
            val roiH = max(1f, maskData.roiEffective.height())
            val maskLeft = (expandedEffective.left - maskData.roiEffective.left) * gridSide / roiW
            val maskTop = (expandedEffective.top - maskData.roiEffective.top) * gridSide / roiH
            val maskRight = (expandedEffective.right - maskData.roiEffective.left) * gridSide / roiW
            val maskBottom = (expandedEffective.bottom - maskData.roiEffective.top) * gridSide / roiH

            val padPx = placement.padPx
            val guardMarginPx = max(2, (padPx * 0.65f).roundToInt()).coerceAtMost(max(2, padPx))
            val shadowOffsetY = max(2, (5f * placement.density).roundToInt().coerceAtMost(max(2, padPx)))
            val shadowBlurRadius = max(2, (4.5f * placement.density).roundToInt().coerceAtMost(max(2, padPx)))
            val einkMoatRadiusPx = max(2, (3.5f * placement.density).roundToInt().coerceAtMost(max(2, padPx / 2)))
            val einkBorderRadiusPx = max(1, (2f * placement.density).roundToInt().coerceAtMost(max(1, padPx / 3)))

            val validCanvasRect = BubbleGeometry.computeValidRectInCanvas(
                canvasRectEffective = expandedEffective,
                effectiveW = effectiveW,
                effectiveH = effectiveH,
                canvasW = foreground.width,
                canvasH = foreground.height,
            )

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
                isDarkBubble = maskData.isDarkBubble,
                jobEpoch = jobEpoch,
                validX0 = validCanvasRect.left,
                validY0 = validCanvasRect.top,
                validX1 = validCanvasRect.right,
                validY1 = validCanvasRect.bottom,
                rimMask = maskData.rimMask,
                gridSize = gridSide,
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
        const val MAX_WALL_HIT_EXPANSION_HOPS: Int = 2
        const val R6_SECOND_HOP_MIN_ASPECT: Float = 2.2f
        const val R6_MAX_AREA_GROWTH_RATIO: Float = 2.35f
        const val R6_PANEL_SWALLOW_MAX_W_RATIO: Float = 0.62f
        const val R6_PANEL_SWALLOW_MAX_H_RATIO: Float = 0.42f
        const val STAGE1_BLOATED_MAX_W_RATIO: Float = 0.42f
        const val STAGE1_BLOATED_MAX_H_RATIO: Float = 0.36f
        const val STAGE1_BLOATED_MAX_AREA_RATIO: Float = 0.14f
        const val STAGE1_SPARSE_MIN_AREA_RATIO: Float = 0.055f
        const val STAGE1_SPARSE_MAX_STROKE_FILL_RATIO: Float = 0.14f
        const val STAGE1_OFFCENTER_MIN_AREA_RATIO: Float = 0.09f
        const val STAGE1_OFFCENTER_MAX_OFFSET_RATIO: Float = 0.30f
        const val STAGE1_LOCAL_WINDOW_MIN_SIDE: Float = 240f
        const val STAGE1_LOCAL_WINDOW_MAX_SIDE: Float = 520f
        const val STAGE1_LOCAL_WINDOW_PAGE_RATIO: Float = 0.28f
        const val STAGE1_EFFECTIVE_MIN_SIDE: Float = 64f
        const val STAGE1_MULTILOBE_REFINE_MIN_PAGE_LONG_SIDE: Int = 1200
        const val STAGE1_MULTILOBE_REFINE_MIN_AREA_RATIO: Float = 0.040f
        const val STAGE1_MULTILOBE_REFINE_MIN_SIDE_RATIO: Float = 0.15f
        const val STAGE1_MULTILOBE_REFINE_MIN_TAP_OFFSET_RATIO: Float = 0.16f
        const val STAGE1_MULTILOBE_REFINED_MAX_AREA_SHRINK_RATIO: Float = 0.82f
        private const val MAX_HD_DECODE_PIXELS: Long = 4_000_000L

        /**
         * 1:1 parity with Web `NaturalBubbleStickerEngine.ts#shouldRefineOffCenterMultiLobeStage1TapBox`:
         * detects when a non-bloated off-center Stage-1 box on a downsampled full page (>1200px) may
         * have bridged a narrow gap into an adjacent speech lobe.
         */
        internal fun shouldRefineOffCenterMultiLobeStage1TapBox(
            rect: RectF,
            pageWidth: Int,
            pageHeight: Int,
            tapX: Float,
            tapY: Float,
        ): Boolean {
            if (pageWidth <= 0 || pageHeight <= 0 ||
                max(pageWidth, pageHeight) <= STAGE1_MULTILOBE_REFINE_MIN_PAGE_LONG_SIDE
            ) {
                return false
            }
            val bw = rect.width()
            val bh = rect.height()
            if (!tapX.isFinite() || !tapY.isFinite() ||
                !rect.left.isFinite() || !rect.top.isFinite() ||
                !bw.isFinite() || !bh.isFinite() || bw <= 0f || bh <= 0f
            ) {
                return false
            }
            if (sanitizeStage1CandidateForTapRoi(rect, pageWidth, pageHeight, tapX, tapY).isBloated) {
                return false
            }
            val margin = max(16f, min(bw, bh) * 0.20f)
            if (tapX < rect.left - margin || tapX > rect.right + margin ||
                tapY < rect.top - margin || tapY > rect.bottom + margin
            ) {
                return false
            }
            val safeW = max(1f, pageWidth.toFloat())
            val safeH = max(1f, pageHeight.toFloat())
            val areaRatio = (bw * bh) / (safeW * safeH)
            val tapOffsetRatio = max(
                abs(tapX - (rect.left + bw * 0.5f)) / max(1f, bw),
                abs(tapY - (rect.top + bh * 0.5f)) / max(1f, bh),
            )
            return areaRatio >= STAGE1_MULTILOBE_REFINE_MIN_AREA_RATIO &&
                min(bw, bh) >= STAGE1_MULTILOBE_REFINE_MIN_SIDE_RATIO * min(safeW, safeH) &&
                tapOffsetRatio >= STAGE1_MULTILOBE_REFINE_MIN_TAP_OFFSET_RATIO
        }

        /**
         * 1:1 parity with Web `NaturalBubbleStickerEngine.ts#selectRefinedStage1TapBox`:
         * adopts a higher-resolution local seed box only when it cleanly decouples a bridged neighbor
         * (`seedArea <= 0.82 * origArea`) while still enclosing the user's tap point.
         */
        internal fun selectRefinedStage1TapBox(
            origRect: RectF,
            localSeedRect: RectF?,
            tapX: Float,
            tapY: Float,
        ): RectF {
            if (localSeedRect == null || !tapX.isFinite() || !tapY.isFinite()) return origRect
            val sw = localSeedRect.width()
            val sh = localSeedRect.height()
            if (!localSeedRect.left.isFinite() || !localSeedRect.top.isFinite() ||
                !sw.isFinite() || !sh.isFinite() || sw <= 0f || sh <= 0f
            ) {
                return origRect
            }
            val margin = max(16f, min(sw, sh) * 0.20f)
            if (tapX < localSeedRect.left - margin || tapX > localSeedRect.right + margin ||
                tapY < localSeedRect.top - margin || tapY > localSeedRect.bottom + margin
            ) {
                return origRect
            }
            val ow = origRect.width()
            val oh = origRect.height()
            val origArea = ow * oh
            val seedArea = sw * sh
            return if (
                origArea > 0f &&
                seedArea <= STAGE1_MULTILOBE_REFINED_MAX_AREA_SHRINK_RATIO * origArea &&
                sw <= ow + 8f &&
                sh <= oh + 8f
            ) {
                localSeedRect
            } else {
                origRect
            }
        }

        /**
         * Pure box-geometry sanity clamp for panel-bloated Stage-1 candidates (1:1 parity
         * with Web `NaturalBubbleStickerEngine.ts#sanitizeStage1CandidateForTapRoi`).
         * Keeps tap framing unified with tap-centered long-press without touching pixels.
         */
        internal fun sanitizeStage1CandidateForTapRoi(
            rect: RectF,
            pageWidth: Int,
            pageHeight: Int,
            tapX: Float,
            tapY: Float,
            strokeFillRatio: Float? = null,
        ): Stage1BoxSanityResult {
            if (pageWidth <= 0 || pageHeight <= 0 ||
                !tapX.isFinite() || !tapY.isFinite() ||
                !rect.left.isFinite() || !rect.top.isFinite() ||
                !rect.right.isFinite() || !rect.bottom.isFinite()
            ) {
                return Stage1BoxSanityResult(false, RectF(rect), false)
            }
            val safeW = max(1f, pageWidth.toFloat())
            val safeH = max(1f, pageHeight.toFloat())
            val bw = max(0f, rect.width())
            val bh = max(0f, rect.height())
            val areaRatio = (bw * bh) / (safeW * safeH)
            val tapOffsetRatio = max(
                abs(tapX - (rect.left + bw * 0.5f)) / max(1f, bw),
                abs(tapY - (rect.top + bh * 0.5f)) / max(1f, bh),
            )
            val isBloated = bw > STAGE1_BLOATED_MAX_W_RATIO * safeW ||
                bh > STAGE1_BLOATED_MAX_H_RATIO * safeH ||
                areaRatio > STAGE1_BLOATED_MAX_AREA_RATIO ||
                (areaRatio > STAGE1_OFFCENTER_MIN_AREA_RATIO &&
                    min(bw, bh) > STAGE1_LOCAL_WINDOW_MAX_SIDE &&
                    tapOffsetRatio > STAGE1_OFFCENTER_MAX_OFFSET_RATIO) ||
                (strokeFillRatio != null &&
                    strokeFillRatio.isFinite() &&
                    areaRatio > STAGE1_SPARSE_MIN_AREA_RATIO &&
                    strokeFillRatio < STAGE1_SPARSE_MAX_STROKE_FILL_RATIO)
            if (!isBloated) {
                return Stage1BoxSanityResult(false, RectF(rect), false)
            }

            val localSide = (min(safeW, safeH) * STAGE1_LOCAL_WINDOW_PAGE_RATIO)
                .coerceIn(STAGE1_LOCAL_WINDOW_MIN_SIDE, STAGE1_LOCAL_WINDOW_MAX_SIDE)
            val half = localSide * 0.5f
            val clampedTapX = tapX.coerceIn(0f, safeW)
            val clampedTapY = tapY.coerceIn(0f, safeH)
            val winX0 = (clampedTapX - half).coerceIn(0f, safeW)
            val winY0 = (clampedTapY - half).coerceIn(0f, safeH)
            val winX1 = (clampedTapX + half).coerceIn(0f, safeW)
            val winY1 = (clampedTapY + half).coerceIn(0f, safeH)
            val rectX0 = rect.left.coerceIn(0f, safeW)
            val rectY0 = rect.top.coerceIn(0f, safeH)
            val rectX1 = rect.right.coerceIn(rectX0, safeW)
            val rectY1 = rect.bottom.coerceIn(rectY0, safeH)

            var ix0 = max(winX0, rectX0)
            var iy0 = max(winY0, rectY0)
            var ix1 = min(winX1, rectX1)
            var iy1 = min(winY1, rectY1)
            val minW = min(STAGE1_EFFECTIVE_MIN_SIDE, safeW)
            val minH = min(STAGE1_EFFECTIVE_MIN_SIDE, safeH)
            if (ix1 - ix0 < minW) {
                val cx = if (ix1 > ix0) (ix0 + ix1) * 0.5f else clampedTapX
                ix0 = (cx - minW * 0.5f).coerceIn(0f, max(0f, safeW - minW))
                ix1 = min(safeW, ix0 + minW)
            }
            if (iy1 - iy0 < minH) {
                val cy = if (iy1 > iy0) (iy0 + iy1) * 0.5f else clampedTapY
                iy0 = (cy - minH * 0.5f).coerceIn(0f, max(0f, safeH - minH))
                iy1 = min(safeH, iy0 + minH)
            }
            return Stage1BoxSanityResult(
                isBloated = true,
                effectiveRect = RectF(ix0, iy0, ix1, iy1),
                lockSeedToExactTap = true,
            )
        }

        /**
         * Stage-2 (R6) Hop-2 slender-strip aspect gate: only elongated speech strips
         * (`max(w / h, h / w) >= 2.2f`) may chase a second wall-hit expansion hop, blocking
         * isotropic 2D consecutive ballooning.
         */
        internal fun canAttemptSecondR6Hop(tightW: Float, tightH: Float): Boolean {
            if (!tightW.isFinite() || !tightH.isFinite() || tightW <= 0f || tightH <= 0f) {
                return false
            }
            val aspect = max(tightW / tightH, tightH / tightW)
            return aspect >= R6_SECOND_HOP_MIN_ASPECT
        }

        /**
         * Stage-2 (R6) post-expansion hard circuit breaker: rejects an expanded hop (preserving
         * the previous hop's clean single bubble) whenever effective mask area balloons past
         * `2.35x` (broken-outline bleed into adjacent bubble / gutter) or the tight box swallows
         * more than half a panel (`width > 0.62 * effW && height > 0.42 * effH`).
         */
        internal fun isHalfPanelSwallow(
            tightW: Float,
            tightH: Float,
            effectiveW: Int,
            effectiveH: Int,
        ): Boolean {
            if (!tightW.isFinite() || !tightH.isFinite() || effectiveW <= 0 || effectiveH <= 0) {
                return false
            }
            return tightW > effectiveW * R6_PANEL_SWALLOW_MAX_W_RATIO &&
                tightH > effectiveH * R6_PANEL_SWALLOW_MAX_H_RATIO
        }

        internal fun shouldAcceptR6ExpandedHop(
            prevEffArea: Float,
            retryEffArea: Float,
            retryTightW: Float,
            retryTightH: Float,
            effectiveW: Int,
            effectiveH: Int,
        ): Boolean {
            if (!retryEffArea.isFinite() || !retryTightW.isFinite() || !retryTightH.isFinite()) {
                return false
            }
            if (prevEffArea > 0f && retryEffArea > prevEffArea * R6_MAX_AREA_GROWTH_RATIO) {
                return false
            }
            if (isHalfPanelSwallow(retryTightW, retryTightH, effectiveW, effectiveH)) {
                return false
            }
            return true
        }

        const val MSG_INSUFFICIENT_RAM = "设备可用内存不足，已自动关闭气泡放大"
        const val MSG_INSUFFICIENT_RAM_STANDARD = "当前设备内存低于 4GB，不支持智能气泡放大"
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
        val hasFullPageList: Boolean,
        val activeMaskData: NaturalStickerMaskData? = null,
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
        // 1A deterministic single-tap dismiss: whenever a popup/sticker is open (both
        // NATURAL_STICKER and CLASSIC_CARD), ANY single tap unconditionally dismisses and
        // consumes the tap (never switches to another bubble on single tap or flips the page).
        if (current != null) {
            dismiss()
            return true
        }

        // Popup currently closed: single tap only activates in TAP_WHEN_ENABLED mode.
        if (config.triggerMode != BubbleTriggerMode.TAP_WHEN_ENABLED) {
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
            return trySingleTapTier2NeuralRescue(
                hit = hit,
                config = config,
                jobEpoch = null,
            )
        }

        val jobEpoch = BubbleDetectorNative.bumpEpoch()
        val localBubbles = coordinator.detectFastRoi(hit, jobEpoch)
        if (coordinator.isCircuitBroken) {
            return false
        }
        val matched = if (!localBubbles.isNullOrEmpty()) {
            BubbleGeometry.findBubbleAt(
                bubbles = localBubbles,
                px = hit.effectiveX,
                py = hit.effectiveY,
                tolerancePx = toleranceEffectivePx,
            )
        } else {
            null
        }
        if (matched != null && localBubbles != null) {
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
        return trySingleTapTier2NeuralRescue(
            hit = hit,
            config = config,
            jobEpoch = jobEpoch,
        )
    }

    /**
     * R8-c single-tap neural-gated Tier-2 text-cluster rescue (v4.5.0-rc):
     * When single-tap misses cached/local candidates in [BubbleDisplayStyle.NATURAL_STICKER] mode
     * and MicroUNet is available, invokes `detectLocalSeed`, strictly requires `score >= 0.34f`
     * (admitting Tier-2 white-paper text clusters `>= 0.34f` while hard-rejecting low-confidence
     * fragments and Tier-3 `0.20f` blank-area fallbacks) AND strictly requires an interior/border
     * hit (`borderDistanceTo <= 0f`, zero outer tolerance band so blank-margin taps pass through
     * 100% to page turn / menu), delegating final acceptance to Stage-2/3/4.
     */
    private suspend fun trySingleTapTier2NeuralRescue(
        hit: BubbleTapHit,
        config: ReaderBubbleConfig,
        jobEpoch: Int?,
    ): Boolean {
        if (config.displayStyle != BubbleDisplayStyle.NATURAL_STICKER) return false
        if (!coordinator.shouldUseMicroUNet() || !coordinator.canUseNativeStickerPipeline()) return false
        val unetReady = BubbleDetectorNative.isMicroUNetLoaded || coordinator.ensureMicroUNetLoadedIfEligible()
        if (!unetReady || coordinator.isCircuitBroken) return false

        val rescueEpoch = jobEpoch ?: BubbleDetectorNative.bumpEpoch()
        val seedCand = coordinator.detectLocalSeed(hit, rescueEpoch)
        if (coordinator.isCircuitBroken || seedCand == null) return false
        if (!seedCand.score.isFinite() || seedCand.score < SINGLE_TAP_TIER2_RESCUE_MIN_SCORE) return false
        val borderDist = seedCand.borderDistanceTo(hit.effectiveX, hit.effectiveY)
        if (!borderDist.isFinite() || borderDist > 0f) {
            return false
        }
        return openPopup(
            hit = hit,
            bubbles = listOf(seedCand),
            index = 0,
            triggerMode = config.triggerMode,
            displayStyle = config.displayStyle,
            zoom = config.sanitize().zoom,
            needsFullPageRefinement = false,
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

        // If long-pressing on a sibling page while an earlier page's refineJob is in flight,
        // cancel it before bumping activeEpoch and scanning the new page.
        val openPopup = _popupState.value
        if (openPopup != null && openPopup.slotKey != hit.slotKey) {
            refineJob?.cancel()
            refineJob = null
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
        if (coordinator.isCircuitBroken) return false
        if (localCandidate != null &&
            localCandidate.score > SYNTHETIC_FALLBACK_SCORE_CEILING &&
            localCandidate.borderDistanceTo(hit.effectiveX, hit.effectiveY) <= toleranceEffectivePx
        ) {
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
        // Unified 384px tap-centered neural fallback (Mode B): when full-page/ROI CV and local seed
        // both miss, retry ONCE with a tap-centered neural ROI before releasing the page actions menu.
        // Strictly requires MicroUNet (never classic 256 fallback) so blank artwork still passes through.
        return tryModeBTapCenteredNeuralFallback(hit = hit, config = config)
    }

    private suspend fun tryModeBTapCenteredNeuralFallback(
        hit: BubbleTapHit,
        config: ReaderBubbleConfig,
    ): Boolean {
        if (config.displayStyle != BubbleDisplayStyle.NATURAL_STICKER) return false
        if (!coordinator.shouldUseMicroUNet() || !coordinator.canUseNativeStickerPipeline()) return false
        if (!hit.effectiveX.isFinite() || !hit.effectiveY.isFinite()) return false
        val unetReady = BubbleDetectorNative.isMicroUNetLoaded || coordinator.ensureMicroUNetLoadedIfEligible()
        if (!unetReady || coordinator.isCircuitBroken) return false
        val fallbackRoi = BubbleGeometry.computeTapCenteredFallbackRoi(
            tapX = hit.effectiveX,
            tapY = hit.effectiveY,
            effectiveW = hit.slotKey.effectiveW,
            effectiveH = hit.slotKey.effectiveH,
        ) ?: return false
        val syntheticCandidate = BubbleGeometry.buildTapCenteredSyntheticCandidate(
            tapX = hit.effectiveX,
            tapY = hit.effectiveY,
            roiSpan = fallbackRoi.width(),
            effectiveW = hit.slotKey.effectiveW,
            effectiveH = hit.slotKey.effectiveH,
        ) ?: return false
        return openPopup(
            hit = hit,
            bubbles = listOf(syntheticCandidate),
            index = 0,
            triggerMode = config.triggerMode,
            displayStyle = config.displayStyle,
            zoom = config.sanitize().zoom,
            needsFullPageRefinement = false,
            forceTapCenteredRoi = true,
            requireMicroUNet = true,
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
     * In [BubbleDisplayStyle.NATURAL_STICKER] mode (where background full-page refinement is
     * disabled on open), lazily runs ONE full-page scan on demand when stepping from local-only
     * candidates.
     *
     * Returns `true` if the popup is open (key/action consumed), `false` if closed.
     */
    fun stepBubble(delta: Int): Boolean {
        val current = _popupState.value ?: return false
        if (current.localOnly || delta == 0) {
            return true
        }
        val ctx = activeContext
        if (ctx != null &&
            !ctx.hasFullPageList &&
            coordinator.budget.allowFullPageRefinement &&
            refineJob?.isActive != true
        ) {
            val cached = coordinator.getCachedBubbles(ctx.hit.slotKey)
            if (!cached.isNullOrEmpty()) {
                val epoch = BubbleDetectorNative.bumpEpoch()
                applyFullPageBubbles(
                    sessionId = current.sessionId,
                    hit = ctx.hit,
                    fullBubbles = cached,
                    initialIndex = current.currentIndex,
                    pendingStepDelta = delta,
                    jobEpoch = epoch,
                )
                return true
            }
            val lazyEpoch = BubbleDetectorNative.bumpEpoch()
            _popupState.value = current.copy(isRefining = true)
            refineJob = scope.launch {
                runFullPageRefinement(
                    sessionId = current.sessionId,
                    hit = ctx.hit,
                    initialIndex = current.currentIndex,
                    sessionEpoch = lazyEpoch,
                    pendingStepDelta = delta,
                )
            }
            return true
        }
        if (current.bubbles.size <= 1) {
            return true
        }
        val target = (current.currentIndex + delta).coerceIn(0, current.bubbles.lastIndex)
        if (target == current.currentIndex) {
            return true
        }
        val stepDirection = if (delta > 0) 1 else -1
        return selectBubble(target, stepDirection = stepDirection)
    }

    fun selectBubble(index: Int, stepDirection: Int = 0): Boolean {
        val current = _popupState.value ?: return false
        val ctx = activeContext ?: return false
        if (index !in current.bubbles.indices) return false
        if (index == current.currentIndex) return true
        switchBubbleInOpenSession(ctx.hit, current, index, stepDirection = stepDirection)
        return true
    }

    /**
     * Toggles the popup magnification between `Auto` (`0f` -> `1.95x`) and `2.5x`.
     */
    fun toggleZoomMode() {
        val current = _popupState.value ?: return
        val ctx = activeContext ?: return
        val nextZoom = if (current.isAutoZoom) FIXED_TOGGLE_ZOOM else ReaderBubbleConfig.AUTO_ZOOM
        val nextEpoch = if (current.isRefining) {
            BubbleDetectorNative.activeEpoch
        } else {
            BubbleDetectorNative.bumpEpoch()
        }
        if (current.displayStyle == BubbleDisplayStyle.NATURAL_STICKER &&
            coordinator.canUseNativeStickerPipeline() &&
            ctx.activeMaskData != null
        ) {
            val hit = ctx.hit
            val bubble = current.currentBubble
            val maskData = ctx.activeMaskData
            val density = hit.density.takeIf { it.isFinite() && it > 0f } ?: 1f
            val viewportWidthDp = max(1f, hit.viewportWidthPx / density)
            val viewportHeightDp = max(1f, hit.viewportHeightPx / density)
            val insetsDp = BubblePopupInsets.fromPx(hit.safeInsetsPx, density)
            val nextPlacement = BubbleGeometry.computeInPlaceStickerPlacement(
                tightRectDp = current.sourceRectDp,
                viewportWidthDp = viewportWidthDp,
                viewportHeightDp = viewportHeightDp,
                insetsDp = insetsDp,
                zoom = nextZoom,
                density = density,
                einkMode = coordinator.einkMode,
            )
            // Keep existing die-cut foreground & shadow while re-rendering at new zoom scale
            // so double-tap zoom never flashes a rectangular frame.
            _popupState.value = current.copy(
                activeZoom = nextZoom,
                stickerPlacement = nextPlacement,
                isHighResCrop = false,
            )
            cropJob?.cancel()
            cropJob = scope.launch {
                recomposeStickerForMask(
                    sessionId = current.sessionId,
                    hit = hit,
                    bubble = bubble,
                    zoom = nextZoom,
                    maskData = maskData,
                    placement = nextPlacement,
                    jobEpoch = nextEpoch,
                )
            }
            return
        }
        updateClassicOrFallbackPopupGeometryAndCrop(
            sessionId = current.sessionId,
            hit = ctx.hit,
            bubbles = current.bubbles,
            index = current.currentIndex,
            localOnly = current.localOnly,
            triggerMode = current.triggerMode,
            displayStyle = current.displayStyle,
            zoom = nextZoom,
            isRefining = current.isRefining,
            jobEpoch = nextEpoch,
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
        BubbleDetectorNative.releaseMicroUNetArena()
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
                val nextEpoch = if (live.isRefining) {
                    BubbleDetectorNative.activeEpoch
                } else {
                    BubbleDetectorNative.bumpEpoch()
                }
                if (config.displayStyle == BubbleDisplayStyle.NATURAL_STICKER &&
                    coordinator.canUseNativeStickerPipeline()
                ) {
                    cropJob?.cancel()
                    cropJob = scope.launch {
                        computeAndApplyNativeStickerInSession(
                            sessionId = live.sessionId,
                            hit = ctx.hit,
                            bubbles = live.bubbles,
                            index = live.currentIndex,
                            localOnly = live.localOnly,
                            triggerMode = config.triggerMode,
                            zoom = live.activeZoom,
                            isRefining = live.isRefining,
                            hasFullPageList = ctx.hasFullPageList,
                            jobEpoch = nextEpoch,
                        )
                    }
                } else {
                    updateClassicOrFallbackPopupGeometryAndCrop(
                        sessionId = live.sessionId,
                        hit = ctx.hit,
                        bubbles = live.bubbles,
                        index = live.currentIndex,
                        localOnly = live.localOnly,
                        triggerMode = config.triggerMode,
                        displayStyle = config.displayStyle,
                        zoom = live.activeZoom,
                        isRefining = live.isRefining,
                        jobEpoch = nextEpoch,
                    )
                }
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

    private data class PopupLayoutGeometry(
        val density: Float,
        val viewportWidthDp: Float,
        val viewportHeightDp: Float,
        val insetsDp: BubblePopupInsets,
        val scaleResult: BubblePopupScaleResult,
        val sourceRectDp: RectF,
        val placementResult: BubblePopupPlacementResult,
    )

    private fun computePopupLayoutGeometry(
        hit: BubbleTapHit,
        bubble: BubbleCandidate,
        zoom: Float,
    ): PopupLayoutGeometry? {
        val cropRect = BubbleGeometry.computeBubbleCropRect(
            bubble = bubble,
            effectiveW = hit.slotKey.effectiveW,
            effectiveH = hit.slotKey.effectiveH,
        ) ?: return null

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

        return PopupLayoutGeometry(
            density = density,
            viewportWidthDp = viewportWidthDp,
            viewportHeightDp = viewportHeightDp,
            insetsDp = insetsDp,
            scaleResult = scaleResult,
            sourceRectDp = sourceRectDp,
            placementResult = placementResult,
        )
    }

    private suspend fun openPopup(
        hit: BubbleTapHit,
        bubbles: List<BubbleCandidate>,
        index: Int,
        triggerMode: BubbleTriggerMode,
        displayStyle: BubbleDisplayStyle,
        zoom: Float,
        needsFullPageRefinement: Boolean,
        forceTapCenteredRoi: Boolean = false,
        requireMicroUNet: Boolean = false,
    ): Boolean {
        val bubble = bubbles.getOrNull(index) ?: return false
        val localOnly = coordinator.budget.localOnly
        val useNaturalStickerNative =
            displayStyle == BubbleDisplayStyle.NATURAL_STICKER && coordinator.canUseNativeStickerPipeline()

        if (useNaturalStickerNative) {
            // Road-5 / Bubble-A1 zero-flash open: run ~10ms mask + memory die-cut cutout BEFORE
            // pushing `_popupState` so a rectangular `stickerForegroundBitmap == null` frame is
            // NEVER flashed on screen, and Stage-3 `NOT_FOUND` rejects silently without ever
            // falling back to a rectangular box!
            val geom = computePopupLayoutGeometry(hit, bubble, zoom) ?: return false
            val sessionId = sessionCounter.incrementAndGet()
            val sessionEpoch = BubbleDetectorNative.bumpEpoch()

            val maskData = coordinator.predictNaturalStickerMask(
                hit = hit,
                bubble = bubble,
                jobEpoch = sessionEpoch,
                forceTapCenteredRoi = forceTapCenteredRoi,
                requireMicroUNet = requireMicroUNet,
            )
            if (coordinator.isCircuitBroken) {
                dismiss()
                return false
            }
            if (sessionCounter.get() != sessionId || maskData == null) {
                return false
            }

            val resolvedBubbles = if (forceTapCenteredRoi &&
                maskData.tightEffective.width() > 0f &&
                maskData.tightEffective.height() > 0f
            ) {
                listOf(
                    bubble.copy(
                        x = maskData.tightEffective.left,
                        y = maskData.tightEffective.top,
                        width = maskData.tightEffective.width(),
                        height = maskData.tightEffective.height(),
                        kind = if (maskData.isDarkBubble) BubbleKind.INVERTED_DARK else bubble.kind,
                    ),
                )
            } else {
                bubbles
            }
            val resolvedBubble = resolvedBubbles.getOrNull(index) ?: bubble

            val tightRectDp = BubbleGeometry.effectiveRectToViewportDp(
                rect = maskData.tightEffective,
                contentRectPx = hit.contentRectPx,
                effectiveW = hit.slotKey.effectiveW,
                effectiveH = hit.slotKey.effectiveH,
                density = geom.density,
            )
            val effectiveTightRectDp = if (tightRectDp.width() > 0f && tightRectDp.height() > 0f) {
                tightRectDp
            } else {
                geom.sourceRectDp
            }
            val refinedPlacement = BubbleGeometry.computeInPlaceStickerPlacement(
                tightRectDp = effectiveTightRectDp,
                viewportWidthDp = geom.viewportWidthDp,
                viewportHeightDp = geom.viewportHeightDp,
                insetsDp = geom.insetsDp,
                zoom = zoom,
                density = geom.density,
                einkMode = coordinator.einkMode,
            )

            val memSticker = coordinator.composeNaturalStickerFromMemory(
                hit = hit,
                maskData = maskData,
                placement = refinedPlacement,
                jobEpoch = sessionEpoch,
            )
            if (coordinator.isCircuitBroken) {
                recycleSticker(memSticker)
                dismiss()
                return false
            }
            if (sessionCounter.get() != sessionId || memSticker == null) {
                recycleSticker(memSticker)
                return false
            }

            refineJob?.cancel()
            refineJob = null
            cropJob?.cancel()
            cropJob = null

            activeContext = ActivePopupContext(
                sessionId = sessionId,
                hit = hit,
                tapX = hit.effectiveX,
                tapY = hit.effectiveY,
                hasFullPageList = !needsFullPageRefinement,
                activeMaskData = maskData,
            )
            _popupState.value = BubblePopupState(
                sessionId = sessionId,
                slotKey = hit.slotKey,
                bubbles = resolvedBubbles,
                currentIndex = index,
                localOnly = localOnly,
                triggerMode = triggerMode,
                activeZoom = zoom,
                sourceRectDp = effectiveTightRectDp,
                scaleResult = geom.scaleResult,
                placementResult = geom.placementResult,
                cropBitmap = memSticker.foreground,
                isRefining = false,
                isHighResCrop = false,
                displayStyle = BubbleDisplayStyle.NATURAL_STICKER,
                stickerPlacement = refinedPlacement,
                stickerForegroundBitmap = memSticker.foreground,
                stickerShadowBitmap = memSticker.shadow,
            )

            if (coordinator.budget.allowHighResDecodeRegion) {
                cropJob = scope.launch {
                    upgradeNaturalStickerHd(
                        sessionId = sessionId,
                        hit = hit,
                        bubble = resolvedBubble,
                        zoom = zoom,
                        maskData = maskData,
                        placement = refinedPlacement,
                        jobEpoch = sessionEpoch,
                    )
                }
            }
            return true
        }

        val sessionId = sessionCounter.incrementAndGet()
        refineJob?.cancel()
        refineJob = null
        cropJob?.cancel()
        cropJob = null
        activeContext = ActivePopupContext(
            sessionId = sessionId,
            hit = hit,
            tapX = hit.effectiveX,
            tapY = hit.effectiveY,
            hasFullPageList = !needsFullPageRefinement,
            activeMaskData = null,
        )
        // Task 2.2: Disable default background full-page `refineJob` in NATURAL_STICKER mode
        // (only lazily runs once on explicit `stepBubble`). CLASSIC_CARD retains auto-refinement.
        val shouldAutoRefine =
            needsFullPageRefinement && !localOnly && displayStyle != BubbleDisplayStyle.NATURAL_STICKER
        val sessionEpoch = BubbleDetectorNative.bumpEpoch()
        val ok = updateClassicOrFallbackPopupGeometryAndCrop(
            sessionId = sessionId,
            hit = hit,
            bubbles = bubbles,
            index = index,
            localOnly = localOnly,
            triggerMode = triggerMode,
            displayStyle = displayStyle,
            zoom = zoom,
            isRefining = shouldAutoRefine,
            jobEpoch = sessionEpoch,
        )
        if (!ok) return false

        if (shouldAutoRefine) {
            refineJob = scope.launch {
                runFullPageRefinement(
                    sessionId = sessionId,
                    hit = hit,
                    initialIndex = index,
                    sessionEpoch = sessionEpoch,
                    pendingStepDelta = 0,
                )
            }
        }
        return true
    }

    private suspend fun runFullPageRefinement(
        sessionId: Long,
        hit: BubbleTapHit,
        initialIndex: Int,
        sessionEpoch: Int,
        pendingStepDelta: Int,
    ) {
        val fullBubbles = coordinator.detectFullPage(hit, sessionEpoch)
        if (coordinator.isCircuitBroken) {
            if (_popupState.value?.sessionId == sessionId) dismiss()
            return
        }
        val live = _popupState.value ?: return
        if (live.sessionId != sessionId || live.slotKey != hit.slotKey) return
        activeContext = activeContext?.takeIf { it.sessionId == sessionId }?.copy(hasFullPageList = true)
        if (fullBubbles.isNullOrEmpty()) {
            val settled = live.copy(isRefining = false)
            _popupState.value = settled
            if (pendingStepDelta != 0 && live.bubbles.size > 1) {
                val target = (live.currentIndex + pendingStepDelta).coerceIn(0, live.bubbles.lastIndex)
                if (target != live.currentIndex) {
                    switchBubbleInOpenSession(
                        hit = hit,
                        current = settled,
                        newIndex = target,
                        stepDirection = if (pendingStepDelta > 0) 1 else -1,
                    )
                }
            }
            return
        }
        applyFullPageBubbles(
            sessionId = sessionId,
            hit = hit,
            fullBubbles = fullBubbles,
            initialIndex = initialIndex,
            pendingStepDelta = pendingStepDelta,
            jobEpoch = sessionEpoch,
        )
    }

    private fun applyFullPageBubbles(
        sessionId: Long,
        hit: BubbleTapHit,
        fullBubbles: List<BubbleCandidate>,
        initialIndex: Int,
        pendingStepDelta: Int,
        jobEpoch: Int,
    ) {
        val live = _popupState.value ?: return
        if (live.sessionId != sessionId || live.slotKey != hit.slotKey) return
        activeContext = activeContext?.takeIf { it.sessionId == sessionId }?.copy(hasFullPageList = true)

        val tolerancePx = BubbleGeometry.toleranceDpToEffectivePx(
            toleranceDp = BubbleGeometry.TAP_BORDER_TOLERANCE_DP,
            contentRectPx = hit.contentRectPx,
            effectiveW = hit.slotKey.effectiveW,
            effectiveH = hit.slotKey.effectiveH,
            density = hit.density,
        )
        val anchorX = live.currentBubble.centerX
        val anchorY = live.currentBubble.centerY
        val matched = if (live.currentIndex == initialIndex) {
            BubbleGeometry.findBubbleAt(fullBubbles, hit.effectiveX, hit.effectiveY, tolerancePx)
                ?: BubbleGeometry.findBubbleAt(fullBubbles, anchorX, anchorY, tolerancePx)
        } else {
            BubbleGeometry.findBubbleAt(fullBubbles, anchorX, anchorY, tolerancePx)
                ?: BubbleGeometry.findBubbleAt(fullBubbles, hit.effectiveX, hit.effectiveY, tolerancePx)
        }
        if (matched == null) {
            _popupState.value = live.copy(isRefining = false)
            return
        }
        val anchorIndex = fullBubbles.indexOf(matched).coerceAtLeast(0)
        val targetIndex = if (pendingStepDelta != 0) {
            (anchorIndex + pendingStepDelta).coerceIn(0, fullBubbles.lastIndex)
        } else {
            anchorIndex
        }
        val targetBubble = fullBubbles[targetIndex]
        val stepDirection = when {
            pendingStepDelta > 0 && targetIndex > anchorIndex -> 1
            pendingStepDelta < 0 && targetIndex < anchorIndex -> -1
            else -> 0
        }

        if (live.displayStyle == BubbleDisplayStyle.NATURAL_STICKER && coordinator.canUseNativeStickerPipeline()) {
            // 3A-P2-1: Always commit `bubbles = fullBubbles` and `isRefining = false` immediately
            // before computing the stepped sticker so Stage-3 rejection (`maskData == null`) can
            // NEVER drop `fullBubbles` or leave `isRefining` stuck at `true`.
            val settled = live.copy(
                bubbles = fullBubbles,
                currentIndex = anchorIndex,
                isRefining = false,
            )
            _popupState.value = settled
            if (targetBubble != live.currentBubble || targetIndex != anchorIndex) {
                cropJob?.cancel()
                cropJob = scope.launch {
                    computeAndApplyNativeStickerInSession(
                        sessionId = settled.sessionId,
                        hit = activeContext?.hit ?: hit,
                        bubbles = fullBubbles,
                        index = targetIndex,
                        localOnly = settled.localOnly,
                        triggerMode = settled.triggerMode,
                        zoom = settled.activeZoom,
                        isRefining = false,
                        hasFullPageList = true,
                        jobEpoch = jobEpoch,
                        stepDirection = stepDirection,
                        fallbackIndex = anchorIndex,
                    )
                }
            }
            return
        }

        // Rev-P2-4 #1: When refined bubble geometry/merged box changed (`targetBubble != live.currentBubble`),
        // synchronously refresh geometry and HD crop so a late cropJob does not drop its HD bitmap.
        if (targetBubble != live.currentBubble) {
            updateClassicOrFallbackPopupGeometryAndCrop(
                sessionId = live.sessionId,
                hit = activeContext?.hit ?: hit,
                bubbles = fullBubbles,
                index = targetIndex,
                localOnly = live.localOnly,
                triggerMode = live.triggerMode,
                displayStyle = live.displayStyle,
                zoom = live.activeZoom,
                isRefining = false,
                jobEpoch = jobEpoch,
            )
        } else {
            _popupState.value = live.copy(
                bubbles = fullBubbles,
                currentIndex = targetIndex,
                isRefining = false,
            )
        }
    }

    private fun switchBubbleInOpenSession(
        hit: BubbleTapHit,
        current: BubblePopupState,
        newIndex: Int,
        stepDirection: Int = 0,
    ) {
        val nextEpoch = if (current.isRefining) {
            BubbleDetectorNative.activeEpoch
        } else {
            BubbleDetectorNative.bumpEpoch()
        }
        val prevHasFull = activeContext?.takeIf { it.sessionId == current.sessionId }?.hasFullPageList ?: false
        if (current.displayStyle == BubbleDisplayStyle.NATURAL_STICKER && coordinator.canUseNativeStickerPipeline()) {
            cropJob?.cancel()
            cropJob = scope.launch {
                computeAndApplyNativeStickerInSession(
                    sessionId = current.sessionId,
                    hit = hit,
                    bubbles = current.bubbles,
                    index = newIndex,
                    localOnly = current.localOnly,
                    triggerMode = current.triggerMode,
                    zoom = current.activeZoom,
                    isRefining = current.isRefining,
                    hasFullPageList = prevHasFull,
                    jobEpoch = nextEpoch,
                    stepDirection = stepDirection,
                    fallbackIndex = current.currentIndex,
                )
            }
            return
        }
        cropJob?.cancel()
        activeContext = ActivePopupContext(
            sessionId = current.sessionId,
            hit = hit,
            tapX = hit.effectiveX,
            tapY = hit.effectiveY,
            hasFullPageList = prevHasFull,
            activeMaskData = null,
        )
        updateClassicOrFallbackPopupGeometryAndCrop(
            sessionId = current.sessionId,
            hit = hit,
            bubbles = current.bubbles,
            index = newIndex,
            localOnly = current.localOnly,
            triggerMode = current.triggerMode,
            displayStyle = current.displayStyle,
            zoom = current.activeZoom,
            isRefining = current.isRefining,
            jobEpoch = nextEpoch,
        )
    }

    private suspend fun computeAndApplyNativeStickerInSession(
        sessionId: Long,
        hit: BubbleTapHit,
        bubbles: List<BubbleCandidate>,
        index: Int,
        localOnly: Boolean,
        triggerMode: BubbleTriggerMode,
        zoom: Float,
        isRefining: Boolean,
        hasFullPageList: Boolean,
        jobEpoch: Int,
        stepDirection: Int = 0,
        fallbackIndex: Int? = null,
    ) {
        if (bubbles.isEmpty()) return
        val dir = when {
            stepDirection > 0 -> 1
            stepDirection < 0 -> -1
            else -> 0
        }
        var candidateIndex = index
        while (candidateIndex in bubbles.indices) {
            if (_popupState.value?.sessionId != sessionId || BubbleDetectorNative.isEpochCancelled(jobEpoch)) {
                return
            }
            val bubble = bubbles[candidateIndex]
            val geom = computePopupLayoutGeometry(hit, bubble, zoom)
            if (geom == null) {
                if (dir != 0) {
                    candidateIndex += dir
                    continue
                }
                break
            }
            val maskData = coordinator.predictNaturalStickerMask(hit, bubble, jobEpoch)
            if (coordinator.isCircuitBroken) {
                if (_popupState.value?.sessionId == sessionId) dismiss()
                return
            }
            if (_popupState.value?.sessionId != sessionId || BubbleDetectorNative.isEpochCancelled(jobEpoch)) {
                return
            }
            if (maskData == null) {
                if (dir != 0) {
                    candidateIndex += dir
                    continue
                }
                break
            }

            val tightRectDp = BubbleGeometry.effectiveRectToViewportDp(
                rect = maskData.tightEffective,
                contentRectPx = hit.contentRectPx,
                effectiveW = hit.slotKey.effectiveW,
                effectiveH = hit.slotKey.effectiveH,
                density = geom.density,
            )
            val effectiveTightRectDp = if (tightRectDp.width() > 0f && tightRectDp.height() > 0f) {
                tightRectDp
            } else {
                geom.sourceRectDp
            }
            val refinedPlacement = BubbleGeometry.computeInPlaceStickerPlacement(
                tightRectDp = effectiveTightRectDp,
                viewportWidthDp = geom.viewportWidthDp,
                viewportHeightDp = geom.viewportHeightDp,
                insetsDp = geom.insetsDp,
                zoom = zoom,
                density = geom.density,
                einkMode = coordinator.einkMode,
            )

            val memSticker = coordinator.composeNaturalStickerFromMemory(
                hit = hit,
                maskData = maskData,
                placement = refinedPlacement,
                jobEpoch = jobEpoch,
            )
            if (coordinator.isCircuitBroken) {
                recycleSticker(memSticker)
                if (_popupState.value?.sessionId == sessionId) dismiss()
                return
            }
            val live = _popupState.value
            if (live == null || live.sessionId != sessionId || live.slotKey != hit.slotKey) {
                recycleSticker(memSticker)
                return
            }
            if (memSticker == null) {
                if (dir != 0) {
                    candidateIndex += dir
                    continue
                }
                break
            }

            activeContext = ActivePopupContext(
                sessionId = sessionId,
                hit = hit,
                tapX = hit.effectiveX,
                tapY = hit.effectiveY,
                hasFullPageList = hasFullPageList,
                activeMaskData = maskData,
            )
            _popupState.value = BubblePopupState(
                sessionId = sessionId,
                slotKey = hit.slotKey,
                bubbles = bubbles,
                currentIndex = candidateIndex,
                localOnly = localOnly,
                triggerMode = triggerMode,
                activeZoom = zoom,
                sourceRectDp = effectiveTightRectDp,
                scaleResult = geom.scaleResult,
                placementResult = geom.placementResult,
                cropBitmap = memSticker.foreground,
                isRefining = if (!isRefining) false else live.isRefining,
                isHighResCrop = false,
                displayStyle = BubbleDisplayStyle.NATURAL_STICKER,
                stickerPlacement = refinedPlacement,
                stickerForegroundBitmap = memSticker.foreground,
                stickerShadowBitmap = memSticker.shadow,
            )

            if (coordinator.budget.allowHighResDecodeRegion) {
                upgradeNaturalStickerHd(
                    sessionId = sessionId,
                    hit = hit,
                    bubble = bubble,
                    zoom = zoom,
                    maskData = maskData,
                    placement = refinedPlacement,
                    jobEpoch = jobEpoch,
                )
            }
            return
        }

        // 3A-P2-1: No valid bubble found in stepping direction — preserve the active valid bubble
        // while ensuring `bubbles = fullBubbles` and `isRefining = false` are never lost or stuck.
        val live = _popupState.value ?: return
        if (live.sessionId != sessionId || live.slotKey != hit.slotKey) return
        if (hasFullPageList) {
            activeContext = activeContext?.takeIf { it.sessionId == sessionId }?.copy(hasFullPageList = true)
        }
        val safeFallbackIndex = (fallbackIndex ?: live.currentIndex).coerceIn(0, bubbles.lastIndex)
        val settledRefining = if (!isRefining) false else live.isRefining
        if (live.bubbles != bubbles || live.currentIndex != safeFallbackIndex || live.isRefining != settledRefining) {
            _popupState.value = live.copy(
                bubbles = bubbles,
                currentIndex = safeFallbackIndex,
                isRefining = settledRefining,
            )
        }
    }

    private suspend fun recomposeStickerForMask(
        sessionId: Long,
        hit: BubbleTapHit,
        bubble: BubbleCandidate,
        zoom: Float,
        maskData: NaturalStickerMaskData,
        placement: InPlaceStickerPlacement,
        jobEpoch: Int,
    ) {
        val memSticker = coordinator.composeNaturalStickerFromMemory(
            hit = hit,
            maskData = maskData,
            placement = placement,
            jobEpoch = jobEpoch,
        )
        if (coordinator.isCircuitBroken) {
            recycleSticker(memSticker)
            if (_popupState.value?.sessionId == sessionId) dismiss()
            return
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
                recycleSticker(memSticker)
                return
            }
            _popupState.value = live.copy(
                stickerPlacement = placement,
                stickerForegroundBitmap = memSticker.foreground,
                stickerShadowBitmap = memSticker.shadow,
                cropBitmap = memSticker.foreground,
            )
        }
        if (coordinator.budget.allowHighResDecodeRegion) {
            upgradeNaturalStickerHd(
                sessionId = sessionId,
                hit = hit,
                bubble = bubble,
                zoom = zoom,
                maskData = maskData,
                placement = placement,
                jobEpoch = jobEpoch,
            )
        }
    }

    private suspend fun upgradeNaturalStickerHd(
        sessionId: Long,
        hit: BubbleTapHit,
        bubble: BubbleCandidate,
        zoom: Float,
        maskData: NaturalStickerMaskData,
        placement: InPlaceStickerPlacement,
        jobEpoch: Int,
    ) {
        val hdSticker = coordinator.composeNaturalStickerFromCachedDisk(
            hit = hit,
            maskData = maskData,
            placement = placement,
            jobEpoch = jobEpoch,
        )
        if (coordinator.isCircuitBroken) {
            recycleSticker(hdSticker)
            if (_popupState.value?.sessionId == sessionId) dismiss()
            return
        }
        if (hdSticker == null) return
        val live = _popupState.value
        if (live == null ||
            live.sessionId != sessionId ||
            live.slotKey != hit.slotKey ||
            live.currentBubble != bubble ||
            live.activeZoom != zoom ||
            live.displayStyle != BubbleDisplayStyle.NATURAL_STICKER
        ) {
            recycleSticker(hdSticker)
            return
        }
        _popupState.value = live.copy(
            stickerPlacement = placement,
            stickerForegroundBitmap = hdSticker.foreground,
            stickerShadowBitmap = hdSticker.shadow,
            cropBitmap = hdSticker.foreground,
            isHighResCrop = true,
        )
    }

    private fun recycleSticker(sticker: NaturalStickerBitmaps?) {
        if (sticker == null) return
        if (!sticker.foreground.isRecycled) sticker.foreground.recycle()
        if (sticker.shadow != null && !sticker.shadow.isRecycled) sticker.shadow.recycle()
    }

    private fun updateClassicOrFallbackPopupGeometryAndCrop(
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
        val geom = computePopupLayoutGeometry(hit, bubble, zoom) ?: return false

        val initialStickerPlacement = if (displayStyle == BubbleDisplayStyle.NATURAL_STICKER) {
            BubbleGeometry.computeInPlaceStickerPlacement(
                tightRectDp = geom.sourceRectDp,
                viewportWidthDp = geom.viewportWidthDp,
                viewportHeightDp = geom.viewportHeightDp,
                insetsDp = geom.insetsDp,
                zoom = zoom,
                density = geom.density,
                einkMode = coordinator.einkMode,
            )
        } else {
            null
        }

        val fastMemoryCrop = coordinator.cropFromDisplayBitmap(hit, bubble, geom.scaleResult)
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
            sourceRectDp = geom.sourceRectDp,
            scaleResult = geom.scaleResult,
            placementResult = geom.placementResult,
            cropBitmap = fastMemoryCrop,
            isRefining = isRefining,
            isHighResCrop = false,
            displayStyle = displayStyle,
            stickerPlacement = initialStickerPlacement,
            stickerForegroundBitmap = null,
            stickerShadowBitmap = null,
        )

        if (coordinator.budget.allowHighResDecodeRegion) {
            cropJob?.cancel()
            cropJob = scope.launch {
                upgradeClassicHdCrop(sessionId, hit, bubble, zoom, geom.scaleResult)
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
        const val SINGLE_TAP_TIER2_RESCUE_MIN_SCORE: Float = 0.34f
        private const val SYNTHETIC_FALLBACK_SCORE_CEILING: Float = 0.24f
    }
}
