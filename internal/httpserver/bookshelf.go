package httpserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func (s *Server) bookshelfVersions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	current, err := s.store.SeriesByID(ctx, chi.URLParam(r, "seriesID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, 404, "NOT_FOUND", "Series not found.")
		} else {
			s.writeDBErrorMessage(w, r, err, "Could not load series.")
		}
		return
	}
	scope := s.resolveLibraryIDOrRaw(ctx, r.URL.Query().Get("library_id"))
	meta, err := s.store.SeriesMetadataByID(ctx, current)
	if err != nil {
		s.writeDBErrorMessage(w, r, err, "Could not load series metadata.")
		return
	}
	if current.EffectiveOneShot() || (meta.BgmSubjectID == nil || *meta.BgmSubjectID <= 0) || (scope != "" && current.LibraryID != scope) {
		writeJSON(w, 200, map[string]any{"versions": []any{}})
		return
	}
	visibleLibs, err := s.store.LibrariesBasic(ctx, true)
	if err != nil {
		s.writeDBErrorMessage(w, r, err, "Could not load visible libraries.")
		return
	}
	if len(visibleLibs) == 0 {
		writeJSON(w, 200, map[string]any{"versions": []any{}})
		return
	}
	libraryArgs := make([]any, 0, len(visibleLibs)+1)
	for _, lib := range visibleLibs {
		libraryArgs = append(libraryArgs, lib.ID)
	}
	if scope != "" {
		libraryArgs = append(libraryArgs, scope)
	}
	showNSFW := s.store.ShowNSFW(ctx)
	query := bookshelfVersionsQuery(len(visibleLibs), showNSFW, scope != "")
	rows, err := s.store.DB().QueryContext(ctx, query, append([]any{*meta.BgmSubjectID}, libraryArgs...)...)
	if err != nil {
		s.writeDBErrorMessage(w, r, err, "Could not load versions.")
		return
	}
	defer rows.Close()
	type version struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Library    string `json:"library"`
		Provider   string `json:"provider"`
		BooksCount int    `json:"booksCount"`
	}
	versions := make([]version, 0)
	internalSeriesIDs := make([]string, 0)
	seriesPubByID := make(map[string]string)
	for rows.Next() {
		var v version
		var internalID, shortID string
		if err := rows.Scan(&internalID, &v.Name, &v.Library, &v.Provider, &v.BooksCount, &shortID); err != nil {
			s.writeDBErrorMessage(w, r, err, "Could not read versions.")
			return
		}
		v.Provider = (database.Library{ProviderType: v.Provider}).EffectiveProvider()
		v.ID = internalID
		if shortID != "" {
			v.ID = shortID
		}
		seriesPubByID[internalID] = v.ID
		internalSeriesIDs = append(internalSeriesIDs, internalID)
		versions = append(versions, v)
	}
	if err := rows.Err(); err != nil {
		s.writeDBErrorMessage(w, r, err, "Could not read versions.")
		return
	}
	rows.Close()
	result := map[string]any{"versions": versions}
	if len(versions) > 1 {
		ids, _ := json.Marshal(internalSeriesIDs)
		var seriesID, bookID string
		var page int
		var done bool
		query := bookshelfVersionsLastReadQuery(len(visibleLibs), showNSFW, scope != "")
		args := append([]any{string(ids), database.UserIDFromContext(ctx)}, libraryArgs...)
		err := s.store.DB().QueryRowContext(ctx, query, args...).
			Scan(&seriesID, &bookID, &page, &done)
		if err == nil {
			pubSeriesID := publicIDOr(seriesPubByID, seriesID)
			pubBookID := s.publicBookID(ctx, bookID)
			result["lastRead"] = map[string]any{"seriesId": pubSeriesID, "bookId": pubBookID, "page": page, "completed": done}
		}
	}
	writeJSON(w, 200, result)
}

func bookshelfVersionsQuery(libraryCount int, showNSFW, scoped bool) string {
	return `
SELECT s.id,s.name,l.name,l.provider_type,s.books_count,s.short_id
FROM series_metadata gm
CROSS JOIN series s ON s.id=gm.series_id
JOIN libraries l ON l.id=s.library_id
WHERE gm.bgm_subject_id=?
 AND NOT (s.one_shot=1 OR (s.one_shot_override=1 AND s.books_count=1))
` + bookshelfVersionVisibility(libraryCount, showNSFW, scoped) + `
ORDER BY s.books_count DESC, CASE WHEN l.provider_type='union' THEN 0 ELSE 1 END ASC,
 l.name COLLATE NOCASE ASC, s.name COLLATE NOCASE ASC, s.id ASC`
}

func bookshelfVersionVisibility(libraryCount int, showNSFW, scoped bool) string {
	visibility := `
 AND l.enabled=1
 AND NOT EXISTS (SELECT 1 FROM union_layers ul WHERE ul.member_library_id=l.id)
 AND s.library_id IN ` + database.Placeholders(libraryCount)
	if !showNSFW {
		visibility += " AND +gm.is_nsfw=0"
	}
	if scoped {
		visibility += " AND s.library_id=?"
	}
	return visibility
}

// Seek progress by version ID and recheck visibility in the progress lookup snapshot.
func bookshelfVersionsLastReadQuery(libraryCount int, showNSFW, scoped bool) string {
	return `
SELECT b.series_id,b.id,coalesce(p.page,1),p.completed
FROM books b
CROSS JOIN book_read_progress p ON p.book_id=b.id
CROSS JOIN series s ON s.id=b.series_id
CROSS JOIN series_metadata gm ON gm.series_id=s.id
CROSS JOIN libraries l ON l.id=s.library_id
CROSS JOIN users u ON u.id=p.user_id
WHERE b.series_id IN (SELECT value FROM json_each(?)) AND p.user_id=?
 AND u.enabled<>0
 AND (u.role='admin' COLLATE NOCASE OR u.all_libraries<>0 OR EXISTS (
   SELECT 1 FROM user_library_access a WHERE a.user_id=u.id AND a.library_id=l.id))
 AND NOT EXISTS (SELECT 1 FROM user_hidden_libraries h WHERE h.user_id=u.id AND h.library_id=l.id)
 AND (gm.is_nsfw=0 OR (u.show_nsfw<>0 AND (u.allow_nsfw<>0 OR u.role='admin' COLLATE NOCASE)))
` + bookshelfVersionVisibility(libraryCount, showNSFW, scoped) + `
ORDER BY p.updated_at DESC,b.id LIMIT 1`
}

func (s *Server) bookshelfContinueReading(w http.ResponseWriter, r *http.Request) {
	size := min(50, max(1, intQuery(r, "size", 8)))
	result, err := s.store.ReadingActivity(r.Context(), database.ReadingActivityQuery{
		InProgressOnly: true,
		MergeBangumi:   bookshelfMergeBangumi(r),
		Size:           size,
	})
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	libMap := s.libraryPublicIDMap(r.Context())
	virtualEPUBs := s.virtualRemoteEPUBBooksInActivity(r.Context(), result.Groups)
	type entry struct {
		bookshelfActivityGroup
		OtherInProgressCount int `json:"otherInProgressCount"`
	}
	content := make([]entry, 0, len(result.Groups))
	for _, group := range result.Groups {
		content = append(content, entry{bookshelfActivityGroupDTO(group, libMap, virtualEPUBs), len(group.Books) - 1})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"content": content, "totalElements": result.TotalElements,
	})
}

func (s *Server) bookshelfHistory(w http.ResponseWriter, r *http.Request) {
	page := max(0, intQuery(r, "page", 0))
	size := min(100, max(1, intQuery(r, "size", 30)))
	result, err := s.store.ReadingActivity(r.Context(), database.ReadingActivityQuery{
		MergeBangumi: bookshelfMergeBangumi(r),
		Search:       r.URL.Query().Get("search"),
		TZOffset:     intQuery(r, "tz_offset", 0),
		Page:         page,
		Size:         size,
	})
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	libMap := s.libraryPublicIDMap(r.Context())
	virtualEPUBs := s.virtualRemoteEPUBBooksInActivity(r.Context(), result.Groups)
	type entry struct {
		bookshelfActivityGroup
		DayKey      string `json:"dayKey"`
		SeriesTitle any    `json:"seriesTitle"`
	}
	content := make([]entry, 0, len(result.Groups))
	for _, group := range result.Groups {
		dto := bookshelfActivityGroupDTO(group, libMap, virtualEPUBs)
		content = append(content, entry{dto, group.DayKey, dto.Primary["seriesTitle"]})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"content": content, "page": page, "size": size,
		"totalElements": result.TotalElements, "totalBooks": result.TotalBooks,
		"totalPages": (result.TotalElements + int64(size) - 1) / int64(size),
	})
}

func bookshelfMergeBangumi(r *http.Request) bool {
	value := r.URL.Query().Get("merge_bangumi")
	return value == "1" || strings.EqualFold(value, "true")
}

// exactListQuery reads repeated query parameters verbatim without comma splitting
// so tags/genres containing commas (e.g. "Sci-Fi, Action") stay intact.
func exactListQuery(r *http.Request, key string) []string {
	rawValues := r.URL.Query()[key]
	if len(rawValues) == 0 {
		return nil
	}
	out := make([]string, 0, len(rawValues))
	seen := make(map[string]struct{}, len(rawValues))
	for _, raw := range rawValues {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

// parseBookshelfNSFWQuery enforces HTTP-layer fail-closed view-level ?nsfw= filtering
// without mutating users.show_nsfw (the database layer enforces an identical second boundary). INVARIANT(§1.3)
func parseBookshelfNSFWQuery(raw string, canViewNSFW bool) (nsfwMode string, shortCircuitEmpty bool, err error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return "", false, nil
	case "all":
		return "", false, nil
	case "exclude", "false":
		if !canViewNSFW {
			return "", false, nil
		}
		return "exclude", false, nil
	case "only", "true":
		if !canViewNSFW {
			return "", true, nil
		}
		return "only", false, nil
	default:
		return "", false, errors.New("nsfw must be all, exclude, false, only, or true")
	}
}

func (s *Server) bookshelfTags(w http.ResponseWriter, r *http.Request) {
	s.serveBookshelfTaxonomy(w, r, true)
}

func (s *Server) bookshelfGenres(w http.ResponseWriter, r *http.Request) {
	s.serveBookshelfTaxonomy(w, r, false)
}

func (s *Server) serveBookshelfTaxonomy(w http.ResponseWriter, r *http.Request, isTags bool) {
	ctx := r.Context()
	nsfwMode, emptyNSFW, err := parseBookshelfNSFWQuery(r.URL.Query().Get("nsfw"), s.store.ShowNSFW(ctx))
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_NSFW_FILTER", err.Error())
		return
	}
	if emptyNSFW {
		writeJSON(w, http.StatusOK, database.TaxonomyStatsResult{Items: []database.TaxonomyStat{}})
		return
	}
	libIDs, err := s.resolveOptionalLibraryIDs(ctx, listQuery(r, "library_id"))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	query := database.BookshelfTaxonomyQuery{
		LibraryIDs: libIDs,
		Query:      strings.TrimSpace(r.URL.Query().Get("q")),
		NSFWMode:   nsfwMode,
		Limit:      intQuery(r, "limit", 0),
	}
	var res database.TaxonomyStatsResult
	if isTags {
		res, err = s.store.BookshelfTagStats(ctx, query)
	} else {
		res, err = s.store.BookshelfGenreStats(ctx, query)
	}
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

type bookshelfActivityGroup struct {
	GroupKey        string           `json:"groupKey"`
	MergedByBangumi bool             `json:"mergedByBangumi"`
	BgmSubjectID    *int64           `json:"bgmSubjectId"`
	Primary         map[string]any   `json:"primary"`
	Others          []map[string]any `json:"others"`
}

func (s *Server) virtualRemoteEPUBBooksInActivity(ctx context.Context, groups []database.ReadingActivityGroup) map[string]bool {
	var epubBooks []database.Book
	for _, g := range groups {
		for _, item := range g.Books {
			if bookEPUBFileDownloadURL(item.Book) != "" {
				epubBooks = append(epubBooks, item.Book)
			}
		}
	}
	if len(epubBooks) == 0 {
		return nil
	}
	return s.virtualRemoteBookSet(ctx, epubBooks)
}

func bookshelfActivityGroupDTO(group database.ReadingActivityGroup, libMap map[string]string, virtualEPUBs map[string]bool) bookshelfActivityGroup {
	bookDTO := func(item database.ReadingActivityBook) map[string]any {
		dto := bookDTOWithLibraryPublicID(item.Book, item.Series, publicIDOr(libMap, item.Book.LibraryID), item.Metadata, item.Progress, true, item.BookMetadata)
		if virtualEPUBs[item.Book.ID] {
			dto["fileDownloadUrl"] = ""
		}
		if item.Metadata.BgmSubjectID != nil {
			dto["bgmSubjectId"] = *item.Metadata.BgmSubjectID
		}
		return dto
	}
	others := make([]map[string]any, 0, len(group.Books)-1)
	for _, book := range group.Books[1:] {
		others = append(others, bookDTO(book))
	}
	groupKey := group.GroupKey
	if strings.HasPrefix(groupKey, "series:") && len(group.Books) > 0 {
		groupKey = "series:" + group.Books[0].Series.PublicID()
	}
	return bookshelfActivityGroup{
		GroupKey: groupKey, MergedByBangumi: group.MergedByBangumi,
		BgmSubjectID: group.Books[0].Metadata.BgmSubjectID,
		Primary:      bookDTO(group.Books[0]), Others: others,
	}
}
