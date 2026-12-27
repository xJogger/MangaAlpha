// INVARIANT(§6.5, §6.12, §6.16)

package io.github.xjogger.fakekomga115.reader.controller

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Icon
import androidx.compose.material3.ListItem
import androidx.compose.material3.ListItemDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.i18n.AppErrorMessages
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.i18n.ctr
import io.github.xjogger.fakekomga115.i18n.ctrf
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.ReaderHttpError
import io.github.xjogger.fakekomga115.reader.ui.EinkButton
import io.github.xjogger.fakekomga115.reader.ui.EinkModalSheet
import io.github.xjogger.fakekomga115.reader.ui.LocalReaderEinkMode
import io.github.xjogger.fakekomga115.reader.ui.ReaderIcons
import io.github.xjogger.fakekomga115.reader.ui.ReaderModalSheet
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch

internal data class SpreadFavoriteTarget(
    val leftPage: Int,
    val rightPage: Int,
)

/**
 * Coordinates single-page favorite state and dual-page spread chooser UI for both `standard` and
 * pure monochrome `eink` native readers.
 *
 * Contracts:
 * - Zero writes or network fetches in incognito mode or when the active session is stale.
 * - Switching books cancels in-flight jobs and drops stale responses before mutating state.
 * - Legacy servers returning 404 degrade silently on initial load and show a friendly toast on toggle.
 */
internal class ReaderPageFavoriteController(
    private val scope: CoroutineScope,
    private val apiProvider: () -> ReaderApi,
    private val isIncognito: () -> Boolean,
    private val isActive: () -> Boolean,
    private val onToast: (String) -> Unit,
) {
    var activeBookId: String? = null
        private set

    var favoritedPages by mutableStateOf<Set<Int>>(emptySet())
        private set

    var busyPages by mutableStateOf<Set<Int>>(emptySet())
        private set

    var spreadChooserTarget by mutableStateOf<SpreadFavoriteTarget?>(null)
        private set

    val hasChooserOpen: Boolean
        get() = spreadChooserTarget != null

    private var loadJob: Job? = null
    private var spreadChooserBookId: String? = null
    private val inFlightToggles = LinkedHashMap<Pair<String, Int>, Job>()
    private val locallyMutatedPages = LinkedHashMap<Int, Boolean>()

    fun loadForBook(bookId: String?) {
        cancelInFlightJobs()
        spreadChooserTarget = null
        spreadChooserBookId = null
        favoritedPages = emptySet()
        busyPages = emptySet()
        locallyMutatedPages.clear()
        val normalized = bookId?.trim()?.takeIf { it.isNotEmpty() }
        activeBookId = normalized
        if (normalized == null || isIncognito() || !isActive()) return
        val api = apiProvider()
        if (!api.session.current()) return
        val job = scope.launch(start = CoroutineStart.LAZY) {
            val items = try {
                api.listBookPageFavorites(normalized)
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (_: ReaderHttpError) {
                // Legacy servers (404) or transient read errors must never interrupt reading.
                return@launch
            } catch (_: Exception) {
                return@launch
            }
            if (activeBookId != normalized || !isActive() || isIncognito() || !api.session.current()) {
                return@launch
            }
            val merged = LinkedHashSet<Int>(items.size + locallyMutatedPages.size)
            for (item in items) {
                if (item.pageNumber >= 1) merged.add(item.pageNumber)
            }
            for ((pageNumber, isFav) in locallyMutatedPages) {
                if (isFav) merged.add(pageNumber) else merged.remove(pageNumber)
            }
            favoritedPages = merged.toSet()
        }
        loadJob = job
        job.start()
    }

    fun isAnyFavorited(visiblePages: List<Int>): Boolean = visiblePages.any { it in favoritedPages }

    fun onStarClick(bookId: String, visiblePages: List<Int>) {
        if (bookId.isBlank() || isIncognito() || !isActive()) return
        if (!apiProvider().session.current()) return
        val pages = visiblePages.filter { it >= 1 }.distinct()
        if (pages.isEmpty()) return
        if (pages.size == 1) {
            togglePage(bookId, pages[0])
        } else {
            spreadChooserBookId = bookId
            spreadChooserTarget = SpreadFavoriteTarget(leftPage = pages[0], rightPage = pages[1])
        }
    }

    fun dismissSpreadChooser() {
        spreadChooserTarget = null
        spreadChooserBookId = null
    }

    fun selectSpreadPage(pageNumber: Int) {
        val targetBookId = spreadChooserBookId ?: activeBookId
        dismissSpreadChooser()
        if (!targetBookId.isNullOrBlank()) {
            togglePage(targetBookId, pageNumber)
        }
    }

    fun togglePage(bookId: String, pageNumber: Int) {
        if (bookId.isBlank() || pageNumber < 1 || isIncognito() || !isActive()) return
        val api = apiProvider()
        if (!api.session.current()) return
        if (activeBookId != null && activeBookId != bookId) return
        if (activeBookId == null) activeBookId = bookId
        val key = bookId to pageNumber
        if (key in inFlightToggles) return
        val currentlyFavorited = pageNumber in favoritedPages
        val job = scope.launch(start = CoroutineStart.LAZY) {
            try {
                if (currentlyFavorited) {
                    api.removeBookPageFavorite(bookId, pageNumber)
                    if (activeBookId == bookId && isActive() && !isIncognito() && api.session.current()) {
                        locallyMutatedPages[pageNumber] = false
                        favoritedPages = favoritedPages - pageNumber
                        onToast(AppStrings.trf("已取消第 %d 页收藏", pageNumber))
                    }
                } else {
                    val created = api.addBookPageFavorite(bookId, pageNumber)
                    val resolvedPage = created.pageNumber.takeIf { it >= 1 } ?: pageNumber
                    if (activeBookId == bookId && isActive() && !isIncognito() && api.session.current()) {
                        locallyMutatedPages[resolvedPage] = true
                        favoritedPages = favoritedPages + resolvedPage
                        onToast(AppStrings.trf("已收藏第 %d 页", resolvedPage))
                    }
                }
            } catch (cancel: CancellationException) {
                throw cancel
            } catch (error: ReaderHttpError) {
                if (activeBookId == bookId && isActive()) {
                    onToast(formatFavoriteError(error))
                }
            } catch (_: Exception) {
                if (activeBookId == bookId && isActive()) {
                    onToast(AppStrings.tr("请求失败，请检查连接后重试。"))
                }
            } finally {
                inFlightToggles.remove(key)
                if (activeBookId == bookId) {
                    busyPages = busyPages - pageNumber
                }
            }
        }
        inFlightToggles[key] = job
        busyPages = busyPages + pageNumber
        job.start()
    }

    fun cancel() {
        cancelInFlightJobs()
        dismissSpreadChooser()
        busyPages = emptySet()
    }

    fun reset() {
        cancel()
        activeBookId = null
        favoritedPages = emptySet()
        locallyMutatedPages.clear()
    }

    private fun cancelInFlightJobs() {
        loadJob?.cancel()
        loadJob = null
        val jobs = inFlightToggles.values.toList()
        inFlightToggles.clear()
        for (job in jobs) {
            job.cancel()
        }
    }

    private fun formatFavoriteError(error: ReaderHttpError): String {
        if (error.status == 404) {
            return AppStrings.tr("当前服务端版本暂不支持单页收藏")
        }
        val fallback = when (error.status) {
            401, 409 -> AppStrings.tr("登录账号已更改或会话已过期，请返回书架重新打开。")
            403 -> AppStrings.tr("当前账号没有操作权限。")
            else -> AppStrings.tr("请求失败，请检查连接后重试。")
        }
        return AppErrorMessages.resolveForApi(error.code, error.serverMessage, fallback)
    }
}

@Composable
internal fun ReaderPageFavoriteSpreadSheet(controller: ReaderPageFavoriteController) {
    val target = controller.spreadChooserTarget ?: return
    ReaderPageFavoriteSpreadSheet(
        target = target,
        favoritedPages = controller.favoritedPages,
        busyPages = controller.busyPages,
        onDismiss = controller::dismissSpreadChooser,
        onSelectPage = controller::selectSpreadPage,
    )
}

@Composable
internal fun ReaderPageFavoriteSpreadSheet(
    target: SpreadFavoriteTarget,
    favoritedPages: Set<Int>,
    busyPages: Set<Int>,
    onDismiss: () -> Unit,
    onSelectPage: (Int) -> Unit,
) {
    val leftFavorited = target.leftPage in favoritedPages
    val rightFavorited = target.rightPage in favoritedPages
    val leftBusy = target.leftPage in busyPages
    val rightBusy = target.rightPage in busyPages
    val leftLabel = if (leftFavorited) {
        ctrf("取消左页收藏（第 %d 页）", target.leftPage)
    } else {
        ctrf("收藏左页（第 %d 页）", target.leftPage)
    }
    val rightLabel = if (rightFavorited) {
        ctrf("取消右页收藏（第 %d 页）", target.rightPage)
    } else {
        ctrf("收藏右页（第 %d 页）", target.rightPage)
    }

    if (LocalReaderEinkMode.current) {
        EinkModalSheet(
            onDismiss = onDismiss,
            title = ctr("收藏单页"),
            blocks = listOf(
                {
                    EinkButton(
                        label = leftLabel,
                        modifier = Modifier.fillMaxWidth().testTag("page_favorite_spread_left"),
                        enabled = !leftBusy,
                        selected = leftFavorited,
                    ) { onSelectPage(target.leftPage) }
                },
                {
                    EinkButton(
                        label = rightLabel,
                        modifier = Modifier.fillMaxWidth().testTag("page_favorite_spread_right"),
                        enabled = !rightBusy,
                        selected = rightFavorited,
                    ) { onSelectPage(target.rightPage) }
                },
            ),
        )
    } else {
        ReaderModalSheet(onDismiss = onDismiss) {
            Column(Modifier.fillMaxWidth().padding(bottom = 12.dp)) {
                Text(
                    text = ctr("收藏单页"),
                    modifier = Modifier.padding(horizontal = 20.dp, vertical = 8.dp),
                    style = MaterialTheme.typography.titleMedium,
                )
                SpreadFavoriteListItem(
                    label = leftLabel,
                    favorited = leftFavorited,
                    enabled = !leftBusy,
                    testTag = "page_favorite_spread_left",
                    onClick = { onSelectPage(target.leftPage) },
                )
                SpreadFavoriteListItem(
                    label = rightLabel,
                    favorited = rightFavorited,
                    enabled = !rightBusy,
                    testTag = "page_favorite_spread_right",
                    onClick = { onSelectPage(target.rightPage) },
                )
            }
        }
    }
}

@Composable
private fun SpreadFavoriteListItem(
    label: String,
    favorited: Boolean,
    enabled: Boolean,
    testTag: String,
    onClick: () -> Unit,
) {
    ListItem(
        headlineContent = { Text(label) },
        leadingContent = {
            Icon(
                imageVector = if (favorited) ReaderIcons.StarFilled else ReaderIcons.StarOutline,
                contentDescription = null,
                tint = if (favorited) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.onSurface,
            )
        },
        modifier = Modifier
            .fillMaxWidth()
            .testTag(testTag)
            .clickable(enabled = enabled, role = Role.Button, onClick = onClick),
        colors = ListItemDefaults.colors(containerColor = Color.Transparent),
    )
}
