package database

// INVARIANT(§1.3, §2.8, §2.9)

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/cjk"
)

const (
	bookshelfTagsDefaultLimit       = 20
	bookshelfTagsSearchDefaultLimit = 30
	bookshelfTagsMaxLimit           = 100
	bookshelfGenresDefaultLimit     = 100
	bookshelfGenresMaxLimit         = 500
)

// TaxonomyStat represents a single tag or genre with its deduplicated series count.
type TaxonomyStat struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// TaxonomyStatsResult is the response contract for /admin/api/bookshelf/{tags,genres}.
type TaxonomyStatsResult struct {
	Items       []TaxonomyStat `json:"items"`
	TotalUnique int            `json:"totalUnique"`
	Truncated   bool           `json:"truncated"`
}

// BookshelfTaxonomyQuery configures bookshelf tag/genre aggregation and search.
type BookshelfTaxonomyQuery struct {
	LibraryIDs []string
	Query      string
	NSFWMode   string // "", "all", "exclude"/"false", "only"/"true"
	Limit      int
}

type cachedTaxonomyStat struct {
	Name      string
	Count     int
	SearchKey string // precomputed cjk.SearchKey(Name) for CJK/NFD/case-folded instant search
	LowerName string // precomputed asciiLower(Name) for pure-symbol fallback matching
}

// BookshelfTagStats returns visible series+book tags ordered by series count DESC,
// name COLLATE NOCASE ASC (default Top 20) or ranked by CJK-folded query match.
// Global views reuse enabledLibraryIDs (excluding union physical member libraries to
// prevent double-counting) and enforce fail-closed UserScope + NSFW isolation.
func (s *Store) BookshelfTagStats(ctx context.Context, q BookshelfTaxonomyQuery) (TaxonomyStatsResult, error) {
	return s.bookshelfTaxonomyStats(ctx, true, q)
}

// BookshelfGenreStats returns visible series genres ordered by series count DESC,
// name COLLATE NOCASE ASC (default Top 100) or ranked by CJK-folded query match.
func (s *Store) BookshelfGenreStats(ctx context.Context, q BookshelfTaxonomyQuery) (TaxonomyStatsResult, error) {
	return s.bookshelfTaxonomyStats(ctx, false, q)
}

func (s *Store) bookshelfTaxonomyStats(ctx context.Context, isTags bool, q BookshelfTaxonomyQuery) (TaxonomyStatsResult, error) {
	empty := TaxonomyStatsResult{Items: []TaxonomyStat{}}

	nsfwPolicy := s.resolveSeriesNSFWPolicy(ctx, q.NSFWMode, false, nil, nil)
	if nsfwPolicy.emptyResult {
		return empty, nil
	}
	effectiveNSFW := nsfwPolicy.mode

	// Match SeriesPage visibility: empty library_id uses enabledLibraryIDs (DisplaysLibrary,
	// excluding disabled libraries, union physical members, and user_hidden_libraries);
	// explicit library_id enforces AllowsLibrary on top-level enabled non-member libraries.
	allowedLibs, err := s.catalogLibraryIDs(ctx, q.LibraryIDs)
	if err != nil {
		return empty, err
	}
	libs, noLibs := intersectLibraryIDs(q.LibraryIDs, allowedLibs)
	if noLibs {
		return empty, nil
	}

	defaultNSFW := "exclude"
	if s.ShowNSFW(ctx) {
		defaultNSFW = "all"
	}
	kind := "genres"
	if isTags {
		kind = "tags"
	}
	cacheKey := bookshelfTaxonomyCacheKey(kind, q.LibraryIDs, libs, effectiveNSFW, defaultNSFW)

	allStats, err := shelfCached(ctx, s, cacheKey, false, func(ctx context.Context) ([]cachedTaxonomyStat, error) {
		return s.queryBookshelfTaxonomyStats(ctx, isTags, q.LibraryIDs, libs, effectiveNSFW)
	})
	if err != nil {
		return empty, err
	}

	search := strings.TrimSpace(q.Query)
	limit := normalizeBookshelfTaxonomyLimit(isTags, search != "", q.Limit)
	return sliceBookshelfTaxonomyStats(allStats, search, limit), nil
}

func normalizeBookshelfTaxonomyLimit(isTags, hasQuery bool, raw int) int {
	if isTags {
		if raw <= 0 {
			if hasQuery {
				return bookshelfTagsSearchDefaultLimit
			}
			return bookshelfTagsDefaultLimit
		}
		return min(raw, bookshelfTagsMaxLimit)
	}
	if raw <= 0 {
		return bookshelfGenresDefaultLimit
	}
	return min(raw, bookshelfGenresMaxLimit)
}

func bookshelfTaxonomyCacheKey(kind string, requestedLibs, resolvedLibs []string, effectiveNSFW, defaultNSFW string) string {
	base := "taxonomy:bookshelf_" + kind
	if len(requestedLibs) == 0 && effectiveNSFW == defaultNSFW {
		return base
	}
	sorted := slices.Clone(resolvedLibs)
	slices.Sort(sorted)
	encoded, _ := json.Marshal(sorted)
	return base + ":" + effectiveNSFW + ":" + string(encoded)
}

func sliceBookshelfTaxonomyStats(all []cachedTaxonomyStat, search string, limit int) TaxonomyStatsResult {
	if len(all) == 0 {
		return TaxonomyStatsResult{Items: []TaxonomyStat{}}
	}
	if search == "" {
		take := min(limit, len(all))
		items := make([]TaxonomyStat, take)
		for i := 0; i < take; i++ {
			items[i] = TaxonomyStat{Name: all[i].Name, Count: all[i].Count}
		}
		return TaxonomyStatsResult{
			Items:       items,
			TotalUnique: len(all),
			Truncated:   len(all) > take,
		}
	}

	qKey := cjk.SearchKey(search)
	qLower := asciiLower(search)
	var exact, prefix, contains []TaxonomyStat
	for _, entry := range all {
		var tier int
		if qKey != "" {
			switch {
			case entry.SearchKey == qKey:
				tier = 1
			case strings.HasPrefix(entry.SearchKey, qKey):
				tier = 2
			case strings.Contains(entry.SearchKey, qKey):
				tier = 3
			}
		} else {
			switch {
			case entry.LowerName == qLower:
				tier = 1
			case strings.HasPrefix(entry.LowerName, qLower):
				tier = 2
			case strings.Contains(entry.LowerName, qLower):
				tier = 3
			}
		}
		switch tier {
		case 1:
			exact = append(exact, TaxonomyStat{Name: entry.Name, Count: entry.Count})
		case 2:
			prefix = append(prefix, TaxonomyStat{Name: entry.Name, Count: entry.Count})
		case 3:
			contains = append(contains, TaxonomyStat{Name: entry.Name, Count: entry.Count})
		}
	}

	totalMatched := len(exact) + len(prefix) + len(contains)
	if totalMatched == 0 {
		return TaxonomyStatsResult{Items: []TaxonomyStat{}}
	}
	take := min(limit, totalMatched)
	items := make([]TaxonomyStat, 0, take)
	for _, bucket := range [][]TaxonomyStat{exact, prefix, contains} {
		if len(items) >= take {
			break
		}
		need := take - len(items)
		if len(bucket) > need {
			bucket = bucket[:need]
		}
		items = append(items, bucket...)
	}
	return TaxonomyStatsResult{
		Items:       items,
		TotalUnique: totalMatched,
		Truncated:   totalMatched > take,
	}
}

type taxonomyCountBucket struct {
	count     int
	firstName string
	firstCnt  int
	variants  map[string]int
}

type taxonomyAggregator struct {
	buckets map[string]*taxonomyCountBucket
}

func newTaxonomyAggregator() *taxonomyAggregator {
	return &taxonomyAggregator{buckets: make(map[string]*taxonomyCountBucket)}
}

func (a *taxonomyAggregator) add(lower, display string) {
	b := a.buckets[lower]
	if b == nil {
		a.buckets[lower] = &taxonomyCountBucket{
			count:     1,
			firstName: display,
			firstCnt:  1,
		}
		return
	}
	b.count++
	if b.variants == nil {
		if b.firstName == display {
			b.firstCnt++
			return
		}
		b.variants = map[string]int{
			b.firstName: b.firstCnt,
			display:     1,
		}
		return
	}
	b.variants[display]++
}

func (a *taxonomyAggregator) replaceDisplay(lower, oldDisplay, newDisplay string) {
	if oldDisplay == newDisplay {
		return
	}
	b := a.buckets[lower]
	if b == nil {
		return
	}
	if b.variants == nil {
		b.variants = map[string]int{b.firstName: b.firstCnt}
	}
	if cnt := b.variants[oldDisplay]; cnt > 1 {
		b.variants[oldDisplay] = cnt - 1
	} else {
		delete(b.variants, oldDisplay)
	}
	b.variants[newDisplay]++
}

func (a *taxonomyAggregator) finalize() []cachedTaxonomyStat {
	if len(a.buckets) == 0 {
		return []cachedTaxonomyStat{}
	}
	out := make([]cachedTaxonomyStat, 0, len(a.buckets))
	for lower, b := range a.buckets {
		bestName := b.firstName
		if b.variants != nil {
			bestCnt := -1
			for name, cnt := range b.variants {
				if cnt > bestCnt || (cnt == bestCnt && name < bestName) {
					bestName, bestCnt = name, cnt
				}
			}
		}
		out = append(out, cachedTaxonomyStat{
			Name:      bestName,
			Count:     b.count,
			SearchKey: cjk.SearchKey(bestName),
			LowerName: lower,
		})
	}
	slices.SortFunc(out, func(x, y cachedTaxonomyStat) int {
		if x.Count != y.Count {
			if x.Count > y.Count {
				return -1
			}
			return 1
		}
		return compareASCIINocase(x.Name, y.Name)
	})
	return out
}

func (s *Store) queryBookshelfTaxonomyStats(
	ctx context.Context,
	isTags bool,
	requestedLibs, libs []string,
	effectiveNSFW string,
) ([]cachedTaxonomyStat, error) {
	if len(libs) == 0 {
		return []cachedTaxonomyStat{}, nil
	}

	if effectiveNSFW == "only" {
		seriesIDs, err := s.loadNSFWOnlySeriesIDs(ctx, libs)
		if err != nil || len(seriesIDs) == 0 {
			return []cachedTaxonomyStat{}, err
		}
		if len(seriesIDs) <= narrowTaxonomySeriesThreshold {
			return s.queryBookshelfTaxonomyNarrowNSFWOnly(ctx, isTags, libs)
		}
		visible := make(map[string]uint32, len(seriesIDs))
		for i, sid := range seriesIDs {
			visible[sid] = uint32(i + 1)
		}
		return s.queryBookshelfTaxonomyWide(ctx, isTags, visible)
	}

	narrow, err := s.isNarrowLibrarySubset(ctx, requestedLibs, libs)
	if err != nil {
		return nil, err
	}
	if narrow {
		return s.queryBookshelfTaxonomyNarrow(ctx, isTags, libs, effectiveNSFW == "exclude")
	}

	visible, err := s.loadWideVisibleSeriesMap(ctx, libs, effectiveNSFW == "exclude")
	if err != nil || len(visible) == 0 {
		return []cachedTaxonomyStat{}, err
	}
	return s.queryBookshelfTaxonomyWide(ctx, isTags, visible)
}

func (s *Store) loadNSFWOnlySeriesIDs(ctx context.Context, libs []string) ([]string, error) {
	args := make([]any, len(libs))
	for i, id := range libs {
		args[i] = id
	}
	rows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT sm.series_id
FROM series_metadata sm INDEXED BY idx_series_metadata_nsfw_series
CROSS JOIN series s ON s.id=sm.series_id
WHERE sm.is_nsfw=1 AND s.library_id IN (?...)`, len(libs)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var sid string
		if err := rows.Scan(&sid); err != nil {
			return nil, err
		}
		ids = append(ids, sid)
	}
	return ids, rows.Err()
}

// loadWideVisibleSeriesMap loads visible series IDs using covering index seeks on
// series(library_id, ..., id) and series_metadata(is_nsfw, series_id), avoiding any
// base-table scan or SQLite TEMP B-TREE.
func (s *Store) loadWideVisibleSeriesMap(ctx context.Context, libs []string, excludeNSFW bool) (map[string]uint32, error) {
	args := make([]any, len(libs))
	for i, id := range libs {
		args[i] = id
	}
	rows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`SELECT s.id FROM series s WHERE s.library_id IN (?...)`, len(libs)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	visible := make(map[string]uint32)
	var nextID uint32 = 1
	for rows.Next() {
		var sid string
		if err := rows.Scan(&sid); err != nil {
			return nil, err
		}
		visible[sid] = nextID
		nextID++
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()
	if !excludeNSFW || len(visible) == 0 {
		return visible, nil
	}

	nsfwRows, err := s.db.QueryContext(ctx, `
SELECT sm.series_id
FROM series_metadata sm INDEXED BY idx_series_metadata_nsfw_series
WHERE sm.is_nsfw=1`)
	if err != nil {
		return nil, err
	}
	defer nsfwRows.Close()
	for nsfwRows.Next() {
		var sid string
		if err := nsfwRows.Scan(&sid); err != nil {
			return nil, err
		}
		delete(visible, sid)
	}
	return visible, nsfwRows.Err()
}

// queryBookshelfTaxonomyNarrow drives from series(library_id) via CROSS JOIN onto
// composite PK covering indexes (series_id, tag|genre) so SQLite never falls back to
// full table scans under ANALYZE/stale stats and emits zero TEMP B-TREE.
func (s *Store) queryBookshelfTaxonomyNarrow(ctx context.Context, isTags bool, libs []string, excludeNSFW bool) ([]cachedTaxonomyStat, error) {
	args := make([]any, len(libs))
	for i, id := range libs {
		args[i] = id
	}
	nsfwClause := ""
	if excludeNSFW {
		nsfwClause = ` AND NOT EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=s.id AND sm.is_nsfw=1)`
	}
	seenPerSeries := make(map[string]map[string]struct{})
	agg := newTaxonomyAggregator()

	scanTable := func(table, col string) error {
		//nolint:gosec // G202: table/col/nsfwClause are internal static SQL fragments; library IDs are bound placeholders
		rows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT s.id, t.`+col+`
FROM series s
CROSS JOIN `+table+` t ON t.series_id=s.id
WHERE s.library_id IN (?...)`+nsfwClause+` AND t.`+col+`<>''`, len(libs)), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var sid, rawVal string
			if err := rows.Scan(&sid, &rawVal); err != nil {
				return err
			}
			trimmed := strings.TrimSpace(rawVal)
			if trimmed == "" {
				continue
			}
			lower := asciiLower(trimmed)
			seen := seenPerSeries[sid]
			if seen == nil {
				seen = make(map[string]struct{}, 4)
				seenPerSeries[sid] = seen
			}
			if _, dup := seen[lower]; dup {
				continue
			}
			seen[lower] = struct{}{}
			agg.add(lower, trimmed)
		}
		return rows.Err()
	}

	if isTags {
		if err := scanTable("series_tags", "tag"); err != nil {
			return nil, err
		}
		if err := scanTable("series_book_tags", "tag"); err != nil {
			return nil, err
		}
	} else {
		if err := scanTable("series_genres", "genre"); err != nil {
			return nil, err
		}
	}
	return agg.finalize(), nil
}

func (s *Store) queryBookshelfTaxonomyNarrowNSFWOnly(ctx context.Context, isTags bool, libs []string) ([]cachedTaxonomyStat, error) {
	args := make([]any, len(libs))
	for i, id := range libs {
		args[i] = id
	}
	seenPerSeries := make(map[string]map[string]struct{})
	agg := newTaxonomyAggregator()

	scanTable := func(table, col string) error {
		//nolint:gosec // G202: table/col are internal static SQL identifiers; library IDs are bound placeholders
		rows, err := s.db.QueryContext(ctx, ExpandInPlaceholders(`
SELECT sm.series_id, t.`+col+`
FROM series_metadata sm INDEXED BY idx_series_metadata_nsfw_series
CROSS JOIN series s ON s.id=sm.series_id
CROSS JOIN `+table+` t ON t.series_id=s.id
WHERE sm.is_nsfw=1 AND s.library_id IN (?...) AND t.`+col+`<>''`, len(libs)), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var sid, rawVal string
			if err := rows.Scan(&sid, &rawVal); err != nil {
				return err
			}
			trimmed := strings.TrimSpace(rawVal)
			if trimmed == "" {
				continue
			}
			lower := asciiLower(trimmed)
			seen := seenPerSeries[sid]
			if seen == nil {
				seen = make(map[string]struct{}, 4)
				seenPerSeries[sid] = seen
			}
			if _, dup := seen[lower]; dup {
				continue
			}
			seen[lower] = struct{}{}
			agg.add(lower, trimmed)
		}
		return rows.Err()
	}

	if isTags {
		if err := scanTable("series_tags", "tag"); err != nil {
			return nil, err
		}
		if err := scanTable("series_book_tags", "tag"); err != nil {
			return nil, err
		}
	} else {
		if err := scanTable("series_genres", "genre"); err != nil {
			return nil, err
		}
	}
	return agg.finalize(), nil
}

// queryBookshelfTaxonomyWide streams covering NOCASE indexes in sorted (value, series_id)
// order one cursor at a time (safe even with MaxOpenConns=1) with zero SQLite TEMP B-TREE.
func (s *Store) queryBookshelfTaxonomyWide(ctx context.Context, isTags bool, visible map[string]uint32) ([]cachedTaxonomyStat, error) {
	agg := newTaxonomyAggregator()

	if !isTags {
		if err := s.streamWideCoveringTaxonomy(ctx, "series_genres", "genre", "idx_series_genres_genre", visible, nil, agg, false); err != nil {
			return nil, err
		}
		return agg.finalize(), nil
	}

	// Pass 1: stream series_book_tags first and remember only (lowerTag -> sIdx -> spelling)
	// so Pass 2 over series_tags deduplicates cross-table overlap in O(1) without holding two SQLite cursors,
	// while preferring series_tags display casing identically to the narrow path.
	bookTagSeries := make(map[string]map[uint32]string)
	if err := s.streamWideCoveringTaxonomy(ctx, "series_book_tags", "tag", "idx_series_book_tags_nocase", visible, bookTagSeries, agg, true); err != nil {
		return nil, err
	}
	if err := s.streamWideCoveringTaxonomy(ctx, "series_tags", "tag", "idx_series_tags_tag", visible, bookTagSeries, agg, false); err != nil {
		return nil, err
	}
	return agg.finalize(), nil
}

func (s *Store) streamWideCoveringTaxonomy(
	ctx context.Context,
	table, col, indexName string,
	visible map[string]uint32,
	crossTableSeen map[string]map[uint32]string,
	agg *taxonomyAggregator,
	recordCrossTable bool,
) error {
	//nolint:gosec // G202: table/col/indexName are internal static SQL identifiers
	rows, err := s.db.QueryContext(ctx,
		`SELECT t.`+col+`, t.series_id FROM `+table+` t INDEXED BY `+indexName+` WHERE t.`+col+` COLLATE NOCASE > ''`)
	if err != nil {
		return err
	}
	defer rows.Close()

	var (
		lastLower     string
		lastSID       string
		untrimmedSeen map[string]map[uint32]struct{}
	)
	for rows.Next() {
		var rawVal, sid string
		if err := rows.Scan(&rawVal, &sid); err != nil {
			return err
		}
		sIdx, ok := visible[sid]
		if !ok {
			continue
		}
		trimmed := strings.TrimSpace(rawVal)
		if trimmed == "" {
			continue
		}
		lower := asciiLower(trimmed)
		if rawVal != trimmed {
			// Guard against untrimmed legacy/test rows whose whitespace breaks COLLATE NOCASE adjacency.
			if untrimmedSeen == nil {
				untrimmedSeen = make(map[string]map[uint32]struct{})
			}
			set := untrimmedSeen[lower]
			if set == nil {
				set = make(map[uint32]struct{}, 2)
				untrimmedSeen[lower] = set
			}
			if _, dup := set[sIdx]; dup {
				continue
			}
			set[sIdx] = struct{}{}
		} else {
			if lower == lastLower && sid == lastSID {
				continue
			}
			if untrimmedSeen != nil {
				if set := untrimmedSeen[lower]; set != nil {
					if _, dup := set[sIdx]; dup {
						continue
					}
				}
			}
			if !recordCrossTable && crossTableSeen != nil && lower != lastLower && lastLower != "" {
				delete(crossTableSeen, lastLower)
			}
			lastLower, lastSID = lower, sid
		}

		if crossTableSeen != nil {
			if recordCrossTable {
				set := crossTableSeen[lower]
				if set == nil {
					set = make(map[uint32]string, 4)
					crossTableSeen[lower] = set
				}
				if _, dup := set[sIdx]; dup {
					continue
				}
				set[sIdx] = trimmed
			} else if set := crossTableSeen[lower]; set != nil {
				if prevDisplay, already := set[sIdx]; already {
					agg.replaceDisplay(lower, prevDisplay, trimmed)
					continue
				}
			}
		}
		agg.add(lower, trimmed)
	}
	return rows.Err()
}
