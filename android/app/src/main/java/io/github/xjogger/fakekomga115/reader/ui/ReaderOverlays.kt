// SPDX-License-Identifier: Apache-2.0
// Reader effects and overlays adapted from Mihon v0.21.3 (Mihon Open Source Project).
package io.github.xjogger.fakekomga115.reader.ui

import android.graphics.ColorMatrix
import android.graphics.ColorMatrixColorFilter
import android.graphics.Paint
import android.os.Build
import android.view.View
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.WindowInsetsSides
import androidx.compose.foundation.layout.displayCutout
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.only
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.statusBars
import androidx.compose.foundation.layout.systemBars
import androidx.compose.foundation.layout.union
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.layout.windowInsetsPadding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Icon
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.BlendMode
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.ColorFilter as ComposeColorFilter
import androidx.compose.ui.graphics.ColorMatrix as ComposeColorMatrix
import androidx.compose.ui.graphics.RectangleShape
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.drawText
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.rememberTextMeasurer
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.compose.ui.window.DialogProperties
import androidx.compose.ui.window.SecureFlagPolicy
import io.github.xjogger.fakekomga115.i18n.ctr
import io.github.xjogger.fakekomga115.i18n.ctrf
import io.github.xjogger.fakekomga115.reader.data.EpubUnsupportedCode
import io.github.xjogger.fakekomga115.reader.data.LoadProgressDisplay
import io.github.xjogger.fakekomga115.reader.model.ColorFilterBlendMode
import io.github.xjogger.fakekomga115.reader.model.ReaderConfigSnapshot
import io.github.xjogger.fakekomga115.reader.model.TapAction
import io.github.xjogger.fakekomga115.reader.model.TapInvert
import io.github.xjogger.fakekomga115.reader.model.TapLayout
import kotlin.math.roundToInt

@Composable
internal fun ReaderRgbaFilterCanvas(config: ReaderConfigSnapshot, modifier: Modifier = Modifier) {
    if (!config.colorFilterEnabled) return
    // Drawing alone leaves the viewport as the touch target.
    Canvas(Modifier.testTag("reader_rgba_filter_canvas").then(modifier).fillMaxSize()) {
        val alpha = config.colorFilterA.coerceIn(0, 255)
        val legacyMultiply = Build.VERSION.SDK_INT < 29 && config.colorFilterBlendMode == ColorFilterBlendMode.MULTIPLY
        fun component(value: Int): Int {
            val channel = value.coerceIn(0, 255)
            // Porter-Duff Modulate can multiply the opaque reader canvas by an opacity-adjusted color.
            return if (legacyMultiply) 255 - ((255 - channel) * alpha / 255f).roundToInt() else channel
        }
        drawRect(
            color = Color(
                red = component(config.colorFilterR),
                green = component(config.colorFilterG),
                blue = component(config.colorFilterB),
                alpha = if (legacyMultiply) 255 else alpha,
            ),
            blendMode = when (config.colorFilterBlendMode) {
                ColorFilterBlendMode.DEFAULT -> BlendMode.SrcOver
                ColorFilterBlendMode.MULTIPLY -> if (legacyMultiply) BlendMode.Modulate else BlendMode.Multiply
                ColorFilterBlendMode.SCREEN -> BlendMode.Screen
                ColorFilterBlendMode.OVERLAY -> BlendMode.Overlay
                ColorFilterBlendMode.LIGHTEN -> BlendMode.Lighten
                ColorFilterBlendMode.DARKEN -> BlendMode.Darken
            },
        )
    }
}

@Composable
internal fun ReaderBrightnessDimOverlay(config: ReaderConfigSnapshot, modifier: Modifier = Modifier) {
    val dim = if (config.customBrightness) -config.customBrightnessValue.coerceIn(-75, 0) else 0
    if (dim <= 0) return
    // Software dim mask positioned above both the reader page and bubble magnifier card.
    Canvas(Modifier.testTag("reader_brightness_dim_overlay").then(modifier).fillMaxSize()) {
        drawRect(Color.Black.copy(alpha = dim / 100f))
    }
}

@Composable
internal fun ReaderColorOverlay(config: ReaderConfigSnapshot, modifier: Modifier = Modifier) {
    val hasRgba = config.colorFilterEnabled
    val hasDim = config.customBrightness && config.customBrightnessValue < 0
    if (!hasRgba && !hasDim) return
    Box(modifier.fillMaxSize()) {
        if (hasRgba) ReaderRgbaFilterCanvas(config)
        if (hasDim) ReaderBrightnessDimOverlay(config)
    }
}

internal fun applyReaderColorMatrix(viewport: View, grayscale: Boolean, inverted: Boolean) {
    if (!grayscale && !inverted) {
        viewport.setLayerType(View.LAYER_TYPE_NONE, null)
        return
    }
    viewport.setLayerType(
        View.LAYER_TYPE_HARDWARE,
        Paint().apply { colorFilter = readerColorFilter(grayscale, inverted) },
    )
}

private fun buildReaderColorMatrix(grayscale: Boolean, inverted: Boolean): ColorMatrix {
    val matrix = ColorMatrix()
    if (grayscale) matrix.setSaturation(0f)
    if (inverted) {
        matrix.postConcat(
            ColorMatrix(
                floatArrayOf(
                    -1f, 0f, 0f, 0f, 255f,
                    0f, -1f, 0f, 0f, 255f,
                    0f, 0f, -1f, 0f, 255f,
                    0f, 0f, 0f, 1f, 0f,
                ),
            ),
        )
    }
    return matrix
}

internal fun readerColorFilter(grayscale: Boolean, inverted: Boolean): ColorMatrixColorFilter =
    ColorMatrixColorFilter(buildReaderColorMatrix(grayscale, inverted))

internal fun readerComposeColorFilter(grayscale: Boolean, inverted: Boolean): ComposeColorFilter? {
    if (!grayscale && !inverted) return null
    return ComposeColorFilter.colorMatrix(
        ComposeColorMatrix(buildReaderColorMatrix(grayscale, inverted).array.copyOf()),
    )
}

@Composable
internal fun ReaderFlashOverlay(color: Color?) {
    if (color != null) Canvas(Modifier.fillMaxSize()) { drawRect(color) }
}

@Composable
internal fun ReaderTapZonesOverlay(
    visible: Boolean,
    layout: TapLayout,
    invert: TapInvert,
    onDismiss: () -> Unit,
    modifier: Modifier = Modifier,
    rtl: Boolean = false,
) {
    val einkMode = LocalReaderEinkMode.current
    val colors = MaterialTheme.colorScheme
    val einkFill = colors.surface
    val einkStroke = colors.outline
    val einkTextColor = colors.onSurface
    ReaderChromeVisibility(visible, modifier, enter = fadeIn(), exit = fadeOut()) {
        val regions = remember(layout, invert, rtl) { layout.normalizedRegions(invert, rtl) }
        val measurer = rememberTextMeasurer()
        val closeLabel = ctr("关闭点击区示意")
        val nextLabel = ctr("下一页")
        val prevLabel = ctr("上一页")
        val menuLabel = ctr("菜单")
        Box(
            Modifier.fillMaxSize().clickable(
                onClickLabel = closeLabel,
                onClick = onDismiss,
            ),
        ) {
            Canvas(Modifier.fillMaxSize()) {
                for ((rect, action) in regions) {
                    val pageAction = when (action) {
                        TapAction.LEFT -> if (rtl) TapAction.NEXT else TapAction.PREVIOUS
                        TapAction.RIGHT -> if (rtl) TapAction.PREVIOUS else TapAction.NEXT
                        else -> action
                    }
                    val (label, color) = when (pageAction) {
                        TapAction.NEXT -> nextLabel to Color(0xFF167A5C)
                        TapAction.PREVIOUS -> prevLabel to Color(0xFFB45038)
                        else -> menuLabel to Color(0xFF292B32)
                    }
                    val left = rect.left * size.width
                    val top = rect.top * size.height
                    val width = rect.width() * size.width
                    val height = rect.height() * size.height
                    if (einkMode) {
                        drawRect(einkFill, Offset(left, top), Size(width, height))
                        drawRect(einkStroke, Offset(left, top), Size(width, height), style = Stroke(2.dp.toPx()))
                    } else {
                        drawRect(color.copy(alpha = 0.78f), Offset(left, top), Size(width, height))
                    }
                    val text = measurer.measure(
                        label,
                        TextStyle(color = if (einkMode) einkTextColor else Color.White, fontSize = 14.sp, fontWeight = FontWeight.SemiBold),
                    )
                    if (text.size.width <= width && text.size.height <= height) {
                        drawText(
                            textLayoutResult = text,
                            topLeft = Offset(left + (width - text.size.width) / 2, top + (height - text.size.height) / 2),
                        )
                    }
                }
            }
            Button(
                onClick = onDismiss,
                shape = if (einkMode) RectangleShape else ButtonDefaults.shape,
                modifier = Modifier.align(Alignment.TopCenter)
                    .windowInsetsPadding(WindowInsets.statusBars.union(WindowInsets.displayCutout).only(WindowInsetsSides.Top))
                    .padding(top = 12.dp),
            ) {
                Text(closeLabel)
            }
        }
    }
}

internal data class EpubUnsupportedUiState(
    val code: EpubUnsupportedCode,
    val bookTitle: String = "",
    val canDownload: Boolean = false,
    val nextBookTitle: String? = null,
    val downloading: Boolean = false,
    val downloadProgress: String? = null,
) {
    val title: String
        get() = when (code) {
            EpubUnsupportedCode.REFLOW -> "文字排版型 EPUB"
            EpubUnsupportedCode.DRM -> "受 DRM 保护的 EPUB"
            EpubUnsupportedCode.INVALID -> "无法解析该 EPUB 文件"
        }

    val body: String
        get() = when (code) {
            EpubUnsupportedCode.REFLOW ->
                "该文件为重排文字版电子书，不支持按漫画页面阅读。可下载原 EPUB 文件使用电子书阅读器打开，或通过 Kobo 无线同步阅读。"
            EpubUnsupportedCode.DRM ->
                "该 EPUB 文件包含 DRM 加密保护，暂不支持解析阅读。"
            EpubUnsupportedCode.INVALID ->
                if (canDownload) "该 EPUB 文件结构损坏或不完整，无法按漫画页面解析阅读。可尝试下载原文件检查。"
                else "该 EPUB 文件结构损坏或不完整，无法按漫画页面解析阅读。"
        }
}

internal data class ReaderStatus(
    val message: String,
    val loading: Boolean = false,
    val retry: (() -> Unit)? = null,
    val progress: LoadProgressDisplay? = null,
    val offerLowBandwidth: Boolean = false,
    val epubUnsupported: EpubUnsupportedUiState? = null,
)

@Composable
internal fun ReaderStatusOverlay(
    status: ReaderStatus,
    onBack: () -> Unit,
    modifier: Modifier = Modifier,
    onEnableLowBandwidth: (() -> Unit)? = null,
    onIgnoreLowBandwidth: (() -> Unit)? = null,
    onSkipNextVolume: (() -> Unit)? = null,
    onDownloadOrOpenEpub: (() -> Unit)? = null,
) {
    status.epubUnsupported?.let { notice ->
        ReaderEpubUnsupportedCard(
            notice = notice,
            onBack = onBack,
            onSkipNextVolume = onSkipNextVolume,
            onDownloadOrOpenEpub = onDownloadOrOpenEpub,
            modifier = modifier,
        )
        return
    }
    val colors = MaterialTheme.colorScheme
    Card(
        modifier.padding(horizontal = 20.dp).widthIn(max = 360.dp).semantics {
            liveRegion = LiveRegionMode.Polite
        },
        colors = CardDefaults.cardColors(containerColor = colors.surfaceContainerHigh, contentColor = colors.onSurface),
    ) {
        Column(
            modifier = Modifier.padding(20.dp),
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            val progress = status.progress
            if (progress == null) {
                if (status.loading) CircularProgressIndicator()
                Text(ctr(status.message), textAlign = TextAlign.Center, style = MaterialTheme.typography.bodyMedium)
            } else {
                progress.provider?.let { provider ->
                    Surface(
                        shape = RoundedCornerShape(50),
                        color = MaterialTheme.colorScheme.secondaryContainer,
                        contentColor = MaterialTheme.colorScheme.onSecondaryContainer,
                    ) {
                        Text(ctr(provider), Modifier.padding(horizontal = 12.dp, vertical = 4.dp))
                    }
                }
                Text(ctr(progress.message), textAlign = TextAlign.Center, style = MaterialTheme.typography.bodyMedium)
                val track = Modifier.widthIn(max = 260.dp).fillMaxWidth()
                if (progress.fraction != null) LinearProgressIndicator(progress = { progress.fraction }, modifier = track)
                else LinearProgressIndicator(modifier = track)
                progress.bytes?.let { Text(it, style = MaterialTheme.typography.labelMedium) }
                Text(localizeLoadContext(progress.context), style = MaterialTheme.typography.labelMedium)
            }
            if (onEnableLowBandwidth != null) {
                FilledTonalButton(onClick = onEnableLowBandwidth) {
                    Text(ctr("页面较大，本次临时开启省流模式"), textAlign = TextAlign.Center)
                }
            }
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalAlignment = Alignment.CenterVertically) {
                if (onIgnoreLowBandwidth != null) {
                    TextButton(onClick = onIgnoreLowBandwidth) { Text(ctr("忽略")) }
                }
                TextButton(onClick = onBack) { Text(ctr("返回书架")) }
                if (status.retry != null) Button(onClick = status.retry) { Text(ctr("重试")) }
            }
        }
    }
}

@Composable
internal fun ReaderEpubUnsupportedCard(
    notice: EpubUnsupportedUiState,
    onBack: () -> Unit,
    onSkipNextVolume: (() -> Unit)? = null,
    onDownloadOrOpenEpub: (() -> Unit)? = null,
    modifier: Modifier = Modifier,
) {
    val colors = MaterialTheme.colorScheme
    val einkMode = LocalReaderEinkMode.current
    val hasSkip = onSkipNextVolume != null
    val hasDownload = notice.canDownload && onDownloadOrOpenEpub != null
    val cardModifier = modifier
        .windowInsetsPadding(WindowInsets.systemBars.union(WindowInsets.displayCutout))
        .padding(horizontal = 20.dp, vertical = 16.dp)
        .widthIn(max = 380.dp)
        .semantics { liveRegion = LiveRegionMode.Polite }
    Card(
        modifier = cardModifier,
        shape = if (einkMode) RectangleShape else CardDefaults.shape,
        border = if (einkMode) BorderStroke(1.5.dp, colors.outline) else null,
        colors = CardDefaults.cardColors(containerColor = colors.surfaceContainerHigh, contentColor = colors.onSurface),
    ) {
        val contentModifier = Modifier
            .then(if (einkMode) Modifier else Modifier.verticalScroll(rememberScrollState()))
            .padding(20.dp)
        Column(
            modifier = contentModifier,
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Icon(
                imageVector = if (notice.code == EpubUnsupportedCode.DRM) ReaderIcons.Lock else ReaderIcons.BookOpen,
                contentDescription = null,
                tint = colors.primary,
            )
            Text(
                text = ctr(notice.title),
                textAlign = TextAlign.Center,
                style = MaterialTheme.typography.titleMedium,
                fontWeight = FontWeight.SemiBold,
            )
            if (notice.bookTitle.isNotBlank()) {
                Text(
                    text = notice.bookTitle,
                    textAlign = TextAlign.Center,
                    style = MaterialTheme.typography.labelMedium,
                    color = colors.onSurfaceVariant,
                    maxLines = 2,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            Text(
                text = ctr(notice.body),
                textAlign = TextAlign.Center,
                style = MaterialTheme.typography.bodyMedium,
                color = colors.onSurface,
            )
            Column(
                modifier = Modifier.fillMaxWidth().padding(top = 4.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                if (hasSkip) {
                    Button(
                        onClick = onSkipNextVolume,
                        enabled = !notice.downloading,
                        shape = if (einkMode) RectangleShape else ButtonDefaults.shape,
                        colors = if (einkMode) {
                            ButtonDefaults.buttonColors(
                                containerColor = colors.primary,
                                contentColor = colors.onPrimary,
                                disabledContainerColor = colors.surface,
                                disabledContentColor = colors.onSurface,
                            )
                        } else {
                            ButtonDefaults.buttonColors()
                        },
                        border = if (einkMode && notice.downloading) BorderStroke(1.dp, colors.outline) else null,
                        modifier = Modifier.fillMaxWidth(),
                    ) {
                        Text(ctr("跳过此卷，阅读下一卷"), textAlign = TextAlign.Center)
                    }
                }
                if (hasDownload) {
                    val downloadLabel = if (notice.downloading) {
                        localizeEpubDownloadProgress(notice.downloadProgress)
                    } else {
                        ctr("下载 / 外部打开 EPUB")
                    }
                    when {
                        !hasSkip -> Button(
                            onClick = onDownloadOrOpenEpub,
                            enabled = !notice.downloading,
                            shape = if (einkMode) RectangleShape else ButtonDefaults.shape,
                            colors = if (einkMode) {
                                ButtonDefaults.buttonColors(
                                    containerColor = colors.primary,
                                    contentColor = colors.onPrimary,
                                    disabledContainerColor = colors.surface,
                                    disabledContentColor = colors.onSurface,
                                )
                            } else {
                                ButtonDefaults.buttonColors()
                            },
                            border = if (einkMode && notice.downloading) BorderStroke(1.dp, colors.outline) else null,
                            modifier = Modifier.fillMaxWidth(),
                        ) {
                            Text(downloadLabel, textAlign = TextAlign.Center)
                        }
                        einkMode -> OutlinedButton(
                            onClick = onDownloadOrOpenEpub,
                            enabled = !notice.downloading,
                            shape = RectangleShape,
                            border = BorderStroke(1.dp, colors.outline),
                            colors = ButtonDefaults.outlinedButtonColors(
                                containerColor = colors.surface,
                                contentColor = colors.onSurface,
                                disabledContainerColor = colors.surface,
                                disabledContentColor = colors.onSurface,
                            ),
                            modifier = Modifier.fillMaxWidth(),
                        ) {
                            Text(downloadLabel, textAlign = TextAlign.Center)
                        }
                        else -> FilledTonalButton(
                            onClick = onDownloadOrOpenEpub,
                            enabled = !notice.downloading,
                            modifier = Modifier.fillMaxWidth(),
                        ) {
                            Text(downloadLabel, textAlign = TextAlign.Center)
                        }
                    }
                }
                if (einkMode) {
                    OutlinedButton(
                        onClick = onBack,
                        shape = RectangleShape,
                        border = BorderStroke(1.dp, colors.outline),
                        colors = ButtonDefaults.outlinedButtonColors(
                            containerColor = colors.surface,
                            contentColor = colors.onSurface,
                        ),
                        modifier = Modifier.fillMaxWidth(),
                    ) {
                        Text(ctr("返回详情页"), textAlign = TextAlign.Center)
                    }
                } else {
                    TextButton(
                        onClick = onBack,
                        modifier = Modifier.fillMaxWidth(),
                    ) {
                        Text(ctr("返回详情页"), textAlign = TextAlign.Center)
                    }
                }
            }
        }
    }
}

@Composable
internal fun ReaderUnlockDialog(
    error: String?,
    verifying: Boolean,
    onUnlock: (String) -> Unit,
    onDismiss: () -> Unit,
) {
    var password by remember { mutableStateOf("") }
    val submit = {
        if (!verifying && password.isNotEmpty()) {
            val value = password
            password = ""
            onUnlock(value)
        }
    }
    AlertDialog(
        onDismissRequest = onDismiss,
        containerColor = MaterialTheme.colorScheme.surfaceContainerHigh,
        iconContentColor = MaterialTheme.colorScheme.onSurface,
        titleContentColor = MaterialTheme.colorScheme.onSurface,
        textContentColor = MaterialTheme.colorScheme.onSurface,
        properties = DialogProperties(securePolicy = SecureFlagPolicy.SecureOn),
        icon = { Icon(ReaderIcons.Lock, contentDescription = null) },
        title = { Text(ctr("解锁加密归档")) },
        text = {
            OutlinedTextField(
                value = password,
                onValueChange = { password = it },
                modifier = Modifier.fillMaxWidth(),
                label = { Text(ctr("解压密码")) },
                enabled = !verifying,
                isError = error != null,
                supportingText = error?.let { message -> { Text(ctr(message)) } },
                singleLine = true,
                visualTransformation = PasswordVisualTransformation(),
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Password, imeAction = ImeAction.Done),
                keyboardActions = KeyboardActions(onDone = { submit() }),
            )
        },
        confirmButton = {
            TextButton(onClick = submit, enabled = !verifying && password.isNotEmpty()) {
                Text(if (verifying) ctr("正在解锁…") else ctr("解锁"))
            }
        },
        dismissButton = { TextButton(onClick = onDismiss) { Text(ctr("取消")) } },
    )
}

@Composable
private fun localizeLoadContext(raw: String): String {
    if (raw.startsWith("已发现 ") && raw.endsWith(" 秒")) {
        val midIdx = raw.indexOf(" 页 · ")
        if (midIdx > 4) {
            val pages = raw.substring(4, midIdx).toIntOrNull()
            val secs = raw.substring(midIdx + 5, raw.length - 2).toLongOrNull()
            if (pages != null && secs != null) {
                return ctrf("已发现 %1\$d 页 · %2\$d 秒", pages, secs)
            }
        }
    }
    if (raw.endsWith(" 秒")) {
        val secs = raw.substring(0, raw.length - 2).toLongOrNull()
        if (secs != null) {
            return ctrf("%d 秒", secs)
        }
    }
    return ctr(raw)
}

@Composable
private fun localizeEpubDownloadProgress(raw: String?): String {
    if (raw.isNullOrBlank()) return ctr("正在下载 EPUB…")
    val prefix = "正在下载 EPUB… "
    if (raw.startsWith(prefix)) {
        val suffix = raw.substring(prefix.length)
        return ctrf("正在下载 EPUB… %s", suffix)
    }
    return ctr(raw)
}
