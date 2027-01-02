// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import io.github.xjogger.fakekomga115.offline.OfflineDownloadRequest
import io.github.xjogger.fakekomga115.offline.OfflineMediaKind
import java.io.IOException
import java.util.Locale

/** Strictly locked 4-Tab bottom navigation bar for Android Standard (`MA-P04`). */
enum class MihonBottomTab(val labelKey: MihonText) {
    HOME(MihonText.HOME),
    LIBRARY(MihonText.LIBRARY),
    FAVORITES(MihonText.FAVORITES),
    SETTINGS(MihonText.SETTINGS),
}

/** Strictly locked 4 top sub-tabs under Tab 3 Favorites (`2.1A`). */
enum class MihonFavoritesSubTab(val labelKey: MihonText) {
    COLLECTIONS(MihonText.COLLECTIONS),
    READLISTS(MihonText.READLISTS),
    PAGE_FAVORITES(MihonText.PAGE_FAVORITES),
    DOWNLOADS(MihonText.DOWNLOADS),
}

/** Mihon-style tri-state filter chip: default -> include (+) -> exclude (-) -> default. */
enum class MihonTriState {
    NONE,
    INCLUDE,
    EXCLUDE;

    fun next(): MihonTriState = when (this) {
        NONE -> INCLUDE
        INCLUDE -> EXCLUDE
        EXCLUDE -> NONE
    }
}

enum class MihonReadFilter(val labelKey: MihonText, val queryParam: String?) {
    ALL(MihonText.ALL, null),
    UNREAD(MihonText.UNREAD, "UNREAD"),
    IN_PROGRESS(MihonText.IN_PROGRESS, "IN_PROGRESS"),
    READ(MihonText.READ, "READ"),
}

enum class MihonScrapeFilter(val labelKey: MihonText, val queryParam: String?) {
    ALL(MihonText.ALL, null),
    MATCHED(MihonText.MATCHED, "matched"),
    UNMATCHED(MihonText.UNMATCHED, "unmatched"),
}

enum class MihonNsfwFilter(val labelKey: MihonText, val queryParam: String?) {
    ALL(MihonText.ALL, null),
    HIDE(MihonText.HIDE_NSFW, "exclude"),
    ONLY(MihonText.ONLY_NSFW, "only");

    fun effectiveQueryParam(canViewNsfw: Boolean): String? {
        if (!canViewNsfw) return null
        return queryParam
    }
}

enum class MihonSeriesSortField(
    val labelKey: MihonText,
    val apiField: String,
    val defaultAscending: Boolean,
    val supportsDirection: Boolean = true,
) {
    LAST_MODIFIED(MihonText.RECENTLY_UPDATED, "lastModifiedDate", defaultAscending = false),
    CREATED_DATE(MihonText.RECENTLY_ADDED, "createdDate", defaultAscending = false),
    TITLE(MihonText.SORT_BY_TITLE, "metadata.titleSort", defaultAscending = true),
    READ_DATE(MihonText.SORT_BY_LAST_READ, "readDate", defaultAscending = false),
    RANDOM(MihonText.SORT_RANDOM, "random", defaultAscending = false, supportsDirection = false);

    fun toQueryParam(ascending: Boolean): String = when {
        !supportsDirection -> apiField
        ascending -> "$apiField,asc"
        else -> "$apiField,desc"
    }
}

data class MihonLibraryFilterState(
    val libraryId: String? = null,
    val search: String = "",
    val authorFilter: String = "",
    val sortField: MihonSeriesSortField = MihonSeriesSortField.LAST_MODIFIED,
    val sortAscending: Boolean = false,
    val readFilter: MihonReadFilter = MihonReadFilter.ALL,
    val scrapeFilter: MihonScrapeFilter = MihonScrapeFilter.ALL,
    val mergeBangumi: Boolean = false,
    val nsfwFilter: MihonNsfwFilter = MihonNsfwFilter.ALL,
    val genreStates: Map<String, MihonTriState> = emptyMap(),
    val tagStates: Map<String, MihonTriState> = emptyMap(),
) {
    val sortQueryParam: String
        get() = sortField.toQueryParam(sortAscending)

    fun includedGenres(): List<String> =
        genreStates.entries.filter { it.value == MihonTriState.INCLUDE }.map { it.key }

    fun excludedGenres(): List<String> =
        genreStates.entries.filter { it.value == MihonTriState.EXCLUDE }.map { it.key }

    fun includedTags(): List<String> =
        tagStates.entries.filter { it.value == MihonTriState.INCLUDE }.map { it.key }

    fun excludedTags(): List<String> =
        tagStates.entries.filter { it.value == MihonTriState.EXCLUDE }.map { it.key }

    fun activeFilterCount(canViewNsfw: Boolean): Int {
        var count = 0
        if (readFilter != MihonReadFilter.ALL) count++
        if (scrapeFilter != MihonScrapeFilter.ALL) count++
        if (mergeBangumi) count++
        if (canViewNsfw && nsfwFilter != MihonNsfwFilter.ALL) count++
        if (authorFilter.isNotBlank()) count++
        count += genreStates.values.count { it != MihonTriState.NONE }
        count += tagStates.values.count { it != MihonTriState.NONE }
        return count
    }

    fun cycleGenre(name: String): MihonLibraryFilterState {
        val current = genreStates[name] ?: MihonTriState.NONE
        val next = current.next()
        val updated = LinkedHashMap(genreStates)
        if (next == MihonTriState.NONE) updated.remove(name) else updated[name] = next
        return copy(genreStates = updated)
    }

    fun cycleTag(name: String): MihonLibraryFilterState {
        val current = tagStates[name] ?: MihonTriState.NONE
        val next = current.next()
        val updated = LinkedHashMap(tagStates)
        if (next == MihonTriState.NONE) updated.remove(name) else updated[name] = next
        return copy(tagStates = updated)
    }

    fun withSortField(field: MihonSeriesSortField): MihonLibraryFilterState =
        if (field == sortField && field.supportsDirection) {
            copy(sortAscending = !sortAscending)
        } else {
            copy(sortField = field, sortAscending = field.defaultAscending)
        }

    fun resetFilters(): MihonLibraryFilterState = copy(
        authorFilter = "",
        readFilter = MihonReadFilter.ALL,
        scrapeFilter = MihonScrapeFilter.ALL,
        nsfwFilter = MihonNsfwFilter.ALL,
        genreStates = emptyMap(),
        tagStates = emptyMap(),
    )

    fun sanitizedForPermission(canViewNsfw: Boolean): MihonLibraryFilterState =
        if (!canViewNsfw && nsfwFilter != MihonNsfwFilter.ALL) {
            copy(nsfwFilter = MihonNsfwFilter.ALL)
        } else {
            this
        }
}

sealed interface MihonOverlayRoute {
    data object None : MihonOverlayRoute
    data class SeriesDetail(val seriesId: String) : MihonOverlayRoute
    data object History : MihonOverlayRoute
}

sealed interface MihonAppStage {
    data class Checking(val message: String) : MihonAppStage
    data class Setup(
        val initialUrl: String = "",
        val errorMessage: String? = null,
        val unclaimedOriginUrl: String? = null,
    ) : MihonAppStage
    data class Login(
        val originUrl: String,
        val isLocal: Boolean = false,
        val reason: String? = null,
    ) : MihonAppStage
    data object MainShell : MihonAppStage
}

data class MihonAuthStatus(
    val claimed: Boolean,
    val authenticated: Boolean,
    val userId: String,
    val username: String,
    val isAdmin: Boolean,
    val allowNsfw: Boolean,
    val showNsfw: Boolean,
    val version: String,
) {
    val canViewNsfw: Boolean
        get() = allowNsfw && showNsfw
}

data class MihonAuthorizedLibrary(
    val id: String,
    val name: String,
    val providerType: String,
    val hidden: Boolean,
)

data class MihonAccountProfile(
    val userId: String,
    val username: String,
    val isAdmin: Boolean,
    val allowNsfw: Boolean,
    val showNsfw: Boolean,
    val lowBandwidthMode: Boolean?,
    val lowBandwidthPolicy: String,
    val lowBandwidthEffective: Boolean,
    val authorizedLibraries: List<MihonAuthorizedLibrary>,
    val hiddenLibraryIds: Set<String>,
)

data class MihonLibrary(
    val id: String,
    val name: String,
    val providerType: String,
)

data class MihonAuthor(
    val name: String,
    val role: String = "",
)

data class MihonSeries(
    val id: String,
    val libraryId: String = "",
    val name: String,
    val title: String,
    val summary: String = "",
    val status: String = "",
    val publisher: String = "",
    val releaseDate: String = "",
    val bgmScore: Double? = null,
    val bgmRank: Int? = null,
    val scrapeStatus: String = "",
    val isNsfw: Boolean = false,
    val booksCount: Int = 0,
    val booksReadCount: Int = 0,
    val booksUnreadCount: Int = 0,
    val booksInProgressCount: Int = 0,
    val oneshot: Boolean = false,
    val authors: List<MihonAuthor> = emptyList(),
    val genres: List<String> = emptyList(),
    val tags: List<String> = emptyList(),
    val lastModified: String = "",
) {
    val effectiveUnreadCount: Int
        get() = if (booksUnreadCount > 0 || booksReadCount > 0 || booksCount <= 0) {
            (booksCount - booksReadCount).coerceAtLeast(0)
        } else {
            booksCount
        }
}

data class MihonBook(
    val id: String,
    val seriesId: String,
    val seriesTitle: String = "",
    val libraryId: String = "",
    val name: String,
    val title: String,
    val number: String = "",
    val numberSort: Double? = null,
    val pagesCount: Int = 0,
    val mediaProfile: String = "",
    val epubLayout: String = "",
    val fileDownloadUrl: String = "",
    val sizeFormatted: String = "",
    val readPage: Int = 0,
    val readCompleted: Boolean = false,
    val readLastModified: String = "",
    val lastModified: String = "",
    // #25 virtual chapter / collapsed pack fields
    val virtualChapter: Boolean = false,
    val parentBookId: String = "",
    val parentBookName: String = "",
    val packChapterIndex: Int = 0,
    val packChapterCount: Int = 0,
    val isVirtualPack: Boolean = false,
    val virtualPackParseState: String = "",
    val virtualChapterCount: Int = 0,
    val virtualChaptersReadCount: Int = 0,
    val virtualResumeChapterId: String = "",
    val virtualResumeChapterTitle: String = "",
) {
    val hasReadProgress: Boolean
        get() = readCompleted || readPage > 0

    val resumePage: Int
        get() = if (readCompleted) 1 else readPage.coerceAtLeast(1)

    val isParsedVirtualPack: Boolean
        get() = isVirtualPack && virtualPackParseState == VIRTUAL_STATE_PARSED && virtualChapterCount >= 2

    val isUnparsedArchive: Boolean
        get() = !virtualChapter && !isVirtualPack && virtualPackParseState == VIRTUAL_STATE_UNPARSED

    val isTextOrDrmEpub: Boolean
        get() {
            val layout = epubLayout.trim().lowercase(Locale.ROOT)
            if (layout == "reflow" || layout == "drm" || layout == "reflowable") return true
            val profile = mediaProfile.trim().uppercase(Locale.ROOT)
            if (profile == "EPUB") {
                val isPrePaginated = layout == "pre_paginated" || layout == "fixed"
                if (!isPrePaginated || pagesCount <= 0) return true
            }
            return false
        }

    companion object {
        const val VIRTUAL_STATE_UNPARSED = "unparsed"
        const val VIRTUAL_STATE_SINGLE = "single"
        const val VIRTUAL_STATE_PARSED = "parsed"
    }
}

data class MihonSeriesDetail(
    val series: MihonSeries,
    val books: List<MihonBook>,
    val booksTotal: Long = books.size.toLong(),
    val hasMoreBooks: Boolean = false,
    val totalSize: String = "",
    val libraryName: String = "",
    val libraryProvider: String = "",
    val startTargetBookId: String = "",
    val startTargetPage: Int = 1,
    val startTargetVirtualResumeChapterId: String = "",
    val startTargetVirtualResumeChapterTitle: String = "",
)

data class MihonSeriesBooksSlice(
    val books: List<MihonBook>,
    val booksTotal: Long,
    val hasMoreBooks: Boolean,
)

data class MihonPageFavorite(
    val id: String,
    val bookId: String,
    val seriesId: String,
    val pageNumber: Int,
    val seriesTitle: String,
    val bookTitle: String,
    val bookNumberLabel: String,
    val isNsfw: Boolean,
    val width: Int,
    val height: Int,
    val mimeType: String,
    val sourceAvailable: Boolean,
    val thumbnailUrl: String,
    val imageUrl: String,
    val downloadUrl: String,
    val createdAt: String,
)

data class MihonHistoryEntry(
    val groupKey: String,
    val dayKey: String,
    val seriesTitle: String,
    val book: MihonBook,
)

data class MihonCollection(
    val id: String,
    val name: String,
    val seriesIds: List<String>,
    val lastModified: String = "",
)

data class MihonReadList(
    val id: String,
    val name: String,
    val summary: String,
    val bookIds: List<String>,
    val lastModified: String = "",
)

data class MihonTaxonomyStat(
    val name: String,
    val count: Int,
)

data class MihonPage<T>(
    val content: List<T>,
    val totalElements: Long,
    val totalPages: Int,
    val number: Int,
    val size: Int,
) {
    val hasMore: Boolean
        get() = when {
            totalPages > 0 -> number + 1 < totalPages
            size > 0 -> content.size >= size && (number + 1L) * size < totalElements
            else -> false
        }
}

/** `#25 4.1A` detail layout classification: Case 1 single pack vs Case 2 mixed/standard list. */
sealed interface SeriesDetailPackLayout {
    data class SingleMultiChapterPack(val packBook: MihonBook) : SeriesDetailPackLayout
    data class MixedOrStandard(val books: List<MihonBook>) : SeriesDetailPackLayout
}

data class ChapterRangeSlice(
    val index: Int,
    val startIndex: Int,
    val endExclusive: Int,
    val displayStart: Int,
    val displayEnd: Int,
)

object VirtualPackLayoutHelper {
    const val DEFAULT_RANGE_SLICE_SIZE = 50

    fun classifySeriesDetailLayout(
        books: List<MihonBook>,
        booksTotal: Long = books.size.toLong(),
    ): SeriesDetailPackLayout {
        if (booksTotal == 1L && books.size == 1 && books[0].isVirtualPack) {
            return SeriesDetailPackLayout.SingleMultiChapterPack(books[0])
        }
        return SeriesDetailPackLayout.MixedOrStandard(books)
    }

    fun buildChapterRangeSlices(
        totalChapters: Int,
        chunkSize: Int = DEFAULT_RANGE_SLICE_SIZE,
    ): List<ChapterRangeSlice> {
        if (totalChapters <= 0 || chunkSize <= 0) return emptyList()
        val out = ArrayList<ChapterRangeSlice>((totalChapters + chunkSize - 1) / chunkSize)
        var start = 0
        var sliceIdx = 0
        while (start < totalChapters) {
            val end = minOf(start + chunkSize, totalChapters)
            out.add(
                ChapterRangeSlice(
                    index = sliceIdx,
                    startIndex = start,
                    endExclusive = end,
                    displayStart = start + 1,
                    displayEnd = end,
                ),
            )
            start = end
            sliceIdx++
        }
        return out
    }

    fun resolvePackResumeChapter(
        chapters: List<MihonBook>,
        resumeChapterId: String = "",
    ): MihonBook? {
        if (chapters.isEmpty()) return null
        if (resumeChapterId.isNotBlank()) {
            chapters.firstOrNull { it.id == resumeChapterId }?.let { return it }
        }
        chapters.firstOrNull { it.hasReadProgress && !it.readCompleted }?.let { return it }
        chapters.firstOrNull { !it.readCompleted }?.let { return it }
        return chapters.first()
    }

    /**
     * Resolves the target book or virtual chapter to resume for a series detail screen.
     *
     * Always returns `page = 0` so `NativeReaderActivity` resolves the book/virtual-chapter's own
     * relative `resumePage` and local snapshot via `ReaderProgressConflictController`, never
     * passing a parent pack's absolute `startTargetPage` into a virtual chapter.
     */
    fun resolveSeriesResumeTarget(
        detail: MihonSeriesDetail,
        singlePackChapters: List<MihonBook> = emptyList(),
    ): Pair<MihonBook, Int>? {
        if (singlePackChapters.isNotEmpty()) {
            val targetId = detail.startTargetVirtualResumeChapterId
                .ifBlank { detail.books.firstOrNull()?.virtualResumeChapterId.orEmpty() }
            val chosen = resolvePackResumeChapter(singlePackChapters, targetId) ?: return null
            return chosen to 0
        }
        if (detail.startTargetVirtualResumeChapterId.isNotBlank()) {
            val pack = detail.books.firstOrNull { it.id == detail.startTargetBookId } ?: detail.books.firstOrNull()
            val synthetic = MihonBook(
                id = detail.startTargetVirtualResumeChapterId,
                seriesId = detail.series.id,
                seriesTitle = detail.series.title,
                name = detail.startTargetVirtualResumeChapterTitle.ifBlank { detail.series.title },
                title = detail.startTargetVirtualResumeChapterTitle.ifBlank { detail.series.title },
                virtualChapter = true,
                parentBookId = pack?.id.orEmpty(),
            )
            return synthetic to 0
        }
        if (detail.startTargetBookId.isNotBlank()) {
            detail.books.firstOrNull { it.id == detail.startTargetBookId }?.let { target ->
                if (target.isParsedVirtualPack && target.virtualResumeChapterId.isNotBlank()) {
                    val synthetic = target.copy(
                        id = target.virtualResumeChapterId,
                        title = target.virtualResumeChapterTitle.ifBlank { target.title },
                        virtualChapter = true,
                        parentBookId = target.id,
                        isVirtualPack = false,
                        readPage = 0,
                        readCompleted = false,
                    )
                    return synthetic to 0
                }
                return target to 0
            }
        }
        val firstUnread = detail.books.firstOrNull { !it.readCompleted } ?: detail.books.firstOrNull() ?: return null
        if (firstUnread.isParsedVirtualPack && firstUnread.virtualResumeChapterId.isNotBlank()) {
            val synthetic = firstUnread.copy(
                id = firstUnread.virtualResumeChapterId,
                title = firstUnread.virtualResumeChapterTitle.ifBlank { firstUnread.title },
                virtualChapter = true,
                parentBookId = firstUnread.id,
                isVirtualPack = false,
                readPage = 0,
                readCompleted = false,
            )
            return synthetic to 0
        }
        return firstUnread to 0
    }

    fun toOfflineDownloadRequest(
        book: MihonBook,
        seriesTitle: String,
        fallbackIndex: Int,
    ): OfflineDownloadRequest = OfflineDownloadRequest(
        bookId = book.id,
        seriesId = book.seriesId,
        seriesTitle = seriesTitle.ifBlank { book.seriesTitle },
        bookTitle = book.title.ifBlank { book.name },
        bookNumberLabel = book.number,
        bookNumberSort = book.numberSort ?: (fallbackIndex + 1).toDouble(),
        mediaKind = if (book.isTextOrDrmEpub) OfflineMediaKind.EPUB_REFLOW else OfflineMediaKind.COMIC_PAGES,
        pagesCountHint = book.pagesCount,
        epubDownloadPath = book.fileDownloadUrl,
        lastReadPage = book.readPage,
        readCompleted = book.readCompleted,
        parentBookId = book.parentBookId,
    )
}

class MihonUnauthorizedException(
    message: String = MihonStrings.tr(MihonText.SESSION_EXPIRED),
) : IOException(message)

class MihonHttpException(
    val statusCode: Int,
    val errorCode: String = "",
    val serverMessage: String = "",
) : IOException(serverMessage.ifBlank { "HTTP $statusCode" })
