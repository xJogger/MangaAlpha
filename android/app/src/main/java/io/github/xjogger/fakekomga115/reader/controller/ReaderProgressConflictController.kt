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
import io.github.xjogger.fakekomga115.reader.data.RemoteReadProgress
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
    private var knownRemoteBookId: String? = null
    private var knownRemoteProgress: RemoteReadProgress? = null
    private var userNavigated = false

    fun reset() {
        probeJob?.cancel()
        probeJob = null
        state = RemoteProgressConflictState.Idle
        probedBookId = null
        openingSnapshot = null
        knownRemoteBookId = null
        knownRemoteProgress = null
        userNavigated = false
    }

    fun cancel() {
        probeJob?.cancel()
        probeJob = null
    }

    private fun recordKnownRemote(bookId: String, remote: RemoteReadProgress?) {
        if (remote == null) return
        if (knownRemoteBookId != bookId) {
            knownRemoteBookId = bookId
            knownRemoteProgress = remote
            return
        }
        val existing = knownRemoteProgress
        val existingTs = existing?.updatedAt
        val incomingTs = remote.updatedAt
        if (existing == null || (incomingTs != null && (existingTs == null || incomingTs >= existingTs))) {
            knownRemoteProgress = remote
        }
    }

    private fun effectiveRemoteFor(book: ReaderBook): RemoteReadProgress? {
        val tracked = knownRemoteProgress?.takeIf { knownRemoteBookId == book.id }
        val fromBook = book.remoteProgress
        if (tracked == null) return fromBook
        if (fromBook == null) return tracked
        val trackedTs = tracked.updatedAt
        val bookTs = fromBook.updatedAt
        return when {
            trackedTs != null && bookTs != null -> if (trackedTs >= bookTs) tracked else fromBook
            trackedTs != null -> tracked
            else -> fromBook
        }
    }

    private fun RemoteReadProgress.baselineString(): String? =
        rawUpdatedAt?.trim()?.takeIf { it.isNotEmpty() } ?: updatedAt?.toRfc3339Utc()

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
        knownRemoteBookId = null
        knownRemoteProgress = null
        recordKnownRemote(loadedBook.id, loadedBook.remoteProgress)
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
                    loadedBook.remoteProgress.baselineString(),
                    loadedBook.remoteProgress.updatedAt,
                )
            }
        }
        return startPage
    }

    fun shouldDeferInitialOverwrite(book: ReaderBook, currentPage: Int, totalPages: Int, turned: Boolean): Boolean {
        if (turned || userNavigated || state is RemoteProgressConflictState.Resolved) return false
        val remote = effectiveRemoteFor(book) ?: return false
        if (remote.page.coerceIn(1, totalPages.coerceAtLeast(1)) == currentPage) return false
        val opening = openingSnapshot?.takeIf { it.bookId == book.id }
        return opening == null || (remote.updatedAt != null && remote.updatedAt > opening.updatedAt)
    }

    fun onUserTurnedPage() {
        userNavigated = true
        val active = state as? RemoteProgressConflictState.ConflictBanner
        if (active != null) {
            state = RemoteProgressConflictState.Resolved
            val baseline = active.rawUpdatedAt?.trim()?.takeIf { it.isNotEmpty() }
                ?: active.remoteUpdatedAt.toRfc3339Utc()
            progressProvider()?.noteRemoteBaseline(active.bookId, baseline, active.remoteUpdatedAt)
            return
        }
        val bookId = activeBookId() ?: return
        val remote = knownRemoteProgress?.takeIf { knownRemoteBookId == bookId } ?: return
        val remoteTs = remote.updatedAt ?: return
        progressProvider()?.noteRemoteBaseline(bookId, remote.baselineString(), remoteTs)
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
            recordKnownRemote(targetBook.id, remote)
            val remoteTs = remote?.updatedAt
            val remoteBaseline = remote?.baselineString()
            if (state is RemoteProgressConflictState.Resolved) {
                if (userNavigated && remoteTs != null) {
                    progressProvider()?.noteRemoteBaseline(
                        targetBook.id,
                        remoteBaseline,
                        remoteTs,
                        refreshUnsentPending = true,
                    )
                }
                return@launch
            }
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
                if (userNavigated && remoteTs != null) {
                    progressProvider()?.noteRemoteBaseline(
                        targetBook.id,
                        remoteBaseline,
                        remoteTs,
                        refreshUnsentPending = false,
                    )
                }
            } else if (remote != null) {
                if (userNavigated && remoteTs != null) {
                    progressProvider()?.noteRemoteBaseline(
                        targetBook.id,
                        remoteBaseline,
                        remoteTs,
                        refreshUnsentPending = true,
                    )
                } else if (remote.page.coerceIn(1, totalPages.coerceAtLeast(1)) == currentPage()) {
                    progressProvider()?.noteRemoteBaseline(targetBook.id, remoteBaseline, remoteTs)
                }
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
                rawUpdatedAt = conflict.rawUpdatedAt,
            )
        }
    }
}
