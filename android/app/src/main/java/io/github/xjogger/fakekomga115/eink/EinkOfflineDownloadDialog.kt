// INVARIANT(§6.17)

package io.github.xjogger.fakekomga115.eink

import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.i18n.ctr
import io.github.xjogger.fakekomga115.i18n.ctrf
import io.github.xjogger.fakekomga115.offline.OfflineBatchPlanner
import io.github.xjogger.fakekomga115.offline.OfflineBatchPreset
import io.github.xjogger.fakekomga115.offline.OfflineBookManifest
import io.github.xjogger.fakekomga115.offline.OfflineDownloadRequest
import io.github.xjogger.fakekomga115.offline.OfflineDownloadStatus
import io.github.xjogger.fakekomga115.offline.OfflinePauseReason
import io.github.xjogger.fakekomga115.offline.OfflineQualityMode
import io.github.xjogger.fakekomga115.offline.OfflineQueueSnapshot
import io.github.xjogger.fakekomga115.offline.OfflineSettings
import io.github.xjogger.fakekomga115.offline.OfflineStorageStats

private const val CUSTOM_BOOKS_PER_PAGE = 5

/**
 * Pure monochrome zero-scroll batch offline download dialog (`3.2A`):
 * supports Entire Series, All Unread, Next 5 Unread, and paged Custom Multi-Select.
 */
@Composable
internal fun EinkOfflineBatchDownloadDialog(
    seriesTitle: String,
    candidates: List<OfflineDownloadRequest>,
    existingStatuses: Map<String, OfflineDownloadStatus>,
    loadingCandidates: Boolean,
    qualityMode: OfflineQualityMode,
    onEnqueuePreset: (OfflineBatchPreset) -> Unit,
    onDismiss: () -> Unit,
) {
    val colors = MaterialTheme.colorScheme
    var customMode by remember { mutableStateOf(false) }
    var customPage by remember { mutableIntStateOf(0) }
    var selectedIds by remember(candidates) { mutableStateOf<Set<String>>(emptySet()) }

    val entireCount = remember(candidates, existingStatuses) {
        OfflineBatchPlanner.selectBooks(candidates, OfflineBatchPreset.EntireSeries, existingStatuses).size
    }
    val unreadCount = remember(candidates, existingStatuses) {
        OfflineBatchPlanner.selectBooks(candidates, OfflineBatchPreset.AllUnread, existingStatuses).size
    }
    val next5Count = remember(candidates, existingStatuses) {
        OfflineBatchPlanner.selectBooks(candidates, OfflineBatchPreset.Next5Unread, existingStatuses).size
    }

    EinkDialog(
        onDismissRequest = onDismiss,
        title = if (customMode) ctr("自选离线下载") else ctr("批量离线下载"),
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
            Text(
                text = seriesTitle.ifBlank { ctr("作品详情") },
                style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.Bold),
                color = colors.onSurface,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            Text(
                text = ctrf("当前画质：%s", ctr(qualityMode.label)),
                style = MaterialTheme.typography.bodySmall,
                color = colors.onSurface,
            )

            if (loadingCandidates) {
                Text(
                    text = ctr("正在获取全部分卷列表…"),
                    style = MaterialTheme.typography.bodyMedium.copy(fontWeight = FontWeight.Bold),
                    color = colors.onSurface,
                )
            } else if (!customMode) {
                EinkMonoButton(
                    label = ctrf("下整部（待下载 %d 卷）", entireCount),
                    onClick = { onEnqueuePreset(OfflineBatchPreset.EntireSeries) },
                    enabled = entireCount > 0,
                    filled = entireCount > 0,
                    modifier = Modifier.fillMaxWidth(),
                )
                EinkMonoButton(
                    label = ctrf("下全部未读（%d 卷）", unreadCount),
                    onClick = { onEnqueuePreset(OfflineBatchPreset.AllUnread) },
                    enabled = unreadCount > 0,
                    modifier = Modifier.fillMaxWidth(),
                )
                EinkMonoButton(
                    label = ctrf("下后续 5 话（%d 卷）", next5Count),
                    onClick = { onEnqueuePreset(OfflineBatchPreset.Next5Unread) },
                    enabled = next5Count > 0,
                    modifier = Modifier.fillMaxWidth(),
                )
                EinkMonoButton(
                    label = ctr("自选分卷 / 分话"),
                    onClick = {
                        customPage = 0
                        customMode = true
                    },
                    enabled = entireCount > 0,
                    modifier = Modifier.fillMaxWidth(),
                )
                if (entireCount == 0) {
                    Text(
                        text = ctr("该作品所有分卷均已离线缓存。"),
                        style = MaterialTheme.typography.bodySmall.copy(fontWeight = FontWeight.Bold),
                        color = colors.onSurface,
                    )
                }
            } else {
                val eligible = remember(candidates, existingStatuses) {
                    OfflineBatchPlanner.selectBooks(candidates, OfflineBatchPreset.EntireSeries, existingStatuses)
                }
                val totalPages = ((eligible.size + CUSTOM_BOOKS_PER_PAGE - 1) / CUSTOM_BOOKS_PER_PAGE).coerceAtLeast(1)
                val safePage = customPage.coerceIn(0, totalPages - 1)
                val start = safePage * CUSTOM_BOOKS_PER_PAGE
                val end = minOf(eligible.size, start + CUSTOM_BOOKS_PER_PAGE)

                for (i in start until end) {
                    val book = eligible[i]
                    val checked = book.bookId in selectedIds
                    EinkMonoChip(
                        label = (if (checked) "[✓] " else "[ ] ") + book.bookTitle,
                        selected = checked,
                        onClick = {
                            selectedIds = if (checked) selectedIds - book.bookId else selectedIds + book.bookId
                        },
                        modifier = Modifier.fillMaxWidth(),
                    )
                }

                if (totalPages > 1) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.SpaceBetween,
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        EinkMonoButton(
                            label = ctr("上一页"),
                            onClick = { if (customPage > 0) customPage-- },
                            enabled = safePage > 0,
                        )
                        Text(
                            text = "${safePage + 1} / $totalPages",
                            style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
                            color = colors.onSurface,
                        )
                        EinkMonoButton(
                            label = ctr("下一页"),
                            onClick = { if (safePage + 1 < totalPages) customPage++ },
                            enabled = safePage + 1 < totalPages,
                        )
                    }
                }

                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    EinkMonoButton(
                        label = ctr("返回预设"),
                        onClick = { customMode = false },
                        modifier = Modifier.weight(1f),
                    )
                    EinkMonoButton(
                        label = ctrf("开始下载 (%d)", selectedIds.size),
                        onClick = { onEnqueuePreset(OfflineBatchPreset.CustomSelected(selectedIds)) },
                        enabled = selectedIds.isNotEmpty(),
                        filled = selectedIds.isNotEmpty(),
                        modifier = Modifier.weight(1.2f),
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

/** Single-volume offline action dialog (download / pause / resume / open offline / delete). */
@Composable
internal fun EinkOfflineBookActionDialog(
    bookTitle: String,
    manifest: OfflineBookManifest?,
    onStartDownload: () -> Unit,
    onPause: () -> Unit,
    onResume: () -> Unit,
    onOpenOffline: () -> Unit,
    onDelete: () -> Unit,
    onDismiss: () -> Unit,
) {
    val colors = MaterialTheme.colorScheme
    EinkDialog(
        onDismissRequest = onDismiss,
        title = ctr("单卷离线缓存"),
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
            Text(
                text = bookTitle,
                style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.Bold),
                color = colors.onSurface,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            if (manifest != null) {
                Text(
                    text = formatOfflineManifestStatusLine(manifest),
                    style = MaterialTheme.typography.bodySmall.copy(fontWeight = FontWeight.Bold),
                    color = colors.onSurface,
                )
            }
            when (manifest?.status) {
                null -> {
                    EinkMonoButton(
                        label = ctr("离线下载此卷"),
                        onClick = onStartDownload,
                        filled = true,
                        modifier = Modifier.fillMaxWidth(),
                    )
                }
                OfflineDownloadStatus.COMPLETED -> {
                    EinkMonoButton(
                        label = ctr("立即离线阅读"),
                        onClick = onOpenOffline,
                        filled = true,
                        modifier = Modifier.fillMaxWidth(),
                    )
                    EinkMonoButton(
                        label = ctr("删除本卷离线缓存"),
                        onClick = onDelete,
                        modifier = Modifier.fillMaxWidth(),
                    )
                }
                OfflineDownloadStatus.QUEUED, OfflineDownloadStatus.DOWNLOADING -> {
                    EinkMonoButton(
                        label = ctr("暂停下载"),
                        onClick = onPause,
                        modifier = Modifier.fillMaxWidth(),
                    )
                    EinkMonoButton(
                        label = ctr("取消并删除缓存"),
                        onClick = onDelete,
                        modifier = Modifier.fillMaxWidth(),
                    )
                }
                OfflineDownloadStatus.PAUSED, OfflineDownloadStatus.FAILED -> {
                    EinkMonoButton(
                        label = ctr("继续离线下载"),
                        onClick = onResume,
                        filled = true,
                        modifier = Modifier.fillMaxWidth(),
                    )
                    EinkMonoButton(
                        label = ctr("删除本卷离线缓存"),
                        onClick = onDelete,
                        modifier = Modifier.fillMaxWidth(),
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

/**
 * Pure monochrome offline storage & download preferences dialog reachable from E-Ink Settings
 * and E-Ink Offline Bookshelf.
 */
@Composable
internal fun EinkOfflineSettingsDialog(
    settings: OfflineSettings,
    stats: OfflineStorageStats,
    queueSnapshot: OfflineQueueSnapshot,
    feedbackMessage: String?,
    onQualityChange: (OfflineQualityMode) -> Unit,
    onWifiOnlyChange: (Boolean) -> Unit,
    onAutoDeleteChange: (Boolean) -> Unit,
    onMinFreeStorageChange: (Int) -> Unit,
    onPauseAll: () -> Unit,
    onResumeAll: () -> Unit,
    onDeleteCompleted: () -> Unit,
    onClearScope: () -> Unit,
    onOpenOfflineShelf: (() -> Unit)?,
    onDismiss: () -> Unit,
) {
    val colors = MaterialTheme.colorScheme
    var confirmClearScope by remember { mutableStateOf(false) }

    EinkDialog(
        onDismissRequest = onDismiss,
        title = ctr("离线缓存与下载设置"),
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
            EinkInfoBox {
                EinkKeyValueRow(
                    label = ctr("已缓存"),
                    value = ctrf(
                        "%1\$d 部 · %2\$d 卷（%3\$s）",
                        stats.seriesCount,
                        stats.completedBookCount,
                        formatByteSize(stats.totalBytes),
                    ),
                )
                EinkKeyValueRow(
                    label = ctr("可用空间"),
                    value = formatByteSize(stats.availableDiskBytes),
                )
                if (queueSnapshot.downloadingCount > 0 || queueSnapshot.queuedCount > 0 || queueSnapshot.pausedCount > 0) {
                    EinkKeyValueRow(
                        label = ctr("下载队列"),
                        value = ctrf(
                            "进行中 %1\$d · 等待 %2\$d · 暂停 %3\$d",
                            queueSnapshot.downloadingCount,
                            queueSnapshot.queuedCount,
                            queueSnapshot.pausedCount,
                        ),
                    )
                }
            }

            Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                EinkSettingSectionLabel(ctr("离线清晰度档位"))
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    for (mode in OfflineQualityMode.entries) {
                        EinkMonoChip(
                            label = ctr(mode.label),
                            selected = settings.qualityMode == mode,
                            onClick = { onQualityChange(mode) },
                            modifier = Modifier.weight(1f),
                        )
                    }
                }
            }

            EinkToggleRow(
                label = ctr("仅 Wi-Fi 下载"),
                checked = settings.wifiOnly,
                onToggle = { onWifiOnlyChange(!settings.wifiOnly) },
            )
            EinkToggleRow(
                label = ctr("读完自动删该卷离线缓存"),
                checked = settings.autoDeleteCompleted,
                onToggle = { onAutoDeleteChange(!settings.autoDeleteCompleted) },
            )

            Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                EinkSettingSectionLabel(ctr("存储剩余空间保护下限"))
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    for (mb in OfflineSettings.PRESET_STORAGE_FLOOR_OPTIONS_MB) {
                        val label = if (mb >= 1024) "${mb / 1024} GB" else "$mb MB"
                        EinkMonoChip(
                            label = label,
                            selected = settings.minFreeStorageMb == mb,
                            onClick = { onMinFreeStorageChange(mb) },
                            modifier = Modifier.weight(1f),
                        )
                    }
                }
            }

            if (queueSnapshot.downloadingCount > 0 || queueSnapshot.queuedCount > 0 || queueSnapshot.pausedCount > 0) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    EinkMonoButton(
                        label = ctr("全部暂停"),
                        onClick = onPauseAll,
                        enabled = queueSnapshot.downloadingCount > 0 || queueSnapshot.queuedCount > 0,
                        modifier = Modifier.weight(1f),
                    )
                    EinkMonoButton(
                        label = ctr("全部继续"),
                        onClick = onResumeAll,
                        enabled = queueSnapshot.pausedCount > 0 || queueSnapshot.failedCount > 0 ||
                            (!queueSnapshot.isRunning && queueSnapshot.queuedCount > 0),
                        modifier = Modifier.weight(1f),
                    )
                }
            }

            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                EinkMonoButton(
                    label = ctr("清理已读缓存"),
                    onClick = onDeleteCompleted,
                    modifier = Modifier.weight(1f),
                )
                if (!confirmClearScope) {
                    EinkMonoButton(
                        label = ctr("清空本账号缓存"),
                        onClick = { confirmClearScope = true },
                        enabled = stats.bookCount > 0,
                        modifier = Modifier.weight(1f),
                    )
                } else {
                    EinkMonoButton(
                        label = ctr("确认清空"),
                        onClick = {
                            confirmClearScope = false
                            onClearScope()
                        },
                        filled = true,
                        modifier = Modifier.weight(1f),
                    )
                }
            }

            if (!feedbackMessage.isNullOrBlank()) {
                Text(
                    text = feedbackMessage,
                    style = MaterialTheme.typography.bodySmall.copy(fontWeight = FontWeight.Bold),
                    color = colors.onSurface,
                    modifier = Modifier
                        .fillMaxWidth()
                        .border(1.dp, colors.outline)
                        .padding(6.dp),
                )
            }

            Spacer(modifier = Modifier.height(2.dp))
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                if (onOpenOfflineShelf != null) {
                    EinkMonoButton(
                        label = ctr("进入离线书架"),
                        onClick = onOpenOfflineShelf,
                        modifier = Modifier.weight(1f),
                    )
                }
                EinkMonoButton(
                    label = ctr("关闭"),
                    onClick = onDismiss,
                    filled = true,
                    modifier = Modifier.weight(1f),
                )
            }
        }
    }
}

internal fun formatOfflineManifestStatusLine(manifest: OfflineBookManifest): String {
    val sizeText = formatByteSize(manifest.bytesOnDisk)
    return when (manifest.status) {
        OfflineDownloadStatus.COMPLETED -> {
            if (manifest.readCompleted) {
                AppStrings.trf("已离线 · 已读 · %s", sizeText)
            } else if (manifest.lastReadPage > 0 && manifest.totalPages > 0) {
                AppStrings.trf("已离线 · 第 %1\$d/%2\$d 页 · %3\$s", manifest.lastReadPage, manifest.totalPages, sizeText)
            } else {
                AppStrings.trf("已离线 · %1\$d 页 · %2\$s", manifest.totalPages, sizeText)
            }
        }
        OfflineDownloadStatus.DOWNLOADING ->
            AppStrings.trf("下载中 %1\$d/%2\$d 页 · %3\$s", manifest.downloadedPages, manifest.totalPages, sizeText)
        OfflineDownloadStatus.QUEUED -> AppStrings.tr("等待下载…")
        OfflineDownloadStatus.PAUSED -> when (manifest.pauseReason) {
            OfflinePauseReason.WIFI_ONLY -> AppStrings.tr("已暂停（等待 Wi-Fi）")
            OfflinePauseReason.NETWORK_LOST -> AppStrings.tr("已暂停（等待网络连接）")
            OfflinePauseReason.LOW_STORAGE -> AppStrings.tr("已暂停（存储空间不足）")
            OfflinePauseReason.FGS_TIMEOUT -> AppStrings.tr("已暂停（后台时长达上限）")
            else -> AppStrings.tr("已暂停")
        }
        OfflineDownloadStatus.FAILED ->
            AppStrings.trf("下载失败：%s", manifest.errorMessage.ifBlank { AppStrings.tr("请重试") })
    }
}

internal fun formatCompactOfflineBadge(manifest: OfflineBookManifest?): Pair<String, Boolean> {
    if (manifest == null) return "↓" to false
    return when (manifest.status) {
        OfflineDownloadStatus.COMPLETED -> AppStrings.tr("离线") to true
        OfflineDownloadStatus.DOWNLOADING ->
            if (manifest.totalPages > 0) "${manifest.downloadedPages}/${manifest.totalPages}" to false
            else "…" to false
        OfflineDownloadStatus.QUEUED -> AppStrings.tr("队列") to false
        OfflineDownloadStatus.PAUSED -> AppStrings.tr("暂停") to false
        OfflineDownloadStatus.FAILED -> AppStrings.tr("失败") to false
    }
}
