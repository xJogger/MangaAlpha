package httpserver

// INVARIANT(§3.1, §3.6, §5.1, §5.14)

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/buildinfo"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
)

func (s *Server) komgaRoutes(r chi.Router) {
	r.Get("/claim", s.komgaClaimStatus)
	r.Post("/claim", s.komgaClaimCreate)
	r.Get("/login/set-cookie", s.komgaSetCookie)
	r.Post("/login/set-cookie", s.komgaSetCookie)

	r.Get("/oauth2/providers", s.emptyList)
	r.Get("/server/info", s.komgaServerInfo)
	r.Get("/server/capabilities", s.komgaCapabilities)
	r.Get("/bangumi/lookup", s.komgaBangumiLookup)
	r.Get("/sse/v1/events", s.komgaSSEEvents)
	r.With(s.withCatalogRevisionHeader).Get("/libraries", s.komgaLibraries)
	r.With(s.withCatalogRevisionHeader).Get("/libraries/{libraryId}", s.komgaLibraryByID)
	r.Get("/users/me", s.komgaMe)
	r.Get("/client-settings/global/list", s.komgaGlobalClientSettings)
	r.Get("/client-settings/user/list", s.komgaClientSettings)
	r.Patch("/client-settings/user", s.patchKomgaClientSettings)
	r.Delete("/client-settings/user", s.deleteKomgaClientSettings)

	r.With(s.withCatalogRevisionHeader).Get("/series", s.komgaSeries)
	r.With(s.withCatalogRevisionHeader).Get("/series/new", s.komgaSeriesNew)
	r.With(s.withCatalogRevisionHeader).Get("/series/updated", s.komgaSeriesUpdated)
	r.With(s.withCatalogRevisionHeader).Post("/series/list", s.komgaSeriesList)
	r.With(s.withCatalogRevisionHeader).Get("/series/{seriesID}", s.komgaSeriesByID)
	r.With(s.withCatalogRevisionHeader).Get("/series/{seriesID}/collections", s.komgaSeriesCollections)
	r.With(s.requireAdmin).Patch("/series/{seriesID}/metadata", s.patchKomgaSeriesMetadata)
	r.Post("/series/{seriesID}/read-progress", s.markKomgaSeriesRead)
	r.Delete("/series/{seriesID}/read-progress", s.deleteKomgaSeriesReadProgress)
	r.With(s.withCatalogRevisionHeader).Get("/series/{seriesID}/books", s.komgaSeriesBooks)
	r.Get("/series/{seriesID}/thumbnail", s.komgaSeriesThumbnail)
	r.Head("/series/{seriesID}/thumbnail", s.komgaSeriesThumbnail)
	r.Get("/series/{seriesID}/thumbnails", s.komgaSeriesThumbnails)
	r.Get("/series/{seriesID}/retained-matches", s.getSeriesRetainedMatchesHandler)
	r.Post("/series/{seriesID}/retained-restore", s.postSeriesRetainedRestoreHandler)

	r.With(s.withCatalogRevisionHeader).Get("/books", s.komgaBooks)
	r.With(s.withCatalogRevisionHeader).Get("/books/latest", s.komgaBooksLatest)
	r.With(s.withCatalogRevisionHeader).Get("/books/ondeck", s.komgaBooksOnDeck)
	r.With(s.withCatalogRevisionHeader).Post("/books/list", s.komgaBooksList)
	r.With(s.withCatalogRevisionHeader).Get("/books/{bookID}", s.komgaBookByID)
	r.Get("/books/{bookID}/file", s.komgaBookFile)
	r.Head("/books/{bookID}/file", s.komgaBookFile)
	r.Post("/books/{bookID}/unlock", s.unlockBookArchiveHandler)
	r.With(s.withCatalogRevisionHeader).Get("/books/{bookID}/readlists", s.komgaBookReadLists)
	r.With(s.withCatalogRevisionHeader).Get("/books/{bookID}/next", s.komgaBookNext)
	r.With(s.withCatalogRevisionHeader).Get("/books/{bookID}/previous", s.komgaBookPrevious)
	r.Get("/books/{bookID}/read-progress", s.komgaBookReadProgress)
	r.Patch("/books/{bookID}/read-progress", s.patchKomgaBookReadProgress)
	r.Post("/books/{bookID}/read-progress/beacon", s.postKomgaBookReadProgressBeacon)
	r.Delete("/books/{bookID}/read-progress", s.deleteKomgaBookReadProgress)
	r.Get("/books/{bookID}/pages", s.komgaPages)
	r.Get("/books/{bookID}/load-status", s.komgaBookLoadStatus)
	r.Get("/books/{bookID}/pages/{pageNumber}", s.komgaPageImage)
	r.Head("/books/{bookID}/pages/{pageNumber}", s.komgaPageImageHead)
	r.Get("/books/{bookID}/pages/{pageNumber}/raw", s.komgaRawPageImage)
	r.Get("/books/{bookID}/pages/{pageNumber}/thumbnail", s.komgaBookPageThumbnail)
	r.Head("/books/{bookID}/pages/{pageNumber}/thumbnail", s.komgaBookPageThumbnail)
	r.Get("/books/{bookID}/thumbnail", s.komgaBookThumbnail)
	r.Head("/books/{bookID}/thumbnail", s.komgaBookThumbnail)
	r.Get("/books/{bookID}/thumbnails", s.komgaBookThumbnails)
	r.Get("/books/{bookID}/retained-matches", s.getBookRetainedMatchesHandler)
	r.Post("/books/{bookID}/retained-restore", s.postBookRetainedRestoreHandler)
	r.With(s.requireAdmin).Patch("/books/{bookID}/metadata", s.patchKomgaBookMetadata)

	r.With(s.withCatalogRevisionHeader).Get("/collections", s.komgaCollections)
	r.Post("/collections", s.komgaCreateCollection)
	r.With(s.withCatalogRevisionHeader).Get("/collections/{id}", s.komgaCollectionByID)
	r.Patch("/collections/{id}", s.komgaUpdateCollection)
	r.Delete("/collections/{id}", s.komgaDeleteCollection)
	r.With(s.withCatalogRevisionHeader).Get("/collections/{id}/series", s.komgaCollectionSeries)
	r.Get("/collections/{id}/thumbnail", s.komgaCollectionThumbnail)
	r.Head("/collections/{id}/thumbnail", s.komgaCollectionThumbnail)
	r.Get("/collections/{id}/thumbnails", s.emptyList)

	r.With(s.withCatalogRevisionHeader).Get("/readlists", s.komgaReadLists)
	r.Post("/readlists", s.komgaCreateReadList)
	r.Post("/readlists/batch-append", s.komgaAppendReadLists)
	r.With(s.withCatalogRevisionHeader).Get("/readlists/{id}", s.komgaReadListByID)
	r.Patch("/readlists/{id}", s.komgaUpdateReadList)
	r.Delete("/readlists/{id}", s.komgaDeleteReadList)
	r.With(s.withCatalogRevisionHeader).Get("/readlists/{id}/books", s.komgaReadListBooks)
	r.With(s.withCatalogRevisionHeader).Get("/readlists/{id}/books/{bookID}/next", s.komgaReadListBookNext)
	r.With(s.withCatalogRevisionHeader).Get("/readlists/{id}/books/{bookID}/previous", s.komgaReadListBookPrevious)
	r.Get("/readlists/{id}/thumbnail", s.komgaReadListThumbnail)
	r.Head("/readlists/{id}/thumbnail", s.komgaReadListThumbnail)
	r.Get("/readlists/{id}/thumbnails", s.emptyList)

	s.registerPageFavoriteRoutes(r)

	r.Get("/genres", s.komgaGenres)
	r.Get("/tags", s.komgaTags)
	r.Get("/tags/series", s.komgaTags)
	r.Get("/tags/book", s.komgaBookTags)
	r.Get("/publishers", s.komgaPublishers)
	r.Get("/authors", s.komgaAuthors)
	r.Get("/authors/names", s.komgaAuthorNames)
	r.Get("/languages", s.emptyList)
	r.Get("/age-ratings", s.komgaAgeRatings)
}

func (s *Server) komgaCapabilities(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"name":          "MangaAlpha",
		"version":       buildinfo.Version,
		"apiBasePath":   "/api/v1",
		"compatibility": "komga-partial",
		"features": map[string]bool{
			"authentication":         true,
			"builtInBookshelf":       true,
			"builtInReader":          true,
			"bangumiMetadata":        true,
			"localLibraries":         true,
			"webdavLibraries":        true,
			"libraries":              true,
			"seriesList":             true,
			"booksList":              true,
			"bookPages":              true,
			"pageImages":             true,
			"seriesThumbnails":       true,
			"pageReadProgress":       true,
			"deleteBookReadProgress": true,
			"bookSiblingNavigation":  true,
			"clientSettings":         true,
			"collections":            true,
			"readLists":              true,
			"pageFavorites":          true,
			"sse":                    true,
			"gzip":                   true,
			"unionLibraries":         true,
			"libraryPipelines":       true,
			"bangumiJump":            true,
			"opdsV1":                 true,
			"opdsPse":                true,
			"koreaderOpds":           true,
			"multiUser":              true,
		},
	})
}

func (s *Server) komgaLibraries(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	libraries, err := s.store.LibrariesBasic(ctx, true)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	var unionLayerProviders map[string][]database.UnionLayerProviderSummary
	if scope, hasScope := database.UserScopeFromContext(ctx); hasScope && !scope.IsAdmin {
		var unionIDs []string
		for _, library := range libraries {
			if library.IsUnion() {
				unionIDs = append(unionIDs, library.ID)
			}
		}
		if len(unionIDs) > 0 {
			unionLayerProviders, err = s.store.UnionLibraryLayerProvidersMap(ctx, unionIDs)
			if err != nil {
				s.writeDBError(w, r, err)
				return
			}
		}
	}
	out := make([]map[string]any, 0, len(libraries))
	for _, library := range libraries {
		out = append(out, komgaLibraryDTOWithLayers(library, nil, unionLayerProviders[library.ID]))
	}
	writeJSON(w, 200, out)
}

func (s *Server) komgaSeries(w http.ResponseWriter, r *http.Request) {
	s.serveSeriesList(w, r, false)
}

func (s *Server) bookshelfSeries(w http.ResponseWriter, r *http.Request) {
	s.serveSeriesList(w, r, bookshelfMergeBangumi(r))
}

func isUnpagedQuery(r *http.Request) bool {
	if r == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("unpaged")), "true")
}

func (s *Server) serveSeriesList(w http.ResponseWriter, r *http.Request, group bool) {
	page := max(0, intQuery(r, "page", 0))
	size := database.ClampSeriesPageSize(intQuery(r, "size", 20))
	unpaged := isUnpagedQuery(r)
	nsfwMode, emptyNSFW, err := parseBookshelfNSFWQuery(r.URL.Query().Get("nsfw"), s.store.ShowNSFW(r.Context()))
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_NSFW_FILTER", err.Error())
		return
	}
	if emptyNSFW {
		writeJSON(w, http.StatusOK, makePage([]any{}, page, size, 0, unpaged))
		return
	}
	filters := legacyKomgaFilters(r, "series")
	if err := s.resolveKomgaSearchFilters(r.Context(), &filters); err != nil {
		s.writeDBError(w, r, err)
		return
	}
	firstSort, sorts := querySorts(r)
	var fallback database.SearchFallbackInfo
	items, total, err := s.store.SeriesPage(r.Context(), database.SeriesQuery{
		Search:           filters.Search,
		LibraryIDs:       filters.LibraryIDs,
		CollectionIDs:    filters.CollectionIDs,
		ReadStatus:       filters.ReadStatuses,
		Statuses:         filters.Statuses,
		Genres:           filters.Genres,
		Tags:             filters.Tags,
		IncludeAllGenres: exactListQuery(r, "genre_all"),
		IncludeAllTags:   exactListQuery(r, "tag_all"),
		ExcludeGenres:    exactListQuery(r, "exclude_genre"),
		ExcludeTags:      exactListQuery(r, "exclude_tag"),
		Publishers:       filters.Publishers,
		Authors:          filters.Authors,
		Languages:        filters.Languages,
		ScrapeStatus:     strings.TrimSpace(r.URL.Query().Get("scrape_status")),
		GroupBangumi:     group,
		NSFWMode:         nsfwMode,
		OneShot:          filters.OneShot,
		Filter:           filters.Filter,
		Empty:            filters.Empty,
		Page:             page,
		Size:             size,
		Unpaged:          unpaged,
		Sort:             firstSort,
		Sorts:            sorts,
		SearchFallback:   &fallback,
	})
	if err != nil {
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
	writeJSON(w, 200, resp)
}

func (s *Server) komgaSeriesNew(w http.ResponseWriter, r *http.Request) {
	s.serveKomgaSeriesDashboard(w, r, "createdDate,desc")
}

func (s *Server) komgaSeriesUpdated(w http.ResponseWriter, r *http.Request) {
	s.serveKomgaSeriesDashboard(w, r, "lastModifiedDate,desc")
}

func (s *Server) serveKomgaSeriesDashboard(w http.ResponseWriter, r *http.Request, defaultSort string) {
	page := max(0, intQuery(r, "page", 0))
	size := database.ClampSeriesPageSize(intQuery(r, "size", 20))
	unpaged := isUnpagedQuery(r)
	empty := queryBoolIsTrueOrInvalid(r, "deleted")
	libIDs, err := s.resolveOptionalLibraryIDs(r.Context(), listQuery(r, "library_id"))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	items, total, err := s.store.SeriesPage(r.Context(), database.SeriesQuery{
		LibraryIDs: libIDs,
		OneShot:    boolQuery(r, "oneshot"),
		Empty:      empty,
		Page:       page,
		Size:       size,
		Unpaged:    unpaged,
		Sort:       defaultSort,
	})
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	out, err := s.seriesDTOs(r, items)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, makePage(out, page, size, total, unpaged))
}

func (s *Server) komgaBooksOnDeck(w http.ResponseWriter, r *http.Request) {
	page := max(0, intQuery(r, "page", 0))
	size := database.ClampSeriesPageSize(intQuery(r, "size", 20))
	unpaged := isUnpagedQuery(r)
	if queryBoolIsTrueOrInvalid(r, "deleted") {
		writeJSON(w, http.StatusOK, makePage([]any{}, page, size, 0, unpaged))
		return
	}
	libIDs, err := s.resolveOptionalLibraryIDs(r.Context(), listQuery(r, "library_id"))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	items, total, err := s.store.OnDeckBooks(r.Context(), database.OnDeckQuery{
		LibraryIDs: libIDs,
		Page:       page,
		Size:       size,
		Unpaged:    unpaged,
	})
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	out, err := s.bookDTOs(r, items)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, makePage(out, page, size, total, unpaged))
}

func (s *Server) komgaSeriesByID(w http.ResponseWriter, r *http.Request) {
	item, err := s.store.SeriesByID(r.Context(), chi.URLParam(r, "seriesID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, 404, "NOT_FOUND", "Series not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	progress, err := s.store.SeriesReadProgress(r.Context(), item.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	meta, err := s.store.SeriesMetadataByID(r.Context(), item)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	booksMeta, err := s.store.SeriesBooksMetadataByID(r.Context(), item.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	w.Header().Set("X-FK115-Reading-Direction-Explicit", "1")
	writeJSON(w, 200, seriesDTOFull(item, progress, meta, booksMeta, s.publicLibraryID(r.Context(), item.LibraryID)))
}

func (s *Server) patchKomgaSeriesMetadata(w http.ResponseWriter, r *http.Request) {
	item, err := s.store.SeriesByID(r.Context(), chi.URLParam(r, "seriesID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	var patch struct {
		database.SeriesMetadataPatch
		ReadingDirection json.RawMessage `json:"readingDirection"`
	}
	err = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&patch)
	if err == nil && patch.ReadingDirection != nil {
		// JSON null leaves the string empty, which is the stored unset direction.
		patch.SeriesMetadataPatch.ReadingDirection = new(string)
		err = json.Unmarshal(patch.ReadingDirection, patch.SeriesMetadataPatch.ReadingDirection)
	}
	if err != nil {
		if writeMaxBytesError(w, err) {
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	updatedMeta, err := s.store.PatchSeriesMetadata(r.Context(), item, patch.SeriesMetadataPatch)
	if err != nil {
		if errors.Is(err, database.ErrBookBangumiNSFWConflict) {
			writeError(w, http.StatusConflict, "BANGUMI_NSFW_CONFLICT", "请先清除手工绑定的 NSFW 单卷，再将所属系列锁定为非 NSFW。")
		} else {
			s.writeDBError(w, r, err)
		}
		return
	}
	s.publishMetadataChangedEvent(r.Context(), item.LibraryID, item.ID, "", updatedMeta.IsNSFW)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) markKomgaSeriesRead(w http.ResponseWriter, r *http.Request) {
	series, err := s.store.SeriesByID(r.Context(), chi.URLParam(r, "seriesID"))
	if err != nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
		return
	}
	if err := s.store.MarkSeriesCompleted(r.Context(), series.ID); err != nil {
		s.writeDBError(w, r, err)
		return
	}
	userID := database.UserIDFromContext(r.Context())
	s.sse.PublishForUser(userID, "ReadProgressSeriesChanged", map[string]any{
		"seriesId": series.PublicID(),
		"userId":   userID,
	})
	if s.bangumi != nil {
		s.bangumi.NotifySeriesMarkedCompletedForUser(userID, series.ID)
	}
	s.triggerKoboAutoPreconvertForUser(userID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteKomgaSeriesReadProgress(w http.ResponseWriter, r *http.Request) {
	series, err := s.store.SeriesByID(r.Context(), chi.URLParam(r, "seriesID"))
	if err != nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
		return
	}
	if err := s.store.DeleteSeriesReadProgress(r.Context(), series.ID); err != nil {
		s.writeDBError(w, r, err)
		return
	}
	userID := database.UserIDFromContext(r.Context())
	if s.bangumi != nil {
		s.bangumi.ClearSeriesMarkedCompletedForUser(userID, series.ID)
	}
	s.sse.PublishForUser(userID, "ReadProgressSeriesDeleted", map[string]any{
		"seriesId": series.PublicID(),
		"userId":   userID,
	})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) komgaGenres(w http.ResponseWriter, r *http.Request) {
	libIDs, err := s.resolveOptionalLibraryIDs(r.Context(), listQuery(r, "library_id"))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	items, err := s.store.Genres(r.Context(), libIDs)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) komgaTags(w http.ResponseWriter, r *http.Request) {
	libIDs, err := s.resolveOptionalLibraryIDs(r.Context(), listQuery(r, "library_id"))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	items, err := s.store.Tags(r.Context(), libIDs)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) komgaBookTags(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ctx := r.Context()
	libIDs, err := s.resolveOptionalLibraryIDs(ctx, listQuery(r, "library_id"))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	seriesID := strings.TrimSpace(q.Get("series_id"))
	if seriesID != "" {
		if resolved, rErr := s.store.ResolveSeriesID(ctx, seriesID); rErr == nil {
			seriesID = resolved
		} else if !errors.Is(rErr, sql.ErrNoRows) {
			s.writeDBError(w, r, rErr)
			return
		}
	}
	readListID := strings.TrimSpace(q.Get("readlist_id"))
	if readListID != "" {
		if resolved, rErr := s.store.ResolveReadListID(ctx, readListID); rErr == nil {
			readListID = resolved
		} else if !errors.Is(rErr, sql.ErrNoRows) {
			s.writeDBError(w, r, rErr)
			return
		}
	}
	items, err := s.store.BookTags(
		ctx,
		libIDs,
		seriesID,
		readListID,
	)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) komgaPublishers(w http.ResponseWriter, r *http.Request) {
	libIDs, err := s.resolveOptionalLibraryIDs(r.Context(), listQuery(r, "library_id"))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	items, err := s.store.Publishers(r.Context(), libIDs)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) komgaAuthors(w http.ResponseWriter, r *http.Request) {
	libIDs, err := s.resolveOptionalLibraryIDs(r.Context(), listQuery(r, "library_id"))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	items, err := s.store.Authors(
		r.Context(),
		libIDs,
		r.URL.Query().Get("search"),
		r.URL.Query().Get("role"),
	)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("unpaged")), "false") || r.URL.Query().Get("page") != "" {
		page := max(0, intQuery(r, "page", 0))
		size := intQuery(r, "size", 50)
		if size <= 0 {
			size = 50
		} else if size > 500 {
			size = 500
		}
		start := min(min(page, math.MaxInt/size)*size, len(items))
		end := min(start+size, len(items))
		writeJSON(w, http.StatusOK, makePage(items[start:end], page, size, int64(len(items)), false))
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) komgaAuthorNames(w http.ResponseWriter, r *http.Request) {
	libIDs, err := s.resolveOptionalLibraryIDs(r.Context(), listQuery(r, "library_id"))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	items, err := s.store.Authors(r.Context(), libIDs, r.URL.Query().Get("search"), "")
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	seen := map[string]bool{}
	names := make([]string, 0, len(items))
	for _, a := range items {
		if !seen[a.Name] {
			seen[a.Name] = true
			names = append(names, a.Name)
		}
	}
	writeJSON(w, http.StatusOK, names)
}

func (s *Server) komgaSeriesBooks(w http.ResponseWriter, r *http.Request) {
	series, err := s.store.SeriesByID(r.Context(), chi.URLParam(r, "seriesID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	s.komgaBookPage(w, r, series.ID)
}

func (s *Server) komgaBooks(w http.ResponseWriter, r *http.Request) {
	s.komgaBookPage(w, r, "")
}

func (s *Server) komgaBookPage(w http.ResponseWriter, r *http.Request, seriesID string) {
	page := max(0, intQuery(r, "page", 0))
	size := database.ClampBookPageSize(intQuery(r, "size", 20))
	unpaged := isUnpagedQuery(r)
	filters := legacyKomgaFilters(r, "books")
	if err := s.resolveKomgaSearchFilters(r.Context(), &filters); err != nil {
		s.writeDBError(w, r, err)
		return
	}
	firstSort, sorts := querySorts(r)
	var fallback database.SearchFallbackInfo
	items, total, err := s.store.BooksPage(r.Context(), database.BookQuery{
		Search:             filters.Search,
		LibraryIDs:         filters.LibraryIDs,
		ReadListIDs:        filters.ReadListIDs,
		ReadStatus:         filters.ReadStatuses,
		Tags:               filters.Tags,
		Authors:            filters.Authors,
		SeriesID:           seriesID,
		DirectSeriesAccess: seriesID != "",
		OneShot:            filters.OneShot,
		Filter:             filters.Filter,
		Empty:              filters.Empty,
		Page:               page,
		Size:               size,
		Unpaged:            unpaged,
		Sort:               firstSort,
		Sorts:              sorts,
		SearchFallback:     &fallback,
	})
	if err != nil {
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
	writeJSON(w, 200, resp)
}

func (s *Server) komgaBookByID(w http.ResponseWriter, r *http.Request) {
	book, err := s.store.BookByID(r.Context(), chi.URLParam(r, "bookID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, 404, "NOT_FOUND", "Book not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	series, err := s.store.SeriesByID(r.Context(), book.SeriesID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	seriesMeta, _ := s.store.SeriesMetadataByID(r.Context(), series)
	progress, ok, err := s.store.BookReadProgress(r.Context(), book.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	bookMeta, _, err := s.store.BookMetadataByID(r.Context(), book.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	dto := bookDTOWithLibraryPublicID(book, series, s.publicLibraryID(r.Context(), book.LibraryID), seriesMeta, progress, ok, bookMeta)
	if dir := bookReadingDirectionHint(book); dir != "" {
		w.Header().Set("X-FK115-Reading-Direction", dir)
	}
	if r.Header.Get("X-FK115-Reader-Boot") == "1" {
		// The scoped book and series above authorize this lookup. Match the
		// series book order so the seeded reader can keep its existing URLs.
		var order int
		err := s.store.DB().QueryRowContext(r.Context(), `
SELECT count(*)+1 FROM books
WHERE series_id=? AND library_id=?
AND (effective_number_sort, name COLLATE NOCASE, id) < (?, ?, ?)`,
			book.SeriesID, book.LibraryID, book.NumberSort, book.Name, book.ID,
		).Scan(&order)
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		dto["readerSourceOrder"] = order
	}
	writeJSON(w, 200, dto)
}

func (s *Server) seriesDTOs(r *http.Request, items []database.Series) ([]any, error) {
	out := make([]any, 0, len(items))
	if len(items) == 0 {
		return out, nil
	}
	ids := make([]string, len(items))
	for i, item := range items {
		ids[i] = item.ID
	}
	progressMap, err := s.store.SeriesReadProgresses(r.Context(), ids)
	if err != nil {
		return nil, err
	}
	metaMap, err := s.store.SeriesMetadatas(r.Context(), items)
	if err != nil {
		return nil, err
	}
	booksMeta, err := s.store.SeriesBooksMetadataMap(r.Context(), ids)
	if err != nil {
		return nil, err
	}
	libMap := s.libraryPublicIDMap(r.Context())
	for _, item := range items {
		progress := progressMap[item.ID]
		meta := metaMap[item.ID]
		out = append(out, seriesDTOFull(item, progress, meta, booksMeta[item.ID], publicIDOr(libMap, item.LibraryID)))
	}
	return out, nil
}

func (s *Server) bookDTOs(r *http.Request, items []database.Book) ([]any, error) {
	out := make([]any, 0, len(items))
	if len(items) == 0 {
		return out, nil
	}
	bookIDs := make([]string, 0, len(items))
	seriesIDs := make([]string, 0, len(items))
	for _, item := range items {
		bookIDs = append(bookIDs, item.ID)
		seriesIDs = append(seriesIDs, item.SeriesID)
	}
	progresses, err := s.store.BookReadProgresses(r.Context(), bookIDs)
	if err != nil {
		return nil, err
	}
	bookMetas, err := s.store.BookMetadataMap(r.Context(), bookIDs)
	if err != nil {
		return nil, err
	}
	seriesMap, err := s.store.SeriesByIDs(r.Context(), seriesIDs)
	if err != nil {
		return nil, err
	}
	seriesSlice := make([]database.Series, 0, len(seriesMap))
	for _, sr := range seriesMap {
		seriesSlice = append(seriesSlice, sr)
	}
	for _, id := range seriesIDs {
		if _, ok := seriesMap[id]; ok {
			continue
		}
		series, err := s.store.SeriesByID(r.Context(), id)
		if err != nil {
			return nil, err
		}
		seriesMap[id] = series
		seriesSlice = append(seriesSlice, series)
	}
	metaMap, err := s.store.SeriesMetadatas(r.Context(), seriesSlice)
	if err != nil {
		return nil, err
	}
	libMap := s.libraryPublicIDMap(r.Context())
	for _, item := range items {
		series := seriesMap[item.SeriesID]
		meta := metaMap[series.ID]
		progress, hasProg := progresses[item.ID]
		dto := bookDTOWithLibraryPublicID(item, series, publicIDOr(libMap, item.LibraryID), meta, progress, hasProg, bookMetas[item.ID])
		out = append(out, dto)
	}
	return out, nil
}

func (s *Server) komgaBookNext(w http.ResponseWriter, r *http.Request) {
	s.komgaBookSibling(w, r, true)
}

func (s *Server) komgaBookPrevious(w http.ResponseWriter, r *http.Request) {
	s.komgaBookSibling(w, r, false)
}

func (s *Server) komgaBookSibling(w http.ResponseWriter, r *http.Request, next bool) {
	book, err := s.store.BookByID(r.Context(), chi.URLParam(r, "bookID"))
	if err != nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
		return
	}
	var sibling database.Book
	if next {
		sibling, err = s.store.NextBookInSeries(r.Context(), book)
	} else {
		sibling, err = s.store.PreviousBookInSeries(r.Context(), book)
	}
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Sibling book not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	series, err := s.store.SeriesByID(r.Context(), sibling.SeriesID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	seriesMeta, _ := s.store.SeriesMetadataByID(r.Context(), series)
	progress, ok, err := s.store.BookReadProgress(r.Context(), sibling.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	bookMeta, _, err := s.store.BookMetadataByID(r.Context(), sibling.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	dto := bookDTOWithLibraryPublicID(sibling, series, s.publicLibraryID(r.Context(), sibling.LibraryID), seriesMeta, progress, ok, bookMeta)
	writeJSON(w, http.StatusOK, dto)
}

func (s *Server) komgaBookReadProgress(w http.ResponseWriter, r *http.Request) {
	book, err := s.store.BookByID(r.Context(), chi.URLParam(r, "bookID"))
	if err != nil {
		writeError(w, 404, "NOT_FOUND", "Book not found.")
		return
	}
	progress, ok, err := s.store.BookReadProgress(r.Context(), book.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	if !ok {
		writeJSON(w, 200, nil)
		return
	}
	writeJSON(w, 200, bookReadProgressDTO(progress))
}

func (s *Server) deleteKomgaBookReadProgress(w http.ResponseWriter, r *http.Request) {
	ctx, ok := bookProgressWriteContext(w, r)
	if !ok {
		return
	}
	book, err := s.store.BookByID(ctx, chi.URLParam(r, "bookID"))
	if err != nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
		return
	}
	if err := s.store.DeleteBookReadProgress(ctx, book.ID); errors.Is(err, database.ErrStaleBookProgressWrite) {
		w.Header().Set("X-FK115-Progress-Stale", "1")
		w.WriteHeader(http.StatusNoContent)
		return
	} else if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	userID := database.UserIDFromContext(ctx)
	s.sse.PublishForUser(userID, "ReadProgressDeleted", map[string]any{
		"bookId": book.PublicID(),
		"userId": userID,
	})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) patchKomgaBookReadProgress(w http.ResponseWriter, r *http.Request) {
	ctx, ok := bookProgressWriteContext(w, r)
	if !ok {
		return
	}
	var request struct {
		Completed *bool `json:"completed"`
		Page      *int  `json:"page"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		if writeMaxBytesError(w, err) {
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	s.applyKomgaBookReadProgress(ctx, w, r, chi.URLParam(r, "bookID"), request.Completed, request.Page)
}

const maxBeaconProgressBodyBytes = 16 << 10

func (s *Server) postKomgaBookReadProgressBeacon(w http.ResponseWriter, r *http.Request) {
	// Lock 1: Same-origin CSRF check (blocks cross-site form/sendBeacon forgery).
	if !s.checkSameOriginCSRF(r) {
		writeError(w, http.StatusForbidden, "CSRF_REJECTED", "Cross-origin request rejected.")
		return
	}
	// Lock 2: Mandatory ?u=<uid> user-context lock (prevents cross-account writes).
	principal, ok := s.currentPrincipal(r)
	expectedUID := strings.TrimSpace(r.URL.Query().Get("u"))
	if !ok || expectedUID == "" || expectedUID != principal.UserID {
		writeError(w, http.StatusConflict, "USER_CONTEXT_MISMATCH", "Active session user changed; please reload.")
		return
	}
	// Accept JSON body under application/json or text/plain;charset=UTF-8 (sendBeacon default).
	var request struct {
		Completed         *bool  `json:"completed"`
		Page              *int   `json:"page"`
		WriterID          string `json:"writerId"`
		Sequence          *int64 `json:"sequence"`
		BaselineUpdatedAt string `json:"baselineUpdatedAt,omitempty"`
		ClientUpdatedAt   string `json:"clientUpdatedAt,omitempty"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBeaconProgressBodyBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "Beacon payload too large.")
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "Invalid read progress beacon payload.")
		return
	}
	// Lock 3: Mandatory monotonic write ordering via JSON writerId (32 lowercase hex) + sequence > 0.
	if request.Sequence == nil {
		writeError(w, http.StatusBadRequest, "INVALID_PROGRESS", "writerId and positive sequence are required.")
		return
	}
	writer, seq, valid := parseBookProgressOrder(request.WriterID, *request.Sequence)
	if !valid || writer != request.WriterID {
		writeError(w, http.StatusBadRequest, "INVALID_PROGRESS", "Invalid reader write order.")
		return
	}
	ctx := database.WithBookProgressOrder(r.Context(), writer, seq)
	ctx, ok = attachBookProgressTimestamps(ctx, w, request.BaselineUpdatedAt, request.ClientUpdatedAt)
	if !ok {
		return
	}
	s.applyKomgaBookReadProgress(ctx, w, r, chi.URLParam(r, "bookID"), request.Completed, request.Page)
}

func (s *Server) applyKomgaBookReadProgress(ctx context.Context, w http.ResponseWriter, r *http.Request, bookID string, completed *bool, page *int) {
	book, err := s.store.BookByID(ctx, bookID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, 404, "NOT_FOUND", "Book not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	if completed == nil && page == nil {
		writeError(w, http.StatusBadRequest, "INVALID_PROGRESS", "completed or page is required.")
		return
	}
	if page != nil && *page < 1 {
		writeError(w, http.StatusBadRequest, "INVALID_PROGRESS", "page must be greater than zero.")
		return
	}
	// Keep omitted fields distinct so the store can infer progress from the saved page count.
	res, err := s.store.UpdateBookReadProgressWithResult(ctx, book, completed, page)
	if errors.Is(err, database.ErrStaleBookProgressWrite) {
		w.Header().Set("X-FK115-Progress-Stale", "1")
		w.WriteHeader(http.StatusNoContent)
		return
	} else if err != nil {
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

func parseBookProgressOrder(rawWriter string, sequence int64) (string, int64, bool) {
	writer := strings.TrimSpace(rawWriter)
	if len(writer) != 32 || sequence < 1 {
		return "", 0, false
	}
	if _, err := hex.DecodeString(writer); err != nil {
		return "", 0, false
	}
	return strings.ToLower(writer), sequence, true
}

func bookProgressWriteContext(w http.ResponseWriter, r *http.Request) (context.Context, bool) {
	ctx := r.Context()
	if header := r.Header.Get("X-FK115-Progress-Order"); header != "" {
		writer, sequenceText, _ := strings.Cut(header, ":")
		sequence, err := strconv.ParseInt(sequenceText, 10, 64)
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_PROGRESS", "Invalid reader write order.")
			return ctx, false
		}
		normalizedWriter, seq, ok := parseBookProgressOrder(writer, sequence)
		if !ok {
			writeError(w, http.StatusBadRequest, "INVALID_PROGRESS", "Invalid reader write order.")
			return ctx, false
		}
		ctx = database.WithBookProgressOrder(ctx, normalizedWriter, seq)
	}
	return attachBookProgressTimestamps(
		ctx,
		w,
		r.Header.Get("X-FK115-Progress-Baseline-Updated-At"),
		r.Header.Get("X-FK115-Progress-Client-Updated-At"),
	)
}

func attachBookProgressTimestamps(ctx context.Context, w http.ResponseWriter, rawBaseline, rawUpdatedAt string) (context.Context, bool) {
	if rawBaseline = strings.TrimSpace(rawBaseline); rawBaseline != "" {
		parsed, err := time.Parse(time.RFC3339Nano, rawBaseline)
		if err != nil {
			parsed, err = time.Parse(time.RFC3339, rawBaseline)
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_PROGRESS", "Invalid baseline progress timestamp.")
			return ctx, false
		}
		ctx = database.WithBookProgressBaselineUpdatedAt(ctx, parsed)
	}
	if rawUpdatedAt = strings.TrimSpace(rawUpdatedAt); rawUpdatedAt != "" {
		parsed, err := time.Parse(time.RFC3339Nano, rawUpdatedAt)
		if err != nil {
			parsed, err = time.Parse(time.RFC3339, rawUpdatedAt)
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_PROGRESS", "Invalid client progress timestamp.")
			return ctx, false
		}
		ctx = database.WithBookProgressClientUpdatedAt(ctx, parsed)
	}
	return ctx, true
}

func (s *Server) komgaBookFile(w http.ResponseWriter, r *http.Request) {
	book, err := s.store.BookByID(r.Context(), chi.URLParam(r, "bookID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	if lib, lErr := s.store.LibraryBasic(r.Context(), book.LibraryID); lErr == nil && lib.Caps().IsVirtualRemoteMount {
		downloadName := strings.TrimSpace(book.Name)
		contentType := archive.FileMediaType(downloadName)
		if !lib.Caps().SupportsUpstreamPasswordProxy {
			if downloadName == "" {
				downloadName = "chapter.cbz"
			} else if !strings.HasSuffix(strings.ToLower(downloadName), ".cbz") {
				downloadName += ".cbz"
			}
			contentType = "application/vnd.comicbook+zip"
		}
		if r.Method == http.MethodHead {
			// HEAD /file on virtual books returns metadata headers with zero upstream page fetches.
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Set("Content-Type", contentType)
			w.Header().Set("Content-Disposition", formatAttachmentDisposition(downloadName))
			if lib.Caps().SupportsUpstreamPasswordProxy && book.Size > 0 {
				w.Header().Set("Content-Length", strconv.FormatInt(book.Size, 10))
			}
			modTime := book.UpdatedAt.UTC()
			if book.FileModifiedAt != nil && !book.FileModifiedAt.IsZero() {
				modTime = book.FileModifiedAt.UTC()
			}
			if !modTime.IsZero() {
				w.Header().Set("Last-Modified", modTime.Format(http.TimeFormat))
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		if s.archive == nil {
			writeError(w, http.StatusServiceUnavailable, "REMOTE_READ_FAILED", "Archive service is not initialized.")
			return
		}
		stream, sErr := s.archive.OpenVirtualBookStream(database.WithOptionalCacheWrites(r.Context(), s.logger), book)
		if sErr != nil {
			if errors.Is(sErr, sql.ErrNoRows) || errors.Is(sErr, os.ErrNotExist) {
				writeError(w, http.StatusNotFound, "NOT_FOUND", "Book file not found.")
				return
			}
			s.archiveErrorForBookModel(r.Context(), w, book, sErr)
			return
		}
		defer stream.Body.Close()
		if stream.FileName != "" {
			downloadName = stream.FileName
		}
		if stream.ContentType != "" {
			contentType = stream.ContentType
		}
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Disposition", formatAttachmentDisposition(downloadName))
		if stream.Size >= 0 {
			w.Header().Set("Content-Length", strconv.FormatInt(stream.Size, 10))
		}
		if !stream.ModTime.IsZero() {
			w.Header().Set("Last-Modified", stream.ModTime.UTC().Format(http.TimeFormat))
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.Copy(w, stream.Body)
		return
	}
	if s.archive == nil {
		writeError(w, http.StatusServiceUnavailable, "REMOTE_READ_FAILED", "Archive service is not initialized.")
		return
	}
	reader, _, modTime, closer, err := s.archive.OpenBookStream(database.WithOptionalCacheWrites(r.Context(), s.logger), book)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, os.ErrNotExist) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Book file not found.")
			return
		}
		s.archiveErrorForBookModel(r.Context(), w, book, err)
		return
	}
	defer closer.Close()
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", archive.FileMediaType(book.Name))
	w.Header().Set("Content-Disposition", formatAttachmentDisposition(book.Name))
	http.ServeContent(w, r, book.Name, modTime, reader)
}

func (s *Server) komgaPages(w http.ResponseWriter, r *http.Request) {
	book, err := s.store.BookByID(r.Context(), chi.URLParam(r, "bookID"))
	if err != nil {
		writeError(w, 404, "NOT_FOUND", "Book not found.")
		return
	}
	wasCold := book.PageCount == 0
	pages, err := s.archive.ListPages(database.WithOptionalCacheWrites(r.Context(), s.logger), book)
	if err != nil {
		s.archiveErrorForBookModel(r.Context(), w, book, err)
		return
	}
	if wasCold && len(pages) > 0 {
		// Emit lightweight BookChanged SSE only after explicit /pages lazy indexing succeeds
		// (never on browse/list/HEAD paths, preserving zero-implicit-unpack).
		s.publishBookChangedForBook(r.Context(), book)
	}
	if archive.IsEPUB(book.Name) {
		dir := bookReadingDirectionHint(book)
		if dir == "" {
			if fresh, fErr := s.store.BookByID(r.Context(), book.ID); fErr == nil {
				dir = bookReadingDirectionHint(fresh)
			}
		}
		if dir != "" {
			w.Header().Set("X-FK115-Reading-Direction", dir)
		}
	}
	out := make([]map[string]any, 0, len(pages))
	for _, page := range pages {
		out = append(out, map[string]any{
			"number": page.Number, "fileName": page.Name, "mediaType": page.MimeType,
			"width": nil, "height": nil, "sizeBytes": page.UncompressedSize,
			"size": formatBytes(int64(page.UncompressedSize)),
		})
	}
	writeJSON(w, 200, out)
}

func (s *Server) komgaBookLoadStatus(w http.ResponseWriter, r *http.Request) {
	book, err := s.store.BookByID(r.Context(), chi.URLParam(r, "bookID"))
	if err != nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
		return
	}
	pageNum := intQuery(r, "page", 0)
	if pageNum < 0 {
		pageNum = 0
	}
	w.Header().Set("Cache-Control", "no-store")
	if s.archive == nil {
		writeJSON(w, http.StatusOK, archive.LoadProgress{BookID: book.PublicID(), Stage: "idle"})
		return
	}
	prog := s.archive.LoadStatus(book.ID, pageNum)
	prog.BookID = book.PublicID()
	writeJSON(w, http.StatusOK, prog)
}

func (s *Server) komgaPageImage(w http.ResponseWriter, r *http.Request) {
	s.serveKomgaPageImage(w, r, false)
}

func (s *Server) komgaRawPageImage(w http.ResponseWriter, r *http.Request) {
	s.serveKomgaPageImage(w, r, true)
}

func (s *Server) serveKomgaPageImage(w http.ResponseWriter, r *http.Request, raw bool) {
	book, err := s.store.BookByID(r.Context(), chi.URLParam(r, "bookID"))
	if err != nil {
		writeError(w, 404, "NOT_FOUND", "Book not found.")
		return
	}
	pageNumber, err := strconv.Atoi(chi.URLParam(r, "pageNumber"))
	if err != nil || pageNumber < 1 {
		writeError(w, 400, "INVALID_PAGE", "Page numbers start at 1.")
		return
	}
	page, err := s.archive.ReadPage(database.WithOptionalCacheWrites(r.Context(), s.logger), book, pageNumber)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, 404, "NOT_FOUND", "Page not found.")
			return
		}
		s.archiveErrorForBookModel(r.Context(), w, book, err)
		return
	}
	book = s.refreshCalibratedBook(r.Context(), book)
	if !raw && isEinkOffloadRequest(r) {
		outcome := s.einkOffloadPage(r, book.ID, pageNumber, page.Data)
		if outcome.canceled {
			writeThumbnailCanceled(w, r, context.Canceled)
			return
		}
		if writeThumbnailCanceled(w, r, nil) {
			return
		}
		if err := s.writeEinkOffloadPageResponse(w, r, page.Data, page.Entry.MimeType, outcome); err != nil {
			return
		}
	} else {
		data, mimeType, lowBandwidth := page.Data, page.Entry.MimeType, false
		if !raw && s.useLowBandwidth(r) {
			if resized := s.lowBandwidthPage(r, book.ID, pageNumber, data); resized != nil {
				data, mimeType, lowBandwidth = resized, "image/jpeg", true
			}
		}
		if err := s.writeKomgaPageImage(w, r, raw, data, mimeType, lowBandwidth); err != nil {
			return
		}
	}
	s.thumbs.MaybeGenerate(book, pageNumber, page.Data)
	if isExplicitPagePrefetch(r) ||
		r.URL.Query().Get("updateProgress") == "0" ||
		strings.TrimSpace(r.Header.Get(HeaderMAMountChain)) != "" {
		return
	}
	if err := s.store.RecordBookPageProgress(r.Context(), book, pageNumber, page.TotalPages); err != nil {
		s.logger.Warn("record inferred page progress", "error", err, "sqlite_code", database.SQLiteErrorCode(err), "book_id", book.ID)
	}
	s.archive.Prefetch(book, pageNumber, int(s.store.Int64Setting(r.Context(), "page_prefetch_count", 2)))
	s.archive.PrefetchNextVolumeIndex(book, pageNumber, page.TotalPages)
}

func (s *Server) refreshCalibratedBook(ctx context.Context, book database.Book) database.Book {
	if book.Size <= 0 || book.NeedSizeCalibration {
		if refreshed, err := s.store.BookByIDAny(ctx, book.ID); err == nil && refreshed.Size > 0 {
			return refreshed
		}
	}
	return book
}

func (s *Server) writeKomgaPageImage(w http.ResponseWriter, r *http.Request, raw bool, data []byte, mimeType string, lowBandwidth bool) error {
	principal, _ := s.currentPrincipal(r)
	uid := r.URL.Query().Get("u")
	if raw || uid == "" || uid != principal.UserID {
		return writePageImage(w, data, mimeType, lowBandwidth)
	}
	variant := ""
	if lowBandwidth {
		w.Header().Set("X-FK115-Low-Bandwidth", "1")
		variant = "-lowbw"
	}
	etag := `"` + pageDigest(data) + variant + `"`
	writePrivateAuthVary(w, r, principal)
	if len(w.Header().Values("Set-Cookie")) > 0 {
		w.Header().Set("Cache-Control", "private, no-store")
	} else {
		w.Header().Set("Cache-Control", "private, max-age=3600")
	}
	w.Header().Set("ETag", etag)
	if matchesETag(r, etag, false) {
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, err := w.Write(data)
	return err
}

func (s *Server) patchKomgaBookMetadata(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	book, err := s.store.BookByID(ctx, chi.URLParam(r, "bookID"))
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
		return
	}
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	var patch database.BookMetadataPatch
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&patch); err != nil {
		if writeMaxBytesError(w, err) {
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	if err := s.store.PatchBookMetadata(ctx, book.ID, patch); errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
		return
	} else if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	var seriesNSFW, bookNSFW int
	_ = s.store.DB().QueryRowContext(ctx, `
SELECT coalesce(sm.is_nsfw, 0), coalesce(bm.bgm_is_nsfw, 0)
FROM books b
LEFT JOIN series_metadata sm ON sm.series_id = b.series_id
LEFT JOIN book_metadata bm ON bm.book_id = b.id
WHERE b.id = ?`, book.ID).Scan(&seriesNSFW, &bookNSFW)
	s.publishMetadataChangedEvent(ctx, book.LibraryID, book.SeriesID, book.PublicID(), seriesNSFW != 0 || bookNSFW != 0)
	w.WriteHeader(http.StatusNoContent)
}

func writeThumbnailCanceled(w http.ResponseWriter, r *http.Request, err error) bool {
	if errors.Is(err, context.Canceled) || (r != nil && errors.Is(r.Context().Err(), context.Canceled)) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.WriteHeader(499)
		return true
	}
	if r != nil && errors.Is(r.Context().Err(), context.DeadlineExceeded) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.WriteHeader(http.StatusGatewayTimeout)
		return true
	}
	if r != nil && r.Context().Err() != nil {
		w.Header().Set("Cache-Control", "private, no-store")
		w.WriteHeader(499)
		return true
	}
	return false
}

func writeBookCover(w http.ResponseWriter, r *http.Request, data thumbnail.Data) {
	w.Header().Set("Content-Type", data.MediaType)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(data.Bytes)))
	if r != nil && r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write(data.Bytes)
}

func writePrivateAuthVary(w http.ResponseWriter, r *http.Request, principal authPrincipal) {
	// Starting in Chromium 160, naming Authorization in Vary forces network
	// revalidation on every HTTP cache lookup (ignoring fresh max-age and
	// rejecting only-if-cached), even for Cookie-authenticated browser sessions
	// that never send Authorization. Because session cookies / X-Auth-Token take
	// precedence over Authorization in authenticateRequest and cacheable image
	// URLs are user-scoped via ?u=<principal.UserID>, omit Authorization from
	// Vary when authenticated by session without an Authorization header.
	if principal.Method == "session" && strings.TrimSpace(r.Header.Get("Authorization")) == "" {
		w.Header().Add("Vary", "Cookie, X-Auth-Token, X-API-Key, X-FK115-User-Id")
		return
	}
	w.Header().Add("Vary", "Cookie, Authorization, X-Auth-Token, X-API-Key, X-FK115-User-Id")
}

func (s *Server) writeKomgaCover(w http.ResponseWriter, r *http.Request, data thumbnail.Data) {
	principal, _ := s.currentPrincipal(r)
	q := r.URL.Query()
	uid := q.Get("u")
	writePrivateAuthVary(w, r, principal)
	showNSFW := s.store.ShowNSFW(r.Context())
	sum := sha256.Sum256(data.Bytes)
	etag := fmt.Sprintf(`W/"%x-%t"`, sum[:8], showNSFW)
	w.Header().Set("ETag", etag)
	if q.Has("u") && (uid == "" || uid != principal.UserID) {
		writeBookCover(w, r, data)
		return
	}

	cacheControl := "private, no-cache"
	// An NSFW-enabled account can lose permission while its credentials stay the same.
	// Never pair Set-Cookie with max-age caching on cover responses.
	if len(w.Header().Values("Set-Cookie")) > 0 {
		cacheControl = "private, no-store"
	} else if uid != "" && q.Get("v") != "" && !showNSFW {
		cacheControl = "private, max-age=86400, must-revalidate"
	}
	w.Header().Set("Cache-Control", cacheControl)
	if matchesETag(r, etag, false) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", data.MediaType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data.Bytes)))
	if r != nil && r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write(data.Bytes)
}

func (s *Server) emptyPage(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, 200, makePage([]any{}, 0, 20, 0, false))
}

func (s *Server) emptyList(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, 200, []any{})
}

func (s *Server) getSeriesProgress(w http.ResponseWriter, r *http.Request) {
	series, err := s.store.SeriesByID(r.Context(), chi.URLParam(r, "seriesID"))
	if err != nil {
		writeError(w, 404, "NOT_FOUND", "Series not found.")
		return
	}
	progress, err := s.store.SeriesReadProgress(r.Context(), series.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, 200, progress)
}

func (s *Server) putSeriesProgress(w http.ResponseWriter, r *http.Request) {
	series, err := s.store.SeriesByID(r.Context(), chi.URLParam(r, "seriesID"))
	if err != nil {
		writeError(w, 404, "NOT_FOUND", "Series not found.")
		return
	}
	var request struct {
		LastBookNumberSortRead float64 `json:"lastBookNumberSortRead"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		if writeMaxBytesError(w, err) {
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	if request.LastBookNumberSortRead < 0 {
		writeError(w, http.StatusBadRequest, "INVALID_PROGRESS", "lastBookNumberSortRead must be positive or zero.")
		return
	}
	if err := s.store.UpdateSeriesReadProgress(r.Context(), series.ID, request.LastBookNumberSortRead); err != nil {
		s.writeDBError(w, r, err)
		return
	}
	userID := database.UserIDFromContext(r.Context())
	s.sse.PublishForUser(userID, "ReadProgressSeriesChanged", map[string]any{
		"seriesId": series.PublicID(),
		"userId":   userID,
	})
	if request.LastBookNumberSortRead > 0 {
		s.notifyBangumiTracker(r.Context(), series.ID)
		s.triggerKoboAutoPreconvertForUser(userID)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) publishBookChangedForBook(ctx context.Context, book database.Book) {
	if s == nil || s.sse == nil || s.store == nil || book.ID == "" || strings.TrimSpace(book.LibraryID) == "" {
		return
	}
	enabled, libProvider, isUnionMember, found, err := s.store.LibrarySSEAccessInfo(ctx, book.LibraryID)
	if err != nil || !found || !enabled || isUnionMember {
		return
	}
	var isNSFW bool
	var seriesNSFW, bookNSFW int
	if err := s.store.DB().QueryRowContext(ctx, `
SELECT coalesce(sm.is_nsfw, 0), coalesce(bm.bgm_is_nsfw, 0)
FROM books b
LEFT JOIN series_metadata sm ON sm.series_id = b.series_id
LEFT JOIN book_metadata bm ON bm.book_id = b.id
WHERE b.id = ?`, book.ID).Scan(&seriesNSFW, &bookNSFW); err == nil {
		isNSFW = seriesNSFW != 0 || bookNSFW != 0
	}
	payload := map[string]any{
		"bookId":    book.PublicID(),
		"seriesId":  s.publicSeriesID(ctx, book.SeriesID),
		"libraryId": s.publicLibraryID(ctx, book.LibraryID),
	}
	if isNSFW {
		payload["isNsfw"] = true
	}
	s.publishCatalogSSEEvent(ctx, "BookChanged", payload, book.LibraryID, libProvider, isNSFW)
}

func (s *Server) notifyBangumiTracker(ctx context.Context, seriesID string) {
	if s.bangumi != nil && seriesID != "" {
		s.bangumi.NotifyProgressForUser(database.UserIDFromContext(ctx), seriesID)
	}
}

func seriesDTO(item database.Series) map[string]any {
	progress := database.SeriesReadProgress{
		BooksCount:       item.BooksCount,
		BooksUnreadCount: item.BooksCount,
		MaxNumberSort:    float64(item.BooksCount),
	}
	return seriesDTOWithProgress(item, progress)
}

func seriesDTOWithProgress(
	item database.Series,
	progress database.SeriesReadProgress,
) map[string]any {
	return seriesDTOFull(item, progress, database.SeriesMetadata{
		SeriesID:         item.ID,
		Status:           "ONGOING",
		Title:            item.Name,
		TitleSort:        item.Name,
		ReadingDirection: "",
		Genres:           []string{},
		Tags:             []string{},
		Authors:          []database.Author{},
		AlternateTitles:  []database.AlternateTitle{},
		Links:            []database.WebLink{},
		SharingLabels:    []string{},
	}, database.SeriesBooksMetadata{})
}

func seriesDTOFull(
	item database.Series,
	progress database.SeriesReadProgress,
	meta database.SeriesMetadata,
	booksMeta database.SeriesBooksMetadata,
	libraryPublicID ...string,
) map[string]any {
	created, updated := item.CreatedAt.UTC().Format(time.RFC3339), item.UpdatedAt.UTC().Format(time.RFC3339)
	fileModified := updated
	if item.FileModifiedAt != nil {
		fileModified = item.FileModifiedAt.UTC().Format(time.RFC3339)
	}
	displayTitle := strings.TrimSpace(meta.Title)
	if displayTitle == "" {
		displayTitle = item.Name
	}
	titleSort := strings.TrimSpace(meta.TitleSort)
	if titleSort == "" {
		titleSort = displayTitle
	}
	status := meta.Status
	if status == "" {
		status = "ONGOING"
	}
	genres := meta.Genres
	if genres == nil {
		genres = []string{}
	}
	tags := meta.Tags
	if tags == nil {
		tags = []string{}
	}
	bookAuthors := booksMeta.Authors
	if bookAuthors == nil {
		bookAuthors = []database.Author{}
	}
	bookTags := booksMeta.Tags
	if bookTags == nil {
		bookTags = []string{}
	}
	links := meta.Links
	if links == nil {
		links = []database.WebLink{}
	}
	altTitles := meta.AlternateTitles
	if altTitles == nil {
		altTitles = []database.AlternateTitle{}
	}
	sharing := meta.SharingLabels
	if sharing == nil {
		sharing = []string{}
	}
	var releaseDate any
	if booksMeta.ReleaseDate != "" {
		releaseDate = normalizeKomgaReleaseDate(booksMeta.ReleaseDate)
	}
	var ageRating any
	if meta.AgeRating != nil {
		ageRating = *meta.AgeRating
	}
	var totalBookCount any
	if meta.TotalBookCount != nil {
		totalBookCount = *meta.TotalBookCount
	}

	scrapeCandidates := meta.ScrapeCandidates
	if scrapeCandidates == nil {
		scrapeCandidates = []database.ScrapeCandidateSummary{}
	}

	pubLibID := item.LibraryID
	if len(libraryPublicID) > 0 && libraryPublicID[0] != "" {
		pubLibID = libraryPublicID[0]
	}

	return map[string]any{
		"id": item.PublicID(), "libraryId": pubLibID, "name": item.Name, "url": "",
		"created": created, "lastModified": updated, "fileLastModified": fileModified,
		"booksCount":           item.BooksCount,
		"booksReadCount":       progress.BooksReadCount,
		"booksUnreadCount":     progress.BooksUnreadCount,
		"booksInProgressCount": progress.BooksInProgressCount,
		"bgmSubjectId":         meta.BgmSubjectID,
		"bgmScore":             meta.BgmScore,
		"bgmRank":              meta.BgmRank,
		"scrapeStatus":         meta.ScrapeStatus,
		"scrapeCandidates":     scrapeCandidates,
		"coverSource":          meta.CoverSource,
		"isNsfw":               meta.IsNSFW,
		"metadata": map[string]any{
			"status": status, "statusLock": meta.StatusLock,
			"created": created, "lastModified": updated,
			"title": displayTitle, "titleLock": meta.TitleLock,
			"titleSort": titleSort, "titleSortLock": meta.TitleSortLock,
			"summary": meta.Summary, "summaryLock": meta.SummaryLock,
			"readingDirection": meta.ReadingDirection, "readingDirectionLock": meta.ReadingDirLock,
			"publisher": meta.Publisher, "publisherLock": meta.PublisherLock,
			"ageRating": ageRating, "ageRatingLock": meta.AgeRatingLock,
			"language": meta.Language, "languageLock": meta.LanguageLock,
			"genres": genres, "genresLock": meta.GenresLock,
			"tags": tags, "tagsLock": meta.TagsLock,
			"totalBookCount": totalBookCount, "totalBookCountLock": meta.TotalBookCountLock,
			"sharingLabels": sharing, "sharingLabelsLock": meta.SharingLabelsLock,
			"links": links, "linksLock": meta.LinksLock,
			"alternateTitles": altTitles, "alternateTitlesLock": meta.AlternateTitlesLock,
			"isNsfw": meta.IsNSFW, "nsfwLock": meta.NSFWLock,
		},
		"booksMetadata": map[string]any{
			"authors": bookAuthors, "tags": bookTags, "releaseDate": releaseDate,
			"summary": booksMeta.Summary, "summaryNumber": booksMeta.SummaryNumber,
			"created": created, "lastModified": updated,
		},
		"deleted": false, "oneshot": item.EffectiveOneShot(),
	}
}

func bookDTO(item database.Book, series database.Series) map[string]any {
	return bookDTOWithProgress(item, series, database.BookReadProgress{}, false)
}

func bookDTOWithProgress(
	item database.Book,
	series database.Series,
	progress database.BookReadProgress,
	hasProgress bool,
) map[string]any {
	return bookDTOWithProgressAndMeta(item, series, database.SeriesMetadata{}, progress, hasProgress)
}

func bookDTOWithProgressAndMeta(
	item database.Book,
	series database.Series,
	seriesMeta database.SeriesMetadata,
	progress database.BookReadProgress,
	hasProgress bool,
	bookMetas ...database.BookMetadata,
) map[string]any {
	return bookDTOWithLibraryPublicID(item, series, "", seriesMeta, progress, hasProgress, bookMetas...)
}

func bookDTOWithLibraryPublicID(
	item database.Book,
	series database.Series,
	libraryPublicID string,
	seriesMeta database.SeriesMetadata,
	progress database.BookReadProgress,
	hasProgress bool,
	bookMetas ...database.BookMetadata,
) map[string]any {
	var meta database.BookMetadata
	if len(bookMetas) > 0 {
		meta = bookMetas[0]
	}
	createdAt := item.CreatedAt
	if item.FileCreatedAt != nil {
		createdAt = *item.FileCreatedAt
	}
	created, updated := createdAt.UTC().Format(time.RFC3339), item.UpdatedAt.UTC().Format(time.RFC3339)
	fileModified := updated
	if item.FileModifiedAt != nil {
		fileModified = item.FileModifiedAt.UTC().Format(time.RFC3339)
	}
	title := item.Name
	seriesTitle := strings.TrimSpace(seriesMeta.Title)
	if seriesTitle == "" {
		seriesTitle = series.Name
	}
	if meta.HasTitle() {
		title = meta.Title
	}
	authors := seriesMeta.Authors
	if meta.HasAuthors() {
		authors = meta.Authors
	}
	if authors == nil {
		authors = []database.Author{}
	}
	number := strconv.FormatFloat(item.NumberSort, 'f', -1, 64)
	if meta.HasNumber() {
		number = meta.Number
	}
	numberSort := item.NumberSort
	if meta.NumberSort != nil {
		numberSort = *meta.NumberSort
	}
	var releaseDate any
	if meta.HasReleaseDate() {
		releaseDate = normalizeKomgaReleaseDate(meta.ReleaseDate)
	}
	tags := meta.Tags
	if tags == nil {
		tags = []string{}
	}
	links := meta.Links
	if links == nil {
		links = []database.Link{}
	}
	isEPUB := archive.IsEPUB(item.Name)
	epubLayout := bookEPUBLayout(item)
	epubModeOverride := bookEPUBModeOverride(item)
	readingDirHint := bookReadingDirectionHint(item)
	fileDownloadURL := bookEPUBFileDownloadURL(item)

	mediaProfile := "DIVINA"
	epubDivinaCompatible := false
	epubIsKepub := false
	pagesCount := item.PageCount
	if isEPUB {
		epubIsKepub = archive.IsKEPUBFileName(item.Name)
		if epubLayout == database.EPUBLayoutReflow || epubLayout == database.EPUBLayoutDRM {
			mediaProfile = "EPUB"
			epubDivinaCompatible = false
			pagesCount = 0
		} else {
			mediaProfile = "DIVINA"
			epubDivinaCompatible = true
			if epubLayout == database.EPUBLayoutUnknown {
				pagesCount = 0
			}
		}
	} else if archive.IsPDF(item.Name) {
		mediaProfile = "PDF"
	}

	seriesPubID := series.PublicID()
	if seriesPubID == "" {
		seriesPubID = item.SeriesID
	}
	libPubID := libraryPublicID
	if libPubID == "" {
		libPubID = item.LibraryID
	}

	dto := map[string]any{
		"id": item.PublicID(), "seriesId": seriesPubID, "seriesTitle": seriesTitle,
		"libraryId": libPubID, "name": item.Name, "url": "", "number": int(item.NumberSort),
		"created": created, "lastModified": updated, "fileLastModified": fileModified,
		"sizeBytes": item.Size, "size": formatBytes(item.Size), "fileHash": item.SHA1,
		"media": map[string]any{
			"status": "READY", "mediaType": archive.MediaType(item.Name), "pagesCount": pagesCount,
			"comment": "", "mediaProfile": mediaProfile, "epubDivinaCompatible": epubDivinaCompatible, "epubIsKepub": epubIsKepub,
		},
		"metadata": map[string]any{
			"title": title, "titleLock": meta.TitleLock, "summary": meta.Summary, "summaryLock": meta.SummaryLock,
			"number": number, "numberLock": meta.NumberLock, "numberSort": numberSort, "numberSortLock": meta.NumberSortLock,
			"releaseDate": releaseDate, "releaseDateLock": meta.ReleaseDateLock, "authors": authors, "authorsLock": meta.AuthorsLock,
			"tags": tags, "tagsLock": meta.TagsLock, "isbn": meta.ISBN, "isbnLock": meta.ISBNLock,
			"links": links, "linksLock": meta.LinksLock, "created": created, "lastModified": updated,
		},
		"readProgress": func() any {
			if !hasProgress {
				return nil
			}
			return bookReadProgressDTO(progress)
		}(),
		"deleted": false, "oneshot": series.EffectiveOneShot(),
		"epubLayout": epubLayout, "epubModeOverride": epubModeOverride,
		"readingDirectionHint": readingDirHint, "fileDownloadUrl": fileDownloadURL,
	}
	return dto
}

func bookReadProgressDTO(progress database.BookReadProgress) map[string]any {
	page := 1
	if progress.Page != nil && *progress.Page > 0 {
		page = *progress.Page
	}
	ts := progress.UpdatedAt.UTC()
	if progress.ReadDate != nil {
		ts = progress.ReadDate.UTC()
	}
	readDateStr := ts.Format(time.RFC3339Nano)
	lastModStr := progress.UpdatedAt.UTC().Format(time.RFC3339Nano)
	return map[string]any{
		"completed":    progress.Completed,
		"page":         page,
		"readDate":     readDateStr,
		"created":      readDateStr,
		"lastModified": lastModStr,
		"deviceId":     "",
		"deviceName":   "",
	}
}

func formatBytes(value int64) string {
	if value < 1024 {
		return fmt.Sprintf("%d B", value)
	}
	units := []string{"KB", "MB", "GB", "TB"}
	size := float64(value)
	for _, unit := range units {
		size /= 1024
		if size < 1024 || unit == "TB" {
			return fmt.Sprintf("%.1f %s", math.Round(size*10)/10, unit)
		}
	}
	return fmt.Sprintf("%d B", value)
}
