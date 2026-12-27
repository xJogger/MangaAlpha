// SPDX-License-Identifier: Apache-2.0
// Vector paths based on Google Material Icons (Apache-2.0).
package io.github.xjogger.fakekomga115.reader.ui

import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.graphics.vector.PathParser
import androidx.compose.ui.unit.dp

internal object ReaderIcons {
    val ArrowBack = icon("ArrowBack", "M20,11H7.83l5.59,-5.59L12,4l-8,8 8,8 1.42,-1.41L7.83,13H20z")
    val OpenInBrowser = icon(
        "OpenInBrowser",
        "M19,19H5V5h7V3H5C3.9,3 3,3.9 3,5v14c0,1.1 .9,2 2,2h14c1.1,0 2,-.9 2,-2v-7h-2z M14,3v2h3.59l-9.83,9.83 1.41,1.41L19,6.41V10h2V3z",
    )
    val SkipPrevious = icon("SkipPrevious", "M6,6h2v12H6z M9.5,12 18,18V6z")
    val SkipNext = icon("SkipNext", "M6,18l8.5,-6L6,6z M16,6h2v12h-2z")
    val BookOpen = icon(
        "BookOpen",
        "M21,4c-3,-1 -6,-.6 -9,1.4C9,3.4 6,3 3,4L2,4.4V20l1.5,-.5c3,-1 5.9,-.6 8.5,1.1 2.6,-1.7 5.5,-2.1 8.5,-1.1l1.5,.5V4.4z M4,5.9c2.5,-.6 4.8,-.2 7,1.2v11c-2.2,-1.1 -4.6,-1.4 -7,-.9z M20,17.2c-2.4,-.5 -4.8,-.2 -7,.9v-11c2.2,-1.4 4.5,-1.8 7,-1.2z",
    )
    val ReadingMode = BookOpen
    val ScreenRotation = icon(
        "ScreenRotation",
        "M16.5,2.5l5,5c.8,.8 .8,2 0,2.8L11,20.8c-.8,.8 -2,.8 -2.8,0l-5,-5c-.8,-.8 -.8,-2 0,-2.8L13.7,2.5c.8,-.8 2,-.8 2.8,0z M15.1,3.9 4.6,14.4l5,5L20.1,8.9z M2,8h3.3L4.1,6.8C5.6,4.9 7.7,3.6 10,3.2V1.7C7.2,2.1 4.7,3.6 3,5.7L2,4.7z M22,16h-3.3l1.2,1.2c-1.5,1.9 -3.6,3.2 -5.9,3.6v1.5c2.8,-.4 5.3,-1.9 7,-4l1,1z",
    )
    val CropBorders = icon("CropBorders", "M17,15h2V7a2,2 0,0 0,-2 -2H9v2h8z M7,17V1H5v4H1v2h4v10a2,2 0,0 0,2 2h10v4h2v-4h4v-2z")
    val CropBordersOff = icon(
        "CropBordersOff",
        "M17,7v6.2l2,2V7a2,2 0,0 0,-2 -2H8.8l2,2z M5,1v1.2l2,2V1z M2.7,1.3 1.3,2.7 3.6,5H1v2h4v10a2,2 0,0 0,2 2h10v4h2v-2.6l2.3,2.3 1.4,-1.4z M7,8.4l8.6,8.6H7z M23,17h-2.2l2,2h.2z",
    )
    val Settings = icon(
        "Settings",
        "M19.43,12.98c.04,-.32 .07,-.65 .07,-.98s-.03,-.66 -.08,-.98l2.11,-1.65c.19,-.15 .24,-.42 .12,-.64l-2,-3.46a.49,.49 0,0 0,-.61 -.22l-2.49,1c-.52,-.4 -1.08,-.73 -1.69,-.98l-.38,-2.65A.49,.49 0,0 0,14 2h-4c-.25,0 -.45,.18 -.49,.42l-.38,2.65c-.61,.25 -1.17,.59 -1.69,.98l-2.49,-1a.49,.49 0,0 0,-.61 .22l-2,3.46a.49,.49 0,0 0,.12 .64l2.11,1.65c-.05,.32 -.09,.66 -.09,.98s.03,.66 .08,.98l-2.11,1.65a.49,.49 0,0 0,-.12 .64l2,3.46c.13,.22 .39,.3 .61,.22l2.49,-1c.52,.4 1.08,.73 1.69,.98l.38,2.65c.05,.24 .25,.42 .5,.42h4c.25,0 .46,-.18 .49,-.42l.38,-2.65c.61,-.25 1.17,-.58 1.69,-.98l2.49,1c.23,.09 .49,0 .61,-.22l2,-3.46a.49,.49 0,0 0,-.12 -.64z M12,15.5a3.5,3.5 0,1 1,0 -7 3.5,3.5 0,0 1,0 7z",
    )
    val SaveAlt = icon("SaveAlt", "M19,9h-4V3H9v6H5l7,7z M5,18v2h14v-2h2v2a2,2 0,0 1,-2 2H5a2,2 0,0 1,-2 -2v-2z")
    val Share = icon(
        "Share",
        "M18,16.08c-.76,0 -1.44,.3 -1.96,.77L8.91,12.7a3.26,3.26 0,0 0,0 -1.4l7.05,-4.11A3,3 0,1 0,15 5c0,.23 .03,.47 .09,.7L8.04,9.81A3,3 0,1 0,8.04 14.19l7.12,4.16c-.05,.21 -.08,.43 -.08,.65A2.92,2.92 0,1 0,18 16.08z",
    )
    val ContentCopy = icon(
        "ContentCopy",
        "M16,1H4a2,2 0,0 0,-2 2v14h2V3h12z M20,5H8a2,2 0,0 0,-2 2v14a2,2 0,0 0,2 2h12a2,2 0,0 0,2 -2V7a2,2 0,0 0,-2 -2z M8,7h12v14H8z",
    )
    val ImageCover = icon(
        "ImageCover",
        "M19,3H5a2,2 0,0 0,-2 2v14a2,2 0,0 0,2 2h14a2,2 0,0 0,2 -2V5a2,2 0,0 0,-2 -2z M5,5h14v14H5z M8.5,13.5l2.5,3.01L14.5,12l4,5H6z",
    )
    val Refresh = icon("Refresh", "M17.65,6.35A8,8 0,1 0,19.73 14h-2.08a6,6 0,1 1,-1.41 -6.24L13,11h7V4z")
    val Lock = icon(
        "Lock",
        "M18,8h-1V6a5,5 0,0 0,-10 0v2H6a2,2 0,0 0,-2 2v10a2,2 0,0 0,2 2h12a2,2 0,0 0,2 -2V10a2,2 0,0 0,-2 -2z M9,6a3,3 0,1 1,6 0v2H9z M12,17a2,2 0,1 1,0 -4 2,2 0,0 1,0 4z",
    )
    val Visibility = icon(
        "Visibility",
        "M12,4.5C7,4.5 2.73,7.61 1,12c1.73,4.39 6,7.5 11,7.5s9.27,-3.11 11,-7.5c-1.73,-4.39 -6,-7.5 -11,-7.5z M12,17a5,5 0,1 1,0 -10 5,5 0,0 1,0 10z M12,9a3,3 0,1 0,0 6 3,3 0,0 0,0 -6z",
    )
    val Tune = icon("Tune", "M3,17v2h6v-2z M3,5v2h10V5z M13,21v-2h8v-2h-8v-2h-2v6z M7,9v2H3v2h4v2h2V9z M21,11H11v2h10z M15,3v6h2V7h4V5h-4V3z")
    val Palette = icon(
        "Palette",
        "M12,3a9,9 0,1 0,0 18h1.5a2.5,2.5 0,0 0,2.5 -2.5c0,-.61 -.22,-1.17 -.59,-1.6a.5,.5 0,0 1,.38 -.82H18a3,3 0,0 0,3 -3c0,-5.57 -4.03,-10.08 -9,-10.08z M6.5,13a1.5,1.5 0,1 1,0 -3 1.5,1.5 0,0 1,0 3z M9.5,9a1.5,1.5 0,1 1,0 -3 1.5,1.5 0,0 1,0 3z M14.5,9a1.5,1.5 0,1 1,0 -3 1.5,1.5 0,0 1,0 3z M17.5,13a1.5,1.5 0,1 1,0 -3 1.5,1.5 0,0 1,0 3z",
    )
    val BubbleZoom = icon(
        "BubbleZoom",
        "M20,2H4c-1.1,0 -2,.9 -2,2v18l4,-4h14c1.1,0 2,-.9 2,-2V4c0,-1.1 -.9,-2 -2,-2z M20,16H6l-2,2V4h16v12z M11,6.5h2v2.5h2.5v2H13v2.5h-2V11H8.5V9H11V6.5z",
    )
    val BubbleZoomOff = icon(
        "BubbleZoomOff",
        "M20,2H4c-1.1,0 -2,.9 -2,2v18l4,-4h14c1.1,0 2,-.9 2,-2V4c0,-1.1 -.9,-2 -2,-2z M20,16H6l-2,2V4h16v12z",
    )
    val ExpandMore = icon("ExpandMore", "M16.59,8.59 12,13.17 7.41,8.59 6,10l6,6 6,-6z")
    val ExpandLess = icon("ExpandLess", "M12,8l-6,6 1.41,1.41L12,10.83l4.59,4.58L18,14z")
    val StarFilled = icon(
        "StarFilled",
        "M12,17.27L18.18,21l-1.64,-7.03L22,9.24l-7.19,-.61L12,2 9.19,8.63 2,9.24l5.46,4.73L5.82,21z",
    )
    val StarOutline = icon(
        "StarOutline",
        "M22,9.24l-7.19,-.62L12,2 9.19,8.63 2,9.24l5.46,4.73L5.82,21 12,17.27 18.18,21l-1.63,-7.03L22,9.24z M12,15.4l-3.76,2.27 1,-4.28 -3.32,-2.88 4.38,-.38L12,6.1l1.71,4.04 4.38,.38 -3.32,2.88 1,4.28L12,15.4z",
    )

    private fun icon(name: String, path: String): ImageVector =
        ImageVector.Builder(name, 24.dp, 24.dp, 24f, 24f)
            .addPath(pathData = PathParser().parsePathString(path).toNodes(), fill = SolidColor(Color.Black))
            .build()
}
