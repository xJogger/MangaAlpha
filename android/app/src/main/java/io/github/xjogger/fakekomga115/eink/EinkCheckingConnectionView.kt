// INVARIANT(§6.12)

package io.github.xjogger.fakekomga115.eink

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.i18n.ctr

@Composable
internal fun CheckingConnectionView(
    message: String,
    originUrl: String,
    allowSwitchServer: Boolean,
    onSwitchServer: () -> Unit,
    onSwitchToStandardMode: () -> Unit = {},
    onOpenPhoneSettings: () -> Unit = {},
    onOpenOfflineShelf: (() -> Unit)? = null,
) {
    val colors = MaterialTheme.colorScheme
    Box(
        modifier = Modifier
            .fillMaxSize()
            .background(colors.background)
            .padding(24.dp),
        contentAlignment = Alignment.Center,
    ) {
        Column(
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Text(
                text = ctr(message),
                style = MaterialTheme.typography.titleLarge.copy(fontWeight = FontWeight.Bold),
                color = colors.onBackground,
            )
            if (originUrl.isNotBlank()) {
                Text(
                    text = originUrl,
                    style = MaterialTheme.typography.bodyMedium,
                    color = colors.onBackground,
                )
            }
            if (onOpenOfflineShelf != null) {
                Spacer(modifier = Modifier.height(6.dp))
                EinkMonoButton(
                    label = ctr("进入离线书架"),
                    onClick = onOpenOfflineShelf,
                    filled = true,
                )
            }
            if (allowSwitchServer) {
                Spacer(modifier = Modifier.height(4.dp))
                EinkMonoButton(label = ctr("更换服务器"), onClick = onSwitchServer)
            }
            if (FlavorEinkHostBridge.SUPPORTS_STANDARD_MODE_SWITCH) {
                Spacer(modifier = Modifier.height(4.dp))
                EinkMonoButton(label = ctr("返回标准彩色模式"), onClick = onSwitchToStandardMode)
                EinkMonoButton(label = ctr("打开手机端设置"), onClick = onOpenPhoneSettings)
            }
        }
    }
}
