// Komga OpenAPI v1/v2 parity routes, single-SQL alphabetical groups,
// ReadList Tachiyomi progress sync, and Readium R2Progression with stale-write protection.
// INVARIANT(§1.3, §3.7, §5.14)

package httpserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/database"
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
	counts, err := s.store.SeriesAlphabeticalGroups(r.Context(), database.SeriesQuery{
		Search:        f.Search,
		LibraryIDs:    f.LibraryIDs,
		CollectionIDs: f.CollectionIDs,
		ReadStatus:    f.ReadStatuses,
		Statuses:      f.Statuses,
		Genres:        f.Genres,
		Tags:          f.Tags,
		Publishers:    f.Publishers,
		Authors:       f.Authors,
		Languages:     f.Languages,
		OneShot:       f.OneShot,
		Filter:        f.Filter,
	})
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
	rawID := chi.URLParam(r, "bookID")
	book, err := s.store.BookByID(ctx, rawID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) && s.tryServeVirtualChapterR2Progression(w, r, rawID) {
			return
		}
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
	rawID := chi.URLParam(r, "bookID")
	book, err := s.store.BookByID(ctx, rawID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) && s.tryPutVirtualChapterR2Progression(ctx, w, r, rawID) {
			return
		}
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
	page, completed, modTime, err := resolveR2ProgressionTarget(req, book.PageCount)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_PROGRESS", err.Error())
		return
	}
	if !modTime.IsZero() {
		ctx = database.WithBookProgressClientUpdatedAt(ctx, modTime)
	}
	res, err := s.store.UpdateBookReadProgressWithResult(ctx, book, completed, &page)
	if errors.Is(err, database.ErrStaleBookProgressWrite) {
		w.Header().Set("X-FK115-Progress-Stale", "1")
		writeError(w, http.StatusConflict, "PROGRESS_CONFLICT", "A newer progression already exists for this book.")
		return
	}
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	userID := database.UserIDFromContext(ctx)
	s.sse.PublishForUser(userID, "ReadProgressChanged", map[string]any{
		"bookId": book.PublicID(),
		"userId": userID,
	})
	if s.bangumi != nil && res.Completed {
		s.notifyBangumiTracker(ctx, book.SeriesID)
	}
	if s.kobo != nil && res.NewlyCompleted {
		s.triggerKoboAutoPreconvertForUser(userID)
	}
	if !res.UpdatedAt.IsZero() {
		w.Header().Set("X-FK115-Progress-Updated-At", res.UpdatedAt.UTC().Format(time.RFC3339Nano))
	}
	w.WriteHeader(http.StatusNoContent)
}

func resolveR2ProgressionTarget(req r2ProgressionPayload, pageCount int) (int, *bool, time.Time, error) {
	if req.Locator == nil {
		return 0, nil, time.Time{}, errors.New("locator is required")
	}
	var modTime time.Time
	if mod := strings.TrimSpace(req.Modified); mod != "" {
		parsed, err := time.Parse(time.RFC3339Nano, mod)
		if err != nil {
			return 0, nil, time.Time{}, errors.New("modified must be a valid RFC3339 timestamp")
		}
		modTime = parsed.UTC()
	}
	if page, completed, matched, err := resolveR2Location(req.Locator.Locations, pageCount); matched || err != nil {
		return page, completed, modTime, err
	}
	href, _, _ := strings.Cut(strings.TrimSpace(req.Locator.Href), "?")
	href, _, _ = strings.Cut(href, "#")
	if idx := strings.LastIndex(href, "/pages/"); idx >= 0 {
		if n, err := strconv.Atoi(href[idx+len("/pages/"):]); err == nil && n >= 1 {
			if pageCount > 0 && n > pageCount {
				return 0, nil, time.Time{}, errors.New("locator.href page exceeds book page count")
			}
			return n, nil, modTime, nil
		}
	}
	return 0, nil, time.Time{}, errors.New("locator.locations.position or progression is required")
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
