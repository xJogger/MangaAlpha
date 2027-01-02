// INVARIANT(§6.3, §6.12)

package io.github.xjogger.fakekomga115.reader.data

import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.Color
import android.graphics.Rect
import tachiyomi.decoder.ImageDecoder
import java.io.BufferedInputStream
import java.io.ByteArrayOutputStream
import java.io.FileInputStream
import java.io.IOException
import java.io.InputStream
import kotlin.math.roundToInt

/**
 * Pure image export, cover encoding, and edge-color sampling helpers extracted from
 * [ReaderPageStore] to keep page-stream caching focused and under file-size ceilings.
 */
internal object ReaderPageImageExporter {
    private const val MAX_EXPORT_PIXELS = 16L * 1024 * 1024
    private const val MAX_ORIGINAL_COVER_BYTES = 4L * 1024 * 1024
    private const val MAX_COVER_BYTES = 8 * 1024 * 1024
    private const val MAX_COVER_DIMENSION = 2400
    private val PNG_HEADER = byteArrayOf(0x89.toByte(), 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a)

    fun export(
        input: FileInputStream,
        half: PageHalf,
        cropBorders: Boolean,
        forCover: Boolean,
    ): ExportedPageImage {
        var stream = input.buffered()
        if (half == PageHalf.FULL && !cropBorders && (!forCover || input.channel.size() <= MAX_ORIGINAL_COVER_BYTES)) {
            val extension = imageExtension(stream)
            if (extension != null) {
                val original = stream.readBytes()
                if (!forCover || fitsCover(original)) {
                    val mimeType = if (extension == "jpg") "image/jpeg" else "image/$extension"
                    return ExportedPageImage(original, mimeType, extension)
                }
                input.channel.position(0)
                stream = input.buffered()
            }
        }
        val decoder = ImageDecoder.newInstance(stream, cropBorders && half == PageHalf.FULL)
            ?: throw IOException("Unsupported image")
        try {
            val region = pageImageRegion(decoder, half, cropBorders)
            if (region.isEmpty) throw IOException("Invalid page dimensions")
            val maxDimension = maxOf(region.width(), region.height())
            var sample = 1
            while (region.width().toLong() * region.height() / sample / sample > MAX_EXPORT_PIXELS ||
                (forCover && maxDimension / sample > 2 * MAX_COVER_DIMENSION)
            ) sample *= 2
            val bitmap = decoder.decode(region, sample) ?: throw IOException("Unable to decode page")
            try {
                if (forCover) return encodeCover(bitmap, region)
                val output = ByteArrayOutputStream()
                val png = bitmap.hasAlpha()
                val format = if (png) Bitmap.CompressFormat.PNG else Bitmap.CompressFormat.JPEG
                if (!bitmap.compress(format, 95, output)) throw IOException("Unable to encode page")
                return ExportedPageImage(
                    output.toByteArray(),
                    if (png) "image/png" else "image/jpeg",
                    if (png) "png" else "jpg",
                )
            } finally {
                bitmap.recycle()
            }
        } finally {
            decoder.recycle()
        }
    }

    fun sampleEdgeColorFromBitmapStream(stream: InputStream, half: PageHalf): Int? {
        val options = BitmapFactory.Options().apply { inSampleSize = 16 }
        val bitmap = BitmapFactory.decodeStream(stream, null, options) ?: return null
        try {
            val region = half.region(bitmap.width, bitmap.height)
            if (region.isEmpty) return null
            return averageColor(
                intArrayOf(
                    bitmap.getPixel(region.left, region.top),
                    bitmap.getPixel(region.right - 1, region.top),
                    bitmap.getPixel(region.left, region.bottom - 1),
                    bitmap.getPixel(region.right - 1, region.bottom - 1),
                ),
            )
        } finally {
            bitmap.recycle()
        }
    }

    fun sampleEdgeColorFromRegionDecoder(stream: InputStream, half: PageHalf, cropBorders: Boolean): Int? {
        val decoder = ImageDecoder.newInstance(stream, cropBorders && half == PageHalf.FULL) ?: return null
        try {
            val bounds = pageImageRegion(decoder, half, cropBorders)
            if (bounds.isEmpty) return null
            val width = minOf(bounds.width(), 16)
            val height = minOf(bounds.height(), 16)
            val pixels = IntArray(4)
            for (index in pixels.indices) {
                val left = if (index % 2 == 0) bounds.left else bounds.right - width
                val top = if (index < 2) bounds.top else bounds.bottom - height
                val corner = decoder.decode(Rect(left, top, left + width, top + height)) ?: continue
                try {
                    pixels[index] = corner.getPixel(corner.width / 2, corner.height / 2)
                } finally {
                    corner.recycle()
                }
            }
            return averageColor(pixels)
        } finally {
            decoder.recycle()
        }
    }

    private fun imageExtension(stream: BufferedInputStream): String? {
        stream.mark(12)
        val header = ByteArray(12)
        var length = 0
        while (length < header.size) {
            val count = stream.read(header, length, header.size - length)
            if (count == -1) break
            length += count
        }
        stream.reset()
        return when {
            length >= 3 && header[0] == 0xff.toByte() && header[1] == 0xd8.toByte() &&
                header[2] == 0xff.toByte() -> "jpg"
            length >= 8 && header.copyOf(8).contentEquals(PNG_HEADER) -> "png"
            length >= 12 && String(header, 0, 4, Charsets.US_ASCII) == "RIFF" &&
                String(header, 8, 4, Charsets.US_ASCII) == "WEBP" -> "webp"
            length >= 6 && String(header, 0, 6, Charsets.US_ASCII) in listOf("GIF87a", "GIF89a") -> "gif"
            else -> null
        }
    }

    private fun fitsCover(original: ByteArray): Boolean {
        val options = BitmapFactory.Options().apply { inJustDecodeBounds = true }
        BitmapFactory.decodeByteArray(original, 0, original.size, options)
        return options.outWidth in 1..MAX_COVER_DIMENSION && options.outHeight in 1..MAX_COVER_DIMENSION
    }

    private fun encodeCover(bitmap: Bitmap, region: Rect): ExportedPageImage {
        val maxDimension = maxOf(region.width(), region.height())
        var limit = minOf(MAX_COVER_DIMENSION, maxOf(bitmap.width, bitmap.height))
        val output = ByteArrayOutputStream()
        while (true) {
            val scale = minOf(1.0, limit.toDouble() / maxDimension)
            val width = (region.width() * scale).roundToInt().coerceAtLeast(1)
            val height = (region.height() * scale).roundToInt().coerceAtLeast(1)
            val scaled = Bitmap.createScaledBitmap(bitmap, width, height, true)
            try {
                for (quality in intArrayOf(90, 80)) {
                    output.reset()
                    if (!scaled.compress(Bitmap.CompressFormat.JPEG, quality, output)) {
                        throw IOException("Unable to encode cover")
                    }
                    if (output.size() < MAX_COVER_BYTES) {
                        return ExportedPageImage(output.toByteArray(), "image/jpeg", "jpg")
                    }
                }
            } finally {
                if (scaled !== bitmap) scaled.recycle()
            }
            if (limit == 1) throw IOException("Cover exceeds upload limit")
            limit /= 2
        }
    }

    private fun averageColor(pixels: IntArray): Int? {
        val opaque = pixels.filter { Color.alpha(it) >= 128 }
        if (opaque.isEmpty()) return null
        return Color.rgb(
            opaque.sumOf(Color::red) / opaque.size,
            opaque.sumOf(Color::green) / opaque.size,
            opaque.sumOf(Color::blue) / opaque.size,
        )
    }
}
