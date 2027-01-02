// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.FilterChipDefaults
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Switch
import androidx.compose.material3.Tab
import androidx.compose.material3.TabRow
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp

/**
 * Mihon-style bottom Sort & Tri-State Filter drawer (`MA-P04`).
 * Genres and tags cycle cleanly through `NONE -> +INCLUDE -> -EXCLUDE -> NONE`.
 */
@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
internal fun StandardMihonFilterSheet(
    initialFilter: MihonLibraryFilterState,
    canViewNsfw: Boolean,
    genres: List<MihonTaxonomyStat>,
    tags: List<MihonTaxonomyStat>,
    onApply: (MihonLibraryFilterState) -> Unit,
    onDismiss: () -> Unit,
) {
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    var selectedTab by remember { mutableIntStateOf(0) }
    var draft by remember(initialFilter) { mutableStateOf(initialFilter.sanitizedForPermission(canViewNsfw)) }

    ModalBottomSheet(
        onDismissRequest = onDismiss,
        sheetState = sheetState,
    ) {
        Column(modifier = Modifier.fillMaxWidth()) {
            TabRow(selectedTabIndex = selectedTab) {
                Tab(selected = selectedTab == 0, onClick = { selectedTab = 0 }, text = { Text(mtr(MihonText.SORT)) })
                Tab(selected = selectedTab == 1, onClick = { selectedTab = 1 }, text = { Text(mtr(MihonText.FILTER)) })
            }

            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .weight(1f, fill = false)
                    .verticalScroll(rememberScrollState())
                    .padding(horizontal = 16.dp, vertical = 12.dp),
                verticalArrangement = Arrangement.spacedBy(14.dp),
            ) {
                if (selectedTab == 0) {
                    SortTabContent(draft = draft, onUpdate = { draft = it })
                } else {
                    FilterTabContent(
                        draft = draft,
                        canViewNsfw = canViewNsfw,
                        genres = genres,
                        tags = tags,
                        onUpdate = { draft = it },
                    )
                }
            }

            HorizontalDivider()
            Row(
                modifier = Modifier.fillMaxWidth().padding(horizontal = 16.dp, vertical = 10.dp),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                TextButton(onClick = { draft = draft.resetFilters() }) {
                    Text(mtr(MihonText.RESET))
                }
                Button(onClick = { onApply(draft) }) {
                    Text(mtr(MihonText.APPLY))
                }
            }
        }
    }
}

@Composable
private fun SortTabContent(
    draft: MihonLibraryFilterState,
    onUpdate: (MihonLibraryFilterState) -> Unit,
) {
    Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
        for (field in MihonSeriesSortField.entries) {
            val active = draft.sortField == field
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .clickable { onUpdate(draft.withSortField(field)) }
                    .padding(horizontal = 8.dp, vertical = 12.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                if (active && field.supportsDirection) {
                    Icon(
                        imageVector = if (draft.sortAscending) StandardMihonIcons.ArrowUp else StandardMihonIcons.ArrowDown,
                        contentDescription = if (draft.sortAscending) mtr(MihonText.ASCENDING) else mtr(MihonText.DESCENDING),
                        tint = MaterialTheme.colorScheme.primary,
                        modifier = Modifier.size(20.dp),
                    )
                } else if (active) {
                    Icon(
                        imageVector = StandardMihonIcons.Check,
                        contentDescription = null,
                        tint = MaterialTheme.colorScheme.primary,
                        modifier = Modifier.size(20.dp),
                    )
                } else {
                    Spacer(Modifier.size(20.dp))
                }
                Text(
                    text = mtr(field.labelKey),
                    style = MaterialTheme.typography.bodyLarge.copy(
                        fontWeight = if (active) FontWeight.SemiBold else FontWeight.Normal,
                    ),
                    color = if (active) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.onSurface,
                    modifier = Modifier.weight(1f),
                )
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun FilterTabContent(
    draft: MihonLibraryFilterState,
    canViewNsfw: Boolean,
    genres: List<MihonTaxonomyStat>,
    tags: List<MihonTaxonomyStat>,
    onUpdate: (MihonLibraryFilterState) -> Unit,
) {
    Column(verticalArrangement = Arrangement.spacedBy(14.dp)) {
        Text(mtr(MihonText.READ_STATUS), style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.SemiBold))
        FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
            for (rf in MihonReadFilter.entries) {
                FilterChip(
                    selected = draft.readFilter == rf,
                    onClick = { onUpdate(draft.copy(readFilter = rf)) },
                    label = { Text(mtr(rf.labelKey)) },
                )
            }
        }

        Text(mtr(MihonText.SCRAPE_STATUS), style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.SemiBold))
        FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
            for (sf in MihonScrapeFilter.entries) {
                FilterChip(
                    selected = draft.scrapeFilter == sf,
                    onClick = { onUpdate(draft.copy(scrapeFilter = sf)) },
                    label = { Text(mtr(sf.labelKey)) },
                )
            }
        }

        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Text(mtr(MihonText.MERGE_BANGUMI), style = MaterialTheme.typography.bodyMedium)
            Switch(
                checked = draft.mergeBangumi,
                onCheckedChange = { onUpdate(draft.copy(mergeBangumi = it)) },
            )
        }

        if (canViewNsfw) {
            Text(mtr(MihonText.NSFW_FILTER), style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.SemiBold))
            FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
                for (nf in MihonNsfwFilter.entries) {
                    FilterChip(
                        selected = draft.nsfwFilter == nf,
                        onClick = { onUpdate(draft.copy(nsfwFilter = nf)) },
                        label = { Text(mtr(nf.labelKey)) },
                    )
                }
            }
        }

        if (genres.isNotEmpty()) {
            Text(
                mtr(MihonText.GENRES_TRISTATE_HINT),
                style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.SemiBold),
            )
            FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
                for (g in genres.take(40)) {
                    TriStateTaxonomyChip(
                        name = g.name,
                        state = draft.genreStates[g.name] ?: MihonTriState.NONE,
                        onClick = { onUpdate(draft.cycleGenre(g.name)) },
                    )
                }
            }
        }

        if (tags.isNotEmpty()) {
            Text(
                mtr(MihonText.TAGS_TRISTATE_HINT),
                style = MaterialTheme.typography.titleSmall.copy(fontWeight = FontWeight.SemiBold),
            )
            FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
                for (t in tags.take(40)) {
                    TriStateTaxonomyChip(
                        name = t.name,
                        state = draft.tagStates[t.name] ?: MihonTriState.NONE,
                        onClick = { onUpdate(draft.cycleTag(t.name)) },
                    )
                }
            }
        }
        Spacer(Modifier.height(8.dp))
    }
}

@Composable
private fun TriStateTaxonomyChip(
    name: String,
    state: MihonTriState,
    onClick: () -> Unit,
) {
    val prefix = when (state) {
        MihonTriState.INCLUDE -> "+ "
        MihonTriState.EXCLUDE -> "− "
        MihonTriState.NONE -> ""
    }
    val colors = when (state) {
        MihonTriState.INCLUDE -> FilterChipDefaults.filterChipColors(
            selectedContainerColor = MaterialTheme.colorScheme.primaryContainer,
            selectedLabelColor = MaterialTheme.colorScheme.onPrimaryContainer,
        )
        MihonTriState.EXCLUDE -> FilterChipDefaults.filterChipColors(
            selectedContainerColor = MaterialTheme.colorScheme.errorContainer,
            selectedLabelColor = MaterialTheme.colorScheme.onErrorContainer,
        )
        MihonTriState.NONE -> FilterChipDefaults.filterChipColors()
    }
    FilterChip(
        selected = state != MihonTriState.NONE,
        onClick = onClick,
        colors = colors,
        label = { Text(prefix + name) },
    )
}
