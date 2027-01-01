// Komga v1/v2 referential metadata scope resolution, SQL search pushdown,
// json_each single-parameter ID filters, and personal hidden-library parity.
// INVARIANT(§1.3, §2.8, §5.14)

package httpserver

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/xJogger/fake-komga-115/internal/database"
)

const (
	scopeCol uint8 = 1 << iota
	scopeSeries
	scopeRL
	scopePaged
	scopeSearch
	parityRefLimit = 5000
)

type paritySQLSpec struct {
	smJoined        bool
	selectFrom, add string
	searchCol       string
	fast            func(*database.Store, context.Context, []string) ([]string, error)
}

var (
	specGenres        = paritySQLSpec{false, `SELECT DISTINCT sg.genre FROM series_genres sg JOIN series s ON s.id=sg.series_id`, ` AND sg.genre<>''`, `sg.genre`, (*database.Store).Genres}
	specPublishers    = paritySQLSpec{true, `SELECT DISTINCT sm.publisher FROM series_metadata sm JOIN series s ON s.id=sm.series_id`, ` AND sm.publisher<>''`, `sm.publisher`, (*database.Store).Publishers}
	specLanguages     = paritySQLSpec{true, `SELECT DISTINCT trim(sm.language) FROM series s JOIN series_metadata sm ON sm.series_id=s.id`, ` AND trim(sm.language)<>''`, `trim(sm.language)`, nil}
	specSharingLabels = paritySQLSpec{true, `SELECT DISTINCT trim(j.value) FROM series s JOIN series_metadata sm ON sm.series_id=s.id, json_each(CASE WHEN json_valid(sm.sharing_labels_json) THEN sm.sharing_labels_json ELSE '[]' END) j`, ` AND sm.sharing_labels_json<>'' AND sm.sharing_labels_json<>'[]' AND trim(j.value)<>''`, `trim(j.value)`, nil}
	specAuthorRoles   = paritySQLSpec{false, `SELECT DISTINCT trim(sa.role) FROM series_authors sa JOIN series s ON s.id=sa.series_id`, ` AND trim(sa.role)<>''`, ``, nil}
	specAgeRatings    = paritySQLSpec{true, `SELECT DISTINCT CAST(sm.age_rating AS TEXT) FROM series_metadata sm JOIN series s ON s.id=sm.series_id`, ` AND sm.age_rating IS NOT NULL`, ``, (*database.Store).AgeRatings}
)

var sqliteLikeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func parityLikePattern(search string) string {
	return "%" + sqliteLikeEscaper.Replace(strings.TrimSpace(search)) + "%"
}

func marshalJSONStringSlice(vals []string) string {
	raw, _ := json.Marshal(vals)
	return string(raw)
}

func appendAnyStrings(dst []any, vals []string) []any {
	for _, v := range vals {
		dst = append(dst, v)
	}
	return dst
}

type parityRefScope struct {
	libIDs, collectionIDs, seriesIDs, readListIDs []string
	search, rawSearch, role, userID               string
	showNSFW, explicitLibs, empty                 bool
}

func (s *Server) resolveParityScope(ctx context.Context, r *http.Request, flags uint8) (parityRefScope, error) {
	var ids [4][]string
	for i, fn := range [4]func(context.Context, []string) ([]string, error){s.resolveOptionalLibraryIDs, s.store.ResolveCollectionIDs, s.store.ResolveSeriesIDs, s.store.ResolveReadListIDs} {
		if raw, rf := listQuery(r, [4]string{"library_id", "collection_id", "series_id", "readlist_id"}[i]), [4]uint8{0, scopeCol, scopeSeries, scopeRL}[i]; (rf == 0 || flags&rf != 0) && len(raw) > 0 {
			res, err := fn(ctx, raw)
			if err != nil {
				return parityRefScope{}, err
			}
			ids[i] = res
		}
	}
	scope, err := s.buildParityScope(ctx, ids[0], ids[1], ids[2], ids[3])
	scope.rawSearch, scope.role = strings.TrimSpace(r.URL.Query().Get("search")), strings.TrimSpace(r.URL.Query().Get("role"))
	if flags&scopeSearch != 0 {
		scope.search = scope.rawSearch
	}
	return scope, err
}

func (s *Server) buildParityScope(ctx context.Context, libs, cols, series, rls []string) (parityRefScope, error) {
	var (
		visibleLibs []database.Library
		err         error
	)
	if len(libs) > 0 {
		visibleLibs, err = s.store.AuthorizedVisibleLibrariesBasic(ctx)
	} else {
		visibleLibs, err = s.store.LibrariesBasic(ctx, true)
	}
	if err != nil || len(visibleLibs) == 0 {
		return parityRefScope{empty: true}, err
	}
	vis, selected := make(map[string]struct{}, len(visibleLibs)), make([]string, len(visibleLibs))
	for i, lib := range visibleLibs {
		vis[lib.ID], selected[i] = struct{}{}, lib.ID
	}
	if len(libs) > 0 {
		selected = slices.DeleteFunc(append([]string(nil), libs...), func(id string) bool { _, ok := vis[id]; return !ok })
	}
	return parityRefScope{
		libIDs:        selected,
		collectionIDs: cols,
		seriesIDs:     series,
		readListIDs:   rls,
		showNSFW:      s.store.ShowNSFW(ctx),
		userID:        database.UserIDFromContext(ctx),
		explicitLibs:  len(libs) > 0,
		empty:         len(selected) == 0,
	}, nil
}

func buildSeriesScopeWhere(scope parityRefScope, smJoined bool) (string, []any) {
	clauses := []string{`s.library_id IN ` + database.Placeholders(len(scope.libIDs))}
	args := appendAnyStrings(make([]any, 0, len(scope.libIDs)+6), scope.libIDs)
	if !scope.showNSFW && smJoined {
		clauses = append(clauses, `coalesce(sm.is_nsfw, 0)=0`)
	} else if !scope.showNSFW {
		clauses = append(clauses, `NOT EXISTS (SELECT 1 FROM series_metadata _nsfw WHERE _nsfw.series_id=s.id AND _nsfw.is_nsfw=1)`)
	}
	if len(scope.collectionIDs) > 0 {
		clauses = append(clauses, `s.id IN (SELECT _cs.series_id FROM collection_series _cs JOIN collections _c ON _c.id=_cs.collection_id WHERE _c.user_id=? AND _cs.collection_id IN (SELECT value FROM json_each(?)))`)
		args = append(args, scope.userID, marshalJSONStringSlice(scope.collectionIDs))
	}
	if len(scope.seriesIDs) > 0 {
		clauses = append(clauses, `s.id IN (SELECT value FROM json_each(?))`)
		args = append(args, marshalJSONStringSlice(scope.seriesIDs))
	}
	if len(scope.readListIDs) > 0 {
		clauses = append(clauses, `s.id IN (SELECT _b.series_id FROM readlist_books _rb JOIN readlists _rl ON _rl.id=_rb.readlist_id JOIN books _b ON _b.id=_rb.book_id WHERE _rl.user_id=? AND _rb.readlist_id IN (SELECT value FROM json_each(?)))`)
		args = append(args, scope.userID, marshalJSONStringSlice(scope.readListIDs))
	}
	return strings.Join(clauses, " AND "), args
}

func (s *Server) queryScopedSeriesStrings(ctx context.Context, scope parityRefScope, smJoined bool, selectFrom, extraWhere, orderBy string, limit int, extraArgs ...any) ([]string, error) {
	where, args := buildSeriesScopeWhere(scope, smJoined)
	q, args := selectFrom+` WHERE `+where+extraWhere+` `+orderBy, append(args, extraArgs...)
	if limit > 0 {
		q, args = q+` LIMIT ?`, append(args, limit)
	}
	rows, err := s.store.DB().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var v string
		if err = rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}

func dedupSortStrings(items []string, search string) []string {
	needle, out, seen := strings.ToLower(strings.TrimSpace(search)), make([]string, 0, len(items)), make(map[string]struct{}, len(items))
	for _, raw := range items {
		v := strings.TrimSpace(raw)
		if v == "" || (needle != "" && !strings.Contains(strings.ToLower(v), needle)) {
			continue
		}
		key := asciiLower(v)
		if _, dup := seen[key]; !dup {
			seen[key], out = struct{}{}, append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		if c := strings.Compare(asciiLower(a), asciiLower(b)); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	return out
}

func paginateSlice[T any](items []T, r *http.Request) pageResponse[T] {
	page, size := max(0, intQuery(r, "page", 0)), database.ClampSeriesPageSize(intQuery(r, "size", 20))
	if isUnpagedQuery(r) {
		return makePage(items, 0, len(items), int64(len(items)), true)
	}
	start := min(min(page, math.MaxInt/size)*size, len(items))
	return makePage(items[start:min(start+size, len(items))], page, size, int64(len(items)), false)
}

func (s *Server) fetchScopedStrings(w http.ResponseWriter, r *http.Request, flags uint8, fetch func(context.Context, parityRefScope) ([]string, error)) ([]string, bool) {
	scope, err := s.resolveParityScope(r.Context(), r, flags)
	if err != nil {
		s.writeDBError(w, r, err)
		return nil, false
	}
	if scope.empty {
		return []string{}, true
	}
	raw, err := fetch(r.Context(), scope)
	if err != nil {
		s.writeDBError(w, r, err)
		return nil, false
	}
	return dedupSortStrings(raw, scope.search), true
}

func (s *Server) parityStringsHandler(flags uint8, fetch func(context.Context, parityRefScope) ([]string, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if items, ok := s.fetchScopedStrings(w, r, flags, fetch); ok {
			if flags&scopePaged != 0 {
				writeJSON(w, http.StatusOK, paginateSlice(items, r))
			} else {
				writeJSON(w, http.StatusOK, items)
			}
		}
	}
}

func (s *Server) seriesSQLFetcher(spec paritySQLSpec) func(context.Context, parityRefScope) ([]string, error) {
	return func(ctx context.Context, scope parityRefScope) ([]string, error) {
		if spec.fast != nil && !scope.explicitLibs && scope.search == "" &&
			len(scope.collectionIDs)+len(scope.seriesIDs)+len(scope.readListIDs) == 0 {
			return spec.fast(s.store, ctx, scope.libIDs)
		}
		extraWhere, extraArgs := spec.add, []any(nil)
		if scope.search != "" && spec.searchCol != "" {
			extraWhere += ` AND ` + spec.searchCol + ` LIKE ? ESCAPE '\'`
			extraArgs = []any{parityLikePattern(scope.search)}
		}
		return s.queryScopedSeriesStrings(ctx, scope, spec.smJoined, spec.selectFrom, extraWhere, `ORDER BY 1 COLLATE NOCASE ASC`, parityRefLimit, extraArgs...)
	}
}

func (s *Server) querySeriesReleaseYears(ctx context.Context, scope parityRefScope) ([]string, error) {
	const d = `coalesce(norm_release_date(sbm.release_date), norm_release_date(sm.release_date))`
	raw, err := s.queryScopedSeriesStrings(ctx, scope, true, `SELECT DISTINCT substr(`+d+`, 1, 4) FROM series s LEFT JOIN series_books_metadata sbm ON sbm.series_id=s.id LEFT JOIN series_metadata sm ON sm.series_id=s.id`, ` AND `+d+` IS NOT NULL`, `ORDER BY 1 ASC`, 0)
	return slices.DeleteFunc(raw, func(y string) bool { return len(y) != 4 }), err
}

func (s *Server) komgaTagsV2(w http.ResponseWriter, r *http.Request) {
	inc := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("include")))
	if inc != "" && inc != "SERIES" && inc != "BOOK" && inc != "BOTH" {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "include must be SERIES, BOOK, or BOTH.")
		return
	}
	s.parityStringsHandler(scopeCol|scopeSeries|scopeRL|scopePaged|scopeSearch, func(ctx context.Context, sc parityRefScope) ([]string, error) { return s.queryTagsV2(ctx, sc, inc) })(w, r)
}

func (s *Server) queryTagsV2(ctx context.Context, scope parityRefScope, inc string) ([]string, error) {
	if !scope.explicitLibs && scope.search == "" && inc != "SERIES" &&
		len(scope.collectionIDs)+len(scope.seriesIDs)+len(scope.readListIDs) == 0 {
		if inc == "BOOK" {
			return s.store.BookTags(ctx, scope.libIDs, "", "")
		}
		return s.store.Tags(ctx, scope.libIDs)
	}
	var all []string
	if inc != "BOOK" {
		st, err := s.queryScopedTagColumn(ctx, scope, `SELECT DISTINCT st.tag FROM series_tags st JOIN series s ON s.id=st.series_id`, `st.tag`)
		if err != nil {
			return nil, err
		}
		all = append(all, st...)
	}
	if inc == "SERIES" {
		return all, nil
	}
	bt, err := s.queryScopedBookTagsV2(ctx, scope)
	return append(all, bt...), err
}

func (s *Server) queryScopedTagColumn(ctx context.Context, scope parityRefScope, selectFrom, col string) ([]string, error) {
	extraWhere, extraArgs := ` AND `+col+`<>''`, []any(nil)
	if scope.search != "" {
		extraWhere += ` AND ` + col + ` LIKE ? ESCAPE '\'`
		extraArgs = []any{parityLikePattern(scope.search)}
	}
	return s.queryScopedSeriesStrings(ctx, scope, false, selectFrom, extraWhere, `ORDER BY 1 COLLATE NOCASE ASC`, parityRefLimit, extraArgs...)
}

func (s *Server) queryScopedBookTagsV2(ctx context.Context, scope parityRefScope) ([]string, error) {
	if len(scope.readListIDs) == 0 {
		return s.queryScopedTagColumn(ctx, scope, `SELECT DISTINCT sbt.tag FROM series_book_tags sbt JOIN series s ON s.id=sbt.series_id`, `sbt.tag`)
	}
	extraWhere := ` AND rl.user_id=? AND rb.readlist_id IN (SELECT value FROM json_each(?)) AND bm.tags_json<>'' AND bm.tags_json<>'[]' AND trim(j.value)<>''`
	extraArgs := []any{scope.userID, marshalJSONStringSlice(scope.readListIDs)}
	if scope.search != "" {
		extraWhere += ` AND trim(j.value) LIKE ? ESCAPE '\'`
		extraArgs = append(extraArgs, parityLikePattern(scope.search))
	}
	return s.queryScopedSeriesStrings(ctx, scope, false, `SELECT DISTINCT trim(j.value) FROM readlist_books rb JOIN readlists rl ON rl.id=rb.readlist_id JOIN books b ON b.id=rb.book_id JOIN series s ON s.id=b.series_id JOIN book_metadata bm ON bm.book_id=b.id, json_each(CASE WHEN json_valid(bm.tags_json) THEN bm.tags_json ELSE '[]' END) j`, extraWhere, `ORDER BY 1 COLLATE NOCASE ASC`, parityRefLimit, extraArgs...)
}

func (s *Server) komgaAgeRatingsV2(w http.ResponseWriter, r *http.Request) {
	if raw, ok := s.fetchScopedStrings(w, r, scopeCol|scopePaged, s.seriesSQLFetcher(specAgeRatings)); ok {
		out := make([]int, 0, len(raw))
		for _, item := range raw {
			if n, err := strconv.Atoi(item); err == nil {
				out = append(out, n)
			}
		}
		slices.Sort(out)
		writeJSON(w, http.StatusOK, paginateSlice(out, r))
	}
}

func (s *Server) queryAuthorNamesV2(ctx context.Context, scope parityRefScope) ([]string, error) {
	if len(scope.seriesIDs) > 0 || scope.explicitLibs {
		extraWhere, extraArgs := ` AND sa.name<>''`, []any(nil)
		if scope.role != "" {
			extraWhere += ` AND sa.role=? COLLATE NOCASE`
			extraArgs = append(extraArgs, strings.ToLower(scope.role))
		}
		if scope.rawSearch != "" {
			extraWhere += ` AND (CASE WHEN cjk_key(?)<>'' THEN cjk_contains(sa.name, cjk_key(?)) ELSE sa.name LIKE ? ESCAPE '\' END)`
			extraArgs = append(extraArgs, scope.rawSearch, scope.rawSearch, parityLikePattern(scope.rawSearch))
		}
		raw, err := s.queryScopedSeriesStrings(ctx, scope, false, `SELECT DISTINCT sa.name FROM series_authors sa JOIN series s ON s.id=sa.series_id`, extraWhere, `ORDER BY 1 COLLATE NOCASE ASC`, parityRefLimit, extraArgs...)
		if err != nil {
			return nil, err
		}
		return dedupSortStrings(raw, ""), nil
	}
	authors, _, err := s.store.AuthorsPage(ctx, database.AuthorQuery{LibraryIDs: scope.libIDs, CollectionIDs: scope.collectionIDs, ReadListIDs: scope.readListIDs, Search: scope.rawSearch, Role: scope.role, Unpaged: true})
	names := make([]string, len(authors))
	for i, a := range authors {
		names[i] = a.Name
	}
	return names, err
}
