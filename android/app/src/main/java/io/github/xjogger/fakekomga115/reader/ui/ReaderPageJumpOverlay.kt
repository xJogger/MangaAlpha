package io.github.xjogger.fakekomga115.reader.ui

import androidx.activity.compose.BackHandler
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.ime
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.safeDrawing
import androidx.compose.foundation.layout.union
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.layout.windowInsetsPadding
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.paneTitle
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.eink.LocalEinkPaletteTokens
import io.github.xjogger.fakekomga115.i18n.ctr
import io.github.xjogger.fakekomga115.i18n.ctrf

@Composable
internal fun ReaderPageJumpOverlay(
    page: Int,
    total: Int,
    onDismiss: () -> Unit,
    onSeek: (Int) -> Unit,
) {
    var input by remember(page, total) { mutableStateOf(page.toString()) }
    val target = input.toIntOrNull()?.takeIf { it in 1..total }
    val confirm = {
        if (target != null) {
            onDismiss()
            onSeek(target)
        }
    }
    val colors = MaterialTheme.colorScheme
    val tokens = LocalEinkPaletteTokens.current
    val jumpTitle = ctr("跳转页码")
    val closeJumpLabel = ctr("关闭跳页")
    val pageFieldDesc = ctr("页码")
    BackHandler(onBack = onDismiss)
    Box(Modifier.fillMaxSize()) {
        Box(
            Modifier.matchParentSize().background(colors.background)
                .clickable(interactionSource = null, indication = null, onClickLabel = closeJumpLabel, onClick = onDismiss),
        )
        Box(
            Modifier.fillMaxSize().windowInsetsPadding(WindowInsets.safeDrawing.union(WindowInsets.ime)).padding(12.dp),
            contentAlignment = Alignment.Center,
        ) {
            Surface(
                modifier = Modifier.widthIn(max = 320.dp).fillMaxWidth().border(1.dp, tokens.borderStrong, tokens.subtleShape)
                    .semantics { paneTitle = jumpTitle },
                shape = tokens.subtleShape,
                color = colors.surface,
                contentColor = colors.onSurface,
            ) {
                Column(Modifier.padding(12.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
                    Text(jumpTitle, style = MaterialTheme.typography.titleMedium)
                    Text(ctrf("请输入 1–%d 页", total), style = MaterialTheme.typography.labelMedium, color = tokens.inkMuted)
                    BasicTextField(
                        value = input,
                        onValueChange = { input = it.filter { digit -> digit in '0'..'9' }.take(10) },
                        modifier = Modifier.fillMaxWidth().border(1.dp, tokens.borderSubtle, tokens.subtleShape).padding(6.dp)
                            .semantics { contentDescription = pageFieldDesc },
                        textStyle = MaterialTheme.typography.bodyMedium.copy(color = colors.onSurface),
                        singleLine = true,
                        cursorBrush = SolidColor(colors.onSurface),
                        keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Number, imeAction = ImeAction.Done),
                        keyboardActions = KeyboardActions(onDone = { confirm() }),
                    )
                    Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(6.dp, Alignment.End)) {
                        EinkButton(ctr("取消"), onClick = onDismiss)
                        EinkButton(ctr("确认"), enabled = target != null, onClick = confirm)
                    }
                }
            }
        }
    }
}
