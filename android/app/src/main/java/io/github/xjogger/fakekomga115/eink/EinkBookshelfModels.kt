package io.github.xjogger.fakekomga115.eink

import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.reader.model.EinkOffloadCapabilities
import java.io.IOException
import java.util.Locale

internal enum class EinkMainTab(val label: String) {
    HOME("首页"),
    LIBRARIES("书库"),
    COLLECTIONS("收藏"),
    READLISTS("列表"),
    HISTORY("历史"),
    SETTINGS("设置"),
}

internal enum class EinkHomeView(val label: String) {
    RECENT("最近添加"),
    CONTINUE("继续阅读"),
}

internal enum class EinkSeriesSort(val queryParam: String, val label: String) {
    LAST_MODIFIED("lastModifiedDate,desc", "最近更新"),
    CREATED_DATE("createdDate,desc", "最新入库"),
    TITLE("metadata.titleSort,asc", "标题"),
    BGM_RANK("bgmRank,asc", "Bangumi 排名");

    companion object {
        fun fromParam(raw: String?): EinkSeriesSort {
            val value = raw?.trim().orEmpty()
            for (item in entries) {
                if (item.queryParam == value) return item
            }
            return LAST_MODIFIED
        }
    }
}

internal sealed interface EinkAppStage {
    data class Checking(
        val message: String = AppStrings.tr("正在连接服务器…"),
        val allowSwitchServer: Boolean = true,
    ) : EinkAppStage
    data class ServerSetup(
        val initialUrl: String = "",
        val errorMessage: String? = null,
        val unclaimedHintUrl: String? = null,
    ) : EinkAppStage
    data class Login(
        val originUrl: String,
        val reason: String? = null,
    ) : EinkAppStage
    data object Shelf : EinkAppStage
    data class OfflineShelf(
        val originUrl: String,
        val isLocal: Boolean,
        val userId: String,
        val username: String,
        val returnStage: EinkAppStage,
    ) : EinkAppStage
}

internal sealed interface EinkRoute {
    data class Home(
        val view: EinkHomeView = EinkHomeView.RECENT,
        val search: String = "",
        val page: Int = 0,
    ) : EinkRoute

    data class Libraries(
        val libraryId: String? = null,
        val sort: EinkSeriesSort = EinkSeriesSort.LAST_MODIFIED,
        val mergeBangumi: Boolean = false,
        val search: String = "",
        val page: Int = 0,
    ) : EinkRoute

    data class Collections(
        val search: String = "",
        val page: Int = 0,
    ) : EinkRoute

    data class CollectionDetail(
        val collectionId: String,
        val collectionName: String = "",
        val search: String = "",
        val page: Int = 0,
    ) : EinkRoute

    data class ReadLists(
        val search: String = "",
        val page: Int = 0,
    ) : EinkRoute

    data class ReadListDetail(
        val readListId: String,
        val readListName: String = "",
        val search: String = "",
        val page: Int = 0,
    ) : EinkRoute

    data class History(
        val search: String = "",
        val page: Int = 0,
    ) : EinkRoute

    data class SeriesDetail(
        val seriesId: String,
        val page: Int = 0,
    ) : EinkRoute

    data object Settings : EinkRoute

    data object OfflineShelf : EinkRoute
}

/**
 * Per-stack-layer pagination context so routes with different layout heights (such as a shelf
 * grid with filter/nav bars vs. a series detail view without them) keep isolated page sizes and
 * layout epochs instead of overwriting each other on push/pop. INVARIANT(§6.12)
 */
internal data class EinkRouteEntry(
    val id: Long,
    val route: EinkRoute,
    val pageSize: Int = 0,
    val layoutEpoch: Int = 0,
)

internal fun EinkRoute.mainTab(): EinkMainTab? = when (this) {
    is EinkRoute.Home -> EinkMainTab.HOME
    is EinkRoute.Libraries -> EinkMainTab.LIBRARIES
    is EinkRoute.Collections, is EinkRoute.CollectionDetail -> EinkMainTab.COLLECTIONS
    is EinkRoute.ReadLists, is EinkRoute.ReadListDetail -> EinkMainTab.READLISTS
    is EinkRoute.History -> EinkMainTab.HISTORY
    EinkRoute.Settings -> EinkMainTab.SETTINGS
    is EinkRoute.SeriesDetail, EinkRoute.OfflineShelf -> null
}

internal fun EinkRoute.withPage(nextPage: Int): EinkRoute {
    val safePage = nextPage.coerceAtLeast(0)
    return when (this) {
        is EinkRoute.Home -> copy(page = safePage)
        is EinkRoute.Libraries -> copy(page = safePage)
        is EinkRoute.Collections -> copy(page = safePage)
        is EinkRoute.CollectionDetail -> copy(page = safePage)
        is EinkRoute.ReadLists -> copy(page = safePage)
        is EinkRoute.ReadListDetail -> copy(page = safePage)
        is EinkRoute.History -> copy(page = safePage)
        is EinkRoute.SeriesDetail -> copy(page = safePage)
        EinkRoute.Settings, EinkRoute.OfflineShelf -> this
    }
}

internal fun EinkRoute.currentPage(): Int = when (this) {
    is EinkRoute.Home -> page
    is EinkRoute.Libraries -> page
    is EinkRoute.Collections -> page
    is EinkRoute.CollectionDetail -> page
    is EinkRoute.ReadLists -> page
    is EinkRoute.ReadListDetail -> page
    is EinkRoute.History -> page
    is EinkRoute.SeriesDetail -> page
    EinkRoute.Settings, EinkRoute.OfflineShelf -> 0
}

internal data class EinkAuthStatus(
    val claimed: Boolean,
    val authenticated: Boolean,
    val userId: String,
    val username: String,
    val isAdmin: Boolean,
    val version: String,
    val einkOffloadCapabilities: EinkOffloadCapabilities? = null,
)

internal data class EinkLoginResult(
    val userId: String,
    val username: String,
    val isAdmin: Boolean,
)

internal data class EinkLibrary(
    val id: String,
    val name: String,
    val providerType: String,
)

internal data class EinkPage<T>(
    val content: List<T>,
    val totalElements: Long,
    val totalPages: Int,
    val number: Int,
    val size: Int,
) {
    val effectiveTotalPages: Int
        get() = when {
            totalPages > 0 -> totalPages
            totalElements > 0L && size > 0 -> ((totalElements + size - 1L) / size).toInt().coerceAtLeast(1)
            else -> 1
        }
}

internal data class EinkSeriesItem(
    val id: String,
    val libraryId: String = "",
    val name: String,
    val title: String,
    val summary: String = "",
    val booksCount: Int = 0,
    val booksReadCount: Int = 0,
    val booksInProgressCount: Int = 0,
    val oneshot: Boolean = false,
)

internal data class EinkReadProgress(
    val page: Int,
    val completed: Boolean,
    val lastModified: String = "",
)

internal data class EinkBookItem(
    val id: String,
    val seriesId: String,
    val seriesTitle: String = "",
    val name: String,
    val title: String,
    val number: String = "",
    val pagesCount: Int = 0,
    val mediaProfile: String = "",
    val epubLayout: String = "",
    val fileDownloadUrl: String = "",
    val readProgress: EinkReadProgress? = null,
    val numberSort: Double? = null,
    val parentBookId: String = "",
) {
    /**
     * Aligns with `eink.js` and Go backend Komga DTOs:
     * - Explicit `epubLayout` of `reflow`, `drm`, or `reflowable` is non-comic EPUB.
     * - `mediaProfile == "EPUB"` with `epubLayout != "PRE_PAGINATED"`/`"fixed"` or `pagesCount <= 0`
     *   is non-comic EPUB.
     * - Cold uninspected comic archives/EPUBs (`mediaProfile == "DIVINA"`, `epubLayout == ""/"unknown"`)
     *   stay `false` so they open in NativeReaderActivity without implicit server unpacking.
     */
    val isTextOrDrmEpub: Boolean
        get() {
            val layout = epubLayout.trim().lowercase(Locale.ROOT)
            if (layout == "reflow" || layout == "drm" || layout == "reflowable") {
                return true
            }
            val profile = mediaProfile.trim().uppercase(Locale.ROOT)
            if (profile == "EPUB") {
                val isPrePaginated = layout == "pre_paginated" || layout == "fixed"
                if (!isPrePaginated || pagesCount <= 0) {
                    return true
                }
            }
            return false
        }

    val isDrmEpub: Boolean
        get() = epubLayout.trim().equals("drm", ignoreCase = true)

    val resumePage: Int
        get() {
            val progress = readProgress ?: return 1
            if (progress.completed) return 1
            return progress.page.coerceAtLeast(1)
        }
}

internal data class EinkCollectionItem(
    val id: String,
    val name: String,
    val seriesIds: List<String>,
)

internal data class EinkReadListItem(
    val id: String,
    val name: String,
    val summary: String,
    val bookIds: List<String>,
)

internal data class EinkSeriesVersion(
    val id: String,
    val name: String,
    val library: String,
    val provider: String,
    val booksCount: Int,
)

internal data class EinkVersionLastRead(
    val seriesId: String,
    val bookId: String,
    val page: Int,
    val completed: Boolean,
)

internal data class EinkVersionsResponse(
    val versions: List<EinkSeriesVersion>,
    val lastRead: EinkVersionLastRead?,
)

internal class EinkUnauthorizedException(
    message: String = AppStrings.tr("登录会话已失效，请重新登录"),
) : IOException(message)

internal class EinkHttpException(
    val statusCode: Int,
    val errorCode: String = "",
    val serverMessage: String = "",
) : IOException(serverMessage.ifBlank { "HTTP $statusCode" })
