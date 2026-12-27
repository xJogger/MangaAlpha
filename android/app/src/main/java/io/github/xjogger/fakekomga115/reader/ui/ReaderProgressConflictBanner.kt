// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.reader.ui

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.RectangleShape
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.i18n.LocalAppLanguage
import io.github.xjogger.fakekomga115.i18n.ctr
import io.github.xjogger.fakekomga115.i18n.ctrf
import io.github.xjogger.fakekomga115.reader.data.RemoteProgressConflictState

/**
 * Compact, non-blocking banner shown when a single background probe detects strictly newer remote
 * reading progress on another device. Uses fluid [FlowRow] wrapping so narrow viewports and 1.30x
 * e-ink text scale never clip or block reader page-turn interactions underneath.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun ReaderProgressConflictBanner(
    state: RemoteProgressConflictState.ConflictBanner,
    onJump: () -> Unit,
    onDismiss: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val einkMode = LocalReaderEinkMode.current
    val colors = MaterialTheme.colorScheme
    val lang = LocalAppLanguage.current
    val jumpLabel = AppStrings.trContext(lang, "progress_conflict", "跳转")
    val dismissLabel = ctr("忽略")
    val message = ctrf("其他设备已读至第 %d 页", state.remotePage)
    val buttonPadding = PaddingValues(horizontal = 12.dp, vertical = 6.dp)

    Surface(
        modifier = modifier
            .testTag("reader_progress_conflict_banner")
            .padding(horizontal = 12.dp)
            .widthIn(max = 480.dp)
            .semantics { liveRegion = LiveRegionMode.Polite },
        shape = if (einkMode) RectangleShape else RoundedCornerShape(12.dp),
        color = if (einkMode) colors.surface else colors.surfaceContainerHigh,
        contentColor = colors.onSurface,
        border = BorderStroke(if (einkMode) 1.5.dp else 1.dp, if (einkMode) colors.outline else colors.outlineVariant),
        shadowElevation = if (einkMode) 0.dp else 4.dp,
    ) {
        FlowRow(
            modifier = Modifier.padding(horizontal = 12.dp, vertical = 8.dp),
            horizontalArrangement = Arrangement.spacedBy(8.dp, Alignment.End),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            Text(
                text = message,
                style = MaterialTheme.typography.bodyMedium,
                fontWeight = FontWeight.Medium,
                color = colors.onSurface,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier
                    .align(Alignment.CenterVertically)
                    .padding(end = 4.dp),
            )
            Row(
                modifier = Modifier.align(Alignment.CenterVertically),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Button(
                    onClick = onJump,
                    shape = if (einkMode) RectangleShape else ButtonDefaults.shape,
                    colors = if (einkMode) {
                        ButtonDefaults.buttonColors(
                            containerColor = colors.primary,
                            contentColor = colors.onPrimary,
                        )
                    } else {
                        ButtonDefaults.buttonColors()
                    },
                    contentPadding = buttonPadding,
                    modifier = Modifier.testTag("reader_progress_conflict_jump"),
                ) {
                    Text(jumpLabel, maxLines = 1, softWrap = false)
                }
                if (einkMode) {
                    OutlinedButton(
                        onClick = onDismiss,
                        shape = RectangleShape,
                        border = BorderStroke(1.dp, colors.outline),
                        colors = ButtonDefaults.outlinedButtonColors(
                            containerColor = colors.surface,
                            contentColor = colors.onSurface,
                        ),
                        contentPadding = buttonPadding,
                        modifier = Modifier.testTag("reader_progress_conflict_dismiss"),
                    ) {
                        Text(dismissLabel, maxLines = 1, softWrap = false)
                    }
                } else {
                    TextButton(
                        onClick = onDismiss,
                        contentPadding = buttonPadding,
                        modifier = Modifier.testTag("reader_progress_conflict_dismiss"),
                    ) {
                        Text(dismissLabel, maxLines = 1, softWrap = false)
                    }
                }
            }
        }
    }
}
