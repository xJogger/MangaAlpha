// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.Checkbox
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Switch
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
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.BuildConfig
import io.github.xjogger.fakekomga115.i18n.AppLanguageRegistry
import io.github.xjogger.fakekomga115.i18n.LocalAppLanguage
import io.github.xjogger.fakekomga115.offline.OfflineQualityMode
import io.github.xjogger.fakekomga115.offline.OfflineQueueSnapshot
import io.github.xjogger.fakekomga115.offline.OfflineSettings
import io.github.xjogger.fakekomga115.offline.OfflineStorageStats

internal data class LocalServerUiState(
    val isLocalMode: Boolean = false,
    val running: Boolean = false,
    val statusText: String = "",
    val lanEnabled: Boolean = false,
    val lanPort: Int = 25600,
    val lanActive: Boolean = false,
    val lanUrls: List<String> = emptyList(),
    val lanError: String = "",
)

internal data class UpdateUiState(
    val checking: Boolean = false,
    val downloading: Boolean = false,
    val progressPercent: Int = 0,
    val availableVersion: String? = null,
    val statusMessage: String = "",
)

/**
 * Tab 4: Settings (`MA-P04`).
 * Includes server & logout (keep/clear offline choice), embedded Go server + SAF + LAN,
 * zero-relogin `/admin` & `/account` cards (`2.2A`), appearance/AMOLED/language/grid/NSFW/hidden libs,
 * reading history, `#33` offline storage controls, E-Ink mode switch (`UD-04`), and updates.
 */
@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
internal fun StandardMihonSettingsScreen(
    serverUrl: String,
    authStatus: MihonAuthStatus?,
    accountProfile: MihonAccountProfile?,
    mihonSettings: StandardMihonSettings,
    offlineSettings: OfflineSettings,
    offlineStats: OfflineStorageStats,
    offlineQueue: OfflineQueueSnapshot,
    localServer: LocalServerUiState,
    updateState: UpdateUiState,
    onSwitchServer: () -> Unit,
    onLogout: (clearOfflineCache: Boolean) -> Unit,
    onStartLocalServer: () -> Unit,
    onStopLocalServer: () -> Unit,
    onPickSafFolder: () -> Unit,
    onOpenAdminWithSafFolder: (String) -> Unit,
    onToggleLan: (enabled: Boolean, port: Int) -> Unit,
    onCopyLanUrl: (String) -> Unit,
    onOpenAdminWeb: (String) -> Unit,
    onThemeModeChange: (MihonThemeMode) -> Unit,
    onAmoledChange: (Boolean) -> Unit,
    onLanguageChange: (String) -> Unit,
    onGridDensityChange: (MihonGridDensity) -> Unit,
    onLowBandwidthChange: (Boolean) -> Unit,
    onShowNsfwChange: (Boolean) -> Unit,
    onHiddenLibrariesSave: (List<String>) -> Unit,
    onOpenHistory: () -> Unit,
    onOfflineQualityChange: (OfflineQualityMode) -> Unit,
    onOfflineWifiOnlyChange: (Boolean) -> Unit,
    onOfflineAutoDeleteChange: (Boolean) -> Unit,
    onOfflineStorageFloorChange: (Int) -> Unit,
    onClearReadOffline: () -> Unit,
    onPauseAllOffline: () -> Unit,
    onResumeAllOffline: () -> Unit,
    onOpenOfflineShelf: () -> Unit,
    onSwitchToEink: () -> Unit,
    onCheckUpdate: () -> Unit,
    onInstallUpdate: () -> Unit,
) {
    var showLogoutDialog by remember { mutableStateOf(false) }
    var showHiddenLibsDialog by remember { mutableStateOf(false) }
    var lanPortText by remember(localServer.lanPort) { mutableStateOf(localServer.lanPort.toString()) }
    val currentLang = LocalAppLanguage.current
    val supportedLocales = remember { AppLanguageRegistry.supportedLocales() }

    Column(modifier = Modifier.fillMaxSize()) {
        TopAppBar(
            title = { Text(mtr(MihonText.SETTINGS), style = MaterialTheme.typography.titleLarge.copy(fontWeight = FontWeight.Bold)) },
            colors = TopAppBarDefaults.topAppBarColors(containerColor = MaterialTheme.colorScheme.surface),
        )

        LazyColumn(
            modifier = Modifier.fillMaxSize(),
            contentPadding = PaddingValues(16.dp),
            verticalArrangement = Arrangement.spacedBy(14.dp),
        ) {
            // 1. Server & Connection
            item(key = "sec_server") {
                SettingsCard(title = mtr(MihonText.SERVER_CONNECTION_SECTION)) {
                    Text(
                        text = if (localServer.isLocalMode) mtr(MihonText.EMBEDDED_LOCAL_LABEL) else serverUrl.ifBlank { "—" },
                        style = MaterialTheme.typography.bodyMedium.copy(fontWeight = FontWeight.Medium),
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    authStatus?.let { auth ->
                        val roleLabel = if (auth.isAdmin) "Admin" else "Reader"
                        Text(
                            text = "${auth.username} ($roleLabel)",
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                    Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        OutlinedButton(onClick = onSwitchServer) { Text(mtr(MihonText.SWITCH_SERVER)) }
                        if (authStatus?.authenticated == true) {
                            OutlinedButton(onClick = { showLogoutDialog = true }) { Text(mtr(MihonText.SIGN_OUT)) }
                        }
                    }
                }
            }

            // 2. Zero-relogin /admin & /account direct cards (2.2A)
            if (authStatus?.authenticated == true && serverUrl.isNotBlank()) {
                item(key = "sec_admin_webview") {
                    SettingsCard(title = mtr(MihonText.ADMIN_AND_ACCOUNT)) {
                        SettingsNavCardRow(
                            icon = StandardMihonIcons.AdminPanel,
                            title = mtr(MihonText.SERVER_ADMIN_PANEL),
                            subtitle = if (authStatus.isAdmin) {
                                mtr(MihonText.SERVER_ADMIN_DESC)
                            } else {
                                mtr(MihonText.ADMIN_ROLE_REQUIRED)
                            },
                            enabled = authStatus.isAdmin,
                            onClick = { onOpenAdminWeb(AdminWebViewActivity.PATH_ADMIN) },
                        )
                        HorizontalDivider()
                        SettingsNavCardRow(
                            icon = StandardMihonIcons.Account,
                            title = mtr(MihonText.ACCOUNT_KOBO_SETTINGS),
                            subtitle = mtr(MihonText.ACCOUNT_KOBO_DESC),
                            enabled = true,
                            onClick = { onOpenAdminWeb(AdminWebViewActivity.PATH_ACCOUNT) },
                        )
                    }
                }
            }

            // 3. Embedded Go Server + SAF + LAN
            item(key = "sec_local_server") {
                SettingsCard(title = mtr(MihonText.EMBEDDED_SERVER_SECTION)) {
                    if (localServer.statusText.isNotBlank()) {
                        Text(localServer.statusText, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                    FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                        if (!localServer.isLocalMode || !localServer.running) {
                            Button(onClick = onStartLocalServer) { Text(mtr(MihonText.START_EMBEDDED_SERVER)) }
                        } else {
                            OutlinedButton(onClick = onStopLocalServer) { Text(mtr(MihonText.STOP_SERVICE)) }
                        }
                        if (localServer.isLocalMode) {
                            OutlinedButton(onClick = onPickSafFolder) {
                                Icon(StandardMihonIcons.Folder, contentDescription = null, modifier = Modifier.size(16.dp))
                                Spacer(Modifier.size(6.dp))
                                Text(mtr(MihonText.PICK_SAF_FOLDER))
                            }
                        }
                    }
                    if (localServer.isLocalMode && mihonSettings.safFolders.isNotEmpty()) {
                        Text(
                            text = "${mtr(MihonText.AUTHORIZED_FOLDERS)} (${mihonSettings.safFolders.size})",
                            style = MaterialTheme.typography.labelSmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                        if (authStatus?.isAdmin == true) {
                            TextButton(onClick = { onOpenAdminWithSafFolder(mihonSettings.safFolders.first()) }) {
                                Text(mtr(MihonText.ADD_IN_ADMIN))
                            }
                        }
                    }
                    if (localServer.isLocalMode) {
                        HorizontalDivider()
                        SettingsSwitchRow(
                            title = mtr(MihonText.LAN_SHARING),
                            checked = localServer.lanEnabled,
                            onCheckedChange = { checked ->
                                val port = lanPortText.toIntOrNull() ?: localServer.lanPort
                                onToggleLan(checked, port)
                            },
                        )
                        Row(
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(8.dp),
                        ) {
                            OutlinedTextField(
                                value = lanPortText,
                                onValueChange = { lanPortText = it.filter(Char::isDigit).take(5) },
                                label = { Text(mtr(MihonText.PORT)) },
                                singleLine = true,
                                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Number),
                                modifier = Modifier.weight(1f),
                            )
                            OutlinedButton(onClick = {
                                val port = lanPortText.toIntOrNull() ?: localServer.lanPort
                                onToggleLan(localServer.lanEnabled, port)
                            }) { Text(mtr(MihonText.APPLY)) }
                        }
                        if (localServer.lanError.isNotBlank()) {
                            Text(localServer.lanError, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
                        }
                        localServer.lanUrls.forEach { url ->
                            TextButton(onClick = { onCopyLanUrl(url) }) { Text(url) }
                        }
                    }
                }
            }

            // 4. Appearance & Reading Experience
            item(key = "sec_appearance") {
                SettingsCard(title = mtr(MihonText.APPEARANCE_SECTION)) {
                    Text(mtr(MihonText.THEME_MODE), style = MaterialTheme.typography.labelLarge)
                    FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        val themeLabels = listOf(
                            MihonThemeMode.SYSTEM to mtr(MihonText.THEME_SYSTEM),
                            MihonThemeMode.LIGHT to mtr(MihonText.THEME_LIGHT),
                            MihonThemeMode.DARK to mtr(MihonText.THEME_DARK),
                        )
                        themeLabels.forEach { (mode, label) ->
                            FilterChip(
                                selected = mihonSettings.themeMode == mode,
                                onClick = { onThemeModeChange(mode) },
                                label = { Text(label) },
                            )
                        }
                    }
                    SettingsSwitchRow(
                        title = mtr(MihonText.PURE_BLACK_AMOLED),
                        checked = mihonSettings.amoledPureBlack,
                        onCheckedChange = onAmoledChange,
                    )
                    HorizontalDivider()
                    Text(mtr(MihonText.UI_LANGUAGE), style = MaterialTheme.typography.labelLarge)
                    FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        supportedLocales.forEach { loc ->
                            FilterChip(
                                selected = currentLang == loc.code,
                                onClick = { onLanguageChange(loc.code) },
                                label = { Text(loc.autonym) },
                            )
                        }
                    }
                    HorizontalDivider()
                    Text(mtr(MihonText.GRID_DENSITY), style = MaterialTheme.typography.labelLarge)
                    FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        val densityLabels = listOf(
                            MihonGridDensity.COMPACT to mtr(MihonText.DENSITY_COMPACT),
                            MihonGridDensity.STANDARD to mtr(MihonText.DENSITY_STANDARD),
                            MihonGridDensity.COMFORTABLE to mtr(MihonText.DENSITY_COMFORTABLE),
                        )
                        densityLabels.forEach { (density, label) ->
                            FilterChip(
                                selected = mihonSettings.gridDensity == density,
                                onClick = { onGridDensityChange(density) },
                                label = { Text(label) },
                            )
                        }
                    }
                    if (accountProfile != null) {
                        HorizontalDivider()
                        SettingsSwitchRow(
                            title = mtr(MihonText.LOW_BANDWIDTH_MODE),
                            checked = accountProfile.lowBandwidthEffective,
                            onCheckedChange = onLowBandwidthChange,
                        )
                        if (accountProfile.allowNsfw) {
                            SettingsSwitchRow(
                                title = mtr(MihonText.SHOW_NSFW),
                                checked = accountProfile.showNsfw,
                                onCheckedChange = onShowNsfwChange,
                            )
                        }
                        if (accountProfile.authorizedLibraries.isNotEmpty()) {
                            OutlinedButton(onClick = { showHiddenLibsDialog = true }) {
                                Text("${mtr(MihonText.HIDDEN_LIBRARIES)} (${accountProfile.hiddenLibraryIds.size})")
                            }
                        }
                    }
                }
            }

            // 5. Reading History shortcut
            item(key = "sec_history") {
                SettingsCard(title = mtr(MihonText.HISTORY)) {
                    SettingsNavCardRow(
                        icon = StandardMihonIcons.History,
                        title = mtr(MihonText.HISTORY),
                        subtitle = mtr(MihonText.HISTORY_SUBTITLE),
                        enabled = true,
                        onClick = onOpenHistory,
                    )
                }
            }

            // 6. #33 Offline Downloads & Storage Management
            item(key = "sec_offline") {
                SettingsCard(title = mtr(MihonText.OFFLINE_SECTION)) {
                    Text(
                        text = "${offlineStats.completedBookCount}/${offlineStats.bookCount} · ${formatMihonBytes(offlineStats.totalBytes)} / ${formatMihonBytes(offlineStats.availableDiskBytes)}",
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                    FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        OfflineQualityMode.entries.forEach { mode ->
                            FilterChip(
                                selected = offlineSettings.qualityMode == mode,
                                onClick = { onOfflineQualityChange(mode) },
                                label = { Text(mtr(mode.label)) },
                            )
                        }
                    }
                    SettingsSwitchRow(
                        title = mtr(MihonText.WIFI_ONLY),
                        checked = offlineSettings.wifiOnly,
                        onCheckedChange = onOfflineWifiOnlyChange,
                    )
                    SettingsSwitchRow(
                        title = mtr(MihonText.AUTO_DELETE_READ),
                        checked = offlineSettings.autoDeleteCompleted,
                        onCheckedChange = onOfflineAutoDeleteChange,
                    )
                    Text(mtr(MihonText.STORAGE_FLOOR), style = MaterialTheme.typography.labelLarge)
                    FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        OfflineSettings.PRESET_STORAGE_FLOOR_OPTIONS_MB.forEach { mb ->
                            FilterChip(
                                selected = offlineSettings.minFreeStorageMb == mb,
                                onClick = { onOfflineStorageFloorChange(mb) },
                                label = { Text(if (mb >= 1024) "${mb / 1024} GB" else "$mb MB") },
                            )
                        }
                    }
                    FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                        OutlinedButton(onClick = onOpenOfflineShelf) { Text(mtr(MihonText.OPEN_OFFLINE_SHELF)) }
                        OutlinedButton(onClick = onClearReadOffline) { Text(mtr(MihonText.CLEAR_READ_OFFLINE)) }
                        if (offlineQueue.downloadingCount + offlineQueue.queuedCount > 0) {
                            OutlinedButton(onClick = onPauseAllOffline) { Text(mtr(MihonText.PAUSE_ALL)) }
                        }
                        if (offlineQueue.pausedCount + offlineQueue.failedCount > 0) {
                            OutlinedButton(onClick = onResumeAllOffline) { Text(mtr(MihonText.RESUME_ALL)) }
                        }
                    }
                }
            }

            // 7. E-Ink Mode Switch (UD-04 mandatory!)
            item(key = "sec_eink") {
                SettingsCard(title = mtr(MihonText.EINK_MODE_SECTION)) {
                    SettingsNavCardRow(
                        icon = StandardMihonIcons.Contrast,
                        title = mtr(MihonText.SWITCH_TO_EINK),
                        subtitle = mtr(MihonText.SWITCH_TO_EINK_DESC),
                        enabled = true,
                        onClick = onSwitchToEink,
                    )
                }
            }

            // 8. App Version & Updates
            item(key = "sec_updates") {
                SettingsCard(title = mtr(MihonText.APP_UPDATES_SECTION)) {
                    Text(
                        text = "MangaAlpha v${BuildConfig.VERSION_NAME}",
                        style = MaterialTheme.typography.bodyMedium.copy(fontWeight = FontWeight.Medium),
                    )
                    if (updateState.statusMessage.isNotBlank()) {
                        Text(
                            text = updateState.statusMessage,
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                    FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        OutlinedButton(
                            onClick = onCheckUpdate,
                            enabled = !updateState.checking && !updateState.downloading,
                        ) {
                            if (updateState.checking) {
                                CircularProgressIndicator(modifier = Modifier.size(16.dp), strokeWidth = 2.dp)
                            } else {
                                Text(mtr(MihonText.CHECK_UPDATES))
                            }
                        }
                        if (!updateState.availableVersion.isNullOrBlank()) {
                            Button(
                                onClick = onInstallUpdate,
                                enabled = !updateState.downloading,
                            ) {
                                Text(
                                    if (updateState.downloading) "${updateState.progressPercent}%"
                                    else "${mtr(MihonText.DOWNLOAD_INSTALL_UPDATE)} (${updateState.availableVersion})",
                                )
                            }
                        }
                    }
                }
            }
        }
    }

    if (showLogoutDialog) {
        AlertDialog(
            onDismissRequest = { showLogoutDialog = false },
            title = { Text(mtr(MihonText.SIGN_OUT)) },
            text = { Text(mtr(MihonText.SIGN_OUT_DESC)) },
            confirmButton = {
                TextButton(onClick = {
                    showLogoutDialog = false
                    onLogout(false)
                }) { Text(mtr(MihonText.SIGN_OUT_KEEP_CACHE)) }
            },
            dismissButton = {
                TextButton(onClick = {
                    showLogoutDialog = false
                    onLogout(true)
                }) {
                    Text(mtr(MihonText.SIGN_OUT_CLEAR_CACHE), color = MaterialTheme.colorScheme.error)
                }
            },
        )
    }

    if (showHiddenLibsDialog && accountProfile != null) {
        HiddenLibrariesDialog(
            libraries = accountProfile.authorizedLibraries,
            initialHidden = accountProfile.hiddenLibraryIds,
            onSave = { ids ->
                showHiddenLibsDialog = false
                onHiddenLibrariesSave(ids)
            },
            onDismiss = { showHiddenLibsDialog = false },
        )
    }
}

@Composable
private fun SettingsCard(
    title: String,
    content: @Composable () -> Unit,
) {
    Card(
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainerLow),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(
            modifier = Modifier.fillMaxWidth().padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text(
                text = title,
                style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.Bold),
                color = MaterialTheme.colorScheme.primary,
            )
            content()
        }
    }
}

@Composable
private fun SettingsSwitchRow(
    title: String,
    checked: Boolean,
    onCheckedChange: (Boolean) -> Unit,
) {
    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.SpaceBetween,
    ) {
        Text(
            text = title,
            style = MaterialTheme.typography.bodyMedium,
            modifier = Modifier.weight(1f).padding(end = 12.dp),
        )
        Switch(checked = checked, onCheckedChange = onCheckedChange)
    }
}

@Composable
private fun SettingsNavCardRow(
    icon: androidx.compose.ui.graphics.vector.ImageVector,
    title: String,
    subtitle: String,
    enabled: Boolean,
    onClick: () -> Unit,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clickable(enabled = enabled, onClick = onClick)
            .padding(vertical = 6.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Icon(
            imageVector = icon,
            contentDescription = null,
            tint = if (enabled) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.onSurfaceVariant.copy(alpha = 0.5f),
            modifier = Modifier.size(24.dp),
        )
        Column(modifier = Modifier.weight(1f)) {
            Text(
                text = title,
                style = MaterialTheme.typography.bodyLarge.copy(fontWeight = FontWeight.Medium),
                color = if (enabled) MaterialTheme.colorScheme.onSurface else MaterialTheme.colorScheme.onSurfaceVariant.copy(alpha = 0.6f),
            )
            Text(
                text = subtitle,
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
        Icon(
            StandardMihonIcons.ChevronRight,
            contentDescription = null,
            tint = MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
}

@Composable
private fun HiddenLibrariesDialog(
    libraries: List<MihonAuthorizedLibrary>,
    initialHidden: Set<String>,
    onSave: (List<String>) -> Unit,
    onDismiss: () -> Unit,
) {
    var hidden by remember(initialHidden) { mutableStateOf(initialHidden) }
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(mtr(MihonText.HIDDEN_LIBRARIES)) },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                libraries.forEach { lib ->
                    val isHidden = lib.id in hidden
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clickable { hidden = if (isHidden) hidden - lib.id else hidden + lib.id },
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Checkbox(checked = isHidden, onCheckedChange = {
                            hidden = if (it) hidden + lib.id else hidden - lib.id
                        })
                        Text(lib.name, maxLines = 1, overflow = TextOverflow.Ellipsis)
                    }
                }
            }
        },
        confirmButton = {
            TextButton(onClick = { onSave(hidden.toList()) }) { Text(mtr(MihonText.OK)) }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) { Text(mtr(MihonText.CANCEL)) }
        },
    )
}
