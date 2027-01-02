// SPDX-License-Identifier: Apache-2.0
// INVARIANT(§6.12)
// Pure Kotlin vector icons (zero drawable/PNG asset bloat, minSdk 23 safe).
// Vector paths based on Google Material Icons (Apache-2.0).

package io.github.xjogger.fakekomga115.eink

import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.graphics.vector.PathParser
import androidx.compose.ui.unit.dp

internal object EinkIcons {
    val Home = icon(
        "EinkHome",
        "M10,20v-6h4v6h5v-8h3L12,3 2,12h3v8z",
    )
    val Library = icon(
        "EinkLibrary",
        "M4,6H2v14c0,1.1 .9,2 2,2h14v-2H4V6z M20,2H8c-1.1,0 -2,.9 -2,2v12c0,1.1 .9,2 2,2h12c1.1,0 2,-.9 2,-2V4c0,-1.1 -.9,-2 -2,-2z M20,16H8V4h12v12z M10,9h8v2h-8z M10,12h5v2h-5z M10,6h8v2h-8z",
    )
    val Favorites = icon(
        "EinkFavorites",
        "M17,3H7c-1.1,0 -2,.9 -2,2v16l7,-3 7,3V5c0,-1.1 -.9,-2 -2,-2z M17,18l-5,-2.18L7,18V5h10v13z",
    )
    val ReadLists = icon(
        "EinkReadLists",
        "M3,13h2v-2H3v2z M3,17h2v-2H3v2z M3,9h2V7H3v2z M7,13h14v-2H7v2z M7,17h14v-2H7v2z M7,7v2h14V7H7z",
    )
    val History = icon(
        "EinkHistory",
        "M13,3a9,9 0,0 0,-9 9H1l3.89,3.89 .07,.14L9,12H6a7,7 0,1 1,7 7c-1.93,0 -3.68,-.79 -4.94,-2.06l-1.42,1.42A8.95,8.95 0,0 0,13 21a9,9 0,0 0,0 -18z M12,8v5l4.28,2.54 .72,-1.21 -3.5,-2.08V8H12z",
    )
    val Settings = icon(
        "EinkSettings",
        "M19.43,12.98c.04,-.32 .07,-.65 .07,-.98s-.03,-.66 -.08,-.98l2.11,-1.65c.19,-.15 .24,-.42 .12,-.64l-2,-3.46a.49,.49 0,0 0,-.61 -.22l-2.49,1c-.52,-.4 -1.08,-.73 -1.69,-.98l-.38,-2.65A.49,.49 0,0 0,14 2h-4c-.25,0 -.45,.18 -.49,.42l-.38,2.65c-.61,.25 -1.17,.59 -1.69,.98l-2.49,-1a.49,.49 0,0 0,-.61 .22l-2,3.46a.49,.49 0,0 0,.12 .64l2.11,1.65c-.05,.32 -.09,.66 -.09,.98s.03,.66 .08,.98l-2.11,1.65a.49,.49 0,0 0,-.12 .64l2,3.46c.13,.22 .39,.3 .61,.22l2.49,-1c.52,.4 1.08,.73 1.69,.98l.38,2.65c.05,.24 .25,.42 .5,.42h4c.25,0 .46,-.18 .49,-.42l.38,-2.65c.61,-.25 1.17,-.58 1.69,-.98l2.49,1c.23,.09 .49,0 .61,-.22l2,-3.46a.49,.49 0,0 0,-.12 -.64z M12,15.5a3.5,3.5 0,1 1,0 -7 3.5,3.5 0,0 1,0 7z",
    )
    val Offline = icon(
        "EinkOffline",
        "M19,9h-4V3H9v6H5l7,7 7,-7z M5,18v2h14v-2H5z",
    )
    val Search = icon(
        "EinkSearch",
        "M15.5,14h-.79l-.28,-.27A6.47,6.47 0,0 0,16 9.5 6.5,6.5 0,1 0,9.5 16c1.61,0 3.09,-.59 4.23,-1.57l.27,.28v.79l5,4.99L20.49,19l-4.99,-5z M9.5,14C7.01,14 5,11.99 5,9.5S7.01,5 9.5,5 14,7.01 14,9.5 11.99,14 9.5,14z",
    )
    val Sun = icon(
        "EinkSun",
        "M12,7a5,5 0,1 0,0 10 5,5 0,0 0,0 -10z M11,1h2v3h-2z M11,20h2v3h-2z M4.22,5.64l1.42,-1.42 2.12,2.12 -1.42,1.42z M16.24,17.66l1.42,-1.42 2.12,2.12 -1.42,1.42z M1,11h3v2H1z M20,11h3v2h-3z M4.22,18.36l2.12,-2.12 1.42,1.42 -2.12,2.12z M16.24,6.34l2.12,-2.12 1.42,1.42 -2.12,2.12z",
    )
    val Moon = icon(
        "EinkMoon",
        "M12,3a9,9 0,1 0,9 9c0,-.46 -.04,-.92 -.1,-1.36a5.39,5.39 0,0 1,-4.4 2.26 5.4,5.4 0,0 1,-3.14 -9.8c-.44,-.06 -.9,-.1 -1.36,-.1z",
    )
    val Back = icon(
        "EinkBack",
        "M20,11H7.83l5.59,-5.59L12,4l-8,8 8,8 1.42,-1.41L7.83,13H20z",
    )
    val FullRefresh = icon(
        "EinkFullRefresh",
        "M17.65,6.35A8,8 0,1 0,19.73 14h-2.08a6,6 0,1 1,-1.41 -6.24L13,11h7V4z",
    )
    val Contrast = icon(
        "EinkContrast",
        "M12,2a10,10 0,1 0,0 20 10,10 0,0 0,0 -20z M12,4v16a8,8 0,0 1,0 -16z",
    )

    fun forMainTab(tab: EinkMainTab): ImageVector = when (tab) {
        EinkMainTab.HOME -> Home
        EinkMainTab.LIBRARIES -> Library
        EinkMainTab.COLLECTIONS -> Favorites
        EinkMainTab.READLISTS -> ReadLists
        EinkMainTab.HISTORY -> History
        EinkMainTab.SETTINGS -> Settings
    }

    private fun icon(name: String, path: String): ImageVector =
        ImageVector.Builder(name, 24.dp, 24.dp, 24f, 24f)
            .addPath(pathData = PathParser().parsePathString(path).toNodes(), fill = SolidColor(Color.Black))
            .build()
}
