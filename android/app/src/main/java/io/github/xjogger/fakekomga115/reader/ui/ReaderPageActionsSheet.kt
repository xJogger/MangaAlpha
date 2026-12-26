// SPDX-License-Identifier: Apache-2.0
// Page actions adapted from Mihon v0.21.3 (Mihon Open Source Project).
package io.github.xjogger.fakekomga115.reader.ui

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Icon
import androidx.compose.material3.ListItem
import androidx.compose.material3.ListItemDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.i18n.ctr
import io.github.xjogger.fakekomga115.i18n.ctrf
import io.github.xjogger.fakekomga115.reader.viewer.LongPressPageTarget

internal enum class ReaderPageAction(val label: String, val icon: ImageVector) {
    SAVE("保存到相册", ReaderIcons.SaveAlt),
    SHARE("分享图片", ReaderIcons.Share),
    COPY("复制到剪贴板", ReaderIcons.ContentCopy),
    COVER("设为本卷封面", ReaderIcons.ImageCover),
}

@Composable
internal fun ReaderPageActionsSheet(
    target: LongPressPageTarget,
    canSetCover: Boolean,
    onDismiss: () -> Unit,
    onAction: (ReaderPageAction, Int) -> Unit,
) {
    var selected by remember(target) { mutableIntStateOf(target.primaryPage) }

    val secondary = target.secondaryPage
    val actions = ReaderPageAction.entries.filter { it != ReaderPageAction.COVER || canSetCover }
    val pageSelection: @Composable () -> Unit = {
        if (secondary == null) {
            Text(
                ctrf("第 %d 页", selected),
                Modifier.padding(vertical = 8.dp),
                style = MaterialTheme.typography.titleMedium,
            )
        } else {
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                listOf(target.primaryPage, secondary).forEach { page ->
                    val pageLabel = ctrf("第 %d 页", page)
                    if (LocalReaderEinkMode.current) {
                        EinkButton(pageLabel, selected = selected == page) { selected = page }
                    } else {
                        ReaderFilterChip(selected == page, onClick = { selected = page }, label = { Text(pageLabel) })
                    }
                }
            }
        }
    }
    if (LocalReaderEinkMode.current) {
        val blocks = actions.map<ReaderPageAction, @Composable () -> Unit> { action ->
            { EinkButton(ctr(action.label), Modifier.fillMaxWidth()) { onAction(action, selected) } }
        }
        EinkModalSheet(
            onDismiss, ctr("页面操作"),
            header = { Box(Modifier.padding(horizontal = 12.dp)) { pageSelection() } },
            blocks = blocks,
        )
    } else {
        ReaderModalSheet(onDismiss) {
            Column(Modifier.fillMaxWidth().verticalScroll(rememberScrollState()).padding(bottom = 12.dp)) {
                Row(Modifier.padding(horizontal = 20.dp)) { pageSelection() }
                actions.forEach { action ->
                    ListItem(
                        headlineContent = { Text(ctr(action.label)) },
                        leadingContent = { Icon(action.icon, contentDescription = null) },
                        modifier = Modifier.clickable(role = Role.Button) { onAction(action, selected) },
                        colors = ListItemDefaults.colors(containerColor = Color.Transparent),
                    )
                }
            }
        }
    }
}
