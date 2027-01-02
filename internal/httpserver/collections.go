package httpserver

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
)

func collectionDTO(c database.Collection) map[string]any {
	seriesIDs := c.SeriesIDs
	if seriesIDs == nil {
		seriesIDs = []string{}
	}
	return map[string]any{
		"id":               c.PublicID(),
		"name":             c.Name,
		"ordered":          c.Ordered,
		"seriesIds":        seriesIDs,
		"createdDate":      c.CreatedAt.UTC().Format(time.RFC3339),
		"lastModifiedDate": c.UpdatedAt.UTC().Format(time.RFC3339),
		"filtered":         c.Filtered,
		"koboSync":         c.KoboSync,
	}
}

func readListDTO(rl database.ReadList) map[string]any {
	bookIDs := rl.BookIDs
	if bookIDs == nil {
		bookIDs = []string{}
	}
	return map[string]any{
		"id":               rl.PublicID(),
		"name":             rl.Name,
		"summary":          rl.Summary,
		"ordered":          rl.Ordered,
		"bookIds":          bookIDs,
		"createdDate":      rl.CreatedAt.UTC().Format(time.RFC3339),
		"lastModifiedDate": rl.UpdatedAt.UTC().Format(time.RFC3339),
		"filtered":         rl.Filtered,
		"koboSync":         rl.KoboSync,
	}
}

// --- Collections ---

func (s *Server) komgaCollections(w http.ResponseWriter, r *http.Request) {
	page := max(0, intQuery(r, "page", 0))
	size := database.ClampCollectionPageSize(intQuery(r, "size", 20))
	unpaged := isUnpagedQuery(r)
	libIDs, err := s.resolveOptionalLibraryIDs(r.Context(), listQuery(r, "library_id"))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	items, total, err := s.store.ListCollections(
		r.Context(),
		r.URL.Query().Get("search"),
		libIDs,
		page, size, unpaged,
		r.URL.Query().Get("sort"),
	)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, makePage(s.publicCollectionsDTO(r.Context(), items), page, size, total, unpaged))
}

func (s *Server) komgaCollectionByID(w http.ResponseWriter, r *http.Request) {
	item, err := s.store.CollectionByID(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Collection not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.publicCollectionDTO(r.Context(), item))
}

func (s *Server) komgaCreateCollection(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name      string   `json:"name"`
		Ordered   bool     `json:"ordered"`
		SeriesIDs []string `json:"seriesIds"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		if writeMaxBytesError(w, err) {
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	ctx := r.Context()
	resolvedSeriesIDs, err := s.store.ResolveSeriesIDs(ctx, req.SeriesIDs)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	item, err := s.store.CreateCollection(ctx, req.Name, req.Ordered, resolvedSeriesIDs)
	if err != nil {
		switch {
		case errors.Is(err, database.ErrEmptyName):
			writeError(w, http.StatusBadRequest, "INVALID_NAME", "Collection name cannot be empty.")
		case errors.Is(err, database.ErrDuplicateName):
			writeError(w, http.StatusBadRequest, "DUPLICATE_NAME", "A collection with this name already exists.")
		default:
			s.writeDBError(w, r, err)
		}
		return
	}
	dto := s.publicCollectionDTO(ctx, item)
	userID := database.UserIDFromContext(ctx)
	s.sse.PublishForUser(userID, "CollectionAdded", map[string]any{
		"collectionId": dto["id"],
		"seriesIds":    dto["seriesIds"],
	})
	if item.KoboSync {
		s.triggerKoboAutoPreconvertForUser(userID)
	}
	writeJSON(w, http.StatusOK, dto)
}

func (s *Server) komgaUpdateCollection(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	internalID, err := s.store.ResolveCollectionID(ctx, chi.URLParam(r, "id"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Collection not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	var req struct {
		KoboSync  *bool     `json:"koboSync"`
		Name      *string   `json:"name"`
		Ordered   *bool     `json:"ordered"`
		SeriesIDs *[]string `json:"seriesIds"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		if writeMaxBytesError(w, err) {
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	var resolvedSeriesIDs *[]string
	if req.SeriesIDs != nil {
		resolved, rErr := s.store.ResolveSeriesIDs(ctx, *req.SeriesIDs)
		if rErr != nil {
			s.writeDBError(w, r, rErr)
			return
		}
		resolvedSeriesIDs = &resolved
	}
	item, err := s.store.UpdateCollection(ctx, internalID, req.Name, req.Ordered, resolvedSeriesIDs, req.KoboSync)
	if err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Collection not found.")
		case errors.Is(err, database.ErrEmptyName):
			writeError(w, http.StatusBadRequest, "INVALID_NAME", "Collection name cannot be empty.")
		case errors.Is(err, database.ErrDuplicateName):
			writeError(w, http.StatusBadRequest, "DUPLICATE_NAME", "A collection with this name already exists.")
		default:
			s.writeDBError(w, r, err)
		}
		return
	}
	dto := s.publicCollectionDTO(ctx, item)
	userID := database.UserIDFromContext(ctx)
	s.sse.PublishForUser(userID, "CollectionChanged", map[string]any{
		"collectionId": dto["id"],
		"seriesIds":    dto["seriesIds"],
	})
	if item.KoboSync && (req.KoboSync != nil || req.SeriesIDs != nil) {
		s.triggerKoboAutoPreconvertForUser(userID)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) komgaDeleteCollection(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	col, err := s.store.CollectionByID(ctx, chi.URLParam(r, "id"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Collection not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	if err := s.store.DeleteCollection(ctx, col.ID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Collection not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	userID := database.UserIDFromContext(ctx)
	s.sse.PublishForUser(userID, "CollectionDeleted", map[string]any{
		"collectionId": col.PublicID(),
		"seriesIds":    []string{},
	})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) komgaCollectionSeries(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	internalID, err := s.store.ResolveCollectionID(ctx, chi.URLParam(r, "id"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Collection not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	page := max(0, intQuery(r, "page", 0))
	size := database.ClampSeriesPageSize(intQuery(r, "size", 20))
	unpaged := isUnpagedQuery(r)
	filters := legacyKomgaFilters(r, "series")
	if err := s.resolveKomgaSearchFilters(ctx, &filters); err != nil {
		s.writeDBError(w, r, err)
		return
	}
	firstSort, sorts := querySorts(r)
	var fallback database.SearchFallbackInfo
	items, total, err := s.store.CollectionSeriesPage(ctx, internalID, database.SeriesQuery{
		Search:         filters.Search,
		LibraryIDs:     filters.LibraryIDs,
		ReadStatus:     filters.ReadStatuses,
		Statuses:       filters.Statuses,
		Genres:         filters.Genres,
		Tags:           filters.Tags,
		Publishers:     filters.Publishers,
		Authors:        filters.Authors,
		Languages:      filters.Languages,
		OneShot:        filters.OneShot,
		Filter:         filters.Filter,
		Empty:          filters.Empty,
		Page:           page,
		Size:           size,
		Sort:           firstSort,
		Sorts:          sorts,
		SearchFallback: &fallback,
	}, unpaged)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Collection not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	out, err := s.seriesDTOs(r, items)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	resp := makePage(out, page, size, total, unpaged)
	applySearchFallbackResponse(w, &resp, fallback)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) komgaCollectionThumbnail(w http.ResponseWriter, r *http.Request) {
	col, err := s.store.CollectionByID(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeKomgaThumbnailErrorOrHead(w, r, http.StatusNotFound, "NOT_FOUND", "Collection not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	seriesID, err := s.store.CollectionFirstVisibleSeriesID(r.Context(), col.ID)
	if writeThumbnailCanceled(w, r, err) {
		return
	}
	if err != nil || seriesID == "" {
		s.writeKomgaThumbnailFallback(w, r, nil)
		return
	}
	s.serveKomgaSeriesThumb(w, r, seriesID)
}

func (s *Server) komgaSeriesCollections(w http.ResponseWriter, r *http.Request) {
	series, err := s.store.SeriesByID(r.Context(), chi.URLParam(r, "seriesID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	items, err := s.store.CollectionsForSeries(r.Context(), series.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.publicCollectionsDTO(r.Context(), items))
}

// --- ReadLists ---

func (s *Server) komgaReadLists(w http.ResponseWriter, r *http.Request) {
	page := max(0, intQuery(r, "page", 0))
	size := database.ClampCollectionPageSize(intQuery(r, "size", 20))
	unpaged := isUnpagedQuery(r)
	libIDs, err := s.resolveOptionalLibraryIDs(r.Context(), listQuery(r, "library_id"))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	items, total, err := s.store.ListReadLists(
		r.Context(),
		r.URL.Query().Get("search"),
		libIDs,
		page, size, unpaged,
		r.URL.Query().Get("sort"),
	)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, makePage(s.publicReadListsDTO(r.Context(), items), page, size, total, unpaged))
}

func (s *Server) komgaReadListByID(w http.ResponseWriter, r *http.Request) {
	item, err := s.store.ReadListByID(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "ReadList not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.publicReadListDTO(r.Context(), item))
}

func (s *Server) komgaCreateReadList(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name    string   `json:"name"`
		Summary string   `json:"summary"`
		Ordered *bool    `json:"ordered"`
		BookIDs []string `json:"bookIds"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		if writeMaxBytesError(w, err) {
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	ordered := true
	if req.Ordered != nil {
		ordered = *req.Ordered
	}
	ctx := r.Context()
	resolvedBookIDs, err := s.store.ResolveBookIDs(ctx, req.BookIDs)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	item, err := s.store.CreateReadList(ctx, req.Name, req.Summary, ordered, resolvedBookIDs)
	if err != nil {
		switch {
		case errors.Is(err, database.ErrEmptyName):
			writeError(w, http.StatusBadRequest, "INVALID_NAME", "ReadList name cannot be empty.")
		case errors.Is(err, database.ErrDuplicateName):
			writeError(w, http.StatusBadRequest, "DUPLICATE_NAME", "A readlist with this name already exists.")
		default:
			s.writeDBError(w, r, err)
		}
		return
	}
	dto := s.publicReadListDTO(ctx, item)
	userID := database.UserIDFromContext(ctx)
	s.sse.PublishForUser(userID, "ReadListAdded", map[string]any{
		"readListId": dto["id"],
		"bookIds":    dto["bookIds"],
	})
	if item.KoboSync {
		s.triggerKoboAutoPreconvertForUser(userID)
	}
	writeJSON(w, http.StatusOK, dto)
}

func (s *Server) komgaAppendReadLists(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ReadListIDs []string `json:"readlistIds"`
		BookIDs     []string `json:"bookIds"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	resolvedRLIDs, err := s.store.ResolveReadListIDs(ctx, req.ReadListIDs)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	resolvedBookIDs, err := s.store.ResolveBookIDs(ctx, req.BookIDs)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	updated, err := s.store.AppendBooksToReadLists(ctx, resolvedRLIDs, resolvedBookIDs)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, http.StatusNotFound, "NOT_FOUND", "ReadList not found.")
	case errors.Is(err, database.ErrInvalidReadListAppend), errors.Is(err, database.ErrReadListBookUnavailable):
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
	case err != nil:
		s.writeDBError(w, r, err)
	default:
		rlIDs := make([]string, len(updated))
		for i, item := range updated {
			rlIDs[i] = item.ID
		}
		rlPubMap, _ := s.store.ReadListPublicIDMap(ctx, rlIDs)
		userID := database.UserIDFromContext(ctx)
		addedAny := false
		for i := range updated {
			updated[i].ID = publicIDOr(rlPubMap, updated[i].ID)
			if updated[i].AddedCount > 0 {
				addedAny = true
				if s.sse != nil {
					s.sse.PublishForUser(userID, "ReadListChanged", map[string]any{"readListId": updated[i].ID})
				}
			}
		}
		if addedAny {
			s.triggerKoboAutoPreconvertForUser(userID)
		}
		writeJSON(w, http.StatusOK, map[string]any{"updated": updated})
	}
}

func (s *Server) komgaUpdateReadList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	internalID, err := s.store.ResolveReadListID(ctx, chi.URLParam(r, "id"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "ReadList not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	var req struct {
		KoboSync *bool     `json:"koboSync"`
		Name     *string   `json:"name"`
		Summary  *string   `json:"summary"`
		Ordered  *bool     `json:"ordered"`
		BookIDs  *[]string `json:"bookIds"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		if writeMaxBytesError(w, err) {
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	var resolvedBookIDs *[]string
	if req.BookIDs != nil {
		resolved, rErr := s.store.ResolveBookIDs(ctx, *req.BookIDs)
		if rErr != nil {
			s.writeDBError(w, r, rErr)
			return
		}
		resolvedBookIDs = &resolved
	}
	item, err := s.store.UpdateReadList(ctx, internalID, req.Name, req.Summary, req.Ordered, resolvedBookIDs, req.KoboSync)
	if err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			writeError(w, http.StatusNotFound, "NOT_FOUND", "ReadList not found.")
		case errors.Is(err, database.ErrEmptyName):
			writeError(w, http.StatusBadRequest, "INVALID_NAME", "ReadList name cannot be empty.")
		case errors.Is(err, database.ErrDuplicateName):
			writeError(w, http.StatusBadRequest, "DUPLICATE_NAME", "A readlist with this name already exists.")
		default:
			s.writeDBError(w, r, err)
		}
		return
	}
	dto := s.publicReadListDTO(ctx, item)
	userID := database.UserIDFromContext(ctx)
	s.sse.PublishForUser(userID, "ReadListChanged", map[string]any{
		"readListId": dto["id"],
		"bookIds":    dto["bookIds"],
	})
	if item.KoboSync && (req.KoboSync != nil || req.BookIDs != nil) {
		s.triggerKoboAutoPreconvertForUser(userID)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) komgaDeleteReadList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rl, err := s.store.ReadListByID(ctx, chi.URLParam(r, "id"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "ReadList not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	if err := s.store.DeleteReadList(ctx, rl.ID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "ReadList not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	userID := database.UserIDFromContext(ctx)
	s.sse.PublishForUser(userID, "ReadListDeleted", map[string]any{
		"readListId": rl.PublicID(),
		"bookIds":    []string{},
	})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) komgaReadListBooks(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	internalID, err := s.store.ResolveReadListID(ctx, chi.URLParam(r, "id"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "ReadList not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	page := max(0, intQuery(r, "page", 0))
	size := database.ClampBookPageSize(intQuery(r, "size", 20))
	unpaged := isUnpagedQuery(r)
	filters := legacyKomgaFilters(r, "books")
	if err := s.resolveKomgaSearchFilters(ctx, &filters); err != nil {
		s.writeDBError(w, r, err)
		return
	}
	firstSort, sorts := querySorts(r)
	var fallback database.SearchFallbackInfo
	items, total, err := s.store.ReadListBooksPage(ctx, internalID, database.BookQuery{
		Search:         filters.Search,
		LibraryIDs:     filters.LibraryIDs,
		ReadStatus:     filters.ReadStatuses,
		Tags:           filters.Tags,
		Authors:        filters.Authors,
		OneShot:        filters.OneShot,
		Empty:          filters.Empty,
		Page:           page,
		Size:           size,
		Unpaged:        unpaged,
		Sort:           firstSort,
		Sorts:          sorts,
		SearchFallback: &fallback,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "ReadList not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	out, err := s.bookDTOs(r, items)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	resp := makePage(out, page, size, total, unpaged)
	applySearchFallbackResponse(w, &resp, fallback)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) komgaReadListBookNext(w http.ResponseWriter, r *http.Request) {
	s.komgaReadListBookSibling(w, r, true)
}

func (s *Server) komgaReadListBookPrevious(w http.ResponseWriter, r *http.Request) {
	s.komgaReadListBookSibling(w, r, false)
}

func (s *Server) komgaReadListBookSibling(w http.ResponseWriter, r *http.Request, next bool) {
	ctx := r.Context()
	readListID, err := s.store.ResolveReadListID(ctx, chi.URLParam(r, "id"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Sibling book not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	bookID, err := s.store.ResolveBookID(ctx, chi.URLParam(r, "bookID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Sibling book not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	sibling, err := s.store.ReadListSiblingBook(ctx, readListID, bookID, next)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Sibling book not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	series, err := s.store.SeriesByID(ctx, sibling.SeriesID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	seriesMeta, _ := s.store.SeriesMetadataByID(ctx, series)
	progress, ok, err := s.store.BookReadProgress(ctx, sibling.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	bookMeta, _, err := s.store.BookMetadataByID(ctx, sibling.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	dto := bookDTOWithLibraryPublicID(sibling, series, s.publicLibraryID(ctx, sibling.LibraryID), seriesMeta, progress, ok, bookMeta)
	writeJSON(w, http.StatusOK, dto)
}

func (s *Server) komgaReadListThumbnail(w http.ResponseWriter, r *http.Request) {
	rl, err := s.store.ReadListByID(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeKomgaThumbnailErrorOrHead(w, r, http.StatusNotFound, "NOT_FOUND", "ReadList not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	seriesID, err := s.store.ReadListFirstVisibleSeriesID(r.Context(), rl.ID)
	if writeThumbnailCanceled(w, r, err) {
		return
	}
	if err != nil || seriesID == "" {
		s.writeKomgaThumbnailFallback(w, r, nil)
		return
	}
	s.serveKomgaSeriesThumb(w, r, seriesID)
}

func (s *Server) komgaBookReadLists(w http.ResponseWriter, r *http.Request) {
	book, err := s.resolveBookOrVirtualChapterParent(r.Context(), chi.URLParam(r, "bookID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	items, err := s.store.ReadListsForBook(r.Context(), book.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.publicReadListsDTO(r.Context(), items))
}

func (s *Server) serveSeriesThumbOrPlaceholder(w http.ResponseWriter, r *http.Request, seriesID string) {
	if writeThumbnailCanceled(w, r, nil) {
		return
	}
	if s.thumbs == nil {
		s.writeOPDSThumbnailFallback(w, r, nil)
		return
	}
	thumbCtx := thumbnail.WithThumbnailDefer(r.Context(), r.URL.Query().Get("defer") == "1")
	data, ok, err := s.thumbs.GetForThumbnail(thumbCtx, seriesID)
	if writeThumbnailCanceled(w, r, err) {
		return
	}
	if err != nil || !ok {
		s.writeOPDSThumbnailFallback(w, r, err)
		return
	}
	s.writeKomgaCover(w, r, data)
}

func (s *Server) komgaAuthorsV2(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	page := max(0, intQuery(r, "page", 0))
	size := database.ClampSeriesPageSize(intQuery(r, "size", 20))
	unpaged := isUnpagedQuery(r)
	libIDs, err := s.resolveOptionalLibraryIDs(ctx, listQuery(r, "library_id"))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	colIDs, err := s.store.ResolveCollectionIDs(ctx, listQuery(r, "collection_id"))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	rlIDs, err := s.store.ResolveReadListIDs(ctx, listQuery(r, "readlist_id"))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	items, total, err := s.store.AuthorsPage(ctx, database.AuthorQuery{
		LibraryIDs:    libIDs,
		CollectionIDs: colIDs,
		ReadListIDs:   rlIDs,
		Search:        strings.TrimSpace(r.URL.Query().Get("search")),
		Role:          strings.TrimSpace(r.URL.Query().Get("role")),
		Page:          page,
		Size:          size,
		Unpaged:       unpaged,
	})
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, makePage(items, page, size, total, unpaged))
}
