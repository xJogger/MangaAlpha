// INVARIANT(§3.7, §6.5)

package io.github.xjogger.fakekomga115.reader.controller

import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import io.github.xjogger.fakekomga115.reader.data.LocalProgressSnapshot
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderProgress
import io.github.xjogger.fakekomga115.reader.data.RemoteProgressConflictState
import io.github.xjogger.fakekomga115.reader.data.evaluateRemoteProgressConflict
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch

/**
 * Coordinates CH-18 cross-device reading progress conflict detection for [io.github.xjogger.fakekomga115.NativeReaderActivity]:
 * - Local 0-wait opening using persisted local progress snapshot.
 * - Strictly at most 1 non-blocking background probe per opened book (silent on failure, zero retry loops).
 * - Non-blocking resolution via explicit Jump (aligns monotonic clock), Dismiss, or active local page turn.
 */
internal class ReaderProgressConflictController(
    private val scope: CoroutineScope,
    private val isIncognito: () -> Boolean,
    private val isActive: () -> Boolean,
    private val activeBookId: () -> String?,
    private val currentPage: () -> Int,
    private val currentPageFinished: () -> Boolean,
    private val totalPages: () -> Int,
    private val apiProvider: () -> ReaderApi,
    private val progressProvider: () -> ReaderProgress?,
) {
    var state by mutableStateOf<RemoteProgressConflictState>(RemoteProgressConflictState.Idle)
        private set

    private var probeJob: Job? = null
    private var probedBookId: String? = null
    private var openingSnapshot: LocalProgressSnapshot? = null
    private var userNavigated = false

    fun reset() {
        probeJob?.cancel()
        probeJob = null
        state = RemoteProgressConflictState.Idle
        probedBookId = null
        openingSnapshot = null
        userNavigated = false
    }

    fun cancel() {
        probeJob?.cancel()
        probeJob = null
    }

    /**
     * Resolves the immediate 0-wait local opening page and seeds local baseline state without
     * blocking on any remote progress probe.
     */
    fun prepareForOpen(
        loadedBook: ReaderBook,
        requestedPage: Int,
        pageFinished: Boolean,
        totalPages: Int,
    ): Int {
        val progress = progressProvider()
        val localSnap = if (!isIncognito()) progress?.localSnapshot(loadedBook.id) else null
        openingSnapshot = localSnap
        userNavigated = false
        val startPage = progress?.resolveLocalOpenPage(loadedBook.id, requestedPage, loadedBook.resumePage, totalPages)
            ?: (if (requestedPage <= 0) loadedBook.resumePage else requestedPage).coerceIn(1, totalPages.coerceAtLeast(1))
        if (!isIncognito()) {
            if (localSnap != null && localSnap.page == startPage &&
                localSnap.completed == (startPage >= totalPages && pageFinished)
            ) {
                progress?.seedOpenedPosition(loadedBook, startPage, totalPages, pageFinished, localSnap)
            } else if (localSnap == null && requestedPage <= 0 && loadedBook.remoteProgress != null) {
                progress?.noteRemoteBaseline(
                    loadedBook.id,
                    loadedBook.remoteProgress.rawUpdatedAt,
                    loadedBook.remoteProgress.updatedAt,
                )
            }
        }
        return startPage
    }

    fun shouldDeferInitialOverwrite(book: ReaderBook, currentPage: Int, totalPages: Int, turned: Boolean): Boolean {
        if (turned || userNavigated || openingSnapshot != null) return false
        val remote = book.remoteProgress ?: return false
        return remote.page.coerceIn(1, totalPages.coerceAtLeast(1)) != currentPage
    }

    fun onUserTurnedPage() {
        userNavigated = true
        val active = state as? RemoteProgressConflictState.ConflictBanner ?: return
        state = RemoteProgressConflictState.Resolved
        progressProvider()?.alignClockAtLeast(active.remoteUpdatedAt)
    }

    fun probeOnce(targetBook: ReaderBook, totalPages: Int) {
        if (isIncognito() || !isActive() || probedBookId == targetBook.id) return
        probedBookId = targetBook.id
        probeJob?.cancel()
        probeJob = scope.launch {
            val remote = try {
                apiProvider().readProgress(targetBook.id) ?: targetBook.remoteProgress
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (_: Exception) {
                null
            }
            if (!isActive() || activeBookId() != targetBook.id) return@launch
            if (state is RemoteProgressConflictState.Resolved) return@launch
            val baselineTs = if (userNavigated) {
                progressProvider()?.localSnapshot(targetBook.id)?.updatedAt
            } else {
                openingSnapshot?.takeIf { it.bookId == targetBook.id }?.updatedAt
            }
            val conflict = evaluateRemoteProgressConflict(
                bookId = targetBook.id,
                currentPage = currentPage(),
                totalPages = totalPages,
                localUpdatedAt = baselineTs,
                remote = remote,
            )
            if (conflict != null) {
                state = conflict
            } else if (remote != null && remote.page.coerceIn(1, totalPages.coerceAtLeast(1)) == currentPage()) {
                progressProvider()?.noteRemoteBaseline(targetBook.id, remote.rawUpdatedAt, remote.updatedAt)
            }
        }
    }

    fun acceptConflict(book: ReaderBook, onSeek: (Int) -> Unit) {
        val conflict = state as? RemoteProgressConflictState.ConflictBanner ?: return
        if (conflict.bookId != book.id) return
        state = RemoteProgressConflictState.Resolved
        progressProvider()?.alignToRemote(
            book = book,
            remotePage = conflict.remotePage,
            total = totalPages(),
            remoteCompleted = conflict.remoteCompleted,
            remoteUpdatedAt = conflict.remoteUpdatedAt,
            rawUpdatedAt = conflict.rawUpdatedAt,
        )
        onSeek(conflict.remotePage)
    }

    fun dismissConflict(book: ReaderBook) {
        val conflict = state as? RemoteProgressConflictState.ConflictBanner ?: return
        state = RemoteProgressConflictState.Resolved
        val total = totalPages()
        if (conflict.bookId == book.id && total > 0) {
            progressProvider()?.keepLocalAfterConflict(
                book = book,
                page = currentPage(),
                total = total,
                pageFinished = currentPageFinished(),
                remoteUpdatedAt = conflict.remoteUpdatedAt,
            )
        }
    }
}
