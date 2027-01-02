// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.FilterChip
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.unit.dp

@Composable
internal fun StandardMihonCheckingScreen(
    message: String,
    hasOfflineFallback: Boolean,
    onOpenOfflineShelf: () -> Unit,
    onSwitchServer: () -> Unit,
) {
    Scaffold { padding ->
        Box(
            modifier = Modifier
                .fillMaxSize()
                .padding(padding)
                .padding(24.dp),
            contentAlignment = Alignment.Center,
        ) {
            Column(
                horizontalAlignment = Alignment.CenterHorizontally,
                verticalArrangement = Arrangement.spacedBy(16.dp),
            ) {
                CircularProgressIndicator()
                Text(text = message, style = MaterialTheme.typography.bodyLarge)
                if (hasOfflineFallback) {
                    Button(onClick = onOpenOfflineShelf) {
                        Text(mtr(MihonText.ENTER_OFFLINE_SHELF))
                    }
                }
                TextButton(onClick = onSwitchServer) {
                    Text(mtr(MihonText.SWITCH_SERVER))
                }
            }
        }
    }
}

@Composable
internal fun StandardMihonSetupScreen(
    initialUrl: String,
    errorMessage: String?,
    unclaimedOriginUrl: String?,
    busy: Boolean,
    hasOfflineFallback: Boolean,
    onConnectRemote: (String) -> Unit,
    onStartLocalEmbedded: () -> Unit,
    onOpenLocalSetupAdmin: (String) -> Unit,
    onOpenOfflineShelf: () -> Unit,
    onSwitchToEink: () -> Unit,
) {
    var serverUrl by remember(initialUrl) { mutableStateOf(initialUrl) }
    Scaffold { padding ->
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(padding)
                .verticalScroll(rememberScrollState())
                .padding(horizontal = 20.dp, vertical = 28.dp),
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            Column(
                modifier = Modifier.widthIn(max = 480.dp).fillMaxWidth(),
                verticalArrangement = Arrangement.spacedBy(16.dp),
            ) {
                Text(
                    text = "MangaAlpha",
                    style = MaterialTheme.typography.headlineMedium.copy(fontWeight = FontWeight.Bold),
                    color = MaterialTheme.colorScheme.primary,
                )
                Text(
                    text = mtr(MihonText.NATIVE_SUBTITLE),
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )

                if (hasOfflineFallback) {
                    Card(
                        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.secondaryContainer),
                        modifier = Modifier.fillMaxWidth(),
                    ) {
                        Row(
                            modifier = Modifier.fillMaxWidth().padding(14.dp),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(12.dp),
                        ) {
                            Icon(
                                StandardMihonIcons.DownloadDone,
                                contentDescription = null,
                                tint = MaterialTheme.colorScheme.onSecondaryContainer,
                            )
                            Column(modifier = Modifier.weight(1f)) {
                                Text(
                                    text = mtr(MihonText.HAS_OFFLINE_CACHE),
                                    style = MaterialTheme.typography.titleSmall,
                                    color = MaterialTheme.colorScheme.onSecondaryContainer,
                                )
                                Text(
                                    text = mtr(MihonText.HAS_OFFLINE_CACHE_DESC),
                                    style = MaterialTheme.typography.bodySmall,
                                    color = MaterialTheme.colorScheme.onSecondaryContainer,
                                )
                            }
                            Button(onClick = onOpenOfflineShelf) {
                                Text(mtr(MihonText.OPEN_OFFLINE_SHELF))
                            }
                        }
                    }
                }

                if (!unclaimedOriginUrl.isNullOrBlank()) {
                    Card(
                        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.tertiaryContainer),
                        modifier = Modifier.fillMaxWidth(),
                    ) {
                        Column(
                            modifier = Modifier.fillMaxWidth().padding(16.dp),
                            verticalArrangement = Arrangement.spacedBy(10.dp),
                        ) {
                            Text(
                                text = mtr(MihonText.SERVER_UNCLAIMED),
                                style = MaterialTheme.typography.titleMedium,
                                color = MaterialTheme.colorScheme.onTertiaryContainer,
                            )
                            Text(
                                text = mtr(MihonText.SERVER_UNCLAIMED_DESC),
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onTertiaryContainer,
                            )
                            Button(
                                onClick = { onOpenLocalSetupAdmin(unclaimedOriginUrl) },
                                modifier = Modifier.fillMaxWidth(),
                            ) {
                                Text(mtr(MihonText.OPEN_SETUP_WIZARD))
                            }
                        }
                    }
                }

                Card(
                    colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainerLow),
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    Column(
                        modifier = Modifier.fillMaxWidth().padding(16.dp),
                        verticalArrangement = Arrangement.spacedBy(12.dp),
                    ) {
                        Text(
                            text = mtr(MihonText.CONNECT_REMOTE_SERVER),
                            style = MaterialTheme.typography.titleMedium.copy(fontWeight = FontWeight.SemiBold),
                        )
                        OutlinedTextField(
                            value = serverUrl,
                            onValueChange = { serverUrl = it },
                            label = { Text(mtr(MihonText.SERVER_ADDRESS)) },
                            placeholder = { Text("https://manga.example.com") },
                            singleLine = true,
                            enabled = !busy,
                            keyboardOptions = KeyboardOptions(
                                keyboardType = KeyboardType.Uri,
                                imeAction = ImeAction.Done,
                            ),
                            keyboardActions = KeyboardActions(onDone = {
                                if (!busy) onConnectRemote(serverUrl)
                            }),
                            modifier = Modifier.fillMaxWidth(),
                        )
                        if (!errorMessage.isNullOrBlank()) {
                            Text(
                                text = errorMessage,
                                color = MaterialTheme.colorScheme.error,
                                style = MaterialTheme.typography.bodySmall,
                            )
                        }
                        Button(
                            onClick = { onConnectRemote(serverUrl) },
                            enabled = !busy && serverUrl.isNotBlank(),
                            modifier = Modifier.fillMaxWidth(),
                        ) {
                            if (busy) {
                                CircularProgressIndicator(modifier = Modifier.size(18.dp), strokeWidth = 2.dp)
                            } else {
                                Text(mtr(MihonText.CONNECT_SERVER))
                            }
                        }
                    }
                }

                Card(
                    colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainerLow),
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    Column(
                        modifier = Modifier.fillMaxWidth().padding(16.dp),
                        verticalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        Text(
                            text = mtr(MihonText.EMBEDDED_SERVER_SECTION),
                            style = MaterialTheme.typography.titleMedium.copy(fontWeight = FontWeight.SemiBold),
                        )
                        Text(
                            text = mtr(MihonText.EMBEDDED_SERVER_DESC),
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                        OutlinedButton(
                            onClick = onStartLocalEmbedded,
                            enabled = !busy,
                            modifier = Modifier.fillMaxWidth(),
                        ) {
                            Text(mtr(MihonText.START_EMBEDDED_SERVER))
                        }
                    }
                }

                OutlinedButton(
                    onClick = onSwitchToEink,
                    enabled = !busy,
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    Icon(StandardMihonIcons.Contrast, contentDescription = null, modifier = Modifier.size(18.dp))
                    Spacer(Modifier.size(8.dp))
                    Text(mtr(MihonText.SWITCH_TO_EINK))
                }
            }
        }
    }
}

@Composable
internal fun StandardMihonLoginScreen(
    originUrl: String,
    isLocal: Boolean,
    reason: String?,
    busy: Boolean,
    hasOfflineFallback: Boolean,
    onLoginPassword: (String, String) -> Unit,
    onLoginApiKey: (String) -> Unit,
    onSwitchServer: () -> Unit,
    onOpenOfflineShelf: () -> Unit,
) {
    var useApiKey by remember { mutableStateOf(false) }
    var username by remember { mutableStateOf("") }
    var password by remember { mutableStateOf("") }
    var apiKey by remember { mutableStateOf("") }

    Scaffold { padding ->
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(padding)
                .verticalScroll(rememberScrollState())
                .padding(horizontal = 20.dp, vertical = 28.dp),
            horizontalAlignment = Alignment.CenterHorizontally,
        ) {
            Column(
                modifier = Modifier.widthIn(max = 460.dp).fillMaxWidth(),
                verticalArrangement = Arrangement.spacedBy(16.dp),
            ) {
                Text(
                    text = mtr(MihonText.SIGN_IN_TITLE),
                    style = MaterialTheme.typography.headlineSmall.copy(fontWeight = FontWeight.Bold),
                )
                Text(
                    text = if (isLocal) mtr(MihonText.EMBEDDED_LOCAL_LABEL) else originUrl,
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )

                Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    FilterChip(
                        selected = !useApiKey,
                        onClick = { useApiKey = false },
                        label = { Text(mtr(MihonText.PASSWORD_LOGIN)) },
                    )
                    FilterChip(
                        selected = useApiKey,
                        onClick = { useApiKey = true },
                        label = { Text(mtr(MihonText.API_KEY_LOGIN)) },
                    )
                }

                if (!useApiKey) {
                    OutlinedTextField(
                        value = username,
                        onValueChange = { username = it },
                        label = { Text(mtr(MihonText.USERNAME)) },
                        singleLine = true,
                        enabled = !busy,
                        keyboardOptions = KeyboardOptions(imeAction = ImeAction.Next),
                        modifier = Modifier.fillMaxWidth(),
                    )
                    OutlinedTextField(
                        value = password,
                        onValueChange = { password = it },
                        label = { Text(mtr(MihonText.PASSWORD)) },
                        singleLine = true,
                        enabled = !busy,
                        visualTransformation = PasswordVisualTransformation(),
                        keyboardOptions = KeyboardOptions(
                            keyboardType = KeyboardType.Password,
                            imeAction = ImeAction.Done,
                        ),
                        keyboardActions = KeyboardActions(onDone = {
                            if (!busy && username.isNotBlank() && password.isNotEmpty()) {
                                onLoginPassword(username, password)
                            }
                        }),
                        modifier = Modifier.fillMaxWidth(),
                    )
                } else {
                    OutlinedTextField(
                        value = apiKey,
                        onValueChange = { apiKey = it },
                        label = { Text("API Key") },
                        singleLine = true,
                        enabled = !busy,
                        visualTransformation = PasswordVisualTransformation(),
                        keyboardOptions = KeyboardOptions(imeAction = ImeAction.Done),
                        keyboardActions = KeyboardActions(onDone = {
                            if (!busy && apiKey.isNotBlank()) onLoginApiKey(apiKey)
                        }),
                        modifier = Modifier.fillMaxWidth(),
                    )
                }

                if (!reason.isNullOrBlank()) {
                    Text(
                        text = reason,
                        color = MaterialTheme.colorScheme.error,
                        style = MaterialTheme.typography.bodySmall,
                    )
                }

                Button(
                    onClick = {
                        if (useApiKey) onLoginApiKey(apiKey) else onLoginPassword(username, password)
                    },
                    enabled = !busy && if (useApiKey) apiKey.isNotBlank() else (username.isNotBlank() && password.isNotEmpty()),
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    if (busy) {
                        CircularProgressIndicator(modifier = Modifier.size(18.dp), strokeWidth = 2.dp)
                    } else {
                        Text(mtr(MihonText.SIGN_IN))
                    }
                }

                Spacer(Modifier.height(4.dp))
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.SpaceBetween,
                ) {
                    TextButton(onClick = onSwitchServer, enabled = !busy) {
                        Text(mtr(MihonText.SWITCH_SERVER))
                    }
                    if (hasOfflineFallback) {
                        TextButton(onClick = onOpenOfflineShelf) {
                            Text(mtr(MihonText.ENTER_OFFLINE_SHELF))
                        }
                    }
                }
            }
        }
    }
}
