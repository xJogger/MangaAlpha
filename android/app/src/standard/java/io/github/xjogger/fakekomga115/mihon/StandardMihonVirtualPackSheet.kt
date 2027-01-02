// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.grid.GridCells
import androidx.compose.foundation.lazy.grid.LazyVerticalGrid
import androidx.compose.foundation.lazy.grid.itemsIndexed
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.offline.OfflineBookManifest
import io.github.xjogger.fakekomga115.offline.OfflineDownloadStatus

/**
 * `#25 4.1A` Case 2 drawer sheet for a multi-chapter virtual pack embedded inside a mixed series.
 * Pins `[▶ 继续阅读：第 X 话]` at the top, provides `1-50话 | 51-100话...` jump capsules, and
 * renders a compact chapter grid with per-chapter `#33` offline download controls.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
internal fun StandardMihonVirtualPackSheet(
    packBook: MihonBook,
    chapters: List<MihonBook>,
    loading: Boolean,
    error: String?,
    offlineStatusMap: Map<String, OfflineBookManifest>,
    onOpenChapter: (MihonBook) -> Unit,
    onChapterDownloadAction: (MihonBook, OfflineBookManifest?) -> Unit,
    onBatchDownloadPack: (List<MihonBook>) -> Unit,
    onDismiss: () -> Unit,
) {
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    val slices = remember(chapters.size) { VirtualPackLayoutHelper.buildChapterRangeSlices(chapters.size) }
    var selectedSliceIdx by remember(packBook.id, slices.size) { mutableIntStateOf(0) }
    val safeSlice = slices.getOrNull(selectedSliceIdx)
    val visibleChapters = if (safeSlice != null) {
        chapters.subList(safeSlice.startIndex, safeSlice.endExclusive)
    } else {
        chapters
    }
    val resumeChapter = remember(chapters, packBook.virtualResumeChapterId) {
        VirtualPackLayoutHelper.resolvePackResumeChapter(chapters, packBook.virtualResumeChapterId)
    }

    ModalBottomSheet(
        onDismissRequest = onDismiss,
        sheetState = sheetState,
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = 16.dp)
                .padding(bottom = 20.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Icon(StandardMihonIcons.Layers, contentDescription = null, tint = MaterialTheme.colorScheme.primary)
                Column(modifier = Modifier.weight(1f)) {
                    Text(
                        text = packBook.title,
                        style = MaterialTheme.typography.titleMedium.copy(fontWeight = FontWeight.Bold),
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    Text(
                        text = mtrf(
                            MihonText.MIXED_PACK_BADGE,
                            packBook.virtualChapterCount.coerceAtLeast(chapters.size),
                            packBook.virtualChaptersReadCount,
                        ),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                if (chapters.isNotEmpty()) {
                    IconButton(onClick = { onBatchDownloadPack(chapters) }) {
                        Icon(StandardMihonIcons.Download, contentDescription = mtr(MihonText.BATCH_DOWNLOAD))
                    }
                }
            }

            if (resumeChapter != null) {
                Button(
                    onClick = { onOpenChapter(resumeChapter) },
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    Icon(StandardMihonIcons.Play, contentDescription = null, modifier = Modifier.size(18.dp))
                    Spacer(Modifier.size(8.dp))
                    Text(
                        text = mtrf(MihonText.CONTINUE_CHAPTER, resumeChapter.title),
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }

            if (slices.size > 1) {
                LazyRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    items(slices, key = { it.index }) { slice ->
                        FilterChip(
                            selected = slice.index == selectedSliceIdx,
                            onClick = { selectedSliceIdx = slice.index },
                            label = { Text(mtrf(MihonText.CHAPTER_RANGE, slice.displayStart, slice.displayEnd)) },
                        )
                    }
                }
            }

            when {
                loading -> {
                    Box(modifier = Modifier.fillMaxWidth().height(160.dp), contentAlignment = Alignment.Center) {
                        CircularProgressIndicator()
                    }
                }
                !error.isNullOrBlank() -> {
                    Text(error, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodyMedium)
                }
                visibleChapters.isEmpty() -> {
                    Text(mtr(MihonText.EMPTY_STATE), color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
                else -> {
                    LazyVerticalGrid(
                        columns = GridCells.Adaptive(minSize = 148.dp),
                        modifier = Modifier.fillMaxWidth().heightIn(max = 380.dp),
                        contentPadding = PaddingValues(vertical = 4.dp),
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        itemsIndexed(visibleChapters, key = { _, ch -> ch.id }) { _, ch ->
                            val manifest = offlineStatusMap[ch.id]
                            val isResume = resumeChapter?.id == ch.id
                            Surface(
                                shape = RoundedCornerShape(10.dp),
                                color = when {
                                    isResume -> MaterialTheme.colorScheme.primaryContainer
                                    ch.readCompleted -> MaterialTheme.colorScheme.surfaceContainerLowest
                                    else -> MaterialTheme.colorScheme.surfaceContainerLow
                                },
                                border = BorderStroke(
                                    1.dp,
                                    if (isResume) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.outlineVariant,
                                ),
                                modifier = Modifier.clickable { onOpenChapter(ch) },
                            ) {
                                Row(
                                    modifier = Modifier.fillMaxWidth().padding(horizontal = 10.dp, vertical = 8.dp),
                                    verticalAlignment = Alignment.CenterVertically,
                                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                                ) {
                                    Column(modifier = Modifier.weight(1f)) {
                                        Text(
                                            text = ch.title,
                                            style = MaterialTheme.typography.bodySmall.copy(
                                                fontWeight = if (isResume) FontWeight.Bold else FontWeight.Medium,
                                            ),
                                            color = if (ch.readCompleted) {
                                                MaterialTheme.colorScheme.onSurfaceVariant
                                            } else {
                                                MaterialTheme.colorScheme.onSurface
                                            },
                                            maxLines = 1,
                                            overflow = TextOverflow.Ellipsis,
                                        )
                                        val sub = when {
                                            ch.readCompleted -> mtr(MihonText.COMPLETED)
                                            ch.readPage > 0 -> mtrf(MihonText.PAGE_OF_TOTAL, ch.readPage, ch.pagesCount.coerceAtLeast(1))
                                            ch.pagesCount > 0 -> "${ch.pagesCount}P"
                                            else -> ""
                                        }
                                        if (sub.isNotEmpty()) {
                                            Text(
                                                text = sub,
                                                style = MaterialTheme.typography.labelSmall,
                                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                                                maxLines = 1,
                                            )
                                        }
                                    }
                                    CompactOfflineActionIcon(
                                        manifest = manifest,
                                        onClick = { onChapterDownloadAction(ch, manifest) },
                                    )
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
internal fun CompactOfflineActionIcon(
    manifest: OfflineBookManifest?,
    onClick: () -> Unit,
) {
    IconButton(onClick = onClick, modifier = Modifier.size(32.dp)) {
        when (manifest?.status) {
            OfflineDownloadStatus.COMPLETED -> Icon(
                StandardMihonIcons.DownloadDone,
                contentDescription = mtr(MihonText.DOWNLOADS),
                tint = MaterialTheme.colorScheme.tertiary,
                modifier = Modifier.size(18.dp),
            )
            OfflineDownloadStatus.DOWNLOADING, OfflineDownloadStatus.QUEUED -> {
                val progress = if (manifest.totalPages > 0) {
                    (manifest.downloadedPages.toFloat() / manifest.totalPages.toFloat()).coerceIn(0f, 1f)
                } else {
                    0f
                }
                CircularProgressIndicator(
                    progress = { progress.coerceAtLeast(0.08f) },
                    modifier = Modifier.size(18.dp),
                    strokeWidth = 2.dp,
                )
            }
            OfflineDownloadStatus.PAUSED, OfflineDownloadStatus.FAILED -> Icon(
                StandardMihonIcons.Play,
                contentDescription = mtr(MihonText.RESUME),
                tint = MaterialTheme.colorScheme.error,
                modifier = Modifier.size(18.dp),
            )
            null -> Icon(
                StandardMihonIcons.Download,
                contentDescription = mtr(MihonText.BATCH_DOWNLOAD),
                tint = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.size(18.dp),
            )
        }
    }
}
