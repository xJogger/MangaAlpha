package httpserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/database"
)

const (
	scopeCol uint8 = 1 << iota
	scopeSeries
	scopeRL
	scopePaged
	scopeSearch
	parityRefLimit      = 5000
	parityAlphaPageSize = 500
)

type paritySQLSpec struct {
	smJoined        bool
	selectFrom, add string
	fast            func(*database.Store, context.Context, []string) ([]string, error)
}

var (
	specGenres        = paritySQLSpec{false, `SELECT DISTINCT sg.genre FROM series_genres sg JOIN series s ON s.id=sg.series_id`, ` AND sg.genre<>''`, (*database.Store).Genres}
	specPublishers    = paritySQLSpec{true, `SELECT DISTINCT sm.publisher FROM series_metadata sm JOIN series s ON s.id=sm.series_id`, ` AND sm.publisher<>''`, (*database.Store).Publishers}
	specLanguages     = paritySQLSpec{true, `SELECT DISTINCT trim(sm.language) FROM series s JOIN series_metadata sm ON sm.series_id=s.id`, ` AND trim(sm.language)<>''`, nil}
	specSharingLabels = paritySQLSpec{true, `SELECT DISTINCT trim(j.value) FROM series s JOIN series_metadata sm ON sm.series_id=s.id, json_each(CASE WHEN json_valid(sm.sharing_labels_json) THEN sm.sharing_labels_json ELSE '[]' END) j`, ` AND sm.sharing_labels_json<>'' AND sm.sharing_labels_json<>'[]' AND trim(j.value)<>''`, nil}
	specAuthorRoles   = paritySQLSpec{false, `SELECT DISTINCT trim(sa.role) FROM series_authors sa JOIN series s ON s.id=sa.series_id`, ` AND trim(sa.role)<>''`, nil}
	specAgeRatings    = paritySQLSpec{true, `SELECT DISTINCT CAST(sm.age_rating AS TEXT) FROM series_metadata sm JOIN series s ON s.id=sm.series_id`, ` AND sm.age_rating IS NOT NULL`, (*database.Store).AgeRatings}
)

// komgaV1ParityRoutes mounts Komga v1 parity endpoints under /api/v1.
func (s *Server) komgaV1ParityRoutes(r chi.Router) {
	r.With(s.withCatalogRevisionHeader).Get("/series/latest", s.komgaSeriesUpdated)
	r.With(s.withCatalogRevisionHeader).Get("/series/alphabetical-groups", s.komgaSeriesAlphaGroups)
	r.With(s.withCatalogRevisionHeader).Post("/series/list/alphabetical-groups", s.komgaSeriesAlphaGroups)
	r.Get("/series/release-dates", s.parityStringsHandler(scopeCol, s.querySeriesReleaseYears))
	r.Get("/readlists/{id}/read-progress/tachiyomi", s.getReadListProgressTachiyomi)
	r.Put("/readlists/{id}/read-progress/tachiyomi", s.putReadListProgressTachiyomi)
	r.Get("/books/{bookID}/progression", s.getKomgaBookProgression)
	r.Put("/books/{bookID}/progression", s.putKomgaBookProgression)
	r.Get("/authors/roles", s.parityStringsHandler(scopeCol|scopeSeries|scopeRL, s.seriesSQLFetcher(specAuthorRoles)))
	r.Get("/languages", s.parityStringsHandler(scopeCol, s.seriesSQLFetcher(specLanguages)))
	r.Get("/sharing-labels", s.parityStringsHandler(scopeCol, s.seriesSQLFetcher(specSharingLabels)))
}

// komgaV2Routes mounts Komga v2 user, progress, and referential metadata routes under /api/v2.
func (s *Server) komgaV2Routes(r chi.Router) {
	colSearch, allPaged := scopeCol|scopePaged|scopeSearch, scopeCol|scopeSeries|scopeRL|scopePaged
	r.Get("/users/me", s.komgaMe)
	r.Patch("/users/me/password", s.komgaPatchMyPassword)
	r.Get("/users/me/api-keys", s.komgaListMyAPIKeys)
	r.Post("/users/me/api-keys", s.komgaCreateMyAPIKey)
	r.Delete("/users/me/api-keys/{keyID}", s.komgaDeleteMyAPIKey)
	r.Get("/series/{seriesID}/read-progress/tachiyomi", s.getSeriesProgress)
	r.Put("/series/{seriesID}/read-progress/tachiyomi", s.putSeriesProgress)
	r.Get("/series/release-years", s.parityStringsHandler(scopeCol|scopePaged, s.querySeriesReleaseYears))
	r.Get("/genres", s.parityStringsHandler(colSearch, s.seriesSQLFetcher(specGenres)))
	r.Get("/tags", s.komgaTagsV2)
	r.Get("/publishers", s.parityStringsHandler(colSearch, s.seriesSQLFetcher(specPublishers)))
	r.Get("/languages", s.parityStringsHandler(colSearch, s.seriesSQLFetcher(specLanguages)))
	r.Get("/age-ratings", s.komgaAgeRatingsV2)
	r.Get("/sharing-labels", s.parityStringsHandler(colSearch, s.seriesSQLFetcher(specSharingLabels)))
	r.Get("/authors", s.komgaAuthorsV2)
	r.Get("/authors/names", s.parityStringsHandler(allPaged, s.queryAuthorNamesV2))
	r.Get("/authors/roles", s.parityStringsHandler(allPaged, s.seriesSQLFetcher(specAuthorRoles)))
}

func (s *Server) writeNotFoundOrDB(w http.ResponseWriter, r *http.Request, err error, msg string) {
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", msg)
		return
	}
	s.writeDBError(w, r, err)
}

func appendAnyStrings(dst []any, vals []string) []any {
	for _, v := range vals {
		dst = append(dst, v)
	}
	return dst
}

type komgaGroupCountDTO struct {
	Group string `json:"group"`
	Count int    `json:"count"`
}

func appendLegacyAlphaExtraFilters(r *http.Request, f *komgaSearchFilters) {
	if f.Empty {
		return
	}
	var extra []database.FilterNode
	if years := listQuery(r, "release_year"); len(years) > 0 {
		var nodes []database.FilterNode
		for _, raw := range years {
			if y, err := strconv.Atoi(raw); err == nil && y >= 1000 && y <= 9998 {
				nodes = append(nodes, database.FilterNode{AllOf: []database.FilterNode{{Field: "releasedate", Op: "after", Value: fmt.Sprintf("%04d-12-31", y-1)}, {Field: "releasedate", Op: "before", Value: fmt.Sprintf("%04d-01-01", y+1)}}})
			}
		}
		if len(nodes) == 0 {
			f.Empty = true
			return
		}
		extra = append(extra, database.FilterNode{AnyOf: nodes})
	}
	if labels := listQuery(r, "sharing_label"); len(labels) > 0 {
		nodes := make([]database.FilterNode, len(labels))
		for i, lbl := range labels {
			nodes[i] = database.FilterNode{Field: "sharinglabel", Op: "is", Value: lbl}
		}
		extra = append(extra, database.FilterNode{AnyOf: nodes})
	}
	if len(extra) > 0 {
		if f.Filter != nil {
			extra = append([]database.FilterNode{*f.Filter}, extra...)
		}
		f.Filter = &database.FilterNode{AllOf: extra}
	}
}

func (s *Server) komgaSeriesAlphaGroups(w http.ResponseWriter, r *http.Request) {
	f, ok := komgaSearchFilters{}, true
	if r.Method == http.MethodPost {
		f, ok = s.readKomgaSearchRequest(w, r, "series")
	} else {
		f = legacyKomgaFilters(r, "series")
		appendLegacyAlphaExtraFilters(r, &f)
		if err := s.resolveKomgaSearchFilters(r.Context(), &f); err != nil {
			s.writeDBError(w, r, err)
			return
		}
	}
	if !ok {
		return
	}
	if f.Empty {
		writeJSON(w, http.StatusOK, []komgaGroupCountDTO{})
		return
	}
	counts, err := s.computeAlphabeticalGroups(r.Context(), f, f.Search == "" && f.Filter == nil && f.OneShot == nil && len(f.ReadStatuses)+len(f.Statuses)+len(f.Genres)+len(f.Tags)+len(f.Publishers)+len(f.Authors)+len(f.Languages) == 0)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	out := make([]komgaGroupCountDTO, 0, len(counts))
	for _, ch := range "#abcdefghijklmnopqrstuvwxyz" {
		if cnt := counts[string(ch)]; cnt > 0 {
			out = append(out, komgaGroupCountDTO{Group: string(ch), Count: cnt})
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) computeAlphabeticalGroups(ctx context.Context, f komgaSearchFilters, fast bool) (map[string]int, error) {
	counts := make(map[string]int, 27)
	if fast {
		scope, err := s.buildParityScope(ctx, f.LibraryIDs, f.CollectionIDs, nil, nil)
		if err != nil || scope.empty {
			return counts, err
		}
		const ch = `lower(substr(trim(coalesce(nullif(trim(sm.title_sort),''), nullif(trim(sm.title),''), s.name)), 1, 1))`
		grp := `CASE WHEN ` + ch + ` BETWEEN 'a' AND 'z' THEN ` + ch + ` ELSE '#' END`
		rows, err := s.queryScopedSeriesStrings(ctx, scope, true, `SELECT (`+grp+`)||':'||count(*) FROM series s LEFT JOIN series_metadata sm ON sm.series_id=s.id`, "", `GROUP BY `+grp, 0)
		for _, pair := range rows {
			if k, v, ok := strings.Cut(pair, ":"); ok {
				n, _ := strconv.Atoi(v)
				counts[k] += n
			}
		}
		return counts, err
	}
	for page := 0; ; page++ {
		items, total, err := s.store.SeriesPage(ctx, database.SeriesQuery{Search: f.Search, LibraryIDs: f.LibraryIDs, CollectionIDs: f.CollectionIDs, ReadStatus: f.ReadStatuses, Statuses: f.Statuses, Genres: f.Genres, Tags: f.Tags, Publishers: f.Publishers, Authors: f.Authors, Languages: f.Languages, OneShot: f.OneShot, Filter: f.Filter, Page: page, Size: parityAlphaPageSize})
		if err != nil || len(items) == 0 {
			return counts, err
		}
		metaMap, err := s.store.SeriesMetadatas(ctx, items)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			m := metaMap[item.ID]
			counts[alphabeticalGroupKey(m.TitleSort, m.Title, item.Name)]++
		}
		if len(items) < parityAlphaPageSize || int64((page+1)*parityAlphaPageSize) >= total {
			return counts, nil
		}
	}
}

func alphabeticalGroupKey(cands ...string) string {
	for _, cand := range cands {
		if s := strings.TrimSpace(cand); s != "" {
			if b := s[0] | 0x20; b >= 'a' && b <= 'z' {
				return string(b)
			}
			return "#"
		}
	}
	return "#"
}

type parityRefScope struct {
	libIDs, collectionIDs, seriesIDs, readListIDs []string
	search, rawSearch, role, userID               string
	showNSFW, empty                               bool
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
	visibleLibs, err := s.store.LibrariesBasic(ctx, true)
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
	return parityRefScope{libIDs: selected, collectionIDs: cols, seriesIDs: series, readListIDs: rls, showNSFW: s.store.ShowNSFW(ctx), userID: database.UserIDFromContext(ctx), empty: len(selected) == 0}, nil
}

func buildSeriesScopeWhere(scope parityRefScope, smJoined bool) (string, []any) {
	clauses, args := []string{`s.library_id IN ` + database.Placeholders(len(scope.libIDs))}, appendAnyStrings(make([]any, 0, len(scope.libIDs)+8), scope.libIDs)
	if !scope.showNSFW && smJoined {
		clauses = append(clauses, `coalesce(sm.is_nsfw, 0)=0`)
	} else if !scope.showNSFW {
		clauses = append(clauses, `NOT EXISTS (SELECT 1 FROM series_metadata _nsfw WHERE _nsfw.series_id=s.id AND _nsfw.is_nsfw=1)`)
	}
	if len(scope.collectionIDs) > 0 {
		clauses, args = append(clauses, `s.id IN (SELECT _cs.series_id FROM collection_series _cs JOIN collections _c ON _c.id=_cs.collection_id WHERE _c.user_id=? AND _cs.collection_id IN `+database.Placeholders(len(scope.collectionIDs))+`)`), appendAnyStrings(append(args, scope.userID), scope.collectionIDs)
	}
	if len(scope.seriesIDs) > 0 {
		clauses, args = append(clauses, `s.id IN `+database.Placeholders(len(scope.seriesIDs))), appendAnyStrings(args, scope.seriesIDs)
	}
	if len(scope.readListIDs) > 0 {
		clauses, args = append(clauses, `s.id IN (SELECT _b.series_id FROM readlist_books _rb JOIN readlists _rl ON _rl.id=_rb.readlist_id JOIN books _b ON _b.id=_rb.book_id WHERE _rl.user_id=? AND _rb.readlist_id IN `+database.Placeholders(len(scope.readListIDs))+`)`), appendAnyStrings(append(args, scope.userID), scope.readListIDs)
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
		if spec.fast != nil && len(scope.collectionIDs)+len(scope.seriesIDs)+len(scope.readListIDs) == 0 {
			return spec.fast(s.store, ctx, scope.libIDs)
		}
		return s.queryScopedSeriesStrings(ctx, scope, spec.smJoined, spec.selectFrom, spec.add, `ORDER BY 1 COLLATE NOCASE ASC`, parityRefLimit)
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
	if len(scope.collectionIDs)+len(scope.seriesIDs)+len(scope.readListIDs) == 0 && inc != "SERIES" {
		if inc == "BOOK" {
			return s.store.BookTags(ctx, scope.libIDs, "", "")
		}
		return s.store.Tags(ctx, scope.libIDs)
	}
	var all []string
	if inc != "BOOK" {
		st, err := s.queryScopedSeriesStrings(ctx, scope, false, `SELECT DISTINCT st.tag FROM series_tags st JOIN series s ON s.id=st.series_id`, ` AND st.tag<>''`, `ORDER BY 1 COLLATE NOCASE ASC`, parityRefLimit)
		if err != nil {
			return nil, err
		}
		all = append(all, st...)
	}
	if inc == "SERIES" {
		return all, nil
	}
	if len(scope.readListIDs) == 0 {
		bt, err := s.queryScopedSeriesStrings(ctx, scope, false, `SELECT DISTINCT sbt.tag FROM series_book_tags sbt JOIN series s ON s.id=sbt.series_id`, ` AND sbt.tag<>''`, `ORDER BY 1 COLLATE NOCASE ASC`, parityRefLimit)
		return append(all, bt...), err
	}
	bt, err := s.queryScopedSeriesStrings(ctx, scope, false, `SELECT DISTINCT trim(j.value) FROM readlist_books rb JOIN readlists rl ON rl.id=rb.readlist_id JOIN books b ON b.id=rb.book_id JOIN series s ON s.id=b.series_id JOIN book_metadata bm ON bm.book_id=b.id, json_each(CASE WHEN json_valid(bm.tags_json) THEN bm.tags_json ELSE '[]' END) j`, ` AND rl.user_id=? AND rb.readlist_id IN `+database.Placeholders(len(scope.readListIDs))+` AND bm.tags_json<>'' AND bm.tags_json<>'[]' AND trim(j.value)<>''`, `ORDER BY 1 COLLATE NOCASE ASC`, parityRefLimit, appendAnyStrings([]any{scope.userID}, scope.readListIDs)...)
	return append(all, bt...), err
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
	if len(scope.seriesIDs) > 0 {
		roleClause, extra := "", []any(nil)
		if scope.role != "" {
			roleClause, extra = ` AND sa.role=? COLLATE NOCASE`, []any{strings.ToLower(scope.role)}
		}
		raw, err := s.queryScopedSeriesStrings(ctx, scope, false, `SELECT DISTINCT sa.name FROM series_authors sa JOIN series s ON s.id=sa.series_id`, ` AND sa.name<>''`+roleClause, `ORDER BY 1 COLLATE NOCASE ASC`, parityRefLimit, extra...)
		return dedupSortStrings(raw, scope.rawSearch), err
	}
	authors, _, err := s.store.AuthorsPage(ctx, database.AuthorQuery{LibraryIDs: scope.libIDs, CollectionIDs: scope.collectionIDs, ReadListIDs: scope.readListIDs, Search: scope.rawSearch, Role: scope.role, Unpaged: true})
	names := make([]string, len(authors))
	for i, a := range authors {
		names[i] = a.Name
	}
	return names, err
}

func (s *Server) loadReadListProgressState(ctx context.Context, rawID string) ([]database.Book, map[string]database.BookReadProgress, error) {
	rl, err := s.store.ReadListByID(ctx, rawID)
	if err != nil {
		return nil, nil, err
	}
	books, _, err := s.store.ReadListBooksPage(ctx, rl.ID, database.BookQuery{Unpaged: true})
	if err != nil {
		return nil, nil, err
	}
	ids := make([]string, len(books))
	for i, b := range books {
		ids[i] = b.ID
	}
	progMap, err := s.store.BookReadProgresses(ctx, ids)
	return books, progMap, err
}

func (s *Server) getReadListProgressTachiyomi(w http.ResponseWriter, r *http.Request) {
	books, progMap, err := s.loadReadListProgressState(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.writeNotFoundOrDB(w, r, err, "ReadList not found.")
		return
	}
	read, inProg, lastCont, cont := 0, 0, 0, true
	for i, b := range books {
		if p, has := progMap[b.ID]; has && p.Completed {
			read++
			if cont {
				lastCont = i + 1
			}
		} else {
			if has {
				inProg++
			}
			cont = false
		}
	}
	writeJSON(w, http.StatusOK, map[string]int{"booksCount": len(books), "booksReadCount": read, "booksUnreadCount": len(books) - read - inProg, "booksInProgressCount": inProg, "lastReadContinuousIndex": lastCont})
}

func (s *Server) putReadListProgressTachiyomi(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	books, progMap, err := s.loadReadListProgressState(ctx, chi.URLParam(r, "id"))
	if err != nil {
		s.writeNotFoundOrDB(w, r, err, "ReadList not found.")
		return
	}
	var req struct {
		LastBookRead *int `json:"lastBookRead"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.LastBookRead == nil || *req.LastBookRead < 0 || *req.LastBookRead > len(books) {
		writeError(w, http.StatusBadRequest, "INVALID_PROGRESS", "lastBookRead must be between 0 and booksCount.")
		return
	}
	userID, doneSeries, anyNew := database.UserIDFromContext(ctx), make(map[string]struct{}), false
	for i, b := range books {
		if sErr := s.syncReadListBookProgress(ctx, userID, b, progMap, i < *req.LastBookRead, doneSeries, &anyNew); sErr != nil {
			s.writeDBError(w, r, sErr)
			return
		}
	}
	for sid := range doneSeries {
		s.notifyBangumiTracker(ctx, sid)
	}
	if s.kobo != nil && anyNew {
		s.triggerKoboAutoPreconvertForUser(userID)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) syncReadListBookProgress(ctx context.Context, userID string, b database.Book, progMap map[string]database.BookReadProgress, markRead bool, doneSeries map[string]struct{}, anyNew *bool) error {
	p, has := progMap[b.ID]
	if (markRead && has && p.Completed) || (!markRead && !has) {
		return nil
	}
	if !markRead {
		err := s.store.DeleteBookReadProgress(ctx, b.ID)
		if err == nil {
			s.sse.PublishForUser(userID, "ReadProgressDeleted", map[string]any{"bookId": b.PublicID(), "userId": userID})
		}
		return err
	}
	res, err := s.store.UpdateBookReadProgressWithResult(ctx, b, boolPtr(true), nil)
	if err == nil {
		s.sse.PublishForUser(userID, "ReadProgressChanged", map[string]any{"bookId": b.PublicID(), "userId": userID})
		if res.Completed {
			doneSeries[b.SeriesID] = struct{}{}
		}
		*anyNew = *anyNew || res.NewlyCompleted
	}
	return err
}

type r2LocationPayload struct {
	Position         *int     `json:"position,omitempty"`
	Progression      *float64 `json:"progression,omitempty"`
	TotalProgression *float64 `json:"totalProgression,omitempty"`
}

type r2ProgressionPayload struct {
	Modified string `json:"modified"`
	Locator  *struct {
		Href      string             `json:"href"`
		Locations *r2LocationPayload `json:"locations,omitempty"`
	} `json:"locator"`
}

func (s *Server) getKomgaBookProgression(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	book, err := s.store.BookByID(ctx, chi.URLParam(r, "bookID"))
	if err != nil {
		s.writeNotFoundOrDB(w, r, err, "Book not found.")
		return
	}
	progress, has, err := s.store.BookReadProgress(ctx, book.ID)
	if err != nil || !has {
		if err != nil {
			s.writeDBError(w, r, err)
		} else {
			w.WriteHeader(http.StatusNoContent)
		}
		return
	}
	title := book.Name
	if meta, ok, mErr := s.store.BookMetadataByID(ctx, book.ID); mErr == nil && ok && meta.HasTitle() {
		title = meta.Title
	}
	resp := buildR2ProgressionResponse(book, title, progress)
	if acc := r.Header.Get("Accept"); strings.Contains(acc, "application/vnd.readium.progression+json") && !strings.Contains(acc, "application/json") {
		w.Header().Set("Content-Type", "application/vnd.readium.progression+json")
		_ = json.NewEncoder(w).Encode(resp)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func buildR2ProgressionResponse(book database.Book, title string, p database.BookReadProgress) map[string]any {
	page, prog := 1, 0.0
	if p.Page != nil && *p.Page > 0 {
		page = *p.Page
	}
	if book.PageCount > 0 {
		if p.Completed || page > book.PageCount {
			page = book.PageCount
		}
		prog = min(1.0, max(0.0, float64(page)/float64(book.PageCount)))
	}
	if p.Completed {
		prog = 1.0
	}
	ts := p.UpdatedAt.UTC()
	if ts.IsZero() && p.ReadDate != nil {
		ts = p.ReadDate.UTC()
	}
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	mediaType := "image/jpeg"
	if archive.IsPDF(book.Name) {
		mediaType = "application/pdf"
	} else if archive.IsEPUB(book.Name) && (bookEPUBLayout(book) == database.EPUBLayoutReflow || bookEPUBLayout(book) == database.EPUBLayoutDRM) {
		mediaType = "application/xhtml+xml"
	}
	return map[string]any{"modified": ts.Format(time.RFC3339), "device": map[string]string{"id": "mangaalpha", "name": "MangaAlpha"}, "locator": map[string]any{"href": fmt.Sprintf("/api/v1/books/%s/pages/%d", book.PublicID(), page), "type": mediaType, "title": title, "locations": map[string]any{"position": page, "progression": prog, "totalProgression": prog}}}
}

func (s *Server) putKomgaBookProgression(w http.ResponseWriter, r *http.Request) {
	ctx, ok := bookProgressWriteContext(w, r)
	if !ok {
		return
	}
	book, err := s.store.BookByID(ctx, chi.URLParam(r, "bookID"))
	if err != nil {
		s.writeNotFoundOrDB(w, r, err, "Book not found.")
		return
	}
	var req r2ProgressionPayload
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		if !writeMaxBytesError(w, err) {
			writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		}
		return
	}
	page, completed, err := resolveR2ProgressionTarget(req, book.PageCount)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_PROGRESS", err.Error())
		return
	}
	s.applyKomgaBookReadProgress(ctx, w, r, book.ID, completed, &page)
}

func resolveR2ProgressionTarget(req r2ProgressionPayload, pageCount int) (int, *bool, error) {
	if req.Locator == nil {
		return 0, nil, errors.New("locator is required")
	}
	if mod := strings.TrimSpace(req.Modified); mod != "" {
		if _, err := time.Parse(time.RFC3339Nano, mod); err != nil {
			return 0, nil, errors.New("modified must be a valid RFC3339 timestamp")
		}
	}
	if page, completed, matched, err := resolveR2Location(req.Locator.Locations, pageCount); matched || err != nil {
		return page, completed, err
	}
	href, _, _ := strings.Cut(strings.TrimSpace(req.Locator.Href), "?")
	href, _, _ = strings.Cut(href, "#")
	if idx := strings.LastIndex(href, "/pages/"); idx >= 0 {
		if n, err := strconv.Atoi(href[idx+len("/pages/"):]); err == nil && n >= 1 {
			if pageCount > 0 && n > pageCount {
				return 0, nil, errors.New("locator.href page exceeds book page count")
			}
			return n, nil, nil
		}
	}
	return 0, nil, errors.New("locator.locations.position or progression is required")
}

func resolveR2Location(loc *r2LocationPayload, pageCount int) (int, *bool, bool, error) {
	if loc == nil {
		return 0, nil, false, nil
	}
	for _, v := range [2]*float64{loc.Progression, loc.TotalProgression} {
		if v != nil && (math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 || *v > 1) {
			return 0, nil, false, errors.New("progression must be between 0 and 1")
		}
	}
	ratio := loc.TotalProgression
	if ratio == nil {
		ratio = loc.Progression
	}
	if loc.Position != nil {
		if *loc.Position < 1 || (pageCount > 0 && *loc.Position > pageCount) {
			return 0, nil, false, errors.New("locator.locations.position out of range")
		}
		var done *bool
		if ratio != nil && *ratio >= 1.0 {
			done = boolPtr(true)
		}
		return *loc.Position, done, true, nil
	}
	if ratio == nil {
		return 0, nil, false, nil
	}
	page, done := 1, *ratio >= 1.0
	if pageCount > 0 {
		page = min(pageCount, max(1, int(math.Round(*ratio*float64(pageCount)))))
	}
	return page, &done, true, nil
}
