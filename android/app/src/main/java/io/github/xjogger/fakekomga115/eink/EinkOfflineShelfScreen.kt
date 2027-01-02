// INVARIANT(§6.17)

package io.github.xjogger.fakekomga115.eink

import android.graphics.Bitmap
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.FilterQuality
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.i18n.ctr
import io.github.xjogger.fakekomga115.i18n.ctrf
import io.github.xjogger.fakekomga115.offline.OfflineBookManifest
import io.github.xjogger.fakekomga115.offline.OfflineDownloadStatus
import io.github.xjogger.fakekomga115.offline.OfflineMediaKind
import io.github.xjogger.fakekomga115.offline.OfflineQueueSnapshot
import io.github.xjogger.fakekomga115.offline.OfflineSeriesSummary
import io.github.xjogger.fakekomga115.offline.OfflineStorageStats
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import java.io.File
import java.util.concurrent.atomic.AtomicReference

private enum class OfflineShelfTab(val label: String) {
    DOWNLOADED("已下载"),
    QUEUE("下载队列"),
}

private const val OFFLINE_ROWS_PER_PAGE = 5

/**
 * Pure monochrome (#000000 / #FFFFFF), zero-scroll, zero-animation E-Ink offline bookshelf screen.
 * Operates 100% locally from `filesDir/offline_comics/<scopeHash>/` with zero network traffic.
 */
@Composable
internal fun EinkOfflineShelfScreen(
    username: String,
    isStandaloneOfflineStage: Boolean,
    seriesSummaries: List<OfflineSeriesSummary>,
    queueSnapshot: OfflineQueueSnapshot,
    stats: OfflineStorageStats,
    darkMode: Boolean,
    coverFileResolver: (bookId: String, coverName: String) -> File?,
    onBack: () -> Unit,
    onRetryConnect: (() -> Unit)? = null,
    onOpenOfflineSettings: () -> Unit,
    onOpenBookOffline: (OfflineBookManifest) -> Unit,
    onDeleteBook: (OfflineBookManifest) -> Unit,
    onDeleteSeries: (OfflineSeriesSummary) -> Unit,
    onPauseBook: (OfflineBookManifest) -> Unit,
    onResumeBook: (OfflineBookManifest) -> Unit,
    onDeleteCompleted: () -> Unit,
    coversReleased: Boolean = false,
) {
    val colors = MaterialTheme.colorScheme
    var activeTab by remember { mutableStateOf(OfflineShelfTab.DOWNLOADED) }
    var selectedSeriesId by remember { mutableStateOf<String?>(null) }
    var page by remember { mutableIntStateOf(0) }

    val selectedSeries = remember(seriesSummaries, selectedSeriesId) {
        selectedSeriesId?.let { id -> seriesSummaries.firstOrNull { it.seriesId == id } }
    }
    LaunchedEffect(selectedSeriesId, seriesSummaries.size) {
        if (selectedSeriesId != null && selectedSeries == null) {
            selectedSeriesId = null
            page = 0
        }
    }

    val queueBooks = remember(queueSnapshot.books) {
        queueSnapshot.books.filter { it.status != OfflineDownloadStatus.COMPLETED }
    }

    Column(
        modifier = Modifier
            .fillMaxSize()
            .background(colors.background),
    ) {
        // Header bar
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = 10.dp, vertical = 8.dp),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                EinkMonoButton(
                    label = if (selectedSeries != null) ctr("← 返回") else if (isStandaloneOfflineStage) ctr("重连") else ctr("← 返回"),
                    onClick = {
                        if (selectedSeries != null) {
                            selectedSeriesId = null
                            page = 0
                        } else if (isStandaloneOfflineStage && onRetryConnect != null) {
                            onRetryConnect()
                        } else {
                            onBack()
                        }
                    },
                )
                Text(
                    text = selectedSeries?.seriesTitle ?: ctr("离线书架"),
                    style = MaterialTheme.typography.titleMedium.copy(fontWeight = FontWeight.Bold),
                    color = colors.onBackground,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                EinkMonoButton(
                    label = ctr("离线设置"),
                    onClick = onOpenOfflineSettings,
                )
            }

            if (selectedSeries == null) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    for (tab in OfflineShelfTab.entries) {
                        val tabLabel = if (tab == OfflineShelfTab.QUEUE && queueBooks.isNotEmpty()) {
                            "${ctr(tab.label)} (${queueBooks.size})"
                        } else {
                            ctr(tab.label)
                        }
                        EinkMonoChip(
                            label = tabLabel,
                            selected = activeTab == tab,
                            onClick = {
                                activeTab = tab
                                page = 0
                            },
                        )
                    }
                    Spacer(modifier = Modifier.weight(1f))
                    EinkMonoChip(
                        label = ctr("清理已读"),
                        selected = false,
                        onClick = onDeleteCompleted,
                    )
                }
            }

            val summaryText = if (selectedSeries != null) {
                ctrf(
                    "已离线 %1\$d / %2\$d 卷 · %3\$s",
                    selectedSeries.completedCount,
                    selectedSeries.totalCount,
                    formatByteSize(selectedSeries.totalBytes),
                )
            } else {
                val userPart = if (username.isNotBlank()) "$username · " else ""
                userPart + ctrf(
                    "已缓存 %1\$d 部 %2\$d 卷 · 占用 %3\$s · 可用 %4\$s",
                    stats.seriesCount,
                    stats.completedBookCount,
                    formatByteSize(stats.totalBytes),
                    formatByteSize(stats.availableDiskBytes),
                )
            }
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween,
            ) {
                Text(
                    text = summaryText,
                    style = MaterialTheme.typography.bodySmall.copy(fontWeight = FontWeight.Bold),
                    color = colors.onBackground,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
                if (selectedSeries != null) {
                    EinkMonoChip(
                        label = ctr("删整部"),
                        selected = false,
                        onClick = {
                            onDeleteSeries(selectedSeries)
                            selectedSeriesId = null
                            page = 0
                        },
                    )
                }
            }
        }
        EinkDivider(thickness = 1.dp)

        // Body (zero-scroll paged list)
        val totalItems = when {
            selectedSeries != null -> selectedSeries.books.size
            activeTab == OfflineShelfTab.DOWNLOADED -> seriesSummaries.size
            else -> queueBooks.size
        }
        val totalPages = ((totalItems + OFFLINE_ROWS_PER_PAGE - 1) / OFFLINE_ROWS_PER_PAGE).coerceAtLeast(1)
        val safePage = page.coerceIn(0, totalPages - 1)
        val start = safePage * OFFLINE_ROWS_PER_PAGE
        val end = minOf(totalItems, start + OFFLINE_ROWS_PER_PAGE)

        Column(
            modifier = Modifier
                .weight(1f)
                .fillMaxWidth()
                .padding(horizontal = 10.dp, vertical = 8.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            if (totalItems == 0) {
                Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                    Text(
                        text = when {
                            selectedSeries != null -> ctr("暂无离线分卷")
                            activeTab == OfflineShelfTab.DOWNLOADED -> ctr("当前账号暂无离线缓存漫画")
                            else -> ctr("下载队列为空")
                        },
                        style = MaterialTheme.typography.titleMedium,
                        color = colors.onBackground,
                        textAlign = TextAlign.Center,
                    )
                }
            } else if (selectedSeries != null) {
                for (i in start until end) {
                    val book = selectedSeries.books[i]
                    OfflineBookRowCard(
                        manifest = book,
                        coverFile = coverFileResolver(book.bookId, book.coverFile),
                        darkMode = darkMode,
                        coversReleased = coversReleased,
                        onOpen = { onOpenBookOffline(book) },
                        onPause = { onPauseBook(book) },
                        onResume = { onResumeBook(book) },
                        onDelete = { onDeleteBook(book) },
                    )
                }
            } else if (activeTab == OfflineShelfTab.DOWNLOADED) {
                for (i in start until end) {
                    val series = seriesSummaries[i]
                    OfflineSeriesRowCard(
                        summary = series,
                        darkMode = darkMode,
                        coversReleased = coversReleased,
                        onClick = {
                            selectedSeriesId = series.seriesId
                            page = 0
                        },
                        onDelete = { onDeleteSeries(series) },
                    )
                }
            } else {
                for (i in start until end) {
                    val book = queueBooks[i]
                    OfflineBookRowCard(
                        manifest = book,
                        coverFile = coverFileResolver(book.bookId, book.coverFile),
                        darkMode = darkMode,
                        coversReleased = coversReleased,
                        onOpen = { onOpenBookOffline(book) },
                        onPause = { onPauseBook(book) },
                        onResume = { onResumeBook(book) },
                        onDelete = { onDeleteBook(book) },
                    )
                }
            }
        }

        // Pager bar
        EinkPagerBar(
            currentPage = safePage,
            totalPages = totalPages,
            totalElements = totalItems.toLong(),
            loading = false,
            onPrevious = { if (safePage > 0) page = safePage - 1 },
            onNext = { if (safePage + 1 < totalPages) page = safePage + 1 },
            onOpenJumpDialog = {},
            onFirstPage = { page = 0 },
            onLastPage = { page = (totalPages - 1).coerceAtLeast(0) },
        )
    }
}

@Composable
private fun OfflineSeriesRowCard(
    summary: OfflineSeriesSummary,
    darkMode: Boolean,
    coversReleased: Boolean,
    onClick: () -> Unit,
    onDelete: () -> Unit,
) {
    val colors = MaterialTheme.colorScheme
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .border(1.dp, colors.outline)
            .background(colors.surface)
            .clickable(role = Role.Button, onClick = onClick)
            .padding(8.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(10.dp),
    ) {
        OfflineLocalCoverThumbnail(
            file = summary.coverFile,
            fallbackTitle = summary.seriesTitle,
            darkMode = darkMode,
            coversReleased = coversReleased,
            reloadToken = summary.completedCount,
            modifier = Modifier.width(52.dp).height(74.dp),
        )
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(4.dp),
        ) {
            Text(
                text = summary.seriesTitle,
                style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.Bold),
                color = colors.onSurface,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            Text(
                text = ctrf(
                    "已离线 %1\$d / %2\$d 卷 · 已读 %3\$d 卷 · %4\$s",
                    summary.completedCount,
                    summary.totalCount,
                    summary.readCount,
                    formatByteSize(summary.totalBytes),
                ),
                style = MaterialTheme.typography.bodySmall,
                color = colors.onSurface,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
        EinkMonoButton(label = ctr("删除"), onClick = onDelete)
    }
}

@Composable
private fun OfflineBookRowCard(
    manifest: OfflineBookManifest,
    coverFile: File?,
    darkMode: Boolean,
    coversReleased: Boolean,
    onOpen: () -> Unit,
    onPause: () -> Unit,
    onResume: () -> Unit,
    onDelete: () -> Unit,
) {
    val colors = MaterialTheme.colorScheme
    val ready = manifest.status == OfflineDownloadStatus.COMPLETED
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .border(if (ready) 2.dp else 1.dp, colors.outline)
            .background(colors.surface)
            .clickable(enabled = ready, role = Role.Button, onClick = onOpen)
            .padding(8.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        OfflineLocalCoverThumbnail(
            file = coverFile,
            fallbackTitle = manifest.bookTitle,
            darkMode = darkMode,
            coversReleased = coversReleased,
            reloadToken = manifest.status.ordinal,
            modifier = Modifier.width(46.dp).height(66.dp),
        )
        Column(
            modifier = Modifier.weight(1f),
            verticalArrangement = Arrangement.spacedBy(3.dp),
        ) {
            val titlePrefix = if (manifest.mediaKind == OfflineMediaKind.EPUB_REFLOW) "[EPUB] " else ""
            Text(
                text = titlePrefix + manifest.bookTitle,
                style = MaterialTheme.typography.bodyMedium.copy(fontWeight = FontWeight.Bold),
                color = colors.onSurface,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            Text(
                text = formatOfflineManifestStatusLine(manifest),
                style = MaterialTheme.typography.bodySmall,
                color = colors.onSurface,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
        when (manifest.status) {
            OfflineDownloadStatus.COMPLETED -> {
                EinkMonoButton(label = ctr("阅读"), onClick = onOpen, filled = true)
            }
            OfflineDownloadStatus.DOWNLOADING, OfflineDownloadStatus.QUEUED -> {
                EinkMonoButton(label = ctr("暂停"), onClick = onPause)
            }
            OfflineDownloadStatus.PAUSED, OfflineDownloadStatus.FAILED -> {
                EinkMonoButton(label = ctr("继续"), onClick = onResume, filled = true)
            }
        }
        EinkMonoButton(label = ctr("删"), onClick = onDelete)
    }
}

@Composable
private fun OfflineLocalCoverThumbnail(
    file: File?,
    fallbackTitle: String,
    darkMode: Boolean,
    coversReleased: Boolean = false,
    reloadToken: Int = 0,
    modifier: Modifier = Modifier,
) {
    val colors = MaterialTheme.colorScheme
    // Pure path string key keeps Compose main thread free of stat/isFile I/O.
    val fileKey = file?.path
    var bitmap by remember(fileKey, darkMode) { mutableStateOf<Bitmap?>(null) }

    DisposableEffect(fileKey, darkMode) {
        onDispose {
            val old = bitmap
            bitmap = null
            if (old != null && !old.isRecycled) {
                old.recycle()
            }
        }
    }

    LaunchedEffect(fileKey, darkMode, coversReleased, reloadToken) {
        if (coversReleased || file == null) {
            val old = bitmap
            bitmap = null
            if (old != null && !old.isRecycled) {
                old.recycle()
            }
            return@LaunchedEffect
        }
        val bgColor = if (darkMode) android.graphics.Color.BLACK else android.graphics.Color.WHITE
        // AtomicReference + finally cleanup guarantees cancelled IO decodes never leak native bitmaps (§6.11).
        val pending = AtomicReference<Bitmap?>(null)
        try {
            withContext(Dispatchers.IO) {
                if (!file.isFile || file.length() <= 0L) return@withContext
                val bmp = runCatching {
                    EinkCoverLoader.decodeSampledRgb565(
                        bytes = file.readBytes(),
                        targetWidthPx = 128,
                        targetHeightPx = 184,
                        backgroundColor = bgColor,
                    )
                }.getOrNull()
                if (bmp != null) {
                    pending.getAndSet(bmp)?.let { stale -> if (!stale.isRecycled) stale.recycle() }
                }
            }
            val decoded = pending.getAndSet(null)
            val prev = bitmap
            bitmap = decoded
            if (prev != null && prev !== decoded && !prev.isRecycled) {
                prev.recycle()
            }
        } finally {
            pending.getAndSet(null)?.let { leaked -> if (!leaked.isRecycled) leaked.recycle() }
        }
    }

    Box(
        modifier = modifier
            .background(colors.surface)
            .border(1.dp, colors.outline),
        contentAlignment = Alignment.Center,
    ) {
        val active = bitmap
        if (active != null && !active.isRecycled) {
            Image(
                bitmap = active.asImageBitmap(),
                contentDescription = null,
                contentScale = ContentScale.Fit,
                filterQuality = FilterQuality.Medium,
                modifier = Modifier.fillMaxSize().padding(1.dp),
            )
        } else {
            Text(
                text = fallbackTitle.trim().take(2).ifBlank { ctr("无") },
                style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                color = colors.onSurface,
                maxLines = 1,
            )
        }
    }
}
