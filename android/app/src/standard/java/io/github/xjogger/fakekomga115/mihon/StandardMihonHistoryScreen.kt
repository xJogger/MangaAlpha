// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.aspectRatio
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.shell.ServerOrigin

internal data class HistoryScreenUiState(
    val loading: Boolean = false,
    val error: String? = null,
    val entries: List<MihonHistoryEntry> = emptyList(),
    val hasMore: Boolean = false,
)

/**
 * Native Reading History pushed screen (`2.1A`), accessible from Tab 1 Home top-right clock icon
 * and Tab 4 Settings. Groups items by `dayKey` with direct resume & delete-progress controls.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun StandardMihonHistoryScreen(
    origin: ServerOrigin?,
    userId: String,
    coverLoader: StandardMihonCoverLoader,
    uiState: HistoryScreenUiState,
    onBack: () -> Unit,
    onRefresh: () -> Unit,
    onLoadMore: () -> Unit,
    onResumeBook: (MihonBook) -> Unit,
    onOpenSeries: (String) -> Unit,
    onDeleteProgress: (MihonBook) -> Unit,
) {
    val grouped = remember(uiState.entries) {
        val map = LinkedHashMap<String, MutableList<MihonHistoryEntry>>()
        for (entry in uiState.entries) {
            val key = entry.dayKey.ifBlank { "—" }
            map.getOrPut(key) { mutableListOf() }.add(entry)
        }
        map.entries.toList()
    }

    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text(mtr(MihonText.HISTORY), fontWeight = FontWeight.Bold) },
                navigationIcon = {
                    IconButton(onClick = onBack) {
                        Icon(StandardMihonIcons.ArrowBack, contentDescription = mtr(MihonText.BACK))
                    }
                },
                actions = {
                    IconButton(onClick = onRefresh) {
                        Icon(StandardMihonIcons.Refresh, contentDescription = mtr(MihonText.REFRESH))
                    }
                },
                colors = TopAppBarDefaults.topAppBarColors(containerColor = MaterialTheme.colorScheme.surface),
            )
        },
    ) { padding ->
        when {
            uiState.loading && uiState.entries.isEmpty() -> {
                Box(modifier = Modifier.fillMaxSize().padding(padding), contentAlignment = Alignment.Center) {
                    CircularProgressIndicator()
                }
            }
            !uiState.error.isNullOrBlank() && uiState.entries.isEmpty() -> {
                Box(modifier = Modifier.fillMaxSize().padding(padding).padding(24.dp), contentAlignment = Alignment.Center) {
                    Column(horizontalAlignment = Alignment.CenterHorizontally, verticalArrangement = Arrangement.spacedBy(12.dp)) {
                        Text(uiState.error, color = MaterialTheme.colorScheme.error)
                        OutlinedButton(onClick = onRefresh) { Text(mtr(MihonText.RETRY)) }
                    }
                }
            }
            uiState.entries.isEmpty() -> {
                Box(modifier = Modifier.fillMaxSize().padding(padding), contentAlignment = Alignment.Center) {
                    Text(mtr(MihonText.EMPTY_STATE), color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            }
            else -> {
                LazyColumn(
                    modifier = Modifier.fillMaxSize().padding(padding),
                    contentPadding = PaddingValues(bottom = 24.dp),
                ) {
                    grouped.forEach { (dayKey, itemsForDay) ->
                        item(key = "day_$dayKey") {
                            Text(
                                text = dayKey,
                                style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.Bold),
                                color = MaterialTheme.colorScheme.primary,
                                modifier = Modifier.padding(horizontal = 16.dp, vertical = 10.dp),
                            )
                        }
                        items(itemsForDay, key = { "${it.groupKey}_${it.book.id}" }) { entry ->
                            val book = entry.book
                            Row(
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .clickable { onResumeBook(book) }
                                    .padding(horizontal = 16.dp, vertical = 8.dp),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(12.dp),
                            ) {
                                MihonCoverImage(
                                    loader = coverLoader,
                                    origin = origin,
                                    resource = if (book.seriesId.isNotBlank()) MihonCoverResource.SERIES else MihonCoverResource.BOOKS,
                                    itemId = book.seriesId.ifBlank { book.id },
                                    userId = userId,
                                    version = book.lastModified,
                                    contentDescription = entry.seriesTitle,
                                    modifier = Modifier
                                        .width(50.dp)
                                        .aspectRatio(2f / 3f)
                                        .clip(RoundedCornerShape(6.dp))
                                        .clickable {
                                            if (book.seriesId.isNotBlank()) onOpenSeries(book.seriesId)
                                            else onResumeBook(book)
                                        },
                                    targetWidthPx = 180,
                                    targetHeightPx = 270,
                                )
                                Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                                    Text(
                                        text = entry.seriesTitle.ifBlank { book.title },
                                        style = MaterialTheme.typography.bodyMedium.copy(fontWeight = FontWeight.SemiBold),
                                        maxLines = 1,
                                        overflow = TextOverflow.Ellipsis,
                                    )
                                    Text(
                                        text = book.title,
                                        style = MaterialTheme.typography.bodySmall,
                                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                                        maxLines = 1,
                                        overflow = TextOverflow.Ellipsis,
                                    )
                                    val status = when {
                                        book.readCompleted -> mtr(MihonText.COMPLETED)
                                        book.pagesCount > 0 -> mtrf(MihonText.PAGE_OF_TOTAL, book.readPage.coerceAtLeast(1), book.pagesCount)
                                        else -> mtrf(MihonText.PAGE_NUM, book.readPage.coerceAtLeast(1))
                                    }
                                    Text(
                                        text = status,
                                        style = MaterialTheme.typography.labelSmall,
                                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                                    )
                                }
                                IconButton(onClick = { onDeleteProgress(book) }) {
                                    Icon(StandardMihonIcons.Delete, contentDescription = mtr(MihonText.REMOVE_HISTORY))
                                }
                            }
                        }
                    }
                    if (uiState.hasMore) {
                        item(key = "load_more_hist") {
                            Box(modifier = Modifier.fillMaxWidth().padding(12.dp), contentAlignment = Alignment.Center) {
                                OutlinedButton(onClick = onLoadMore) { Text(mtr(MihonText.LOAD_MORE)) }
                            }
                        }
                    }
                }
            }
        }
    }
}
