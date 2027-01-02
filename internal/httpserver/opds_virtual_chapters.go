// OPDS v1.2 (/opds/v1.2) flattened virtual-chapter series feeds, page streaming,
// progress tracking, and thumbnail handlers.
// INVARIANT(§5.17)

package httpserver

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func (s *Server) opdsKomgaSeriesBooks(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	series, err := s.store.SeriesByID(ctx, chi.URLParam(r, "seriesID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	if !s.store.IsLibraryVisible(ctx, series.LibraryID) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Series not found.")
		return
	}
	meta, _ := s.store.SeriesMetadataByID(ctx, series)
	page, size := opdsKomgaPageParams(r, opdsDefaultChapterPageSize)
	hasParsed, err := s.store.HasParsedVirtualPacksInSeries(ctx, series.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	serPubID := series.PublicID()
	basePath := opdsKomgaBase + "/series/" + url.PathEscape(serPubID)
	if !hasParsed {
		books, total, err := s.store.BooksPage(ctx, database.BookQuery{
			SeriesID: series.ID,
			Page:     page,
			Size:     size,
			Sort:     "numberSort,asc",
		})
		if err != nil {
			s.writeDBError(w, r, err)
			return
		}
		s.renderKomgaBookEntries(w, r, serPubID, opdsSeriesDisplayTitle(series, meta), basePath, books, total, page, size, false)
		return
	}
	items, total, err := s.store.SeriesFlattenedBooksPage(ctx, series.ID, database.BookQuery{
		Page: page,
		Size: size,
		Sort: "numberSort,asc",
	})
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	s.renderOPDSFlattenedSeriesFeed(w, r, serPubID, opdsSeriesDisplayTitle(series, meta), basePath, meta, items, total, page, size)
}

func (s *Server) renderOPDSFlattenedSeriesFeed(
	w http.ResponseWriter,
	r *http.Request,
	feedID, feedTitle, basePath string,
	meta database.SeriesMetadata,
	items []database.FlattenedSeriesBookItem,
	total int64,
	page, size int,
) {
	physIdx := make([]int, 0, len(items))
	physBooks := make([]database.Book, 0, len(items))
	for i, it := range items {
		if it.VirtualChapter == nil {
			physIdx = append(physIdx, i)
			physBooks = append(physBooks, it.Book)
		}
	}
	if len(physBooks) > 0 {
		if err := s.checkOPDSPDFPageCounts(r.Context(), physBooks); err != nil {
			s.writeDBError(w, r, err)
			return
		}
		for k, idx := range physIdx {
			items[idx].Book = physBooks[k]
		}
	}
	entries := make([]opdsEntry, 0, len(items))
	for _, it := range items {
		if it.VirtualChapter != nil {
			entries = append(entries, buildKomgaOPDSVirtualChapterEntry(*it.VirtualChapter, it.Book, feedTitle, meta, it.Progress, it.HasProgress))
			continue
		}
		entries = append(entries, buildKomgaOPDSBookEntry(it.Book, feedTitle, meta, it.Progress, it.HasProgress, false))
	}
	writeOPDSFeed(w, opdsFeed{
		ID:          feedID,
		Title:       feedTitle,
		Updated:     time.Now().UTC(),
		Acquisition: true,
		Links:       opdsKomgaPageLinks(r, basePath, url.Values{}, page, size, total, true),
		Entries:     entries,
	})
}

func buildKomgaOPDSVirtualChapterEntry(
	vc database.VirtualChapter,
	parent database.Book,
	seriesTitle string,
	meta database.SeriesMetadata,
	prog database.BookReadProgress,
	hasProg bool,
) opdsEntry {
	thumbHref := opdsKomgaBase + "/books/" + url.PathEscape(vc.ID) + "/thumbnail"
	smallThumbHref := opdsKomgaBase + "/books/" + url.PathEscape(vc.ID) + "/thumbnail/small"
	lastRead := 0
	if hasProg && !prog.Completed && prog.Page != nil && *prog.Page > 0 {
		lastRead = min(vc.PageCount, *prog.Page)
	}
	pageHref := opdsKomgaBase + "/books/" + url.PathEscape(vc.ID) + "/pages/{pageNumber}?zero_based=true&updateProgress=true"
	links := []opdsLink{
		{
			Rel:          opdsRelPSEStream,
			Type:         "image/jpeg",
			Href:         pageHref,
			Title:        "Page stream",
			HasPSEStream: true,
			PSECount:     vc.PageCount,
			PSELastRead:  lastRead,
			PSELastDate:  opdsProgressDate(prog, hasProg),
		},
		{Rel: opdsRelThumbnail, Type: "image/jpeg", Href: smallThumbHref},
		{Rel: opdsRelImage, Type: "image/jpeg", Href: thumbHref},
	}
	synth := parent
	synth.Name = vc.Title
	synth.PageCount = vc.PageCount
	return opdsEntry{
		ID:      vc.ID,
		Title:   vc.Title,
		Updated: vc.UpdatedAt.UTC(),
		Authors: opdsSeriesAuthors(meta),
		Summary: opdsBookSummary(synth, seriesTitle, meta, prog, hasProg),
		Links:   links,
	}
}

func (s *Server) loadBookOrServeOPDSVirtualChapterFeed(w http.ResponseWriter, r *http.Request, read bool) (database.Book, bool) {
	ctx := r.Context()
	rawID := chi.URLParam(r, "bookID")
	book, err := s.store.BookByID(ctx, rawID)
	if err == nil {
		return book, true
	}
	if !errors.Is(err, sql.ErrNoRows) {
		s.writeDBError(w, r, err)
		return database.Book{}, false
	}
	vc, vErr := s.store.VirtualChapterByID(ctx, rawID)
	if vErr != nil {
		if errors.Is(vErr, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
			return database.Book{}, false
		}
		s.writeDBError(w, r, vErr)
		return database.Book{}, false
	}
	s.serveOPDSVirtualChapterFeed(w, r, vc, read)
	return database.Book{}, false
}

func (s *Server) serveOPDSVirtualChapterFeed(w http.ResponseWriter, r *http.Request, vc database.VirtualChapterWithParent, read bool) {
	ctx := r.Context()
	series, err := s.store.SeriesByID(ctx, vc.Parent.SeriesID)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	meta, _ := s.store.SeriesMetadataByID(ctx, series)
	prog, hasProg, _ := s.store.VirtualChapterReadProgress(ctx, vc.Chapter.ID)
	selfHref := opdsKomgaBase + "/books/" + url.PathEscape(vc.Chapter.ID)
	if read {
		selfHref += "/read"
	}
	entry := buildKomgaOPDSVirtualChapterEntry(vc.Chapter, vc.Parent, opdsSeriesDisplayTitle(series, meta), meta, prog, hasProg)
	writeOPDSFeed(w, opdsFeed{
		ID:          "book:" + vc.Chapter.ID,
		Title:       vc.Chapter.Title,
		Updated:     vc.Chapter.UpdatedAt.UTC(),
		Acquisition: true,
		Links:       opdsKomgaBaseLinks(selfHref, true),
		Entries:     []opdsEntry{entry},
	})
}

func (s *Server) opdsKomgaBookPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rawID := chi.URLParam(r, "bookID")
	book, err := s.store.BookByID(ctx, rawID)
	if err == nil {
		s.serveOPDSPageImage(w, r, book, chi.URLParam(r, "pageNumber"), true, false)
		return
	}
	if !errors.Is(err, sql.ErrNoRows) {
		s.writeDBError(w, r, err)
		return
	}
	vc, vErr := s.store.VirtualChapterByID(ctx, rawID)
	if vErr != nil {
		if errors.Is(vErr, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
			return
		}
		s.writeDBError(w, r, vErr)
		return
	}
	s.serveOPDSVirtualChapterPageImage(w, r, vc, chi.URLParam(r, "pageNumber"))
}

func (s *Server) serveOPDSVirtualChapterPageImage(w http.ResponseWriter, r *http.Request, vc database.VirtualChapterWithParent, rawPageNum string) {
	rawNum, err := strconv.Atoi(strings.TrimSpace(rawPageNum))
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_PAGE", "Invalid page number.")
		return
	}
	zeroBased := true
	if zb := strings.TrimSpace(r.URL.Query().Get("zero_based")); zb != "" {
		if parsed, pErr := strconv.ParseBool(zb); pErr == nil {
			zeroBased = parsed
		}
	}
	relPage := rawNum
	if zeroBased {
		relPage = rawNum + 1
	}
	if relPage < 1 {
		writeError(w, http.StatusBadRequest, "INVALID_PAGE", "Page number out of range.")
		return
	}
	if relPage > vc.Chapter.PageCount {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Page not found.")
		return
	}
	absPage := vc.Chapter.StartPage + relPage - 1
	page, err := s.archive.ReadPage(database.WithOptionalCacheWrites(r.Context(), s.logger), vc.Parent, absPage)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Page not found.")
			return
		}
		s.archiveErrorForBookModel(r.Context(), w, vc.Parent, err)
		return
	}
	parent := s.refreshCalibratedBook(r.Context(), vc.Parent)
	if err := s.writeOPDSPagePayload(w, r, parent, absPage, page.Data, page.Entry.MimeType); err != nil {
		return
	}
	if relPage == 1 {
		s.thumbs.MaybeGenerateVirtualChapterThumbnail(parent, vc.Chapter.StartPage, page.Data)
		if absPage == 1 {
			s.thumbs.MaybeGenerate(parent, 1, page.Data)
		}
	}
	if isExplicitPagePrefetch(r) {
		return
	}
	rawUpd := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("updateProgress")))
	if rawUpd == "true" || rawUpd == "1" {
		s.recordOPDSVirtualChapterReadProgress(r.Context(), vc, relPage)
	}
	_ = s.store.RecordBookPageProgress(r.Context(), parent, absPage, page.TotalPages)
	prefetchCount := int(s.store.Int64Setting(r.Context(), "page_prefetch_count", 2))
	if remaining := vc.Chapter.PageCount - relPage; remaining < prefetchCount {
		prefetchCount = max(0, remaining)
	}
	if prefetchCount > 0 {
		s.archive.Prefetch(parent, absPage, prefetchCount)
	}
}

func (s *Server) writeOPDSPagePayload(w http.ResponseWriter, r *http.Request, book database.Book, absPage int, rawData []byte, mimeType string) error {
	if isEinkOffloadRequest(r) {
		outcome := s.einkOffloadPage(r, book.ID, absPage, rawData)
		if outcome.canceled {
			writeThumbnailCanceled(w, r, context.Canceled)
			return context.Canceled
		}
		if writeThumbnailCanceled(w, r, nil) {
			return context.Canceled
		}
		return s.writeEinkOffloadPageResponse(w, r, rawData, mimeType, outcome)
	}
	data, lowBandwidth := rawData, false
	if s.useLowBandwidth(r) {
		if resized := s.lowBandwidthPage(r, book.ID, absPage, data); resized != nil {
			data, mimeType, lowBandwidth = resized, "image/jpeg", true
		}
	} else if r.URL.Query().Get("low_bw") != "0" {
		if convert := strings.TrimSpace(r.URL.Query().Get("convert")); strings.EqualFold(convert, "jpeg") || strings.EqualFold(convert, "jpg") {
			data, mimeType = convertImageToJPEG(r.Context(), data, mimeType)
		}
	}
	if writeThumbnailCanceled(w, r, nil) {
		return context.Canceled
	}
	return writePageImage(w, data, mimeType, lowBandwidth)
}

func (s *Server) recordOPDSVirtualChapterReadProgress(ctx context.Context, vc database.VirtualChapterWithParent, relPage int) {
	if relPage < 1 {
		return
	}
	completed := vc.Chapter.PageCount > 0 && relPage >= vc.Chapter.PageCount
	if !completed {
		if existing, ok, err := s.store.VirtualChapterReadProgress(ctx, vc.Chapter.ID); err == nil && ok && existing.Completed {
			return
		}
	}
	pageVal := relPage
	res, err := s.store.UpdateVirtualChapterReadProgressWithResult(ctx, vc, &completed, &pageVal)
	if err != nil {
		s.logger.Warn("record opds virtual chapter read progress", "error", err, "sqlite_code", database.SQLiteErrorCode(err), "chapter_id", vc.Chapter.ID)
		return
	}
	userID := database.UserIDFromContext(ctx)
	s.sse.PublishForUser(userID, "ReadProgressChanged", map[string]any{
		"bookId": vc.Chapter.ID,
		"userId": userID,
	})
	if res.ParentCompleted {
		s.notifyBangumiTracker(ctx, vc.Parent.SeriesID)
	}
}

// opdsKomgaBookThumbnail serves strictly book-own covers without series fallback (and virtual chapter covers).
func (s *Server) opdsKomgaBookThumbnail(w http.ResponseWriter, r *http.Request) {
	rawID := chi.URLParam(r, "bookID")
	book, err := s.store.BookByID(r.Context(), rawID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			if s.tryServeVirtualChapterThumbnail(w, r, rawID, true) {
				return
			}
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	var thumbErr error
	if s.thumbs != nil {
		data, found, tErr := s.thumbs.GetBookCover(r.Context(), book.ID)
		if writeThumbnailCanceled(w, r, tErr) {
			return
		}
		if errors.Is(tErr, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
			return
		}
		if tErr == nil && found {
			s.writeKomgaCover(w, r, data)
			return
		}
		thumbErr = tErr
	}
	s.writeOPDSThumbnailFallback(w, r, thumbErr)
}
