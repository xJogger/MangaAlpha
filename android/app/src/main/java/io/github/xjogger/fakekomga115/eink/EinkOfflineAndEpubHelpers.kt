// INVARIANT(§6.17)

package io.github.xjogger.fakekomga115.eink

import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.offline.OfflineDownloadRequest
import io.github.xjogger.fakekomga115.offline.OfflineMediaKind

/**
 * Pure conversion & formatting helpers bridging E-Ink bookshelf DTOs, EPUB download progress,
 * and shared offline download requests.
 */
internal object EinkOfflineAndEpubHelpers {
    fun toOfflineRequest(book: EinkBookItem, fallbackSeriesTitle: String, fallbackIndex: Int): OfflineDownloadRequest {
        val parsedSort = book.numberSort?.takeIf { it.isFinite() }
            ?: book.number.trim().toDoubleOrNull()
            ?: (fallbackIndex + 1).toDouble()
        return OfflineDownloadRequest(
            bookId = book.id,
            seriesId = book.seriesId,
            seriesTitle = book.seriesTitle.ifBlank { fallbackSeriesTitle },
            bookTitle = book.title.ifBlank { book.name.ifBlank { book.id } },
            bookNumberLabel = book.number,
            bookNumberSort = parsedSort,
            mediaKind = if (book.isTextOrDrmEpub) OfflineMediaKind.EPUB_REFLOW else OfflineMediaKind.COMIC_PAGES,
            pagesCountHint = book.pagesCount,
            epubDownloadPath = book.fileDownloadUrl,
            lastReadPage = book.readProgress?.page ?: 0,
            readCompleted = book.readProgress?.completed == true,
            parentBookId = book.parentBookId,
        )
    }

    fun formatEpubDownloadProgressLocalized(loaded: Long, total: Long): String = when {
        total > 0L -> {
            val pct = ((loaded.coerceAtLeast(0L) * 100L) / total).toInt().coerceIn(0, 100)
            AppStrings.trf("正在下载 EPUB… %d%%", pct)
        }
        loaded > 0L -> {
            val mb = (loaded / (1024.0 * 1024.0)).coerceAtLeast(0.1)
            AppStrings.trf("正在下载 EPUB… %.1f MiB", mb)
        }
        else -> AppStrings.tr("正在下载 EPUB…")
    }

    fun buildShelfTiles(
        route: EinkRoute,
        seriesItems: List<EinkSeriesItem>,
        bookItems: List<EinkBookItem>,
        collectionItems: List<EinkCollectionItem>,
        readListItems: List<EinkReadListItem>,
        onOpenSeries: (EinkSeriesItem) -> Unit,
        onOpenBook: (EinkBookItem) -> Unit,
        onOpenCollection: (EinkCollectionItem) -> Unit,
        onOpenReadList: (EinkReadListItem) -> Unit,
    ): List<EinkTileModel> = when (route) {
        is EinkRoute.Home -> if (route.view == EinkHomeView.RECENT) {
            seriesTiles(seriesItems, onOpenSeries)
        } else {
            bookTiles(bookItems, includeSeriesTitle = true, onOpenBook)
        }
        is EinkRoute.Libraries, is EinkRoute.CollectionDetail -> seriesTiles(seriesItems, onOpenSeries)
        is EinkRoute.ReadListDetail, is EinkRoute.History -> bookTiles(bookItems, includeSeriesTitle = true, onOpenBook)
        is EinkRoute.Collections -> collectionItems.map { item ->
            EinkTileModel(
                id = item.id,
                title = item.name,
                badge = AppStrings.trf("%d部", item.seriesIds.size),
                invertedBadge = false,
                coverResource = EinkCoverResource.COLLECTIONS,
                coverItemId = item.id,
                onClick = { onOpenCollection(item) },
            )
        }
        is EinkRoute.ReadLists -> readListItems.map { item ->
            EinkTileModel(
                id = item.id,
                title = item.name,
                badge = AppStrings.trf("%d册", item.bookIds.size),
                invertedBadge = false,
                coverResource = EinkCoverResource.READLISTS,
                coverItemId = item.id,
                onClick = { onOpenReadList(item) },
            )
        }
        is EinkRoute.SeriesDetail, EinkRoute.Settings, EinkRoute.OfflineShelf -> emptyList()
    }

    private fun seriesTiles(items: List<EinkSeriesItem>, onOpenSeries: (EinkSeriesItem) -> Unit): List<EinkTileModel> =
        items.map { series ->
            val allRead = series.booksCount > 0 && series.booksReadCount >= series.booksCount
            EinkTileModel(
                id = series.id,
                title = series.title,
                badge = if (allRead) AppStrings.trf("✓ %d卷", series.booksCount) else AppStrings.trf("%d卷", series.booksCount),
                invertedBadge = allRead,
                coverResource = EinkCoverResource.SERIES,
                coverItemId = series.id,
                onClick = { onOpenSeries(series) },
            )
        }

    private fun bookTiles(
        items: List<EinkBookItem>,
        includeSeriesTitle: Boolean,
        onOpenBook: (EinkBookItem) -> Unit,
    ): List<EinkTileModel> = items.map { book ->
        val (badge, inverted) = formatBookBadge(book)
        val displayTitle = if (includeSeriesTitle && book.seriesTitle.isNotBlank() && book.seriesTitle != book.title) {
            "${book.seriesTitle} · ${book.title}"
        } else {
            book.title
        }
        EinkTileModel(
            id = book.id,
            title = displayTitle,
            badge = badge,
            invertedBadge = inverted,
            coverResource = EinkCoverResource.BOOKS,
            coverItemId = book.id,
            onClick = { onOpenBook(book) },
        )
    }
}
