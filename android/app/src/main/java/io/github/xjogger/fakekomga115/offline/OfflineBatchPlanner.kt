// INVARIANT(§6.17)

package io.github.xjogger.fakekomga115.offline

import io.github.xjogger.fakekomga115.shell.ServerOrigin
import okhttp3.HttpUrl.Companion.toHttpUrl
import java.util.Locale

/**
 * Pure deterministic helpers for batch download planning (`3.2A`), offline page URL construction
 * (`3.1A`, strictly omitting `eink=1`), and magic-byte image type sniffing without `android.webkit`.
 */
object OfflineBatchPlanner {
    const val NEXT_UNREAD_DEFAULT_COUNT = 5

    private val PNG_MAGIC = byteArrayOf(
        0x89.toByte(), 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
    )

    /**
     * Selects target books in original order according to [preset], automatically skipping books
     * already in [OfflineDownloadStatus.COMPLETED].
     */
    fun selectBooks(
        candidates: List<OfflineDownloadRequest>,
        preset: OfflineBatchPreset,
        existingStatuses: Map<String, OfflineDownloadStatus> = emptyMap(),
    ): List<OfflineDownloadRequest> {
        if (candidates.isEmpty()) return emptyList()
        val eligible = ArrayList<OfflineDownloadRequest>(candidates.size)
        val seenIds = LinkedHashSet<String>()
        for (book in candidates) {
            if (!OfflinePathSafety.isValidId(book.bookId)) continue
            if (!seenIds.add(book.bookId)) continue
            if (existingStatuses[book.bookId] == OfflineDownloadStatus.COMPLETED) continue
            eligible.add(book)
        }
        return when (preset) {
            OfflineBatchPreset.EntireSeries -> eligible
            OfflineBatchPreset.AllUnread -> eligible.filter { !it.readCompleted }
            OfflineBatchPreset.Next5Unread -> eligible.filter { !it.readCompleted }.take(NEXT_UNREAD_DEFAULT_COUNT)
            is OfflineBatchPreset.CustomSelected -> {
                if (preset.bookIds.isEmpty()) emptyList()
                else eligible.filter { it.bookId in preset.bookIds }
            }
        }
    }

    /**
     * Builds the canonical offline page download URL (`3.1A`):
     * - `ORIGINAL`: `/api/v1/books/{id}/pages/{n}?updateProgress=false&low_bw=0`
     * - `DATA_SAVER_1280`: `/api/v1/books/{id}/pages/{n}?updateProgress=false&low_bw=1`
     *
     * Strictly NEVER appends `eink=1` so downloaded pages remain undithered for local resampling
     * and client-side AI bubble detection.
     */
    fun buildPageImageUrl(
        origin: ServerOrigin,
        bookId: String,
        pageNumber: Int,
        qualityMode: OfflineQualityMode,
    ): String {
        val safeBookId = OfflinePathSafety.requireSafeId(bookId)
        require(pageNumber >= 1) { "pageNumber must be >= 1" }
        return origin.url.toHttpUrl().newBuilder()
            .addPathSegment("api")
            .addPathSegment("v1")
            .addPathSegment("books")
            .addPathSegment(safeBookId)
            .addPathSegment("pages")
            .addPathSegment(pageNumber.toString())
            .addQueryParameter("updateProgress", "false")
            .addQueryParameter("low_bw", qualityMode.lowBwQueryValue.toString())
            .build()
            .toString()
    }

    fun buildBookMetadataUrl(origin: ServerOrigin, bookId: String): String {
        val safeBookId = OfflinePathSafety.requireSafeId(bookId)
        return origin.url.toHttpUrl().newBuilder()
            .addPathSegment("api")
            .addPathSegment("v1")
            .addPathSegment("books")
            .addPathSegment(safeBookId)
            .build()
            .toString()
    }

    fun buildBookPagesListUrl(origin: ServerOrigin, bookId: String): String {
        val safeBookId = OfflinePathSafety.requireSafeId(bookId)
        return origin.url.toHttpUrl().newBuilder()
            .addPathSegment("api")
            .addPathSegment("v1")
            .addPathSegment("books")
            .addPathSegment(safeBookId)
            .addPathSegment("pages")
            .build()
            .toString()
    }

    fun buildBookFileUrl(origin: ServerOrigin, bookId: String, explicitDownloadPath: String = ""): String {
        val safeBookId = OfflinePathSafety.requireSafeId(bookId)
        val trimmed = explicitDownloadPath.trim()
        if (trimmed.isNotEmpty()) {
            val resolved = origin.url.toHttpUrl().resolve(trimmed)?.toString()
            if (resolved != null && origin.contains(resolved)) {
                return resolved
            }
        }
        return origin.url.toHttpUrl().newBuilder()
            .addPathSegment("api")
            .addPathSegment("v1")
            .addPathSegment("books")
            .addPathSegment(safeBookId)
            .addPathSegment("file")
            .build()
            .toString()
    }

    fun buildBookThumbnailUrl(origin: ServerOrigin, bookId: String, userId: String): String {
        val safeBookId = OfflinePathSafety.requireSafeId(bookId)
        val builder = origin.url.toHttpUrl().newBuilder()
            .addPathSegment("api")
            .addPathSegment("v1")
            .addPathSegment("books")
            .addPathSegment(safeBookId)
            .addPathSegment("thumbnail")
            .addQueryParameter("placeholder", "0")
        val cleanUser = userId.trim()
        if (cleanUser.isNotEmpty()) {
            builder.addQueryParameter("u", cleanUser)
        }
        return builder.build().toString()
    }

    fun buildSeriesThumbnailUrl(origin: ServerOrigin, seriesId: String, userId: String): String {
        val safeSeriesId = OfflinePathSafety.requireSafeId(seriesId)
        val builder = origin.url.toHttpUrl().newBuilder()
            .addPathSegment("api")
            .addPathSegment("v1")
            .addPathSegment("series")
            .addPathSegment(safeSeriesId)
            .addPathSegment("thumbnail")
            .addQueryParameter("placeholder", "0")
        val cleanUser = userId.trim()
        if (cleanUser.isNotEmpty()) {
            builder.addQueryParameter("u", cleanUser)
        }
        return builder.build().toString()
    }

    /** Formats canonical 1-based zero-padded page filename such as `00001.jpg`. */
    fun formatPageFileName(pageNumber: Int, extension: String): String {
        require(pageNumber >= 1) { "pageNumber must be >= 1" }
        val cleanExt = extension.trim().trimStart('.').lowercase(Locale.ROOT)
            .takeIf { it in ALLOWED_PAGE_EXTENSIONS } ?: "bin"
        return String.format(Locale.ROOT, "%05d.%s", pageNumber, cleanExt)
    }

    /**
     * Infers `(extension, mediaType)` from image magic header bytes and HTTP `Content-Type`
     * without touching `android.webkit.MimeTypeMap` (E-Ink Gate 3 safe).
     */
    fun inferImageExtensionAndMime(
        contentTypeHeader: String?,
        headerBytes: ByteArray,
        headerLength: Int = headerBytes.size,
    ): Pair<String, String> {
        val len = headerLength.coerceIn(0, headerBytes.size)
        if (len >= 3 &&
            headerBytes[0] == 0xFF.toByte() &&
            headerBytes[1] == 0xD8.toByte() &&
            headerBytes[2] == 0xFF.toByte()
        ) {
            return "jpg" to "image/jpeg"
        }
        if (len >= 8) {
            var pngMatch = true
            for (i in 0 until 8) {
                if (headerBytes[i] != PNG_MAGIC[i]) {
                    pngMatch = false
                    break
                }
            }
            if (pngMatch) return "png" to "image/png"
        }
        if (len >= 12 &&
            headerBytes[0] == 'R'.code.toByte() &&
            headerBytes[1] == 'I'.code.toByte() &&
            headerBytes[2] == 'F'.code.toByte() &&
            headerBytes[3] == 'F'.code.toByte() &&
            headerBytes[8] == 'W'.code.toByte() &&
            headerBytes[9] == 'E'.code.toByte() &&
            headerBytes[10] == 'B'.code.toByte() &&
            headerBytes[11] == 'P'.code.toByte()
        ) {
            return "webp" to "image/webp"
        }
        if (len >= 6 &&
            headerBytes[0] == 'G'.code.toByte() &&
            headerBytes[1] == 'I'.code.toByte() &&
            headerBytes[2] == 'F'.code.toByte() &&
            headerBytes[3] == '8'.code.toByte() &&
            (headerBytes[4] == '7'.code.toByte() || headerBytes[4] == '9'.code.toByte()) &&
            headerBytes[5] == 'a'.code.toByte()
        ) {
            return "gif" to "image/gif"
        }
        if (len >= 12 &&
            headerBytes[4] == 'f'.code.toByte() &&
            headerBytes[5] == 't'.code.toByte() &&
            headerBytes[6] == 'y'.code.toByte() &&
            headerBytes[7] == 'p'.code.toByte()
        ) {
            val brand = String(headerBytes, 8, 4, Charsets.US_ASCII).lowercase(Locale.ROOT)
            if (brand.startsWith("avi")) return "avif" to "image/avif"
            if (brand.startsWith("hei") || brand.startsWith("mif")) return "heic" to "image/heic"
        }
        val normalizedMime = contentTypeHeader?.substringBefore(';')?.trim()?.lowercase(Locale.ROOT).orEmpty()
        return when (normalizedMime) {
            "image/jpeg", "image/jpg" -> "jpg" to "image/jpeg"
            "image/png" -> "png" to "image/png"
            "image/webp" -> "webp" to "image/webp"
            "image/gif" -> "gif" to "image/gif"
            "image/avif" -> "avif" to "image/avif"
            "image/heic", "image/heif" -> "heic" to "image/heic"
            "image/bmp" -> "bmp" to "image/bmp"
            else -> "bin" to (normalizedMime.ifEmpty { "application/octet-stream" })
        }
    }

    private val ALLOWED_PAGE_EXTENSIONS = setOf("jpg", "jpeg", "png", "webp", "gif", "avif", "heic", "bmp", "bin")
}
