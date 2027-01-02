// INVARIANT(§6.17)

package io.github.xjogger.fakekomga115.reader.data

import io.github.xjogger.fakekomga115.offline.OfflineBookManifest
import io.github.xjogger.fakekomga115.offline.OfflineComicBundle
import io.github.xjogger.fakekomga115.offline.OfflineMediaKind
import io.github.xjogger.fakekomga115.offline.OfflinePageDataSource
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import org.json.JSONObject
import java.util.Locale

internal data class OfflineReaderBookLoad(
    val book: ReaderBook,
    val pagesResponse: ReaderPagesResponse,
    val series: ReaderSeries,
    val loadStatus: BookLoadStatus,
    val manifest: OfflineBookManifest,
)

/**
 * Translates [OfflineComicBundle] manifests & page tables into internal reader domain models
 * so `NativeReaderActivity` can open downloaded books with strictly zero HTTP requests.
 */
internal object OfflineReaderAdapter {
    fun loadBook(dataSource: OfflinePageDataSource, bookId: String): OfflineReaderBookLoad? {
        val bundle = dataSource.loadComicBundle(bookId) ?: return null
        val manifest = bundle.manifest
        val directionHint = parseOfflineReadingDirection(
            bundle.pagesIndex.readingDirectionHint.ifBlank { manifest.readingDirection },
        )
        val book = toReaderBook(manifest, directionHint)
        val pages = bundle.pagesIndex.pages.map { rec ->
            val size = if (rec.width > 0 && rec.height > 0) PageSize(rec.width, rec.height) else null
            ReaderPage(number = rec.number, initialSize = size, sizeBytes = rec.sizeBytes)
        }
        val pagesResponse = ReaderPagesResponse(pages = pages, readingDirectionHint = directionHint)
        val series = toReaderSeries(manifest)
        val loadStatus = BookLoadStatus(
            active = false,
            bookId = manifest.bookId,
            stage = "ready",
            message = "",
            provider = "local",
            pageNumber = manifest.resumePage,
            bytesLoaded = manifest.bytesOnDisk,
            bytesTotal = manifest.bytesOnDisk,
            pagesFound = pages.size,
            elapsedMs = 0L,
        )
        return OfflineReaderBookLoad(
            book = book,
            pagesResponse = pagesResponse,
            series = series,
            loadStatus = loadStatus,
            manifest = manifest,
        )
    }

    fun findSibling(
        dataSource: OfflinePageDataSource,
        currentBook: ReaderBook,
        forward: Boolean,
    ): ReaderBook? {
        val siblingManifest = dataSource.findSibling(currentBook.seriesId, currentBook.id, forward) ?: return null
        return toReaderBook(siblingManifest, parseOfflineReadingDirection(siblingManifest.readingDirection))
    }

    fun toReaderBook(
        manifest: OfflineBookManifest,
        directionHint: ReadingMode? = parseOfflineReadingDirection(manifest.readingDirection),
    ): ReaderBook = ReaderBook(
        id = manifest.bookId,
        seriesId = manifest.seriesId,
        title = manifest.bookTitle,
        numberLabel = manifest.bookNumberLabel,
        resumePage = manifest.resumePage,
        sizeBytes = manifest.bytesOnDisk,
        fileName = manifest.epubFileName.ifBlank { manifest.bookTitle },
        epubLayout = if (manifest.mediaKind == OfflineMediaKind.EPUB_REFLOW) "reflow" else "",
        readingDirectionHint = directionHint,
        fileDownloadPath = manifest.epubDownloadPath.takeIf { it.isNotBlank() },
        remoteProgress = null,
    )

    fun toReaderSeries(manifest: OfflineBookManifest): ReaderSeries {
        val metadata = JSONObject()
            .put("title", manifest.seriesTitle.ifBlank { manifest.seriesId })
        val normalizedDir = normalizeSeriesDirectionWire(manifest.readingDirection)
        if (normalizedDir.isNotEmpty()) {
            metadata.put("readingDirection", normalizedDir)
        }
        val data = JSONObject()
            .put("id", manifest.seriesId)
            .put("name", manifest.seriesTitle.ifBlank { manifest.seriesId })
            .put("metadata", metadata)
        return ReaderSeries(
            data = data,
            explicitDirectionSupported = normalizedDir.isNotEmpty(),
            readingDirectionLock = false,
        )
    }

    fun parseOfflineReadingDirection(raw: String?): ReadingMode? =
        when (raw?.trim()?.uppercase(Locale.ROOT)) {
            "RTL", "RIGHT_TO_LEFT" -> ReadingMode.RIGHT_TO_LEFT
            "LTR", "LEFT_TO_RIGHT" -> ReadingMode.LEFT_TO_RIGHT
            "WEBTOON" -> ReadingMode.WEBTOON
            "VERTICAL" -> ReadingMode.VERTICAL
            else -> null
        }

    private fun normalizeSeriesDirectionWire(raw: String): String =
        when (raw.trim().uppercase(Locale.ROOT)) {
            "RTL", "RIGHT_TO_LEFT" -> "RIGHT_TO_LEFT"
            "LTR", "LEFT_TO_RIGHT" -> "LEFT_TO_RIGHT"
            "WEBTOON" -> "WEBTOON"
            "VERTICAL" -> "VERTICAL"
            else -> ""
        }
}
