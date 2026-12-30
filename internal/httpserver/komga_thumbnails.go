package httpserver

// INVARIANT(§2.8, §5.14)

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	stddraw "image/draw"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
)

const (
	pdfRenderCacheVersion = "pdfium-jpeg-v1"
)

var transparentPlaceholder1x1PNG = makeTransparent1x1PNG()

func makeTransparent1x1PNG() []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	img.SetNRGBA(0, 0, color.NRGBA{0, 0, 0, 0})
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func writeKomgaTransparentPlaceholder(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(transparentPlaceholder1x1PNG)))
	if r != nil && r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(transparentPlaceholder1x1PNG)
}

func writeKomgaThumbnailErrorOrHead(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	if r != nil && r.Method == http.MethodHead {
		w.WriteHeader(status)
		return
	}
	writeError(w, status, code, message)
}

// writeKomgaThumbnailFallback implements the 1A cover response contract for Komga thumbnail endpoints:
//   - ErrCoverWarming -> 503 Service Unavailable (Retry-After: 2, X-FK115-Cover-Status: warming)
//   - ?placeholder=1  -> 200 OK with pre-compiled 1x1 transparent PNG (private, no-store)
//   - bare or ?placeholder=0 -> 404 Not Found (X-FK115-Cover-Status: missing, private, no-store)
func (s *Server) writeKomgaThumbnailFallback(w http.ResponseWriter, r *http.Request, err error) {
	if writeThumbnailCanceled(w, r, err) {
		return
	}
	if errors.Is(err, thumbnail.ErrCoverWarming) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Retry-After", "2")
		w.Header().Set("X-FK115-Cover-Status", "warming")
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if r != nil && r.URL.Query().Get("placeholder") == "1" {
		writeKomgaTransparentPlaceholder(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-FK115-Cover-Status", "missing")
	w.WriteHeader(http.StatusNotFound)
}

// writeOPDSThumbnailFallback preserves the legacy grey checkerboard placeholder for OPDS clients.
func (s *Server) writeOPDSThumbnailFallback(w http.ResponseWriter, r *http.Request, err error) {
	if writeThumbnailCanceled(w, r, err) {
		return
	}
	if r != nil && r.URL.Query().Get("placeholder") == "0" {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-FK115-Cover-Status", "missing")
		w.WriteHeader(http.StatusNotFound)
		return
	}
	s.writeUncachedPlaceholder(w)
}

func (s *Server) serveKomgaSeriesThumb(w http.ResponseWriter, r *http.Request, seriesID string) {
	if writeThumbnailCanceled(w, r, nil) {
		return
	}
	if s.thumbs == nil {
		s.writeKomgaThumbnailFallback(w, r, nil)
		return
	}
	thumbCtx := thumbnail.WithThumbnailBudgetStart(
		thumbnail.WithThumbnailDefer(r.Context(), r.URL.Query().Get("defer") == "1"),
		time.Now(),
	)
	data, ok, err := s.thumbs.GetForThumbnail(thumbCtx, seriesID)
	if writeThumbnailCanceled(w, r, err) {
		return
	}
	if err != nil && !errors.Is(err, thumbnail.ErrCoverWarming) && !errors.Is(err, sql.ErrNoRows) {
		s.logger.Error("series thumbnail", "error", err)
	}
	if err != nil || !ok {
		s.writeKomgaThumbnailFallback(w, r, err)
		return
	}
	s.writeKomgaCover(w, r, data)
}

func (s *Server) komgaSeriesThumbnail(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	rawID := chi.URLParam(r, "seriesID")
	// Resolve external 13-char TSID to internal series.id before hitting on-disk
	// thumbnail caches so legacy libraries keep 100% cache compatibility.
	internalID, rErr := s.store.ResolveSeriesID(r.Context(), rawID)
	if writeThumbnailCanceled(w, r, rErr) {
		return
	}
	if errors.Is(rErr, sql.ErrNoRows) {
		writeKomgaThumbnailErrorOrHead(w, r, http.StatusNotFound, "NOT_FOUND", "Series not found.")
		return
	}
	if rErr != nil {
		s.writeDBError(w, r, rErr)
		return
	}
	var data thumbnail.Data
	var ok bool
	var err error
	if s.thumbs == nil {
		_, err = s.store.SeriesByID(r.Context(), internalID)
	} else {
		thumbCtx := thumbnail.WithThumbnailBudgetStart(
			thumbnail.WithThumbnailDefer(r.Context(), r.URL.Query().Get("defer") == "1"),
			time.Now(),
		)
		data, ok, err = s.thumbs.GetForThumbnail(thumbCtx, internalID)
	}
	if writeThumbnailCanceled(w, r, err) {
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		writeKomgaThumbnailErrorOrHead(w, r, http.StatusNotFound, "NOT_FOUND", "Series not found.")
		return
	}
	if err != nil && !errors.Is(err, thumbnail.ErrCoverWarming) {
		s.logger.Error("series thumbnail", "error", err)
	}
	if !ok || err != nil {
		s.writeKomgaThumbnailFallback(w, r, err)
		return
	}
	s.writeKomgaCover(w, r, data)
}

// komgaBookThumbnail serves strictly book-own covers without borrowing the owning series cover.
func (s *Server) komgaBookThumbnail(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	rawID := chi.URLParam(r, "bookID")
	// Resolve external 13-char TSID to internal book.id before hitting on-disk
	// thumbnail caches so legacy libraries keep 100% cache compatibility.
	internalID, rErr := s.store.ResolveBookID(r.Context(), rawID)
	if writeThumbnailCanceled(w, r, rErr) {
		return
	}
	if errors.Is(rErr, sql.ErrNoRows) {
		writeKomgaThumbnailErrorOrHead(w, r, http.StatusNotFound, "NOT_FOUND", "Book not found.")
		return
	}
	if rErr != nil {
		s.writeDBError(w, r, rErr)
		return
	}
	if s.thumbs == nil {
		if _, err := s.store.BookByID(r.Context(), internalID); err != nil {
			if writeThumbnailCanceled(w, r, err) {
				return
			}
			if errors.Is(err, sql.ErrNoRows) {
				writeKomgaThumbnailErrorOrHead(w, r, http.StatusNotFound, "NOT_FOUND", "Book not found.")
				return
			}
			s.writeDBError(w, r, err)
			return
		}
		s.writeKomgaThumbnailFallback(w, r, nil)
		return
	}
	thumbCtx := thumbnail.WithThumbnailBudgetStart(
		thumbnail.WithThumbnailDefer(r.Context(), r.URL.Query().Get("defer") == "1"),
		time.Now(),
	)
	data, ok, err := s.thumbs.GetBookCoverForThumbnail(thumbCtx, internalID)
	if writeThumbnailCanceled(w, r, err) {
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		writeKomgaThumbnailErrorOrHead(w, r, http.StatusNotFound, "NOT_FOUND", "Book not found.")
		return
	}
	if err != nil && !errors.Is(err, thumbnail.ErrCoverWarming) {
		if s.logger != nil {
			s.logger.Error("book thumbnail", "error", err)
		}
	}
	if !ok || err != nil {
		s.writeKomgaThumbnailFallback(w, r, err)
		return
	}
	s.writeKomgaCover(w, r, data)
}

// komgaBookPageThumbnail serves GET/HEAD /api/v1/books/{bookID}/pages/{pageNumber}/thumbnail.
// Strictly read-only / zero-implicit-unpack:
//   - pageNumber == 1 checks already-cached book_thumbnails first
//   - any page checks already-cached page bytes (cache.TypePage / cache.TypePDFPage)
//   - resizes through lowBandwidthWorkers + 40M pixel bomb guard
//   - cache miss always returns 404 private, no-store without opening any archive.
func (s *Server) komgaBookPageThumbnail(w http.ResponseWriter, r *http.Request) {
	book, err := s.store.BookByID(r.Context(), chi.URLParam(r, "bookID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeKomgaThumbnailErrorOrHead(w, r, http.StatusNotFound, "NOT_FOUND", "Book not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	pageNumber, err := strconv.Atoi(chi.URLParam(r, "pageNumber"))
	if err != nil || pageNumber < 1 {
		writeKomgaThumbnailErrorOrHead(w, r, http.StatusBadRequest, "INVALID_PAGE", "Page numbers start at 1.")
		return
	}
	if book.PageCount > 0 && pageNumber > book.PageCount {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-FK115-Cover-Status", "missing")
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if pageNumber == 1 && s.thumbs != nil {
		data, ok, tErr := s.thumbs.GetCachedBookThumbnail(r.Context(), book)
		if writeThumbnailCanceled(w, r, tErr) {
			return
		}
		if tErr == nil && ok && len(data.Bytes) > 0 {
			s.writeKomgaCover(w, r, data)
			return
		}
	}
	rawPage, hit := s.lookupCachedBookPage(r.Context(), book, pageNumber)
	if writeThumbnailCanceled(w, r, nil) {
		return
	}
	if hit && len(rawPage) > 0 {
		if thumbBytes := s.resampleCachedPageThumbnail(r.Context(), rawPage); len(thumbBytes) > 0 {
			s.writeKomgaCover(w, r, thumbnail.Data{Bytes: thumbBytes, MediaType: "image/jpeg"})
			return
		}
		if writeThumbnailCanceled(w, r, nil) {
			return
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-FK115-Cover-Status", "missing")
	w.WriteHeader(http.StatusNotFound)
}

// komgaPageImageHead serves HEAD /api/v1/books/{bookID}/pages/{pageNumber} without
// opening unindexed cold archives or triggering read progress, prefetch, or thumbnail generation.
func (s *Server) komgaPageImageHead(w http.ResponseWriter, r *http.Request) {
	book, err := s.store.BookByID(r.Context(), chi.URLParam(r, "bookID"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	pageNumber, err := strconv.Atoi(chi.URLParam(r, "pageNumber"))
	if err != nil || pageNumber < 1 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	pages, indexed := s.lookupCachedBookPages(r.Context(), book)
	if indexed {
		if pageNumber > len(pages) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if isEinkOffloadRequest(r) {
			s.serveKomgaEinkPageHead(w, r, book, pageNumber)
			return
		}
		entry := pages[pageNumber-1]
		mimeType := entry.MimeType
		if mimeType == "" {
			mimeType = "image/jpeg"
		}
		if !s.useLowBandwidth(r) {
			if cached, hit := s.lookupCachedBookPage(r.Context(), book, pageNumber); hit && len(cached) > 0 {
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
				return
			}
			if entry.UncompressedSize > 0 {
				w.Header().Set("Content-Length", strconv.FormatUint(entry.UncompressedSize, 10))
			}
		}
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Content-Type", mimeType)
		w.WriteHeader(http.StatusOK)
		return
	}
	// Cold archive without zip_indexes: NEVER open or unpack on HEAD.
	if book.PageCount > 0 && pageNumber > book.PageCount {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if isEinkOffloadRequest(r) {
		s.serveKomgaEinkPageHead(w, r, book, pageNumber)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "image/jpeg")
	w.WriteHeader(http.StatusOK)
}

func (s *Server) bookCacheCandidates(ctx context.Context, book database.Book) []database.Book {
	cands := []database.Book{book}
	if s.store != nil {
		if sources, _, err := s.store.UnionBookSourceBooks(ctx, book.ID); err == nil && len(sources) > 0 {
			for idx, src := range sources {
				if src.ID == "" || src.ID == book.ID {
					continue
				}
				// Always keep idx == 0 (the active highest-priority physical replica).
				// Secondary fallback layers (idx > 0) may only supply cached index/page data
				// when neither side is EPUB, PDF/non-PDF kind matches, and exact byte size matches.
				if idx > 0 {
					if archive.IsEPUB(book.Name) || archive.IsEPUB(src.Name) ||
						archive.IsPDF(book.Name) != archive.IsPDF(src.Name) ||
						src.Size <= 0 || src.Size != book.Size {
						continue
					}
				}
				cands = append(cands, src)
			}
		}
	}
	return cands
}

func (s *Server) lookupCachedBookPages(ctx context.Context, book database.Book) ([]archive.PageEntry, bool) {
	if s.store == nil {
		return nil, false
	}
	for _, cand := range s.bookCacheCandidates(ctx, book) {
		raw, ok, err := s.store.ArchiveIndexRawForVersion(ctx, cand.ID, archive.BookVersion(cand))
		if err != nil || !ok || raw == "" {
			continue
		}
		var pages []archive.PageEntry
		if json.Unmarshal([]byte(raw), &pages) == nil && len(pages) > 0 {
			return pages, true
		}
	}
	return nil, false
}

func (s *Server) lookupCachedBookPage(ctx context.Context, book database.Book, pageNumber int) ([]byte, bool) {
	if s.cache == nil || pageNumber < 1 {
		return nil, false
	}
	optCtx := database.WithOptionalCacheWrites(ctx, s.logger)
	for _, cand := range s.bookCacheCandidates(ctx, book) {
		ver := archive.BookVersion(cand)
		switch {
		case archive.IsPDF(cand.Name):
			key := fmt.Sprintf("%s:%s:%s:%d", cand.ID, pdfRenderCacheVersion, ver, pageNumber)
			if data, ok, err := s.cache.Get(optCtx, cache.TypePDFPage, key); err == nil && ok && len(data) > 0 {
				return data, true
			}
		case archive.IsEPUB(cand.Name):
			modes := make([]string, 0, 4)
			for _, m := range []string{cand.EPUBModeOverride, book.EPUBModeOverride, "auto", "comic"} {
				m = strings.TrimSpace(m)
				if m == "" {
					continue
				}
				dup := false
				for _, seen := range modes {
					if seen == m {
						dup = true
						break
					}
				}
				if !dup {
					modes = append(modes, m)
				}
			}
			for _, mode := range modes {
				key := fmt.Sprintf("%s:%s:epub:%s:%d", cand.ID, ver, mode, pageNumber)
				if data, ok, err := s.cache.Get(optCtx, cache.TypePage, key); err == nil && ok && len(data) > 0 {
					return data, true
				}
			}
		default:
			key := fmt.Sprintf("%s:%s:%d", cand.ID, ver, pageNumber)
			if data, ok, err := s.cache.Get(optCtx, cache.TypePage, key); err == nil && ok && len(data) > 0 {
				return data, true
			}
		}
	}
	return nil, false
}

func (s *Server) resampleCachedPageThumbnail(ctx context.Context, original []byte) []byte {
	spec := thumbnail.DefaultCoverPreset()
	if s != nil && s.thumbs != nil {
		spec = s.thumbs.ActiveCoverPreset()
	}
	return resampleCachedPageThumbnailWithSpec(ctx, original, spec.MaxEdge, spec.Quality)
}

func resampleCachedPageThumbnail(ctx context.Context, original []byte) []byte {
	spec := thumbnail.DefaultCoverPreset()
	return resampleCachedPageThumbnailWithSpec(ctx, original, spec.MaxEdge, spec.Quality)
}

func resampleCachedPageThumbnailWithSpec(ctx context.Context, original []byte, maxEdge, jpegQuality int) []byte {
	if maxEdge <= 0 {
		maxEdge = thumbnail.DefaultCoverPreset().MaxEdge
	}
	if jpegQuality <= 0 || jpegQuality > 100 {
		jpegQuality = thumbnail.DefaultCoverPreset().Quality
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(original))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 ||
		cfg.Width > 65535 || cfg.Height > 65535 ||
		cfg.Width > maxResamplePixels/cfg.Height {
		return nil
	}
	decodedPixels := cfg.Width * cfg.Height
	switch format {
	case "gif":
		if !singleGIFFrame(original) {
			return nil
		}
	case "webp":
		if animatedWebP(original) {
			return nil
		}
	case "png":
		if len(original) > 24 && original[24] == 16 {
			decodedPixels *= 2
		}
	case "jpeg":
	default:
		return nil
	}
	width, height := cfg.Width, cfg.Height
	if longEdge := max(width, height); longEdge > maxEdge {
		if width >= height {
			width = maxEdge
			height = max(1, int(int64(cfg.Height)*int64(width)/int64(cfg.Width)))
		} else {
			height = maxEdge
			width = max(1, int(int64(cfg.Width)*int64(height)/int64(cfg.Height)))
		}
	}
	if decodedPixels+width*height > maxResamplePixels {
		return nil
	}
	select {
	case lowBandwidthWorkers <- struct{}{}:
	case <-ctx.Done():
		return nil
	}
	defer func() { <-lowBandwidthWorkers }()
	if ctx.Err() != nil {
		return nil
	}
	img, _, err := image.Decode(bytes.NewReader(original))
	if err != nil || img.Bounds().Dx() != cfg.Width || img.Bounds().Dy() != cfg.Height {
		return nil
	}
	dst := image.NewRGBA(image.Rect(0, 0, width, height))
	stddraw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.White}, image.Point{}, stddraw.Src)
	if width != cfg.Width || height != cfg.Height {
		scaled := image.NewRGBA(image.Rect(0, 0, width, height))
		xdraw.CatmullRom.Scale(scaled, scaled.Bounds(), img, img.Bounds(), xdraw.Src, nil)
		stddraw.Draw(dst, dst.Bounds(), scaled, scaled.Bounds().Min, stddraw.Over)
	} else {
		stddraw.Draw(dst, dst.Bounds(), img, img.Bounds().Min, stddraw.Over)
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: jpegQuality}); err != nil {
		return nil
	}
	return out.Bytes()
}
