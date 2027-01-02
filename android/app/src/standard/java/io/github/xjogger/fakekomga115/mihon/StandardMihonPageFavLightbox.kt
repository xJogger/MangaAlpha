// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import android.graphics.Bitmap
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.gestures.detectTransformGestures
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.systemBarsPadding
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.window.Dialog
import androidx.compose.ui.window.DialogProperties
import io.github.xjogger.fakekomga115.shell.ServerOrigin

/**
 * Full-screen pinch-to-zoom lightbox for Tab 3 Page Favorites (`2.1A`).
 * Supports 1x–5x pinch/pan + double-tap zoom, one-tap jump back to exact book page,
 * explicit user save-original export, and remove favorite.
 */
@Composable
internal fun StandardMihonPageFavLightbox(
    item: MihonPageFavorite,
    origin: ServerOrigin?,
    userId: String,
    coverLoader: StandardMihonCoverLoader,
    savingImage: Boolean,
    onJumpToBookPage: (MihonPageFavorite) -> Unit,
    onSaveOriginal: (MihonPageFavorite) -> Unit,
    onRemoveFavorite: (MihonPageFavorite) -> Unit,
    onDismiss: () -> Unit,
) {
    var fullBitmap by remember(item.id) { mutableStateOf<Bitmap?>(null) }
    var loading by remember(item.id) { mutableStateOf(true) }
    var scale by remember(item.id) { mutableFloatStateOf(1f) }
    var offset by remember(item.id) { mutableStateOf(Offset.Zero) }
    var showChrome by remember(item.id) { mutableStateOf(true) }

    LaunchedEffect(item.id, origin?.url, userId) {
        loading = true
        fullBitmap = if (origin != null) {
            coverLoader.loadSameOriginImage(
                origin = origin,
                relativePath = item.imageUrl,
                userId = userId,
                targetWidthPx = 1600,
                targetHeightPx = 2400,
                cacheKeySuffix = "full",
            )
        } else {
            null
        }
        loading = false
    }

    Dialog(
        onDismissRequest = onDismiss,
        properties = DialogProperties(usePlatformDefaultWidth = false),
    ) {
        Box(
            modifier = Modifier
                .fillMaxSize()
                .background(Color.Black)
                .systemBarsPadding(),
        ) {
            Box(
                modifier = Modifier
                    .fillMaxSize()
                    .pointerInput(item.id) {
                        detectTransformGestures { _, pan, zoom, _ ->
                            val nextScale = (scale * zoom).coerceIn(1f, 5f)
                            scale = nextScale
                            offset = if (nextScale <= 1.01f) {
                                Offset.Zero
                            } else {
                                Offset(
                                    x = (offset.x + pan.x).coerceIn(-1200f * nextScale, 1200f * nextScale),
                                    y = (offset.y + pan.y).coerceIn(-1600f * nextScale, 1600f * nextScale),
                                )
                            }
                        }
                    }
                    .pointerInput(item.id) {
                        detectTapGestures(
                            onTap = { showChrome = !showChrome },
                            onDoubleTap = {
                                if (scale > 1.2f) {
                                    scale = 1f
                                    offset = Offset.Zero
                                } else {
                                    scale = 2.5f
                                }
                            },
                        )
                    },
                contentAlignment = Alignment.Center,
            ) {
                val active = fullBitmap?.takeIf { !it.isRecycled }
                when {
                    active != null -> {
                        Image(
                            bitmap = active.asImageBitmap(),
                            contentDescription = item.bookTitle,
                            contentScale = ContentScale.Fit,
                            modifier = Modifier
                                .fillMaxSize()
                                .graphicsLayer {
                                    scaleX = scale
                                    scaleY = scale
                                    translationX = offset.x
                                    translationY = offset.y
                                },
                        )
                    }
                    loading -> CircularProgressIndicator(color = Color.White)
                    else -> Text(mtr(MihonText.FAILED_LOAD_IMAGE), color = Color.White.copy(alpha = 0.8f))
                }
            }

            if (showChrome) {
                Surface(
                    color = Color.Black.copy(alpha = 0.72f),
                    modifier = Modifier.align(Alignment.TopCenter).fillMaxWidth(),
                ) {
                    Row(
                        modifier = Modifier.fillMaxWidth().padding(horizontal = 8.dp, vertical = 6.dp),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        IconButton(onClick = onDismiss) {
                            Icon(StandardMihonIcons.Close, contentDescription = mtr(MihonText.CLOSE), tint = Color.White)
                        }
                        Column(modifier = Modifier.weight(1f)) {
                            Text(
                                text = item.seriesTitle.ifBlank { item.bookTitle },
                                color = Color.White,
                                style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.SemiBold),
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                            Text(
                                text = "${item.bookTitle} · ${mtrf(MihonText.PAGE_NUM, item.pageNumber)}",
                                color = Color.White.copy(alpha = 0.8f),
                                style = MaterialTheme.typography.bodySmall,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                    }
                }

                Surface(
                    color = Color.Black.copy(alpha = 0.78f),
                    modifier = Modifier.align(Alignment.BottomCenter).fillMaxWidth(),
                ) {
                    Row(
                        modifier = Modifier.fillMaxWidth().padding(horizontal = 12.dp, vertical = 8.dp),
                        horizontalArrangement = Arrangement.SpaceEvenly,
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        if (item.sourceAvailable && item.bookId.isNotBlank()) {
                            TextButton(onClick = { onJumpToBookPage(item) }) {
                                Icon(
                                    StandardMihonIcons.BookOpen,
                                    contentDescription = null,
                                    tint = Color.White,
                                    modifier = Modifier.size(18.dp),
                                )
                                Text(
                                    text = mtr(MihonText.JUMP_TO_BOOK_PAGE),
                                    color = Color.White,
                                    modifier = Modifier.padding(start = 6.dp),
                                )
                            }
                        }
                        TextButton(
                            onClick = { onSaveOriginal(item) },
                            enabled = !savingImage,
                        ) {
                            if (savingImage) {
                                CircularProgressIndicator(
                                    color = Color.White,
                                    modifier = Modifier.size(16.dp),
                                    strokeWidth = 2.dp,
                                )
                            } else {
                                Icon(
                                    StandardMihonIcons.Download,
                                    contentDescription = null,
                                    tint = Color.White,
                                    modifier = Modifier.size(18.dp),
                                )
                            }
                            Text(
                                text = mtr(MihonText.SAVE_ORIGINAL),
                                color = Color.White,
                                modifier = Modifier.padding(start = 6.dp),
                            )
                        }
                        TextButton(onClick = { onRemoveFavorite(item) }) {
                            Icon(
                                StandardMihonIcons.Delete,
                                contentDescription = null,
                                tint = Color(0xFFFFB4AB),
                                modifier = Modifier.size(18.dp),
                            )
                            Text(
                                text = mtr(MihonText.REMOVE_FAVORITE),
                                color = Color(0xFFFFB4AB),
                                modifier = Modifier.padding(start = 6.dp),
                            )
                        }
                    }
                }
            }
        }
    }
}
