// INVARIANT(§6.12)

package io.github.xjogger.fakekomga115.eink

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.RectangleShape
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import io.github.xjogger.fakekomga115.i18n.ctr

/**
 * Lightweight top-bar capsule button for e-ink shelf actions (`Offline`, `Search`, `Light/Dark`).
 * Deliberately excludes frontlight/brightness controls (Android e-ink system shade handles frontlight).
 */
@Composable
internal fun EinkTopBarCapsule(
    icon: ImageVector,
    label: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    active: Boolean = false,
    enabled: Boolean = true,
    showLabel: Boolean = true,
) {
    val tokens = LocalEinkPaletteTokens.current
    val shape = tokens.pillShape
    val bg = when {
        active -> tokens.accentBg
        !tokens.highContrastMono -> tokens.surfaceSubtle
        else -> tokens.surface
    }
    val fg = when {
        active -> tokens.accentInk
        !enabled -> tokens.inkMuted
        else -> tokens.ink
    }
    val borderWidth = if (tokens.highContrastMono && active) 2.dp else 1.dp
    val borderColor = when {
        active -> tokens.borderStrong
        tokens.highContrastMono -> tokens.borderStrong
        else -> tokens.borderSubtle
    }
    Row(
        modifier = modifier
            .heightIn(min = 36.dp)
            .background(bg, shape)
            .border(borderWidth, borderColor, shape)
            .clickable(enabled = enabled, role = Role.Button, onClick = onClick)
            .padding(horizontal = 9.dp, vertical = 6.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(4.dp),
    ) {
        Icon(
            imageVector = icon,
            contentDescription = if (showLabel) null else label,
            tint = fg,
            modifier = Modifier.size(16.dp),
        )
        if (showLabel) {
            Text(
                text = label,
                style = MaterialTheme.typography.labelMedium.copy(
                    fontWeight = if (active) FontWeight.Bold else FontWeight.Medium,
                ),
                color = fg,
                maxLines = 1,
                softWrap = false,
                overflow = TextOverflow.Clip,
            )
        }
    }
}

/**
 * Compact K1 shelf top bar:
 * - Left: Home view switcher (`Recent` / `Continue`), or sub-page Back + title, or tab title.
 * - Right: Lightweight icon capsules (`Offline`, `Search`, `Day/Night`). Settings lives in bottom tab #6,
 *   and no duplicate frontlight brightness button is ever placed here.
 */
@Composable
internal fun EinkShelfTopBar(
    route: EinkRoute,
    headerTitle: String,
    activeSearch: String,
    darkMode: Boolean,
    offlineCompletedCount: Int,
    onSelectHomeView: (EinkHomeView) -> Unit,
    onBackSubPage: () -> Unit,
    onOpenSearchDialog: () -> Unit,
    onToggleDarkMode: (() -> Unit)?,
    onOpenOfflineShelf: (() -> Unit)?,
    modifier: Modifier = Modifier,
) {
    val tokens = LocalEinkPaletteTokens.current
    Row(
        modifier = modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.SpaceBetween,
    ) {
        Row(
            modifier = Modifier.weight(1f),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            when (route) {
                is EinkRoute.Home -> {
                    for (homeView in EinkHomeView.entries) {
                        EinkMonoChip(
                            label = ctr(homeView.label),
                            selected = route.view == homeView,
                            onClick = { onSelectHomeView(homeView) },
                        )
                    }
                }
                is EinkRoute.CollectionDetail, is EinkRoute.ReadListDetail -> {
                    EinkTopBarCapsule(
                        icon = EinkIcons.Back,
                        label = ctr("返回"),
                        onClick = onBackSubPage,
                        showLabel = false,
                        modifier = Modifier.testTag("eink_topbar_back"),
                    )
                    Text(
                        text = headerTitle,
                        style = MaterialTheme.typography.titleMedium.copy(fontWeight = FontWeight.Bold),
                        color = tokens.ink,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                else -> {
                    Text(
                        text = headerTitle,
                        style = MaterialTheme.typography.titleMedium.copy(fontWeight = FontWeight.Bold),
                        color = tokens.ink,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
        }
        Row(
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            if (onOpenOfflineShelf != null) {
                val offlineLabel = if (offlineCompletedCount > 0) {
                    "${ctr("离线")} ($offlineCompletedCount)"
                } else {
                    ctr("离线")
                }
                EinkTopBarCapsule(
                    icon = EinkIcons.Offline,
                    label = offlineLabel,
                    onClick = onOpenOfflineShelf,
                    modifier = Modifier.testTag("eink_topbar_offline"),
                )
            }
            EinkTopBarCapsule(
                icon = EinkIcons.Search,
                label = if (activeSearch.isNotBlank()) ctr("搜索*") else ctr("搜索"),
                active = activeSearch.isNotBlank(),
                onClick = onOpenSearchDialog,
                modifier = Modifier.testTag("eink_topbar_search"),
            )
            if (onToggleDarkMode != null) {
                EinkTopBarCapsule(
                    icon = if (darkMode) EinkIcons.Sun else EinkIcons.Moon,
                    label = if (darkMode) ctr("日间") else ctr("夜间"),
                    onClick = onToggleDarkMode,
                    modifier = Modifier.testTag("eink_topbar_theme"),
                )
            }
        }
    }
}

/**
 * Compact frameless K1 pager bar (`«  ‹  1 / 5  ›  »`).
 * Tapping the centered `1 / 5` target opens the page-jump dialog; `«` and `»` jump to first/last page.
 */
@Composable
internal fun EinkPagerBar(
    currentPage: Int,
    totalPages: Int,
    totalElements: Long,
    loading: Boolean,
    onPrevious: () -> Unit,
    onNext: () -> Unit,
    onOpenJumpDialog: () -> Unit,
    modifier: Modifier = Modifier,
    onFirstPage: (() -> Unit)? = null,
    onLastPage: (() -> Unit)? = null,
) {
    val tokens = LocalEinkPaletteTokens.current
    val safeTotalPages = totalPages.coerceAtLeast(1)
    val safePage = currentPage.coerceIn(0, safeTotalPages - 1)
    val canPrev = !loading && safePage > 0
    val canNext = !loading && safePage + 1 < safeTotalPages
    val canJump = !loading && safeTotalPages > 1

    Column(modifier = modifier.fillMaxWidth().background(tokens.surface)) {
        EinkDivider(thickness = 1.dp)
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .heightIn(min = 40.dp)
                .padding(horizontal = 10.dp, vertical = 2.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.Center,
        ) {
            EinkFramelessPagerGlyph(
                glyph = "«",
                description = ctr("第一页"),
                enabled = canPrev,
                onClick = { onFirstPage?.invoke() ?: onPrevious() },
                modifier = Modifier.testTag("eink_pager_first"),
            )
            EinkFramelessPagerGlyph(
                glyph = "‹",
                description = ctr("上一页"),
                enabled = canPrev,
                onClick = onPrevious,
                modifier = Modifier.testTag("eink_pager_prev"),
            )
            val jumpShape = tokens.pillShape
            val jumpBg = if (!tokens.highContrastMono) tokens.surfaceSubtle else tokens.surface
            Box(
                modifier = Modifier
                    .testTag("eink_pager_jump")
                    .padding(horizontal = 6.dp)
                    .widthIn(min = 76.dp)
                    .heightIn(min = 34.dp)
                    .background(jumpBg, jumpShape)
                    .clickable(enabled = canJump, role = Role.Button, onClick = onOpenJumpDialog)
                    .padding(horizontal = 14.dp, vertical = 5.dp),
                contentAlignment = Alignment.Center,
            ) {
                Text(
                    text = "${safePage + 1} / $safeTotalPages",
                    style = MaterialTheme.typography.labelLarge.copy(
                        fontWeight = FontWeight.Bold,
                        fontFeatureSettings = "tnum",
                    ),
                    color = tokens.ink,
                    maxLines = 1,
                    softWrap = false,
                )
            }
            EinkFramelessPagerGlyph(
                glyph = "›",
                description = ctr("下一页"),
                enabled = canNext,
                onClick = onNext,
                modifier = Modifier.testTag("eink_pager_next"),
            )
            EinkFramelessPagerGlyph(
                glyph = "»",
                description = ctr("末页"),
                enabled = canNext,
                onClick = { onLastPage?.invoke() ?: onNext() },
                modifier = Modifier.testTag("eink_pager_last"),
            )
        }
        if (totalElements < 0L) {
            Spacer(modifier = Modifier.height(0.dp))
        }
    }
}

@Composable
private fun EinkFramelessPagerGlyph(
    glyph: String,
    description: String,
    enabled: Boolean,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val tokens = LocalEinkPaletteTokens.current
    val fg = when {
        enabled -> tokens.ink
        !tokens.highContrastMono -> tokens.inkMuted
        else -> tokens.ink
    }
    Box(
        modifier = modifier
            .widthIn(min = 40.dp)
            .heightIn(min = 36.dp)
            .clickable(enabled = enabled, role = Role.Button, onClick = onClick)
            .semantics { contentDescription = description }
            .padding(horizontal = 8.dp, vertical = 4.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = glyph,
            style = MaterialTheme.typography.titleMedium.copy(
                fontWeight = if (enabled) FontWeight.Bold else FontWeight.Normal,
            ),
            color = fg,
            textAlign = TextAlign.Center,
            maxLines = 1,
            softWrap = false,
        )
    }
}

/**
 * 6-Tab K1 e-ink bottom navigation bar (`Home | Library | Saved | Lists | History | Settings`).
 * Uses a clean centered 3dp bottom active bar instead of a full inverted black block, and supports
 * both `icon_text` (default) and `icon_only` display modes.
 */
@Composable
internal fun EinkBottomNavBar(
    activeTab: EinkMainTab,
    onSelectTab: (EinkMainTab) -> Unit,
    modifier: Modifier = Modifier,
    style: EinkBottomBarStyle = LocalEinkBottomBarStyle.current,
    hasUpdateBadge: Boolean = false,
) {
    val tokens = LocalEinkPaletteTokens.current
    val isIconOnly = style == EinkBottomBarStyle.ICON_ONLY
    Column(
        modifier = modifier
            .fillMaxWidth()
            .background(tokens.surface)
            .testTag("eink_bottom_nav_bar"),
    ) {
        EinkDivider(thickness = 1.dp)
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .heightIn(min = if (isIconOnly) 48.dp else 56.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            val tabs = EinkMainTab.entries
            for (tab in tabs) {
                val selected = tab == activeTab
                val label = ctr(tab.label)
                val fg = if (selected) tokens.ink else tokens.inkMuted
                Column(
                    modifier = Modifier
                        .weight(1f)
                        .heightIn(min = if (isIconOnly) 48.dp else 56.dp)
                        .background(tokens.surface)
                        .selectable(
                            selected = selected,
                            role = Role.Tab,
                            onClick = { onSelectTab(tab) },
                        )
                        .padding(horizontal = 2.dp, vertical = 4.dp),
                    horizontalAlignment = Alignment.CenterHorizontally,
                    verticalArrangement = Arrangement.SpaceBetween,
                ) {
                    Spacer(modifier = Modifier.height(1.dp))
                    Column(
                        horizontalAlignment = Alignment.CenterHorizontally,
                        verticalArrangement = Arrangement.spacedBy(2.dp),
                    ) {
                        Box(contentAlignment = Alignment.TopEnd) {
                            Icon(
                                imageVector = EinkIcons.forMainTab(tab),
                                contentDescription = if (isIconOnly) label else null,
                                tint = fg,
                                modifier = Modifier.size(if (isIconOnly) 22.dp else 20.dp),
                            )
                            if (tab == EinkMainTab.SETTINGS && hasUpdateBadge) {
                                Box(
                                    modifier = Modifier
                                        .size(6.dp)
                                        .background(
                                            color = tokens.ink,
                                            shape = if (tokens.highContrastMono) RectangleShape else CircleShape,
                                        ),
                                )
                            }
                        }
                        if (!isIconOnly) {
                            Text(
                                text = label,
                                style = MaterialTheme.typography.labelSmall.copy(
                                    fontSize = 11.sp,
                                    lineHeight = 13.sp,
                                    fontWeight = if (selected) FontWeight.Bold else FontWeight.Normal,
                                ),
                                color = fg,
                                maxLines = 1,
                                softWrap = false,
                                overflow = TextOverflow.Clip,
                                textAlign = TextAlign.Center,
                            )
                        }
                    }
                    // Centered 3dp active indicator bar (44% cell width, capped at 44dp).
                    Box(
                        modifier = Modifier
                            .fillMaxWidth(0.44f)
                            .widthIn(max = 44.dp)
                            .height(tokens.activeIndicatorHeight)
                            .background(if (selected) tokens.ink else tokens.surface),
                    )
                }
            }
        }
    }
}
