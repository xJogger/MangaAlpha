// INVARIANT(§5.17, §6.17)
// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import android.content.Context
import android.widget.Toast
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import io.github.xjogger.fakekomga115.offline.OfflineBatchPreset
import io.github.xjogger.fakekomga115.offline.OfflineBookManifest
import io.github.xjogger.fakekomga115.offline.OfflineDownloadManager
import io.github.xjogger.fakekomga115.offline.OfflineDownloadRequest
import io.github.xjogger.fakekomga115.offline.OfflineRemoteBookReadState
import io.github.xjogger.fakekomga115.offline.OfflineScopeKey
import io.github.xjogger.fakekomga115.reader.data.SharedPreferencesProgressQueueStore
import io.github.xjogger.fakekomga115.reader.data.progressOriginKey
import io.github.xjogger.fakekomga115.shell.EndpointSession
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableJob
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.launch
import java.util.TimeZone

/** Computes east-positive minutes offset from UTC (`UTC+8` -> `+480`) matching backend `tz_offset`. */
internal fun computeHistoryTzOffsetMinutes(
    timeZone: TimeZone = TimeZone.getDefault(),
    nowMs: Long = System.currentTimeMillis(),
): Int = timeZone.getOffset(nowMs) / 60_000

/**
 * Business-logic & remote/offline state controller backing [StandardMihonActivity]:
 * Home, Library (filter/sort/taxonomy), Favorites (collections/readlists/page-favorites),
 * Series Detail (`#25 4.1A` virtual packs & `booksLimit=200` pagination), Reading History,
 * `#33` offline batch queuing, and remote-to-offline read-state mirroring.
 */
internal class StandardMihonDataController(
    private val context: Context,
    private val uiScope: CoroutineScope,
    private val mihonPrefs: StandardMihonPrefs,
    private val offlineManager: OfflineDownloadManager,
    private val apiProvider: () -> StandardMihonApi?,
    private val originProvider: () -> ServerOrigin?,
    private val isLocalProvider: () -> Boolean,
    private val deviceIdProvider: () -> String,
    private val scopeKeyProvider: () -> OfflineScopeKey?,
    private val canViewNsfwProvider: () -> Boolean,
    private val onSessionExpired: () -> Unit,
) {
    private var sessionEpoch: Long = 0L
    private var sessionScopeJob: CompletableJob = newSessionSupervisor()
    private var sessionScope: CoroutineScope = CoroutineScope(uiScope.coroutineContext + sessionScopeJob)

    var accountProfile by mutableStateOf<MihonAccountProfile?>(null)
    var libraries by mutableStateOf<List<MihonLibrary>>(emptyList())
    var genres by mutableStateOf<List<MihonTaxonomyStat>>(emptyList())
    var tags by mutableStateOf<List<MihonTaxonomyStat>>(emptyList())
    var libraryFilter by mutableStateOf(
        mihonPrefs.load().let { saved ->
            MihonLibraryFilterState(
                libraryId = saved.lastLibraryId.ifBlank { null },
                mergeBangumi = saved.mergeBangumi,
            )
        },
    )

    var homeState by mutableStateOf(HomeScreenUiState())
    var libraryState by mutableStateOf(LibraryScreenUiState())
    private var libraryNextPage = 0

    var favoritesState by mutableStateOf(FavoritesScreenUiState())
    private var pageFavNextPage = 0
    var savingPageFav by mutableStateOf(false)

    var detailState by mutableStateOf(SeriesDetailUiState())
    var historyState by mutableStateOf(HistoryScreenUiState())
    private var historyNextPage = 0

    var showBatchDownloadSheet by mutableStateOf(false)
    var batchSheetSeriesTitle by mutableStateOf("")
    var batchSheetCandidates by mutableStateOf<List<OfflineDownloadRequest>>(emptyList())
    var batchSheetLoading by mutableStateOf(false)
    var singleBookActionTarget by mutableStateOf<Pair<MihonBook, OfflineBookManifest?>?>(null)

    private var accountJob: Job? = null
    private var homeJob: Job? = null
    private var libraryJob: Job? = null
    private var taxonomyJob: Job? = null
    private var collectionsJob: Job? = null
    private var collectionDetailJob: Job? = null
    private var readListsJob: Job? = null
    private var readListDetailJob: Job? = null
    private var pageFavJob: Job? = null
    private var historyJob: Job? = null
    private var detailJob: Job? = null
    private var detailMoreJob: Job? = null
    private var packDrawerJob: Job? = null
    private var batchLoadJob: Job? = null

    internal fun currentSessionEpoch(): Long = sessionEpoch

    private fun newSessionSupervisor(): CompletableJob =
        SupervisorJob(uiScope.coroutineContext[Job])

    private fun isCurrentEpoch(epoch: Long): Boolean = epoch == sessionEpoch

    private suspend inline fun <T> catchApiError(
        epoch: Long,
        onError: (Throwable) -> Unit = {},
        block: () -> T,
    ): T? = try {
        block()
    } catch (ce: CancellationException) {
        throw ce
    } catch (_: MihonUnauthorizedException) {
        if (isCurrentEpoch(epoch)) onSessionExpired()
        null
    } catch (err: Throwable) {
        if (isCurrentEpoch(epoch)) onError(err)
        null
    }

    fun clearAccountState() {
        sessionEpoch++
        sessionScopeJob.cancel()
        sessionScopeJob = newSessionSupervisor()
        sessionScope = CoroutineScope(uiScope.coroutineContext + sessionScopeJob)
        accountJob = null
        homeJob = null
        libraryJob = null
        taxonomyJob = null
        collectionsJob = null
        collectionDetailJob = null
        readListsJob = null
        readListDetailJob = null
        pageFavJob = null
        historyJob = null
        detailJob = null
        detailMoreJob = null
        packDrawerJob = null
        batchLoadJob = null

        accountProfile = null
        libraries = emptyList()
        genres = emptyList()
        tags = emptyList()
        libraryNextPage = 0
        pageFavNextPage = 0
        historyNextPage = 0
        savingPageFav = false
        homeState = HomeScreenUiState()
        libraryState = LibraryScreenUiState()
        favoritesState = FavoritesScreenUiState()
        detailState = SeriesDetailUiState()
        historyState = HistoryScreenUiState()
        showBatchDownloadSheet = false
        batchSheetSeriesTitle = ""
        batchSheetCandidates = emptyList()
        batchSheetLoading = false
        singleBookActionTarget = null
    }

    fun loadInitialShellData() {
        loadHome()
        loadAccountAndLibraries()
        loadLibrarySeries(reset = true)
    }

    fun loadAccountAndLibraries() {
        val api = apiProvider() ?: return
        val epoch = sessionEpoch
        accountJob?.cancel()
        accountJob = sessionScope.launch {
            val profile = catchApiError(epoch) { api.myAccount() }
            if (!isCurrentEpoch(epoch)) return@launch
            if (profile != null) accountProfile = profile

            val libs = catchApiError(epoch) { api.libraries() }
            if (!isCurrentEpoch(epoch)) return@launch
            if (libs != null) {
                libraries = libs
                if (libraryFilter.libraryId != null && libs.none { it.id == libraryFilter.libraryId }) {
                    libraryFilter = libraryFilter.copy(libraryId = null)
                }
            }
            if (isCurrentEpoch(epoch)) loadTaxonomy()
        }
    }

    fun loadHome() {
        val api = apiProvider() ?: return
        val epoch = sessionEpoch
        val canNsfw = canViewNsfwProvider()
        val merge = mihonPrefs.load().mergeBangumi
        homeJob?.cancel()
        homeState = homeState.copy(loading = true, offlineError = null)
        homeJob = sessionScope.launch {
            val loaded = catchApiError(
                epoch = epoch,
                onError = { err ->
                    homeState = homeState.copy(
                        loading = false,
                        offlineError = err.message ?: MihonStrings.tr(MihonText.SERVER_UNREACHABLE),
                    )
                },
            ) {
                coroutineScope {
                    val contDef = async { api.continueReading(16, merge) }
                    val updDef = async {
                        api.seriesList(
                            MihonLibraryFilterState(sortField = MihonSeriesSortField.LAST_MODIFIED, sortAscending = false, mergeBangumi = merge),
                            page = 0,
                            size = 16,
                            canViewNsfw = canNsfw,
                        ).content
                    }
                    val addDef = async {
                        api.seriesList(
                            MihonLibraryFilterState(sortField = MihonSeriesSortField.CREATED_DATE, sortAscending = false, mergeBangumi = merge),
                            page = 0,
                            size = 16,
                            canViewNsfw = canNsfw,
                        ).content
                    }
                    Triple(contDef.await(), updDef.await(), addDef.await())
                }
            } ?: return@launch
            if (!isCurrentEpoch(epoch)) return@launch
            homeState = HomeScreenUiState(
                loading = false,
                offlineError = null,
                continueReading = loaded.first,
                recentlyUpdated = loaded.second,
                recentlyAdded = loaded.third,
            )
            syncRemoteBookReadStates(loaded.first)
        }
    }

    fun applyLibraryFilter(next: MihonLibraryFilterState) {
        libraryFilter = next
        mihonPrefs.update { it.copy(lastLibraryId = next.libraryId.orEmpty(), mergeBangumi = next.mergeBangumi) }
        loadLibrarySeries(reset = true)
        loadTaxonomy()
    }

    fun loadLibrarySeries(reset: Boolean) {
        val api = apiProvider() ?: return
        val epoch = sessionEpoch
        val canNsfw = canViewNsfwProvider()
        val filterSnapshot = libraryFilter
        if (reset) {
            libraryJob?.cancel()
            libraryNextPage = 0
            libraryState = libraryState.copy(loading = true, loadingMore = false, error = null)
        } else {
            if (libraryState.loading || libraryState.loadingMore || !libraryState.hasMore) return
            libraryState = libraryState.copy(loadingMore = true)
        }
        val pageToFetch = libraryNextPage
        libraryJob = sessionScope.launch {
            val res = catchApiError(
                epoch = epoch,
                onError = { err ->
                    libraryState = libraryState.copy(loading = false, loadingMore = false, error = err.message)
                },
            ) {
                api.seriesList(filterSnapshot, page = pageToFetch, size = 36, canViewNsfw = canNsfw)
            } ?: return@launch
            if (!isCurrentEpoch(epoch) || libraryFilter != filterSnapshot) return@launch
            val merged = if (reset) res.content else (libraryState.items + res.content).distinctBy { it.id }
            libraryNextPage = pageToFetch + 1
            libraryState = LibraryScreenUiState(
                loading = false,
                loadingMore = false,
                error = null,
                items = merged,
                totalElements = res.totalElements,
                hasMore = res.hasMore,
            )
        }
    }

    fun loadTaxonomy() {
        val api = apiProvider() ?: return
        val epoch = sessionEpoch
        val canNsfw = canViewNsfwProvider()
        val libId = libraryFilter.libraryId
        val nsfwFilter = libraryFilter.nsfwFilter
        taxonomyJob?.cancel()
        taxonomyJob = sessionScope.launch {
            val fetchedGenres = catchApiError(epoch) { api.taxonomyGenres(libId, nsfwFilter, canNsfw) }
            if (!isCurrentEpoch(epoch)) return@launch
            if (fetchedGenres != null) genres = fetchedGenres

            val fetchedTags = catchApiError(epoch) { api.taxonomyTags(libId, nsfwFilter, canNsfw) }
            if (!isCurrentEpoch(epoch)) return@launch
            if (fetchedTags != null) tags = fetchedTags
        }
    }

    fun loadFavoritesTab(subTab: MihonFavoritesSubTab, reset: Boolean) {
        when (subTab) {
            MihonFavoritesSubTab.COLLECTIONS -> loadCollections()
            MihonFavoritesSubTab.READLISTS -> loadReadLists()
            MihonFavoritesSubTab.PAGE_FAVORITES -> loadPageFavorites(reset)
            MihonFavoritesSubTab.DOWNLOADS -> scopeKeyProvider()?.let { offlineManager.refreshSnapshot(it.scopeHash) }
        }
    }

    fun loadCollections() {
        val api = apiProvider() ?: return
        val epoch = sessionEpoch
        collectionsJob?.cancel()
        favoritesState = favoritesState.copy(loadingCollections = true)
        collectionsJob = sessionScope.launch {
            val res = catchApiError(
                epoch = epoch,
                onError = { favoritesState = favoritesState.copy(loadingCollections = false) },
            ) {
                api.collections(page = 0, size = 100)
            } ?: return@launch
            if (!isCurrentEpoch(epoch)) return@launch
            favoritesState = favoritesState.copy(loadingCollections = false, collections = res.content)
        }
    }

    fun openCollection(col: MihonCollection) {
        val api = apiProvider() ?: return
        val epoch = sessionEpoch
        collectionDetailJob?.cancel()
        favoritesState = favoritesState.copy(activeCollection = col, loadingCollections = true, collectionSeries = emptyList())
        collectionDetailJob = sessionScope.launch {
            val list = catchApiError(
                epoch = epoch,
                onError = {
                    if (favoritesState.activeCollection?.id == col.id) {
                        favoritesState = favoritesState.copy(loadingCollections = false)
                    }
                },
            ) {
                api.collectionSeries(col.id, page = 0, size = 100).content
            } ?: return@launch
            if (!isCurrentEpoch(epoch) || favoritesState.activeCollection?.id != col.id) return@launch
            favoritesState = favoritesState.copy(loadingCollections = false, collectionSeries = list)
        }
    }

    fun closeCollection() {
        collectionDetailJob?.cancel()
        favoritesState = favoritesState.copy(activeCollection = null, collectionSeries = emptyList(), loadingCollections = false)
    }

    fun loadReadLists() {
        val api = apiProvider() ?: return
        val epoch = sessionEpoch
        readListsJob?.cancel()
        favoritesState = favoritesState.copy(loadingReadLists = true)
        readListsJob = sessionScope.launch {
            val list = catchApiError(
                epoch = epoch,
                onError = { favoritesState = favoritesState.copy(loadingReadLists = false) },
            ) {
                api.readLists(page = 0, size = 100).content
            } ?: return@launch
            if (!isCurrentEpoch(epoch)) return@launch
            favoritesState = favoritesState.copy(loadingReadLists = false, readLists = list)
        }
    }

    fun openReadList(rl: MihonReadList) {
        val api = apiProvider() ?: return
        val epoch = sessionEpoch
        readListDetailJob?.cancel()
        favoritesState = favoritesState.copy(activeReadList = rl, loadingReadLists = true, readListBooks = emptyList())
        readListDetailJob = sessionScope.launch {
            val list = catchApiError(
                epoch = epoch,
                onError = {
                    if (favoritesState.activeReadList?.id == rl.id) {
                        favoritesState = favoritesState.copy(loadingReadLists = false)
                    }
                },
            ) {
                api.readListBooks(rl.id, page = 0, size = 100).content
            } ?: return@launch
            if (!isCurrentEpoch(epoch) || favoritesState.activeReadList?.id != rl.id) return@launch
            favoritesState = favoritesState.copy(loadingReadLists = false, readListBooks = list)
            syncRemoteBookReadStates(list)
        }
    }

    fun closeReadList() {
        readListDetailJob?.cancel()
        favoritesState = favoritesState.copy(activeReadList = null, readListBooks = emptyList(), loadingReadLists = false)
    }

    fun loadPageFavorites(reset: Boolean) {
        val api = apiProvider() ?: return
        val epoch = sessionEpoch
        if (reset) {
            pageFavJob?.cancel()
            pageFavNextPage = 0
        } else {
            if (favoritesState.loadingPageFavorites || !favoritesState.pageFavoritesHasMore) return
        }
        val page = pageFavNextPage
        favoritesState = favoritesState.copy(loadingPageFavorites = true)
        pageFavJob = sessionScope.launch {
            val res = catchApiError(
                epoch = epoch,
                onError = { favoritesState = favoritesState.copy(loadingPageFavorites = false) },
            ) {
                api.pageFavorites(page = page, size = 48)
            } ?: return@launch
            if (!isCurrentEpoch(epoch)) return@launch
            val list = if (reset) res.content else (favoritesState.pageFavorites + res.content).distinctBy { it.id }
            pageFavNextPage = page + 1
            favoritesState = favoritesState.copy(
                loadingPageFavorites = false,
                pageFavorites = list,
                pageFavoritesHasMore = res.hasMore,
            )
        }
    }

    fun savePageFavoriteImage(item: MihonPageFavorite) {
        val api = apiProvider() ?: return
        if (savingPageFav) return
        val epoch = sessionEpoch
        savingPageFav = true
        sessionScope.launch {
            try {
                val saved = catchApiError(
                    epoch = epoch,
                    onError = { err ->
                        Toast.makeText(context, err.message ?: MihonStrings.tr(MihonText.SAVE_FAILED), Toast.LENGTH_LONG).show()
                    },
                ) {
                    StandardMihonLaunchHelpers.savePageFavoriteOriginal(context, api, item)
                }
                if (saved != null && isCurrentEpoch(epoch)) {
                    Toast.makeText(
                        context,
                        MihonStrings.trf(MihonText.SAVED_TO_DOWNLOADS, saved.displayName),
                        Toast.LENGTH_LONG,
                    ).show()
                }
            } finally {
                if (isCurrentEpoch(epoch)) savingPageFav = false
            }
        }
    }

    fun deletePageFavorite(item: MihonPageFavorite) {
        val api = apiProvider() ?: return
        val epoch = sessionEpoch
        sessionScope.launch {
            val deleted = catchApiError(epoch) {
                api.deletePageFavorite(item.id)
                true
            }
            if (deleted == true && isCurrentEpoch(epoch)) {
                favoritesState = favoritesState.copy(
                    pageFavorites = favoritesState.pageFavorites.filterNot { it.id == item.id },
                )
            }
        }
    }

    fun loadSeriesDetail(seriesId: String) {
        val api = apiProvider() ?: return
        val epoch = sessionEpoch
        detailJob?.cancel()
        detailMoreJob?.cancel()
        packDrawerJob?.cancel()
        detailState = SeriesDetailUiState(loading = true)
        detailJob = sessionScope.launch {
            val detail = catchApiError(
                epoch = epoch,
                onError = { err ->
                    detailState = SeriesDetailUiState(loading = false, error = err.message ?: MihonStrings.tr(MihonText.LOAD_FAILED))
                },
            ) {
                api.seriesDetail(seriesId, booksLimit = StandardMihonApi.DEFAULT_DETAIL_BOOKS_LIMIT, booksOffset = 0)
            } ?: return@launch
            if (!isCurrentEpoch(epoch)) return@launch
            syncRemoteBookReadStates(detail.books)
            val layout = VirtualPackLayoutHelper.classifySeriesDetailLayout(detail.books, detail.booksTotal)
            detailState = SeriesDetailUiState(
                loading = false,
                detail = detail,
                booksTotal = detail.booksTotal,
                hasMoreBooks = detail.hasMoreBooks,
                loadingSinglePack = layout is SeriesDetailPackLayout.SingleMultiChapterPack,
            )
            if (layout is SeriesDetailPackLayout.SingleMultiChapterPack) {
                val chapters = catchApiError(
                    epoch = epoch,
                    onError = {
                        if (detailState.detail?.series?.id == seriesId) {
                            detailState = detailState.copy(loadingSinglePack = false)
                        }
                    },
                ) {
                    api.bookVirtualChapters(layout.packBook.id)
                } ?: return@launch
                if (!isCurrentEpoch(epoch) || detailState.detail?.series?.id != seriesId) return@launch
                detailState = detailState.copy(singlePackChapters = chapters, loadingSinglePack = false)
                syncRemoteBookReadStates(chapters)
            }
        }
    }

    fun loadMoreSeriesBooks() {
        val api = apiProvider() ?: return
        val cur = detailState.detail ?: return
        if (detailState.loading || detailState.loadingMoreBooks || !detailState.hasMoreBooks) return
        val epoch = sessionEpoch
        val seriesId = cur.series.id
        val offset = cur.books.size
        detailMoreJob?.cancel()
        detailState = detailState.copy(loadingMoreBooks = true)
        detailMoreJob = sessionScope.launch {
            val slice = catchApiError(
                epoch = epoch,
                onError = {
                    if (detailState.detail?.series?.id == seriesId) {
                        detailState = detailState.copy(loadingMoreBooks = false)
                    }
                },
            ) {
                api.seriesDetailBooksSlice(seriesId, booksOffset = offset, booksLimit = StandardMihonApi.DEFAULT_DETAIL_BOOKS_LIMIT)
            } ?: return@launch
            val latest = detailState.detail
            if (!isCurrentEpoch(epoch) || latest?.series?.id != seriesId) return@launch
            val merged = (latest.books + slice.books).distinctBy { it.id }
            detailState = detailState.copy(
                detail = latest.copy(books = merged, booksTotal = slice.booksTotal, hasMoreBooks = slice.hasMoreBooks),
                booksTotal = slice.booksTotal,
                hasMoreBooks = slice.hasMoreBooks,
                loadingMoreBooks = false,
            )
            syncRemoteBookReadStates(slice.books)
        }
    }

    fun openVirtualPackDrawer(packBook: MihonBook) {
        val api = apiProvider() ?: return
        val epoch = sessionEpoch
        packDrawerJob?.cancel()
        detailState = detailState.copy(
            activePackBook = packBook,
            activePackChapters = emptyList(),
            loadingPackDrawer = true,
            packDrawerError = null,
        )
        packDrawerJob = sessionScope.launch {
            val chapters = catchApiError(
                epoch = epoch,
                onError = { err ->
                    if (detailState.activePackBook?.id == packBook.id) {
                        detailState = detailState.copy(loadingPackDrawer = false, packDrawerError = err.message)
                    }
                },
            ) {
                api.bookVirtualChapters(packBook.id)
            } ?: return@launch
            if (!isCurrentEpoch(epoch) || detailState.activePackBook?.id != packBook.id) return@launch
            detailState = detailState.copy(activePackChapters = chapters, loadingPackDrawer = false)
            syncRemoteBookReadStates(chapters)
        }
    }

    fun closeVirtualPackDrawer() {
        packDrawerJob?.cancel()
        detailState = detailState.copy(
            activePackBook = null,
            activePackChapters = emptyList(),
            loadingPackDrawer = false,
            packDrawerError = null,
        )
    }

    fun parseBookVirtualChapters(book: MihonBook) {
        val api = apiProvider() ?: return
        val epoch = sessionEpoch
        val seriesId = detailState.detail?.series?.id ?: book.seriesId
        detailState = detailState.copy(parsingBookIds = detailState.parsingBookIds + book.id)
        sessionScope.launch {
            val parsed = catchApiError(
                epoch = epoch,
                onError = { err ->
                    detailState = detailState.copy(parsingBookIds = detailState.parsingBookIds - book.id)
                    Toast.makeText(context, err.message ?: MihonStrings.tr(MihonText.PARSE_FAILED), Toast.LENGTH_LONG).show()
                },
            ) {
                api.parseBookVirtualChapters(book.id, force = false)
            } ?: return@launch
            if (!isCurrentEpoch(epoch)) return@launch
            if (parsed.isNotEmpty()) syncRemoteBookReadStates(parsed)
            if (detailState.detail?.series?.id == seriesId) loadSeriesDetail(seriesId)
        }
    }

    fun toggleSeriesReadState(seriesId: String, markRead: Boolean) {
        val api = apiProvider() ?: return
        val epoch = sessionEpoch
        sessionScope.launch {
            val ok = catchApiError(epoch) {
                if (markRead) api.markSeriesRead(seriesId) else api.markSeriesUnread(seriesId)
                true
            }
            if (ok == true && isCurrentEpoch(epoch) && detailState.detail?.series?.id == seriesId) {
                loadSeriesDetail(seriesId)
            }
        }
    }

    fun updateSeriesCollections(seriesId: String, selectedIds: Set<String>, newName: String?) {
        val api = apiProvider() ?: return
        val epoch = sessionEpoch
        val collectionsSnapshot = favoritesState.collections
        sessionScope.launch {
            val ok = catchApiError(epoch) {
                collectionsSnapshot.forEach { col ->
                    val hasNow = seriesId in col.seriesIds
                    val shouldHave = col.id in selectedIds
                    if (hasNow != shouldHave) {
                        val next = if (shouldHave) col.seriesIds + seriesId else col.seriesIds.filterNot { it == seriesId }
                        api.updateCollectionSeries(col.id, next)
                    }
                }
                if (!newName.isNullOrBlank()) {
                    api.createCollection(newName, listOf(seriesId))
                }
                true
            }
            if (ok == true && isCurrentEpoch(epoch)) {
                loadCollections()
                Toast.makeText(context, MihonStrings.tr(MihonText.COLLECTIONS_UPDATED), Toast.LENGTH_SHORT).show()
            }
        }
    }

    fun loadHistory(reset: Boolean) {
        val api = apiProvider() ?: return
        val epoch = sessionEpoch
        if (reset) {
            historyJob?.cancel()
            historyNextPage = 0
        } else {
            if (historyState.loading || !historyState.hasMore) return
        }
        val page = historyNextPage
        historyState = historyState.copy(loading = true, error = null)
        val tzOffset = computeHistoryTzOffsetMinutes()
        val merge = mihonPrefs.load().mergeBangumi
        historyJob = sessionScope.launch {
            val res = catchApiError(
                epoch = epoch,
                onError = { err ->
                    historyState = historyState.copy(loading = false, error = err.message)
                },
            ) {
                api.readingHistory(page = page, size = 30, mergeBangumi = merge, tzOffsetMinutes = tzOffset)
            } ?: return@launch
            if (!isCurrentEpoch(epoch)) return@launch
            val list = if (reset) res.content else (historyState.entries + res.content).distinctBy { "${it.groupKey}_${it.book.id}" }
            historyNextPage = page + 1
            historyState = HistoryScreenUiState(loading = false, entries = list, hasMore = res.hasMore)
            syncRemoteBookReadStates(res.content.map { it.book })
        }
    }

    fun deleteHistoryBookProgress(book: MihonBook) {
        val api = apiProvider() ?: return
        val epoch = sessionEpoch
        sessionScope.launch {
            val ok = catchApiError(epoch) {
                api.deleteBookReadProgress(book.id)
                true
            }
            if (ok == true && isCurrentEpoch(epoch)) {
                historyState = historyState.copy(entries = historyState.entries.filterNot { it.book.id == book.id })
            }
        }
    }

    internal fun syncRemoteBookReadStates(books: List<MihonBook>) {
        if (books.isEmpty()) return
        val scope = scopeKeyProvider() ?: return
        val origin = originProvider() ?: return
        val isLocal = isLocalProvider()
        val updates = ArrayList<OfflineRemoteBookReadState>(books.size)
        for (book in books) {
            if (!book.hasReadProgress) continue
            updates.add(
                OfflineRemoteBookReadState(
                    bookId = book.id,
                    lastReadPage = book.readPage,
                    readCompleted = book.readCompleted,
                ),
            )
        }
        if (updates.isEmpty()) return
        val pendingIds = try {
            val qStore = SharedPreferencesProgressQueueStore.forContext(context)
            val originKey = progressOriginKey(origin, isLocal)
            qStore.load(originKey, scope.userId).mapTo(HashSet()) { it.bookId }
        } catch (_: Throwable) {
            emptySet()
        }
        offlineManager.syncRemoteBookReadStates(scope.scopeHash, updates, skipBookIds = pendingIds)
    }

    fun handleSingleBookDownloadIcon(book: MihonBook, manifest: OfflineBookManifest?) {
        if (manifest == null) enqueueSingleBookOffline(book)
        else singleBookActionTarget = book to manifest
    }

    fun enqueueSingleBookOffline(book: MihonBook) {
        val scope = scopeKeyProvider() ?: return
        val origin = originProvider() ?: return
        val seriesTitle = detailState.detail?.series?.title ?: book.seriesTitle
        val req = VirtualPackLayoutHelper.toOfflineDownloadRequest(book, seriesTitle, 0)
        val added = offlineManager.enqueueBooks(scope, EndpointSession(origin, isLocalProvider()), listOf(req), deviceIdProvider())
        if (added.isNotEmpty()) {
            Toast.makeText(context, MihonStrings.trf(MihonText.ENQUEUED_OFFLINE, added.size), Toast.LENGTH_SHORT).show()
        }
    }

    fun openBatchDownloadForDetail(overrideBooks: List<MihonBook>?) {
        val detail = detailState.detail ?: return
        val api = apiProvider() ?: return
        val epoch = sessionEpoch
        batchLoadJob?.cancel()
        batchSheetSeriesTitle = detail.series.title
        val initialBooks = overrideBooks
            ?: if (detailState.singlePackChapters.isNotEmpty()) detailState.singlePackChapters else detail.books
        batchSheetCandidates = initialBooks.mapIndexed { idx, b ->
            VirtualPackLayoutHelper.toOfflineDownloadRequest(b, detail.series.title, idx)
        }
        showBatchDownloadSheet = true
        if (overrideBooks != null || detailState.singlePackChapters.isNotEmpty()) {
            batchSheetLoading = false
            return
        }
        batchSheetLoading = true
        batchLoadJob = sessionScope.launch {
            try {
                val all = catchApiError(epoch) {
                    val fetched = ArrayList<MihonBook>()
                    var p = 0
                    while (p < 20) {
                        val res = api.seriesBooksFlattened(detail.series.id, page = p, size = 200)
                        fetched.addAll(res.content)
                        if (!res.hasMore || res.content.isEmpty()) break
                        p++
                    }
                    fetched
                }
                if (all != null && all.isNotEmpty() && isCurrentEpoch(epoch) && showBatchDownloadSheet) {
                    batchSheetCandidates = all.mapIndexed { idx, b ->
                        VirtualPackLayoutHelper.toOfflineDownloadRequest(b, detail.series.title, idx)
                    }
                }
            } finally {
                if (isCurrentEpoch(epoch)) batchSheetLoading = false
            }
        }
    }

    fun dismissBatchDownloadSheet() {
        batchLoadJob?.cancel()
        showBatchDownloadSheet = false
    }

    fun enqueueBatchOfflinePreset(preset: OfflineBatchPreset) {
        val scope = scopeKeyProvider() ?: return
        val origin = originProvider() ?: return
        val added = offlineManager.enqueueBatch(
            scope = scope,
            endpoint = EndpointSession(origin, isLocalProvider()),
            candidates = batchSheetCandidates,
            preset = preset,
            deviceId = deviceIdProvider(),
        )
        showBatchDownloadSheet = false
        if (added.isNotEmpty()) {
            Toast.makeText(context, MihonStrings.trf(MihonText.ENQUEUED_OFFLINE, added.size), Toast.LENGTH_SHORT).show()
        }
    }

    fun resumeAllOfflineDownloads() {
        val scope = scopeKeyProvider() ?: return
        val origin = originProvider() ?: return
        offlineManager.resumeAll(scope, EndpointSession(origin, isLocalProvider()), deviceIdProvider())
    }

    fun clearReadOfflineCache() {
        val scope = scopeKeyProvider() ?: return
        val res = offlineManager.deleteCompletedBooks(scope.scopeHash)
        val msg = if (res.deletedBooks > 0) {
            MihonStrings.trf(MihonText.CLEARED_READ_OFFLINE, res.deletedBooks, formatMihonBytes(res.freedBytes))
        } else {
            MihonStrings.tr(MihonText.NO_READ_OFFLINE)
        }
        Toast.makeText(context, msg, Toast.LENGTH_SHORT).show()
    }

    fun updateServerPreferences(
        showNsfw: Boolean? = null,
        hiddenLibraryIds: List<String>? = null,
        lowBandwidthMode: Boolean? = null,
        onShowNsfwUpdated: (Boolean) -> Unit = {},
    ) {
        val api = apiProvider() ?: return
        val epoch = sessionEpoch
        sessionScope.launch {
            val ok = catchApiError(
                epoch = epoch,
                onError = { err ->
                    Toast.makeText(context, err.message ?: MihonStrings.tr(MihonText.SAVE_FAILED), Toast.LENGTH_SHORT).show()
                },
            ) {
                api.updatePreferences(
                    showNsfw = showNsfw,
                    hiddenLibraryIds = hiddenLibraryIds,
                    lowBandwidthMode = lowBandwidthMode,
                )
                true
            }
            if (ok == true && isCurrentEpoch(epoch)) {
                loadAccountAndLibraries()
                if (showNsfw != null) onShowNsfwUpdated(showNsfw)
                loadLibrarySeries(reset = true)
            }
        }
    }
}
