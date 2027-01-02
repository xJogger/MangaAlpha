// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.aspectRatio
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.grid.GridCells
import androidx.compose.foundation.lazy.grid.GridItemSpan
import androidx.compose.foundation.lazy.grid.LazyVerticalGrid
import androidx.compose.foundation.lazy.grid.items
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.PrimaryScrollableTabRow
import androidx.compose.material3.Tab
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.offline.OfflineBookManifest
import io.github.xjogger.fakekomga115.offline.OfflineDownloadStatus
import io.github.xjogger.fakekomga115.offline.OfflineQueueSnapshot
import io.github.xjogger.fakekomga115.offline.OfflineSeriesSummary
import io.github.xjogger.fakekomga115.offline.OfflineStorageStats
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import java.io.File
import java.util.Locale

internal data class FavoritesScreenUiState(
    val loadingCollections: Boolean = false,
    val collections: List<MihonCollection> = emptyList(),
    val activeCollection: MihonCollection? = null,
    val collectionSeries: List<MihonSeries> = emptyList(),
    val loadingReadLists: Boolean = false,
    val readLists: List<MihonReadList> = emptyList(),
    val activeReadList: MihonReadList? = null,
    val readListBooks: List<MihonBook> = emptyList(),
    val loadingPageFavorites: Boolean = false,
    val pageFavorites: List<MihonPageFavorite> = emptyList(),
    val pageFavoritesHasMore: Boolean = false,
    val error: String? = null,
)

/**
 * Tab 3: Favorites (`2.1A`).
 * Strictly locks 4 top sub-tabs: Collections | Read Lists | Page Favorites | Downloaded (Offline).
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun StandardMihonFavoritesScreen(
    selectedSubTab: MihonFavoritesSubTab,
    onSelectSubTab: (MihonFavoritesSubTab) -> Unit,
    origin: ServerOrigin?,
    userId: String,
    coverLoader: StandardMihonCoverLoader,
    uiState: FavoritesScreenUiState,
    offlineSeriesSummaries: List<OfflineSeriesSummary>,
    offlineQueue: OfflineQueueSnapshot,
    offlineStats: OfflineStorageStats,
    offlineSeriesIds: Set<String>,
    coverFileResolver: (bookId: String, coverFile: String) -> File?,
    savingPageFavImage: Boolean,
    onRefresh: () -> Unit,
    onOpenCollection: (MihonCollection) -> Unit,
    onCloseCollection: () -> Unit,
    onOpenReadList: (MihonReadList) -> Unit,
    onCloseReadList: () -> Unit,
    onOpenSeries: (String) -> Unit,
    onOpenOnlineBook: (MihonBook) -> Unit,
    onLoadMorePageFavorites: () -> Unit,
    onJumpPageFavorite: (MihonPageFavorite) -> Unit,
    onSavePageFavoriteOriginal: (MihonPageFavorite) -> Unit,
    onDeletePageFavorite: (MihonPageFavorite) -> Unit,
    onOpenOfflineBook: (OfflineBookManifest) -> Unit,
    onPauseOfflineBook: (OfflineBookManifest) -> Unit,
    onResumeOfflineBook: (OfflineBookManifest) -> Unit,
    onDeleteOfflineBook: (OfflineBookManifest) -> Unit,
    onDeleteOfflineSeries: (OfflineSeriesSummary) -> Unit,
    onPauseAllOffline: () -> Unit,
    onResumeAllOffline: () -> Unit,
    onClearReadOffline: () -> Unit,
) {
    var lightboxItem by remember { mutableStateOf<MihonPageFavorite?>(null) }

    Column(modifier = Modifier.fillMaxSize()) {
        TopAppBar(
            title = {
                Text(
                    text = mtr(MihonText.FAVORITES),
                    style = MaterialTheme.typography.titleLarge.copy(fontWeight = FontWeight.Bold),
                )
            },
            actions = {
                IconButton(onClick = onRefresh) {
                    Icon(StandardMihonIcons.Refresh, contentDescription = mtr(MihonText.REFRESH))
                }
            },
            colors = TopAppBarDefaults.topAppBarColors(containerColor = MaterialTheme.colorScheme.surface),
        )

        PrimaryScrollableTabRow(
            selectedTabIndex = selectedSubTab.ordinal,
            edgePadding = 12.dp,
        ) {
            MihonFavoritesSubTab.entries.forEach { tab ->
                Tab(
                    selected = selectedSubTab == tab,
                    onClick = { onSelectSubTab(tab) },
                    text = {
                        Text(
                            text = mtr(tab.labelKey),
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    },
                )
            }
        }

        when (selectedSubTab) {
            MihonFavoritesSubTab.COLLECTIONS -> CollectionsSubTab(
                origin = origin,
                userId = userId,
                coverLoader = coverLoader,
                uiState = uiState,
                offlineSeriesIds = offlineSeriesIds,
                onOpenCollection = onOpenCollection,
                onCloseCollection = onCloseCollection,
                onOpenSeries = onOpenSeries,
            )
            MihonFavoritesSubTab.READLISTS -> ReadListsSubTab(
                origin = origin,
                userId = userId,
                coverLoader = coverLoader,
                uiState = uiState,
                onOpenReadList = onOpenReadList,
                onCloseReadList = onCloseReadList,
                onOpenBook = onOpenOnlineBook,
            )
            MihonFavoritesSubTab.PAGE_FAVORITES -> PageFavoritesSubTab(
                origin = origin,
                userId = userId,
                coverLoader = coverLoader,
                uiState = uiState,
                onLoadMore = onLoadMorePageFavorites,
                onOpenLightbox = { lightboxItem = it },
            )
            MihonFavoritesSubTab.DOWNLOADS -> OfflineDownloadsSubTab(
                coverLoader = coverLoader,
                summaries = offlineSeriesSummaries,
                queue = offlineQueue,
                stats = offlineStats,
                coverFileResolver = coverFileResolver,
                onOpenBook = onOpenOfflineBook,
                onPauseBook = onPauseOfflineBook,
                onResumeBook = onResumeOfflineBook,
                onDeleteBook = onDeleteOfflineBook,
                onDeleteSeries = onDeleteOfflineSeries,
                onPauseAll = onPauseAllOffline,
                onResumeAll = onResumeAllOffline,
                onClearRead = onClearReadOffline,
            )
        }
    }

    lightboxItem?.let { current ->
        StandardMihonPageFavLightbox(
            item = current,
            origin = origin,
            userId = userId,
            coverLoader = coverLoader,
            savingImage = savingPageFavImage,
            onJumpToBookPage = {
                lightboxItem = null
                onJumpPageFavorite(it)
            },
            onSaveOriginal = onSavePageFavoriteOriginal,
            onRemoveFavorite = {
                lightboxItem = null
                onDeletePageFavorite(it)
            },
            onDismiss = { lightboxItem = null },
        )
    }
}

@Composable
private fun CollectionsSubTab(
    origin: ServerOrigin?,
    userId: String,
    coverLoader: StandardMihonCoverLoader,
    uiState: FavoritesScreenUiState,
    offlineSeriesIds: Set<String>,
    onOpenCollection: (MihonCollection) -> Unit,
    onCloseCollection: () -> Unit,
    onOpenSeries: (String) -> Unit,
) {
    val active = uiState.activeCollection
    if (active != null) {
        Column(modifier = Modifier.fillMaxSize()) {
            Row(
                modifier = Modifier.fillMaxWidth().padding(horizontal = 8.dp, vertical = 4.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                IconButton(onClick = onCloseCollection) {
                    Icon(StandardMihonIcons.ArrowBack, contentDescription = mtr(MihonText.BACK))
                }
                Text(
                    text = active.name,
                    style = MaterialTheme.typography.titleMedium.copy(fontWeight = FontWeight.SemiBold),
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            if (uiState.loadingCollections && uiState.collectionSeries.isEmpty()) {
                Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                    CircularProgressIndicator()
                }
            } else {
                LazyVerticalGrid(
                    columns = GridCells.Fixed(if (LocalConfiguration.current.screenWidthDp >= 600) 5 else 3),
                    contentPadding = PaddingValues(12.dp),
                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                    verticalArrangement = Arrangement.spacedBy(12.dp),
                ) {
                    items(uiState.collectionSeries, key = { it.id }) { series ->
                        LibrarySeriesGridCard(
                            series = series,
                            origin = origin,
                            userId = userId,
                            coverLoader = coverLoader,
                            isDownloaded = series.id in offlineSeriesIds,
                            onClick = { onOpenSeries(series.id) },
                        )
                    }
                }
            }
        }
        return
    }

    when {
        uiState.loadingCollections && uiState.collections.isEmpty() -> {
            Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) { CircularProgressIndicator() }
        }
        uiState.collections.isEmpty() -> {
            Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                Text(mtr(MihonText.EMPTY_STATE), color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        }
        else -> {
            LazyColumn(
                contentPadding = PaddingValues(16.dp),
                verticalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                items(uiState.collections, key = { it.id }) { col ->
                    Card(
                        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainerLow),
                        modifier = Modifier.fillMaxWidth().clickable { onOpenCollection(col) },
                    ) {
                        Row(
                            modifier = Modifier.fillMaxWidth().padding(12.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(12.dp),
                        ) {
                            MihonCoverImage(
                                loader = coverLoader,
                                origin = origin,
                                resource = MihonCoverResource.COLLECTIONS,
                                itemId = col.id,
                                userId = userId,
                                version = col.lastModified,
                                contentDescription = col.name,
                                modifier = Modifier.width(52.dp).aspectRatio(2f / 3f).clip(RoundedCornerShape(6.dp)),
                                targetWidthPx = 180,
                                targetHeightPx = 270,
                            )
                            Column(modifier = Modifier.weight(1f)) {
                                Text(col.name, style = MaterialTheme.typography.titleMedium, maxLines = 1, overflow = TextOverflow.Ellipsis)
                                Text(
                                    text = "${col.seriesIds.size} ${mtr(MihonText.SERIES_COUNT_UNIT)}",
                                    style = MaterialTheme.typography.bodySmall,
                                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                                )
                            }
                            Icon(StandardMihonIcons.ChevronRight, contentDescription = null)
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun ReadListsSubTab(
    origin: ServerOrigin?,
    userId: String,
    coverLoader: StandardMihonCoverLoader,
    uiState: FavoritesScreenUiState,
    onOpenReadList: (MihonReadList) -> Unit,
    onCloseReadList: () -> Unit,
    onOpenBook: (MihonBook) -> Unit,
) {
    val active = uiState.activeReadList
    if (active != null) {
        Column(modifier = Modifier.fillMaxSize()) {
            Row(
                modifier = Modifier.fillMaxWidth().padding(horizontal = 8.dp, vertical = 4.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                IconButton(onClick = onCloseReadList) {
                    Icon(StandardMihonIcons.ArrowBack, contentDescription = mtr(MihonText.BACK))
                }
                Text(
                    text = active.name,
                    style = MaterialTheme.typography.titleMedium.copy(fontWeight = FontWeight.SemiBold),
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            LazyColumn(
                contentPadding = PaddingValues(16.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                items(uiState.readListBooks, key = { it.id }) { book ->
                    Card(
                        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainerLow),
                        modifier = Modifier.fillMaxWidth().clickable { onOpenBook(book) },
                    ) {
                        Row(
                            modifier = Modifier.fillMaxWidth().padding(12.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(12.dp),
                        ) {
                            MihonCoverImage(
                                loader = coverLoader,
                                origin = origin,
                                resource = MihonCoverResource.BOOKS,
                                itemId = book.id,
                                userId = userId,
                                version = book.lastModified,
                                contentDescription = book.title,
                                modifier = Modifier.width(44.dp).aspectRatio(2f / 3f).clip(RoundedCornerShape(6.dp)),
                                targetWidthPx = 160,
                                targetHeightPx = 240,
                            )
                            Column(modifier = Modifier.weight(1f)) {
                                Text(book.title, style = MaterialTheme.typography.bodyMedium.copy(fontWeight = FontWeight.Medium), maxLines = 1, overflow = TextOverflow.Ellipsis)
                                if (book.seriesTitle.isNotBlank()) {
                                    Text(book.seriesTitle, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                                }
                            }
                            Icon(StandardMihonIcons.Play, contentDescription = mtr(MihonText.READ_ACTION), tint = MaterialTheme.colorScheme.primary)
                        }
                    }
                }
            }
        }
        return
    }

    when {
        uiState.loadingReadLists && uiState.readLists.isEmpty() -> {
            Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) { CircularProgressIndicator() }
        }
        uiState.readLists.isEmpty() -> {
            Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                Text(mtr(MihonText.EMPTY_STATE), color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        }
        else -> {
            LazyColumn(
                contentPadding = PaddingValues(16.dp),
                verticalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                items(uiState.readLists, key = { it.id }) { rl ->
                    Card(
                        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainerLow),
                        modifier = Modifier.fillMaxWidth().clickable { onOpenReadList(rl) },
                    ) {
                        Row(
                            modifier = Modifier.fillMaxWidth().padding(14.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(12.dp),
                        ) {
                            Column(modifier = Modifier.weight(1f)) {
                                Text(rl.name, style = MaterialTheme.typography.titleMedium, maxLines = 1, overflow = TextOverflow.Ellipsis)
                                Text(
                                    text = mtrf(MihonText.TOTAL_VOLUMES, rl.bookIds.size),
                                    style = MaterialTheme.typography.bodySmall,
                                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                                )
                            }
                            Icon(StandardMihonIcons.ChevronRight, contentDescription = null)
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun PageFavoritesSubTab(
    origin: ServerOrigin?,
    userId: String,
    coverLoader: StandardMihonCoverLoader,
    uiState: FavoritesScreenUiState,
    onLoadMore: () -> Unit,
    onOpenLightbox: (MihonPageFavorite) -> Unit,
) {
    val cols = if (LocalConfiguration.current.screenWidthDp >= 600) 3 else 2
    when {
        uiState.loadingPageFavorites && uiState.pageFavorites.isEmpty() -> {
            Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) { CircularProgressIndicator() }
        }
        uiState.pageFavorites.isEmpty() -> {
            Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                Text(mtr(MihonText.EMPTY_STATE), color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        }
        else -> {
            LazyVerticalGrid(
                columns = GridCells.Fixed(cols),
                contentPadding = PaddingValues(12.dp),
                horizontalArrangement = Arrangement.spacedBy(10.dp),
                verticalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                items(uiState.pageFavorites, key = { it.id }) { fav ->
                    val ratio = if (fav.width > 0 && fav.height > 0) {
                        (fav.width.toFloat() / fav.height.toFloat()).coerceIn(0.55f, 1.4f)
                    } else {
                        0.72f
                    }
                    Card(
                        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainerLow),
                        modifier = Modifier.fillMaxWidth().clickable { onOpenLightbox(fav) },
                    ) {
                        Column {
                            Box(modifier = Modifier.fillMaxWidth().aspectRatio(ratio)) {
                                MihonSameOriginImage(
                                    loader = coverLoader,
                                    origin = origin,
                                    relativePath = fav.thumbnailUrl,
                                    userId = userId,
                                    contentDescription = fav.bookTitle,
                                    modifier = Modifier.fillMaxSize(),
                                )
                                Box(
                                    modifier = Modifier
                                        .align(Alignment.BottomEnd)
                                        .padding(6.dp)
                                        .clip(RoundedCornerShape(6.dp))
                                        .background(MaterialTheme.colorScheme.scrim.copy(alpha = 0.72f))
                                        .padding(horizontal = 6.dp, vertical = 2.dp),
                                ) {
                                    Text(
                                        text = "P.${fav.pageNumber}",
                                        style = MaterialTheme.typography.labelSmall,
                                        color = MaterialTheme.colorScheme.surface,
                                    )
                                }
                            }
                            Column(modifier = Modifier.padding(horizontal = 8.dp, vertical = 6.dp)) {
                                Text(
                                    text = fav.seriesTitle.ifBlank { fav.bookTitle },
                                    style = MaterialTheme.typography.bodySmall.copy(fontWeight = FontWeight.SemiBold),
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis,
                                )
                                Text(
                                    text = fav.bookTitle,
                                    style = MaterialTheme.typography.labelSmall,
                                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis,
                                )
                            }
                        }
                    }
                }
                if (uiState.pageFavoritesHasMore) {
                    item(key = "load_more_pf", span = { GridItemSpan(maxLineSpan) }) {
                        Box(modifier = Modifier.fillMaxWidth().padding(12.dp), contentAlignment = Alignment.Center) {
                            OutlinedButton(onClick = onLoadMore) { Text(mtr(MihonText.LOAD_MORE)) }
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun OfflineDownloadsSubTab(
    coverLoader: StandardMihonCoverLoader,
    summaries: List<OfflineSeriesSummary>,
    queue: OfflineQueueSnapshot,
    stats: OfflineStorageStats,
    coverFileResolver: (String, String) -> File?,
    onOpenBook: (OfflineBookManifest) -> Unit,
    onPauseBook: (OfflineBookManifest) -> Unit,
    onResumeBook: (OfflineBookManifest) -> Unit,
    onDeleteBook: (OfflineBookManifest) -> Unit,
    onDeleteSeries: (OfflineSeriesSummary) -> Unit,
    onPauseAll: () -> Unit,
    onResumeAll: () -> Unit,
    onClearRead: () -> Unit,
) {
    val activeBooks = queue.books.filter { it.status != OfflineDownloadStatus.COMPLETED }
    var expandedSeriesId by remember { mutableStateOf<String?>(null) }

    LazyColumn(
        modifier = Modifier.fillMaxSize(),
        contentPadding = PaddingValues(16.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        item(key = "offline_stats") {
            Card(
                colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainerLow),
                modifier = Modifier.fillMaxWidth(),
            ) {
                Column(
                    modifier = Modifier.fillMaxWidth().padding(14.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Text(
                        text = "${stats.completedBookCount}/${stats.bookCount} · ${formatMihonBytes(stats.totalBytes)}",
                        style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.SemiBold),
                    )
                    Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        if (queue.downloadingCount + queue.queuedCount > 0) {
                            OutlinedButton(onClick = onPauseAll) { Text(mtr(MihonText.PAUSE_ALL)) }
                        }
                        if (queue.pausedCount + queue.failedCount > 0) {
                            OutlinedButton(onClick = onResumeAll) { Text(mtr(MihonText.RESUME_ALL)) }
                        }
                        if (stats.completedBookCount > 0) {
                            TextButton(onClick = onClearRead) { Text(mtr(MihonText.CLEAR_READ_OFFLINE)) }
                        }
                    }
                }
            }
        }

        if (activeBooks.isNotEmpty()) {
            item(key = "active_header") {
                Text(
                    text = mtr(MihonText.DOWNLOAD_QUEUE),
                    style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.Bold),
                )
            }
            items(activeBooks, key = { "q_${it.bookId}" }) { item ->
                OfflineQueueBookRow(
                    manifest = item,
                    onPause = { onPauseBook(item) },
                    onResume = { onResumeBook(item) },
                    onDelete = { onDeleteBook(item) },
                )
            }
        }

        if (summaries.isEmpty()) {
            item(key = "empty_offline") {
                Box(modifier = Modifier.fillMaxWidth().padding(vertical = 48.dp), contentAlignment = Alignment.Center) {
                    Text(mtr(MihonText.NO_OFFLINE_DOWNLOADS), color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            }
        } else {
            items(summaries, key = { "s_${it.seriesId}" }) { series ->
                val expanded = expandedSeriesId == series.seriesId
                Card(
                    colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainerLow),
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    Column(modifier = Modifier.fillMaxWidth()) {
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clickable { expandedSeriesId = if (expanded) null else series.seriesId }
                                .padding(12.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(12.dp),
                        ) {
                            MihonLocalCoverImage(
                                loader = coverLoader,
                                file = series.coverFile ?: series.books.firstOrNull()?.let { coverFileResolver(it.bookId, it.coverFile) },
                                contentDescription = series.seriesTitle,
                                modifier = Modifier.width(48.dp).aspectRatio(2f / 3f).clip(RoundedCornerShape(6.dp)),
                            )
                            Column(modifier = Modifier.weight(1f)) {
                                Text(
                                    text = series.seriesTitle,
                                    style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.SemiBold),
                                    maxLines = 2,
                                    overflow = TextOverflow.Ellipsis,
                                )
                                Text(
                                    text = "${series.completedCount}/${series.totalCount} · ${formatMihonBytes(series.totalBytes)}",
                                    style = MaterialTheme.typography.bodySmall,
                                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                                )
                            }
                            IconButton(onClick = { onDeleteSeries(series) }) {
                                Icon(StandardMihonIcons.Delete, contentDescription = mtr(MihonText.DELETE))
                            }
                        }
                        if (expanded) {
                            HorizontalDivider()
                            series.books.forEach { book ->
                                Row(
                                    modifier = Modifier
                                        .fillMaxWidth()
                                        .clickable(enabled = book.status == OfflineDownloadStatus.COMPLETED) {
                                            onOpenBook(book)
                                        }
                                        .padding(horizontal = 14.dp, vertical = 10.dp),
                                    verticalAlignment = Alignment.CenterVertically,
                                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                                ) {
                                    Column(modifier = Modifier.weight(1f)) {
                                        Text(book.bookTitle, style = MaterialTheme.typography.bodyMedium, maxLines = 1, overflow = TextOverflow.Ellipsis)
                                        val detail = when {
                                            book.status == OfflineDownloadStatus.COMPLETED && book.readCompleted -> mtr(MihonText.COMPLETED)
                                            book.status == OfflineDownloadStatus.COMPLETED && book.lastReadPage > 0 ->
                                                mtrf(MihonText.PAGE_OF_TOTAL, book.lastReadPage, book.totalPages.coerceAtLeast(1))
                                            book.status == OfflineDownloadStatus.COMPLETED -> formatMihonBytes(book.bytesOnDisk)
                                            else -> "${book.downloadedPages}/${book.totalPages}"
                                        }
                                        Text(detail, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                                    }
                                    if (book.status == OfflineDownloadStatus.COMPLETED) {
                                        IconButton(onClick = { onOpenBook(book) }) {
                                            Icon(StandardMihonIcons.Play, contentDescription = mtr(MihonText.READ_ACTION), tint = MaterialTheme.colorScheme.primary)
                                        }
                                    }
                                    IconButton(onClick = { onDeleteBook(book) }) {
                                        Icon(StandardMihonIcons.Delete, contentDescription = mtr(MihonText.DELETE))
                                    }
                                }
                            }
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun OfflineQueueBookRow(
    manifest: OfflineBookManifest,
    onPause: () -> Unit,
    onResume: () -> Unit,
    onDelete: () -> Unit,
) {
    val fraction = if (manifest.totalPages > 0) {
        (manifest.downloadedPages.toFloat() / manifest.totalPages.toFloat()).coerceIn(0f, 1f)
    } else {
        0f
    }
    Card(
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(modifier = Modifier.fillMaxWidth().padding(12.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Column(modifier = Modifier.weight(1f)) {
                    Text(manifest.bookTitle, style = MaterialTheme.typography.bodyMedium.copy(fontWeight = FontWeight.Medium), maxLines = 1, overflow = TextOverflow.Ellipsis)
                    Text(
                        text = "${manifest.seriesTitle} · ${manifest.status.name} (${manifest.downloadedPages}/${manifest.totalPages})",
                        style = MaterialTheme.typography.labelSmall,
                        color = if (manifest.status == OfflineDownloadStatus.FAILED) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurfaceVariant,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                if (manifest.status.isActiveOrPending) {
                    IconButton(onClick = onPause) { Icon(StandardMihonIcons.Pause, contentDescription = mtr(MihonText.PAUSE)) }
                } else {
                    IconButton(onClick = onResume) { Icon(StandardMihonIcons.Play, contentDescription = mtr(MihonText.RESUME)) }
                }
                IconButton(onClick = onDelete) { Icon(StandardMihonIcons.Delete, contentDescription = mtr(MihonText.CANCEL)) }
            }
            LinearProgressIndicator(progress = { fraction }, modifier = Modifier.fillMaxWidth().height(4.dp))
        }
    }
}

internal fun formatMihonBytes(bytes: Long): String {
    if (bytes <= 0L) return "0 B"
    val kib = 1024.0
    val mib = kib * 1024.0
    val gib = mib * 1024.0
    return when {
        bytes >= gib -> String.format(Locale.US, "%.2f GB", bytes / gib)
        bytes >= mib -> String.format(Locale.US, "%.1f MB", bytes / mib)
        bytes >= kib -> String.format(Locale.US, "%.0f KB", bytes / kib)
        else -> "$bytes B"
    }
}
