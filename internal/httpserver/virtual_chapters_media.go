// Virtual chapter media, page streaming, HEAD, thumbnail, R2 progression, page-favorite,
// and reader/SPA resolution handlers.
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
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
)

// requirePhysicalBookForFile resolves a physical book for /file download, returning 409 Conflict
// with parentBookId guidance when rawID belongs to a virtual chapter.
func (s *Server) requirePhysicalBookForFile(w http.ResponseWriter, r *http.Request, rawID string) (database.Book, bool) {
	ctx := r.Context()
	book, err := s.store.BookByID(ctx, rawID)
	if err == nil {
		return book, false
	}
	if !errors.Is(err, sql.ErrNoRows) {
		s.writeDBError(w, r, err)
		return database.Book{}, true
	}
	vc, vErr := s.store.VirtualChapterByID(ctx, rawID)
	if vErr != nil {
		if errors.Is(vErr, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
			return database.Book{}, true
		}
		s.writeDBError(w, r, vErr)
		return database.Book{}, true
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusConflict)
		return database.Book{}, true
	}
	parentPubID := vc.Parent.PublicID()
	writeJSON(w, http.StatusConflict, map[string]any{
		"error":          "VIRTUAL_CHAPTER_FILE_UNAVAILABLE",
		"code":           "VIRTUAL_CHAPTER_FILE_UNAVAILABLE",
		"message":        "Virtual chapters share a parent archive file. Download the parent book archive instead.",
		"parentBookId":   parentPubID,
		"parentBookName": vc.Parent.Name,
		"parentFileUrl":  "/api/v1/books/" + parentPubID + "/file",
	})
	return database.Book{}, true
}

func (s *Server) tryServeVirtualChapterPages(w http.ResponseWriter, r *http.Request, rawID string) bool {
	ctx := r.Context()
	vc, err := s.store.VirtualChapterByID(ctx, rawID)
	if err != nil {
		return false
	}
	pages, err := s.archive.ListPages(database.WithOptionalCacheWrites(ctx, s.logger), vc.Parent)
	if err != nil {
		s.archiveErrorForBookModel(ctx, w, vc.Parent, err)
		return true
	}
	startIdx := vc.Chapter.StartPage - 1
	endIdx := startIdx + vc.Chapter.PageCount
	if startIdx < 0 || startIdx >= len(pages) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Virtual chapter pages out of bounds.")
		return true
	}
	if endIdx > len(pages) {
		endIdx = len(pages)
	}
	slice := pages[startIdx:endIdx]
	out := make([]map[string]any, 0, len(slice))
	for i, page := range slice {
		out = append(out, map[string]any{
			"number": i + 1, "fileName": page.Name, "mediaType": page.MimeType,
			"width": nil, "height": nil, "sizeBytes": page.UncompressedSize,
			"size": formatBytes(int64(page.UncompressedSize)),
		})
	}
	writeJSON(w, http.StatusOK, out)
	return true
}

func (s *Server) tryServeVirtualChapterLoadStatus(w http.ResponseWriter, r *http.Request, rawID string) bool {
	ctx := r.Context()
	vc, err := s.store.VirtualChapterByID(ctx, rawID)
	if err != nil {
		return false
	}
	pageNum := max(0, intQuery(r, "page", 0))
	absPage := 0
	if pageNum > 0 && pageNum <= vc.Chapter.PageCount {
		absPage = vc.Chapter.StartPage + pageNum - 1
	}
	w.Header().Set("Cache-Control", "no-store")
	if s.archive == nil {
		writeJSON(w, http.StatusOK, archive.LoadProgress{BookID: vc.Chapter.ID, Stage: "idle"})
		return true
	}
	prog := s.archive.LoadStatus(vc.Parent.ID, absPage)
	prog.BookID = vc.Chapter.ID
	writeJSON(w, http.StatusOK, prog)
	return true
}

func (s *Server) loadBookOrServeVirtualChapterPageImage(w http.ResponseWriter, r *http.Request, raw bool) (database.Book, bool) {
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
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
		return database.Book{}, false
	}
	s.serveVirtualChapterPageImage(w, r, vc, raw)
	return database.Book{}, false
}

func (s *Server) serveVirtualChapterPageImage(w http.ResponseWriter, r *http.Request, vc database.VirtualChapterWithParent, raw bool) {
	ctx := r.Context()
	relPage, err := strconv.Atoi(chi.URLParam(r, "pageNumber"))
	if err != nil || relPage < 1 {
		writeError(w, http.StatusBadRequest, "INVALID_PAGE", "Page numbers start at 1.")
		return
	}
	if relPage > vc.Chapter.PageCount {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Page not found.")
		return
	}
	absPage := vc.Chapter.StartPage + relPage - 1
	page, err := s.archive.ReadPage(database.WithOptionalCacheWrites(ctx, s.logger), vc.Parent, absPage)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Page not found.")
			return
		}
		s.archiveErrorForBookModel(ctx, w, vc.Parent, err)
		return
	}
	parent := s.refreshCalibratedBook(ctx, vc.Parent)
	if err := s.writeResolvedPagePayload(w, r, parent, absPage, page, raw); err != nil {
		return
	}
	if relPage == 1 {
		s.thumbs.MaybeGenerateVirtualChapterThumbnail(parent, vc.Chapter.StartPage, page.Data)
		if absPage == 1 {
			s.thumbs.MaybeGenerate(parent, 1, page.Data)
		}
	}
	if isExplicitPagePrefetch(r) ||
		r.URL.Query().Get("updateProgress") == "0" ||
		strings.TrimSpace(r.Header.Get(HeaderMAMountChain)) != "" {
		return
	}
	if err := s.store.RecordBookPageProgress(ctx, parent, absPage, page.TotalPages); err != nil {
		s.logger.Warn("record virtual chapter inferred page progress", "error", err, "sqlite_code", database.SQLiteErrorCode(err), "book_id", parent.ID)
	}
	prefetchCount := int(s.store.Int64Setting(ctx, "page_prefetch_count", 2))
	if remaining := vc.Chapter.PageCount - relPage; remaining < prefetchCount {
		prefetchCount = max(0, remaining)
	}
	if prefetchCount > 0 {
		s.archive.Prefetch(parent, absPage, prefetchCount)
	}
}

func (s *Server) writeResolvedPagePayload(
	w http.ResponseWriter,
	r *http.Request,
	parent database.Book,
	absPage int,
	page archive.PageData,
	raw bool,
) error {
	if !raw && isEinkOffloadRequest(r) {
		outcome := s.einkOffloadPage(r, parent.ID, absPage, page.Data)
		if outcome.canceled {
			writeThumbnailCanceled(w, r, context.Canceled)
			return context.Canceled
		}
		if writeThumbnailCanceled(w, r, nil) {
			return context.Canceled
		}
		return s.writeEinkOffloadPageResponse(w, r, page.Data, page.Entry.MimeType, outcome)
	}
	data, mimeType, lowBandwidth := page.Data, page.Entry.MimeType, false
	if !raw && s.useLowBandwidth(r) {
		if resized := s.lowBandwidthPage(r, parent.ID, absPage, data); resized != nil {
			data, mimeType, lowBandwidth = resized, "image/jpeg", true
		}
	}
	return s.writeKomgaPageImage(w, r, raw, data, mimeType, lowBandwidth)
}

func (s *Server) loadBookOrServeVirtualChapterPageHead(w http.ResponseWriter, r *http.Request) (database.Book, bool) {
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
		w.WriteHeader(http.StatusNotFound)
		return database.Book{}, false
	}
	s.serveVirtualChapterPageHead(w, r, vc)
	return database.Book{}, false
}

func (s *Server) serveVirtualChapterPageHead(w http.ResponseWriter, r *http.Request, vc database.VirtualChapterWithParent) {
	relPage, err := strconv.Atoi(chi.URLParam(r, "pageNumber"))
	if err != nil || relPage < 1 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if relPage > vc.Chapter.PageCount {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	absPage := vc.Chapter.StartPage + relPage - 1
	if isEinkOffloadRequest(r) {
		s.serveKomgaEinkPageHead(w, r, vc.Parent, absPage)
		return
	}
	mimeType := "image/jpeg"
	if pages, indexed := s.lookupCachedBookPages(r.Context(), vc.Parent); indexed && absPage <= len(pages) {
		entry := pages[absPage-1]
		if entry.MimeType != "" {
			mimeType = entry.MimeType
		}
		if !s.useLowBandwidth(r) {
			if cached, hit := s.lookupCachedBookPage(r.Context(), vc.Parent, absPage); hit && len(cached) > 0 {
				s.writeCachedPageHeadResponse(w, r, mimeType, cached)
				return
			}
			if entry.UncompressedSize > 0 {
				w.Header().Set("Content-Length", strconv.FormatUint(entry.UncompressedSize, 10))
			}
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", mimeType)
	w.WriteHeader(http.StatusOK)
}

func (s *Server) writeCachedPageHeadResponse(w http.ResponseWriter, r *http.Request, mimeType string, cached []byte) {
	principal, _ := s.currentPrincipal(r)
	uid := r.URL.Query().Get("u")
	etag := `"` + pageDigest(cached) + `"`
	if uid != "" && uid == principal.UserID {
		writePrivateAuthVary(w, r, principal)
		if len(w.Header().Values("Set-Cookie")) > 0 {
			w.Header().Set("Cache-Control", "private, no-store")
		} else {
			w.Header().Set("Cache-Control", "private, max-age=3600")
		}
		w.Header().Set("ETag", etag)
		if matchesETag(r, etag, false) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	} else {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("ETag", etag)
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Length", strconv.Itoa(len(cached)))
	w.WriteHeader(http.StatusOK)
}

// tryServeVirtualChapterThumbnail serves GET/HEAD /api/v1/books/{vc_id}/thumbnail using
// cached/derived start_page covers with strict zero-implicit-unpacking (UD-01).
func (s *Server) tryServeVirtualChapterThumbnail(w http.ResponseWriter, r *http.Request, rawID string, opdsFallback bool) bool {
	ctx := r.Context()
	vc, err := s.store.VirtualChapterByID(ctx, rawID)
	if err != nil {
		return false
	}
	if data, ok := s.resolveCachedVirtualChapterThumbnail(ctx, vc); ok {
		s.writeKomgaCover(w, r, data)
		return true
	}
	if writeThumbnailCanceled(w, r, nil) {
		return true
	}
	if opdsFallback {
		s.writeOPDSThumbnailFallback(w, r, nil)
		return true
	}
	s.writeKomgaThumbnailFallback(w, r, nil)
	return true
}

func (s *Server) resolveCachedVirtualChapterThumbnail(ctx context.Context, vc database.VirtualChapterWithParent) (thumbnail.Data, bool) {
	if s.thumbs != nil {
		if data, hit := s.thumbs.GetCachedVirtualChapterThumbnail(vc.Parent, vc.Chapter.StartPage); hit && len(data.Bytes) > 0 {
			return data, true
		}
	}
	if rawPage, hit := s.lookupCachedBookPage(ctx, vc.Parent, vc.Chapter.StartPage); hit && len(rawPage) > 0 {
		if s.thumbs != nil {
			if derived, err := s.thumbs.DeriveVirtualChapterThumbnail(ctx, vc.Parent, vc.Chapter.StartPage, rawPage); err == nil && len(derived.Bytes) > 0 {
				return derived, true
			}
		} else if thumbBytes := resampleCachedPageThumbnail(ctx, rawPage); len(thumbBytes) > 0 {
			return thumbnail.Data{Bytes: thumbBytes, MediaType: "image/jpeg"}, true
		}
	}
	if vc.Chapter.StartPage == 1 && s.thumbs != nil {
		if data, ok, err := s.thumbs.GetCachedBookThumbnail(ctx, vc.Parent); err == nil && ok && len(data.Bytes) > 0 {
			return data, true
		}
	}
	return thumbnail.Data{}, false
}

func (s *Server) tryServeVirtualChapterPageThumbnail(w http.ResponseWriter, r *http.Request, rawID string) bool {
	ctx := r.Context()
	vc, err := s.store.VirtualChapterByID(ctx, rawID)
	if err != nil {
		return false
	}
	relPage, err := strconv.Atoi(chi.URLParam(r, "pageNumber"))
	if err != nil || relPage < 1 {
		writeKomgaThumbnailErrorOrHead(w, r, http.StatusBadRequest, "INVALID_PAGE", "Page numbers start at 1.")
		return true
	}
	if relPage > vc.Chapter.PageCount {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-FK115-Cover-Status", "missing")
		w.WriteHeader(http.StatusNotFound)
		return true
	}
	absPage := vc.Chapter.StartPage + relPage - 1
	if relPage == 1 {
		if data, ok := s.resolveCachedVirtualChapterThumbnail(ctx, vc); ok {
			s.writeKomgaCover(w, r, data)
			return true
		}
	}
	if rawPage, hit := s.lookupCachedBookPage(ctx, vc.Parent, absPage); hit && len(rawPage) > 0 {
		if thumbBytes := resampleCachedPageThumbnail(ctx, rawPage); len(thumbBytes) > 0 {
			s.writeKomgaCover(w, r, thumbnail.Data{Bytes: thumbBytes, MediaType: "image/jpeg"})
			return true
		}
	}
	if writeThumbnailCanceled(w, r, nil) {
		return true
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-FK115-Cover-Status", "missing")
	w.WriteHeader(http.StatusNotFound)
	return true
}

func (s *Server) tryServeVirtualChapterR2Progression(w http.ResponseWriter, r *http.Request, rawID string) bool {
	ctx := r.Context()
	vc, err := s.store.VirtualChapterByID(ctx, rawID)
	if err != nil {
		return false
	}
	prog, has, err := s.store.VirtualChapterReadProgress(ctx, vc.Chapter.ID)
	if err != nil {
		s.writeDBError(w, r, err)
		return true
	}
	if !has {
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	synth := vc.Parent
	synth.ID = vc.Chapter.ID
	synth.ShortID = vc.Chapter.ID
	synth.PageCount = vc.Chapter.PageCount
	resp := buildR2ProgressionResponse(synth, vc.Chapter.Title, prog)
	if acc := r.Header.Get("Accept"); strings.Contains(acc, "application/vnd.readium.progression+json") && !strings.Contains(acc, "application/json") {
		w.Header().Set("Content-Type", "application/vnd.readium.progression+json")
		writeJSON(w, http.StatusOK, resp)
		return true
	}
	writeJSON(w, http.StatusOK, resp)
	return true
}

func (s *Server) tryPutVirtualChapterR2Progression(ctx context.Context, w http.ResponseWriter, r *http.Request, rawID string) bool {
	vc, err := s.store.VirtualChapterByID(ctx, rawID)
	if err != nil {
		return false
	}
	var req r2ProgressionPayload
	if !decodeJSON(w, r, &req) {
		return true
	}
	page, completed, modTime, err := resolveR2ProgressionTarget(req, vc.Chapter.PageCount)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_PROGRESS", err.Error())
		return true
	}
	if !modTime.IsZero() {
		ctx = database.WithBookProgressClientUpdatedAt(ctx, modTime)
	}
	res, err := s.store.UpdateVirtualChapterReadProgressWithResult(ctx, vc, completed, &page)
	if errors.Is(err, database.ErrStaleBookProgressWrite) {
		w.Header().Set("X-FK115-Progress-Stale", "1")
		writeError(w, http.StatusConflict, "PROGRESS_CONFLICT", "A newer progression already exists for this chapter.")
		return true
	}
	if err != nil {
		s.writeDBError(w, r, err)
		return true
	}
	userID := database.UserIDFromContext(ctx)
	s.sse.PublishForUser(userID, "ReadProgressChanged", map[string]any{"bookId": vc.Chapter.ID, "userId": userID})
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

func (s *Server) tryServeVirtualChapterPageFavorites(w http.ResponseWriter, r *http.Request, rawID string) bool {
	vc, err := s.store.VirtualChapterByID(r.Context(), rawID)
	if err != nil {
		return false
	}
	items, err := s.pageFavorites.ListVirtualChapterFavorites(r.Context(), vc)
	if err != nil {
		s.writeDBError(w, r, err)
		return true
	}
	out := make([]pageFavoriteBookItemDTO, 0, len(items))
	for _, item := range items {
		out = append(out, pageFavoriteBookItemDTO{
			ID:         item.ID,
			PageNumber: item.PageNumber,
			Crop:       [4]float64{item.CropX, item.CropY, item.CropW, item.CropH},
			CreatedAt:  formatPageFavoriteTime(item.CreatedAt),
		})
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"bookId": vc.Chapter.ID,
		"items":  out,
	})
	return true
}

func (s *Server) tryCreateVirtualChapterPageFavorite(w http.ResponseWriter, r *http.Request, rawID string, pageNumber int, crop *[4]float64) bool {
	vc, err := s.store.VirtualChapterByID(r.Context(), rawID)
	if err != nil {
		return false
	}
	saved, created, err := s.pageFavorites.CreateForVirtualChapter(r.Context(), vc, pageNumber, crop)
	if err != nil {
		s.writePageFavoriteCreateError(w, r, vc.Parent.ID, err)
		return true
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, status, toPageFavoriteDTO(saved))
	return true
}

func (s *Server) tryDeleteVirtualChapterPageFavorite(w http.ResponseWriter, r *http.Request, rawID string, pageNumber int) bool {
	vc, err := s.store.VirtualChapterByID(r.Context(), rawID)
	if err != nil {
		return false
	}
	deleted, err := s.pageFavorites.DeleteForVirtualChapterPage(r.Context(), vc, pageNumber)
	if err != nil {
		s.writePageFavoriteCreateError(w, r, vc.Parent.ID, err)
		return true
	}
	if !deleted {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Page favorite not found.")
		return true
	}
	w.WriteHeader(http.StatusNoContent)
	return true
}

func (s *Server) resolveReaderBookOrVC(ctx context.Context, rawID string) (seriesID, publicID string, err error) {
	book, err := s.store.BookByID(ctx, rawID)
	if err == nil {
		return book.SeriesID, book.PublicID(), nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", "", err
	}
	vc, vErr := s.store.VirtualChapterByID(ctx, rawID)
	if vErr != nil {
		return "", "", vErr
	}
	return vc.Parent.SeriesID, vc.Chapter.ID, nil
}

func (s *Server) resolvePhysicalBookForUnlock(ctx context.Context, rawID string) (database.Book, error) {
	return s.resolveBookOrVirtualChapterParent(ctx, rawID)
}

func (s *Server) serveBookPageOrSPA(w http.ResponseWriter, r *http.Request) {
	bookID := chi.URLParam(r, "bookID")
	_, pub, err := s.resolveReaderBookOrVC(r.Context(), bookID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			s.renderNotFound(w)
			return
		}
		s.renderWebError(w, err)
		return
	}
	if pub != "" && pub != bookID {
		target := "/books/" + pub
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
		return
	}
	s.serveSPA(w, r)
}
