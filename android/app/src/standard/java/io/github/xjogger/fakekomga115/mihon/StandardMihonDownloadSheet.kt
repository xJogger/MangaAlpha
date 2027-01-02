// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Checkbox
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.offline.OfflineBatchPlanner
import io.github.xjogger.fakekomga115.offline.OfflineBatchPreset
import io.github.xjogger.fakekomga115.offline.OfflineBookManifest
import io.github.xjogger.fakekomga115.offline.OfflineDownloadRequest
import io.github.xjogger.fakekomga115.offline.OfflineDownloadStatus
import io.github.xjogger.fakekomga115.offline.OfflineQualityMode

/**
 * `#33 3.2A` batch offline download sheet supporting all 4 presets:
 * Entire Series, All Unread, Next 5 Unread, and Custom Selection (including `#25` virtual chapters).
 */
@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
internal fun StandardMihonDownloadSheet(
    seriesTitle: String,
    candidates: List<OfflineDownloadRequest>,
    existingStatuses: Map<String, OfflineDownloadStatus>,
    loadingCandidates: Boolean,
    qualityMode: OfflineQualityMode,
    onEnqueuePreset: (OfflineBatchPreset) -> Unit,
    onDismiss: () -> Unit,
) {
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    var customMode by remember { mutableStateOf(false) }
    var selectedIds by remember(candidates) { mutableStateOf(emptySet<String>()) }

    val entireCount = remember(candidates, existingStatuses) {
        OfflineBatchPlanner.selectBooks(candidates, OfflineBatchPreset.EntireSeries, existingStatuses).size
    }
    val unreadCount = remember(candidates, existingStatuses) {
        OfflineBatchPlanner.selectBooks(candidates, OfflineBatchPreset.AllUnread, existingStatuses).size
    }
    val next5Count = remember(candidates, existingStatuses) {
        OfflineBatchPlanner.selectBooks(candidates, OfflineBatchPreset.Next5Unread, existingStatuses).size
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
            Text(
                text = mtr(MihonText.BATCH_DOWNLOAD),
                style = MaterialTheme.typography.titleLarge.copy(fontWeight = FontWeight.Bold),
            )
            Text(
                text = "$seriesTitle · ${mtr(qualityMode.label)}",
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )

            if (loadingCandidates && candidates.isEmpty()) {
                Row(
                    modifier = Modifier.fillMaxWidth().padding(vertical = 24.dp),
                    horizontalArrangement = Arrangement.Center,
                ) {
                    CircularProgressIndicator()
                }
            } else if (!customMode) {
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    Button(
                        onClick = { onEnqueuePreset(OfflineBatchPreset.EntireSeries) },
                        enabled = entireCount > 0,
                    ) {
                        Text("${mtr(MihonText.DOWNLOAD_ALL)} ($entireCount)")
                    }
                    OutlinedButton(
                        onClick = { onEnqueuePreset(OfflineBatchPreset.AllUnread) },
                        enabled = unreadCount > 0,
                    ) {
                        Text("${mtr(MihonText.DOWNLOAD_UNREAD)} ($unreadCount)")
                    }
                    OutlinedButton(
                        onClick = { onEnqueuePreset(OfflineBatchPreset.Next5Unread) },
                        enabled = next5Count > 0,
                    ) {
                        Text("${mtr(MihonText.DOWNLOAD_NEXT_5)} ($next5Count)")
                    }
                    OutlinedButton(
                        onClick = { customMode = true },
                        enabled = entireCount > 0,
                    ) {
                        Text(mtr(MihonText.CUSTOM_SELECT))
                    }
                }
            } else {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.SpaceBetween,
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    TextButton(onClick = { customMode = false }) { Text(mtr(MihonText.BACK)) }
                    Row(horizontalArrangement = Arrangement.spacedBy(4.dp)) {
                        TextButton(onClick = {
                            selectedIds = candidates
                                .filter { existingStatuses[it.bookId] != OfflineDownloadStatus.COMPLETED }
                                .map { it.bookId }
                                .toSet()
                        }) { Text(mtr(MihonText.SELECT_ALL)) }
                        TextButton(onClick = { selectedIds = emptySet() }) { Text(mtr(MihonText.CLEAR)) }
                    }
                }
                HorizontalDivider()
                LazyColumn(modifier = Modifier.fillMaxWidth().heightIn(max = 320.dp)) {
                    items(candidates, key = { it.bookId }) { item ->
                        val completed = existingStatuses[item.bookId] == OfflineDownloadStatus.COMPLETED
                        val checked = completed || item.bookId in selectedIds
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clickable(enabled = !completed) {
                                    selectedIds = if (item.bookId in selectedIds) {
                                        selectedIds - item.bookId
                                    } else {
                                        selectedIds + item.bookId
                                    }
                                }
                                .padding(vertical = 6.dp),
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            Checkbox(
                                checked = checked,
                                enabled = !completed,
                                onCheckedChange = { isChecked ->
                                    if (!completed) {
                                        selectedIds = if (isChecked) selectedIds + item.bookId else selectedIds - item.bookId
                                    }
                                },
                            )
                            Column(modifier = Modifier.weight(1f)) {
                                Text(
                                    text = item.bookTitle,
                                    style = MaterialTheme.typography.bodyMedium,
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis,
                                )
                                val subtitle = when {
                                    completed -> mtr(MihonText.DOWNLOADS)
                                    item.readCompleted -> mtr(MihonText.COMPLETED)
                                    item.pagesCountHint > 0 -> "${item.pagesCountHint}P"
                                    else -> ""
                                }
                                if (subtitle.isNotEmpty()) {
                                    Text(
                                        text = subtitle,
                                        style = MaterialTheme.typography.labelSmall,
                                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                                    )
                                }
                            }
                        }
                    }
                }
                Button(
                    onClick = { onEnqueuePreset(OfflineBatchPreset.CustomSelected(selectedIds)) },
                    enabled = selectedIds.isNotEmpty(),
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    Text(mtrf(MihonText.DOWNLOAD_SELECTED, selectedIds.size))
                }
            }
        }
    }
}

@Composable
internal fun SingleBookOfflineActionDialog(
    book: MihonBook,
    manifest: OfflineBookManifest?,
    onDownload: () -> Unit,
    onPause: () -> Unit,
    onResume: () -> Unit,
    onOpenOffline: () -> Unit,
    onDelete: () -> Unit,
    onDismiss: () -> Unit,
) {
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(book.title, maxLines = 2, overflow = TextOverflow.Ellipsis) },
        text = {
            val statusLine = when (manifest?.status) {
                OfflineDownloadStatus.COMPLETED -> "${mtr(MihonText.DOWNLOADS)} · ${formatMihonBytes(manifest.bytesOnDisk)}"
                OfflineDownloadStatus.DOWNLOADING, OfflineDownloadStatus.QUEUED -> "${manifest.downloadedPages}/${manifest.totalPages}"
                OfflineDownloadStatus.PAUSED -> mtr(MihonText.PAUSED)
                OfflineDownloadStatus.FAILED -> manifest.errorMessage.ifBlank { mtr(MihonText.DOWNLOAD_FAILED) }
                null -> mtr(MihonText.NOT_CACHED_YET)
            }
            Text(statusLine)
        },
        confirmButton = {
            when (manifest?.status) {
                OfflineDownloadStatus.COMPLETED -> TextButton(onClick = onOpenOffline) { Text(mtr(MihonText.READ_OFFLINE)) }
                OfflineDownloadStatus.DOWNLOADING, OfflineDownloadStatus.QUEUED -> TextButton(onClick = onPause) { Text(mtr(MihonText.PAUSE)) }
                OfflineDownloadStatus.PAUSED, OfflineDownloadStatus.FAILED -> TextButton(onClick = onResume) { Text(mtr(MihonText.RESUME)) }
                null -> TextButton(onClick = onDownload) { Text(mtr(MihonText.DOWNLOAD)) }
            }
        },
        dismissButton = {
            if (manifest != null) {
                TextButton(onClick = onDelete) { Text(mtr(MihonText.DELETE), color = MaterialTheme.colorScheme.error) }
            } else {
                TextButton(onClick = onDismiss) { Text(mtr(MihonText.CANCEL)) }
            }
        },
    )
}
