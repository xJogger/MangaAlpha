// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.PathFillType
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.StrokeJoin
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.graphics.vector.path
import androidx.compose.ui.unit.dp

/** Lightweight pure-Compose vector icons avoiding material-icons-extended APK bloat. */
internal object StandardMihonIcons {
    private fun vec(name: String, block: ImageVector.Builder.() -> Unit): ImageVector =
        ImageVector.Builder(name, 24.dp, 24.dp, 24f, 24f).apply(block).build()

    private fun ImageVector.Builder.fillPath(block: androidx.compose.ui.graphics.vector.PathBuilder.() -> Unit) {
        path(fill = SolidColor(Color.Black), pathFillType = PathFillType.NonZero, pathBuilder = block)
    }

    private fun ImageVector.Builder.strokePath(
        width: Float = 2f,
        block: androidx.compose.ui.graphics.vector.PathBuilder.() -> Unit,
    ) {
        path(
            stroke = SolidColor(Color.Black),
            strokeLineWidth = width,
            strokeLineCap = StrokeCap.Round,
            strokeLineJoin = StrokeJoin.Round,
            pathBuilder = block,
        )
    }

    val Home: ImageVector by lazy {
        vec("Home") {
            fillPath {
                moveTo(10f, 20f); verticalLineTo(14f); horizontalLineTo(14f); verticalLineTo(20f)
                horizontalLineTo(19f); verticalLineTo(12f); horizontalLineTo(22f)
                lineTo(12f, 3f); lineTo(2f, 12f); horizontalLineTo(5f); verticalLineTo(20f); close()
            }
        }
    }

    val Library: ImageVector by lazy {
        vec("Library") {
            fillPath {
                moveTo(4f, 6f); horizontalLineTo(2f); verticalLineTo(20f)
                curveTo(2f, 21.1f, 2.9f, 22f, 4f, 22f); horizontalLineTo(18f); verticalLineTo(20f)
                horizontalLineTo(4f); verticalLineTo(6f); close()
                moveTo(20f, 2f); horizontalLineTo(8f); curveTo(6.9f, 2f, 6f, 2.9f, 6f, 4f)
                verticalLineTo(16f); curveTo(6f, 17.1f, 6.9f, 18f, 8f, 18f); horizontalLineTo(20f)
                curveTo(21.1f, 18f, 22f, 17.1f, 22f, 16f); verticalLineTo(4f)
                curveTo(22f, 2.9f, 21.1f, 2f, 20f, 2f); close()
                moveTo(12f, 14f); horizontalLineTo(9f); verticalLineTo(12f); horizontalLineTo(12f); verticalLineTo(14f); close()
                moveTo(19f, 10f); horizontalLineTo(9f); verticalLineTo(8f); horizontalLineTo(19f); verticalLineTo(10f); close()
                moveTo(19f, 6f); horizontalLineTo(9f); verticalLineTo(4f); horizontalLineTo(19f); verticalLineTo(6f); close()
            }
        }
    }

    val Favorites: ImageVector by lazy {
        vec("Favorites") {
            fillPath {
                moveTo(17f, 3f); horizontalLineTo(7f); curveTo(5.9f, 3f, 5f, 3.9f, 5f, 5f)
                verticalLineTo(21f); lineTo(12f, 18f); lineTo(19f, 21f); verticalLineTo(5f)
                curveTo(19f, 3.9f, 18.1f, 3f, 17f, 3f); close()
            }
        }
    }

    val Settings: ImageVector by lazy {
        vec("Settings") {
            strokePath(2f) {
                moveTo(12f, 8.5f); arcTo(3.5f, 3.5f, 0f, true, true, 11.99f, 8.5f); close()
                moveTo(12f, 2.5f); verticalLineTo(5f)
                moveTo(12f, 19f); verticalLineTo(21.5f)
                moveTo(2.5f, 12f); horizontalLineTo(5f)
                moveTo(19f, 12f); horizontalLineTo(21.5f)
                moveTo(5.3f, 5.3f); lineTo(7.1f, 7.1f)
                moveTo(16.9f, 16.9f); lineTo(18.7f, 18.7f)
                moveTo(18.7f, 5.3f); lineTo(16.9f, 7.1f)
                moveTo(7.1f, 16.9f); lineTo(5.3f, 18.7f)
            }
        }
    }

    val History: ImageVector by lazy {
        vec("History") {
            strokePath(2f) {
                moveTo(12f, 4f); arcTo(8f, 8f, 0f, true, true, 4.5f, 14.8f)
                moveTo(4f, 5f); verticalLineTo(10f); horizontalLineTo(9f)
                moveTo(12f, 8f); verticalLineTo(12.5f); lineTo(15.2f, 14.2f)
            }
        }
    }

    val Search: ImageVector by lazy {
        vec("Search") {
            strokePath(2f) {
                moveTo(10.5f, 4f); arcTo(6.5f, 6.5f, 0f, true, true, 10.49f, 4f); close()
                moveTo(15.4f, 15.4f); lineTo(20f, 20f)
            }
        }
    }

    val Filter: ImageVector by lazy {
        vec("Filter") {
            strokePath(2f) {
                moveTo(3f, 6f); horizontalLineTo(21f)
                moveTo(6f, 12f); horizontalLineTo(18f)
                moveTo(10f, 18f); horizontalLineTo(14f)
            }
        }
    }

    val ArrowBack: ImageVector by lazy {
        vec("ArrowBack") {
            strokePath(2.2f) {
                moveTo(19f, 12f); horizontalLineTo(5f)
                moveTo(11f, 6f); lineTo(5f, 12f); lineTo(11f, 18f)
            }
        }
    }

    val Refresh: ImageVector by lazy {
        vec("Refresh") {
            strokePath(2f) {
                moveTo(20f, 12f); arcTo(8f, 8f, 0f, true, true, 17.6f, 6.3f)
                moveTo(20f, 4f); verticalLineTo(9f); horizontalLineTo(15f)
            }
        }
    }

    val Download: ImageVector by lazy {
        vec("Download") {
            strokePath(2f) {
                moveTo(12f, 4f); verticalLineTo(15f)
                moveTo(7.5f, 11f); lineTo(12f, 15.5f); lineTo(16.5f, 11f)
                moveTo(5f, 19.5f); horizontalLineTo(19f)
            }
        }
    }

    val DownloadDone: ImageVector by lazy {
        vec("DownloadDone") {
            strokePath(2.2f) {
                moveTo(5f, 11.5f); lineTo(9.5f, 16f); lineTo(19f, 6.5f)
                moveTo(5f, 20f); horizontalLineTo(19f)
            }
        }
    }

    val Pause: ImageVector by lazy {
        vec("Pause") {
            fillPath {
                moveTo(6f, 5f); horizontalLineTo(10f); verticalLineTo(19f); horizontalLineTo(6f); close()
                moveTo(14f, 5f); horizontalLineTo(18f); verticalLineTo(19f); horizontalLineTo(14f); close()
            }
        }
    }

    val Play: ImageVector by lazy {
        vec("Play") {
            fillPath {
                moveTo(7f, 5f); lineTo(19f, 12f); lineTo(7f, 19f); close()
            }
        }
    }

    val Delete: ImageVector by lazy {
        vec("Delete") {
            strokePath(2f) {
                moveTo(4f, 7f); horizontalLineTo(20f)
                moveTo(9f, 7f); verticalLineTo(4.5f); horizontalLineTo(15f); verticalLineTo(7f)
                moveTo(6.5f, 7f); lineTo(7.5f, 19.5f); horizontalLineTo(16.5f); lineTo(17.5f, 7f)
            }
        }
    }

    val Close: ImageVector by lazy {
        vec("Close") {
            strokePath(2.2f) {
                moveTo(6f, 6f); lineTo(18f, 18f)
                moveTo(18f, 6f); lineTo(6f, 18f)
            }
        }
    }

    val Check: ImageVector by lazy {
        vec("Check") {
            strokePath(2.3f) {
                moveTo(5f, 12.5f); lineTo(9.5f, 17f); lineTo(19f, 7.5f)
            }
        }
    }

    val Layers: ImageVector by lazy {
        vec("Layers") {
            strokePath(2f) {
                moveTo(12f, 3f); lineTo(21f, 8f); lineTo(12f, 13f); lineTo(3f, 8f); close()
                moveTo(3f, 12.5f); lineTo(12f, 17.5f); lineTo(21f, 12.5f)
                moveTo(3f, 16.5f); lineTo(12f, 21.5f); lineTo(21f, 16.5f)
            }
        }
    }

    val ChevronRight: ImageVector by lazy {
        vec("ChevronRight") {
            strokePath(2.2f) {
                moveTo(9f, 6f); lineTo(15f, 12f); lineTo(9f, 18f)
            }
        }
    }

    val CloudOff: ImageVector by lazy {
        vec("CloudOff") {
            strokePath(2f) {
                moveTo(3f, 3f); lineTo(21f, 21f)
                moveTo(8f, 18f); horizontalLineTo(16f)
                moveTo(6f, 11f); arcTo(4f, 4f, 0f, false, false, 7f, 18f)
                moveTo(18f, 17f); arcTo(3.5f, 3.5f, 0f, false, false, 17f, 10f)
            }
        }
    }

    val BookOpen: ImageVector by lazy {
        vec("BookOpen") {
            strokePath(2f) {
                moveTo(3f, 6f); horizontalLineTo(9.5f); curveTo(11f, 6f, 12f, 7f, 12f, 8.5f)
                verticalLineTo(19f); curveTo(12f, 17.8f, 11f, 17f, 9.5f, 17f); horizontalLineTo(3f); close()
                moveTo(21f, 6f); horizontalLineTo(14.5f); curveTo(13f, 6f, 12f, 7f, 12f, 8.5f)
                verticalLineTo(19f); curveTo(12f, 17.8f, 13f, 17f, 14.5f, 17f); horizontalLineTo(21f); close()
            }
        }
    }

    val Folder: ImageVector by lazy {
        vec("Folder") {
            strokePath(2f) {
                moveTo(3f, 6f); horizontalLineTo(9.5f); lineTo(11.5f, 8.5f); horizontalLineTo(21f)
                verticalLineTo(18.5f); horizontalLineTo(3f); close()
            }
        }
    }

    val AdminPanel: ImageVector by lazy {
        vec("AdminPanel") {
            strokePath(2f) {
                moveTo(12f, 3f); lineTo(19.5f, 6.2f); verticalLineTo(11.5f)
                curveTo(19.5f, 16f, 16.4f, 19.8f, 12f, 21f)
                curveTo(7.6f, 19.8f, 4.5f, 16f, 4.5f, 11.5f); verticalLineTo(6.2f); close()
                moveTo(9f, 12f); lineTo(11.2f, 14.2f); lineTo(15.5f, 9.8f)
            }
        }
    }

    val Account: ImageVector by lazy {
        vec("Account") {
            strokePath(2f) {
                moveTo(12f, 4.5f); arcTo(3.5f, 3.5f, 0f, true, true, 11.99f, 4.5f); close()
                moveTo(5f, 19.5f); curveTo(5.8f, 15.8f, 8.5f, 14f, 12f, 14f)
                curveTo(15.5f, 14f, 18.2f, 15.8f, 19f, 19.5f)
            }
        }
    }

    val Contrast: ImageVector by lazy {
        vec("Contrast") {
            strokePath(2f) {
                moveTo(12f, 3f); arcTo(9f, 9f, 0f, true, true, 11.99f, 3f); close()
            }
            fillPath {
                moveTo(12f, 3f); arcTo(9f, 9f, 0f, false, true, 12f, 21f); close()
            }
        }
    }

    val Add: ImageVector by lazy {
        vec("Add") {
            strokePath(2.2f) {
                moveTo(12f, 5f); verticalLineTo(19f)
                moveTo(5f, 12f); horizontalLineTo(19f)
            }
        }
    }

    val Star: ImageVector by lazy {
        vec("Star") {
            fillPath {
                moveTo(12f, 2.5f); lineTo(14.9f, 8.6f); lineTo(21.5f, 9.5f)
                lineTo(16.7f, 14.1f); lineTo(17.9f, 20.7f); lineTo(12f, 17.5f)
                lineTo(6.1f, 20.7f); lineTo(7.3f, 14.1f); lineTo(2.5f, 9.5f)
                lineTo(9.1f, 8.6f); close()
            }
        }
    }

    val Clear: ImageVector by lazy {
        vec("Clear") {
            strokePath(2f) {
                moveTo(7f, 7f); lineTo(17f, 17f)
                moveTo(17f, 7f); lineTo(7f, 17f)
            }
        }
    }

    val ArrowUp: ImageVector by lazy {
        vec("ArrowUp") {
            strokePath(2.2f) {
                moveTo(12f, 19f); verticalLineTo(5f)
                moveTo(6.5f, 10.5f); lineTo(12f, 5f); lineTo(17.5f, 10.5f)
            }
        }
    }

    val ArrowDown: ImageVector by lazy {
        vec("ArrowDown") {
            strokePath(2.2f) {
                moveTo(12f, 5f); verticalLineTo(19f)
                moveTo(6.5f, 13.5f); lineTo(12f, 19f); lineTo(17.5f, 13.5f)
            }
        }
    }
}
