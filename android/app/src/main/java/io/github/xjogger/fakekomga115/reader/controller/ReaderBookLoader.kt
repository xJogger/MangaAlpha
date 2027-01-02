// INVARIANT(§6.5, §6.12, §6.17)

package io.github.xjogger.fakekomga115.reader.controller

import android.content.Context
import android.os.SystemClock
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.offline.OfflineComicStore
import io.github.xjogger.fakekomga115.offline.OfflineDownloadManager
import io.github.xjogger.fakekomga115.offline.OfflinePageDataSource
import io.github.xjogger.fakekomga115.offline.OfflineScopeKey
import io.github.xjogger.fakekomga115.reader.data.BookLoadStatus
import io.github.xjogger.fakekomga115.reader.data.EpubUnsupportedCode
import io.github.xjogger.fakekomga115.reader.data.LowBandwidthState
import io.github.xjogger.fakekomga115.reader.data.OfflineReaderAdapter
import io.github.xjogger.fakekomga115.reader.data.PageHalf
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderHttpError
import io.github.xjogger.fakekomga115.reader.data.ReaderPage
import io.github.xjogger.fakekomga115.reader.data.ReaderPageStore
import io.github.xjogger.fakekomga115.reader.data.ReaderPagesResponse
import io.github.xjogger.fakekomga115.reader.data.ReaderProgress
import io.github.xjogger.fakekomga115.reader.data.loadProgressDisplay
import io.github.xjogger.fakekomga115.reader.data.pollLoadStatus
import io.github.xjogger.fakekomga115.reader.model.DownloadedEpub
import io.github.xjogger.fakekomga115.reader.model.PageActionsHelper
import io.github.xjogger.fakekomga115.reader.ui.ReaderPageAction
import io.github.xjogger.fakekomga115.reader.ui.ReaderStatus
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import java.io.File
import java.io.IOException

internal data class LoadedBookResult(
    val book: ReaderBook,
    val pagesResponse: ReaderPagesResponse,
    val fromOffline: Boolean,
)

/**
 * Coordinates zero-network offline book opening vs. online parallel book opening, offline sibling
 * fallback, local offline progress mirroring, auto-delete on completed exit, and page export
 * actions for [io.github.xjogger.fakekomga115.NativeReaderActivity].
 */
internal class ReaderBookLoader(
    private val context: Context,
    private val api: ReaderApi,
    private val offlineMode: Boolean,
    private val settingsController: ReaderSettingsAndFilterController,
    private val offlineStore: OfflineComicStore = OfflineDownloadManager.getInstance(context).store,
    private val progressProvider: () -> ReaderProgress?,
) {
    @Volatile
    var activeOfflineSource: OfflinePageDataSource? = null
        private set

    fun resolveOfflineScope(): OfflineScopeKey? {
        val uid = api.userId?.trim().orEmpty()
        if (uid.isEmpty()) return null
        val scope = OfflineScopeKey.from(api.origin, uid, api.session.local)
        return scope.takeIf { it.isValid }
    }

    fun resolveOfflineSource(): OfflinePageDataSource? {
        val scope = resolveOfflineScope() ?: return null
        val existing = activeOfflineSource
        if (existing != null && existing.scopeKey == scope) return existing
        return OfflinePageDataSource(offlineStore, scope).also { activeOfflineSource = it }
    }

    fun resolveOfflinePageFile(bookId: String, pageNumber: Int): File? =
        resolveOfflineSource()?.resolvePageFile(bookId, pageNumber)

    fun hasOfflineEpub(bookId: String): Boolean =
        resolveOfflineSource()?.resolveOfflineEpub(bookId) != null

    suspend fun prepareOfflineEpub(bookId: String): DownloadedEpub? = withContext(Dispatchers.IO) {
        val staged = resolveOfflineSource()?.prepareOfflineEpubForExternalViewer(context, bookId)
            ?: return@withContext null
        DownloadedEpub(file = staged.first, displayName = staged.second)
    }

    fun mirrorProgressToOfflineStore(bookId: String, page: Int, completed: Boolean) {
        val scope = resolveOfflineScope() ?: return
        offlineStore.updateReadingProgress(scope.scopeHash, bookId, page, completed)
    }

    fun handleVolumeClosed(bookId: String?, readCompleted: Boolean) {
        if (bookId.isNullOrBlank() || !readCompleted) return
        val scope = resolveOfflineScope() ?: return
        val deleted = OfflineDownloadManager.getInstance(context)
            .onBookReadingSessionClosed(scope.scopeHash, bookId, readCompleted = true)
        if (deleted) {
            activeOfflineSource?.invalidateCache(bookId)
        }
    }

    suspend fun loadBook(
        bookId: String,
        seriesId: String,
        store: ReaderPageStore,
        sessionLowBandwidth: Boolean,
        lowBandwidthState: LowBandwidthState?,
        onLowBandwidthState: (LowBandwidthState?) -> Unit,
        onFetchedBook: (ReaderBook) -> Unit,
        onStatusPoll: (BookLoadStatus?, Long) -> Unit,
    ): LoadedBookResult {
        // Fast zero-network path when this (scopeHash, bookId) has a complete local offline package.
        val offlineLoad = withContext(Dispatchers.IO) {
            val source = resolveOfflineSource() ?: return@withContext null
            OfflineReaderAdapter.loadBook(source, bookId)
        }
        if (offlineLoad != null && offlineLoad.book.seriesId == seriesId) {
            onFetchedBook(offlineLoad.book)
            if (settingsController.settings == null) {
                settingsController.applyConfiguration(offlineLoad.series, rawSettings = null)
            }
            return LoadedBookResult(
                book = offlineLoad.book,
                pagesResponse = offlineLoad.pagesResponse,
                fromOffline = true,
            )
        }
        val offlineEpubManifest = withContext(Dispatchers.IO) {
            resolveOfflineSource()?.resolveOfflineEpub(bookId)?.first
        }
        if (offlineEpubManifest != null && offlineEpubManifest.seriesId == seriesId) {
            val epubBook = OfflineReaderAdapter.toReaderBook(offlineEpubManifest)
            onFetchedBook(epubBook)
            throw ReaderHttpError(
                status = 422,
                code = EpubUnsupportedCode.REFLOW.wireCode,
                fileDownloadPath = offlineEpubManifest.epubDownloadPath.ifBlank {
                    "/api/v1/books/${offlineEpubManifest.bookId}/file"
                },
            )
        }
        if (offlineMode) {
            throw IOException(AppStrings.tr("未找到完整的本地离线漫画数据"))
        }

        val (loadedBook, pagesResponse) = coroutineScope {
            val started = SystemClock.elapsedRealtime()
            val polling = launch {
                pollLoadStatus({ if (api.userId != null || api.identified) api.loadStatus(bookId) else null }) { result ->
                    onStatusPoll(result, SystemClock.elapsedRealtime() - started)
                }
            }
            try {
                val identifyDeferred = async {
                    if (!api.identified) api.identify()
                }
                val seriesDeferred = async {
                    if (settingsController.settings == null) api.series(seriesId) else null
                }
                val rawSettingsDeferred = async {
                    if (settingsController.settings == null) settingsController.fetchRawSettings() else null
                }
                val accountDeferred = async {
                    if (lowBandwidthState == null) {
                        try {
                            val fetched = withTimeoutOrNull(2_500) { api.fetchLowBandwidthState() }
                            onLowBandwidthState(fetched)
                            store.lowBandwidth = sessionLowBandwidth || fetched?.effective == true
                        } catch (cancel: CancellationException) {
                            throw cancel
                        } catch (_: Exception) {
                            // Older or temporarily unavailable account endpoints leave the reader usable.
                        }
                    }
                }
                val bookDeferred = async { api.book(bookId) }
                val pagesDeferred = async {
                    try {
                        Result.success(api.pages(bookId))
                    } catch (cancel: CancellationException) {
                        throw cancel
                    } catch (error: Throwable) {
                        Result.failure(error)
                    }
                }

                identifyDeferred.await()
                progressProvider()?.replayPersisted()
                val current = bookDeferred.await()
                if (current.seriesId != seriesId) throw IOException("Volume does not belong to series")
                onFetchedBook(current)
                val availablePages = pagesDeferred.await().getOrThrow()
                if (settingsController.settings == null) {
                    settingsController.applyConfiguration(
                        checkNotNull(seriesDeferred.await()),
                        rawSettingsDeferred.await(),
                    )
                } else {
                    seriesDeferred.await()
                    rawSettingsDeferred.await()
                }
                accountDeferred.await()
                current to availablePages
            } finally {
                polling.cancel()
            }
        }
        return LoadedBookResult(book = loadedBook, pagesResponse = pagesResponse, fromOffline = false)
    }

    suspend fun findSibling(current: ReaderBook, forward: Boolean, activeOfflineBook: Boolean): ReaderBook? {
        if (offlineMode || activeOfflineBook) {
            val offlineSibling = withContext(Dispatchers.IO) {
                resolveOfflineSource()?.let { OfflineReaderAdapter.findSibling(it, current, forward) }
            }
            if (offlineMode) return offlineSibling
            if (offlineSibling != null) {
                return try {
                    api.sibling(current, forward) ?: offlineSibling
                } catch (ce: CancellationException) {
                    throw ce
                } catch (_: Exception) {
                    offlineSibling
                }
            }
        }
        return try {
            api.sibling(current, forward)
        } catch (ce: CancellationException) {
            throw ce
        } catch (error: Exception) {
            val fallback = withContext(Dispatchers.IO) {
                resolveOfflineSource()?.let { OfflineReaderAdapter.findSibling(it, current, forward) }
            }
            fallback ?: throw error
        }
    }

    fun applyLoadingPollStatus(
        currentStatus: ReaderStatus?,
        result: BookLoadStatus?,
        elapsedMs: Long,
        offerLowBandwidth: (Long, Long) -> Boolean,
    ): ReaderStatus? {
        val loading = currentStatus?.takeIf { it.loading } ?: return currentStatus
        val active = result?.takeIf { it.active }
        return loading.copy(
            progress = loadProgressDisplay(loading.message, result, elapsedMs),
            offerLowBandwidth = offerLowBandwidth(
                maxOf(active?.bytesTotal ?: 0, active?.bytesLoaded ?: 0),
                maxOf(elapsedMs, active?.elapsedMs ?: 0),
            ),
        )
    }

    suspend fun executePageAction(
        activity: Context,
        store: ReaderPageStore,
        current: ReaderBook,
        entry: ReaderPage,
        half: PageHalf,
        crop: Boolean,
        action: ReaderPageAction,
        isClosing: () -> Boolean,
        onStartActivity: (android.content.Intent) -> Unit,
        onToast: (String) -> Unit,
    ) {
        if (action == ReaderPageAction.COVER) {
            PageActionsHelper.setAsBookCover(api, store, current, entry, half, crop)
            onToast(AppStrings.tr("已设为本卷封面"))
            return
        }
        val exported = store.exportImage(current, entry, half, crop)
        if ((!offlineMode && !api.session.current()) || isClosing()) return
        val name = "${current.title} - ${entry.number}"
        when (action) {
            ReaderPageAction.SAVE -> {
                PageActionsHelper.saveToGallery(activity, exported, name)
                onToast(AppStrings.tr("已保存到系统相册"))
            }
            ReaderPageAction.SHARE -> {
                onStartActivity(PageActionsHelper.shareImage(activity, exported, name))
            }
            ReaderPageAction.COPY -> {
                PageActionsHelper.copyToClipboard(activity, exported, name)
                onToast(AppStrings.tr("已复制图片到剪贴板"))
            }
            ReaderPageAction.COVER -> Unit
        }
    }
}
