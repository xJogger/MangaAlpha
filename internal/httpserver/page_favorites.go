package httpserver

// INVARIANT(§2.10)

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/go-chi/chi/v5"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/pagefavorites"
)

func (s *Server) registerPageFavoriteRoutes(r chi.Router) {
	r.Get("/books/{bookID}/page-favorites", s.komgaBookPageFavorites)
	r.Post("/books/{bookID}/page-favorites", s.komgaCreateBookPageFavorite)
	r.Delete("/books/{bookID}/page-favorites/{pageNumber}", s.komgaDeleteBookPageFavorite)

	r.Get("/page-favorites", s.komgaListPageFavorites)
	r.Delete("/page-favorites/{id}", s.komgaDeletePageFavorite)
	r.Get("/page-favorites/{id}/thumbnail", s.komgaPageFavoriteThumbnail)
	r.Head("/page-favorites/{id}/thumbnail", s.komgaPageFavoriteThumbnail)
	r.Get("/page-favorites/{id}/image", s.komgaPageFavoriteImage)
	r.Head("/page-favorites/{id}/image", s.komgaPageFavoriteImage)
}

type pageFavoriteBookItemDTO struct {
	ID         string     `json:"id"`
	PageNumber int        `json:"pageNumber"`
	Crop       [4]float64 `json:"crop"`
	CreatedAt  string     `json:"createdAt"`
}

type pageFavoriteDTO struct {
	ID              string     `json:"id"`
	BookID          string     `json:"bookId"`
	SeriesID        string     `json:"seriesId"`
	PageNumber      int        `json:"pageNumber"`
	Crop            [4]float64 `json:"crop"`
	SeriesTitle     string     `json:"seriesTitle"`
	BookTitle       string     `json:"bookTitle"`
	BookNumberLabel string     `json:"bookNumberLabel"`
	BgmSubjectID    int64      `json:"bgmSubjectId"`
	IsNSFW          bool       `json:"isNsfw"`
	Width           int        `json:"width"`
	Height          int        `json:"height"`
	MimeType        string     `json:"mimeType"`
	ByteSize        int64      `json:"byteSize"`
	SourceAvailable bool       `json:"sourceAvailable"`
	ThumbnailURL    string     `json:"thumbnailUrl"`
	ImageURL        string     `json:"imageUrl"`
	DownloadURL     string     `json:"downloadUrl"`
	CreatedAt       string     `json:"createdAt"`
}

func formatPageFavoriteTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func toPageFavoriteDTO(item database.PageFavorite) pageFavoriteDTO {
	bookID := ""
	seriesID := ""
	if item.SourceAvailable {
		bookID = item.BookPublicID
		if bookID == "" {
			bookID = item.BookID
		}
		seriesID = item.SeriesPublicID
		if seriesID == "" {
			seriesID = item.SeriesID
		}
	}
	return pageFavoriteDTO{
		ID:              item.ID,
		BookID:          bookID,
		SeriesID:        seriesID,
		PageNumber:      item.PageNumber,
		Crop:            [4]float64{item.CropX, item.CropY, item.CropW, item.CropH},
		SeriesTitle:     item.SeriesTitle,
		BookTitle:       item.BookTitle,
		BookNumberLabel: item.BookNumberLabel,
		BgmSubjectID:    item.BgmSubjectID,
		IsNSFW:          item.IsNSFW,
		Width:           item.Width,
		Height:          item.Height,
		MimeType:        item.MimeType,
		ByteSize:        item.ByteSize,
		SourceAvailable: item.SourceAvailable,
		ThumbnailURL:    "/api/v1/page-favorites/" + item.ID + "/thumbnail",
		ImageURL:        "/api/v1/page-favorites/" + item.ID + "/image",
		DownloadURL:     "/api/v1/page-favorites/" + item.ID + "/image?download=1",
		CreatedAt:       formatPageFavoriteTime(item.CreatedAt),
	}
}

func (s *Server) komgaBookPageFavorites(w http.ResponseWriter, r *http.Request) {
	if s.pageFavorites == nil {
		writeError(w, http.StatusServiceUnavailable, "DB_UNAVAILABLE", "Page favorites service unavailable.")
		return
	}
	rawID := chi.URLParam(r, "bookID")
	book, items, err := s.pageFavorites.ListBookFavorites(r.Context(), rawID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			if s.tryServeVirtualChapterPageFavorites(w, r, rawID) {
				return
			}
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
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
		"bookId": book.PublicID(),
		"items":  out,
	})
}

func (s *Server) komgaCreateBookPageFavorite(w http.ResponseWriter, r *http.Request) {
	if s.pageFavorites == nil {
		writeError(w, http.StatusServiceUnavailable, "DB_UNAVAILABLE", "Page favorites service unavailable.")
		return
	}
	var req struct {
		PageNumber int         `json:"pageNumber"`
		Crop       *[4]float64 `json:"crop"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.PageNumber < 1 {
		writeError(w, http.StatusBadRequest, "INVALID_PAGE", "Page numbers start at 1.")
		return
	}
	bookID := chi.URLParam(r, "bookID")
	saved, created, err := s.pageFavorites.Create(r.Context(), bookID, req.PageNumber, req.Crop)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) && s.tryCreateVirtualChapterPageFavorite(w, r, bookID, req.PageNumber, req.Crop) {
			return
		}
		s.writePageFavoriteCreateError(w, r, bookID, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, status, toPageFavoriteDTO(saved))
}

func (s *Server) writePageFavoriteCreateError(w http.ResponseWriter, r *http.Request, bookID string, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
	case errors.Is(err, pagefavorites.ErrPageOutOfRange):
		writeError(w, http.StatusBadRequest, "INVALID_PAGE", "Page number is out of range.")
	case errors.Is(err, pagefavorites.ErrInvalidCrop):
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
	case errors.Is(err, pagefavorites.ErrImageTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "IMAGE_TOO_LARGE", "Page image exceeds maximum favorite size.")
	case errors.Is(err, pagefavorites.ErrInvalidImage):
		writeError(w, http.StatusUnprocessableEntity, "IMAGE_INVALID", "Page image is invalid or unsupported.")
	default:
		if book, bErr := s.store.BookByID(r.Context(), bookID); bErr == nil {
			s.archiveErrorForBookModel(r.Context(), w, book, err)
			return
		}
		s.writeDBError(w, r, err)
	}
}

func (s *Server) komgaDeleteBookPageFavorite(w http.ResponseWriter, r *http.Request) {
	if s.pageFavorites == nil {
		writeError(w, http.StatusServiceUnavailable, "DB_UNAVAILABLE", "Page favorites service unavailable.")
		return
	}
	pageNumber, err := strconv.Atoi(chi.URLParam(r, "pageNumber"))
	if err != nil || pageNumber < 1 {
		writeError(w, http.StatusBadRequest, "INVALID_PAGE", "Page numbers start at 1.")
		return
	}
	rawID := chi.URLParam(r, "bookID")
	deleted, err := s.pageFavorites.DeleteByBookPage(r.Context(), rawID, pageNumber)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			if s.tryDeleteVirtualChapterPageFavorite(w, r, rawID, pageNumber) {
				return
			}
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Book not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Page favorite not found.")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) komgaListPageFavorites(w http.ResponseWriter, r *http.Request) {
	page := max(0, intQuery(r, "page", 0))
	size := database.ClampPageFavoritesSize(intQuery(r, "size", 48))
	q := database.PageFavoriteQuery{
		Page:     page,
		Size:     size,
		Search:   r.URL.Query().Get("search"),
		SeriesID: r.URL.Query().Get("seriesId"),
	}
	items, total, err := s.store.ListPageFavorites(r.Context(), q)
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	dtos := make([]pageFavoriteDTO, 0, len(items))
	for _, item := range items {
		dtos = append(dtos, toPageFavoriteDTO(item))
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, makePage(dtos, page, size, total, false))
}

func (s *Server) komgaDeletePageFavorite(w http.ResponseWriter, r *http.Request) {
	if s.pageFavorites == nil {
		writeError(w, http.StatusServiceUnavailable, "DB_UNAVAILABLE", "Page favorites service unavailable.")
		return
	}
	deleted, err := s.pageFavorites.DeleteByID(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.writeDBError(w, r, err)
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Page favorite not found.")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) komgaPageFavoriteThumbnail(w http.ResponseWriter, r *http.Request) {
	s.servePageFavoriteAsset(w, r, true)
}

func (s *Server) komgaPageFavoriteImage(w http.ResponseWriter, r *http.Request) {
	s.servePageFavoriteAsset(w, r, false)
}

func (s *Server) servePageFavoriteAsset(w http.ResponseWriter, r *http.Request, thumb bool) {
	if s.pageFavorites == nil {
		writeError(w, http.StatusServiceUnavailable, "DB_UNAVAILABLE", "Page favorites service unavailable.")
		return
	}
	data, mimeType, fav, err := s.pageFavorites.ReadAsset(r.Context(), chi.URLParam(r, "id"), thumb)
	if err != nil {
		if errors.Is(err, pagefavorites.ErrFavoriteNotFound) || errors.Is(err, pagefavorites.ErrAssetMissing) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Page favorite not found.")
			return
		}
		s.writeDBError(w, r, err)
		return
	}
	principal, _ := s.currentPrincipal(r)
	variant := "-orig"
	if thumb {
		variant = "-thumb"
	}
	etag := `"` + fav.ContentSHA256 + variant + `"`
	writePrivateAuthVary(w, r, principal)
	if len(w.Header().Values("Set-Cookie")) > 0 {
		w.Header().Set("Cache-Control", "private, no-store")
	} else if fav.IsNSFW {
		w.Header().Set("Cache-Control", "private, no-cache")
	} else {
		w.Header().Set("Cache-Control", "private, max-age=86400, immutable")
	}
	w.Header().Set("ETag", etag)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if !thumb && isTruthyQueryParam(r.URL.Query().Get("download")) {
		w.Header().Set("Content-Disposition", buildPageFavoriteDisposition(fav, mimeType))
	} else if matchesETag(r, etag, false) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func isTruthyQueryParam(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

func buildPageFavoriteDisposition(fav database.PageFavorite, mimeType string) string {
	ext := pageFavoriteExtForMIME(mimeType)
	parts := make([]string, 0, 3)
	if s := sanitizeDownloadSegment(fav.SeriesTitle, 48); s != "" {
		parts = append(parts, s)
	}
	if b := sanitizeDownloadSegment(fav.BookTitle, 48); b != "" && b != sanitizeDownloadSegment(fav.SeriesTitle, 48) {
		parts = append(parts, b)
	}
	parts = append(parts, fmt.Sprintf("p%d", fav.PageNumber))
	utf8Name := strings.Join(parts, "-") + ext
	asciiFallback := fmt.Sprintf("page-%s-p%d%s", fav.ID, fav.PageNumber, ext)
	return fmt.Sprintf(`attachment; filename=%q; filename*=UTF-8''%s`, asciiFallback, rfc5987Encode(utf8Name))
}

var pageFavoriteExtByMIME = map[string]string{
	"image/png":  ".png",
	"image/webp": ".webp",
	"image/gif":  ".gif",
}

func pageFavoriteExtForMIME(mimeType string) string {
	if ext, ok := pageFavoriteExtByMIME[strings.ToLower(strings.TrimSpace(mimeType))]; ok {
		return ext
	}
	return ".jpg"
}

func sanitizeDownloadSegment(raw string, maxRunes int) string {
	var b strings.Builder
	count := 0
	for _, r := range strings.TrimSpace(raw) {
		if count >= maxRunes {
			break
		}
		if unicode.IsControl(r) {
			continue
		}
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|', ';':
			r = '_'
		}
		b.WriteRune(r)
		count++
	}
	return strings.Trim(strings.TrimSpace(b.String()), "._-")
}

func rfc5987Encode(s string) string {
	escaped := url.QueryEscape(s)
	return strings.ReplaceAll(escaped, "+", "%20")
}
