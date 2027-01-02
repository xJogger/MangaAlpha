// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.aspectRatio
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.AssistChip
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.Checkbox
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.ExtendedFloatingActionButton
import androidx.compose.material3.FilterChip
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.offline.OfflineBookManifest
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import java.util.Locale

internal data class SeriesDetailUiState(
    val loading: Boolean = false,
    val error: String? = null,
    val detail: MihonSeriesDetail? = null,
    val booksTotal: Long = 0L,
    val hasMoreBooks: Boolean = false,
    val loadingMoreBooks: Boolean = false,
    val singlePackChapters: List<MihonBook> = emptyList(),
    val loadingSinglePack: Boolean = false,
    val parsingBookIds: Set<String> = emptySet(),
    val activePackBook: MihonBook? = null,
    val activePackChapters: List<MihonBook> = emptyList(),
    val loadingPackDrawer: Boolean = false,
    val packDrawerError: String? = null,
)

/**
 * Mihon-inspired native Series Detail screen (`MA-P04` + `#25 4.1A` + `#33 3.2A`).
 */
@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
internal fun StandardMihonSeriesDetailScreen(
    origin: ServerOrigin?,
    userId: String,
    coverLoader: StandardMihonCoverLoader,
    uiState: SeriesDetailUiState,
    offlineStatusMap: Map<String, OfflineBookManifest>,
    collections: List<MihonCollection>,
    onBack: () -> Unit,
    onRefresh: () -> Unit,
    onLoadMoreBooks: () -> Unit,
    onAuthorClick: (String) -> Unit,
    onGenreClick: (String) -> Unit,
    onTagClick: (String) -> Unit,
    onOpenBook: (MihonBook, Int) -> Unit,
    onOpenVirtualPackDrawer: (MihonBook) -> Unit,
    onCloseVirtualPackDrawer: () -> Unit,
    onParseBookVirtualChapters: (MihonBook) -> Unit,
    onBookDownloadAction: (MihonBook, OfflineBookManifest?) -> Unit,
    onOpenBatchDownload: (List<MihonBook>?) -> Unit,
    onToggleSeriesRead: (Boolean) -> Unit,
    onUpdateCollections: (selectedIds: Set<String>, newCollectionName: String?) -> Unit,
) {
    val detail = uiState.detail
    var summaryExpanded by remember(detail?.series?.id) { mutableStateOf(false) }
    var showCollectionDialog by remember { mutableStateOf(false) }
    var singlePackSliceIdx by remember(detail?.series?.id, uiState.singlePackChapters.size) { mutableIntStateOf(0) }

    val layout = remember(detail?.books, detail?.booksTotal) {
        detail?.let { VirtualPackLayoutHelper.classifySeriesDetailLayout(it.books, it.booksTotal) }
    }
    val resumeTarget = remember(detail, uiState.singlePackChapters) {
        detail?.let { VirtualPackLayoutHelper.resolveSeriesResumeTarget(it, uiState.singlePackChapters) }
    }

    Scaffold(
        topBar = {
            TopAppBar(
                title = {
                    Text(
                        text = detail?.series?.title.orEmpty(),
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                },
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
        floatingActionButton = {
            if (resumeTarget != null) {
                ExtendedFloatingActionButton(
                    onClick = { onOpenBook(resumeTarget.first, resumeTarget.second) },
                    icon = { Icon(StandardMihonIcons.Play, contentDescription = null) },
                    text = { Text(mtr(MihonText.CONTINUE_READING)) },
                )
            }
        },
    ) { padding ->
        when {
            uiState.loading && detail == null -> {
                Box(modifier = Modifier.fillMaxSize().padding(padding), contentAlignment = Alignment.Center) {
                    CircularProgressIndicator()
                }
            }
            !uiState.error.isNullOrBlank() && detail == null -> {
                Box(modifier = Modifier.fillMaxSize().padding(padding).padding(24.dp), contentAlignment = Alignment.Center) {
                    Column(horizontalAlignment = Alignment.CenterHorizontally, verticalArrangement = Arrangement.spacedBy(12.dp)) {
                        Text(uiState.error, color = MaterialTheme.colorScheme.error)
                        OutlinedButton(onClick = onRefresh) { Text(mtr(MihonText.RETRY)) }
                    }
                }
            }
            detail != null -> {
                val series = detail.series
                val allRead = series.booksCount > 0 && series.booksReadCount >= series.booksCount
                val singlePackSlices = remember(uiState.singlePackChapters.size) {
                    VirtualPackLayoutHelper.buildChapterRangeSlices(uiState.singlePackChapters.size)
                }

                LazyColumn(
                    modifier = Modifier.fillMaxSize().padding(padding),
                    contentPadding = PaddingValues(bottom = 88.dp),
                ) {
                    item(key = "header") {
                        SeriesHeaderBlock(
                            detail = detail,
                            origin = origin,
                            userId = userId,
                            coverLoader = coverLoader,
                            onAuthorClick = onAuthorClick,
                        )
                    }

                    item(key = "actions") {
                        SeriesActionsRow(
                            allRead = allRead,
                            onCollectionClick = { showCollectionDialog = true },
                            onToggleRead = { onToggleSeriesRead(!allRead) },
                            onBatchDownload = { onOpenBatchDownload(null) },
                            onRefresh = onRefresh,
                        )
                    }

                    if (series.summary.isNotBlank() || series.genres.isNotEmpty() || series.tags.isNotEmpty()) {
                        item(key = "summary_tags") {
                            SeriesSummaryAndTagsBlock(
                                summary = series.summary,
                                expanded = summaryExpanded,
                                onToggleExpanded = { summaryExpanded = !summaryExpanded },
                                genres = series.genres,
                                tags = series.tags,
                                onGenreClick = onGenreClick,
                                onTagClick = onTagClick,
                            )
                        }
                    }

                    item(key = "chapters_divider") {
                        HorizontalDivider(modifier = Modifier.padding(vertical = 8.dp))
                    }

                    when (layout) {
                        is SeriesDetailPackLayout.SingleMultiChapterPack -> {
                            item(key = "case1_badge") {
                                Column(
                                    modifier = Modifier.fillMaxWidth().padding(horizontal = 16.dp, vertical = 6.dp),
                                    verticalArrangement = Arrangement.spacedBy(8.dp),
                                ) {
                                    Surface(
                                        color = MaterialTheme.colorScheme.secondaryContainer,
                                        shape = RoundedCornerShape(8.dp),
                                    ) {
                                        Row(
                                            modifier = Modifier.padding(horizontal = 10.dp, vertical = 6.dp),
                                            verticalAlignment = Alignment.CenterVertically,
                                            horizontalArrangement = Arrangement.spacedBy(6.dp),
                                        ) {
                                            Icon(
                                                StandardMihonIcons.Layers,
                                                contentDescription = null,
                                                tint = MaterialTheme.colorScheme.onSecondaryContainer,
                                                modifier = Modifier.size(16.dp),
                                            )
                                            Text(
                                                text = mtrf(
                                                    MihonText.SINGLE_PACK_BADGE,
                                                    layout.packBook.virtualChapterCount.coerceAtLeast(uiState.singlePackChapters.size),
                                                ),
                                                style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.SemiBold),
                                                color = MaterialTheme.colorScheme.onSecondaryContainer,
                                            )
                                        }
                                    }
                                    if (singlePackSlices.size > 1) {
                                        LazyRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                                            items(singlePackSlices, key = { it.index }) { slice ->
                                                FilterChip(
                                                    selected = slice.index == singlePackSliceIdx,
                                                    onClick = { singlePackSliceIdx = slice.index },
                                                    label = { Text(mtrf(MihonText.CHAPTER_RANGE, slice.displayStart, slice.displayEnd)) },
                                                )
                                            }
                                        }
                                    }
                                }
                            }
                            if (uiState.loadingSinglePack && uiState.singlePackChapters.isEmpty()) {
                                item(key = "case1_loading") {
                                    Box(modifier = Modifier.fillMaxWidth().padding(24.dp), contentAlignment = Alignment.Center) {
                                        CircularProgressIndicator()
                                    }
                                }
                            } else {
                                val slice = singlePackSlices.getOrNull(singlePackSliceIdx)
                                val visible = if (slice != null) {
                                    uiState.singlePackChapters.subList(slice.startIndex, slice.endExclusive)
                                } else {
                                    uiState.singlePackChapters
                                }
                                items(visible, key = { "vc_${it.id}" }) { ch ->
                                    ChapterOrBookRow(
                                        book = ch,
                                        manifest = offlineStatusMap[ch.id],
                                        parsing = false,
                                        onClick = { onOpenBook(ch, 0) },
                                        onParseClick = {},
                                        onDownloadAction = { onBookDownloadAction(ch, offlineStatusMap[ch.id]) },
                                    )
                                }
                            }
                        }

                        is SeriesDetailPackLayout.MixedOrStandard -> {
                            items(layout.books, key = { it.id }) { book ->
                                if (book.isParsedVirtualPack) {
                                    StackedVirtualPackCard(
                                        packBook = book,
                                        onClick = { onOpenVirtualPackDrawer(book) },
                                    )
                                } else {
                                    ChapterOrBookRow(
                                        book = book,
                                        manifest = offlineStatusMap[book.id],
                                        parsing = book.id in uiState.parsingBookIds,
                                        onClick = { onOpenBook(book, 0) },
                                        onParseClick = { onParseBookVirtualChapters(book) },
                                        onDownloadAction = { onBookDownloadAction(book, offlineStatusMap[book.id]) },
                                    )
                                }
                            }
                            if (uiState.hasMoreBooks) {
                                item(key = "load_more_books") {
                                    Box(
                                        modifier = Modifier.fillMaxWidth().padding(vertical = 12.dp),
                                        contentAlignment = Alignment.Center,
                                    ) {
                                        if (uiState.loadingMoreBooks) {
                                            CircularProgressIndicator(modifier = Modifier.size(24.dp), strokeWidth = 2.dp)
                                        } else {
                                            OutlinedButton(onClick = onLoadMoreBooks) {
                                                Text(mtr(MihonText.LOAD_MORE))
                                            }
                                        }
                                    }
                                }
                            }
                        }

                        null -> Unit
                    }
                }
            }
        }
    }

    val activePack = uiState.activePackBook
    if (activePack != null) {
        StandardMihonVirtualPackSheet(
            packBook = activePack,
            chapters = uiState.activePackChapters,
            loading = uiState.loadingPackDrawer,
            error = uiState.packDrawerError,
            offlineStatusMap = offlineStatusMap,
            onOpenChapter = { ch ->
                onCloseVirtualPackDrawer()
                onOpenBook(ch, 0)
            },
            onChapterDownloadAction = onBookDownloadAction,
            onBatchDownloadPack = { chs ->
                onCloseVirtualPackDrawer()
                onOpenBatchDownload(chs)
            },
            onDismiss = onCloseVirtualPackDrawer,
        )
    }

    if (showCollectionDialog && detail != null) {
        CollectionPickerDialog(
            seriesId = detail.series.id,
            collections = collections,
            onConfirm = { selected, newName ->
                showCollectionDialog = false
                onUpdateCollections(selected, newName)
            },
            onDismiss = { showCollectionDialog = false },
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SeriesHeaderBlock(
    detail: MihonSeriesDetail,
    origin: ServerOrigin?,
    userId: String,
    coverLoader: StandardMihonCoverLoader,
    onAuthorClick: (String) -> Unit,
) {
    val series = detail.series
    Box(
        modifier = Modifier
            .fillMaxWidth()
            .background(MaterialTheme.colorScheme.surfaceContainerLow)
            .padding(16.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(14.dp),
            verticalAlignment = Alignment.Top,
        ) {
            MihonCoverImage(
                loader = coverLoader,
                origin = origin,
                resource = MihonCoverResource.SERIES,
                itemId = series.id,
                userId = userId,
                version = series.lastModified,
                contentDescription = series.title,
                modifier = Modifier
                    .width(106.dp)
                    .aspectRatio(2f / 3f)
                    .clip(RoundedCornerShape(10.dp)),
            )
            Column(
                modifier = Modifier.weight(1f),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Text(
                    text = series.title,
                    style = MaterialTheme.typography.titleMedium.copy(fontWeight = FontWeight.Bold),
                    maxLines = 3,
                    overflow = TextOverflow.Ellipsis,
                )
                if (series.authors.isNotEmpty()) {
                    FlowRow(horizontalArrangement = Arrangement.spacedBy(6.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                        series.authors.take(5).forEach { author ->
                            Text(
                                text = author.name,
                                style = MaterialTheme.typography.bodySmall.copy(fontWeight = FontWeight.Medium),
                                color = MaterialTheme.colorScheme.primary,
                                modifier = Modifier
                                    .clip(RoundedCornerShape(4.dp))
                                    .clickable { onAuthorClick(author.name) }
                                    .padding(vertical = 2.dp),
                            )
                        }
                    }
                }
                Row(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    if (series.status.isNotBlank()) {
                        Text(
                            text = translateSeriesStatus(series.status),
                            style = MaterialTheme.typography.labelMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                    if (series.bgmScore != null) {
                        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(2.dp)) {
                            Icon(
                                StandardMihonIcons.Star,
                                contentDescription = null,
                                tint = MaterialTheme.colorScheme.primary,
                                modifier = Modifier.size(14.dp),
                            )
                            Text(
                                text = String.format(Locale.US, "%.1f", series.bgmScore),
                                style = MaterialTheme.typography.labelMedium.copy(fontWeight = FontWeight.Bold),
                                color = MaterialTheme.colorScheme.primary,
                            )
                        }
                    }
                }
                val metaLine = buildList {
                    if (detail.libraryName.isNotBlank()) add(detail.libraryName)
                    if (series.booksCount > 0) add("${series.booksReadCount}/${series.booksCount}")
                    if (detail.totalSize.isNotBlank()) add(detail.totalSize)
                }.joinToString(" · ")
                if (metaLine.isNotEmpty()) {
                    Text(
                        text = metaLine,
                        style = MaterialTheme.typography.labelSmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }
        }
    }
}

@Composable
private fun SeriesActionsRow(
    allRead: Boolean,
    onCollectionClick: () -> Unit,
    onToggleRead: () -> Unit,
    onBatchDownload: () -> Unit,
    onRefresh: () -> Unit,
) {
    Row(
        modifier = Modifier.fillMaxWidth().padding(horizontal = 8.dp, vertical = 10.dp),
        horizontalArrangement = Arrangement.SpaceEvenly,
    ) {
        DetailActionButton(StandardMihonIcons.Favorites, mtr(MihonText.ADD_TO_COLLECTION), onCollectionClick, Modifier.weight(1f))
        DetailActionButton(
            StandardMihonIcons.Check,
            if (allRead) mtr(MihonText.MARK_UNREAD) else mtr(MihonText.MARK_READ),
            onToggleRead,
            Modifier.weight(1f),
        )
        DetailActionButton(StandardMihonIcons.Download, mtr(MihonText.BATCH_DOWNLOAD), onBatchDownload, Modifier.weight(1f))
        DetailActionButton(StandardMihonIcons.Refresh, mtr(MihonText.REFRESH), onRefresh, Modifier.weight(1f))
    }
}

@Composable
private fun DetailActionButton(
    icon: androidx.compose.ui.graphics.vector.ImageVector,
    label: String,
    onClick: () -> Unit,
    modifier: Modifier,
) {
    Column(
        modifier = modifier
            .clip(RoundedCornerShape(8.dp))
            .clickable(onClick = onClick)
            .padding(vertical = 8.dp, horizontal = 4.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.spacedBy(4.dp),
    ) {
        Icon(icon, contentDescription = label, tint = MaterialTheme.colorScheme.primary, modifier = Modifier.size(22.dp))
        Text(
            text = label,
            style = MaterialTheme.typography.labelSmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun SeriesSummaryAndTagsBlock(
    summary: String,
    expanded: Boolean,
    onToggleExpanded: () -> Unit,
    genres: List<String>,
    tags: List<String>,
    onGenreClick: (String) -> Unit,
    onTagClick: (String) -> Unit,
) {
    Column(
        modifier = Modifier.fillMaxWidth().padding(horizontal = 16.dp, vertical = 6.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        if (summary.isNotBlank()) {
            Text(
                text = summary,
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                maxLines = if (expanded) Int.MAX_VALUE else 3,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.clickable(onClick = onToggleExpanded),
            )
            Text(
                text = if (expanded) mtr(MihonText.COLLAPSE_SUMMARY) else mtr(MihonText.EXPAND_SUMMARY),
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.primary,
                modifier = Modifier.clickable(onClick = onToggleExpanded),
            )
        }
        if (genres.isNotEmpty() || tags.isNotEmpty()) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(6.dp),
                verticalArrangement = Arrangement.spacedBy(4.dp),
            ) {
                genres.take(12).forEach { g ->
                    AssistChip(onClick = { onGenreClick(g) }, label = { Text(g) })
                }
                tags.take(18).forEach { t ->
                    AssistChip(onClick = { onTagClick(t) }, label = { Text("#$t") })
                }
            }
        }
    }
}

/** `#25 4.1A` Case 2 double-layered stacked card for a parsed multi-chapter pack. */
@Composable
private fun StackedVirtualPackCard(
    packBook: MihonBook,
    onClick: () -> Unit,
) {
    Box(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = 16.dp, vertical = 6.dp),
    ) {
        Surface(
            shape = RoundedCornerShape(12.dp),
            color = MaterialTheme.colorScheme.surfaceContainerHighest,
            border = BorderStroke(1.dp, MaterialTheme.colorScheme.outlineVariant),
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = 6.dp)
                .offset(y = 5.dp)
                .height(68.dp),
        ) {}
        Card(
            shape = RoundedCornerShape(12.dp),
            colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.secondaryContainer),
            border = BorderStroke(1.dp, MaterialTheme.colorScheme.primary.copy(alpha = 0.45f)),
            modifier = Modifier.fillMaxWidth().clickable(onClick = onClick),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth().padding(horizontal = 14.dp, vertical = 12.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                Icon(
                    StandardMihonIcons.Layers,
                    contentDescription = null,
                    tint = MaterialTheme.colorScheme.onSecondaryContainer,
                    modifier = Modifier.size(24.dp),
                )
                Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                    Text(
                        text = packBook.title,
                        style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.Bold),
                        color = MaterialTheme.colorScheme.onSecondaryContainer,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    Text(
                        text = mtrf(
                            MihonText.MIXED_PACK_BADGE,
                            packBook.virtualChapterCount,
                            packBook.virtualChaptersReadCount,
                        ),
                        style = MaterialTheme.typography.labelMedium,
                        color = MaterialTheme.colorScheme.onSecondaryContainer,
                    )
                }
                Icon(
                    StandardMihonIcons.ChevronRight,
                    contentDescription = null,
                    tint = MaterialTheme.colorScheme.onSecondaryContainer,
                )
            }
        }
    }
}

@Composable
private fun ChapterOrBookRow(
    book: MihonBook,
    manifest: OfflineBookManifest?,
    parsing: Boolean,
    onClick: () -> Unit,
    onParseClick: () -> Unit,
    onDownloadAction: () -> Unit,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clickable(onClick = onClick)
            .padding(horizontal = 16.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
            Text(
                text = book.title,
                style = MaterialTheme.typography.bodyMedium.copy(
                    fontWeight = if (book.hasReadProgress && !book.readCompleted) FontWeight.SemiBold else FontWeight.Normal,
                ),
                color = if (book.readCompleted) {
                    MaterialTheme.colorScheme.onSurfaceVariant
                } else {
                    MaterialTheme.colorScheme.onSurface
                },
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            val meta = buildList {
                if (book.readCompleted) add(mtr(MihonText.COMPLETED))
                else if (book.readPage > 0 && book.pagesCount > 0) add(mtrf(MihonText.PAGE_OF_TOTAL, book.readPage, book.pagesCount))
                else if (book.pagesCount > 0) add("${book.pagesCount}P")
                if (book.sizeFormatted.isNotBlank()) add(book.sizeFormatted)
            }.joinToString(" · ")
            if (meta.isNotEmpty()) {
                Text(
                    text = meta,
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
        if (book.isUnparsedArchive) {
            TextButton(onClick = onParseClick, enabled = !parsing) {
                Text(
                    text = if (parsing) mtr(MihonText.PARSING) else mtr(MihonText.PARSE_CHAPTERS),
                    style = MaterialTheme.typography.labelSmall,
                )
            }
        }
        CompactOfflineActionIcon(manifest = manifest, onClick = onDownloadAction)
    }
}

@Composable
private fun CollectionPickerDialog(
    seriesId: String,
    collections: List<MihonCollection>,
    onConfirm: (selectedIds: Set<String>, newCollectionName: String?) -> Unit,
    onDismiss: () -> Unit,
) {
    var selected by remember(collections, seriesId) {
        mutableStateOf(collections.filter { seriesId in it.seriesIds }.map { it.id }.toSet())
    }
    var newName by remember { mutableStateOf("") }

    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(mtr(MihonText.ADD_TO_COLLECTION)) },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                collections.forEach { col ->
                    val checked = col.id in selected
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clickable { selected = if (checked) selected - col.id else selected + col.id },
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Checkbox(checked = checked, onCheckedChange = {
                            selected = if (it) selected + col.id else selected - col.id
                        })
                        Text(col.name, maxLines = 1, overflow = TextOverflow.Ellipsis)
                    }
                }
                OutlinedTextField(
                    value = newName,
                    onValueChange = { newName = it },
                    label = { Text(mtr(MihonText.NEW_COLLECTION)) },
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth(),
                )
            }
        },
        confirmButton = {
            TextButton(onClick = { onConfirm(selected, newName.trim().takeIf { it.isNotEmpty() }) }) {
                Text(mtr(MihonText.OK))
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) { Text(mtr(MihonText.CANCEL)) }
        },
    )
}

@Composable
private fun translateSeriesStatus(raw: String): String = when (raw.uppercase(Locale.ROOT)) {
    "ENDED" -> mtr(MihonText.STATUS_ENDED)
    "ONGOING" -> mtr(MihonText.STATUS_ONGOING)
    "ABANDONED" -> mtr(MihonText.STATUS_ABANDONED)
    "HIATUS" -> mtr(MihonText.STATUS_HIATUS)
    else -> raw
}
