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
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.shell.ServerOrigin

internal data class HomeScreenUiState(
    val loading: Boolean = false,
    val offlineError: String? = null,
    val continueReading: List<MihonBook> = emptyList(),
    val recentlyUpdated: List<MihonSeries> = emptyList(),
    val recentlyAdded: List<MihonSeries> = emptyList(),
)

/**
 * Tab 1: Home (`MA-P04`).
 * Keeps MangaAlpha's signature Continue Reading (tap cover -> reader, tap title -> series detail),
 * Recently Updated, Recently Added, top-right History clock (`2.1A`), and offline-banner shortcut.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun StandardMihonHomeScreen(
    serverTitle: String,
    origin: ServerOrigin?,
    userId: String,
    coverLoader: StandardMihonCoverLoader,
    uiState: HomeScreenUiState,
    offlineSeriesIds: Set<String>,
    availableUpdateVersion: String?,
    onOpenHistory: () -> Unit,
    onRefresh: () -> Unit,
    onOpenOfflineShelf: () -> Unit,
    onOpenUpdateSettings: () -> Unit,
    onDismissUpdateBanner: () -> Unit,
    onResumeBook: (MihonBook) -> Unit,
    onOpenSeries: (String) -> Unit,
) {
    Column(modifier = Modifier.fillMaxSize()) {
        TopAppBar(
            title = {
                Column {
                    Text(
                        text = mtr(MihonText.HOME),
                        style = MaterialTheme.typography.titleLarge.copy(fontWeight = FontWeight.Bold),
                    )
                    if (serverTitle.isNotBlank()) {
                        Text(
                            text = serverTitle,
                            style = MaterialTheme.typography.labelSmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                }
            },
            actions = {
                IconButton(onClick = onOpenHistory) {
                    Icon(StandardMihonIcons.History, contentDescription = mtr(MihonText.HISTORY))
                }
                IconButton(onClick = onRefresh) {
                    Icon(StandardMihonIcons.Refresh, contentDescription = mtr(MihonText.REFRESH))
                }
            },
            colors = TopAppBarDefaults.topAppBarColors(
                containerColor = MaterialTheme.colorScheme.surface,
            ),
        )

        LazyColumn(
            modifier = Modifier.fillMaxSize(),
            contentPadding = PaddingValues(bottom = 24.dp),
            verticalArrangement = Arrangement.spacedBy(18.dp),
        ) {
            if (!uiState.offlineError.isNullOrBlank()) {
                item(key = "offline_banner") {
                    OfflineUnreachableBanner(
                        detail = uiState.offlineError,
                        onOpenOfflineShelf = onOpenOfflineShelf,
                        onRetry = onRefresh,
                    )
                }
            }

            if (!availableUpdateVersion.isNullOrBlank()) {
                item(key = "update_banner") {
                    UpdateAvailableBanner(
                        version = availableUpdateVersion,
                        onOpenUpdateSettings = onOpenUpdateSettings,
                        onDismiss = onDismissUpdateBanner,
                    )
                }
            }

            if (uiState.loading && uiState.continueReading.isEmpty() && uiState.recentlyUpdated.isEmpty()) {
                item(key = "loading") {
                    Box(
                        modifier = Modifier.fillMaxWidth().padding(vertical = 48.dp),
                        contentAlignment = Alignment.Center,
                    ) {
                        CircularProgressIndicator()
                    }
                }
            }

            if (uiState.continueReading.isNotEmpty()) {
                item(key = "continue_reading") {
                    HomeSectionHeader(title = mtr(MihonText.CONTINUE_READING))
                    Spacer(Modifier.height(8.dp))
                    LazyRow(
                        contentPadding = PaddingValues(horizontal = 16.dp),
                        horizontalArrangement = Arrangement.spacedBy(12.dp),
                    ) {
                        items(uiState.continueReading, key = { it.id }) { book ->
                            ContinueReadingCard(
                                book = book,
                                origin = origin,
                                userId = userId,
                                coverLoader = coverLoader,
                                onTapCover = { onResumeBook(book) },
                                onTapTitle = {
                                    if (book.seriesId.isNotBlank()) onOpenSeries(book.seriesId)
                                    else onResumeBook(book)
                                },
                            )
                        }
                    }
                }
            }

            if (uiState.recentlyUpdated.isNotEmpty()) {
                item(key = "recently_updated") {
                    HomeSectionHeader(title = mtr(MihonText.RECENTLY_UPDATED))
                    Spacer(Modifier.height(8.dp))
                    LazyRow(
                        contentPadding = PaddingValues(horizontal = 16.dp),
                        horizontalArrangement = Arrangement.spacedBy(12.dp),
                    ) {
                        items(uiState.recentlyUpdated, key = { "upd_${it.id}" }) { series ->
                            HomeSeriesPosterCard(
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

            if (uiState.recentlyAdded.isNotEmpty()) {
                item(key = "recently_added") {
                    HomeSectionHeader(title = mtr(MihonText.RECENTLY_ADDED))
                    Spacer(Modifier.height(8.dp))
                    LazyRow(
                        contentPadding = PaddingValues(horizontal = 16.dp),
                        horizontalArrangement = Arrangement.spacedBy(12.dp),
                    ) {
                        items(uiState.recentlyAdded, key = { "add_${it.id}" }) { series ->
                            HomeSeriesPosterCard(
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

            if (!uiState.loading && uiState.offlineError.isNullOrBlank() &&
                uiState.continueReading.isEmpty() && uiState.recentlyUpdated.isEmpty() && uiState.recentlyAdded.isEmpty()
            ) {
                item(key = "empty") {
                    Box(
                        modifier = Modifier.fillMaxWidth().padding(vertical = 48.dp),
                        contentAlignment = Alignment.Center,
                    ) {
                        Text(
                            text = mtr(MihonText.EMPTY_STATE),
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                            style = MaterialTheme.typography.bodyLarge,
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun OfflineUnreachableBanner(
    detail: String,
    onOpenOfflineShelf: () -> Unit,
    onRetry: () -> Unit,
) {
    Card(
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.errorContainer),
        modifier = Modifier.fillMaxWidth().padding(horizontal = 16.dp),
    ) {
        Column(
            modifier = Modifier.fillMaxWidth().padding(14.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                Icon(
                    StandardMihonIcons.CloudOff,
                    contentDescription = null,
                    tint = MaterialTheme.colorScheme.onErrorContainer,
                )
                Column(modifier = Modifier.weight(1f)) {
                    Text(
                        text = mtr(MihonText.OFFLINE_UNREACHABLE),
                        style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.SemiBold),
                        color = MaterialTheme.colorScheme.onErrorContainer,
                    )
                    Text(
                        text = detail,
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onErrorContainer,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                Button(onClick = onOpenOfflineShelf) {
                    Text(mtr(MihonText.OPEN_OFFLINE_SHELF))
                }
                TextButton(onClick = onRetry) {
                    Text(mtr(MihonText.RETRY), color = MaterialTheme.colorScheme.onErrorContainer)
                }
            }
        }
    }
}

@Composable
private fun UpdateAvailableBanner(
    version: String,
    onOpenUpdateSettings: () -> Unit,
    onDismiss: () -> Unit,
) {
    Card(
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.primaryContainer),
        modifier = Modifier.fillMaxWidth().padding(horizontal = 16.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth().padding(horizontal = 14.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Text(
                text = mtrf(MihonText.FOUND_NEW_VERSION, version),
                style = MaterialTheme.typography.bodyMedium.copy(fontWeight = FontWeight.Medium),
                color = MaterialTheme.colorScheme.onPrimaryContainer,
                modifier = Modifier.weight(1f),
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            TextButton(onClick = onOpenUpdateSettings) {
                Text(mtr(MihonText.GO_UPDATE))
            }
            TextButton(onClick = onDismiss) {
                Text(mtr(MihonText.IGNORE))
            }
        }
    }
}

@Composable
private fun HomeSectionHeader(title: String) {
    Text(
        text = title,
        style = MaterialTheme.typography.titleMedium.copy(fontWeight = FontWeight.Bold),
        modifier = Modifier.padding(horizontal = 16.dp),
    )
}

@Composable
private fun ContinueReadingCard(
    book: MihonBook,
    origin: ServerOrigin?,
    userId: String,
    coverLoader: StandardMihonCoverLoader,
    onTapCover: () -> Unit,
    onTapTitle: () -> Unit,
) {
    val fraction = if (book.pagesCount > 0) {
        (book.readPage.toFloat() / book.pagesCount.toFloat()).coerceIn(0f, 1f)
    } else {
        0f
    }
    Column(modifier = Modifier.width(126.dp)) {
        Box(
            modifier = Modifier
                .fillMaxWidth()
                .aspectRatio(2f / 3f)
                .clip(RoundedCornerShape(10.dp))
                .clickable(onClick = onTapCover),
        ) {
            MihonCoverImage(
                loader = coverLoader,
                origin = origin,
                resource = if (book.seriesId.isNotBlank()) MihonCoverResource.SERIES else MihonCoverResource.BOOKS,
                itemId = book.seriesId.ifBlank { book.id },
                userId = userId,
                version = book.lastModified,
                contentDescription = book.seriesTitle.ifBlank { book.title },
                modifier = Modifier.fillMaxSize(),
            )
            Surface(
                color = MaterialTheme.colorScheme.primaryContainer.copy(alpha = 0.92f),
                shape = RoundedCornerShape(6.dp),
                modifier = Modifier.align(Alignment.TopEnd).padding(6.dp),
            ) {
                Icon(
                    StandardMihonIcons.Play,
                    contentDescription = mtr(MihonText.CONTINUE_READING),
                    tint = MaterialTheme.colorScheme.onPrimaryContainer,
                    modifier = Modifier.padding(4.dp).size(14.dp),
                )
            }
            if (book.pagesCount > 0) {
                LinearProgressIndicator(
                    progress = { fraction },
                    modifier = Modifier.align(Alignment.BottomCenter).fillMaxWidth().height(4.dp),
                )
            }
        }
        Spacer(Modifier.height(6.dp))
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .clip(RoundedCornerShape(6.dp))
                .clickable(onClick = onTapTitle)
                .padding(vertical = 2.dp),
        ) {
            Text(
                text = book.seriesTitle.ifBlank { book.title },
                style = MaterialTheme.typography.bodySmall.copy(fontWeight = FontWeight.SemiBold),
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            val progressText = if (book.pagesCount > 0) {
                mtrf(MihonText.PAGE_OF_TOTAL, book.readPage.coerceAtLeast(1), book.pagesCount)
            } else {
                book.title
            }
            Text(
                text = progressText,
                style = MaterialTheme.typography.labelSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}

@Composable
private fun HomeSeriesPosterCard(
    series: MihonSeries,
    origin: ServerOrigin?,
    userId: String,
    coverLoader: StandardMihonCoverLoader,
    isDownloaded: Boolean,
    onClick: () -> Unit,
) {
    Column(
        modifier = Modifier
            .width(120.dp)
            .clip(RoundedCornerShape(10.dp))
            .clickable(onClick = onClick),
    ) {
        Box(
            modifier = Modifier
                .fillMaxWidth()
                .aspectRatio(2f / 3f)
                .clip(RoundedCornerShape(10.dp)),
        ) {
            MihonCoverImage(
                loader = coverLoader,
                origin = origin,
                resource = MihonCoverResource.SERIES,
                itemId = series.id,
                userId = userId,
                version = series.lastModified,
                contentDescription = series.title,
                modifier = Modifier.fillMaxSize(),
            )
            val unread = series.effectiveUnreadCount
            if (unread > 0) {
                Box(
                    modifier = Modifier
                        .align(Alignment.TopStart)
                        .padding(6.dp)
                        .clip(RoundedCornerShape(6.dp))
                        .background(MaterialTheme.colorScheme.primary)
                        .padding(horizontal = 6.dp, vertical = 2.dp),
                ) {
                    Text(
                        text = unread.toString(),
                        style = MaterialTheme.typography.labelSmall.copy(fontWeight = FontWeight.Bold),
                        color = MaterialTheme.colorScheme.onPrimary,
                    )
                }
            }
            if (isDownloaded) {
                Box(
                    modifier = Modifier
                        .align(Alignment.TopEnd)
                        .padding(6.dp)
                        .clip(RoundedCornerShape(6.dp))
                        .background(MaterialTheme.colorScheme.tertiary)
                        .padding(3.dp),
                ) {
                    Icon(
                        StandardMihonIcons.DownloadDone,
                        contentDescription = mtr(MihonText.DOWNLOADS),
                        tint = MaterialTheme.colorScheme.onTertiary,
                        modifier = Modifier.size(13.dp),
                    )
                }
            }
        }
        Spacer(Modifier.height(6.dp))
        Text(
            text = series.title,
            style = MaterialTheme.typography.bodySmall.copy(fontWeight = FontWeight.Medium),
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )
    }
}
