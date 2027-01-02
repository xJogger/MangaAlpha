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
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.grid.GridCells
import androidx.compose.foundation.lazy.grid.GridItemSpan
import androidx.compose.foundation.lazy.grid.LazyVerticalGrid
import androidx.compose.foundation.lazy.grid.items
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material3.Badge
import androidx.compose.material3.BadgedBox
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.InputChip
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.shell.ServerOrigin

internal data class LibraryScreenUiState(
    val loading: Boolean = false,
    val loadingMore: Boolean = false,
    val error: String? = null,
    val items: List<MihonSeries> = emptyList(),
    val totalElements: Long = 0L,
    val hasMore: Boolean = false,
)

/**
 * Tab 2: Library (`MA-P04`).
 * Library capsule strip, search + clickable-author filter chip, adaptive 2:3 cover grid with
 * unread badge / in-memory offline badge / thin progress bar, and Mihon sort & tri-state filter drawer.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun StandardMihonLibraryScreen(
    origin: ServerOrigin?,
    userId: String,
    coverLoader: StandardMihonCoverLoader,
    libraries: List<MihonLibrary>,
    filterState: MihonLibraryFilterState,
    canViewNsfw: Boolean,
    gridDensity: MihonGridDensity,
    uiState: LibraryScreenUiState,
    offlineSeriesIds: Set<String>,
    genres: List<MihonTaxonomyStat>,
    tags: List<MihonTaxonomyStat>,
    onFilterChange: (MihonLibraryFilterState) -> Unit,
    onLoadMore: () -> Unit,
    onRefresh: () -> Unit,
    onOpenSeries: (String) -> Unit,
) {
    var searchInput by remember(filterState.search) { mutableStateOf(filterState.search) }
    var showFilterSheet by remember { mutableStateOf(false) }
    val widthDp = LocalConfiguration.current.screenWidthDp
    val columns = gridDensity.columnsForWidthDp(widthDp)
    val activeFilters = filterState.activeFilterCount(canViewNsfw)

    Column(modifier = Modifier.fillMaxSize()) {
        TopAppBar(
            title = {
                Text(
                    text = mtr(MihonText.LIBRARY),
                    style = MaterialTheme.typography.titleLarge.copy(fontWeight = FontWeight.Bold),
                )
            },
            actions = {
                IconButton(onClick = { showFilterSheet = true }) {
                    BadgedBox(
                        badge = {
                            if (activeFilters > 0) {
                                Badge { Text(activeFilters.toString()) }
                            }
                        },
                    ) {
                        Icon(StandardMihonIcons.Filter, contentDescription = mtr(MihonText.FILTER))
                    }
                }
                IconButton(onClick = onRefresh) {
                    Icon(StandardMihonIcons.Refresh, contentDescription = mtr(MihonText.REFRESH))
                }
            },
            colors = TopAppBarDefaults.topAppBarColors(
                containerColor = MaterialTheme.colorScheme.surface,
            ),
        )

        OutlinedTextField(
            value = searchInput,
            onValueChange = { searchInput = it },
            placeholder = { Text(mtr(MihonText.SEARCH_PLACEHOLDER), maxLines = 1, overflow = TextOverflow.Ellipsis) },
            leadingIcon = { Icon(StandardMihonIcons.Search, contentDescription = null) },
            trailingIcon = {
                if (searchInput.isNotEmpty() || filterState.search.isNotEmpty()) {
                    IconButton(onClick = {
                        searchInput = ""
                        onFilterChange(filterState.copy(search = ""))
                    }) {
                        Icon(StandardMihonIcons.Clear, contentDescription = mtr(MihonText.CLEAR))
                    }
                }
            },
            singleLine = true,
            keyboardOptions = KeyboardOptions(imeAction = ImeAction.Search),
            keyboardActions = KeyboardActions(onSearch = {
                onFilterChange(filterState.copy(search = searchInput.trim()))
            }),
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = 16.dp, vertical = 4.dp),
        )

        if (libraries.isNotEmpty()) {
            LazyRow(
                contentPadding = PaddingValues(horizontal = 16.dp, vertical = 6.dp),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                item(key = "lib_all") {
                    FilterChip(
                        selected = filterState.libraryId.isNullOrBlank(),
                        onClick = { onFilterChange(filterState.copy(libraryId = null)) },
                        label = { Text(mtr(MihonText.ALL)) },
                    )
                }
                items(libraries, key = { it.id }) { lib ->
                    FilterChip(
                        selected = filterState.libraryId == lib.id,
                        onClick = { onFilterChange(filterState.copy(libraryId = lib.id)) },
                        label = { Text(lib.name, maxLines = 1, overflow = TextOverflow.Ellipsis) },
                    )
                }
            }
        }

        if (filterState.authorFilter.isNotBlank()) {
            Row(modifier = Modifier.padding(horizontal = 16.dp, vertical = 2.dp)) {
                InputChip(
                    selected = true,
                    onClick = { onFilterChange(filterState.copy(authorFilter = "")) },
                    label = { Text(mtrf(MihonText.AUTHOR_CHIP, filterState.authorFilter)) },
                    trailingIcon = {
                        Icon(StandardMihonIcons.Close, contentDescription = mtr(MihonText.REMOVE), modifier = Modifier.size(16.dp))
                    },
                )
            }
        }

        when {
            uiState.loading && uiState.items.isEmpty() -> {
                Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                    CircularProgressIndicator()
                }
            }
            !uiState.error.isNullOrBlank() && uiState.items.isEmpty() -> {
                Box(modifier = Modifier.fillMaxSize().padding(24.dp), contentAlignment = Alignment.Center) {
                    Column(
                        horizontalAlignment = Alignment.CenterHorizontally,
                        verticalArrangement = Arrangement.spacedBy(12.dp),
                    ) {
                        Text(uiState.error, color = MaterialTheme.colorScheme.error)
                        OutlinedButton(onClick = onRefresh) { Text(mtr(MihonText.RETRY)) }
                    }
                }
            }
            uiState.items.isEmpty() -> {
                Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                    Text(mtr(MihonText.EMPTY_STATE), color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            }
            else -> {
                LazyVerticalGrid(
                    columns = GridCells.Fixed(columns),
                    modifier = Modifier.fillMaxSize(),
                    contentPadding = PaddingValues(horizontal = 12.dp, vertical = 8.dp),
                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                    verticalArrangement = Arrangement.spacedBy(12.dp),
                ) {
                    items(uiState.items, key = { it.id }) { series ->
                        LibrarySeriesGridCard(
                            series = series,
                            origin = origin,
                            userId = userId,
                            coverLoader = coverLoader,
                            isDownloaded = series.id in offlineSeriesIds,
                            onClick = { onOpenSeries(series.id) },
                        )
                    }
                    if (uiState.hasMore) {
                        item(key = "load_more", span = { GridItemSpan(maxLineSpan) }) {
                            LaunchedEffect(uiState.items.size) {
                                if (!uiState.loadingMore) onLoadMore()
                            }
                            Box(
                                modifier = Modifier.fillMaxWidth().padding(vertical = 12.dp),
                                contentAlignment = Alignment.Center,
                            ) {
                                if (uiState.loadingMore) {
                                    CircularProgressIndicator(modifier = Modifier.size(24.dp), strokeWidth = 2.dp)
                                } else {
                                    OutlinedButton(onClick = onLoadMore) { Text(mtr(MihonText.LOAD_MORE)) }
                                }
                            }
                        }
                    }
                }
            }
        }
    }

    if (showFilterSheet) {
        StandardMihonFilterSheet(
            initialFilter = filterState,
            canViewNsfw = canViewNsfw,
            genres = genres,
            tags = tags,
            onApply = { next ->
                showFilterSheet = false
                onFilterChange(next.sanitizedForPermission(canViewNsfw))
            },
            onDismiss = { showFilterSheet = false },
        )
    }
}

@Composable
internal fun LibrarySeriesGridCard(
    series: MihonSeries,
    origin: ServerOrigin?,
    userId: String,
    coverLoader: StandardMihonCoverLoader,
    isDownloaded: Boolean,
    onClick: () -> Unit,
) {
    val progress = if (series.booksCount > 0) {
        (series.booksReadCount.toFloat() / series.booksCount.toFloat()).coerceIn(0f, 1f)
    } else {
        0f
    }
    Column(
        modifier = Modifier
            .fillMaxWidth()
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
                        .padding(5.dp)
                        .clip(RoundedCornerShape(5.dp))
                        .background(MaterialTheme.colorScheme.primary)
                        .padding(horizontal = 5.dp, vertical = 2.dp),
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
                        .padding(5.dp)
                        .clip(RoundedCornerShape(5.dp))
                        .background(MaterialTheme.colorScheme.tertiary)
                        .padding(3.dp),
                ) {
                    Icon(
                        StandardMihonIcons.DownloadDone,
                        contentDescription = mtr(MihonText.DOWNLOADS),
                        tint = MaterialTheme.colorScheme.onTertiary,
                        modifier = Modifier.size(12.dp),
                    )
                }
            }
            if (progress > 0f) {
                LinearProgressIndicator(
                    progress = { progress },
                    modifier = Modifier
                        .align(Alignment.BottomCenter)
                        .fillMaxWidth()
                        .height(3.dp),
                )
            }
        }
        Spacer(Modifier.height(5.dp))
        Text(
            text = series.title,
            style = MaterialTheme.typography.bodySmall.copy(fontWeight = FontWeight.Medium),
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.padding(horizontal = 2.dp),
        )
    }
}
