// INVARIANT(§6.12)

package io.github.xjogger.fakekomga115.eink

import android.graphics.Bitmap
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.selection.selectable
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
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.platform.LocalSoftwareKeyboardController
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.i18n.ctr
import io.github.xjogger.fakekomga115.i18n.ctrf
import io.github.xjogger.fakekomga115.shell.ServerOrigin

internal data class EinkGridLayout(
    val columns: Int,
    val rows: Int,
    val pageSize: Int,
    val cellWidthPx: Int,
    val cellHeightPx: Int,
    val coverWidthPx: Int,
    val coverHeightPx: Int,
    val captionHeightPx: Int,
    val horizontalGapPx: Int,
    val verticalGapPx: Int,
)

/**
 * Deterministic integer-grid layout calculator for zero-scroll e-ink rendering.
 * Computes exact non-overflowing (columns, rows, pageSize = columns * rows) honoring:
 * - User grid density (LARGE 2 / STANDARD 3 / COMPACT 4, scaled gently on wide/large displays)
 * - 7:10 book cover aspect ratio
 * - 2-line pure-black title height scaled by [textScale]
 */
internal fun calculateEinkGrid(
    containerWidthPx: Int,
    containerHeightPx: Int,
    density: Float,
    gridDensity: EinkGridDensity,
    textScale: EinkTextScale,
): EinkGridLayout {
    val safeDensity = density.coerceIn(0.75f, 4.0f)
    val hGap = Math.round(8f * safeDensity).coerceAtLeast(4)
    val vGap = Math.round(8f * safeDensity).coerceAtLeast(4)
    val baseCaptionH = Math.ceil((34.0 * textScale.multiplier + 8.0) * safeDensity).toInt().coerceAtLeast(24)

    if (containerWidthPx <= 0 || containerHeightPx <= 0) {
        val cols = gridDensity.columns.coerceAtLeast(2)
        val rows = 2
        return EinkGridLayout(
            columns = cols,
            rows = rows,
            pageSize = cols * rows,
            cellWidthPx = 120,
            cellHeightPx = 172 + baseCaptionH,
            coverWidthPx = 120,
            coverHeightPx = 172,
            captionHeightPx = baseCaptionH,
            horizontalGapPx = hGap,
            verticalGapPx = vGap,
        )
    }

    val widthDp = containerWidthPx / safeDensity
    val extraCols = when {
        widthDp >= 1080f -> 2
        widthDp >= 720f -> 1
        else -> 0
    }
    val minColW = Math.round(64f * safeDensity).coerceAtLeast(32)
    var cols = (gridDensity.columns + extraCols).coerceIn(2, 6)
    while (cols > 2) {
        val candidateW = (containerWidthPx - (cols - 1) * hGap) / cols
        if (candidateW >= minColW) break
        cols--
    }
    var cellW = (containerWidthPx - (cols - 1) * hGap) / cols
    if (cellW < 24 && cols > 1) {
        cols = 1
        cellW = containerWidthPx.coerceAtLeast(1)
    }

    val minCoverW = maxOf(Math.round(40f * safeDensity), (cellW * 55) / 100)
    val minCoverH = maxOf(Math.round(56f * safeDensity), (minCoverW * 10) / 7)

    var bestRows = 1
    for (r in 1..6) {
        val availCellH = (containerHeightPx - (r - 1) * vGap) / r
        val availCoverH = availCellH - baseCaptionH
        if (availCoverH <= 0) break
        val coverW = minOf(cellW, (availCoverH * 7) / 10)
        val coverH = minOf(availCoverH, (coverW * 10) / 7)
        if (coverW >= minCoverW && coverH >= minCoverH) {
            bestRows = r
        } else if (r > 1) {
            break
        }
    }

    if (cols * bestRows < 2) {
        if (containerHeightPx >= (baseCaptionH + 32) * 2 + vGap) {
            bestRows = 2
        } else if (containerWidthPx >= 64 + hGap) {
            cols = 2
            cellW = (containerWidthPx - hGap) / 2
        }
    }

    val cellH = ((containerHeightPx - (bestRows - 1) * vGap) / bestRows).coerceAtLeast(1)
    val captionH = if (cellH > baseCaptionH + 16) baseCaptionH else (cellH / 3).coerceAtLeast(1)
    val availCoverH = (cellH - captionH).coerceAtLeast(1)
    val coverW = minOf(cellW, (availCoverH * 7) / 10).coerceAtLeast(1)
    val coverH = minOf(availCoverH, (coverW * 10) / 7).coerceAtLeast(1)

    return EinkGridLayout(
        columns = cols,
        rows = bestRows,
        pageSize = cols * bestRows,
        cellWidthPx = cellW.coerceAtLeast(1),
        cellHeightPx = cellH,
        coverWidthPx = coverW,
        coverHeightPx = coverH,
        captionHeightPx = captionH,
        horizontalGapPx = hGap,
        verticalGapPx = vGap,
    )
}

internal data class EinkTileModel(
    val id: String,
    val title: String,
    val badge: String,
    val invertedBadge: Boolean,
    val coverResource: EinkCoverResource,
    val coverItemId: String,
    val offlineBadge: String = "",
    val offlineBadgeInverted: Boolean = false,
    val onOfflineActionClick: (() -> Unit)? = null,
    val onClick: () -> Unit,
)

@Composable
internal fun EinkCoverImage(
    origin: ServerOrigin,
    coverLoader: EinkCoverLoader,
    resource: EinkCoverResource,
    itemId: String,
    userId: String,
    coverVersion: String,
    coverWidthPx: Int,
    coverHeightPx: Int,
    fallbackTitle: String,
    modifier: Modifier = Modifier,
    coversReleased: Boolean = false,
    coverSessionEpoch: Int = 0,
    darkBackground: Boolean = LocalEinkDarkMode.current,
) {
    val colors = MaterialTheme.colorScheme
    val bitmapState = remember(
        origin.url,
        resource,
        itemId,
        userId,
        coverVersion,
        coverWidthPx,
        coverHeightPx,
        coverSessionEpoch,
        darkBackground,
    ) {
        mutableStateOf(
            if (coversReleased) {
                null
            } else {
                coverLoader.getMemoryCached(
                    origin = origin,
                    resource = resource,
                    itemId = itemId,
                    userId = userId,
                    version = coverVersion,
                    targetWidthPx = coverWidthPx,
                    targetHeightPx = coverHeightPx,
                    darkBackground = darkBackground,
                )
            },
        )
    }

    // Register UiBitmapSlot so evictMemoryForReader can clear active cover bitmaps and prevent OOM.
    DisposableEffect(coverLoader, bitmapState) {
        val slot = object : EinkCoverLoader.UiBitmapSlot {
            override val hasBitmap: Boolean
                get() = bitmapState.value?.let { !it.isRecycled } == true

            override fun clearBitmap() {
                bitmapState.value = null
            }
        }
        coverLoader.registerUiBitmapSlot(slot)
        onDispose {
            coverLoader.unregisterUiBitmapSlot(slot)
            bitmapState.value = null
        }
    }

    LaunchedEffect(
        origin.url,
        resource,
        itemId,
        userId,
        coverVersion,
        coverWidthPx,
        coverHeightPx,
        coversReleased,
        coverSessionEpoch,
        darkBackground,
    ) {
        if (coversReleased) {
            bitmapState.value = null
            return@LaunchedEffect
        }
        val current = bitmapState.value
        if (current != null && !current.isRecycled) return@LaunchedEffect
        val loaded = coverLoader.loadCover(
            origin = origin,
            resource = resource,
            itemId = itemId,
            userId = userId,
            version = coverVersion,
            targetWidthPx = coverWidthPx,
            targetHeightPx = coverHeightPx,
            darkBackground = darkBackground,
        )
        if (!coversReleased) {
            bitmapState.value = loaded
        }
    }

    Box(
        modifier = modifier
            .background(colors.surface)
            .border(1.dp, colors.outline),
        contentAlignment = Alignment.Center,
    ) {
        val active = if (coversReleased) null else bitmapState.value
        if (active != null && !active.isRecycled) {
            Image(
                bitmap = active.asImageBitmap(),
                contentDescription = null,
                contentScale = ContentScale.Fit,
                filterQuality = FilterQuality.Medium,
                modifier = Modifier
                    .fillMaxSize()
                    .padding(1.dp),
            )
        } else {
            Text(
                text = fallbackTitle.trim().take(2).ifBlank { ctr("无") },
                style = MaterialTheme.typography.titleMedium.copy(fontWeight = FontWeight.Bold),
                color = colors.onSurface,
                textAlign = TextAlign.Center,
                maxLines = 1,
                overflow = TextOverflow.Clip,
                modifier = Modifier.padding(4.dp),
            )
        }
    }
}

@Composable
internal fun EinkStaticGrid(
    tiles: List<EinkTileModel>,
    layout: EinkGridLayout,
    origin: ServerOrigin,
    coverLoader: EinkCoverLoader,
    userId: String,
    coverVersion: String,
    modifier: Modifier = Modifier,
    coversReleased: Boolean = false,
    coverSessionEpoch: Int = 0,
    darkBackground: Boolean = LocalEinkDarkMode.current,
) {
    val colors = MaterialTheme.colorScheme
    val density = LocalDensity.current
    val cellW = with(density) { layout.cellWidthPx.toDp() }
    val cellH = with(density) { layout.cellHeightPx.toDp() }
    val coverW = with(density) { layout.coverWidthPx.toDp() }
    val coverH = with(density) { layout.coverHeightPx.toDp() }
    val captionH = with(density) { layout.captionHeightPx.toDp() }
    val hGap = with(density) { layout.horizontalGapPx.toDp() }
    val vGap = with(density) { layout.verticalGapPx.toDp() }

    Column(
        modifier = modifier.fillMaxSize(),
        verticalArrangement = Arrangement.spacedBy(vGap),
    ) {
        for (rowIdx in 0 until layout.rows) {
            val rowStart = rowIdx * layout.columns
            if (rowStart >= tiles.size) break
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(hGap),
            ) {
                for (colIdx in 0 until layout.columns) {
                    val index = rowStart + colIdx
                    if (index < tiles.size) {
                        val tile = tiles[index]
                        Column(
                            modifier = Modifier
                                .width(cellW)
                                .height(cellH)
                                .clickable(role = Role.Button, onClick = tile.onClick),
                            horizontalAlignment = Alignment.CenterHorizontally,
                        ) {
                            Box(
                                modifier = Modifier
                                    .width(coverW)
                                    .height(coverH),
                            ) {
                                EinkCoverImage(
                                    origin = origin,
                                    coverLoader = coverLoader,
                                    resource = tile.coverResource,
                                    itemId = tile.coverItemId,
                                    userId = userId,
                                    coverVersion = coverVersion,
                                    coverWidthPx = layout.coverWidthPx,
                                    coverHeightPx = layout.coverHeightPx,
                                    fallbackTitle = tile.title,
                                    modifier = Modifier.fillMaxSize(),
                                    coversReleased = coversReleased,
                                    coverSessionEpoch = coverSessionEpoch,
                                    darkBackground = darkBackground,
                                )
                                if (tile.offlineBadge.isNotBlank() && tile.onOfflineActionClick != null) {
                                    Box(
                                        modifier = Modifier
                                            .align(Alignment.TopStart)
                                            .background(if (tile.offlineBadgeInverted) colors.primary else colors.surface)
                                            .border(1.dp, colors.outline)
                                            .clickable(role = Role.Button, onClick = tile.onOfflineActionClick)
                                            .padding(horizontal = 5.dp, vertical = 2.dp),
                                    ) {
                                        Text(
                                            text = tile.offlineBadge,
                                            style = MaterialTheme.typography.labelSmall.copy(fontWeight = FontWeight.Bold),
                                            color = if (tile.offlineBadgeInverted) colors.onPrimary else colors.onSurface,
                                            maxLines = 1,
                                            overflow = TextOverflow.Clip,
                                        )
                                    }
                                }
                                if (tile.badge.isNotBlank()) {
                                    Box(
                                        modifier = Modifier
                                            .align(Alignment.BottomEnd)
                                            .background(if (tile.invertedBadge) colors.primary else colors.surface)
                                            .border(1.dp, colors.outline)
                                            .padding(horizontal = 4.dp, vertical = 1.dp),
                                    ) {
                                        Text(
                                            text = tile.badge,
                                            style = MaterialTheme.typography.labelSmall.copy(fontWeight = FontWeight.Bold),
                                            color = if (tile.invertedBadge) colors.onPrimary else colors.onSurface,
                                            maxLines = 1,
                                            overflow = TextOverflow.Clip,
                                        )
                                    }
                                }
                            }
                            Box(
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .height(captionH)
                                    .padding(top = 3.dp, start = 2.dp, end = 2.dp),
                                contentAlignment = Alignment.TopCenter,
                            ) {
                                Text(
                                    text = tile.title,
                                    style = MaterialTheme.typography.bodySmall.copy(fontWeight = FontWeight.Bold),
                                    color = colors.onBackground,
                                    maxLines = 2,
                                    overflow = TextOverflow.Ellipsis,
                                    textAlign = TextAlign.Center,
                                    modifier = Modifier.fillMaxWidth(),
                                )
                            }
                        }
                    } else {
                        Spacer(modifier = Modifier.width(cellW).height(cellH))
                    }
                }
            }
        }
    }
}

@Composable
internal fun EinkPagerBar(
    currentPage: Int,
    totalPages: Int,
    totalElements: Long,
    loading: Boolean,
    onPrevious: () -> Unit,
    onNext: () -> Unit,
    onOpenJumpDialog: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val colors = MaterialTheme.colorScheme
    val safeTotalPages = totalPages.coerceAtLeast(1)
    val safePage = currentPage.coerceIn(0, safeTotalPages - 1)
    Column(modifier = modifier.fillMaxWidth().background(colors.background)) {
        EinkDivider(thickness = 1.dp)
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = 10.dp, vertical = 6.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            EinkMonoButton(
                label = ctr("上一页"),
                onClick = onPrevious,
                enabled = !loading && safePage > 0,
            )
            Box(
                modifier = Modifier
                    .border(1.dp, colors.outline)
                    .background(colors.surface)
                    .clickable(enabled = !loading && safeTotalPages > 1, role = Role.Button, onClick = onOpenJumpDialog)
                    .padding(horizontal = 12.dp, vertical = 10.dp),
                contentAlignment = Alignment.Center,
            ) {
                Text(
                    text = if (safeTotalPages > 1) {
                        ctrf("第 %1\$d / %2\$d 页 [跳页]", safePage + 1, safeTotalPages)
                    } else {
                        ctrf("第 %1\$d / %2\$d 页", safePage + 1, safeTotalPages)
                    },
                    style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                    color = colors.onSurface,
                    maxLines = 1,
                )
            }
            EinkMonoButton(
                label = ctr("下一页"),
                onClick = onNext,
                enabled = !loading && safePage + 1 < safeTotalPages,
            )
        }
        if (totalElements < 0L) {
            Spacer(modifier = Modifier.height(0.dp))
        }
    }
}

@Composable
internal fun EinkJumpPageDialog(
    currentPage: Int,
    totalPages: Int,
    totalElements: Long,
    onJump: (Int) -> Unit,
    onDismiss: () -> Unit,
) {
    val safeTotal = totalPages.coerceAtLeast(1)
    var input by remember(currentPage, safeTotal) { mutableStateOf((currentPage + 1).toString()) }
    var error by remember { mutableStateOf<String?>(null) }
    val focusManager = LocalFocusManager.current
    val keyboardController = LocalSoftwareKeyboardController.current

    fun submit(targetOneBased: Int?) {
        focusManager.clearFocus()
        keyboardController?.hide()
        if (targetOneBased == null || targetOneBased !in 1..safeTotal) {
            error = AppStrings.trf("请输入 1 到 %d 之间的整数页码", safeTotal)
            return
        }
        onJump(targetOneBased - 1)
    }

    EinkDialog(
        onDismissRequest = {
            focusManager.clearFocus()
            keyboardController?.hide()
            onDismiss()
        },
        title = ctr("跳转到指定页"),
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
            val colors = MaterialTheme.colorScheme
            Text(
                text = ctrf("共 %1\$d 项，共 %2\$d 页", totalElements, safeTotal),
                style = MaterialTheme.typography.bodyMedium,
                color = colors.onSurface,
            )
            EinkMonoTextField(
                value = input,
                onValueChange = { next ->
                    input = next.filter { it.isDigit() }
                    error = null
                },
                label = ctrf("页码（1 ~ %d）", safeTotal),
                keyboardType = KeyboardType.Number,
                imeAction = ImeAction.Go,
                onImeAction = { submit(input.toIntOrNull()) },
            )
            if (error != null) {
                Text(
                    text = error.orEmpty(),
                    style = MaterialTheme.typography.bodySmall.copy(fontWeight = FontWeight.Bold),
                    color = colors.onSurface,
                )
            }
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                EinkMonoButton(
                    label = ctr("首页"),
                    onClick = { submit(1) },
                    modifier = Modifier.weight(1f),
                )
                EinkMonoButton(
                    label = ctr("末页"),
                    onClick = { submit(safeTotal) },
                    modifier = Modifier.weight(1f),
                )
            }
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                EinkMonoButton(
                    label = ctr("取消"),
                    onClick = {
                        focusManager.clearFocus()
                        keyboardController?.hide()
                        onDismiss()
                    },
                    modifier = Modifier.weight(1f),
                )
                EinkMonoButton(
                    label = ctr("跳转"),
                    onClick = { submit(input.toIntOrNull()) },
                    filled = true,
                    modifier = Modifier.weight(1f),
                )
            }
        }
    }
}

@Composable
internal fun EinkSearchDialog(
    initialQuery: String,
    onSearch: (String) -> Unit,
    onDismiss: () -> Unit,
) {
    var query by remember(initialQuery) { mutableStateOf(initialQuery) }
    val focusManager = LocalFocusManager.current
    val keyboardController = LocalSoftwareKeyboardController.current

    fun finish(value: String) {
        focusManager.clearFocus()
        keyboardController?.hide()
        onSearch(value.trim())
    }

    EinkDialog(
        onDismissRequest = {
            focusManager.clearFocus()
            keyboardController?.hide()
            onDismiss()
        },
        title = ctr("快速搜索"),
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
            EinkMonoTextField(
                value = query,
                onValueChange = { query = it },
                label = ctr("关键字"),
                keyboardType = KeyboardType.Text,
                imeAction = ImeAction.Search,
                onImeAction = { finish(query) },
            )
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                EinkMonoButton(
                    label = ctr("清除"),
                    onClick = { finish("") },
                    modifier = Modifier.weight(1f),
                )
                EinkMonoButton(
                    label = ctr("取消"),
                    onClick = {
                        focusManager.clearFocus()
                        keyboardController?.hide()
                        onDismiss()
                    },
                    modifier = Modifier.weight(1f),
                )
                EinkMonoButton(
                    label = ctr("搜索"),
                    onClick = { finish(query) },
                    filled = true,
                    modifier = Modifier.weight(1f),
                )
            }
        }
    }
}

@Composable
internal fun EinkLibraryPickerDialog(
    libraries: List<EinkLibrary>,
    selectedLibraryId: String?,
    onSelect: (String?) -> Unit,
    onDismiss: () -> Unit,
) {
    val allLibsLabel = ctr("全部书库")
    val entries = remember(libraries, allLibsLabel) {
        ArrayList<Pair<String?, String>>(libraries.size + 1).apply {
            add(null to allLibsLabel)
            for (lib in libraries) {
                add(lib.id to lib.name)
            }
        }
    }
    val pageSize = 7
    val totalPages = ((entries.size + pageSize - 1) / pageSize).coerceAtLeast(1)
    var dialogPage by remember { mutableIntStateOf(0) }
    val start = dialogPage * pageSize
    val end = minOf(entries.size, start + pageSize)

    EinkDialog(onDismissRequest = onDismiss, title = ctr("选择书库")) {
        Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
            for (i in start until end) {
                val (libId, name) = entries[i]
                EinkMonoChip(
                    label = name,
                    selected = libId == selectedLibraryId,
                    onClick = { onSelect(libId) },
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
                        onClick = { if (dialogPage > 0) dialogPage-- },
                        enabled = dialogPage > 0,
                    )
                    Text(
                        text = "${dialogPage + 1} / $totalPages",
                        style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                        color = MaterialTheme.colorScheme.onSurface,
                    )
                    EinkMonoButton(
                        label = ctr("下一页"),
                        onClick = { if (dialogPage + 1 < totalPages) dialogPage++ },
                        enabled = dialogPage + 1 < totalPages,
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

@Composable
internal fun EinkBottomNavBar(
    activeTab: EinkMainTab,
    onSelectTab: (EinkMainTab) -> Unit,
    modifier: Modifier = Modifier,
) {
    val colors = MaterialTheme.colorScheme
    Column(modifier = modifier.fillMaxWidth().background(colors.background)) {
        EinkDivider(thickness = 2.dp)
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .height(50.dp),
        ) {
            val tabs = EinkMainTab.entries
            for (index in tabs.indices) {
                val tab = tabs[index]
                val selected = tab == activeTab
                Column(
                    modifier = Modifier
                        .weight(1f)
                        .fillMaxHeight()
                        .background(if (selected) colors.primary else colors.surface)
                        .selectable(
                            selected = selected,
                            role = Role.Tab,
                            onClick = { onSelectTab(tab) },
                        ),
                ) {
                    Box(
                        modifier = Modifier
                            .fillMaxWidth()
                            .height(3.dp)
                            .background(if (selected) colors.primary else colors.surface),
                    )
                    Box(
                        modifier = Modifier
                            .fillMaxWidth()
                            .weight(1f),
                        contentAlignment = Alignment.Center,
                    ) {
                        Text(
                            text = ctr(tab.label),
                            style = MaterialTheme.typography.labelLarge.copy(
                                fontWeight = if (selected) FontWeight.Bold else FontWeight.Normal,
                            ),
                            color = if (selected) colors.onPrimary else colors.onSurface,
                            maxLines = 1,
                        )
                    }
                }
                if (index < tabs.size - 1) {
                    Box(
                        modifier = Modifier
                            .width(1.dp)
                            .fillMaxHeight()
                            .background(colors.outline),
                    )
                }
            }
        }
    }
}

@Composable
internal fun EinkShelfGridScreen(
    route: EinkRoute,
    origin: ServerOrigin,
    coverLoader: EinkCoverLoader,
    userId: String,
    coverVersion: String,
    prefs: EinkShelfPrefs,
    libraries: List<EinkLibrary>,
    headerTitle: String,
    tiles: List<EinkTileModel>,
    totalElements: Long,
    totalPages: Int,
    loading: Boolean,
    errorMessage: String?,
    showSearchDialog: Boolean,
    showJumpDialog: Boolean,
    showLibraryPicker: Boolean,
    onPageSizeMeasured: (Int) -> Unit,
    onSelectHomeView: (EinkHomeView) -> Unit,
    onSelectLibrary: (String?) -> Unit,
    onSelectSort: (EinkSeriesSort) -> Unit,
    onToggleMerge: (Boolean) -> Unit,
    onOpenSearchDialog: () -> Unit,
    onDismissSearchDialog: () -> Unit,
    onApplySearch: (String) -> Unit,
    onOpenJumpDialog: () -> Unit,
    onDismissJumpDialog: () -> Unit,
    onJumpPage: (Int) -> Unit,
    onOpenLibraryPicker: () -> Unit,
    onDismissLibraryPicker: () -> Unit,
    onPreviousPage: () -> Unit,
    onNextPage: () -> Unit,
    onRetry: () -> Unit,
    onBackSubPage: () -> Unit,
    onOpenSettings: () -> Unit,
    onSelectTab: (EinkMainTab) -> Unit,
    availableUpdateVersion: String? = null,
    coversReleased: Boolean = false,
    coverSessionEpoch: Int = 0,
    measureKey: Any = route,
    onToggleDarkMode: (() -> Unit)? = null,
    onOpenOfflineShelf: (() -> Unit)? = null,
) {
    val colors = MaterialTheme.colorScheme
    val activeTab = route.mainTab() ?: EinkMainTab.HOME
    val activeSearch = when (route) {
        is EinkRoute.Home -> route.search
        is EinkRoute.Libraries -> route.search
        is EinkRoute.Collections -> route.search
        is EinkRoute.CollectionDetail -> route.search
        is EinkRoute.ReadLists -> route.search
        is EinkRoute.ReadListDetail -> route.search
        is EinkRoute.History -> route.search
        is EinkRoute.SeriesDetail, EinkRoute.Settings, EinkRoute.OfflineShelf -> ""
    }
    val currentPage = route.currentPage()

    Column(
        modifier = Modifier
            .fillMaxSize()
            .background(colors.background),
    ) {
        // Section 1: Fixed Top Bar
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .background(colors.background)
                .padding(horizontal = 10.dp, vertical = 6.dp),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween,
            ) {
                Row(
                    modifier = Modifier.weight(1f),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    when (route) {
                        is EinkRoute.Home -> {
                            for (homeView in EinkHomeView.entries) {
                                EinkMonoChip(
                                    label = ctr(homeView.label),
                                    selected = route.view == homeView,
                                    onClick = { onSelectHomeView(homeView) },
                                )
                            }
                        }
                        is EinkRoute.CollectionDetail, is EinkRoute.ReadListDetail -> {
                            EinkMonoButton(label = "←", onClick = onBackSubPage)
                            Text(
                                text = headerTitle,
                                style = MaterialTheme.typography.titleMedium.copy(fontWeight = FontWeight.Bold),
                                color = colors.onBackground,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                        else -> {
                            Text(
                                text = headerTitle,
                                style = MaterialTheme.typography.titleMedium.copy(fontWeight = FontWeight.Bold),
                                color = colors.onBackground,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                    }
                }
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    if (onOpenOfflineShelf != null) {
                        EinkMonoButton(
                            label = ctr("离线"),
                            onClick = onOpenOfflineShelf,
                        )
                    }
                    if (onToggleDarkMode != null) {
                        EinkMonoButton(
                            label = if (prefs.darkMode) ctr("日间") else ctr("夜间"),
                            onClick = onToggleDarkMode,
                        )
                    }
                    EinkMonoButton(
                        label = if (activeSearch.isNotBlank()) ctr("搜索*") else ctr("搜索"),
                        onClick = onOpenSearchDialog,
                        filled = activeSearch.isNotBlank(),
                    )
                    EinkMonoButton(
                        label = if (!availableUpdateVersion.isNullOrBlank()) ctr("设置·新") else ctr("设置"),
                        onClick = onOpenSettings,
                    )
                }
            }

            // Library controls bar
            if (route is EinkRoute.Libraries) {
                if (libraries.size <= 6) {
                    val allEntries = ArrayList<Pair<String?, String>>(libraries.size + 1).apply {
                        add(null to ctr("全部"))
                        for (lib in libraries) {
                            add(lib.id to lib.name)
                        }
                    }
                    val perRow = 4
                    var idx = 0
                    while (idx < allEntries.size) {
                        val end = minOf(allEntries.size, idx + perRow)
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            horizontalArrangement = Arrangement.spacedBy(6.dp),
                        ) {
                            for (j in idx until end) {
                                val (libId, name) = allEntries[j]
                                EinkMonoChip(
                                    label = name,
                                    selected = route.libraryId == libId,
                                    onClick = { onSelectLibrary(libId) },
                                )
                            }
                        }
                        idx = end
                    }
                } else {
                    val selectedName = libraries.firstOrNull { it.id == route.libraryId }?.name ?: ctr("全部书库")
                    EinkMonoButton(
                        label = ctrf("书库：%s ▾", selectedName),
                        onClick = onOpenLibraryPicker,
                        modifier = Modifier.fillMaxWidth(),
                    )
                }

                // 4 sort pills + merge Bangumi toggle
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    for (sortOpt in EinkSeriesSort.entries) {
                        EinkMonoChip(
                            label = ctr(sortOpt.label),
                            selected = route.sort == sortOpt,
                            onClick = { onSelectSort(sortOpt) },
                            modifier = Modifier.weight(1f),
                        )
                    }
                }
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.Start,
                ) {
                    EinkMonoChip(
                        label = if (route.mergeBangumi) ctr("[✓] 合并同名") else ctr("[ ] 合并同名"),
                        selected = route.mergeBangumi,
                        onClick = { onToggleMerge(!route.mergeBangumi) },
                    )
                }
            }

            if (activeSearch.isNotBlank()) {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .border(1.dp, colors.outline)
                        .padding(horizontal = 8.dp, vertical = 4.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.SpaceBetween,
                ) {
                    Text(
                        text = ctrf("筛选：%s", activeSearch),
                        style = MaterialTheme.typography.bodySmall.copy(fontWeight = FontWeight.Bold),
                        color = colors.onBackground,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.weight(1f),
                    )
                    EinkMonoChip(
                        label = ctr("清除"),
                        selected = false,
                        onClick = { onApplySearch("") },
                    )
                }
            }
        }
        EinkDivider(thickness = 1.dp)

        // Section 2: Fixed non-scrolling integer grid container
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
            // mounted or epoch-invalidated shelf layer reports its own measured pageSize even when
            // container bounds match the previous layer, keeping the callback bound to that entry.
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
                            text = ctr("正在加载…"),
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
                        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                            EinkMonoButton(label = ctr("重试"), onClick = onRetry, filled = true)
                            if (onOpenOfflineShelf != null) {
                                EinkMonoButton(label = ctr("进入离线书架"), onClick = onOpenOfflineShelf)
                            }
                        }
                    }
                }
                tiles.isEmpty() -> {
                    Box(modifier = Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                        Text(
                            text = if (activeSearch.isNotBlank()) ctr("未找到匹配内容") else ctr("暂无内容"),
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
        )

        // Section 4: 5 Bottom Tabs
        EinkBottomNavBar(
            activeTab = activeTab,
            onSelectTab = onSelectTab,
        )
    }

    if (showSearchDialog) {
        EinkSearchDialog(
            initialQuery = activeSearch,
            onSearch = onApplySearch,
            onDismiss = onDismissSearchDialog,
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
    if (showLibraryPicker && route is EinkRoute.Libraries) {
        EinkLibraryPickerDialog(
            libraries = libraries,
            selectedLibraryId = route.libraryId,
            onSelect = { libId ->
                onDismissLibraryPicker()
                onSelectLibrary(libId)
            },
            onDismiss = onDismissLibraryPicker,
        )
    }
}
