package database

// INVARIANT(§1.3, §2.8)

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cjk"
)

const (
	defaultLargeUnpagedBooksThreshold = 2000
	defaultMaxUnpagedSeries           = 50000
	defaultMaxUnpagedBooks            = 10000
	progressTombstoneRetention        = 90 * 24 * time.Hour
	sqlInChunkSize                    = 400
)

var (
	unpagedSeriesLimitOverride atomic.Int64
	unpagedBooksLimitOverride  atomic.Int64
)

func unpagedSeriesLimit() int {
	if v := unpagedSeriesLimitOverride.Load(); v > 0 {
		return int(v)
	}
	return defaultMaxUnpagedSeries
}

func unpagedBooksLimit() int {
	if v := unpagedBooksLimitOverride.Load(); v > 0 {
		return int(v)
	}
	return defaultMaxUnpagedBooks
}

// SetUnpagedLimitsForTest overrides the unpaged query result caps for tests and
// returns a function that restores the previous limits.
func SetUnpagedLimitsForTest(seriesLimit, booksLimit int) func() {
	prevSeries := unpagedSeriesLimitOverride.Swap(int64(seriesLimit))
	prevBooks := unpagedBooksLimitOverride.Swap(int64(booksLimit))
	return func() {
		unpagedSeriesLimitOverride.Store(prevSeries)
		unpagedBooksLimitOverride.Store(prevBooks)
	}
}

// FilterNode represents a recursive boolean condition tree for SeriesQuery and BookQuery.
type FilterNode struct {
	AllOf      []FilterNode
	AnyOf      []FilterNode
	Field      string
	Op         string
	Value      string
	Role       string
	BoolValue  *bool
	ConstTrue  bool
	ConstFalse bool
}

func (n *FilterNode) needsSeriesFTS() bool {
	if n == nil {
		return false
	}
	for i := range n.AllOf {
		if n.AllOf[i].needsSeriesFTS() {
			return true
		}
	}
	for i := range n.AnyOf {
		if n.AnyOf[i].needsSeriesFTS() {
			return true
		}
	}
	switch strings.ToLower(strings.TrimSpace(n.Field)) {
	case "publisher":
		val := strings.TrimSpace(n.Value)
		return val != "" && cjk.SearchKey(val) != "" && safeFTSQueryPhrase(val) != ""
	case "tag", "genre":
		if strings.EqualFold(strings.TrimSpace(n.Op), "isnot") {
			return false
		}
		val := strings.TrimSpace(n.Value)
		return val != "" && cjk.SearchKey(val) != "" && safeFTSQueryPhrase(val) != ""
	case "author":
		if strings.TrimSpace(n.Role) != "" {
			return false
		}
		val := strings.TrimSpace(n.Value)
		return val != "" && cjk.SearchKey(val) != "" && safeFTSQueryPhrase(val) != ""
	default:
		return false
	}
}

func seriesQueryNeedsFTS(q SeriesQuery) bool {
	if sNeed, _ := searchExprNeedsFTS(q.Search); sNeed {
		return true
	}
	return taxonomyValuesNeedSeriesFTS(q.Publishers) ||
		taxonomyValuesNeedSeriesFTS(q.Authors) ||
		taxonomyValuesNeedSeriesFTS(q.Tags) ||
		taxonomyValuesNeedSeriesFTS(q.Genres) ||
		anyTaxonomyValueNeedsSeriesFTS(q.IncludeAllTags) ||
		anyTaxonomyValueNeedsSeriesFTS(q.IncludeAllGenres) ||
		q.Filter.needsSeriesFTS()
}

func bookQueryNeedsFTS(q BookQuery) (needSeries, needBooks bool) {
	needSeries, needBooks = searchExprNeedsFTS(q.Search)
	if !needSeries {
		needSeries = taxonomyValuesNeedSeriesFTS(q.Tags) ||
			taxonomyValuesNeedSeriesFTS(q.Authors) ||
			q.Filter.needsSeriesFTS()
	}
	return needSeries, needBooks
}

func normalizeCatalogSort(sortValue string) string {
	sortValue = strings.ToLower(strings.TrimSpace(sortValue))
	if sortValue == "" {
		return ""
	}
	field, dir, hasDir := strings.Cut(sortValue, ",")
	field = strings.TrimSpace(field)
	switch field {
	case "lastmodified":
		field = "lastmodifieddate"
	case "created":
		field = "createddate"
	}
	if !hasDir {
		return field
	}
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return field
	}
	return field + "," + dir
}

type SeriesQuery struct {
	Search           string
	LibraryIDs       []string
	CollectionIDs    []string
	ReadStatus       []string
	Statuses         []string
	Genres           []string
	Tags             []string
	IncludeAllGenres []string // multi-select genre AND intersection
	IncludeAllTags   []string // multi-select tag AND intersection (series_tags + series_book_tags)
	ExcludeGenres    []string // multi-select genre AND NOT exclusion
	ExcludeTags      []string // multi-select tag AND NOT exclusion (series_tags + series_book_tags)
	Publishers       []string
	Authors          []string
	Languages        []string
	ScrapeStatus     string
	IncludeHidden    bool
	GroupBangumi     bool
	NSFWMode         string // "" = follow ShowNSFW(ctx), "all" = both, "only" = nsfw only, "exclude" = non-nsfw only
	OneShot          *bool
	Filter           *FilterNode
	Empty            bool
	Page             int
	Size             int
	Unpaged          bool
	Sort             string
	Sorts            []string
	SearchFallback   *SearchFallbackInfo
}

type BookQuery struct {
	Search             string
	LibraryIDs         []string
	ReadListIDs        []string
	SeriesID           string
	DirectSeriesAccess bool // Opening a known series uses authorization without the personal display filter.
	ReadStatus         []string
	Tags               []string
	Authors            []string
	OneShot            *bool
	Filter             *FilterNode
	Empty              bool
	Page               int
	Size               int
	Unpaged            bool
	Offset             int // Explicit positive row offset for series detail pagination.
	Sort               string
	Sorts              []string
	SearchFallback     *SearchFallbackInfo
}

func (s *Store) largeUnpagedThreshold() int64 {
	if s.unpagedBookThreshold > 0 {
		return s.unpagedBookThreshold
	}
	return defaultLargeUnpagedBooksThreshold
}

// ClampSeriesPageSize normalizes series, author, and on-deck page sizes:
// non-positive values default to 20; values above 500 clamp to 500 so HTTP
// makePage and SQLite LIMIT share the exact same effective page size.
func ClampSeriesPageSize(size int) int {
	if size <= 0 {
		return 20
	}
	if size > 500 {
		return 500
	}
	return size
}

// ClampBookPageSize normalizes book page sizes:
// non-positive values default to 20; values above 1000 clamp to 1000.
func ClampBookPageSize(size int) int {
	if size <= 0 {
		return 20
	}
	if size > 1000 {
		return 1000
	}
	return size
}

// ClampCollectionPageSize normalizes collection and readlist page sizes:
// non-positive values default to 20; values above 500 clamp to 500.
func ClampCollectionPageSize(size int) int {
	if size <= 0 {
		return 20
	}
	if size > 500 {
		return 500
	}
	return size
}

func (q SeriesQuery) normalizedPage() SeriesQuery {
	if q.Page < 0 {
		q.Page = 0
	}
	q.Size = ClampSeriesPageSize(q.Size)
	return q
}

func clampedPageOffset(page, size int) int {
	if page <= 0 || size <= 0 {
		return 0
	}
	if page > math.MaxInt/size {
		return math.MaxInt
	}
	return page * size
}

func (q SeriesQuery) offset() int {
	return clampedPageOffset(q.Page, q.Size)
}

func (q SeriesQuery) hasSeriesFilters() bool {
	return strings.TrimSpace(q.Search) != "" || strings.TrimSpace(q.ScrapeStatus) != "" ||
		strings.TrimSpace(q.NSFWMode) != "" ||
		q.OneShot != nil || q.Filter != nil ||
		len(q.CollectionIDs)+len(q.ReadStatus)+len(q.Tags)+len(q.Genres)+
			len(q.IncludeAllTags)+len(q.IncludeAllGenres)+len(q.ExcludeTags)+len(q.ExcludeGenres)+
			len(q.Statuses)+len(q.Publishers)+len(q.Authors)+len(q.Languages) != 0
}

type resolvedNSFWPolicy struct {
	mode        string // "all", "only", or "exclude"
	emptyResult bool   // fail-closed or logically contradictory -> return empty immediately
}

func (s *Store) resolveSeriesNSFWPolicy(ctx context.Context, rawMode string, includeHidden bool, excludeTags, excludeGenres []string) resolvedNSFWPolicy {
	showNSFW := s.ShowNSFW(ctx)
	_, scoped := UserScopeFromContext(ctx)

	var mode string
	switch strings.ToLower(strings.TrimSpace(rawMode)) {
	case "":
		if showNSFW {
			mode = "all"
		} else {
			mode = "exclude"
		}
	case "only", "true":
		mode = "only"
	case "all":
		mode = "all"
	default:
		mode = "exclude"
	}

	// Database-layer defense-in-depth fail-closed NSFW boundary for scoped user queries.
	if scoped && !includeHidden && !showNSFW {
		if mode == "only" {
			return resolvedNSFWPolicy{mode: "exclude", emptyResult: true}
		}
		mode = "exclude"
	}

	// Excluding tag/genre "nsfw" forces full NSFW exclusion and contradicts nsfw=only.
	if hasExcludeNSFWToken(excludeTags) || hasExcludeNSFWToken(excludeGenres) {
		if mode == "only" {
			return resolvedNSFWPolicy{mode: "exclude", emptyResult: true}
		}
		mode = "exclude"
	}

	return resolvedNSFWPolicy{mode: mode}
}

func (s *Store) querySeriesPage(ctx context.Context, q SeriesQuery) ([]Series, int64, error) {
	q = q.normalizedPage()
	sorts := normalizeCatalogSorts(q.Sort, q.Sorts)
	legacySort := isLegacySingleSeriesSort(sorts)
	if len(sorts) > 0 {
		q.Sort = sorts[0]
	} else {
		q.Sort = ""
	}
	if q.Empty {
		return nil, 0, nil
	}
	hasFilters := q.hasSeriesFilters()
	showNSFW := s.ShowNSFW(ctx)
	nsfwPolicy := s.resolveSeriesNSFWPolicy(ctx, q.NSFWMode, q.IncludeHidden, q.ExcludeTags, q.ExcludeGenres)
	if nsfwPolicy.emptyResult {
		return []Series{}, 0, nil
	}
	q.NSFWMode = nsfwPolicy.mode
	var enabledLibs []string
	if !q.IncludeHidden {
		var err error
		enabledLibs, err = s.catalogLibraryIDs(ctx, q.LibraryIDs)
		if err != nil {
			return nil, 0, err
		}
		if _, empty := intersectLibraryIDs(q.LibraryIDs, enabledLibs); empty {
			return []Series{}, 0, nil
		}
	}
	needSeriesFTS := seriesQueryNeedsFTS(q)
	if needSeriesFTS {
		if err := s.requireSearchFTSFresh(ctx, "s"); err != nil {
			return nil, 0, err
		}
	}

	userID := UserIDFromContext(ctx)
	filterQ := q
	source := " FROM series s"
	var sourceArgs []any
	if !q.GroupBangumi && strings.TrimSpace(q.Search) != "" {
		searchLibs := cleanStringSliceCaseSensitive(q.LibraryIDs)
		if !q.IncludeHidden {
			searchLibs, _ = intersectLibraryIDs(q.LibraryIDs, enabledLibs)
		}
		if candSQL, candArgs, ok := buildSeriesSearchCandidateSQL(q.Search, searchLibs); ok {
			source = " FROM (" + candSQL + ") _drv CROSS JOIN series s ON s.id=_drv.series_id"
			sourceArgs = candArgs
			filterQ.Search = ""
		}
	}
	if source == " FROM series s" {
		if drvSQL, drvArgs, drvKind := selectiveSeriesDriver(q, userID); drvSQL != "" {
			source = " FROM (" + drvSQL + ") _drv CROSS JOIN series s ON s.id=_drv.series_id"
			sourceArgs = drvArgs
			// Avoid testing driver membership again inside WHERE.
			switch drvKind {
			case "collection":
				filterQ.CollectionIDs = nil
			case "publisher":
				filterQ.Publishers = nil
			case "author":
				filterQ.Authors = nil
			case "tag":
				filterQ.Tags = nil
			case "genre":
				filterQ.Genres = nil
			case "tag_all":
				if cleaned := cleanFoldedDistinctValues(filterQ.IncludeAllTags); len(cleaned) > 1 {
					filterQ.IncludeAllTags = cleaned[1:]
				} else {
					filterQ.IncludeAllTags = nil
				}
			case "genre_all":
				if cleaned := cleanFoldedDistinctValues(filterQ.IncludeAllGenres); len(cleaned) > 1 {
					filterQ.IncludeAllGenres = cleaned[1:]
				} else {
					filterQ.IncludeAllGenres = nil
				}
			}
		}
	}
	where, args, empty := buildSeriesFilters(filterQ, enabledLibs, userID)
	if empty {
		return []Series{}, 0, nil
	}
	filterArgs := append(sourceArgs, args...)

	sortValue := q.Sort
	dir := sortDirection(sortValue)
	const metadataJoin = " LEFT JOIN series_metadata sm ON sm.series_id=s.id"
	const seriesSource = " FROM series s"
	const titleOrder = `COALESCE(NULLIF(sm.title_sort,''), s.name) COLLATE NOCASE`
	primary, sortJoin := titleOrder, metadataJoin
	sortCols := ""
	dateIndex := ""
	ties := " " + dir + ",s.id " + dir
	nameTies := ",s.name COLLATE NOCASE ASC,s.id ASC"
	var orderArgs []any
	var multiOrder seriesMultiOrderSpec
	if !legacySort {
		multiOrder = buildSeriesMultiOrderSpec(sorts, q.Search, userID)
		sortJoin = multiOrder.joins
		orderArgs = multiOrder.args
	} else {
		switch {
		case strings.Contains(sortValue, "random"):
			primary, sortJoin, ties = "RANDOM()", "", ""
		case strings.HasPrefix(sortValue, "relevance") && strings.TrimSpace(q.Search) != "":
			if key := cjk.SearchKey(extractPrimarySearchPhrase(q.Search)); key != "" {
				prefix := escapeLike(key) + "%"
				contains := "%" + escapeLike(key) + "%"
				primary = `CASE
 WHEN cjk_key(COALESCE(NULLIF(sm.title,''), s.name)) = ? THEN 0
 WHEN cjk_key(s.name) = ? THEN 1
 WHEN cjk_key(COALESCE(NULLIF(sm.title,''), s.name)) LIKE ? ESCAPE '\' THEN 2
 WHEN cjk_key(s.name) LIKE ? ESCAPE '\' THEN 3
 WHEN cjk_key(COALESCE(NULLIF(sm.title,''), s.name)) LIKE ? ESCAPE '\' THEN 4
 WHEN cjk_key(s.name) LIKE ? ESCAPE '\' THEN 5
 ELSE 6 END`
				sortCols = ", " + titleOrder + " AS _title"
				ties = " ASC, _title ASC, s.id ASC"
				orderArgs = []any{key, key, prefix, prefix, contains, contains}
			}
		case strings.HasPrefix(sortValue, "lastmodifieddate"):
			primary, sortJoin, sortCols = "s.sort_modified_at", "", ",s.name"
			ties = " " + dir + nameTies
			dateIndex = "idx_series_sort_mod"
		case strings.HasPrefix(sortValue, "createddate"):
			primary, sortJoin, sortCols = "s.sort_created_at", "", ",s.name"
			ties = " " + dir + nameTies
			dateIndex = "idx_series_sort_cre"
		case strings.HasPrefix(sortValue, "bgmrank"):
			primary, sortCols = "CASE WHEN sm.bgm_rank>0 THEN sm.bgm_rank END", ",s.name"
			ties = " " + dir + " NULLS LAST" + nameTies
		case strings.HasPrefix(sortValue, "bgmscore"):
			primary, sortCols = "COALESCE(sm.bgm_score, -1)", ",s.name"
			ties = " " + dir + nameTies
		}
	}

	// Share qualified IDs (or grouped representatives) between the exact total
	// and the page. Only the requested IDs are joined back for the wide row.
	var prefix, counted string
	var queryArgs []any
	pageFrom, pageWhere := source, where
	var total int64
	switch {
	case q.GroupBangumi:
		groupSort := sortValue
		if !legacySort {
			groupSort = ""
		}
		prefix, primary = groupedSeriesSQL(source, where, groupSort, primary)
		if legacySort && (strings.HasPrefix(sortValue, "bgmrank") || strings.HasPrefix(sortValue, "bgmscore")) {
			sortJoin = ""
		}
		counted = "grouped"
		pageFrom, pageWhere = groupedSeriesFrom, ""
		queryArgs = filterArgs
	case hasFilters:
		// All drivers yield ID sets, and the join to series is one-to-one.
		prefix = "WITH _cand(series_id) AS MATERIALIZED (SELECT s.id" + source + where + ")"
		counted = "_cand"
		pageFrom, pageWhere = " FROM _cand CROSS JOIN series s ON s.id=_cand.series_id", ""
		queryArgs = filterArgs
	default:
		var err error
		switch {
		case !q.IncludeHidden && len(q.LibraryIDs) == 0 &&
			((showNSFW && q.NSFWMode == "all") || (!showNSFW && q.NSFWMode == "exclude")):
			total, err = s.cachedVisibleSeriesCount(ctx)
		case !q.IncludeHidden && len(q.LibraryIDs) == 1:
			// Recheck visibility within the cache load's revision.
			countSQL := "SELECT count(*)" + source + where + ` AND EXISTS (
SELECT 1 FROM libraries l WHERE l.id=? AND l.enabled=1
 AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id))`
			countArgs := append(append([]any(nil), filterArgs...), strings.TrimSpace(q.LibraryIDs[0]))
			total, err = s.cachedLibrarySeriesCount(ctx, q.LibraryIDs[0], q.NSFWMode, func(ctx context.Context) (int64, error) {
				return s.seriesCountQuery(ctx, countSQL, countArgs)
			})
		default:
			total, err = s.seriesCountQuery(ctx, "SELECT count(*)"+source+where, filterArgs)
		}
		if err != nil || total == 0 {
			return []Series{}, 0, err
		}
		scope, scoped := UserScopeFromContext(ctx)
		if legacySort && dateIndex != "" && dir == "DESC" && !q.IncludeHidden && len(q.LibraryIDs) == 0 && len(enabledLibs) > 1 &&
			q.NSFWMode != "only" &&
			(!scoped || ((scope.IsAdmin || (scope.AllLibraries && len(scope.AdminOnlyLibraryIDs) == 0)) && len(scope.HiddenLibraries) == 0)) {
			// The global date index can stop at LIMIT across all visible
			// libraries. Restricted scopes and NSFW-only queries keep narrower seeks.
			pageFrom = seriesSource + " INDEXED BY " + dateIndex
		}
		if legacySort && !q.IncludeHidden && !q.Unpaged && strings.HasPrefix(sortValue, "bgmrank") && dir == "ASC" && q.NSFWMode != "only" {
			if items, ok, err := s.querySeriesBgmRankAscFast(ctx, q, enabledLibs, total); ok || err != nil {
				return items, total, err
			}
		}
	}

	var page, outerOrder string
	if !legacySort {
		page = `_page AS MATERIALIZED (SELECT s.id` + multiOrder.selectCols +
			pageFrom + sortJoin + pageWhere + ` ORDER BY ` + multiOrder.innerOrder + ` LIMIT ? OFFSET ?)`
		outerOrder = multiOrder.outerOrder
	} else {
		page = `_page AS MATERIALIZED (SELECT s.id, ` + primary + ` AS _sort` + sortCols +
			pageFrom + sortJoin + pageWhere + ` ORDER BY _sort` + ties + ` LIMIT ? OFFSET ?)`
		outerOrder = " ORDER BY p._sort" + strings.ReplaceAll(ties, "s.", "p.")
	}
	queryArgs = append(queryArgs, orderArgs...)
	if counted == "" {
		queryArgs = append(queryArgs, filterArgs...)
	}
	limit, offset := q.Size, q.offset()
	if q.Unpaged {
		limit, offset = unpagedSeriesLimit(), 0
	}
	queryArgs = append(queryArgs, limit, offset)

	//nolint:gosec // G202: CTE/projection/order clauses are built from static allowlists and bound placeholders
	query := "WITH " + page + " SELECT " + seriesRowColumns +
		" FROM _page p CROSS JOIN series s ON s.id=p.id" + outerOrder
	if counted != "" {
		// The total row survives even when the requested offset is past the end.
		//nolint:gosec // G202: CTE/projection/order clauses are built from static allowlists and bound placeholders
		query = prefix + ", " + page + ", _total AS (SELECT count(*) AS n FROM " + counted + ")" +
			" SELECT " + seriesRowColumns + ", _total.n FROM _total LEFT JOIN _page p ON true" +
			" LEFT JOIN series s ON s.id=p.id" + outerOrder
	}
	rows, err := s.db.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		if needSeriesFTS {
			return nil, 0, s.handleSearchFTSQueryError(true, false, err)
		}
		return nil, 0, err
	}
	defer rows.Close()
	if counted != "" {
		items, cnt, err := scanSeriesRowsWithTotal(rows)
		if err != nil && needSeriesFTS {
			return nil, 0, s.handleSearchFTSQueryError(true, false, err)
		}
		return items, cnt, err
	}
	items, err := scanSeriesRows(rows)
	if err != nil && needSeriesFTS {
		return nil, 0, s.handleSearchFTSQueryError(true, false, err)
	}
	return items, total, err
}

func (s *Store) seriesCountQuery(ctx context.Context, query string, args []any) (int64, error) {
	var count int64
	err := s.db.QueryRowContext(ctx, query, args...).Scan(&count)
	return count, err
}

const seriesRowColumns = "s.id,s.short_id,s.library_id,s.cid,s.name,s.relative_path,s.one_shot,s.one_shot_override,s.file_modified_at,s.created_at,s.updated_at,s.books_count"
const groupedSeriesFrom = " FROM grouped CROSS JOIN series s ON s.id=grouped.id"

func groupedSeriesSQL(source, where, sortValue, primary string) (string, string) {
	// Filter versions before choosing the representative and computing group rollups.
	groupKey := "CASE WHEN NOT " + effectiveOneShotSQL + " AND gm.bgm_subject_id>0 THEN 'bgm:'||gm.bgm_subject_id ELSE 'series:'||s.id END"
	sortExpr := ""
	switch {
	case strings.HasPrefix(sortValue, "lastmodifieddate"):
		sortExpr = "MAX(s.sort_modified_at)"
	case strings.HasPrefix(sortValue, "createddate"):
		sortExpr = "MAX(s.sort_created_at)"
	case strings.HasPrefix(sortValue, "bgmrank"):
		sortExpr = "MIN(CASE WHEN gm.bgm_rank>0 THEN gm.bgm_rank END)"
	case strings.HasPrefix(sortValue, "bgmscore"):
		sortExpr = "MAX(gm.bgm_score)"
	}
	columns, rollup := "id", ""
	if sortExpr != "" {
		rollup = ", " + sortExpr + " OVER (PARTITION BY " + groupKey + ") AS sort_value"
		columns += ", sort_value"
		primary = "grouped.sort_value"
		if strings.HasPrefix(sortValue, "bgmscore") {
			primary = "COALESCE(grouped.sort_value, -1)"
		}
	}
	return "WITH grouped AS MATERIALIZED (SELECT " + columns + " FROM (" +
		"SELECT s.id, ROW_NUMBER() OVER (PARTITION BY " + groupKey +
		" ORDER BY s.books_count DESC, CASE WHEN gl.provider_type='union' THEN 0 ELSE 1 END ASC," +
		" gl.name COLLATE NOCASE ASC, s.name COLLATE NOCASE ASC, s.id ASC) AS _rn" + rollup +
		source + " JOIN libraries gl ON gl.id=s.library_id LEFT JOIN series_metadata gm ON gm.series_id=s.id" +
		where + ") WHERE _rn=1)", primary
}

const seriesTitleSort = `COALESCE(NULLIF((SELECT sm.title_sort FROM series_metadata sm WHERE sm.series_id=s.id),''), s.name) COLLATE NOCASE`

func (s *Store) queryGroupedShelfIDs(ctx context.Context, q SeriesQuery) ([]string, error) {
	libraries, err := s.catalogLibraryIDs(ctx, q.LibraryIDs)
	if err != nil || len(libraries) == 0 {
		return nil, err
	}
	where, args, empty := buildSeriesFilters(q, libraries, UserIDFromContext(ctx))
	if empty {
		return nil, nil
	}
	dir := sortDirection(q.Sort)
	grouped, primary := groupedSeriesSQL(" FROM series s", where, q.Sort, seriesTitleSort)
	ties := " " + dir + ",s.name COLLATE NOCASE ASC,s.id ASC"
	switch {
	case primary == seriesTitleSort:
		ties = " " + dir + ",s.id " + dir
	case strings.HasPrefix(q.Sort, "bgmrank"):
		ties = " " + dir + " NULLS LAST,s.name COLLATE NOCASE ASC,s.id ASC"
	}
	rows, err := s.db.QueryContext(ctx, grouped+" SELECT s.id"+groupedSeriesFrom+" ORDER BY "+primary+ties, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return slices.Clip(ids), rows.Err()
}

func selectiveSeriesDriver(q SeriesQuery, userID string) (string, []any, string) {
	if len(q.CollectionIDs) > 0 {
		ids := cleanStringSliceCaseSensitive(q.CollectionIDs)
		args := make([]any, 0, 1+len(ids))
		args = append(args, userID)
		for _, id := range ids {
			args = append(args, id)
		}
		return `SELECT DISTINCT cs.series_id FROM collection_series cs JOIN collections c ON c.id=cs.collection_id WHERE c.user_id=? AND cs.collection_id IN ` + Placeholders(len(ids)), args, "collection"
	}
	if len(q.Publishers) > 0 {
		sql, args := buildFoldedTaxonomySeriesSubquery("sm", "series_metadata", "publisher", "publisher_fts", q.Publishers)
		return sql, args, "publisher"
	}
	if len(q.Authors) > 0 {
		sql, args := buildFoldedTaxonomySeriesSubquery("sa", "series_authors", "name", "authors_fts", q.Authors)
		return sql, args, "author"
	}
	if len(q.Tags) > 0 {
		sql, args := buildSeriesTagFilter(q.Tags)
		return sql, args, "tag"
	}
	if len(q.Genres) > 0 {
		sql, args := buildFoldedTaxonomySeriesSubquery("sg", "series_genres", "genre", "genres_fts", q.Genres)
		return sql, args, "genre"
	}
	if includeTags := cleanFoldedDistinctValues(q.IncludeAllTags); len(includeTags) > 0 {
		sql, args := buildSeriesTagFilter([]string{includeTags[0]})
		return sql, args, "tag_all"
	}
	if includeGenres := cleanFoldedDistinctValues(q.IncludeAllGenres); len(includeGenres) > 0 {
		sql, args := buildFoldedTaxonomySeriesSubquery("sg", "series_genres", "genre", "genres_fts", []string{includeGenres[0]})
		return sql, args, "genre_all"
	}
	return "", nil, ""
}

func buildSeriesTagFilter(tags []string) (string, []any) {
	cleaned := cleanStringSlice(tags)
	if len(cleaned) == 0 {
		return "", nil
	}
	buckets := splitTaxonomyValues(cleaned)
	if len(buckets.ftsRaw) == 0 && len(buckets.symbolRaw) == 0 {
		return `SELECT NULL AS series_id WHERE 0`, nil
	}
	var (
		parts []string
		args  []any
	)
	if len(buckets.ftsPhrases) > 0 {
		// Probe both exact indexes before folding any stored tags. This also
		// skips folding when the exact match is in the aggregated book tags.
		match, ftsArgs := exactFoldedTaxonomyMatch(buckets.ftsRaw, buckets.ftsFolded,
			"SELECT 1 FROM series_tags st WHERE st.series_id=sf.id AND st.tag",
			"SELECT 1 FROM series_book_tags sbt WHERE sbt.series_id=sf.id AND sbt.tag")
		parts = append(parts, seriesTaxonomyFTSSQL+match)
		args = append(args, "tags_fts : ("+strings.Join(buckets.ftsPhrases, " OR ")+")")
		args = append(args, ftsArgs...)
	}
	if len(buckets.symbolRaw) > 0 {
		// Pure-symbol tags (e.g. "★", "!!") have no FTS5 tokens;
		// use the COLLATE NOCASE covering B-Tree index exact IN point lookup.
		ph := Placeholders(len(buckets.symbolRaw))
		parts = append(parts,
			`SELECT st.series_id AS series_id FROM series_tags st WHERE st.tag COLLATE NOCASE IN `+ph+
				` UNION SELECT sbt.series_id AS series_id FROM series_book_tags sbt WHERE sbt.tag COLLATE NOCASE IN `+ph)
		for range 2 {
			for _, v := range buckets.symbolRaw {
				args = append(args, v)
			}
		}
	}
	return strings.Join(parts, " UNION "), args
}

func (s *Store) querySeriesBgmRankAscFast(
	ctx context.Context,
	q SeriesQuery,
	enabledLibs []string,
	total int64,
) ([]Series, bool, error) {
	libs, empty := intersectLibraryIDs(q.LibraryIDs, enabledLibs)
	if empty {
		return []Series{}, true, nil
	}
	offset := q.offset()
	// Fetch an extra slice so ties on the boundary of bgm_rank are ordered identically by name/id.
	nsfwClause := ""
	if q.NSFWMode != "all" {
		nsfwClause = " AND sm.is_nsfw=0"
	}
	args := make([]any, 0, len(libs)+2)
	for _, id := range libs {
		args = append(args, id)
	}
	args = append(args, q.Size+1, offset)
	//nolint:gosec // G202: nsfwClause is a static predicate and library IDs are bound placeholders
	query := ExpandInPlaceholders(`
SELECT s.id,s.short_id,s.library_id,s.cid,s.name,s.relative_path,s.one_shot,s.one_shot_override,s.file_modified_at,s.created_at,s.updated_at,s.books_count
FROM series_metadata sm
CROSS JOIN series s ON s.id=sm.series_id
WHERE sm.bgm_rank>0`+nsfwClause+` AND s.library_id IN (?...)
ORDER BY sm.bgm_rank ASC, s.name COLLATE NOCASE ASC, s.id ASC
LIMIT ? OFFSET ?`, len(libs))
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	items, err := scanSeriesRows(rows)
	if err != nil {
		return nil, false, err
	}
	if len(items) > q.Size {
		return items[:q.Size], true, nil
	}
	if int64(offset+len(items)) >= total {
		return items, true, nil
	}
	return nil, false, nil
}

func sortDirection(value string) string {
	if strings.HasSuffix(value, ",desc") {
		return "DESC"
	}
	return "ASC"
}

func (s *Store) SeriesByID(ctx context.Context, id string) (Series, error) {
	return s.seriesByID(ctx, id, false, !s.ShowNSFW(ctx))
}

func (s *Store) SeriesByIDAny(ctx context.Context, id string, includeHidden bool) (Series, error) {
	return s.seriesByID(ctx, id, includeHidden, false)
}

func (s *Store) resolveUnionSeriesID(ctx context.Context, sourceSeriesID string) (string, bool) {
	var unionSeriesID string
	err := s.db.QueryRowContext(ctx, `
SELECT uss.union_series_id
FROM union_series_sources uss
JOIN series src ON src.id=uss.source_series_id
JOIN libraries sl ON sl.id=src.library_id AND sl.enabled=1
JOIN series us ON us.id=uss.union_series_id
JOIN libraries ul ON ul.id=us.library_id AND ul.enabled=1
WHERE uss.source_series_id=?
LIMIT 1`, sourceSeriesID).Scan(&unionSeriesID)
	if err != nil || unionSeriesID == "" {
		return "", false
	}
	return unionSeriesID, true
}

func (s *Store) resolveUnionBookID(ctx context.Context, sourceBookID string) (string, bool) {
	var unionBookID string
	err := s.db.QueryRowContext(ctx, `
SELECT ubs.union_book_id
FROM union_book_sources ubs
JOIN books src ON src.id=ubs.source_book_id
JOIN libraries sl ON sl.id=src.library_id AND sl.enabled=1
JOIN books ub ON ub.id=ubs.union_book_id
JOIN libraries ul ON ul.id=ub.library_id AND ul.enabled=1
WHERE ubs.source_book_id=?
LIMIT 1`, sourceBookID).Scan(&unionBookID)
	if err != nil || unionBookID == "" {
		return "", false
	}
	return unionBookID, true
}

func (s *Store) seriesByID(ctx context.Context, id string, includeHidden, excludeNSFW bool) (Series, error) {
	item, err := s.seriesByIDDirect(ctx, id, includeHidden, excludeNSFW)
	if err == nil || !errors.Is(err, sql.ErrNoRows) {
		return item, err
	}
	lookupID := id
	if resolved, rErr := s.resolveShortIDOnly(ctx, s.db, "series", "idx_series_short_id", id); rErr == nil && resolved != id {
		lookupID = resolved
		item, err = s.seriesByIDDirect(ctx, lookupID, includeHidden, excludeNSFW)
		if err == nil || !errors.Is(err, sql.ErrNoRows) {
			return item, err
		}
	}
	if includeHidden {
		return Series{}, err
	}
	// Transparent compatibility alias for clients (e.g. Mihon saved manga / bookmarks)
	// requesting an old physical sub-library series ID after enrollment into an enabled union library.
	if unionID, ok := s.resolveUnionSeriesID(ctx, lookupID); ok && unionID != lookupID {
		return s.seriesByIDDirect(ctx, unionID, false, excludeNSFW)
	}
	return Series{}, err
}

func (s *Store) seriesByIDDirect(ctx context.Context, id string, includeHidden, excludeNSFW bool) (Series, error) {
	var item Series
	var providerType string
	var modified sql.NullString
	var created, updated string
	query := `
SELECT s.id,s.short_id,s.library_id,s.cid,s.name,s.relative_path,s.one_shot,s.one_shot_override,s.file_modified_at,s.created_at,s.updated_at,s.books_count,coalesce(l.provider_type,'')
FROM series s`
	if !includeHidden {
		query += ` JOIN libraries l ON l.id=s.library_id AND l.enabled=1 AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id)`
	} else {
		query += ` LEFT JOIN libraries l ON l.id=s.library_id`
	}
	query += ` WHERE s.id=?`
	if excludeNSFW {
		query += ` AND NOT EXISTS (SELECT 1 FROM series_metadata sm_nsfw WHERE sm_nsfw.series_id=s.id AND sm_nsfw.is_nsfw=1)`
	}
	err := s.db.QueryRowContext(ctx, query, id).Scan(
		&item.ID, &item.ShortID, &item.LibraryID, &item.CID, &item.Name, &item.RelativePath, &item.OneShot, &item.OneShotOverride,
		&modified, &created, &updated, &item.BooksCount, &providerType,
	)
	if err != nil {
		return Series{}, err
	}
	if !includeHidden {
		if scope, ok := UserScopeFromContext(ctx); ok && !scope.AllowsLibraryWithProvider(item.LibraryID, providerType) {
			return Series{}, sql.ErrNoRows
		}
	}
	item.FileModifiedAt = parseNullableTime(modified)
	item.CreatedAt = parseTime(created)
	item.UpdatedAt = parseTime(updated)
	return item, nil
}

func isRecentProgressQuery(q BookQuery) bool {
	return len(q.ReadStatus) == 1 && strings.EqualFold(strings.TrimSpace(q.ReadStatus[0]), "IN_PROGRESS") &&
		strings.EqualFold(strings.TrimSpace(q.Sort), "readProgress.readDate,desc")
}

// progressTableMode inspects ReadStatus and returns whether books can be driven
// directly from book_read_progress ("in_progress", "read", "any_progress", or "").
func progressTableMode(statuses []string) string {
	if len(statuses) == 0 {
		return ""
	}
	hasRead, hasInProgress := false, false
	for _, raw := range statuses {
		switch strings.ToUpper(strings.TrimSpace(raw)) {
		case "READ":
			hasRead = true
		case "IN_PROGRESS":
			hasInProgress = true
		case "UNREAD":
			return ""
		}
	}
	switch {
	case hasRead && hasInProgress:
		return "any_progress"
	case hasInProgress:
		return "in_progress"
	case hasRead:
		return "read"
	default:
		return ""
	}
}

func isGlobalUnfilteredUnpagedBooks(q BookQuery) bool {
	return q.Unpaged &&
		q.SeriesID == "" &&
		strings.TrimSpace(q.Search) == "" &&
		len(q.LibraryIDs) == 0 &&
		len(q.ReadListIDs) == 0 &&
		len(q.ReadStatus) == 0 &&
		len(q.Tags) == 0 &&
		len(q.Authors) == 0 &&
		q.OneShot == nil &&
		q.Filter == nil &&
		strings.TrimSpace(q.Sort) == "" &&
		len(q.Sorts) == 0
}

func (s *Store) queryBooksPage(ctx context.Context, q BookQuery) ([]Book, int64, error) {
	if q.Page < 0 {
		q.Page = 0
	}
	q.Size = ClampBookPageSize(q.Size)
	sorts := normalizeCatalogSorts(q.Sort, q.Sorts)
	legacySort := isLegacySingleBookSort(sorts)
	if len(sorts) > 0 {
		q.Sort = sorts[0]
	} else {
		q.Sort = ""
	}
	if q.Empty {
		return nil, 0, nil
	}
	var enabledLibs []string
	if q.SeriesID != "" {
		series, err := s.SeriesByID(ctx, q.SeriesID)
		if errors.Is(err, sql.ErrNoRows) {
			return []Book{}, 0, nil
		}
		if err != nil {
			return nil, 0, err
		}
		if scope, ok := UserScopeFromContext(ctx); ok && !q.DirectSeriesAccess && !scope.DisplaysLibrary(series.LibraryID) {
			return []Book{}, 0, nil
		}
		q.SeriesID = series.ID
		enabledLibs = []string{series.LibraryID}
	} else {
		var err error
		enabledLibs, err = s.catalogLibraryIDs(ctx, q.LibraryIDs)
		if err != nil {
			return nil, 0, err
		}
		if len(enabledLibs) == 0 {
			return []Book{}, 0, nil
		}
	}

	// Large-library protection for Koharia's global unfiltered GET /api/v1/books?unpaged=true&deleted=false:
	// instead of serializing 200k+ untouched unread books (~240 MiB JSON), return all visible books
	// belonging to every series with active reading progress or a recent (90-day) progress reset tombstone.
	if isGlobalUnfilteredUnpagedBooks(q) {
		_, _, visibleBooks, _, cErr := s.Counts(ctx)
		if cErr == nil && visibleBooks > s.largeUnpagedThreshold() {
			return s.queryProgressScopedBooks(ctx, enabledLibs, !s.ShowNSFW(ctx))
		}
	}

	needSeriesFTS, needBooksFTS := bookQueryNeedsFTS(q)
	if err := s.requireSearchFTSFreshPair(ctx, needSeriesFTS, needBooksFTS); err != nil {
		return nil, 0, err
	}

	cacheCount := q.SeriesID == "" && q.Search == "" && q.Filter == nil &&
		len(q.ReadListIDs)+len(q.ReadStatus)+len(q.Tags)+len(q.Authors) == 0
	progMode := progressTableMode(q.ReadStatus)
	if progMode != "" {
		q.ReadStatus = nil
	}
	bookSearchDriven := false
	var bookCandSQL string
	var bookCandArgs []any
	source := bookPageSource(q.SeriesID)
	var sourceArgs []any
	if progMode == "" && q.SeriesID == "" && strings.TrimSpace(q.Search) != "" {
		searchLibs, libEmpty := intersectLibraryIDs(q.LibraryIDs, enabledLibs)
		if libEmpty {
			return []Book{}, 0, nil
		}
		if candSQL, candArgs, ok := buildBookSearchCandidateSQL(q.Search, searchLibs); ok {
			bookCandSQL = candSQL
			bookCandArgs = candArgs
			source = " FROM (" + candSQL + ") _bdrv CROSS JOIN books b ON b.rowid=_bdrv.book_rowid"
			sourceArgs = candArgs
			bookSearchDriven = true
		}
	}
	filterQ := q
	if bookSearchDriven {
		filterQ.Search = ""
	}
	userID := UserIDFromContext(ctx)
	excludeNSFW := !s.ShowNSFW(ctx)
	where, args, empty := buildBookFilters(filterQ, enabledLibs, excludeNSFW, userID)
	if empty {
		return []Book{}, 0, nil
	}
	if progMode != "" {
		if q.SeriesID != "" {
			source += " CROSS JOIN book_read_progress p ON p.book_id=b.id"
		} else {
			source = " FROM book_read_progress p CROSS JOIN books b ON b.id=p.book_id"
		}
		where += " AND p.user_id=?"
		args = append(args, userID)
		switch progMode {
		case "in_progress":
			where += " AND p.completed=0"
		case "read":
			where += " AND p.completed=1"
		}
	}
	order := bookNumberOrder
	sortValue := q.Sort
	var orderArgs []any
	var bookDateGlobalIndex, bookDateLibIndex, extraBookJoins string
	if !legacySort {
		multi := buildBookMultiOrderSpec(sorts, q.Search, userID, progMode)
		order = multi.order
		extraBookJoins = multi.joins
		orderArgs = multi.args
	} else {
		switch {
		case strings.Contains(sortValue, "random"):
			order = "RANDOM()"
		case strings.HasPrefix(sortValue, "relevance") && strings.TrimSpace(q.Search) != "":
			phrase := extractPrimarySearchPhrase(q.Search)
			key := cjk.SearchKey(phrase)
			if phrase != "" && key != "" {
				prefix := escapeLike(key) + "%"
				contains := "%" + escapeLike(key) + "%"
				order = `CASE
 WHEN cjk_key(b.name) = ? THEN 0
 WHEN cjk_key(b.name) LIKE ? ESCAPE '\' THEN 1
 WHEN cjk_key(b.name) LIKE ? ESCAPE '\' THEN 2
 ELSE 3 END ASC, b.name COLLATE NOCASE ASC, b.effective_number_sort ASC, b.id ASC`
				orderArgs = append(orderArgs, key, prefix, contains)
			}
		case strings.HasPrefix(sortValue, "readprogress.readdate"), strings.HasPrefix(sortValue, "readdate"):
			if progMode != "" {
				order = "p.updated_at " + sortDirection(sortValue) + ",b.effective_number_sort ASC,b.id ASC"
			} else {
				order = `COALESCE((SELECT p.updated_at FROM book_read_progress p WHERE p.user_id=? AND p.book_id=b.id), '') ` +
					sortDirection(sortValue) + `,b.effective_number_sort ASC,b.id ASC`
				orderArgs = append(orderArgs, userID)
			}
		case strings.HasPrefix(sortValue, "lastmodifieddate"):
			dir := sortDirection(sortValue)
			order = "b.sort_modified_at " +
				dir + ",b.name COLLATE NOCASE ASC,b.id ASC"
			if dir == "DESC" {
				bookDateGlobalIndex = "idx_books_sort_mod"
				bookDateLibIndex = "idx_books_lib_sort_mod"
			}
		case strings.HasPrefix(sortValue, "createddate"):
			dir := sortDirection(sortValue)
			order = "b.sort_created_at " +
				dir + ",b.name COLLATE NOCASE ASC,b.id ASC"
			if dir == "DESC" {
				bookDateGlobalIndex = "idx_books_sort_cre"
				bookDateLibIndex = "idx_books_lib_sort_cre"
			}
		case strings.HasPrefix(sortValue, "metadata.title"):
			order = "b.name COLLATE NOCASE " +
				sortDirection(sortValue) + ",b.id " + sortDirection(sortValue)
		case strings.Contains(sortValue, "name,desc"):
			order = "b.name COLLATE NOCASE DESC,b.id DESC"
		case strings.Contains(sortValue, "name,asc"):
			order = "b.name COLLATE NOCASE ASC,b.id ASC"
		case strings.Contains(sortValue, ",desc"):
			order = reverseBookNumberOrder
		}
	}

	// For paged search queries, materialize matching 8-byte book rowids once (avoiding
	// double execution and keeping SQLite's bounded top-N heap for ORDER BY ... LIMIT),
	// and defer LEFT JOIN zip_indexes until AFTER LIMIT/OFFSET.
	if strings.TrimSpace(q.Search) != "" && !q.Unpaged && progMode == "" {
		noExtraBookFilters := q.SeriesID == "" && len(q.ReadListIDs) == 0 && len(q.ReadStatus) == 0 &&
			len(q.Tags) == 0 && len(q.Authors) == 0 && q.OneShot == nil && q.Filter == nil
		var candCTE string
		var candQueryArgs []any
		switch {
		case bookSearchDriven && noExtraBookFilters && excludeNSFW:
			candCTE = `WITH _cand(book_rowid) AS MATERIALIZED (SELECT book_rowid FROM (` + bookCandSQL + `) EXCEPT SELECT b4.rowid FROM series_metadata sm_n CROSS JOIN books b4 ON b4.series_id=sm_n.series_id WHERE sm_n.is_nsfw=1)`
			candQueryArgs = bookCandArgs
		case bookSearchDriven && noExtraBookFilters:
			candCTE = `WITH _cand(book_rowid) AS MATERIALIZED (` + bookCandSQL + `)`
			candQueryArgs = bookCandArgs
		default:
			candCTE = `WITH _cand(book_rowid) AS MATERIALIZED (SELECT b.rowid AS book_rowid` + source + where + `)`
			candQueryArgs = append(append([]any(nil), sourceArgs...), args...)
		}
		//nolint:gosec // G202: CTE, joins, and order clauses are built from static allowlists and bound placeholders
		query := candCTE + `, _tot AS (SELECT COUNT(*) AS n FROM _cand), _page AS (
SELECT b.id,b.short_id,b.series_id,b.library_id,b.file_id,b.parent_cid,b.name,b.size,b.pick_code,b.sha1,
 b.file_created_at,b.file_modified_at,b.effective_number_sort AS number_sort,b.created_at,b.updated_at,
 b.epub_mode_override,b.epub_layout,b.epub_layout_version,b.reading_dir_hint,b.raw_size,b.need_size_calibration,b.resource_key,b.virtual_chapters_state,b.virtual_chapters_count
FROM _cand _c
CROSS JOIN books b ON b.rowid=_c.book_rowid` + extraBookJoins + `
ORDER BY ` + order + ` LIMIT ? OFFSET ?
)
SELECT p.id,p.short_id,p.series_id,p.library_id,p.file_id,p.parent_cid,p.name,p.size,p.pick_code,p.sha1,
 p.file_created_at,p.file_modified_at,p.number_sort,p.created_at,p.updated_at,
 coalesce(z.page_count,0),p.epub_mode_override,p.epub_layout,p.epub_layout_version,p.reading_dir_hint,p.raw_size,p.need_size_calibration,p.resource_key,p.virtual_chapters_state,p.virtual_chapters_count,(SELECT n FROM _tot) AS _total
FROM _page p
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=p.id`
		queryArgs := make([]any, 0, len(candQueryArgs)+len(orderArgs)+2)
		queryArgs = append(queryArgs, candQueryArgs...)
		queryArgs = append(queryArgs, orderArgs...)
		queryArgs = append(queryArgs, q.Size, clampedPageOffset(q.Page, q.Size))
		rows, err := s.db.QueryContext(ctx, query, queryArgs...)
		if err != nil {
			if needSeriesFTS || needBooksFTS {
				return nil, 0, s.handleSearchFTSQueryError(needSeriesFTS, needBooksFTS, err)
			}
			return nil, 0, err
		}
		defer rows.Close()
		items, winTotal, err := scanBookRowsWithTotal(rows)
		if err != nil {
			if needSeriesFTS || needBooksFTS {
				return nil, 0, s.handleSearchFTSQueryError(needSeriesFTS, needBooksFTS, err)
			}
			return nil, 0, err
		}
		if len(items) > 0 || q.Page == 0 {
			return items, winTotal, nil
		}
		var total int64
		if err := s.db.QueryRowContext(ctx, candCTE+` SELECT COUNT(*) FROM _cand`, candQueryArgs...).Scan(&total); err != nil {
			if needSeriesFTS || needBooksFTS {
				return nil, 0, s.handleSearchFTSQueryError(needSeriesFTS, needBooksFTS, err)
			}
			return nil, 0, err
		}
		return []Book{}, total, nil
	}

	countArgs := append(append([]any(nil), sourceArgs...), args...)
	count := func(ctx context.Context) (int64, error) {
		var total int64
		err := s.db.QueryRowContext(ctx, "SELECT count(*)"+source+where, countArgs...).Scan(&total)
		return total, err
	}
	var total int64
	var err error
	if cacheCount {
		// Use the same library intersection as the SQL filters, including personal visibility.
		libraries, _ := intersectLibraryIDs(q.LibraryIDs, enabledLibs)
		if q.OneShot == nil {
			count = func(ctx context.Context) (int64, error) {
				ph := Placeholders(len(libraries))
				libArgs := make([]any, 0, len(libraries)*2)
				for _, id := range libraries {
					libArgs = append(libArgs, id)
				}
				query := `SELECT (SELECT count(*) FROM books WHERE library_id IN ` + ph + `)`
				if excludeNSFW {
					query += ` - (SELECT count(*) FROM books b WHERE b.series_id IN (
SELECT sm.series_id FROM series_metadata sm JOIN series s ON s.id=sm.series_id
WHERE sm.is_nsfw=1 AND s.library_id IN ` + ph + `))`
					libArgs = append(libArgs, libArgs...)
				}
				var n int64
				if err := s.db.QueryRowContext(ctx, query, libArgs...).Scan(&n); err != nil {
					return 0, err
				}
				return max(int64(0), n), nil
			}
		}
		total, err = s.cachedBookCount(ctx, libraries, excludeNSFW, q.OneShot, count)
	} else {
		total, err = count(ctx)
	}
	if err != nil {
		if needSeriesFTS || needBooksFTS {
			return nil, 0, s.handleSearchFTSQueryError(needSeriesFTS, needBooksFTS, err)
		}
		return nil, 0, err
	}
	if total == 0 {
		return []Book{}, 0, nil
	}
	pageSource := source
	if pageSource == " FROM books b" && cacheCount && q.OneShot == nil && !q.Unpaged && bookDateGlobalIndex != "" && !s.isStartupUpgradePending() {
		libs, _ := intersectLibraryIDs(q.LibraryIDs, enabledLibs)
		scope, scoped := UserScopeFromContext(ctx)
		switch {
		case len(libs) == 1:
			pageSource = " FROM books b INDEXED BY " + bookDateLibIndex
		case len(libs) > 1 && len(q.LibraryIDs) == 0 &&
			(!scoped || ((scope.IsAdmin || (scope.AllLibraries && len(scope.AdminOnlyLibraryIDs) == 0)) && len(scope.HiddenLibraries) == 0)):
			pageSource = " FROM books b INDEXED BY " + bookDateGlobalIndex
		}
	}
	queryArgs := make([]any, 0, len(sourceArgs)+len(args)+len(orderArgs)+2)
	queryArgs = append(queryArgs, sourceArgs...)
	queryArgs = append(queryArgs, args...)
	queryArgs = append(queryArgs, orderArgs...)
	var query string
	if !legacySort {
		limitClause := ` LIMIT ? OFFSET ?`
		if q.Unpaged {
			limitClause = ` LIMIT ?`
			queryArgs = append(queryArgs, unpagedBooksLimit())
		} else {
			offset := q.Offset
			if offset <= 0 {
				offset = clampedPageOffset(q.Page, q.Size)
			}
			queryArgs = append(queryArgs, q.Size, offset)
		}
		query = bookPageNarrowSelectWithJoins(pageSource, extraBookJoins, where, order, limitClause)
	} else {
		query = bookPageSelectWithJoins(pageSource, extraBookJoins, where, order)
		if q.Unpaged {
			query += ` LIMIT ?`
			queryArgs = append(queryArgs, unpagedBooksLimit())
		} else {
			query += ` LIMIT ? OFFSET ?`
			offset := q.Offset
			if offset <= 0 {
				offset = clampedPageOffset(q.Page, q.Size)
			}
			queryArgs = append(queryArgs, q.Size, offset)
		}
	}
	rows, err := s.db.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		if needSeriesFTS || needBooksFTS {
			return nil, 0, s.handleSearchFTSQueryError(needSeriesFTS, needBooksFTS, err)
		}
		return nil, 0, err
	}
	defer rows.Close()
	items, err := scanBookRows(rows)
	if err != nil && (needSeriesFTS || needBooksFTS) {
		return nil, 0, s.handleSearchFTSQueryError(needSeriesFTS, needBooksFTS, err)
	}
	return items, total, err
}

func bookPageSource(seriesID string) string {
	if seriesID != "" {
		// Keep counts and alternate sort orders bounded to this series as well.
		return " FROM books b INDEXED BY idx_books_series_eff_number"
	}
	return " FROM books b"
}

// Keep the global page in reading order using the corresponding index.
func bookPageSelect(source, where, order string) string {
	return bookPageSelectWithJoins(source, "", where, order)
}

func bookPageSelectWithJoins(source, extraJoins, where, order string) string {
	if source == " FROM books b" && (order == bookNumberOrder || order == reverseBookNumberOrder) {
		source += " INDEXED BY idx_books_eff_number"
	}
	return `
SELECT b.id,b.short_id,b.series_id,b.library_id,b.file_id,b.parent_cid,b.name,b.size,b.pick_code,b.sha1,
 b.file_created_at,b.file_modified_at,b.effective_number_sort,b.created_at,b.updated_at,
 coalesce(z.page_count,0),b.epub_mode_override,b.epub_layout,b.epub_layout_version,b.reading_dir_hint,b.raw_size,b.need_size_calibration,b.resource_key,b.virtual_chapters_state,b.virtual_chapters_count` + source + ` LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id` + extraJoins + where + ` ORDER BY ` + order
}

func bookPageNarrowSelectWithJoins(source, extraJoins, where, order, limitClause string) string {
	return `
WITH _page AS MATERIALIZED (
 SELECT book_rowid, ROW_NUMBER() OVER () AS _rn
 FROM (
  SELECT b.rowid AS book_rowid` + source + extraJoins + where + `
  ORDER BY ` + order + limitClause + `
 )
)
SELECT b.id,b.short_id,b.series_id,b.library_id,b.file_id,b.parent_cid,b.name,b.size,b.pick_code,b.sha1,
 b.file_created_at,b.file_modified_at,b.effective_number_sort,b.created_at,b.updated_at,
 coalesce(z.page_count,0),b.epub_mode_override,b.epub_layout,b.epub_layout_version,b.reading_dir_hint,b.raw_size,b.need_size_calibration,b.resource_key,b.virtual_chapters_state,b.virtual_chapters_count
FROM _page _pg
CROSS JOIN books b ON b.rowid=_pg.book_rowid
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id
ORDER BY _pg._rn ASC`
}

func (s *Store) queryProgressScopedBooks(
	ctx context.Context,
	enabledLibs []string,
	excludeNSFW bool,
) ([]Book, int64, error) {
	userID := UserIDFromContext(ctx)
	cutoff := time.Now().UTC().Add(-progressTombstoneRetention).Format(time.RFC3339Nano)
	libArgs := make([]any, 0, 3+len(enabledLibs))
	libArgs = append(libArgs, userID, userID, cutoff)
	for _, id := range enabledLibs {
		libArgs = append(libArgs, id)
	}
	// Resolve the small set of visible series IDs first (typically tens of rows) so the
	// books lookup uses idx_books_series_number instead of scanning all 200k+ books by library.
	seriesQuery := ExpandInPlaceholders(`
SELECT DISTINCT src.series_id
FROM (
  SELECT series_id FROM book_read_progress WHERE user_id=?
  UNION
  SELECT series_id FROM book_read_progress_tombstones WHERE user_id=? AND deleted_at>=?
) src
CROSS JOIN series s ON s.id=src.series_id
WHERE s.library_id IN (?...)`, len(enabledLibs))
	if excludeNSFW {
		seriesQuery += ` AND NOT EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=s.id AND sm.is_nsfw=1)`
	}
	seriesQuery += ` ORDER BY src.series_id ASC`
	sRows, err := s.db.QueryContext(ctx, seriesQuery, libArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer sRows.Close()
	var seriesIDs []string
	for sRows.Next() {
		var sid string
		if err := sRows.Scan(&sid); err != nil {
			return nil, 0, err
		}
		seriesIDs = append(seriesIDs, sid)
	}
	if err := sRows.Err(); err != nil {
		return nil, 0, err
	}
	_ = sRows.Close()
	if len(seriesIDs) == 0 {
		return []Book{}, 0, nil
	}

	limit := unpagedBooksLimit()
	out := make([]Book, 0, min(len(seriesIDs)*8, limit))
	var total int64
	for _, chunk := range chunkStrings(seriesIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		query := ExpandInPlaceholders(`
SELECT b.id,b.short_id,b.series_id,b.library_id,b.file_id,b.parent_cid,b.name,b.size,b.pick_code,b.sha1,
 b.file_created_at,b.file_modified_at,b.effective_number_sort,b.created_at,b.updated_at,
 coalesce(z.page_count,0),b.epub_mode_override,b.epub_layout,b.epub_layout_version,b.reading_dir_hint,b.raw_size,b.need_size_calibration,b.resource_key,b.virtual_chapters_state,b.virtual_chapters_count
FROM books b
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id
WHERE b.series_id IN (?...)
ORDER BY b.series_id ASC, b.effective_number_sort ASC, b.name COLLATE NOCASE ASC, b.id ASC`, len(chunk))
		part, err := func() ([]Book, error) {
			rows, err := s.db.QueryContext(ctx, query, args...)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			return scanBookRows(rows)
		}()
		if err != nil {
			return nil, 0, err
		}
		total += int64(len(part))
		if len(out) < limit {
			take := min(len(part), limit-len(out))
			out = append(out, part[:take]...)
		}
	}
	return out, total, nil
}

func (s *Store) BookByID(ctx context.Context, id string) (Book, error) {
	return s.bookByID(ctx, id, false, !s.ShowNSFW(ctx))
}

func (s *Store) BookByIDAny(ctx context.Context, id string) (Book, error) {
	return s.bookByID(ctx, id, true, false)
}

func (s *Store) bookByID(ctx context.Context, id string, includeHidden, excludeNSFW bool) (Book, error) {
	item, err := s.bookByIDDirect(ctx, id, includeHidden, excludeNSFW)
	if err == nil || !errors.Is(err, sql.ErrNoRows) {
		return item, err
	}
	lookupID := id
	if resolved, rErr := s.resolveShortIDOnly(ctx, s.db, "books", "idx_books_short_id", id); rErr == nil && resolved != id {
		lookupID = resolved
		item, err = s.bookByIDDirect(ctx, lookupID, includeHidden, excludeNSFW)
		if err == nil || !errors.Is(err, sql.ErrNoRows) {
			return item, err
		}
	}
	if includeHidden {
		return Book{}, err
	}
	if unionID, ok := s.resolveUnionBookID(ctx, lookupID); ok && unionID != lookupID {
		return s.bookByIDDirect(ctx, unionID, false, excludeNSFW)
	}
	return Book{}, err
}

func (s *Store) bookByIDDirect(ctx context.Context, id string, includeHidden, excludeNSFW bool) (Book, error) {
	var item Book
	var providerType string
	var fileCreated, fileModified sql.NullString
	var created, updated string
	query := `
SELECT b.id,b.short_id,b.series_id,b.library_id,b.file_id,b.parent_cid,b.name,b.size,b.pick_code,b.sha1,
 b.file_created_at,b.file_modified_at,b.effective_number_sort,b.created_at,b.updated_at,
 coalesce(z.page_count,0),b.epub_mode_override,b.epub_layout,b.epub_layout_version,b.reading_dir_hint,b.raw_size,b.need_size_calibration,b.resource_key,b.virtual_chapters_state,b.virtual_chapters_count,coalesce(l.provider_type,'')
FROM books b`
	if !includeHidden {
		query += ` JOIN libraries l ON l.id=b.library_id AND l.enabled=1 AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id)`
	} else {
		query += ` LEFT JOIN libraries l ON l.id=b.library_id`
	}
	query += `
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id
WHERE b.id=?`
	if excludeNSFW {
		query += ` AND NOT EXISTS (SELECT 1 FROM series_metadata sm_nsfw WHERE sm_nsfw.series_id=b.series_id AND sm_nsfw.is_nsfw=1)`
	}
	err := s.db.QueryRowContext(ctx, query, id).Scan(
		&item.ID, &item.ShortID, &item.SeriesID, &item.LibraryID, &item.FileID, &item.ParentCID,
		&item.Name, &item.Size, &item.PickCode, &item.SHA1, &fileCreated, &fileModified,
		&item.NumberSort, &created, &updated, &item.PageCount,
		&item.EPUBModeOverride, &item.EPUBLayout, &item.EPUBLayoutVersion, &item.ReadingDirHint, &item.RawSize, &item.NeedSizeCalibration, &item.ResourceKey, &item.VirtualChaptersState, &item.VirtualChaptersCount, &providerType,
	)
	if err != nil {
		return Book{}, err
	}
	if !includeHidden {
		if scope, ok := UserScopeFromContext(ctx); ok && !scope.AllowsLibraryWithProvider(item.LibraryID, providerType) {
			return Book{}, sql.ErrNoRows
		}
	}
	item.FileCreatedAt = parseNullableTime(fileCreated)
	item.FileModifiedAt = parseNullableTime(fileModified)
	item.CreatedAt = parseTime(created)
	item.UpdatedAt = parseTime(updated)
	return item, nil
}

func (s *Store) BooksByIDs(ctx context.Context, ids []string) (map[string]Book, error) {
	out := make(map[string]Book, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	unique := cleanStringSliceCaseSensitive(ids)
	excludeNSFW := !s.ShowNSFW(ctx)
	scope, hasScope := UserScopeFromContext(ctx)
	for _, chunk := range chunkStrings(unique, sqlInChunkSize) {
		args := make([]any, 0, len(chunk))
		for _, id := range chunk {
			args = append(args, id)
		}
		query := ExpandInPlaceholders(`
SELECT b.id,b.short_id,b.series_id,b.library_id,b.file_id,b.parent_cid,b.name,b.size,b.pick_code,b.sha1,
 b.file_created_at,b.file_modified_at,b.effective_number_sort,b.created_at,b.updated_at,
 coalesce(z.page_count,0),b.epub_mode_override,b.epub_layout,b.epub_layout_version,b.reading_dir_hint,b.raw_size,b.need_size_calibration,b.resource_key,b.virtual_chapters_state,b.virtual_chapters_count
FROM books b
JOIN libraries l ON l.id=b.library_id AND l.enabled=1 AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id)
LEFT JOIN zip_indexes z INDEXED BY idx_zip_indexes_summary ON z.book_id=b.id
WHERE b.id IN (?...)`, len(args))
		if hasScope && !scope.IsAdmin {
			query += ` AND lower(trim(coalesce(l.provider_type,'')))<>'remote_ma'`
		}
		if excludeNSFW {
			query += ` AND NOT EXISTS (SELECT 1 FROM series_metadata sm_nsfw WHERE sm_nsfw.series_id=b.series_id AND sm_nsfw.is_nsfw=1)`
		}
		items, err := func() ([]Book, error) {
			rows, err := s.db.QueryContext(ctx, query, args...)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			return scanBookRows(rows)
		}()
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			if hasScope && !scope.AllowsLibrary(item.LibraryID) {
				continue
			}
			out[item.ID] = item
		}
	}
	return out, nil
}

func (s *Store) SeriesByIDs(ctx context.Context, ids []string) (map[string]Series, error) {
	out := make(map[string]Series, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	unique := cleanStringSliceCaseSensitive(ids)
	excludeNSFW := !s.ShowNSFW(ctx)
	scope, hasScope := UserScopeFromContext(ctx)
	for _, chunk := range chunkStrings(unique, sqlInChunkSize) {
		args := make([]any, 0, len(chunk))
		for _, id := range chunk {
			args = append(args, id)
		}
		query := ExpandInPlaceholders(`
SELECT s.id,s.short_id,s.library_id,s.cid,s.name,s.relative_path,s.one_shot,s.one_shot_override,s.file_modified_at,s.created_at,s.updated_at,s.books_count
FROM series s
JOIN libraries l ON l.id=s.library_id AND l.enabled=1 AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id)
WHERE s.id IN (?...)`, len(args))
		if hasScope && !scope.IsAdmin {
			query += ` AND lower(trim(coalesce(l.provider_type,'')))<>'remote_ma'`
		}
		if excludeNSFW {
			query += ` AND NOT EXISTS (SELECT 1 FROM series_metadata sm_nsfw WHERE sm_nsfw.series_id=s.id AND sm_nsfw.is_nsfw=1)`
		}
		items, err := func() ([]Series, error) {
			rows, err := s.db.QueryContext(ctx, query, args...)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			return scanSeriesRows(rows)
		}()
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			if hasScope && !scope.AllowsLibrary(item.LibraryID) {
				continue
			}
			out[item.ID] = item
		}
	}
	return out, nil
}

func (s *Store) SetSeriesOneShotOverride(ctx context.Context, seriesID string, enabled bool) error {
	result, err := s.db.ExecContext(ctx, `
UPDATE series SET one_shot_override=?
WHERE id=? AND (NOT ? OR (one_shot=0 AND books_count=1))`, enabled, seriesID, enabled)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 0 {
		return err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT 1 FROM series WHERE id=?`, seriesID).Scan(new(int)); err != nil {
		return err
	}
	return ErrInvalidOneShotOverride
}

var ErrInvalidOneShotOverride = errors.New("one-shot override requires a regular series with exactly one book")

const bookNumberOrder = "b.effective_number_sort ASC,b.name COLLATE NOCASE ASC,b.id ASC"
const reverseBookNumberOrder = "b.effective_number_sort DESC,b.name COLLATE NOCASE DESC,b.id DESC"

const effectiveOneShotSQL = "(s.one_shot = 1 OR (s.one_shot_override = 1 AND s.books_count = 1))"

func oneShotPredicate(onlyOneShots bool) string {
	if onlyOneShots {
		return effectiveOneShotSQL
	}
	return "NOT " + effectiveOneShotSQL
}

const firstBookIDQuery = `SELECT b.id FROM books b WHERE b.series_id=? ORDER BY ` + bookNumberOrder + ` LIMIT 1`

func (s *Store) FirstBookInSeries(ctx context.Context, seriesID string) (Book, error) {
	var id string
	err := s.db.QueryRowContext(ctx, firstBookIDQuery, seriesID).Scan(&id)
	if err != nil {
		return Book{}, err
	}
	return s.bookByID(ctx, id, false, false)
}

func (s *Store) FirstBookInSeriesAny(ctx context.Context, seriesID string) (Book, error) {
	var id string
	err := s.db.QueryRowContext(ctx, firstBookIDQuery, seriesID).Scan(&id)
	if err != nil {
		return Book{}, err
	}
	return s.bookByID(ctx, id, true, false)
}

func (s *Store) NextBookInSeries(ctx context.Context, current Book) (Book, error) {
	return s.adjacentBookInSeries(ctx, current, ">", bookNumberOrder)
}

func (s *Store) PreviousBookInSeries(ctx context.Context, current Book) (Book, error) {
	return s.adjacentBookInSeries(ctx, current, "<", reverseBookNumberOrder)
}

func siblingBookIDQuery(op, order string) string {
	// Separate ranges let SQLite seek by name and ID when many books share a
	// number. A row-value inequality only seeks by number with this collation.
	seek := func(equal, field, current string) string {
		return `(SELECT b.id FROM books b INDEXED BY idx_books_series_eff_number
WHERE b.series_id=cur.series_id` + equal + ` AND ` + field + op + current +
			` ORDER BY ` + order + ` LIMIT 1)`
	}
	sameNumber := " AND b.effective_number_sort=cur.effective_number_sort"
	return `SELECT COALESCE(` +
		seek(sameNumber+" AND b.name COLLATE NOCASE=cur.name", "b.id", "cur.id") + "," +
		seek(sameNumber, "b.name COLLATE NOCASE", "cur.name") + "," +
		seek("", "b.effective_number_sort", "cur.effective_number_sort") + `)
FROM books cur JOIN series s ON s.id=cur.series_id
WHERE cur.id=? AND cur.series_id=? AND NOT ` + effectiveOneShotSQL
}

func (s *Store) adjacentBookInSeries(ctx context.Context, current Book, op, order string) (Book, error) {
	var id sql.NullString
	err := s.db.QueryRowContext(ctx, siblingBookIDQuery(op, order), current.ID, current.SeriesID).Scan(&id)
	if err != nil {
		return Book{}, err
	}
	if !id.Valid {
		return Book{}, sql.ErrNoRows
	}
	return s.BookByID(ctx, id.String)
}

type countsResult struct {
	libraries  int64
	series     int64
	books      int64
	comicBytes int64
}

func (s *Store) Counts(
	ctx context.Context,
) (libraries, series, books, comicBytes int64, err error) {
	res, err := shelfCached(ctx, s, "counts", false, s.queryCounts)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	return res.libraries, res.series, res.books, res.comicBytes, nil
}

func (s *Store) queryVisibleSeriesCount(ctx context.Context) (int64, error) {
	libraries, err := s.enabledLibraryIDs(ctx)
	if err != nil || len(libraries) == 0 {
		return 0, err
	}
	ph := Placeholders(len(libraries))
	args := make([]any, 0, 2*len(libraries))
	for _, id := range libraries {
		args = append(args, id)
	}
	query := `SELECT (SELECT count(*) FROM series WHERE library_id IN ` + ph + ")"
	if !s.ShowNSFW(ctx) {
		query += ` - (SELECT count(*) FROM series_metadata sm
JOIN series s ON s.id=sm.series_id WHERE sm.is_nsfw=1 AND s.library_id IN ` + ph + ")"
		args = append(args, args...)
	}
	return s.seriesCountQuery(ctx, query, args)
}

func (s *Store) queryCounts(ctx context.Context) (countsResult, error) {
	enabledLibs, err := s.enabledLibraryIDs(ctx)
	if err != nil {
		return countsResult{}, err
	}
	out := countsResult{libraries: int64(len(enabledLibs))}
	if len(enabledLibs) == 0 {
		return out, nil
	}
	libPlaceholders := Placeholders(len(enabledLibs))
	libArgs := make([]any, len(enabledLibs))
	for i, id := range enabledLibs {
		libArgs[i] = id
	}
	if err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM series WHERE library_id IN `+libPlaceholders, libArgs...).Scan(&out.series); err != nil {
		return countsResult{}, err
	}
	// Covering scan on idx_books_library_size(library_id, size) — single pass, no table lookups.
	if err := s.db.QueryRowContext(ctx,
		`SELECT count(*), coalesce(sum(size),0) FROM books WHERE library_id IN `+libPlaceholders, libArgs...).
		Scan(&out.books, &out.comicBytes); err != nil {
		return countsResult{}, err
	}
	if s.ShowNSFW(ctx) {
		return out, nil
	}
	// Subtract the small NSFW subset directly using idx_series_metadata_nsfw_series(is_nsfw, series_id).
	var nsfwSeries, nsfwBooks, nsfwBytes int64
	if err := s.db.QueryRowContext(ctx, `
SELECT count(*)
FROM series_metadata sm
JOIN series s ON s.id=sm.series_id
WHERE sm.is_nsfw=1 AND s.library_id IN `+libPlaceholders, libArgs...).Scan(&nsfwSeries); err != nil {
		return countsResult{}, err
	}
	if nsfwSeries > 0 {
		if err := s.db.QueryRowContext(ctx, `
SELECT count(*), coalesce(sum(b.size),0)
FROM books b
WHERE b.series_id IN (
  SELECT sm.series_id
  FROM series_metadata sm
  JOIN series s ON s.id=sm.series_id
  WHERE sm.is_nsfw=1 AND s.library_id IN `+libPlaceholders+`
)`, libArgs...).Scan(&nsfwBooks, &nsfwBytes); err != nil {
			return countsResult{}, err
		}
		out.series = max(int64(0), out.series-nsfwSeries)
		out.books = max(int64(0), out.books-nsfwBooks)
		out.comicBytes = max(int64(0), out.comicBytes-nsfwBytes)
	}
	return out, nil
}

func intersectLibraryIDs(requested, enabled []string) ([]string, bool) {
	if len(enabled) == 0 {
		return nil, true
	}
	if len(requested) == 0 {
		return enabled, false
	}
	reqClean := cleanStringSliceCaseSensitive(requested)
	if len(reqClean) == 0 {
		return nil, true
	}
	allowed := make(map[string]bool, len(enabled))
	for _, id := range enabled {
		allowed[id] = true
	}
	out := make([]string, 0, len(reqClean))
	for _, id := range reqClean {
		if allowed[id] {
			out = append(out, id)
		}
	}
	return out, len(out) == 0
}

func buildSeriesFilters(q SeriesQuery, enabledLibs []string, userID string) (string, []any, bool) {
	var clauses []string
	var args []any
	if !q.IncludeHidden {
		libs, empty := intersectLibraryIDs(q.LibraryIDs, enabledLibs)
		if empty {
			return "", nil, true
		}
		clauses = append(clauses, "s.library_id IN "+Placeholders(len(libs)))
		for _, value := range libs {
			args = append(args, value)
		}
	} else if len(q.LibraryIDs) > 0 {
		libs := cleanStringSliceCaseSensitive(q.LibraryIDs)
		clauses = append(clauses, "s.library_id IN "+Placeholders(len(libs)))
		for _, value := range libs {
			args = append(args, value)
		}
	}

	strictExcludeNSFW := hasExcludeNSFWToken(q.ExcludeTags) || hasExcludeNSFWToken(q.ExcludeGenres)
	effectiveNSFW := strings.ToLower(strings.TrimSpace(q.NSFWMode))
	if strictExcludeNSFW {
		if effectiveNSFW == "only" || effectiveNSFW == "true" {
			return "", nil, true
		}
		effectiveNSFW = "exclude"
	}
	switch effectiveNSFW {
	case "only", "true":
		clauses = append(clauses,
			"s.id IN (SELECT series_id FROM series_metadata WHERE is_nsfw=1)")
	case "all":
	default:
		clauses = append(clauses,
			"s.id NOT IN (SELECT series_id FROM series_metadata WHERE is_nsfw=1)")
	}
	if strictExcludeNSFW {
		// Excluding tag/genre "nsfw" hides sm.is_nsfw=1, sm.age_rating>=18, and single-book
		// bm.bgm_is_nsfw=1 via indexed lookups (partial index idx_book_metadata_nsfw).
		clauses = append(clauses,
			"NOT EXISTS (SELECT 1 FROM series_metadata sm_age WHERE sm_age.series_id=s.id AND sm_age.age_rating>=18)",
			"s.id NOT IN (SELECT b_nsfw.series_id FROM book_metadata bm_nsfw CROSS JOIN books b_nsfw ON b_nsfw.id=bm_nsfw.book_id WHERE bm_nsfw.bgm_is_nsfw=1)",
		)
	}

	if len(q.CollectionIDs) > 0 {
		cids := cleanStringSliceCaseSensitive(q.CollectionIDs)
		clauses = append(clauses,
			"s.id IN (SELECT cs.series_id FROM collection_series cs JOIN collections c ON c.id=cs.collection_id WHERE c.user_id=? AND cs.collection_id IN "+Placeholders(len(cids))+")")
		args = append(args, userID)
		for _, id := range cids {
			args = append(args, id)
		}
	}
	if searchSQL, searchArgs := buildSeriesSearchSQL(q.Search); searchSQL != "" {
		clauses = append(clauses, searchSQL)
		args = append(args, searchArgs...)
	}
	if q.OneShot != nil {
		clauses = append(clauses, oneShotPredicate(*q.OneShot))
	}
	if len(q.Statuses) > 0 {
		var statusClauses []string
		for _, st := range cleanStringSlice(q.Statuses) {
			upper := strings.ToUpper(st)
			if upper == "ONGOING" {
				statusClauses = append(statusClauses,
					`COALESCE((SELECT sm.status FROM series_metadata sm WHERE sm.series_id=s.id),'ONGOING')='ONGOING'`)
			} else {
				statusClauses = append(statusClauses,
					`s.id IN (SELECT sm.series_id FROM series_metadata sm WHERE sm.status=?)`)
				args = append(args, upper)
			}
		}
		if len(statusClauses) > 0 {
			clauses = append(clauses, "("+strings.Join(statusClauses, " OR ")+")")
		}
	}
	if len(q.Genres) > 0 {
		if sub, subArgs := buildFoldedTaxonomySeriesSubquery("sg", "series_genres", "genre", "genres_fts", q.Genres); sub != "" {
			clauses = append(clauses, `s.id IN (`+sub+`)`)
			args = append(args, subArgs...)
		}
	}
	if len(q.Tags) > 0 {
		if sub, subArgs := buildSeriesTagFilter(q.Tags); sub != "" {
			clauses = append(clauses, `s.id IN (`+sub+`)`)
			args = append(args, subArgs...)
		}
	}
	for _, g := range cleanFoldedDistinctValues(q.IncludeAllGenres) {
		if sub, subArgs := buildFoldedTaxonomySeriesSubquery("sg", "series_genres", "genre", "genres_fts", []string{g}); sub != "" {
			clauses = append(clauses, `s.id IN (`+sub+`)`)
			args = append(args, subArgs...)
		}
	}
	for _, t := range cleanFoldedDistinctValues(q.IncludeAllTags) {
		if sub, subArgs := buildSeriesTagFilter([]string{t}); sub != "" {
			clauses = append(clauses, `s.id IN (`+sub+`)`)
			args = append(args, subArgs...)
		}
	}
	if exclSQL, exclArgs := buildSeriesExcludeGenresClause("s.id", q.ExcludeGenres); exclSQL != "" {
		clauses = append(clauses, exclSQL)
		args = append(args, exclArgs...)
	}
	if exclSQL, exclArgs := buildSeriesExcludeTagsClause("s.id", q.ExcludeTags); exclSQL != "" {
		clauses = append(clauses, exclSQL)
		args = append(args, exclArgs...)
	}
	if len(q.Publishers) > 0 {
		if sub, subArgs := buildFoldedTaxonomySeriesSubquery("sm", "series_metadata", "publisher", "publisher_fts", q.Publishers); sub != "" {
			clauses = append(clauses, `s.id IN (`+sub+`)`)
			args = append(args, subArgs...)
		}
	}
	if len(q.Authors) > 0 {
		if sub, subArgs := buildFoldedTaxonomySeriesSubquery("sa", "series_authors", "name", "authors_fts", q.Authors); sub != "" {
			clauses = append(clauses, `s.id IN (`+sub+`)`)
			args = append(args, subArgs...)
		}
	}
	if len(q.Languages) > 0 {
		langs := cleanStringSlice(q.Languages)
		clauses = append(clauses,
			`s.id IN (SELECT sm.series_id FROM series_metadata sm WHERE sm.language COLLATE NOCASE IN `+Placeholders(len(langs))+`)`)
		for _, l := range langs {
			args = append(args, l)
		}
	}
	if scrapeStatus := strings.ToLower(strings.TrimSpace(q.ScrapeStatus)); scrapeStatus != "" {
		if scrapeStatus == ScrapeStatusNone || scrapeStatus == "pending" {
			clauses = append(clauses,
				`COALESCE((SELECT sm.scrape_status FROM series_metadata sm WHERE sm.series_id=s.id),'none')='none'`)
		} else {
			clauses = append(clauses,
				`s.id IN (SELECT sm.series_id FROM series_metadata sm WHERE sm.scrape_status=?)`)
			args = append(args, scrapeStatus)
		}
	}
	if conditions, condArgs := readStatusConditions(q.ReadStatus, "series", userID); len(conditions) > 0 {
		clauses = append(clauses, "("+strings.Join(conditions, " OR ")+")")
		args = append(args, condArgs...)
	}
	if q.Filter != nil {
		filterSQL, filterArgs := compileFilterNode(q.Filter, "series", userID)
		if filterSQL == "0" {
			return "", nil, true
		}
		if filterSQL != "" && filterSQL != "1" {
			clauses = append(clauses, "("+filterSQL+")")
			args = append(args, filterArgs...)
		}
	}
	if len(clauses) == 0 {
		return "", args, false
	}
	return " WHERE " + strings.Join(clauses, " AND "), args, false
}

func readStatusConditions(statuses []string, target, userID string) ([]string, []any) {
	seen := map[string]bool{}
	var conditions []string
	var args []any
	for _, raw := range statuses {
		status := strings.ToUpper(strings.TrimSpace(raw))
		if seen[status] {
			continue
		}
		seen[status] = true
		switch target {
		case "series":
			switch status {
			case "READ":
				conditions = append(conditions, "("+seriesReadCondition()+")")
				args = append(args, userID)
			case "IN_PROGRESS":
				conditions = append(conditions, "("+seriesInProgressCondition()+")")
				args = append(args, userID, userID)
			case "UNREAD":
				conditions = append(conditions, "("+seriesUnreadCondition()+")")
				args = append(args, userID)
			}
		case "book":
			switch status {
			case "READ":
				conditions = append(conditions,
					`EXISTS (SELECT 1 FROM book_read_progress p WHERE p.user_id=? AND p.book_id=b.id AND p.completed=1)`)
				args = append(args, userID)
			case "IN_PROGRESS":
				conditions = append(conditions,
					`EXISTS (SELECT 1 FROM book_read_progress p WHERE p.user_id=? AND p.book_id=b.id AND p.completed=0)`)
				args = append(args, userID)
			case "UNREAD":
				conditions = append(conditions,
					`NOT EXISTS (SELECT 1 FROM book_read_progress p WHERE p.user_id=? AND p.book_id=b.id)`)
				args = append(args, userID)
			}
		}
	}
	return conditions, args
}

func seriesReadCondition() string {
	return `s.books_count>0
AND NOT EXISTS (
 SELECT 1 FROM books not_read_book
 WHERE not_read_book.series_id=s.id
 AND NOT EXISTS (
  SELECT 1 FROM book_read_progress read_progress
  WHERE read_progress.user_id=? AND read_progress.book_id=not_read_book.id AND read_progress.completed=1
 )
)`
}

func seriesInProgressCondition() string {
	return `EXISTS (
 SELECT 1 FROM book_read_progress progressed
 WHERE progressed.user_id=? AND progressed.series_id=s.id
)
AND EXISTS (
 SELECT 1 FROM books incomplete_book
 WHERE incomplete_book.series_id=s.id
 AND NOT EXISTS (
  SELECT 1 FROM book_read_progress completed_progress
  WHERE completed_progress.user_id=? AND completed_progress.book_id=incomplete_book.id AND completed_progress.completed=1
 )
)`
}

func seriesUnreadCondition() string {
	return `NOT EXISTS (
 SELECT 1 FROM book_read_progress progressed
 WHERE progressed.user_id=? AND progressed.series_id=s.id
)`
}

func buildBookFilters(q BookQuery, enabledLibs []string, excludeNSFW bool, userID string) (string, []any, bool) {
	libs, empty := intersectLibraryIDs(q.LibraryIDs, enabledLibs)
	if empty {
		return "", nil, true
	}
	libraryColumn := "b.library_id"
	if q.SeriesID != "" {
		libraryColumn = "+b.library_id"
	}
	clauses := []string{libraryColumn + " IN " + Placeholders(len(libs))}
	args := make([]any, 0, len(libs)+4)
	for _, value := range libs {
		args = append(args, value)
	}
	if excludeNSFW {
		if q.SeriesID != "" {
			// Recheck the single series in this statement's snapshot, including
			// when called by ReadListBooksPage without a prior SeriesByID lookup.
			clauses = append(clauses,
				"NOT EXISTS (SELECT 1 FROM series_metadata WHERE series_id=? AND +is_nsfw=1)")
			args = append(args, q.SeriesID)
		} else {
			clauses = append(clauses,
				"b.series_id NOT IN (SELECT series_id FROM series_metadata WHERE is_nsfw=1)")
		}
	}
	if len(q.ReadListIDs) > 0 {
		rids := cleanStringSliceCaseSensitive(q.ReadListIDs)
		clauses = append(clauses,
			"b.id IN (SELECT rb.book_id FROM readlist_books rb JOIN readlists r ON r.id=rb.readlist_id WHERE r.user_id=? AND rb.readlist_id IN "+Placeholders(len(rids))+")")
		args = append(args, userID)
		for _, id := range rids {
			args = append(args, id)
		}
	}
	if searchSQL, searchArgs := buildBookSearchSQL(q.Search); searchSQL != "" {
		clauses = append(clauses, searchSQL)
		args = append(args, searchArgs...)
	}
	if q.SeriesID != "" {
		clauses = append(clauses, "b.series_id=?")
		args = append(args, q.SeriesID)
	}
	if q.OneShot != nil {
		clauses = append(clauses,
			"b.series_id IN (SELECT s.id FROM series s WHERE s.library_id IN "+Placeholders(len(libs))+
				" AND "+oneShotPredicate(*q.OneShot)+")")
		for _, id := range libs {
			args = append(args, id)
		}
	}
	if len(q.Tags) > 0 {
		if sub, subArgs := buildSeriesTagFilter(q.Tags); sub != "" {
			clauses = append(clauses, `b.series_id IN (`+sub+`)`)
			args = append(args, subArgs...)
		}
	}
	if len(q.Authors) > 0 {
		if sub, subArgs := buildFoldedTaxonomySeriesSubquery("sa", "series_authors", "name", "authors_fts", q.Authors); sub != "" {
			clauses = append(clauses, `b.series_id IN (`+sub+`)`)
			args = append(args, subArgs...)
		}
	}
	if conditions, condArgs := readStatusConditions(q.ReadStatus, "book", userID); len(conditions) > 0 {
		clauses = append(clauses, "("+strings.Join(conditions, " OR ")+")")
		args = append(args, condArgs...)
	}
	if q.Filter != nil {
		filterSQL, filterArgs := compileFilterNode(q.Filter, "book", userID)
		if filterSQL == "0" {
			return "", nil, true
		}
		if filterSQL != "" && filterSQL != "1" {
			clauses = append(clauses, "("+filterSQL+")")
			args = append(args, filterArgs...)
		}
	}
	if len(clauses) == 0 {
		return "", args, false
	}
	return " WHERE " + strings.Join(clauses, " AND "), args, false
}

func compileFilterNode(node *FilterNode, target, userID string) (string, []any) {
	if node == nil || node.ConstTrue {
		return "1", nil
	}
	if node.ConstFalse {
		return "0", nil
	}
	if len(node.AllOf) > 0 {
		parts := make([]string, 0, len(node.AllOf))
		var args []any
		for i := range node.AllOf {
			sub, subArgs := compileFilterNode(&node.AllOf[i], target, userID)
			if sub == "0" {
				return "0", nil
			}
			if sub == "" || sub == "1" {
				continue
			}
			parts = append(parts, sub)
			args = append(args, subArgs...)
		}
		if len(parts) == 0 {
			return "1", nil
		}
		if len(parts) == 1 {
			return parts[0], args
		}
		return "(" + strings.Join(parts, " AND ") + ")", args
	}
	if len(node.AnyOf) > 0 {
		parts := make([]string, 0, len(node.AnyOf))
		var args []any
		for i := range node.AnyOf {
			sub, subArgs := compileFilterNode(&node.AnyOf[i], target, userID)
			if sub == "1" {
				return "1", nil
			}
			if sub == "" || sub == "0" {
				continue
			}
			parts = append(parts, sub)
			args = append(args, subArgs...)
		}
		if len(parts) == 0 {
			return "0", nil
		}
		if len(parts) == 1 {
			return parts[0], args
		}
		return "(" + strings.Join(parts, " OR ") + ")", args
	}
	return compileFilterLeaf(node, target, userID)
}

func compileFilterLeaf(node *FilterNode, target, userID string) (string, []any) {
	field := strings.ToLower(strings.TrimSpace(node.Field))
	op := strings.ToLower(strings.TrimSpace(node.Op))
	val := strings.TrimSpace(node.Value)
	role := strings.TrimSpace(node.Role)
	seriesIDCol := "s.id"
	libIDCol := "s.library_id"
	if target == "book" {
		seriesIDCol = "b.series_id"
		libIDCol = "b.library_id"
	}

	switch field {
	case "deleted":
		switch op {
		case "isfalse":
			return "1", nil
		case "istrue":
			return "0", nil
		default:
			return "0", nil
		}
	case "oneshot":
		var wantOneShot bool
		switch op {
		case "istrue":
			wantOneShot = true
		case "isfalse":
			wantOneShot = false
		default:
			if node.BoolValue == nil {
				return "0", nil
			}
			wantOneShot = *node.BoolValue
		}
		pred := oneShotPredicate(wantOneShot)
		if target == "series" {
			return "(" + pred + ")", nil
		}
		return "EXISTS (SELECT 1 FROM series s WHERE s.id=b.series_id AND " + pred + ")", nil
	case "mediastatus":
		ready := strings.EqualFold(val, "READY")
		switch op {
		case "is", "":
			if ready {
				return "1", nil
			}
			return "0", nil
		case "isnot":
			if ready {
				return "0", nil
			}
			return "1", nil
		default:
			return "0", nil
		}
	case "libraryid":
		switch op {
		case "is", "":
			if val == "" {
				return "0", nil
			}
			return libIDCol + "=?", []any{val}
		case "isnot":
			if val == "" {
				return "1", nil
			}
			return libIDCol + "<>?", []any{val}
		default:
			return "0", nil
		}
	case "collectionid":
		if target != "series" {
			return "0", nil
		}
		expr := "EXISTS (SELECT 1 FROM collection_series cs JOIN collections c ON c.id=cs.collection_id WHERE c.user_id=? AND cs.collection_id=? AND cs.series_id=s.id)"
		switch op {
		case "is", "":
			if val == "" {
				return "0", nil
			}
			return expr, []any{userID, val}
		case "isnot":
			if val == "" {
				return "1", nil
			}
			return "NOT " + expr, []any{userID, val}
		default:
			return "0", nil
		}
	case "readlistid":
		if target != "book" {
			return "0", nil
		}
		expr := "EXISTS (SELECT 1 FROM readlist_books rb JOIN readlists r ON r.id=rb.readlist_id WHERE r.user_id=? AND rb.readlist_id=? AND rb.book_id=b.id)"
		switch op {
		case "is", "":
			if val == "" {
				return "0", nil
			}
			return expr, []any{userID, val}
		case "isnot":
			if val == "" {
				return "1", nil
			}
			return "NOT " + expr, []any{userID, val}
		default:
			return "0", nil
		}
	case "seriesid":
		if target != "book" {
			return "0", nil
		}
		switch op {
		case "is", "":
			if val == "" {
				return "0", nil
			}
			return "b.series_id=?", []any{val}
		case "isnot":
			if val == "" {
				return "1", nil
			}
			return "b.series_id<>?", []any{val}
		default:
			return "0", nil
		}
	case "readstatus":
		conds, condArgs := readStatusConditions([]string{val}, target, userID)
		if len(conds) == 0 {
			return "0", nil
		}
		switch op {
		case "is", "":
			return conds[0], condArgs
		case "isnot":
			return "(NOT " + conds[0] + ")", condArgs
		default:
			return "0", nil
		}
	case "status", "seriesstatus":
		if target != "series" {
			return "0", nil
		}
		upper := strings.ToUpper(val)
		switch upper {
		case "ONGOING", "ENDED", "HIATUS", "ABANDONED":
		default:
			return "0", nil
		}
		if upper == "ONGOING" {
			switch op {
			case "is", "":
				return `COALESCE(NULLIF((SELECT sm.status FROM series_metadata sm WHERE sm.series_id=s.id),''),'ONGOING')='ONGOING'`, nil
			case "isnot":
				return `COALESCE(NULLIF((SELECT sm.status FROM series_metadata sm WHERE sm.series_id=s.id),''),'ONGOING')<>'ONGOING'`, nil
			default:
				return "0", nil
			}
		}
		expr := `EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=s.id AND sm.status=?)`
		switch op {
		case "is", "":
			return expr, []any{upper}
		case "isnot":
			return "NOT " + expr, []any{upper}
		default:
			return "0", nil
		}
	case "genre":
		if target != "series" {
			return "0", nil
		}
		if val == "" {
			if op == "isnot" {
				return "1", nil
			}
			return "0", nil
		}
		switch op {
		case "is", "":
			sub, subArgs := buildFoldedTaxonomySeriesSubquery("sg", "series_genres", "genre", "genres_fts", []string{val})
			if sub == "" {
				return "0", nil
			}
			return "s.id IN (" + sub + ")", subArgs
		case "isnot":
			excl, exclArgs := buildSeriesExcludeGenresClause("s.id", []string{val})
			if excl == "" {
				return "1", nil
			}
			return excl, exclArgs
		default:
			return "0", nil
		}
	case "tag":
		if val == "" {
			if op == "isnot" {
				return "1", nil
			}
			return "0", nil
		}
		switch op {
		case "is", "":
			sub, subArgs := buildSeriesTagFilter([]string{val})
			if sub == "" {
				return "0", nil
			}
			return seriesIDCol + " IN (" + sub + ")", subArgs
		case "isnot":
			excl, exclArgs := buildSeriesExcludeTagsClause(seriesIDCol, []string{val})
			if excl == "" {
				return "1", nil
			}
			return excl, exclArgs
		default:
			return "0", nil
		}
	case "publisher":
		if target != "series" {
			return "0", nil
		}
		if val == "" {
			if op == "isnot" {
				return "1", nil
			}
			return "0", nil
		}
		sub, subArgs := buildFoldedTaxonomySeriesSubquery("sm", "series_metadata", "publisher", "publisher_fts", []string{val})
		if sub == "" {
			if op == "isnot" {
				return "1", nil
			}
			return "0", nil
		}
		switch op {
		case "is", "":
			return "s.id IN (" + sub + ")", subArgs
		case "isnot":
			return "s.id NOT IN (" + sub + ")", subArgs
		default:
			return "0", nil
		}
	case "author":
		if val == "" && role == "" {
			if op == "isnot" {
				return "1", nil
			}
			return "0", nil
		}
		if role != "" {
			var expr string
			var args []any
			if val == "" {
				expr = "EXISTS (SELECT 1 FROM series_authors sa WHERE sa.series_id=" + seriesIDCol + " AND sa.role=? COLLATE NOCASE)"
				args = []any{role}
			} else if folded := cjk.SearchKey(val); folded != "" {
				expr = "EXISTS (SELECT 1 FROM series_authors sa WHERE sa.series_id=" + seriesIDCol + " AND sa.role=? COLLATE NOCASE AND (sa.name=? COLLATE NOCASE OR cjk_key(sa.name)=?))"
				args = []any{role, val, folded}
			} else {
				expr = "EXISTS (SELECT 1 FROM series_authors sa WHERE sa.series_id=" + seriesIDCol + " AND sa.role=? COLLATE NOCASE AND sa.name=? COLLATE NOCASE)"
				args = []any{role, val}
			}
			switch op {
			case "is", "":
				return expr, args
			case "isnot":
				return "NOT " + expr, args
			default:
				return "0", nil
			}
		}
		sub, subArgs := buildFoldedTaxonomySeriesSubquery("sa", "series_authors", "name", "authors_fts", []string{val})
		if sub == "" {
			if op == "isnot" {
				return "1", nil
			}
			return "0", nil
		}
		switch op {
		case "is", "":
			return seriesIDCol + " IN (" + sub + ")", subArgs
		case "isnot":
			return seriesIDCol + " NOT IN (" + sub + ")", subArgs
		default:
			return "0", nil
		}
	case "language":
		if target != "series" {
			return "0", nil
		}
		if val == "" {
			if op == "isnot" {
				return "1", nil
			}
			return "0", nil
		}
		expr := "EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=s.id AND sm.language=? COLLATE NOCASE)"
		switch op {
		case "is", "":
			return expr, []any{val}
		case "isnot":
			return "NOT " + expr, []any{val}
		default:
			return "0", nil
		}
	case "title":
		return compileTitleFilterLeaf(target, op, val)
	case "releasedate":
		return compileReleaseDateFilterLeaf(target, op, val)
	default:
		if expr, args, ok := compileExtendedFilterLeaf(node, target, userID); ok {
			return expr, args
		}
		return "0", nil
	}
}

func compileTitleFilterLeaf(target, op, val string) (string, []any) {
	if op == "" {
		op = "is"
	}
	negate := false
	baseOp := op
	switch op {
	case "isnot":
		negate, baseOp = true, "is"
	case "doesnotcontain":
		negate, baseOp = true, "contains"
	case "doesnotbeginwith":
		negate, baseOp = true, "beginswith"
	case "doesnotendwith":
		negate, baseOp = true, "endswith"
	}

	var expr string
	var args []any
	switch baseOp {
	case "is":
		if target == "series" {
			expr = `(COALESCE(NULLIF((SELECT sm.title FROM series_metadata sm WHERE sm.series_id=s.id),''), s.name)=? COLLATE NOCASE OR s.name=? COLLATE NOCASE)`
		} else {
			expr = `(COALESCE(NULLIF((SELECT bm.title FROM book_metadata bm WHERE bm.book_id=b.id),''), b.name)=? COLLATE NOCASE OR b.name=? COLLATE NOCASE)`
		}
		args = []any{val, val}
	case "contains":
		if val == "" {
			if negate {
				return "0", nil
			}
			return "1", nil
		}
		like := "%" + escapeLike(val) + "%"
		folded := cjk.SearchKey(val)
		if target == "series" {
			if folded != "" {
				expr = `(s.name LIKE ? ESCAPE '\' COLLATE NOCASE OR cjk_contains(s.name, ?) OR EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=s.id AND (sm.title LIKE ? ESCAPE '\' COLLATE NOCASE OR cjk_contains(sm.title, ?))))`
				args = []any{like, folded, like, folded}
			} else {
				expr = `(s.name LIKE ? ESCAPE '\' COLLATE NOCASE OR EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=s.id AND sm.title LIKE ? ESCAPE '\' COLLATE NOCASE))`
				args = []any{like, like}
			}
		} else {
			if folded != "" {
				expr = `(b.name LIKE ? ESCAPE '\' COLLATE NOCASE OR cjk_contains(b.name, ?) OR EXISTS (SELECT 1 FROM book_metadata bm WHERE bm.book_id=b.id AND (bm.title LIKE ? ESCAPE '\' COLLATE NOCASE OR cjk_contains(bm.title, ?))))`
				args = []any{like, folded, like, folded}
			} else {
				expr = `(b.name LIKE ? ESCAPE '\' COLLATE NOCASE OR EXISTS (SELECT 1 FROM book_metadata bm WHERE bm.book_id=b.id AND bm.title LIKE ? ESCAPE '\' COLLATE NOCASE))`
				args = []any{like, like}
			}
		}
	case "beginswith", "endswith":
		if val == "" {
			if negate {
				return "0", nil
			}
			return "1", nil
		}
		like := escapeLike(val) + "%"
		if baseOp == "endswith" {
			like = "%" + escapeLike(val)
		}
		if target == "series" {
			expr = `(s.name LIKE ? ESCAPE '\' COLLATE NOCASE OR EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id=s.id AND sm.title LIKE ? ESCAPE '\' COLLATE NOCASE))`
		} else {
			expr = `(b.name LIKE ? ESCAPE '\' COLLATE NOCASE OR EXISTS (SELECT 1 FROM book_metadata bm WHERE bm.book_id=b.id AND bm.title LIKE ? ESCAPE '\' COLLATE NOCASE))`
		}
		args = []any{like, like}
	default:
		return "0", nil
	}
	if negate {
		return "(NOT " + expr + ")", args
	}
	return expr, args
}

func compileReleaseDateFilterLeaf(target, op, val string) (string, []any) {
	dateExpr := `COALESCE(norm_release_date((SELECT sbm.release_date FROM series_books_metadata sbm WHERE sbm.series_id=s.id)), norm_release_date((SELECT sm.release_date FROM series_metadata sm WHERE sm.series_id=s.id)))`
	if target == "book" {
		dateExpr = `norm_release_date((SELECT bm.release_date FROM book_metadata bm WHERE bm.book_id=b.id))`
	}
	switch op {
	case "after", "before", "is", "isnot":
		norm, ok := normalizeReleaseDate(val)
		if !ok {
			if op == "isnot" {
				return "1", nil
			}
			return "0", nil
		}
		switch op {
		case "after":
			return "(" + dateExpr + " > ?)", []any{norm}
		case "before":
			return "(" + dateExpr + " < ?)", []any{norm}
		case "is":
			return "(" + dateExpr + " = ?)", []any{norm}
		case "isnot":
			return "(COALESCE(" + dateExpr + ", '') <> ?)", []any{norm}
		}
	case "isnull":
		return "(" + dateExpr + " IS NULL)", nil
	case "isnotnull":
		return "(" + dateExpr + " IS NOT NULL)", nil
	default:
		return "0", nil
	}
	return "0", nil
}

func scanSeriesRows(rows *sql.Rows) ([]Series, error) {
	out := make([]Series, 0)
	for rows.Next() {
		var item Series
		var modified sql.NullString
		var created, updated string
		if err := rows.Scan(
			&item.ID, &item.ShortID, &item.LibraryID, &item.CID, &item.Name, &item.RelativePath, &item.OneShot, &item.OneShotOverride,
			&modified, &created, &updated, &item.BooksCount,
		); err != nil {
			return nil, err
		}
		item.FileModifiedAt = parseNullableTime(modified)
		item.CreatedAt = parseTime(created)
		item.UpdatedAt = parseTime(updated)
		out = append(out, item)
	}
	return out, rows.Err()
}

func scanSeriesRowsWithTotal(rows *sql.Rows) ([]Series, int64, error) {
	out := make([]Series, 0)
	var total int64
	for rows.Next() {
		var item Series
		var id, shortID, library, cid, name, path, modified, created, updated sql.NullString
		var oneShot, override sql.NullBool
		var booksCount sql.NullInt64
		if err := rows.Scan(&id, &shortID, &library, &cid, &name, &path, &oneShot, &override,
			&modified, &created, &updated, &booksCount, &total); err != nil {
			return nil, 0, err
		}
		if !id.Valid {
			continue // The count row when the query has no page results.
		}
		item.ID, item.ShortID, item.LibraryID, item.CID, item.Name, item.RelativePath = id.String, shortID.String, library.String, cid.String, name.String, path.String
		item.OneShot, item.OneShotOverride = oneShot.Bool, override.Bool
		item.BooksCount = int(booksCount.Int64)
		item.FileModifiedAt = parseNullableTime(modified)
		item.CreatedAt = parseTime(created.String)
		item.UpdatedAt = parseTime(updated.String)
		out = append(out, item)
	}
	return out, total, rows.Err()
}

func scanBookRows(rows *sql.Rows) ([]Book, error) {
	out := make([]Book, 0)
	for rows.Next() {
		var item Book
		var fileCreated, fileModified sql.NullString
		var created, updated string
		if err := rows.Scan(
			&item.ID, &item.ShortID, &item.SeriesID, &item.LibraryID, &item.FileID, &item.ParentCID,
			&item.Name, &item.Size, &item.PickCode, &item.SHA1, &fileCreated, &fileModified,
			&item.NumberSort, &created, &updated, &item.PageCount,
			&item.EPUBModeOverride, &item.EPUBLayout, &item.EPUBLayoutVersion, &item.ReadingDirHint, &item.RawSize, &item.NeedSizeCalibration, &item.ResourceKey, &item.VirtualChaptersState, &item.VirtualChaptersCount,
		); err != nil {
			return nil, err
		}
		item.FileCreatedAt = parseNullableTime(fileCreated)
		item.FileModifiedAt = parseNullableTime(fileModified)
		item.CreatedAt = parseTime(created)
		item.UpdatedAt = parseTime(updated)
		out = append(out, item)
	}
	return out, rows.Err()
}

func scanBookRowsWithTotal(rows *sql.Rows) ([]Book, int64, error) {
	out := make([]Book, 0)
	var total int64
	for rows.Next() {
		var item Book
		var fileCreated, fileModified sql.NullString
		var created, updated string
		if err := rows.Scan(
			&item.ID, &item.ShortID, &item.SeriesID, &item.LibraryID, &item.FileID, &item.ParentCID,
			&item.Name, &item.Size, &item.PickCode, &item.SHA1, &fileCreated, &fileModified,
			&item.NumberSort, &created, &updated, &item.PageCount,
			&item.EPUBModeOverride, &item.EPUBLayout, &item.EPUBLayoutVersion, &item.ReadingDirHint, &item.RawSize, &item.NeedSizeCalibration, &item.ResourceKey, &item.VirtualChaptersState, &item.VirtualChaptersCount,
			&total,
		); err != nil {
			return nil, 0, err
		}
		item.FileCreatedAt = parseNullableTime(fileCreated)
		item.FileModifiedAt = parseNullableTime(fileModified)
		item.CreatedAt = parseTime(created)
		item.UpdatedAt = parseTime(updated)
		out = append(out, item)
	}
	return out, total, rows.Err()
}

func cleanStringSliceCaseSensitive(items []string) []string {
	out := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, raw := range items {
		v := strings.TrimSpace(raw)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func chunkStrings(items []string, chunkSize int) [][]string {
	if len(items) == 0 {
		return nil
	}
	if chunkSize <= 0 || len(items) <= chunkSize {
		return [][]string{items}
	}
	out := make([][]string, 0, (len(items)+chunkSize-1)/chunkSize)
	for start := 0; start < len(items); start += chunkSize {
		end := min(start+chunkSize, len(items))
		out = append(out, items[start:end])
	}
	return out
}

func escapeLike(value string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return replacer.Replace(value)
}

func parseNullableTime(value sql.NullString) *time.Time {
	if !value.Valid || value.String == "" {
		return nil
	}
	parsed := parseTime(value.String)
	return &parsed
}

func parseTime(value string) time.Time {
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Unix(0, 0).UTC()
	}
	return parsed
}

func Placeholders(count int) string {
	if count <= 0 {
		return ""
	}
	return fmt.Sprintf("(%s)", strings.TrimSuffix(strings.Repeat("?,", count), ","))
}

const inPlaceholderToken = "(?...)"

// ExpandInPlaceholders replaces each "(?...)" token in query with a
// parameterized "(?,?,...)" placeholder list of the corresponding count.
// Only '?' placeholders are ever emitted, keeping dynamic IN lists structurally
// safe from SQL injection.
func ExpandInPlaceholders(query string, counts ...int) string {
	for _, n := range counts {
		query = strings.Replace(query, inPlaceholderToken, Placeholders(n), 1)
	}
	return query
}
