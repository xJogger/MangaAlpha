package io.github.xjogger.fakekomga115.eink

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.i18n.LocalAppLanguage
import io.github.xjogger.fakekomga115.i18n.ctr
import io.github.xjogger.fakekomga115.i18n.ctrf
import io.github.xjogger.fakekomga115.offline.OfflineBookManifest
import io.github.xjogger.fakekomga115.shell.ServerOrigin

internal data class EinkSeriesReadAction(
    val label: String,
    val seriesId: String,
    val bookId: String,
    val page: Int,
    val crossVersion: Boolean = false,
)

internal fun resolveSeriesPrimaryAction(
    seriesId: String,
    versionsResponse: EinkVersionsResponse?,
    books: List<EinkBookItem>,
): EinkSeriesReadAction? {
    val lastRead = versionsResponse?.lastRead
    if (lastRead != null && !lastRead.completed) {
        val page = lastRead.page.coerceAtLeast(1)
        val crossVersion = lastRead.seriesId != seriesId
        return EinkSeriesReadAction(
            label = if (crossVersion) AppStrings.tr("继续最近阅读（切换版本）") else AppStrings.trf("继续阅读（第 %d 页）", page),
            seriesId = lastRead.seriesId,
            bookId = lastRead.bookId,
            page = page,
            crossVersion = crossVersion,
        )
    }

    var firstInProgress: EinkBookItem? = null
    var firstUnread: EinkBookItem? = null
    var firstComic: EinkBookItem? = null
    for (book in books) {
        if (book.isTextOrDrmEpub) continue
        if (firstComic == null) firstComic = book
        val prog = book.readProgress
        if (prog != null && !prog.completed && firstInProgress == null) {
            firstInProgress = book
        } else if (prog == null && firstUnread == null) {
            firstUnread = book
        }
    }

    if (firstInProgress != null) {
        val page = firstInProgress.resumePage
        return EinkSeriesReadAction(
            label = AppStrings.trf("继续阅读（第 %d 页）", page),
            seriesId = firstInProgress.seriesId.ifBlank { seriesId },
            bookId = firstInProgress.id,
            page = page,
        )
    }
    if (firstUnread != null) {
        return EinkSeriesReadAction(
            label = AppStrings.tr("开始阅读"),
            seriesId = firstUnread.seriesId.ifBlank { seriesId },
            bookId = firstUnread.id,
            page = 1,
        )
    }
    if (firstComic != null) {
        return EinkSeriesReadAction(
            label = AppStrings.tr("重新阅读"),
            seriesId = firstComic.seriesId.ifBlank { seriesId },
            bookId = firstComic.id,
            page = 1,
        )
    }
    return null
}

internal fun buildVersionDisplayLabels(versions: List<EinkSeriesVersion>): List<Pair<EinkSeriesVersion, String>> {
    val libraryCounts = HashMap<String, Int>()
    for (v in versions) {
        val prev = libraryCounts[v.library] ?: 0
        libraryCounts[v.library] = prev + 1
    }
    val out = ArrayList<Pair<EinkSeriesVersion, String>>(versions.size)
    for (v in versions) {
        val libName = v.library.ifBlank { v.provider.ifBlank { AppStrings.tr("书库") } }
        val duplicateLib = (libraryCounts[v.library] ?: 0) > 1
        val label = if (duplicateLib && v.name.isNotBlank()) {
            AppStrings.trf("%1\$s · %2\$d卷 · %3\$s", libName, v.booksCount, v.name)
        } else {
            AppStrings.trf("%1\$s · %2\$d卷", libName, v.booksCount)
        }
        out.add(v to label)
    }
    return out
}

internal fun formatBookBadge(book: EinkBookItem): Pair<String, Boolean> {
    if (book.isTextOrDrmEpub) {
        return (if (book.isDrmEpub) "EPUB·DRM" else "EPUB") to true
    }
    val progress = book.readProgress
    if (progress != null && progress.completed) {
        return AppStrings.tr("✓ 已读") to true
    }
    if (progress != null) {
        val label = if (book.pagesCount > 0) {
            AppStrings.trf("第 %1\$d/%2\$d 页", progress.page, book.pagesCount)
        } else {
            AppStrings.trf("第 %d 页", progress.page)
        }
        return label to false
    }
    return (if (book.pagesCount > 0) AppStrings.trf("%d页", book.pagesCount) else AppStrings.tr("未读")) to false
}

@Composable
internal fun EinkSeriesDetailScreen(
    seriesId: String,
    origin: ServerOrigin,
    coverLoader: EinkCoverLoader,
    userId: String,
    coverVersion: String,
    prefs: EinkShelfPrefs,
    series: EinkSeriesItem?,
    versionsResponse: EinkVersionsResponse?,
    books: List<EinkBookItem>,
    currentPage: Int,
    totalElements: Long,
    totalPages: Int,
    loading: Boolean,
    errorMessage: String?,
    showJumpDialog: Boolean,
    onPageSizeMeasured: (Int) -> Unit,
    onBack: () -> Unit,
    onSelectVersion: (String) -> Unit,
    onOpenBook: (seriesId: String, bookId: String, page: Int) -> Unit,
    onOpenEpub: (EinkBookItem) -> Unit,
    onPreviousPage: () -> Unit,
    onNextPage: () -> Unit,
    onOpenJumpDialog: () -> Unit,
    onDismissJumpDialog: () -> Unit,
    onJumpPage: (Int) -> Unit,
    onRetry: () -> Unit,
    coversReleased: Boolean = false,
    coverSessionEpoch: Int = 0,
    measureKey: Any = seriesId,
    offlineStatuses: Map<String, OfflineBookManifest> = emptyMap(),
    onOpenBatchDownload: (() -> Unit)? = null,
    onBookOfflineAction: ((EinkBookItem) -> Unit)? = null,
) {
    val activeLang = LocalAppLanguage.current
    var showVersionDialog by remember { mutableStateOf(false) }
    val versions = versionsResponse?.versions.orEmpty()
    val versionLabels = remember(activeLang, versions) { buildVersionDisplayLabels(versions) }
    val primaryAction = remember(activeLang, seriesId, versionsResponse, books) {
        resolveSeriesPrimaryAction(seriesId, versionsResponse, books)
    }

    val tiles = remember(activeLang, books, offlineStatuses, onBookOfflineAction) {
        ArrayList<EinkTileModel>(books.size).apply {
            for (book in books) {
                val (badge, inverted) = formatBookBadge(book)
                val offlineManifest = offlineStatuses[book.id]
                val (offBadge, offInv) = if (onBookOfflineAction != null) {
                    formatCompactOfflineBadge(offlineManifest)
                } else {
                    "" to false
                }
                add(
                    EinkTileModel(
                        id = book.id,
                        title = book.title,
                        badge = badge,
                        invertedBadge = inverted,
                        coverResource = EinkCoverResource.BOOKS,
                        coverItemId = book.id,
                        onClick = {
                            if (book.isTextOrDrmEpub) {
                                onOpenEpub(book)
                            } else {
                                onOpenBook(book.seriesId.ifBlank { seriesId }, book.id, book.resumePage)
                            }
                        },
                        offlineBadge = offBadge,
                        offlineBadgeInverted = offInv,
                        onOfflineActionClick = onBookOfflineAction?.let { handler -> { handler(book) } },
                    ),
                )
            }
        }
    }

    val colors = MaterialTheme.colorScheme
    Column(
        modifier = Modifier
            .fillMaxSize()
            .background(colors.background),
    ) {
        // Section 1: Detail Header
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .background(colors.background)
                .padding(horizontal = 10.dp, vertical = 8.dp),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                EinkMonoButton(label = ctr("← 返回"), onClick = onBack)
                Text(
                    text = series?.title ?: ctr("作品详情"),
                    style = MaterialTheme.typography.titleMedium.copy(fontWeight = FontWeight.Bold),
                    color = colors.onBackground,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f),
                )
            }

            if (series != null || primaryAction != null) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Column(
                        modifier = Modifier.weight(1f),
                        verticalArrangement = Arrangement.spacedBy(2.dp),
                    ) {
                        if (series != null) {
                            Text(
                                text = ctrf("共 %1\$d 卷 · 已读 %2\$d 卷", series.booksCount, series.booksReadCount),
                                style = MaterialTheme.typography.bodySmall.copy(fontWeight = FontWeight.Bold),
                                color = colors.onBackground,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                            if (series.summary.isNotBlank()) {
                                Text(
                                    text = series.summary,
                                    style = MaterialTheme.typography.bodySmall,
                                    color = colors.onBackground,
                                    maxLines = 2,
                                    overflow = TextOverflow.Ellipsis,
                                )
                            }
                        }
                    }
                    if (onOpenBatchDownload != null) {
                        EinkMonoButton(
                            label = ctr("离线下载"),
                            onClick = onOpenBatchDownload,
                        )
                    }
                    if (primaryAction != null) {
                        EinkMonoButton(
                            label = primaryAction.label,
                            onClick = {
                                onOpenBook(primaryAction.seriesId, primaryAction.bookId, primaryAction.page)
                            },
                            filled = true,
                        )
                    }
                }
            }

            // Multi-version flat monochrome switcher bar when versions.size > 1
            if (versions.size > 1) {
                if (versions.size <= 6) {
                    val perRow = 3
                    var idx = 0
                    while (idx < versionLabels.size) {
                        val end = minOf(versionLabels.size, idx + perRow)
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            horizontalArrangement = Arrangement.spacedBy(6.dp),
                        ) {
                            for (j in idx until end) {
                                val (version, label) = versionLabels[j]
                                EinkMonoChip(
                                    label = label,
                                    selected = version.id == seriesId,
                                    onClick = {
                                        if (version.id != seriesId) {
                                            onSelectVersion(version.id)
                                        }
                                    },
                                )
                            }
                        }
                        idx = end
                    }
                } else {
                    val currentLabel = versionLabels.firstOrNull { it.first.id == seriesId }?.second
                        ?: ctr("当前版本")
                    EinkMonoButton(
                        label = ctrf("版本：%1\$s（共 %2\$d 版）▾", currentLabel, versions.size),
                        onClick = { showVersionDialog = true },
                        modifier = Modifier.fillMaxWidth(),
                    )
                }
            }
        }
        EinkDivider(thickness = 1.dp)

        // Section 2: Zero-scroll integer volume grid
        BoxWithConstraints(
            modifier = Modifier
                .weight(1f)
                .fillMaxWidth()
                .padding(horizontal = 8.dp, vertical = 6.dp),
        ) {
            val densityVal = LocalDensity.current.density
            val layout = remember(constraints.maxWidth, constraints.maxHeight, densityVal, prefs.gridDensity, prefs.textScale) {
                calculateEinkGrid(
                    containerWidthPx = constraints.maxWidth,
                    containerHeightPx = constraints.maxHeight,
                    density = densityVal,
                    gridDensity = prefs.gridDensity,
                    textScale = prefs.textScale,
                )
            }

            // Key on measureKey (route entry ID + layoutEpoch) and display prefs so every newly
            // mounted or epoch-invalidated detail layer reports its own measured pageSize without
            // crosstalk from any departing shelf route. INVARIANT(§6.12)
            LaunchedEffect(
                measureKey,
                prefs.gridDensity,
                prefs.textScale,
                layout.pageSize,
                constraints.maxWidth,
                constraints.maxHeight,
            ) {
                if (constraints.maxWidth > 0 && constraints.maxHeight > 0) {
                    onPageSizeMeasured(layout.pageSize)
                }
            }

            when {
                loading && tiles.isEmpty() -> {
                    Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                        Text(
                            text = ctr("正在加载分卷…"),
                            style = MaterialTheme.typography.titleMedium.copy(fontWeight = FontWeight.Bold),
                            color = colors.onBackground,
                        )
                    }
                }
                errorMessage != null && tiles.isEmpty() -> {
                    Column(
                        modifier = Modifier.fillMaxSize().padding(16.dp),
                        verticalArrangement = Arrangement.Center,
                        horizontalAlignment = Alignment.CenterHorizontally,
                    ) {
                        Text(
                            text = errorMessage,
                            style = MaterialTheme.typography.bodyLarge.copy(fontWeight = FontWeight.Bold),
                            color = colors.onBackground,
                            textAlign = TextAlign.Center,
                        )
                        Spacer(modifier = Modifier.height(12.dp))
                        EinkMonoButton(label = ctr("重试"), onClick = onRetry, filled = true)
                    }
                }
                tiles.isEmpty() -> {
                    Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                        Text(
                            text = ctr("暂无分卷"),
                            style = MaterialTheme.typography.titleMedium,
                            color = colors.onBackground,
                        )
                    }
                }
                else -> {
                    EinkStaticGrid(
                        tiles = tiles,
                        layout = layout,
                        origin = origin,
                        coverLoader = coverLoader,
                        userId = userId,
                        coverVersion = coverVersion,
                        coversReleased = coversReleased,
                        coverSessionEpoch = coverSessionEpoch,
                        darkBackground = prefs.darkMode,
                    )
                }
            }
        }

        // Section 3: Bottom Pager Bar
        EinkPagerBar(
            currentPage = currentPage,
            totalPages = totalPages,
            totalElements = totalElements,
            loading = loading,
            onPrevious = onPreviousPage,
            onNext = onNextPage,
            onOpenJumpDialog = onOpenJumpDialog,
            onFirstPage = { onJumpPage(0) },
            onLastPage = { onJumpPage((totalPages - 1).coerceAtLeast(0)) },
        )
    }

    if (showJumpDialog) {
        EinkJumpPageDialog(
            currentPage = currentPage,
            totalPages = totalPages,
            totalElements = totalElements,
            onJump = onJumpPage,
            onDismiss = onDismissJumpDialog,
        )
    }

    if (showVersionDialog) {
        EinkVersionPickerDialog(
            versionLabels = versionLabels,
            currentSeriesId = seriesId,
            onSelect = { targetId ->
                showVersionDialog = false
                if (targetId != seriesId) {
                    onSelectVersion(targetId)
                }
            },
            onDismiss = { showVersionDialog = false },
        )
    }
}

@Composable
private fun EinkVersionPickerDialog(
    versionLabels: List<Pair<EinkSeriesVersion, String>>,
    currentSeriesId: String,
    onSelect: (String) -> Unit,
    onDismiss: () -> Unit,
) {
    val pageSize = 7
    val totalPages = ((versionLabels.size + pageSize - 1) / pageSize).coerceAtLeast(1)
    var page by remember { mutableIntStateOf(0) }
    val start = page * pageSize
    val end = minOf(versionLabels.size, start + pageSize)

    EinkDialog(onDismissRequest = onDismiss, title = ctr("切换版本")) {
        Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
            for (i in start until end) {
                val (version, label) = versionLabels[i]
                EinkMonoChip(
                    label = label,
                    selected = version.id == currentSeriesId,
                    onClick = { onSelect(version.id) },
                    modifier = Modifier.fillMaxWidth(),
                )
            }
            if (totalPages > 1) {
                Row(
                    modifier = Modifier.fillMaxWidth().padding(top = 4.dp),
                    horizontalArrangement = Arrangement.SpaceBetween,
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    EinkMonoButton(
                        label = ctr("上一页"),
                        onClick = { if (page > 0) page-- },
                        enabled = page > 0,
                    )
                    Text(
                        text = "${page + 1} / $totalPages",
                        style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                        color = MaterialTheme.colorScheme.onSurface,
                    )
                    EinkMonoButton(
                        label = ctr("下一页"),
                        onClick = { if (page + 1 < totalPages) page++ },
                        enabled = page + 1 < totalPages,
                    )
                }
            }
            EinkMonoButton(
                label = ctr("关闭"),
                onClick = onDismiss,
                modifier = Modifier.fillMaxWidth(),
            )
        }
    }
}
