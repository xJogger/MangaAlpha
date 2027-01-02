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
import io.github.xjogger.fakekomga115.offline.OfflineScopeKey
import io.github.xjogger.fakekomga115.shell.EndpointSession
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.launch
import java.util.TimeZone

/**
 * Business-logic & remote/offline state controller backing [StandardMihonActivity]:
 * Home, Library (filter/sort/taxonomy), Favorites (collections/readlists/page-favorites),
 * Series Detail (`#25 4.1A` virtual packs), Reading History, and `#33` offline batch queuing.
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

    private var libraryJob: Job? = null
    private var detailJob: Job? = null
    private var packDrawerJob: Job? = null
    private var batchLoadJob: Job? = null

    fun clearAccountState() {
        accountProfile = null
        libraries = emptyList()
        genres = emptyList()
        tags = emptyList()
        homeState = HomeScreenUiState()
        libraryState = LibraryScreenUiState()
        favoritesState = FavoritesScreenUiState()
        detailState = SeriesDetailUiState()
        historyState = HistoryScreenUiState()
        showBatchDownloadSheet = false
        singleBookActionTarget = null
    }

    fun loadInitialShellData() {
        loadHome()
        loadAccountAndLibraries()
        loadLibrarySeries(reset = true)
    }

    fun loadAccountAndLibraries() {
        val api = apiProvider() ?: return
        uiScope.launch {
            runCatching { api.myAccount() }.onSuccess { accountProfile = it }
            runCatching { api.libraries() }.onSuccess { libs ->
                libraries = libs
                if (libraryFilter.libraryId != null && libs.none { it.id == libraryFilter.libraryId }) {
                    libraryFilter = libraryFilter.copy(libraryId = null)
                }
            }
            loadTaxonomy()
        }
    }

    fun loadHome() {
        val api = apiProvider() ?: return
        val canNsfw = canViewNsfwProvider()
        val merge = mihonPrefs.load().mergeBangumi
        homeState = homeState.copy(loading = true, offlineError = null)
        uiScope.launch {
            try {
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
                    homeState = HomeScreenUiState(
                        loading = false,
                        offlineError = null,
                        continueReading = contDef.await(),
                        recentlyUpdated = updDef.await(),
                        recentlyAdded = addDef.await(),
                    )
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: MihonUnauthorizedException) {
                onSessionExpired()
            } catch (err: Throwable) {
                homeState = homeState.copy(loading = false, offlineError = err.message ?: MihonStrings.tr(MihonText.SERVER_UNREACHABLE))
            }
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
        val canNsfw = canViewNsfwProvider()
        if (reset) {
            libraryJob?.cancel()
            libraryNextPage = 0
            libraryState = libraryState.copy(loading = true, loadingMore = false, error = null)
        } else {
            if (libraryState.loading || libraryState.loadingMore || !libraryState.hasMore) return
            libraryState = libraryState.copy(loadingMore = true)
        }
        val pageToFetch = libraryNextPage
        libraryJob = uiScope.launch {
            try {
                val res = api.seriesList(libraryFilter, page = pageToFetch, size = 36, canViewNsfw = canNsfw)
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
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: MihonUnauthorizedException) {
                onSessionExpired()
            } catch (err: Throwable) {
                libraryState = libraryState.copy(loading = false, loadingMore = false, error = err.message)
            }
        }
    }

    fun loadTaxonomy() {
        val api = apiProvider() ?: return
        val canNsfw = canViewNsfwProvider()
        uiScope.launch {
            runCatching { api.taxonomyGenres(libraryFilter.libraryId, libraryFilter.nsfwFilter, canNsfw) }
                .onSuccess { genres = it }
            runCatching { api.taxonomyTags(libraryFilter.libraryId, libraryFilter.nsfwFilter, canNsfw) }
                .onSuccess { tags = it }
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
        favoritesState = favoritesState.copy(loadingCollections = true)
        uiScope.launch {
            try {
                val res = api.collections(page = 0, size = 100)
                favoritesState = favoritesState.copy(loadingCollections = false, collections = res.content)
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: MihonUnauthorizedException) {
                onSessionExpired()
            } catch (_: Throwable) {
                favoritesState = favoritesState.copy(loadingCollections = false)
            }
        }
    }

    fun openCollection(col: MihonCollection) {
        val api = apiProvider() ?: return
        favoritesState = favoritesState.copy(activeCollection = col, loadingCollections = true, collectionSeries = emptyList())
        uiScope.launch {
            runCatching { api.collectionSeries(col.id, page = 0, size = 100).content }
                .onSuccess { list -> favoritesState = favoritesState.copy(loadingCollections = false, collectionSeries = list) }
                .onFailure { favoritesState = favoritesState.copy(loadingCollections = false) }
        }
    }

    fun closeCollection() {
        favoritesState = favoritesState.copy(activeCollection = null, collectionSeries = emptyList())
    }

    fun loadReadLists() {
        val api = apiProvider() ?: return
        favoritesState = favoritesState.copy(loadingReadLists = true)
        uiScope.launch {
            runCatching { api.readLists(page = 0, size = 100).content }
                .onSuccess { list -> favoritesState = favoritesState.copy(loadingReadLists = false, readLists = list) }
                .onFailure { favoritesState = favoritesState.copy(loadingReadLists = false) }
        }
    }

    fun openReadList(rl: MihonReadList) {
        val api = apiProvider() ?: return
        favoritesState = favoritesState.copy(activeReadList = rl, loadingReadLists = true, readListBooks = emptyList())
        uiScope.launch {
            runCatching { api.readListBooks(rl.id, page = 0, size = 100).content }
                .onSuccess { list -> favoritesState = favoritesState.copy(loadingReadLists = false, readListBooks = list) }
                .onFailure { favoritesState = favoritesState.copy(loadingReadLists = false) }
        }
    }

    fun closeReadList() {
        favoritesState = favoritesState.copy(activeReadList = null, readListBooks = emptyList())
    }

    fun loadPageFavorites(reset: Boolean) {
        val api = apiProvider() ?: return
        if (reset) pageFavNextPage = 0
        val page = pageFavNextPage
        favoritesState = favoritesState.copy(loadingPageFavorites = true)
        uiScope.launch {
            runCatching { api.pageFavorites(page = page, size = 48) }
                .onSuccess { res ->
                    val list = if (reset) res.content else (favoritesState.pageFavorites + res.content).distinctBy { it.id }
                    pageFavNextPage = page + 1
                    favoritesState = favoritesState.copy(
                        loadingPageFavorites = false,
                        pageFavorites = list,
                        pageFavoritesHasMore = res.hasMore,
                    )
                }
                .onFailure { favoritesState = favoritesState.copy(loadingPageFavorites = false) }
        }
    }

    fun savePageFavoriteImage(item: MihonPageFavorite) {
        val api = apiProvider() ?: return
        if (savingPageFav) return
        savingPageFav = true
        uiScope.launch {
            try {
                val saved = StandardMihonLaunchHelpers.savePageFavoriteOriginal(context, api, item)
                Toast.makeText(
                    context,
                    MihonStrings.trf(MihonText.SAVED_TO_DOWNLOADS, saved.displayName),
                    Toast.LENGTH_LONG,
                ).show()
            } catch (ce: CancellationException) {
                throw ce
            } catch (err: Throwable) {
                Toast.makeText(context, err.message ?: MihonStrings.tr(MihonText.SAVE_FAILED), Toast.LENGTH_LONG).show()
            } finally {
                savingPageFav = false
            }
        }
    }

    fun deletePageFavorite(item: MihonPageFavorite) {
        val api = apiProvider() ?: return
        uiScope.launch {
            runCatching { api.deletePageFavorite(item.id) }
                .onSuccess {
                    favoritesState = favoritesState.copy(
                        pageFavorites = favoritesState.pageFavorites.filterNot { it.id == item.id },
                    )
                }
        }
    }

    fun loadSeriesDetail(seriesId: String) {
        val api = apiProvider() ?: return
        detailJob?.cancel()
        detailState = SeriesDetailUiState(loading = true)
        detailJob = uiScope.launch {
            try {
                val detail = api.seriesDetail(seriesId)
                val layout = VirtualPackLayoutHelper.classifySeriesDetailLayout(detail.books)
                detailState = SeriesDetailUiState(
                    loading = false,
                    detail = detail,
                    loadingSinglePack = layout is SeriesDetailPackLayout.SingleMultiChapterPack,
                )
                if (layout is SeriesDetailPackLayout.SingleMultiChapterPack) {
                    val chapters = api.bookVirtualChapters(layout.packBook.id)
                    detailState = detailState.copy(singlePackChapters = chapters, loadingSinglePack = false)
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: MihonUnauthorizedException) {
                onSessionExpired()
            } catch (err: Throwable) {
                detailState = SeriesDetailUiState(loading = false, error = err.message ?: MihonStrings.tr(MihonText.LOAD_FAILED))
            }
        }
    }

    fun openVirtualPackDrawer(packBook: MihonBook) {
        val api = apiProvider() ?: return
        packDrawerJob?.cancel()
        detailState = detailState.copy(
            activePackBook = packBook,
            activePackChapters = emptyList(),
            loadingPackDrawer = true,
            packDrawerError = null,
        )
        packDrawerJob = uiScope.launch {
            try {
                val chapters = api.bookVirtualChapters(packBook.id)
                detailState = detailState.copy(activePackChapters = chapters, loadingPackDrawer = false)
            } catch (ce: CancellationException) {
                throw ce
            } catch (err: Throwable) {
                detailState = detailState.copy(loadingPackDrawer = false, packDrawerError = err.message)
            }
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
        val seriesId = detailState.detail?.series?.id ?: book.seriesId
        detailState = detailState.copy(parsingBookIds = detailState.parsingBookIds + book.id)
        uiScope.launch {
            try {
                api.parseBookVirtualChapters(book.id, force = false)
                loadSeriesDetail(seriesId)
            } catch (ce: CancellationException) {
                throw ce
            } catch (err: Throwable) {
                detailState = detailState.copy(parsingBookIds = detailState.parsingBookIds - book.id)
                Toast.makeText(context, err.message ?: MihonStrings.tr(MihonText.PARSE_FAILED), Toast.LENGTH_LONG).show()
            }
        }
    }

    fun toggleSeriesReadState(seriesId: String, markRead: Boolean) {
        val api = apiProvider() ?: return
        uiScope.launch {
            runCatching {
                if (markRead) api.markSeriesRead(seriesId) else api.markSeriesUnread(seriesId)
            }.onSuccess { loadSeriesDetail(seriesId) }
        }
    }

    fun updateSeriesCollections(seriesId: String, selectedIds: Set<String>, newName: String?) {
        val api = apiProvider() ?: return
        uiScope.launch {
            runCatching {
                favoritesState.collections.forEach { col ->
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
            }.onSuccess {
                loadCollections()
                Toast.makeText(context, MihonStrings.tr(MihonText.COLLECTIONS_UPDATED), Toast.LENGTH_SHORT).show()
            }
        }
    }

    fun loadHistory(reset: Boolean) {
        val api = apiProvider() ?: return
        if (reset) historyNextPage = 0
        val page = historyNextPage
        historyState = historyState.copy(loading = true, error = null)
        val tzOffset = -(TimeZone.getDefault().getOffset(System.currentTimeMillis()) / 60_000)
        uiScope.launch {
            runCatching {
                api.readingHistory(page = page, size = 30, mergeBangumi = mihonPrefs.load().mergeBangumi, tzOffsetMinutes = tzOffset)
            }.onSuccess { res ->
                val list = if (reset) res.content else (historyState.entries + res.content).distinctBy { "${it.groupKey}_${it.book.id}" }
                historyNextPage = page + 1
                historyState = HistoryScreenUiState(loading = false, entries = list, hasMore = res.hasMore)
            }.onFailure { err ->
                historyState = historyState.copy(loading = false, error = err.message)
            }
        }
    }

    fun deleteHistoryBookProgress(book: MihonBook) {
        val api = apiProvider() ?: return
        uiScope.launch {
            runCatching { api.deleteBookReadProgress(book.id) }
                .onSuccess {
                    historyState = historyState.copy(entries = historyState.entries.filterNot { it.book.id == book.id })
                }
        }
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
        batchLoadJob = uiScope.launch {
            try {
                val all = ArrayList<MihonBook>()
                var p = 0
                while (p < 20) {
                    val res = api.seriesBooksFlattened(detail.series.id, page = p, size = 200)
                    all.addAll(res.content)
                    if (!res.hasMore || res.content.isEmpty()) break
                    p++
                }
                if (all.isNotEmpty()) {
                    batchSheetCandidates = all.mapIndexed { idx, b ->
                        VirtualPackLayoutHelper.toOfflineDownloadRequest(b, detail.series.title, idx)
                    }
                }
            } catch (ce: CancellationException) {
                throw ce
            } catch (_: Throwable) {
                // Keep initial books fallback.
            } finally {
                batchSheetLoading = false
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
        uiScope.launch {
            runCatching {
                api.updatePreferences(
                    showNsfw = showNsfw,
                    hiddenLibraryIds = hiddenLibraryIds,
                    lowBandwidthMode = lowBandwidthMode,
                )
            }.onSuccess {
                loadAccountAndLibraries()
                if (showNsfw != null) onShowNsfwUpdated(showNsfw)
                loadLibrarySeries(reset = true)
            }.onFailure { err ->
                Toast.makeText(context, err.message ?: MihonStrings.tr(MihonText.SAVE_FAILED), Toast.LENGTH_SHORT).show()
            }
        }
    }
}
