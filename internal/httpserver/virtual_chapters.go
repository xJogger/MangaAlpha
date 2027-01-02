// Virtual chapters REST/Komga routes, first-class vc_id dispatch, collapsed/flattened
// series views, cross-pack sibling navigation, and first-read zero-extra-traffic detection.
// INVARIANT(§5.17)

package httpserver

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/providercap"
)

// ErrVirtualChaptersBatchRunning is returned when a library batch virtual-chapter parse is already active.
var ErrVirtualChaptersBatchRunning = errors.New("virtual chapters parse job is already running for this library")

// VirtualChaptersBatchStatus describes the live or last completed batch parse job for one library.
type VirtualChaptersBatchStatus struct {
	Running         bool    `json:"running"`
	LibraryID       string  `json:"libraryId"`
	Total           int     `json:"total"`
	Done            int     `json:"done"`
	ParsedPacks     int     `json:"parsedPacks"`
	SingleBooks     int     `json:"singleBooks"`
	Failed          int     `json:"failed"`
	CurrentBookName string  `json:"currentBookName"`
	StartedAt       *string `json:"startedAt,omitempty"`
	FinishedAt      *string `json:"finishedAt,omitempty"`
	LastError       string  `json:"lastError,omitempty"`
	Canceled        bool    `json:"canceled,omitempty"`
}

// VirtualChaptersBatchRunner coordinates asynchronous per-library virtual chapter parsing.
type VirtualChaptersBatchRunner interface {
	StartLibraryParse(ctx context.Context, libraryID string, force bool) (VirtualChaptersBatchStatus, error)
	LibraryParseStatus(libraryID string) VirtualChaptersBatchStatus
	CancelLibrary(libraryID string) bool
	Close()
}

// WithVirtualChaptersBatch attaches the application-managed library batch parser.
func (s *Server) WithVirtualChaptersBatch(runner VirtualChaptersBatchRunner) *Server {
	if runner != nil {
		s.vcBatch = runner
	}
	return s
}

func (s *Server) registerVirtualChapterRoutes(r chi.Router) {
	r.With(s.withCatalogRevisionHeader).Get("/books/{bookID}/virtual-chapters", s.komgaBookVirtualChapters)
	r.Post("/books/{bookID}/virtual-chapters/parse", s.komgaParseBookVirtualChapters)
	r.With(s.requireAdmin).Post("/libraries/{libraryId}/virtual-chapters/parse", s.komgaStartLibraryVirtualChaptersParse)
	r.With(s.requireAdmin).Get("/libraries/{libraryId}/virtual-chapters/parse-status", s.komgaLibraryVirtualChaptersParseStatus)
	r.With(s.requireAdmin).Delete("/libraries/{libraryId}/virtual-chapters/parse", s.komgaCancelLibraryVirtualChaptersParse)
}

// NotifyVirtualChaptersProgress broadcasts throttled batch parse status updates to admin SSE clients.
func (s *Server) NotifyVirtualChaptersProgress(status VirtualChaptersBatchStatus) {
	if s == nil || s.sse == nil || s.sse.isClosed() || s.store == nil || strings.TrimSpace(status.LibraryID) == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	pubLibID := s.publicLibraryID(ctx, status.LibraryID)
	payload := status
	payload.LibraryID = pubLibID
	s.PublishAdminProgressSSE(ctx, "vcparse:"+status.LibraryID, "VirtualChaptersParseProgress", payload, !status.Running)
}

func virtualChapterBookDTO(
	vc database.VirtualChapter,
	parent database.Book,
	packCount int,
	series database.Series,
	libraryPublicID string,
	seriesMeta database.SeriesMetadata,
	progress database.BookReadProgress,
	hasProgress bool,
	bookMeta database.BookMetadata,
) map[string]any {
	if packCount < vc.ChapterIndex {
		packCount = max(parent.VirtualChaptersCount, vc.ChapterIndex)
	}
	created := vc.CreatedAt.UTC().Format(time.RFC3339)
	updated := vc.UpdatedAt.UTC().Format(time.RFC3339)
	fileModified := updated
	if parent.FileModifiedAt != nil {
		fileModified = parent.FileModifiedAt.UTC().Format(time.RFC3339)
	}
	seriesTitle := strings.TrimSpace(seriesMeta.Title)
	if seriesTitle == "" {
		seriesTitle = series.Name
	}
	authors := seriesMeta.Authors
	if bookMeta.HasAuthors() {
		authors = bookMeta.Authors
	}
	if authors == nil {
		authors = []database.Author{}
	}
	tags := bookMeta.Tags
	if tags == nil {
		tags = []string{}
	}
	links := bookMeta.Links
	if links == nil {
		links = []database.Link{}
	}
	var releaseDate any
	if bookMeta.HasReleaseDate() {
		releaseDate = normalizeKomgaReleaseDate(bookMeta.ReleaseDate)
	}
	estBytes := estimateVirtualChapterBytes(parent, vc)
	seriesPubID := series.PublicID()
	if seriesPubID == "" {
		seriesPubID = parent.SeriesID
	}
	libPubID := libraryPublicID
	if libPubID == "" {
		libPubID = parent.LibraryID
	}
	numLabel := vc.NumberLabel
	if strings.TrimSpace(numLabel) == "" {
		numLabel = strconv.Itoa(vc.ChapterIndex)
	}
	numSort := vc.NumberSort
	if numSort == 0 {
		numSort = float64(vc.ChapterIndex)
	}
	return map[string]any{
		"id": vc.ID, "seriesId": seriesPubID, "seriesTitle": seriesTitle,
		"libraryId": libPubID, "name": vc.Title, "url": "", "number": vc.ChapterIndex,
		"created": created, "lastModified": updated, "fileLastModified": fileModified,
		"sizeBytes": estBytes, "size": formatBytes(estBytes), "fileHash": "",
		"media": map[string]any{
			"status": "READY", "mediaType": archive.MediaType(parent.Name), "pagesCount": vc.PageCount,
			"comment": "", "mediaProfile": "DIVINA", "epubDivinaCompatible": false, "epubIsKepub": false,
		},
		"metadata": map[string]any{
			"title": vc.Title, "titleLock": false, "summary": "", "summaryLock": false,
			"number": numLabel, "numberLock": false, "numberSort": numSort, "numberSortLock": false,
			"releaseDate": releaseDate, "releaseDateLock": false, "authors": authors, "authorsLock": false,
			"tags": tags, "tagsLock": false, "isbn": "", "isbnLock": false,
			"links": links, "linksLock": false, "created": created, "lastModified": updated,
		},
		"readProgress": func() any {
			if !hasProgress {
				return nil
			}
			return bookReadProgressDTO(progress)
		}(),
		"deleted":              false,
		"oneshot":              series.EffectiveOneShot(),
		"epubLayout":           database.EPUBLayoutUnknown,
		"epubModeOverride":     database.EPUBModeAuto,
		"readingDirectionHint": "",
		"fileDownloadUrl":      "",
		"virtualChapter":       true,
		"parentBookId":         parent.PublicID(),
		"parentBookName":       parent.Name,
		"packChapterIndex":     vc.ChapterIndex,
		"packChapterCount":     packCount,
	}
}

func estimateVirtualChapterBytes(parent database.Book, vc database.VirtualChapter) int64 {
	if parent.Size <= 0 || vc.PageCount <= 0 {
		return 0
	}
	totalPages := max(parent.PageCount, vc.StartPage+vc.PageCount-1)
	if totalPages <= 0 {
		return 0
	}
	return parent.Size * int64(vc.PageCount) / int64(totalPages)
}

func effectiveVirtualPackParseState(book database.Book, isRemoteMount bool) string {
	state := database.NormalizeVirtualChaptersState(book.VirtualChaptersState)
	if state == database.VirtualChaptersStateParsed {
		return database.VirtualChaptersStateParsed
	}
	if state == database.VirtualChaptersStateSingle || isRemoteMount || !archive.CanHaveVirtualChapters(book) {
		return database.VirtualChaptersStateSingle
	}
	return database.VirtualChaptersStateUnparsed
}

func (s *Server) attachCollapsedVirtualPackFields(
	ctx context.Context,
	items []database.Book,
	dtos []any,
) error {
	if len(items) == 0 || len(items) != len(dtos) {
		return nil
	}
	remoteLibCache := make(map[string]bool)
	for _, b := range items {
		if _, seen := remoteLibCache[b.LibraryID]; !seen {
			lib, err := s.store.LibraryBasic(ctx, b.LibraryID)
			remoteLibCache[b.LibraryID] = (err == nil && lib.IsRemoteMount())
		}
	}
	return s.attachCollapsedVirtualPackFieldsWithRemoteMap(ctx, items, dtos, remoteLibCache, false)
}

func (s *Server) attachSeriesDetailVirtualPackFields(
	ctx context.Context,
	items []database.Book,
	dtos []any,
	isRemoteMount bool,
) error {
	if len(items) == 0 || len(items) != len(dtos) {
		return nil
	}
	return s.attachCollapsedVirtualPackFieldsWithRemoteMap(ctx, items, dtos, nil, isRemoteMount)
}

func (s *Server) attachSingleCollapsedVirtualPackFields(
	ctx context.Context,
	book database.Book,
	dto map[string]any,
	isRemoteMount bool,
) {
	if dto == nil {
		return
	}
	_ = s.attachCollapsedVirtualPackFieldsWithRemoteMap(ctx, []database.Book{book}, []any{dto}, nil, isRemoteMount)
}

func (s *Server) enrichStartTargetVirtualPack(
	ctx context.Context,
	target database.Book,
	startTarget map[string]any,
) {
	if startTarget == nil || database.NormalizeVirtualChaptersState(target.VirtualChaptersState) != database.VirtualChaptersStateParsed {
		return
	}
	summaries, err := s.store.VirtualPackSummaries(ctx, []string{target.ID})
	if err != nil {
		return
	}
	if sum, ok := summaries[target.ID]; ok && sum.ResumeChapterID != "" {
		startTarget["virtualResumeChapterId"] = sum.ResumeChapterID
		startTarget["virtualResumeChapterTitle"] = sum.ResumeChapterTitle
	}
}

func (s *Server) attachCollapsedVirtualPackFieldsWithRemoteMap(
	ctx context.Context,
	items []database.Book,
	dtos []any,
	remoteLibCache map[string]bool,
	defaultRemote bool,
) error {
	parsedIDs := make([]string, 0)
	for _, b := range items {
		if database.NormalizeVirtualChaptersState(b.VirtualChaptersState) == database.VirtualChaptersStateParsed {
			parsedIDs = append(parsedIDs, b.ID)
		}
	}
	var summaries map[string]database.VirtualPackSummary
	if len(parsedIDs) > 0 {
		var err error
		summaries, err = s.store.VirtualPackSummaries(ctx, parsedIDs)
		if err != nil {
			return err
		}
	}
	for i, b := range items {
		dto, ok := dtos[i].(map[string]any)
		if !ok {
			continue
		}
		isRemote := defaultRemote
		if remoteLibCache != nil {
			isRemote = remoteLibCache[b.LibraryID]
		}
		state := effectiveVirtualPackParseState(b, isRemote)
		dto["virtualPackParseState"] = state
		if state != database.VirtualChaptersStateParsed {
			continue
		}
		sum := summaries[b.ID]
		chapCount := sum.ChapterCount
		if chapCount == 0 {
			chapCount = b.VirtualChaptersCount
		}
		dto["isVirtualPack"] = true
		dto["virtualChapterCount"] = chapCount
		dto["virtualChaptersReadCount"] = sum.ReadCount
		if sum.ResumeChapterID != "" {
			dto["virtualResumeChapterId"] = sum.ResumeChapterID
			dto["virtualResumeChapterTitle"] = sum.ResumeChapterTitle
		}
	}
	return nil
}

func normalizeSeriesDetailBookProgressDTO(dto map[string]any, bookProgress database.BookReadProgress, hasProgress bool) {
	if !hasProgress {
		return
	}
	progressDTO, ok := dto["readProgress"].(map[string]any)
	if !ok {
		return
	}
	// Match julianday's millisecond rounding, which caps the fraction at .999.
	updated := bookProgress.UpdatedAt.UTC()
	second := updated.Truncate(time.Second)
	fraction := min(updated.Sub(second).Round(time.Millisecond), 999*time.Millisecond)
	progressDTO["lastModified"] = second.Add(fraction).Format(time.RFC3339Nano)
	if !bookProgress.Completed && (bookProgress.Page == nil || *bookProgress.Page <= 0) {
		progressDTO["page"] = 0
	}
}

// komgaSeriesBooksWithVirtualChapters implements both 2A default flattening (no collapseVirtualPacks)
// and 4.1A collapsed physical-pack view (?collapseVirtualPacks=true) with zero implicit unpacking.
func (s *Server) komgaSeriesBooksWithVirtualChapters(w http.ResponseWriter, r *http.Request, series database.Series) {
	ctx := r.Context()
	collapse := isTruthyQueryParam(r.URL.Query().Get("collapseVirtualPacks"))
	if collapse {
		s.serveCollapsedSeriesBooks(w, r, series.ID)
		return
	}
	hasParsed, err := s.store.HasParsedVirtualPacksInSeries(ctx, series.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	if !hasParsed {
		s.komgaBookPage(w, r, series.ID)
		return
	}
	s.serveFlattenedSeriesBooks(w, r, series)
}

func (s *Server) serveCollapsedSeriesBooks(w http.ResponseWriter, r *http.Request, seriesID string) {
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
		DirectSeriesAccess: true,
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
	if err := s.attachCollapsedVirtualPackFields(r.Context(), items, out); err != nil {
		s.writeDBError(w, r, err)
		return
	}
	resp := makePage(out, page, size, total, unpaged)
	applySearchFallbackResponse(w, &resp, fallback)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) applyFlattenedSeriesCounts(ctx context.Context, r *http.Request, seriesID string, dto map[string]any) error {
	if dto == nil || isTruthyQueryParam(r.URL.Query().Get("collapseVirtualPacks")) {
		return nil
	}
	hasParsed, err := s.store.HasParsedVirtualPacksInSeries(ctx, seriesID)
	if err != nil || !hasParsed {
		return err
	}
	flatProgress, err := s.store.SeriesFlattenedReadProgress(ctx, seriesID)
	if err != nil {
		return err
	}
	dto["booksCount"] = flatProgress.BooksCount
	dto["booksReadCount"] = flatProgress.BooksReadCount
	dto["booksUnreadCount"] = flatProgress.BooksUnreadCount
	dto["booksInProgressCount"] = flatProgress.BooksInProgressCount
	return nil
}

func (s *Server) serveKomgaBooksList(
	w http.ResponseWriter,
	r *http.Request,
	filters komgaSearchFilters,
	page, size int,
	unpaged bool,
	firstSort string,
	sorts []string,
) {
	ctx := r.Context()
	collapse := isTruthyQueryParam(r.URL.Query().Get("collapseVirtualPacks"))
	q := database.BookQuery{
		Search:             filters.Search,
		LibraryIDs:         filters.LibraryIDs,
		ReadListIDs:        filters.ReadListIDs,
		SeriesID:           filters.SeriesID,
		DirectSeriesAccess: filters.SeriesID != "",
		ReadStatus:         filters.ReadStatuses,
		Tags:               filters.Tags,
		Authors:            filters.Authors,
		OneShot:            filters.OneShot,
		Filter:             filters.Filter,
		Empty:              filters.Empty,
		Page:               page,
		Size:               size,
		Unpaged:            unpaged,
		Sort:               firstSort,
		Sorts:              sorts,
	}
	if !collapse && !filters.Empty && filters.SeriesID != "" {
		hasParsed, err := s.store.HasParsedVirtualPacksInSeries(ctx, filters.SeriesID)
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		if hasParsed {
			series, err := s.store.SeriesByID(ctx, filters.SeriesID)
			if errors.Is(err, sql.ErrNoRows) {
				writeJSON(w, http.StatusOK, makePage([]any{}, page, size, 0, unpaged))
				return
			}
			if err != nil {
				s.writeDBError(w, r, err)
				return
			}
			items, total, err := s.store.SeriesFlattenedBooksPage(ctx, series.ID, q)
			if err != nil {
				s.writeDBError(w, r, err)
				return
			}
			out, err := s.flattenedSeriesBookDTOs(ctx, series, items)
			if err != nil {
				s.writeDBError(w, r, err)
				return
			}
			writeJSON(w, http.StatusOK, makePage(out, page, size, total, unpaged))
			return
		}
	}
	var fallback database.SearchFallbackInfo
	q.SearchFallback = &fallback
	items, total, err := s.store.BooksPage(ctx, q)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	out, err := s.bookDTOs(r, items)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	if collapse {
		if err := s.attachCollapsedVirtualPackFields(ctx, items, out); err != nil {
			s.writeDBError(w, r, err)
			return
		}
	}
	resp := makePage(out, page, size, total, unpaged)
	applySearchFallbackResponse(w, &resp, fallback)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) serveFlattenedSeriesBooks(w http.ResponseWriter, r *http.Request, series database.Series) {
	ctx := r.Context()
	page := max(0, intQuery(r, "page", 0))
	size := database.ClampBookPageSize(intQuery(r, "size", 20))
	unpaged := isUnpagedQuery(r)
	filters := legacyKomgaFilters(r, "books")
	if err := s.resolveKomgaSearchFilters(ctx, &filters); err != nil {
		s.writeDBError(w, r, err)
		return
	}
	firstSort, sorts := querySorts(r)
	items, total, err := s.store.SeriesFlattenedBooksPage(ctx, series.ID, database.BookQuery{
		Search:             filters.Search,
		LibraryIDs:         filters.LibraryIDs,
		ReadListIDs:        filters.ReadListIDs,
		ReadStatus:         filters.ReadStatuses,
		Tags:               filters.Tags,
		Authors:            filters.Authors,
		OneShot:            filters.OneShot,
		Filter:             filters.Filter,
		Empty:              filters.Empty,
		DirectSeriesAccess: true,
		Page:               page,
		Size:               size,
		Unpaged:            unpaged,
		Sort:               firstSort,
		Sorts:              sorts,
	})
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	out, err := s.flattenedSeriesBookDTOs(ctx, series, items)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, makePage(out, page, size, total, unpaged))
}

func (s *Server) flattenedSeriesBookDTOs(
	ctx context.Context,
	series database.Series,
	items []database.FlattenedSeriesBookItem,
) ([]any, error) {
	out := make([]any, 0, len(items))
	if len(items) == 0 {
		return out, nil
	}
	bookIDs := make([]string, 0, len(items))
	for _, it := range items {
		bookIDs = append(bookIDs, it.Book.ID)
	}
	bookMetas, err := s.store.BookMetadataMap(ctx, bookIDs)
	if err != nil {
		return nil, err
	}
	seriesMeta, _ := s.store.SeriesMetadataByID(ctx, series)
	pubLibID := s.publicLibraryID(ctx, series.LibraryID)
	for _, it := range items {
		if it.VirtualChapter != nil {
			out = append(out, virtualChapterBookDTO(
				*it.VirtualChapter, it.Book, it.Book.VirtualChaptersCount,
				series, pubLibID, seriesMeta, it.Progress, it.HasProgress, bookMetas[it.Book.ID],
			))
			continue
		}
		out = append(out, bookDTOWithLibraryPublicID(
			it.Book, series, pubLibID, seriesMeta, it.Progress, it.HasProgress, bookMetas[it.Book.ID],
		))
	}
	return out, nil
}

// komgaBookVirtualChapters serves GET /api/v1/books/{bookID}/virtual-chapters (pure DB read, zero unpack).
func (s *Server) komgaBookVirtualChapters(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	book, err := s.store.BookByID(ctx, chi.URLParam(r, "bookID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	dtos, err := s.buildVirtualChapterDTOList(ctx, book, nil)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, dtos)
}

func (s *Server) buildVirtualChapterDTOList(
	ctx context.Context,
	book database.Book,
	preloaded []database.VirtualChapter,
) ([]any, error) {
	chapters := preloaded
	if chapters == nil {
		var err error
		chapters, err = s.store.ListBookVirtualChapters(ctx, book.ID)
		if err != nil {
			return nil, err
		}
	}
	if len(chapters) == 0 {
		return []any{}, nil
	}
	series, err := s.store.SeriesByID(ctx, book.SeriesID)
	if err != nil {
		return nil, err
	}
	seriesMeta, _ := s.store.SeriesMetadataByID(ctx, series)
	bookMeta, _, err := s.store.BookMetadataByID(ctx, book.ID)
	if err != nil {
		return nil, err
	}
	progMap, err := s.store.VirtualChapterProgressesByParent(ctx, book.ID)
	if err != nil {
		return nil, err
	}
	pubLibID := s.publicLibraryID(ctx, book.LibraryID)
	out := make([]any, 0, len(chapters))
	for _, vc := range chapters {
		prog, hasProg := progMap[vc.ID]
		out = append(out, virtualChapterBookDTO(vc, book, len(chapters), series, pubLibID, seriesMeta, prog, hasProg, bookMeta))
	}
	return out, nil
}

// komgaParseBookVirtualChapters serves POST /api/v1/books/{bookID}/virtual-chapters/parse.
func (s *Server) komgaParseBookVirtualChapters(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var body struct {
		Force bool `json:"force"`
	}
	if !decodeOptionalJSONOrWriteError(w, r, &body) {
		return
	}
	force := body.Force || isTruthyQueryParam(r.URL.Query().Get("force"))
	book, err := s.resolveBookOrVirtualChapterParent(ctx, chi.URLParam(r, "bookID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	curState := database.NormalizeVirtualChaptersState(book.VirtualChaptersState)
	if !force && curState != database.VirtualChaptersStateUnparsed {
		s.writeBookVirtualChaptersParseResponse(w, r, book, curState, nil)
		return
	}
	if s.archive == nil {
		writeError(w, http.StatusServiceUnavailable, "ARCHIVE_UNAVAILABLE", "Archive service unavailable.")
		return
	}
	analysis, err := s.archive.InspectVirtualChapters(ctx, book)
	if err != nil {
		s.archiveErrorForBookModel(ctx, w, book, err)
		return
	}
	saved, err := s.store.ReplaceBookVirtualChapters(ctx, book, analysis.State, analysis.ToDatabaseInputs())
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	book.VirtualChaptersState = analysis.State
	book.VirtualChaptersCount = len(saved)
	s.writeBookVirtualChaptersParseResponse(w, r, book, analysis.State, saved)
}

func (s *Server) writeBookVirtualChaptersParseResponse(
	w http.ResponseWriter,
	r *http.Request,
	book database.Book,
	state string,
	preloaded []database.VirtualChapter,
) {
	dtos := []any{}
	if state == database.VirtualChaptersStateParsed {
		var err error
		dtos, err = s.buildVirtualChapterDTOList(r.Context(), book, preloaded)
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"bookId":       book.PublicID(),
		"state":        state,
		"chapterCount": len(dtos),
		"chapters":     dtos,
	})
}

func (s *Server) resolveBookOrVirtualChapterParent(ctx context.Context, rawID string) (database.Book, error) {
	book, err := s.store.BookByID(ctx, rawID)
	if err == nil || !errors.Is(err, sql.ErrNoRows) {
		return book, err
	}
	vc, vErr := s.store.VirtualChapterByID(ctx, rawID)
	if vErr != nil {
		return database.Book{}, vErr
	}
	return vc.Parent, nil
}

func (s *Server) libraryNeedsRemoteTrafficConfirm(ctx context.Context, lib database.Library) (bool, error) {
	caps := lib.Caps()
	if !caps.IsUnion {
		return caps.RequiresRemoteTrafficPromptForKobo, nil
	}
	// Resolve union member providers without UserScope pruning (§5.13).
	layers, err := s.store.UnionLibraryLayerProviders(ctx, lib.ID)
	if err != nil {
		return false, err
	}
	for _, layer := range layers {
		if !layer.Enabled {
			continue
		}
		if providercap.Spec(layer.ProviderType).RequiresRemoteTrafficPromptForKobo {
			return true, nil
		}
	}
	return false, nil
}

// komgaStartLibraryVirtualChaptersParse serves POST /api/v1/libraries/{libraryId}/virtual-chapters/parse (admin-only).
func (s *Server) komgaStartLibraryVirtualChaptersParse(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var body struct {
		Force                bool `json:"force"`
		ConfirmRemoteTraffic bool `json:"confirmRemoteTraffic"`
	}
	if !decodeOptionalJSONOrWriteError(w, r, &body) {
		return
	}
	force := body.Force || isTruthyQueryParam(r.URL.Query().Get("force"))
	confirmRemote := body.ConfirmRemoteTraffic || isTruthyQueryParam(r.URL.Query().Get("confirmRemoteTraffic"))
	lib, ok := s.resolveAdminLibraryForVirtualParse(w, r)
	if !ok {
		return
	}
	if lib.IsRemoteMount() {
		writeError(w, http.StatusBadRequest, "UNSUPPORTED_LIBRARY", "Remote mounted libraries do not support local archive virtual-chapter parsing.")
		return
	}
	needsConfirm, err := s.libraryNeedsRemoteTrafficConfirm(ctx, lib)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	if needsConfirm && !confirmRemote {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":                       "REMOTE_TRAFFIC_CONFIRM_REQUIRED",
			"code":                        "REMOTE_TRAFFIC_CONFIRM_REQUIRED",
			"message":                     "This library uses remote/cloud storage. Confirm remote directory header traffic by passing confirmRemoteTraffic=true.",
			"requiresRemoteTrafficPrompt": true,
		})
		return
	}
	if s.vcBatch == nil {
		writeError(w, http.StatusServiceUnavailable, "BATCH_SERVICE_UNAVAILABLE", "Virtual chapters batch parser is not initialized.")
		return
	}
	status, err := s.vcBatch.StartLibraryParse(ctx, lib.ID, force)
	status.LibraryID = lib.PublicID()
	if errors.Is(err, ErrVirtualChaptersBatchRunning) {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":   "ALREADY_RUNNING",
			"code":    "ALREADY_RUNNING",
			"message": "A virtual chapters parse job is already running for this library.",
			"status":  status,
		})
		return
	}
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, status)
}

// komgaLibraryVirtualChaptersParseStatus serves GET /api/v1/libraries/{libraryId}/virtual-chapters/parse-status (admin-only).
func (s *Server) komgaLibraryVirtualChaptersParseStatus(w http.ResponseWriter, r *http.Request) {
	lib, ok := s.resolveAdminLibraryForVirtualParse(w, r)
	if !ok {
		return
	}
	status := VirtualChaptersBatchStatus{LibraryID: lib.PublicID()}
	if s.vcBatch != nil {
		status = s.vcBatch.LibraryParseStatus(lib.ID)
		status.LibraryID = lib.PublicID()
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, status)
}

// komgaCancelLibraryVirtualChaptersParse serves DELETE /api/v1/libraries/{libraryId}/virtual-chapters/parse (admin-only).
func (s *Server) komgaCancelLibraryVirtualChaptersParse(w http.ResponseWriter, r *http.Request) {
	lib, ok := s.resolveAdminLibraryForVirtualParse(w, r)
	if !ok {
		return
	}
	canceled := false
	status := VirtualChaptersBatchStatus{LibraryID: lib.PublicID()}
	if s.vcBatch != nil {
		canceled = s.vcBatch.CancelLibrary(lib.ID)
		status = s.vcBatch.LibraryParseStatus(lib.ID)
		status.LibraryID = lib.PublicID()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"canceled": canceled,
		"status":   status,
	})
}

func (s *Server) resolveAdminLibraryForVirtualParse(w http.ResponseWriter, r *http.Request) (database.Library, bool) {
	ctx := r.Context()
	rawID := strings.TrimSpace(chi.URLParam(r, "libraryId"))
	internalID, err := s.store.ResolveLibraryID(ctx, rawID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
			return database.Library{}, false
		}
		s.writeDBError(w, r, err)
		return database.Library{}, false
	}
	lib, err := s.store.LibraryBasic(ctx, internalID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
			return database.Library{}, false
		}
		s.writeDBError(w, r, err)
		return database.Library{}, false
	}
	if !lib.Enabled || lib.UnionParentID != "" {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Library not found.")
		return database.Library{}, false
	}
	return lib, true
}

// maybeLazyDetectVirtualChaptersOnFirstRead performs zero-extra-traffic Layout A detection
// when a user first opens GET /books/{id}/pages on an unparsed physical archive (4.2A).
func (s *Server) maybeLazyDetectVirtualChaptersOnFirstRead(ctx context.Context, book database.Book, pages []archive.PageEntry) {
	if s.store == nil || len(pages) == 0 {
		return
	}
	if database.NormalizeVirtualChaptersState(book.VirtualChaptersState) != database.VirtualChaptersStateUnparsed {
		return
	}
	optCtx := database.WithOptionalCacheWrites(ctx, s.logger)
	if !archive.CanHaveVirtualChapters(book) {
		_, err := s.store.SaveBookVirtualChaptersIfUnparsed(optCtx, book, database.VirtualChaptersStateSingle, nil)
		_ = database.OptionalCacheWriteError(optCtx, "save virtual chapters single", err)
		return
	}
	if lib, err := s.store.LibraryBasic(ctx, book.LibraryID); err == nil && lib.IsRemoteMount() {
		return
	}
	analysis := archive.AnalyzeVirtualChaptersFromPages(pages)
	_, err := s.store.SaveBookVirtualChaptersIfUnparsed(optCtx, book, analysis.State, analysis.ToDatabaseInputs())
	_ = database.OptionalCacheWriteError(optCtx, "save virtual chapters lazy", err)
}

func (s *Server) tryServeVirtualChapterByID(w http.ResponseWriter, r *http.Request, rawID string) bool {
	ctx := r.Context()
	vc, err := s.store.VirtualChapterByID(ctx, rawID)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			s.writeDBError(w, r, err)
			return true
		}
		return false
	}
	series, err := s.store.SeriesByID(ctx, vc.Parent.SeriesID)
	if err != nil {
		s.writeDBError(w, r, err)
		return true
	}
	seriesMeta, _ := s.store.SeriesMetadataByID(ctx, series)
	bookMeta, _, err := s.store.BookMetadataByID(ctx, vc.Parent.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return true
	}
	prog, hasProg, err := s.store.VirtualChapterReadProgress(ctx, vc.Chapter.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return true
	}
	dto := virtualChapterBookDTO(
		vc.Chapter, vc.Parent, vc.Parent.VirtualChaptersCount,
		series, s.publicLibraryID(ctx, vc.Parent.LibraryID), seriesMeta, prog, hasProg, bookMeta,
	)
	if r.Header.Get("X-FK115-Reader-Boot") == "1" {
		if order, oErr := s.store.VirtualChapterReaderOrder(ctx, vc); oErr == nil {
			dto["readerSourceOrder"] = order
		}
	}
	writeJSON(w, http.StatusOK, dto)
	return true
}

func (s *Server) komgaBookOrVirtualChapterSibling(w http.ResponseWriter, r *http.Request, next bool) {
	ctx := r.Context()
	rawID := chi.URLParam(r, "bookID")
	var current database.BookOrVirtualChapterTarget
	book, err := s.store.BookByID(ctx, rawID)
	if err == nil {
		current = database.BookOrVirtualChapterTarget{Book: book}
	} else if errors.Is(err, sql.ErrNoRows) {
		vc, vErr := s.store.VirtualChapterByID(ctx, rawID)
		if vErr != nil {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
			return
		}
		ch := vc.Chapter
		current = database.BookOrVirtualChapterTarget{Book: vc.Parent, VirtualChapter: &ch}
	} else {
		s.writeDBError(w, r, err)
		return
	}
	var sibling database.BookOrVirtualChapterTarget
	if next {
		sibling, err = s.store.NextBookOrVirtualChapter(ctx, current)
	} else {
		sibling, err = s.store.PreviousBookOrVirtualChapter(ctx, current)
	}
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Sibling book not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	s.writeBookOrVirtualChapterTargetDTO(w, r, sibling)
}

func (s *Server) writeBookOrVirtualChapterTargetDTO(w http.ResponseWriter, r *http.Request, target database.BookOrVirtualChapterTarget) {
	ctx := r.Context()
	series, err := s.store.SeriesByID(ctx, target.Book.SeriesID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	seriesMeta, _ := s.store.SeriesMetadataByID(ctx, series)
	bookMeta, _, err := s.store.BookMetadataByID(ctx, target.Book.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	pubLibID := s.publicLibraryID(ctx, target.Book.LibraryID)
	if target.VirtualChapter != nil {
		prog, hasProg, err := s.store.VirtualChapterReadProgress(ctx, target.VirtualChapter.ID)
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, virtualChapterBookDTO(
			*target.VirtualChapter, target.Book, target.Book.VirtualChaptersCount,
			series, pubLibID, seriesMeta, prog, hasProg, bookMeta,
		))
		return
	}
	prog, hasProg, err := s.store.BookReadProgress(ctx, target.Book.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, bookDTOWithLibraryPublicID(target.Book, series, pubLibID, seriesMeta, prog, hasProg, bookMeta))
}

func (s *Server) tryServeVirtualChapterReadProgress(w http.ResponseWriter, r *http.Request, rawID string) bool {
	ctx := r.Context()
	vc, err := s.store.VirtualChapterByID(ctx, rawID)
	if err != nil {
		return false
	}
	prog, ok, err := s.store.VirtualChapterReadProgress(ctx, vc.Chapter.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return true
	}
	if !ok {
		writeJSON(w, http.StatusOK, nil)
		return true
	}
	writeJSON(w, http.StatusOK, bookReadProgressDTO(prog))
	return true
}

func (s *Server) tryApplyVirtualChapterReadProgress(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	rawID string,
	completed *bool,
	page *int,
) bool {
	vc, err := s.store.VirtualChapterByID(ctx, rawID)
	if err != nil {
		return false
	}
	if completed == nil && page == nil {
		writeError(w, http.StatusBadRequest, "INVALID_PROGRESS", "completed or page is required.")
		return true
	}
	if page != nil && *page < 1 {
		writeError(w, http.StatusBadRequest, "INVALID_PROGRESS", "page must be greater than zero.")
		return true
	}
	res, err := s.store.UpdateVirtualChapterReadProgressWithResult(ctx, vc, completed, page)
	if errors.Is(err, database.ErrStaleBookProgressWrite) {
		w.Header().Set("X-FK115-Progress-Stale", "1")
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	if err != nil {
		s.writeDBError(w, r, err)
		return true
	}
	userID := database.UserIDFromContext(ctx)
	s.sse.PublishForUser(userID, "ReadProgressChanged", map[string]any{
		"bookId": vc.Chapter.ID,
		"userId": userID,
	})
	if s.bangumi != nil && res.ParentCompleted {
		s.notifyBangumiTracker(ctx, vc.Parent.SeriesID)
	}
	if s.kobo != nil && res.ParentNewlyCompleted {
		s.triggerKoboAutoPreconvertForUser(userID)
	}
	if !res.UpdatedAt.IsZero() {
		w.Header().Set("X-FK115-Progress-Updated-At", res.UpdatedAt.UTC().Format(time.RFC3339Nano))
	}
	w.WriteHeader(http.StatusNoContent)
	return true
}

func (s *Server) tryDeleteVirtualChapterReadProgress(ctx context.Context, w http.ResponseWriter, r *http.Request, rawID string) bool {
	vc, err := s.store.VirtualChapterByID(ctx, rawID)
	if err != nil {
		return false
	}
	if err := s.store.DeleteVirtualChapterReadProgress(ctx, vc); errors.Is(err, database.ErrStaleBookProgressWrite) {
		w.Header().Set("X-FK115-Progress-Stale", "1")
		w.WriteHeader(http.StatusNoContent)
		return true
	} else if err != nil {
		s.writeDBError(w, r, err)
		return true
	}
	userID := database.UserIDFromContext(ctx)
	s.sse.PublishForUser(userID, "ReadProgressDeleted", map[string]any{
		"bookId": vc.Chapter.ID,
		"userId": userID,
	})
	w.WriteHeader(http.StatusNoContent)
	return true
}
