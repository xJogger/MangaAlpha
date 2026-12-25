package io.github.xjogger.fakekomga115.eink

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.focus.FocusDirection
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.platform.LocalSoftwareKeyboardController
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.input.VisualTransformation
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import io.github.xjogger.fakekomga115.shell.TofuCertificateUntrustedException
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale
import java.util.TimeZone

internal fun normalizeServerOriginInput(rawInput: String): ServerOrigin {
    val trimmed = rawInput.trim().trimEnd('/')
    if (trimmed.isEmpty()) {
        throw IllegalArgumentException("请输入服务器地址")
    }
    val hasScheme = trimmed.contains("://")
    val candidate = if (hasScheme) {
        trimmed
    } else {
        val scheme = if (trimmed.endsWith(":443")) "https://" else "http://"
        scheme + trimmed
    }
    return ServerOrigin.parse(candidate)
}

internal fun formatCertificateDate(epochMs: Long): String {
    if (epochMs <= 0L) return "未知"
    val fmt = SimpleDateFormat("yyyy-MM-dd", Locale.US)
    fmt.timeZone = TimeZone.getTimeZone("UTC")
    return fmt.format(Date(epochMs))
}

@Composable
internal fun EinkMonoTextField(
    value: String,
    onValueChange: (String) -> Unit,
    label: String,
    modifier: Modifier = Modifier,
    hint: String = "",
    enabled: Boolean = true,
    isPassword: Boolean = false,
    keyboardType: KeyboardType = KeyboardType.Text,
    imeAction: ImeAction = ImeAction.Done,
    onImeAction: (() -> Unit)? = null,
) {
    val focusManager = LocalFocusManager.current
    val colors = MaterialTheme.colorScheme
    Column(modifier = modifier.fillMaxWidth()) {
        Text(
            text = label,
            style = MaterialTheme.typography.labelLarge.copy(fontWeight = FontWeight.Bold),
            color = colors.onBackground,
            modifier = Modifier.padding(bottom = 4.dp),
        )
        Box(
            modifier = Modifier
                .fillMaxWidth()
                .background(colors.surface)
                .border(2.dp, colors.outline)
                .padding(horizontal = 12.dp, vertical = 10.dp),
        ) {
            BasicTextField(
                value = value,
                onValueChange = onValueChange,
                enabled = enabled,
                singleLine = true,
                textStyle = MaterialTheme.typography.bodyLarge.copy(color = colors.onSurface),
                cursorBrush = SolidColor(colors.onSurface),
                visualTransformation = if (isPassword) PasswordVisualTransformation() else VisualTransformation.None,
                keyboardOptions = KeyboardOptions(
                    keyboardType = keyboardType,
                    imeAction = imeAction,
                    autoCorrectEnabled = false,
                ),
                keyboardActions = KeyboardActions(
                    onDone = onImeAction?.let { action -> { action() } },
                    onGo = onImeAction?.let { action -> { action() } },
                    onSearch = onImeAction?.let { action -> { action() } },
                    onNext = {
                        if (onImeAction != null) {
                            onImeAction()
                        } else {
                            focusManager.moveFocus(FocusDirection.Down)
                        }
                    },
                ),
                modifier = Modifier.fillMaxWidth(),
            )
        }
        if (hint.isNotBlank()) {
            Text(
                text = hint,
                style = MaterialTheme.typography.bodySmall,
                color = colors.onBackground,
                modifier = Modifier.padding(top = 4.dp),
            )
        }
    }
}

@Composable
internal fun EinkServerSetupScreen(
    initialUrl: String,
    busy: Boolean,
    errorMessage: String?,
    unclaimedHintUrl: String?,
    pendingTofuError: TofuCertificateUntrustedException?,
    canCancel: Boolean,
    onConnect: (String) -> Unit,
    onTrustTofu: (TofuCertificateUntrustedException) -> Unit,
    onDismissTofu: () -> Unit,
    onCancel: () -> Unit,
    isLocalMode: Boolean = false,
    onSwitchToStandardMode: (() -> Unit)? = null,
    onOpenPhoneSettings: (() -> Unit)? = null,
) {
    var urlInput by remember(initialUrl) { mutableStateOf(initialUrl) }
    val focusManager = LocalFocusManager.current
    val keyboardController = LocalSoftwareKeyboardController.current
    val colors = MaterialTheme.colorScheme

    fun submit() {
        focusManager.clearFocus()
        keyboardController?.hide()
        onConnect(urlInput)
    }

    Column(
        modifier = Modifier
            .fillMaxSize()
            .background(colors.background)
            .verticalScroll(rememberScrollState())
            .padding(20.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Text(
                text = "MangaAlpha 墨水屏",
                style = MaterialTheme.typography.headlineSmall.copy(fontWeight = FontWeight.Bold),
                color = colors.onBackground,
            )
            if (canCancel && !isLocalMode) {
                EinkMonoButton(label = "返回", onClick = onCancel, enabled = !busy)
            }
        }
        EinkDivider(thickness = 2.dp)

        Text(
            text = if (isLocalMode) "本机内嵌书库" else "配置远端书库服务器",
            style = MaterialTheme.typography.titleMedium.copy(fontWeight = FontWeight.Bold),
            color = colors.onBackground,
        )

        if (isLocalMode) {
            if (initialUrl.isNotBlank()) {
                Text(
                    text = "本机地址：${initialUrl.removePrefix("http://")}",
                    style = MaterialTheme.typography.bodyMedium,
                    color = colors.onBackground,
                )
            }
        } else {
            EinkMonoTextField(
                value = urlInput,
                onValueChange = { urlInput = it },
                label = "服务器地址",
                hint = "示例：http://nas.local:25600 或 https://manga.example.com（省略协议时默认补全 http://）",
                enabled = !busy,
                keyboardType = KeyboardType.Uri,
                imeAction = ImeAction.Done,
                onImeAction = ::submit,
            )
        }

        if (!unclaimedHintUrl.isNullOrBlank()) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .background(colors.surface)
                    .border(2.dp, colors.outline)
                    .padding(12.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Text(
                    text = if (isLocalMode) "本机书库尚未初始化管理员" else "服务端尚未初始化管理员",
                    style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.Bold),
                    color = colors.onSurface,
                )
                Text(
                    text = if (isLocalMode) {
                        "首次使用本机书库需先设置主管理员密码：可点击下方「返回标准彩色模式」在本机完成初始化，或点击「打开手机端设置」开启局域网访问后在电脑或手机浏览器访问 /setup 完成初始化，完成后点击「连接检测」。"
                    } else {
                        "请先在电脑或手机浏览器访问 $unclaimedHintUrl/setup 设置主管理员密码，完成后点击下方「连接检测」。"
                    },
                    style = MaterialTheme.typography.bodyMedium,
                    color = colors.onSurface,
                )
            }
        }

        if (!errorMessage.isNullOrBlank()) {
            Box(
                modifier = Modifier
                    .fillMaxWidth()
                    .background(colors.surface)
                    .border(2.dp, colors.outline)
                    .padding(10.dp),
            ) {
                Text(
                    text = errorMessage,
                    style = MaterialTheme.typography.bodyMedium.copy(fontWeight = FontWeight.Bold),
                    color = colors.onSurface,
                )
            }
        }

        EinkMonoButton(
            label = if (busy) "正在检测连接…" else "连接检测",
            onClick = ::submit,
            enabled = !busy,
            filled = true,
            modifier = Modifier.fillMaxWidth(),
        )

        EinkStandardModeEscapeBar(
            busy = busy,
            onSwitchToStandardMode = onSwitchToStandardMode,
            onOpenPhoneSettings = onOpenPhoneSettings,
        )
    }

    if (pendingTofuError != null) {
        EinkTofuCertDialog(
            certError = pendingTofuError,
            onTrust = { onTrustTofu(pendingTofuError) },
            onDismiss = onDismissTofu,
        )
    }
}

@Composable
internal fun EinkLoginScreen(
    originUrl: String,
    reason: String?,
    busy: Boolean,
    errorMessage: String?,
    pendingTofuError: TofuCertificateUntrustedException?,
    onLogin: (String, String) -> Unit,
    onSwitchServer: () -> Unit,
    onTrustTofu: (TofuCertificateUntrustedException) -> Unit,
    onDismissTofu: () -> Unit,
    isLocalMode: Boolean = false,
    onSwitchToStandardMode: (() -> Unit)? = null,
    onOpenPhoneSettings: (() -> Unit)? = null,
) {
    var username by remember { mutableStateOf("") }
    var password by remember { mutableStateOf("") }
    var showPassword by remember { mutableStateOf(false) }
    val focusManager = LocalFocusManager.current
    val keyboardController = LocalSoftwareKeyboardController.current
    val colors = MaterialTheme.colorScheme

    fun submit() {
        focusManager.clearFocus()
        keyboardController?.hide()
        onLogin(username, password)
    }

    Column(
        modifier = Modifier
            .fillMaxSize()
            .background(colors.background)
            .verticalScroll(rememberScrollState())
            .padding(20.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Text(
                text = "登录书库",
                style = MaterialTheme.typography.headlineSmall.copy(fontWeight = FontWeight.Bold),
                color = colors.onBackground,
            )
            if (!isLocalMode) {
                EinkMonoButton(
                    label = "换服务器",
                    onClick = {
                        focusManager.clearFocus()
                        keyboardController?.hide()
                        onSwitchServer()
                    },
                    enabled = !busy,
                )
            }
        }
        EinkDivider(thickness = 2.dp)

        Text(
            text = if (isLocalMode) {
                "服务器：本机内嵌服务端（${originUrl.removePrefix("http://")}）"
            } else {
                "服务器：$originUrl"
            },
            style = MaterialTheme.typography.bodyMedium,
            color = colors.onBackground,
        )

        if (!reason.isNullOrBlank()) {
            Box(
                modifier = Modifier
                    .fillMaxWidth()
                    .background(colors.primary)
                    .padding(10.dp),
            ) {
                Text(
                    text = reason,
                    style = MaterialTheme.typography.bodyMedium.copy(fontWeight = FontWeight.Bold),
                    color = colors.onPrimary,
                )
            }
        }

        EinkMonoTextField(
            value = username,
            onValueChange = { username = it },
            label = "用户名",
            enabled = !busy,
            keyboardType = KeyboardType.Text,
            imeAction = ImeAction.Next,
            onImeAction = { focusManager.moveFocus(FocusDirection.Down) },
        )

        EinkMonoTextField(
            value = password,
            onValueChange = { password = it },
            label = "密码",
            enabled = !busy,
            isPassword = !showPassword,
            keyboardType = KeyboardType.Password,
            imeAction = ImeAction.Done,
            onImeAction = ::submit,
        )

        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.Start,
        ) {
            EinkMonoChip(
                label = if (showPassword) "[✓] 显示密码" else "[ ] 显示密码",
                selected = showPassword,
                onClick = { showPassword = !showPassword },
                enabled = !busy,
            )
        }

        if (!errorMessage.isNullOrBlank()) {
            Box(
                modifier = Modifier
                    .fillMaxWidth()
                    .background(colors.surface)
                    .border(2.dp, colors.outline)
                    .padding(10.dp),
            ) {
                Text(
                    text = errorMessage,
                    style = MaterialTheme.typography.bodyMedium.copy(fontWeight = FontWeight.Bold),
                    color = colors.onSurface,
                )
            }
        }

        EinkMonoButton(
            label = if (busy) "正在登录…" else "登录",
            onClick = ::submit,
            enabled = !busy,
            filled = true,
            modifier = Modifier.fillMaxWidth(),
        )

        EinkStandardModeEscapeBar(
            busy = busy,
            onSwitchToStandardMode = onSwitchToStandardMode,
            onOpenPhoneSettings = onOpenPhoneSettings,
        )
    }

    if (pendingTofuError != null) {
        EinkTofuCertDialog(
            certError = pendingTofuError,
            onTrust = { onTrustTofu(pendingTofuError) },
            onDismiss = onDismissTofu,
        )
    }
}

@Composable
private fun EinkStandardModeEscapeBar(
    busy: Boolean,
    onSwitchToStandardMode: (() -> Unit)?,
    onOpenPhoneSettings: (() -> Unit)?,
) {
    if (!FlavorEinkHostBridge.SUPPORTS_STANDARD_MODE_SWITCH) return
    if (onSwitchToStandardMode == null && onOpenPhoneSettings == null) return
    val focusManager = LocalFocusManager.current
    val keyboardController = LocalSoftwareKeyboardController.current
    EinkDivider()
    Row(
        modifier = Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        if (onSwitchToStandardMode != null) {
            EinkMonoButton(
                label = "返回标准彩色模式",
                onClick = {
                    focusManager.clearFocus()
                    keyboardController?.hide()
                    onSwitchToStandardMode()
                },
                enabled = !busy,
                modifier = Modifier.weight(1f),
            )
        }
        if (onOpenPhoneSettings != null) {
            EinkMonoButton(
                label = "打开手机端设置",
                onClick = {
                    focusManager.clearFocus()
                    keyboardController?.hide()
                    onOpenPhoneSettings()
                },
                enabled = !busy,
                modifier = Modifier.weight(1f),
            )
        }
    }
}

@Composable
internal fun EinkTofuCertDialog(
    certError: TofuCertificateUntrustedException,
    onTrust: () -> Unit,
    onDismiss: () -> Unit,
) {
    val maxBodyHeight = (LocalConfiguration.current.screenHeightDp * 0.55f).dp.coerceAtLeast(160.dp)
    EinkDialog(
        onDismissRequest = onDismiss,
        title = if (certError.fingerprintChanged) "证书指纹变更警告" else "核对服务器证书",
    ) {
        val colors = MaterialTheme.colorScheme
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .weight(1f, fill = false)
                .heightIn(max = maxBodyHeight)
                .verticalScroll(rememberScrollState()),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            if (certError.fingerprintChanged) {
                Box(
                    modifier = Modifier
                        .fillMaxWidth()
                        .background(colors.primary)
                        .padding(10.dp),
                ) {
                    Text(
                        text = "证书指纹已变更，请核实是否为本人服务器",
                        style = MaterialTheme.typography.bodyMedium.copy(fontWeight = FontWeight.Bold),
                        color = colors.onPrimary,
                    )
                }
            } else {
                Text(
                    text = "该服务器使用自签名或私有 CA 证书，请核对以下 SHA-256 指纹后再决定是否信任：",
                    style = MaterialTheme.typography.bodyMedium,
                    color = colors.onSurface,
                )
            }

            Text(
                text = "服务器：${certError.originUrl}",
                style = MaterialTheme.typography.bodySmall.copy(fontWeight = FontWeight.Bold),
                color = colors.onSurface,
            )

            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .border(1.dp, colors.outline)
                    .padding(8.dp),
                verticalArrangement = Arrangement.spacedBy(4.dp),
            ) {
                Text(
                    text = "SHA-256 指纹",
                    style = MaterialTheme.typography.labelMedium.copy(fontWeight = FontWeight.Bold),
                    color = colors.onSurface,
                )
                Text(
                    text = certError.formattedFingerprint(),
                    style = MaterialTheme.typography.bodySmall.copy(
                        fontFamily = FontFamily.Monospace,
                        fontWeight = FontWeight.Bold,
                    ),
                    color = colors.onSurface,
                )
            }

            Text(
                text = "颁发主体：${certError.subjectDn.ifBlank { "未知" }}",
                style = MaterialTheme.typography.bodySmall,
                color = colors.onSurface,
            )
            if (certError.issuerDn.isNotBlank()) {
                Text(
                    text = "签发机构：${certError.issuerDn}",
                    style = MaterialTheme.typography.bodySmall,
                    color = colors.onSurface,
                )
            }
            Text(
                text = "有效期：${formatCertificateDate(certError.notBeforeMs)} 至 ${formatCertificateDate(certError.notAfterMs)}",
                style = MaterialTheme.typography.bodySmall,
                color = colors.onSurface,
            )
        }

        Spacer(modifier = Modifier.height(12.dp))
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            EinkMonoButton(
                label = "取消",
                onClick = onDismiss,
                modifier = Modifier.weight(1f),
            )
            EinkMonoButton(
                label = "信任此服务器证书",
                onClick = onTrust,
                filled = true,
                modifier = Modifier.weight(1.4f),
            )
        }
    }
}
