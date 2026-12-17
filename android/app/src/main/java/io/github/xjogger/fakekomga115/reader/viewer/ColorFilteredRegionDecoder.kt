package io.github.xjogger.fakekomga115.reader.viewer

import android.content.Context
import android.graphics.Bitmap
import android.graphics.Point
import android.graphics.Rect
import com.davemorrissey.labs.subscaleview.SubsamplingScaleImageView
import com.davemorrissey.labs.subscaleview.decoder.ImageRegionDecoder
import com.davemorrissey.labs.subscaleview.provider.InputProvider
import tachiyomi.decoder.ImageDecoder
import java.lang.reflect.Field
import java.util.concurrent.locks.ReadWriteLock

/**
 * Decorator around SSIV's [ImageRegionDecoder] that applies the active [PrecomputedColorLut]
 * in-place on every decoded high-resolution tile (API 26-32 / non-AGSL path).
 *
 * Eliminates the flash back to unfiltered colors when pinch-zooming past `minScale * 1.03f`
 * switches `TiledPage` from the downsampled base bitmap to SSIV's high-resolution tiles.
 */
internal class ColorFilteredRegionDecoder(
    private val delegate: ImageRegionDecoder,
    private val lutProvider: () -> PrecomputedColorLut?,
) : ImageRegionDecoder {

    constructor(
        delegate: ImageRegionDecoder,
        lut: PrecomputedColorLut?,
    ) : this(delegate, { lut })

    override fun init(context: Context, provider: InputProvider): Point =
        delegate.init(context, provider)

    override fun decodeRegion(sRect: Rect, sampleSize: Int): Bitmap {
        val decoded = delegate.decodeRegion(sRect, sampleSize)
        val lut = lutProvider()
        if (lut == null || lut.isIdentity) return decoded
        return applyLutToDecodedBitmap(decoded, lut)
    }

    override fun isReady(): Boolean = delegate.isReady()

    override fun recycle() = delegate.recycle()

    companion object {
        // Reflects 5 private SSIV fields (decoder/decoderLock/tileMap/Tile.bitmap/Tile.loading);
        // tightly coupled to proguard-rules.pro `-keep class com.davemorrissey.labs.subscaleview.** { *; }`. INVARIANT(§6.10)
        private val decoderField: Field? by lazy {
            runCatching {
                SubsamplingScaleImageView::class.java.getDeclaredField("decoder").apply {
                    isAccessible = true
                }
            }.getOrNull()
        }

        private val decoderLockField: Field? by lazy {
            runCatching {
                SubsamplingScaleImageView::class.java.getDeclaredField("decoderLock").apply {
                    isAccessible = true
                }
            }.getOrNull()
        }

        private val tileMapField: Field? by lazy {
            runCatching {
                SubsamplingScaleImageView::class.java.getDeclaredField("tileMap").apply {
                    isAccessible = true
                }
            }.getOrNull()
        }

        private val tileClass: Class<*>? by lazy {
            runCatching {
                SubsamplingScaleImageView::class.java.declaredClasses.firstOrNull { it.simpleName == "Tile" }
            }.getOrNull()
        }

        private val tileBitmapField: Field? by lazy {
            runCatching {
                tileClass?.getDeclaredField("bitmap")?.apply { isAccessible = true }
            }.getOrNull()
        }

        private val tileLoadingField: Field? by lazy {
            runCatching {
                tileClass?.getDeclaredField("loading")?.apply { isAccessible = true }
            }.getOrNull()
        }

        /**
         * Applies [lut] in-place when [bitmap] is a mutable `ARGB_8888` bitmap; otherwise
         * converts to a mutable `ARGB_8888` copy, recycles the original, and filters in-place.
         */
        fun applyLutToDecodedBitmap(bitmap: Bitmap, lut: PrecomputedColorLut): Bitmap {
            if (lut.isIdentity || bitmap.isRecycled) return bitmap
            if (bitmap.config == Bitmap.Config.ARGB_8888 && bitmap.isMutable) {
                lut.applyInPlace(bitmap)
                return bitmap
            }
            val mutableCopy = try {
                bitmap.copy(Bitmap.Config.ARGB_8888, true)
            } catch (_: OutOfMemoryError) {
                null
            } ?: return bitmap
            mutableCopy.setHasAlpha(bitmap.hasAlpha())
            bitmap.recycle()
            lut.applyInPlace(mutableCopy)
            return mutableCopy
        }

        /**
         * Wraps [view]'s active [ImageRegionDecoder] in a [ColorFilteredRegionDecoder] under
         * SSIV's `decoderLock.writeLock()`. Idempotent if already wrapped; safe no-op when
         * SSIV is displaying a direct bitmap or has not yet initialized its decoder.
         */
        fun installOn(
            view: SubsamplingScaleImageView,
            lutProvider: () -> PrecomputedColorLut?,
        ): Boolean {
            val decField = decoderField ?: return false
            val lockField = decoderLockField ?: return false
            return runCatching {
                val lock = lockField.get(view) as? ReadWriteLock ?: return false
                val writeLock = lock.writeLock()
                writeLock.lock()
                try {
                    val current = decField.get(view) as? ImageRegionDecoder ?: return false
                    if (current is ColorFilteredRegionDecoder) return true
                    decField.set(view, ColorFilteredRegionDecoder(current, lutProvider))
                    true
                } finally {
                    writeLock.unlock()
                }
            }.getOrDefault(false)
        }

        /**
         * Recycles cached non-loading tiles in [view]'s `tileMap` and resets `tileMap = null`
         * so the next `onDraw` re-initializes tiles through the installed [ColorFilteredRegionDecoder]
         * while preserving current zoom scale and pan center. INVARIANT(§6.10)
         */
        fun invalidateTiles(view: SubsamplingScaleImageView): Boolean {
            val mapField = tileMapField ?: return false
            val bmpField = tileBitmapField ?: return false
            val loadField = tileLoadingField ?: return false
            return runCatching {
                val map = mapField.get(view) as? Map<*, *> ?: return false
                for (tiles in map.values) {
                    val list = tiles as? Iterable<*> ?: continue
                    for (tile in list) {
                        if (tile == null) continue
                        val loading = loadField.getBoolean(tile)
                        if (!loading) {
                            val bmp = bmpField.get(tile) as? Bitmap
                            if (bmp != null && !bmp.isRecycled) {
                                bmp.recycle()
                            }
                            bmpField.set(tile, null)
                        }
                    }
                }
                mapField.set(view, null)
                view.invalidate()
                true
            }.getOrDefault(false)
        }
    }
}

/**
 * Decorator around `tachiyomi.decoder.ImageDecoder` that applies [PrecomputedColorLut]
 * in-place to decoded regions (for direct non-SSIV callers).
 */
internal class ColorFilteredImageDecoder(
    private val delegate: ImageDecoder,
    private val lutProvider: () -> PrecomputedColorLut?,
) {
    constructor(
        delegate: ImageDecoder,
        lut: PrecomputedColorLut?,
    ) : this(delegate, { lut })

    val width: Int get() = delegate.width
    val height: Int get() = delegate.height
    val isRecycled: Boolean get() = delegate.isRecycled

    fun decode(
        region: Rect = Rect(0, 0, width, height),
        sampleSize: Int = 1,
    ): Bitmap? {
        val decoded = delegate.decode(region, sampleSize) ?: return null
        val lut = lutProvider()
        if (lut == null || lut.isIdentity) return decoded
        return ColorFilteredRegionDecoder.applyLutToDecodedBitmap(decoded, lut)
    }

    fun recycle() = delegate.recycle()
}
