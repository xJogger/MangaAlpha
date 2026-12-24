package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cjk"
)

// AgeRatings returns sorted, deduplicated non-empty series age ratings visible in the
// caller's UserScope, cached in shelfCache by VisibilityCacheKey + shelf_revision.catalog.
func (s *Store) AgeRatings(ctx context.Context, libraryIDs []string) ([]string, error) {
	cleaned := cleanStringSliceCaseSensitive(libraryIDs)
	if len(cleaned) == 0 {
		return shelfCached(ctx, s, "taxonomy:age-ratings", false, func(ctx context.Context) ([]string, error) {
			return s.queryAgeRatings(ctx, nil)
		})
	}
	slices.Sort(cleaned)
	encoded, _ := json.Marshal(cleaned)
	return shelfCached(ctx, s, "taxonomy:age-ratings:"+string(encoded), false, func(ctx context.Context) ([]string, error) {
		return s.queryAgeRatings(ctx, cleaned)
	})
}

func (s *Store) queryAgeRatings(ctx context.Context, libraryIDs []string) ([]string, error) {
	enabledLibs, err := s.enabledLibraryIDs(ctx)
	if err != nil {
		return nil, err
	}
	libs, empty := intersectLibraryIDs(libraryIDs, enabledLibs)
	if empty {
		return []string{}, nil
	}
	query := ExpandInPlaceholders(`
SELECT DISTINCT sm.age_rating
FROM series_metadata sm
JOIN series s ON s.id=sm.series_id
WHERE sm.age_rating IS NOT NULL AND TRIM(CAST(sm.age_rating AS TEXT))<>'' AND s.library_id IN (?...)`, len(libs))
	if !s.ShowNSFW(ctx) {
		query += ` AND sm.is_nsfw=0`
	}
	query += ` ORDER BY CAST(sm.age_rating AS INTEGER) ASC, CAST(sm.age_rating AS TEXT) ASC`
	args := make([]any, 0, len(libs))
	for _, id := range libs {
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	seen := make(map[string]struct{})
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		val := strings.TrimSpace(raw)
		if val == "" {
			continue
		}
		if _, dup := seen[val]; dup {
			continue
		}
		seen[val] = struct{}{}
		out = append(out, val)
	}
	return out, rows.Err()
}

// DeleteClientSettings removes multiple user-scoped client setting keys atomically
// for the caller's user ID without bumping shelf_revision.catalog.
func (s *Store) DeleteClientSettings(ctx context.Context, keys []string) error {
	cleaned := cleanStringSliceCaseSensitive(keys)
	if len(cleaned) == 0 {
		return nil
	}
	userID := UserIDFromContext(ctx)
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		for _, chunk := range chunkStrings(cleaned, sqlInChunkSize) {
			args := make([]any, 0, 1+len(chunk))
			args = append(args, userID)
			for _, k := range chunk {
				args = append(args, k)
			}
			if _, err := tx.ExecContext(ctx,
				ExpandInPlaceholders(`DELETE FROM client_settings WHERE user_id=? AND key IN (?...)`, len(chunk)),
				args...,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

func normalizeCatalogSorts(sortValue string, sorts []string) []string {
	var out []string
	if len(sorts) > 0 {
		out = make([]string, 0, len(sorts))
		for _, raw := range sorts {
			if norm := normalizeCatalogSort(raw); norm != "" {
				out = append(out, norm)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	if norm := normalizeCatalogSort(sortValue); norm != "" {
		return []string{norm}
	}
	return nil
}

func splitSortSpec(spec string) (field, dir string) {
	rawField, rawDir, _ := strings.Cut(spec, ",")
	field = strings.ToLower(strings.TrimSpace(rawField))
	if strings.EqualFold(strings.TrimSpace(rawDir), "desc") {
		return field, "DESC"
	}
	return field, "ASC"
}

func isLegacySingleSeriesSort(sorts []string) bool {
	if len(sorts) == 0 {
		return true
	}
	if len(sorts) > 1 {
		return false
	}
	spec := sorts[0]
	if strings.Contains(spec, "random") {
		return true
	}
	field, _ := splitSortSpec(spec)
	switch field {
	case "", "metadata.titlesort", "titlesort", "title", "name",
		"lastmodifieddate", "createddate", "bgmrank", "bgmscore", "relevance":
		return true
	default:
		return false
	}
}

func isLegacySingleBookSort(sorts []string) bool {
	if len(sorts) == 0 {
		return true
	}
	if len(sorts) > 1 {
		return false
	}
	spec := sorts[0]
	if strings.Contains(spec, "random") {
		return true
	}
	field, _ := splitSortSpec(spec)
	switch field {
	case "", "number", "numbersort", "metadata.numbersort",
		"relevance", "readprogress.readdate", "readdate",
		"lastmodifieddate", "createddate", "metadata.title", "name":
		return true
	default:
		return false
	}
}

type seriesMultiOrderSpec struct {
	selectCols string
	innerOrder string
	outerOrder string
	joins      string
	args       []any
}

func buildSeriesMultiOrderSpec(sorts []string, search, userID string) seriesMultiOrderSpec {
	var (
		selectParts []string
		innerParts  []string
		outerParts  []string
		args        []any
		needSM      bool
		needSBM     bool
		isRandom    bool
	)

	addCol := func(expr, dir string, nullsLast bool) {
		alias := "_s" + strconv.Itoa(len(selectParts))
		selectParts = append(selectParts, expr+" AS "+alias)
		clause := alias
		outerClause := "p." + alias
		if dir != "" {
			clause += " " + dir
			outerClause += " " + dir
		}
		if nullsLast {
			clause += " NULLS LAST"
			outerClause += " NULLS LAST"
		}
		innerParts = append(innerParts, clause)
		outerParts = append(outerParts, outerClause)
	}

	const titleOrder = `COALESCE(NULLIF(sm.title_sort,''), s.name) COLLATE NOCASE`

	for _, spec := range sorts {
		if strings.Contains(spec, "random") {
			addCol("RANDOM()", "", false)
			isRandom = true
			break
		}
		field, dir := splitSortSpec(spec)
		switch field {
		case "metadata.titlesort", "titlesort", "title", "name":
			needSM = true
			addCol(titleOrder, dir, false)
		case "lastmodifieddate":
			addCol("s.sort_modified_at", dir, false)
		case "filelastmodified":
			addCol("COALESCE(NULLIF(s.latest_book_modified_at,''), NULLIF(s.file_modified_at,''), NULLIF(s.latest_book_content_updated_at,''), s.updated_at)", dir, false)
		case "createddate":
			addCol("s.sort_created_at", dir, false)
		case "booksmetadata.releasedate", "metadata.releasedate", "releasedate":
			needSM = true
			needSBM = true
			addCol(`COALESCE(norm_release_date(sbm.release_date), norm_release_date(sm.release_date))`, dir, true)
		case "bookscount":
			addCol("s.books_count", dir, false)
		case "bgmrank":
			needSM = true
			addCol("CASE WHEN sm.bgm_rank>0 THEN sm.bgm_rank END", dir, true)
		case "bgmscore":
			needSM = true
			addCol("COALESCE(sm.bgm_score, -1)", dir, false)
		case "readdate", "readprogress.readdate":
			addCol(`(SELECT MAX(strftime('%Y-%m-%dT%H:%M:%fZ', COALESCE(NULLIF(p.read_date,''), p.updated_at))) FROM book_read_progress p WHERE p.user_id=? AND p.series_id=s.id)`, dir, true)
			args = append(args, userID)
		case "relevance":
			if strings.TrimSpace(search) != "" {
				if key := cjk.SearchKey(extractPrimarySearchPhrase(search)); key != "" {
					needSM = true
					prefix := escapeLike(key) + "%"
					contains := "%" + escapeLike(key) + "%"
					expr := `CASE
 WHEN cjk_key(COALESCE(NULLIF(sm.title,''), s.name)) = ? THEN 0
 WHEN cjk_key(s.name) = ? THEN 1
 WHEN cjk_key(COALESCE(NULLIF(sm.title,''), s.name)) LIKE ? ESCAPE '\' THEN 2
 WHEN cjk_key(s.name) LIKE ? ESCAPE '\' THEN 3
 WHEN cjk_key(COALESCE(NULLIF(sm.title,''), s.name)) LIKE ? ESCAPE '\' THEN 4
 WHEN cjk_key(s.name) LIKE ? ESCAPE '\' THEN 5
 ELSE 6 END`
					addCol(expr, "ASC", false)
					args = append(args, key, key, prefix, prefix, contains, contains)
				}
			}
		}
	}

	if len(selectParts) == 0 {
		needSM = true
		addCol(titleOrder, "ASC", false)
	}
	if !isRandom {
		innerParts = append(innerParts, "s.id ASC")
		outerParts = append(outerParts, "p.id ASC")
	}

	var joins string
	if needSM {
		joins += " LEFT JOIN series_metadata sm ON sm.series_id=s.id"
	}
	if needSBM {
		joins += " LEFT JOIN series_books_metadata sbm ON sbm.series_id=s.id"
	}
	return seriesMultiOrderSpec{
		selectCols: ", " + strings.Join(selectParts, ", "),
		innerOrder: strings.Join(innerParts, ", "),
		outerOrder: " ORDER BY " + strings.Join(outerParts, ", "),
		joins:      joins,
		args:       args,
	}
}

type bookMultiOrderSpec struct {
	order string
	joins string
	args  []any
}

func buildBookMultiOrderSpec(sorts []string, search, userID, progMode string) bookMultiOrderSpec {
	var (
		orderParts []string
		args       []any
		needSeries bool
		needBM     bool
		isRandom   bool
	)

	for _, spec := range sorts {
		if strings.Contains(spec, "random") {
			orderParts = append(orderParts, "RANDOM()")
			isRandom = true
			break
		}
		field, dir := splitSortSpec(spec)
		switch field {
		case "series", "series.titlesort", "series.name", "seriestitle":
			needSeries = true
			orderParts = append(orderParts, `COALESCE(NULLIF(sm_sort.title_sort,''), s_sort.name) COLLATE NOCASE `+dir)
		case "metadata.numbersort", "numbersort", "number":
			orderParts = append(orderParts, "b.effective_number_sort "+dir)
		case "metadata.title", "title":
			needBM = true
			orderParts = append(orderParts, `COALESCE(NULLIF(bm_sort.title,''), b.name) COLLATE NOCASE `+dir)
		case "name", "url", "filename":
			orderParts = append(orderParts, "b.name COLLATE NOCASE "+dir)
		case "metadata.releasedate", "releasedate", "booksmetadata.releasedate":
			needBM = true
			orderParts = append(orderParts, `norm_release_date(bm_sort.release_date) `+dir+` NULLS LAST`)
		case "filesize", "size", "sizebytes":
			orderParts = append(orderParts, "b.size "+dir)
		case "createddate":
			orderParts = append(orderParts, "b.sort_created_at "+dir)
		case "lastmodifieddate":
			orderParts = append(orderParts, "b.sort_modified_at "+dir)
		case "filelastmodified":
			orderParts = append(orderParts, "COALESCE(NULLIF(b.file_modified_at,''), NULLIF(b.content_updated_at,''), b.updated_at) "+dir)
		case "readprogress.readdate", "readdate":
			if progMode != "" {
				orderParts = append(orderParts, `strftime('%Y-%m-%dT%H:%M:%fZ', COALESCE(NULLIF(p.read_date,''), p.updated_at)) `+dir)
			} else {
				orderParts = append(orderParts, `(SELECT strftime('%Y-%m-%dT%H:%M:%fZ', COALESCE(NULLIF(p.read_date,''), p.updated_at)) FROM book_read_progress p WHERE p.user_id=? AND p.book_id=b.id) `+dir+` NULLS LAST`)
				args = append(args, userID)
			}
		case "relevance":
			if strings.TrimSpace(search) != "" {
				phrase := extractPrimarySearchPhrase(search)
				key := cjk.SearchKey(phrase)
				if phrase != "" && key != "" {
					prefix := escapeLike(key) + "%"
					contains := "%" + escapeLike(key) + "%"
					orderParts = append(orderParts, `CASE
 WHEN cjk_key(b.name) = ? THEN 0
 WHEN cjk_key(b.name) LIKE ? ESCAPE '\' THEN 1
 WHEN cjk_key(b.name) LIKE ? ESCAPE '\' THEN 2
 ELSE 3 END ASC`)
					args = append(args, key, prefix, contains)
				}
			}
		}
	}

	if len(orderParts) == 0 {
		return bookMultiOrderSpec{order: bookNumberOrder}
	}
	if !isRandom {
		orderParts = append(orderParts, "b.id ASC")
	}

	var joins string
	if needSeries {
		joins += " LEFT JOIN series s_sort ON s_sort.id=b.series_id LEFT JOIN series_metadata sm_sort ON sm_sort.series_id=b.series_id"
	}
	if needBM {
		joins += " LEFT JOIN book_metadata bm_sort ON bm_sort.book_id=b.id"
	}
	return bookMultiOrderSpec{
		order: strings.Join(orderParts, ", "),
		joins: joins,
		args:  args,
	}
}

// compileExtendedFilterLeaf compiles v4.5.1 advanced filter leaves (complete, ageRating, readDate).
// Returns handled=false for legacy fields handled in catalog.go.
func compileExtendedFilterLeaf(node *FilterNode, target, userID string) (string, []any, bool) {
	field := strings.ToLower(strings.TrimSpace(node.Field))
	op := strings.ToLower(strings.TrimSpace(node.Op))
	val := strings.TrimSpace(node.Value)

	switch field {
	case "complete":
		if target != "series" {
			return "0", nil, true
		}
		var wantComplete bool
		switch op {
		case "istrue":
			wantComplete = true
		case "isfalse":
			wantComplete = false
		default:
			if node.BoolValue == nil {
				return "0", nil, true
			}
			wantComplete = *node.BoolValue
		}
		const expr = `EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id = s.id AND COALESCE(sm.total_book_count, 0) > 0 AND s.books_count >= sm.total_book_count)`
		if wantComplete {
			return expr, nil, true
		}
		return "NOT " + expr, nil, true

	case "agerating":
		if target != "series" {
			return "0", nil, true
		}
		switch op {
		case "isnull":
			return `NOT EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id = s.id AND sm.age_rating IS NOT NULL)`, nil, true
		case "isnotnull":
			return `EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id = s.id AND sm.age_rating IS NOT NULL)`, nil, true
		case "is", "":
			n, err := strconv.Atoi(val)
			if err != nil {
				return "0", nil, true
			}
			return `EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id = s.id AND sm.age_rating = ?)`, []any{n}, true
		case "isnot":
			n, err := strconv.Atoi(val)
			if err != nil {
				return "1", nil, true
			}
			return `NOT EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id = s.id AND sm.age_rating = ?)`, []any{n}, true
		default:
			return "0", nil, true
		}

	case "readdate":
		return compileReadDateFilterLeaf(target, op, val, userID)

	case "sharinglabel":
		if target != "series" {
			if op == "isnot" || op == "isnull" {
				return "1", nil, true
			}
			return "0", nil, true
		}
		switch op {
		case "isnull":
			return `NOT EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id = s.id AND sm.sharing_labels_json <> '' AND sm.sharing_labels_json <> '[]')`, nil, true
		case "isnotnull":
			return `EXISTS (SELECT 1 FROM series_metadata sm WHERE sm.series_id = s.id AND sm.sharing_labels_json <> '' AND sm.sharing_labels_json <> '[]')`, nil, true
		case "is", "":
			if val == "" {
				return "1", nil, true
			}
			return `EXISTS (SELECT 1 FROM series_metadata sm, json_each(CASE WHEN json_valid(sm.sharing_labels_json) THEN sm.sharing_labels_json ELSE '[]' END) j WHERE sm.series_id = s.id AND sm.sharing_labels_json <> '' AND sm.sharing_labels_json <> '[]' AND j.value = ? COLLATE NOCASE)`, []any{val}, true
		case "isnot":
			if val == "" {
				return "1", nil, true
			}
			return `NOT EXISTS (SELECT 1 FROM series_metadata sm, json_each(CASE WHEN json_valid(sm.sharing_labels_json) THEN sm.sharing_labels_json ELSE '[]' END) j WHERE sm.series_id = s.id AND sm.sharing_labels_json <> '' AND sm.sharing_labels_json <> '[]' AND j.value = ? COLLATE NOCASE)`, []any{val}, true
		default:
			return "1", nil, true
		}

	case "mediaprofile":
		if target != "book" {
			return "1", nil, true
		}
		var expr string
		switch strings.ToUpper(val) {
		case "PDF":
			expr = `(lower(b.name) LIKE '%.pdf')`
		case "EPUB":
			expr = `((lower(b.name) LIKE '%.epub' OR lower(b.name) LIKE '%.kepub') AND b.epub_layout IN ('reflow','drm'))`
		case "DIVINA":
			expr = `(lower(b.name) NOT LIKE '%.pdf' AND NOT ((lower(b.name) LIKE '%.epub' OR lower(b.name) LIKE '%.kepub') AND b.epub_layout IN ('reflow','drm')))`
		case "":
			return "1", nil, true
		default:
			if op == "isnot" {
				return "1", nil, true
			}
			return "0", nil, true
		}
		if op == "isnot" {
			return "(NOT " + expr + ")", nil, true
		}
		return expr, nil, true

	case "isbn":
		if target != "book" {
			return "1", nil, true
		}
		switch op {
		case "isnull":
			return `NOT EXISTS (SELECT 1 FROM book_metadata bm WHERE bm.book_id = b.id AND bm.isbn <> '')`, nil, true
		case "isnotnull":
			return `EXISTS (SELECT 1 FROM book_metadata bm WHERE bm.book_id = b.id AND bm.isbn <> '')`, nil, true
		case "is", "":
			if val == "" {
				return "1", nil, true
			}
			return `EXISTS (SELECT 1 FROM book_metadata bm WHERE bm.book_id = b.id AND bm.isbn = ? COLLATE NOCASE)`, []any{val}, true
		case "isnot":
			if val == "" {
				return "1", nil, true
			}
			return `NOT EXISTS (SELECT 1 FROM book_metadata bm WHERE bm.book_id = b.id AND bm.isbn = ? COLLATE NOCASE)`, []any{val}, true
		default:
			return "1", nil, true
		}

	case "titlesort":
		if target != "series" {
			return "1", nil, true
		}
		sqlExpr, args := compileTitleSortFilterLeaf(op, val)
		return sqlExpr, args, true

	default:
		return "", nil, false
	}
}

func compileTitleSortFilterLeaf(op, val string) (string, []any) {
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
	const titleSortExpr = `COALESCE(NULLIF((SELECT sm.title_sort FROM series_metadata sm WHERE sm.series_id=s.id),''), s.name)`
	var expr string
	var args []any
	switch baseOp {
	case "is":
		expr = `(` + titleSortExpr + `=? COLLATE NOCASE)`
		args = []any{val}
	case "contains":
		if val == "" {
			if negate {
				return "0", nil
			}
			return "1", nil
		}
		like := "%" + escapeLike(val) + "%"
		if folded := cjk.SearchKey(val); folded != "" {
			expr = `(` + titleSortExpr + ` LIKE ? ESCAPE '\' COLLATE NOCASE OR cjk_contains(` + titleSortExpr + `, ?))`
			args = []any{like, folded}
		} else {
			expr = `(` + titleSortExpr + ` LIKE ? ESCAPE '\' COLLATE NOCASE)`
			args = []any{like}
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
		expr = `(` + titleSortExpr + ` LIKE ? ESCAPE '\' COLLATE NOCASE)`
		args = []any{like}
	default:
		return "0", nil
	}
	if negate {
		return "(NOT " + expr + ")", args
	}
	return expr, args
}

func compileReadDateFilterLeaf(target, op, val, userID string) (string, []any, bool) {
	if target != "series" && target != "book" {
		return "0", nil, true
	}
	col, ref := "series_id", "s.id"
	tsExpr := `(SELECT MAX(strftime('%Y-%m-%dT%H:%M:%fZ', COALESCE(NULLIF(p.read_date,''), p.updated_at))) FROM book_read_progress p WHERE p.user_id=? AND p.series_id=s.id)`
	if target == "book" {
		col, ref = "book_id", "b.id"
		tsExpr = `(SELECT strftime('%Y-%m-%dT%H:%M:%fZ', COALESCE(NULLIF(p.read_date,''), p.updated_at)) FROM book_read_progress p WHERE p.user_id=? AND p.book_id=b.id)`
	}
	switch op {
	case "isnull":
		return `NOT EXISTS (SELECT 1 FROM book_read_progress p WHERE p.user_id=? AND p.` + col + `=` + ref + `)`, []any{userID}, true
	case "isnotnull":
		return `EXISTS (SELECT 1 FROM book_read_progress p WHERE p.user_id=? AND p.` + col + `=` + ref + `)`, []any{userID}, true
	case "after", "before", "is", "isnot":
		norm, dateOnly, ok := normalizeReadDateSQLValue(val)
		if !ok {
			if op == "isnot" {
				return "1", nil, true
			}
			return "0", nil, true
		}
		switch op {
		case "after":
			return "(" + tsExpr + " > strftime('%Y-%m-%dT%H:%M:%fZ', ?))", []any{userID, norm}, true
		case "before":
			return "(" + tsExpr + " < strftime('%Y-%m-%dT%H:%M:%fZ', ?))", []any{userID, norm}, true
		case "is":
			if dateOnly {
				return "(substr(" + tsExpr + ", 1, 10) = ?)", []any{userID, val}, true
			}
			return "(" + tsExpr + " = strftime('%Y-%m-%dT%H:%M:%fZ', ?))", []any{userID, norm}, true
		case "isnot":
			if dateOnly {
				return "(COALESCE(substr(" + tsExpr + ", 1, 10), '') <> ?)", []any{userID, val}, true
			}
			return "(COALESCE(" + tsExpr + ", '') <> strftime('%Y-%m-%dT%H:%M:%fZ', ?))", []any{userID, norm}, true
		}
	}
	return "0", nil, true
}

func normalizeReadDateSQLValue(raw string) (normalized string, dateOnly bool, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false, false
	}
	if len(raw) == 10 {
		if parsed, err := time.Parse("2006-01-02", raw); err == nil {
			return parsed.UTC().Format("2006-01-02T15:04:05.000Z"), true, true
		}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if parsed, err := time.Parse(layout, raw); err == nil {
			return parsed.UTC().Format(time.RFC3339Nano), false, true
		}
	}
	return "", false, false
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// normalizeReleaseDate parses YYYY, YYYY-M, YYYY-M-D, YYYY/M/D, and RFC3339 date
// strings into canonical YYYY-MM-DD format. Empty or unparseable inputs return ("", false).
func normalizeReleaseDate(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if parsed, err := time.Parse(layout, s); err == nil {
			return parsed.Format("2006-01-02"), true
		}
	}
	sep := "-"
	if strings.Contains(s, "/") {
		if strings.Contains(s, "-") {
			return "", false
		}
		sep = "/"
	}
	parts := strings.Split(s, sep)
	if len(parts) < 1 || len(parts) > 3 {
		return "", false
	}
	if len(parts[0]) != 4 || !isAllASCIIDigits(parts[0]) {
		return "", false
	}
	year, err := strconv.Atoi(parts[0])
	if err != nil || year < 1 || year > 9999 {
		return "", false
	}
	month, day := 1, 1
	if len(parts) >= 2 {
		if len(parts[1]) == 0 || len(parts[1]) > 2 || !isAllASCIIDigits(parts[1]) {
			return "", false
		}
		m, err := strconv.Atoi(parts[1])
		if err != nil || m < 1 || m > 12 {
			return "", false
		}
		month = m
	}
	if len(parts) == 3 {
		if len(parts[2]) == 0 || len(parts[2]) > 2 || !isAllASCIIDigits(parts[2]) {
			return "", false
		}
		d, err := strconv.Atoi(parts[2])
		if err != nil || d < 1 || d > 31 {
			return "", false
		}
		day = d
	}
	dt := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	if dt.Year() != year || int(dt.Month()) != month || dt.Day() != day {
		return "", false
	}
	return dt.Format("2006-01-02"), true
}
