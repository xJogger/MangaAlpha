package io.github.xjogger.fakekomga115.eink

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp

/**
 * Stable cross-wave contract for the e-ink settings screen.
 * Wave S2-2 W2B replaces this minimal stub body with the full monochrome settings UI.
 */
@Composable
internal fun EinkSettingsScreen(
    originUrl: String = "",
    username: String = "",
    prefs: EinkShelfPrefs = EinkShelfPrefs(),
    onPrefsChange: (EinkShelfPrefs) -> Unit = {},
    onBack: () -> Unit = {},
    onSwitchServer: () -> Unit = {},
    onLogout: () -> Unit = {},
    onTriggerFullRefresh: () -> Unit = {},
    onClearCoverCache: () -> Unit = {},
) {
    Column(
        modifier = Modifier
            .fillMaxSize()
            .background(Color.White)
            .padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Text(
                text = "墨水屏设置",
                style = MaterialTheme.typography.titleLarge.copy(fontWeight = FontWeight.Bold),
                color = Color.Black,
            )
            EinkMonoButton(label = "返回", onClick = onBack)
        }
        EinkDivider()
        if (originUrl.isNotBlank()) {
            Text(text = "服务器：$originUrl", color = Color.Black)
        }
        if (username.isNotBlank()) {
            Text(text = "账号：$username", color = Color.Black)
        }
        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            for (density in EinkGridDensity.entries) {
                EinkMonoChip(
                    label = density.label,
                    selected = prefs.gridDensity == density,
                    onClick = { onPrefsChange(prefs.copy(gridDensity = density)) },
                )
            }
        }
        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            EinkMonoButton(label = "全刷屏幕", onClick = onTriggerFullRefresh)
            EinkMonoButton(label = "清理封面缓存", onClick = onClearCoverCache)
        }
        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            EinkMonoButton(label = "切换服务器", onClick = onSwitchServer)
            EinkMonoButton(label = "退出登录", onClick = onLogout)
        }
    }
}
