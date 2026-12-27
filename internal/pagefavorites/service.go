package pagefavorites

// INVARIANT(§2.10)

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	stddraw "image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/einkimg"
)

const (
	// MaxPageFavoriteImageBytes caps raw persisted single-page favorite image size (AT-16).
	MaxPageFavoriteImageBytes = 32 << 20
	// PageFavoriteThumbMaxEdge bounds generated waterfall preview thumbnail max edge (AT-16).
	PageFavoriteThumbMaxEdge = 640
	thumbJPEGQuality         = 85
	cropTolerance            = 1.0001
	maxConcurrentDecodes     = 2
)

var (
	ErrPageOutOfRange   = errors.New("page number out of range")
	ErrInvalidCrop      = errors.New("crop coordinates must be normalized within [0, 1]")
	ErrImageTooLarge    = errors.New("page image exceeds maximum allowed size")
	ErrInvalidImage     = errors.New("page image is invalid or in an unsupported format")
	ErrFavoriteNotFound = errors.New("page favorite not found")
	ErrAssetMissing     = errors.New("page favorite image asset not found on disk")
)

// DefaultFullPageCrop represents a full-page favorite with no sub-panel crop.
var DefaultFullPageCrop = [4]float64{0, 0, 1, 1}

// Service manages self-contained persistent copies and SQLite metadata for single-page favorites.
type Service struct {
	store     *database.Store
	archive   *archive.Service
	rootDir   string
	logger    *slog.Logger
	assetMu   sync.Mutex
	decodeSem chan struct{}
}

// New constructs a PageFavorites service persisting originals and thumbnails under <dataDir>/page-favorites/.
func New(store *database.Store, arch *archive.Service, dataDir string, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	}
	base := strings.TrimSpace(dataDir)
	if base == "" && store != nil && strings.TrimSpace(store.Path()) != "" {
		base = filepath.Dir(store.Path())
	}
	rootDir := ""
	if base != "" {
		rootDir = filepath.Join(base, "page-favorites")
	}
	svc := &Service{
		store:     store,
		archive:   arch,
		rootDir:   rootDir,
		logger:    logger,
		decodeSem: make(chan struct{}, maxConcurrentDecodes),
	}
	if store != nil {
		store.SetPageFavoriteAssetCleanup(svc.RemoveOrphanAssets)
	}
	return svc
}

// RootDir returns the root directory holding page-favorites/{originals,thumbs}.
func (s *Service) RootDir() string {
	if s == nil {
		return ""
	}
	return s.rootDir
}

// NormalizeCrop validates optional normalized [x, y, w, h] coordinates and defaults nil to [0, 0, 1, 1].
func NormalizeCrop(crop *[4]float64) ([4]float64, error) {
	if crop == nil {
		return DefaultFullPageCrop, nil
	}
	x, y, w, h := crop[0], crop[1], crop[2], crop[3]
	for _, v := range crop {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return [4]float64{}, ErrInvalidCrop
		}
	}
	if x < 0 || x >= 1 || y < 0 || y >= 1 || w <= 0 || w > 1 || h <= 0 || h > 1 {
		return [4]float64{}, ErrInvalidCrop
	}
	if x+w > cropTolerance || y+h > cropTolerance {
		return [4]float64{}, ErrInvalidCrop
	}
	if x+w > 1 {
		w = 1 - x
	}
	if y+h > 1 {
		h = 1 - y
	}
	return [4]float64{x, y, w, h}, nil
}

// ListBookFavorites lists the caller's saved page favorites for bookID after enforcing access & NSFW visibility.
func (s *Service) ListBookFavorites(ctx context.Context, bookID string) (database.Book, []database.PageFavorite, error) {
	book, err := s.store.BookByID(ctx, bookID)
	if err != nil {
		return database.Book{}, nil, err
	}
	userID := database.UserIDFromContext(ctx)
	items, err := s.store.ListBookPageFavorites(ctx, userID, book.ID)
	if err != nil {
		return database.Book{}, nil, err
	}
	return book, items, nil
}

// Create persists an independent full-resolution copy + 640px preview thumbnail of pageNumber
// for bookID and records decoupled metadata in SQLite. Duplicate clicks return (existing, false, nil).
func (s *Service) Create(
	ctx context.Context,
	bookID string,
	pageNumber int,
	cropPtr *[4]float64,
) (database.PageFavorite, bool, error) {
	if pageNumber < 1 {
		return database.PageFavorite{}, false, ErrPageOutOfRange
	}
	crop, err := NormalizeCrop(cropPtr)
	if err != nil {
		return database.PageFavorite{}, false, err
	}
	book, err := s.store.BookByID(ctx, bookID)
	if err != nil {
		return database.PageFavorite{}, false, err
	}
	series, err := s.store.SeriesByID(ctx, book.SeriesID)
	if err != nil {
		return database.PageFavorite{}, false, err
	}

	userID := database.UserIDFromContext(ctx)
	// Fast idempotency check before reading any archive bytes (UD-01).
	if existing, ok, err := s.store.FindPageFavoriteBySlot(ctx, userID, book.ID, pageNumber, crop); err != nil {
		return database.PageFavorite{}, false, err
	} else if ok {
		existing.SourceAvailable = true
		existing.BookPublicID = book.PublicID()
		existing.SeriesPublicID = series.PublicID()
		return existing, false, nil
	}

	if book.PageCount > 0 && pageNumber > book.PageCount {
		return database.PageFavorite{}, false, ErrPageOutOfRange
	}
	if s.archive == nil {
		return database.PageFavorite{}, false, errors.New("archive service unavailable")
	}

	pageData, err := s.archive.ReadPage(database.WithOptionalCacheWrites(ctx, s.logger), book, pageNumber)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return database.PageFavorite{}, false, ErrPageOutOfRange
		}
		return database.PageFavorite{}, false, err
	}
	if pageData.TotalPages > 0 && pageNumber > pageData.TotalPages {
		return database.PageFavorite{}, false, ErrPageOutOfRange
	}
	if len(pageData.Data) == 0 {
		return database.PageFavorite{}, false, ErrInvalidImage
	}
	if len(pageData.Data) > MaxPageFavoriteImageBytes {
		return database.PageFavorite{}, false, ErrImageTooLarge
	}

	prepared, err := s.prepareAssetsBounded(ctx, pageData.Data)
	if err != nil {
		return database.PageFavorite{}, false, err
	}

	fav := s.buildFavoriteRecord(ctx, userID, book, series, pageNumber, crop, prepared)
	return s.persistFavoriteAtomic(ctx, fav, pageData.Data, prepared.thumbBytes, book.PublicID(), series.PublicID())
}

type preparedAssets struct {
	sha256Hex  string
	origRel    string
	thumbRel   string
	mimeType   string
	width      int
	height     int
	byteSize   int64
	thumbBytes []byte
}

func (s *Service) prepareAssetsBounded(ctx context.Context, raw []byte) (preparedAssets, error) {
	if s.decodeSem != nil {
		select {
		case s.decodeSem <- struct{}{}:
			defer func() { <-s.decodeSem }()
		case <-ctx.Done():
			return preparedAssets{}, ctx.Err()
		}
	}
	return preparePageFavoriteAssets(raw)
}

func preparePageFavoriteAssets(raw []byte) (preparedAssets, error) {
	cfg, format, err := einkimg.CheckImageSafe(raw)
	if err != nil {
		if errors.Is(err, einkimg.ErrImageTooLarge) {
			return preparedAssets{}, fmt.Errorf("%w: %w", ErrImageTooLarge, err)
		}
		return preparedAssets{}, fmt.Errorf("%w: %w", ErrInvalidImage, err)
	}
	mimeType, ext, ok := canonicalImageFormat(format)
	if !ok {
		return preparedAssets{}, fmt.Errorf("%w: unsupported format %q", ErrInvalidImage, format)
	}
	srcImg, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return preparedAssets{}, fmt.Errorf("%w: %w", ErrInvalidImage, err)
	}
	thumbBytes, err := encodeThumbnailJPEG(srcImg, cfg.Width, cfg.Height, PageFavoriteThumbMaxEdge)
	if err != nil {
		return preparedAssets{}, fmt.Errorf("encode page favorite thumbnail: %w", err)
	}

	sum := sha256.Sum256(raw)
	shaHex := hex.EncodeToString(sum[:])
	shard := shaHex[:2]
	return preparedAssets{
		sha256Hex:  shaHex,
		origRel:    "originals/" + shard + "/" + shaHex + ext,
		thumbRel:   "thumbs/" + shard + "/" + shaHex + ".jpg",
		mimeType:   mimeType,
		width:      cfg.Width,
		height:     cfg.Height,
		byteSize:   int64(len(raw)),
		thumbBytes: thumbBytes,
	}, nil
}

func canonicalImageFormat(format string) (mimeType, ext string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "jpeg", "jpg":
		return "image/jpeg", ".jpg", true
	case "png":
		return "image/png", ".png", true
	case "webp":
		return "image/webp", ".webp", true
	case "gif":
		return "image/gif", ".gif", true
	default:
		return "", "", false
	}
}

func encodeThumbnailJPEG(src image.Image, srcW, srcH, maxEdge int) ([]byte, error) {
	tw, th := scaledBounds(srcW, srcH, maxEdge)
	dst := image.NewRGBA(image.Rect(0, 0, tw, th))
	stddraw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.White}, image.Point{}, stddraw.Src)
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), stddraw.Over, nil)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: thumbJPEGQuality}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func scaledBounds(w, h, maxEdge int) (int, int) {
	if w <= 0 || h <= 0 || maxEdge <= 0 {
		return max(1, w), max(1, h)
	}
	if w <= maxEdge && h <= maxEdge {
		return w, h
	}
	if w >= h {
		return maxEdge, max(1, h*maxEdge/w)
	}
	return max(1, w*maxEdge/h), maxEdge
}

func (s *Service) buildFavoriteRecord(
	ctx context.Context,
	userID string,
	book database.Book,
	series database.Series,
	pageNumber int,
	crop [4]float64,
	assets preparedAssets,
) database.PageFavorite {
	seriesMeta, _ := s.store.SeriesMetadataByID(ctx, series)
	bookMeta, _, _ := s.store.BookMetadataByID(ctx, book.ID)

	seriesTitle := strings.TrimSpace(seriesMeta.Title)
	if seriesTitle == "" {
		seriesTitle = strings.TrimSpace(series.Name)
	}
	bookTitle := strings.TrimSpace(bookMeta.Title)
	if bookTitle == "" {
		bookTitle = strings.TrimSpace(book.Name)
	}
	bookNumber := strings.TrimSpace(bookMeta.Number)
	if bookNumber == "" && book.NumberSort > 0 {
		bookNumber = strconv.FormatFloat(book.NumberSort, 'f', -1, 64)
	}
	var bgmID int64
	if bookMeta.BgmSubjectID > 0 {
		bgmID = bookMeta.BgmSubjectID
	} else if seriesMeta.BgmSubjectID != nil && *seriesMeta.BgmSubjectID > 0 {
		bgmID = *seriesMeta.BgmSubjectID
	}
	extSourceID := strings.TrimSpace(seriesMeta.ExtSourceID)
	extEntryID := strings.TrimSpace(seriesMeta.ExtEntryID)
	if extEntryID == "" {
		extSourceID = strings.TrimSpace(bookMeta.ExtSourceID)
		extEntryID = strings.TrimSpace(bookMeta.ExtEntryID)
	}
	fingerprint := ""
	if sha1Hex := strings.ToLower(strings.TrimSpace(book.SHA1)); sha1Hex != "" && book.Size > 0 {
		fingerprint = fmt.Sprintf("sha1:%s:size:%d", sha1Hex, book.Size)
	}

	return database.PageFavorite{
		UserID:                 userID,
		BookID:                 book.ID,
		SeriesID:               series.ID,
		PageNumber:             pageNumber,
		CropX:                  crop[0],
		CropY:                  crop[1],
		CropW:                  crop[2],
		CropH:                  crop[3],
		SeriesTitle:            seriesTitle,
		BookTitle:              bookTitle,
		BookNumberLabel:        bookNumber,
		BgmSubjectID:           bgmID,
		ExtSourceID:            extSourceID,
		ExtEntryID:             extEntryID,
		OriginalFileName:       book.Name,
		BookContentFingerprint: fingerprint,
		IsNSFW:                 seriesMeta.IsNSFW || bookMeta.BgmIsNSFW,
		ContentSHA256:          assets.sha256Hex,
		ImageRelPath:           assets.origRel,
		ThumbRelPath:           assets.thumbRel,
		MimeType:               assets.mimeType,
		Width:                  assets.width,
		Height:                 assets.height,
		ByteSize:               assets.byteSize,
	}
}

func (s *Service) persistFavoriteAtomic(
	ctx context.Context,
	fav database.PageFavorite,
	origBytes, thumbBytes []byte,
	bookPubID, seriesPubID string,
) (database.PageFavorite, bool, error) {
	if s.rootDir == "" {
		return database.PageFavorite{}, false, errors.New("page favorites storage directory not configured")
	}
	origFull, err := s.resolveAssetPath(fav.ImageRelPath)
	if err != nil {
		return database.PageFavorite{}, false, err
	}
	thumbFull, err := s.resolveAssetPath(fav.ThumbRelPath)
	if err != nil {
		return database.PageFavorite{}, false, err
	}

	// Serialize asset disk writes with ref-counted deletes so concurrent create/delete
	// on identical content_sha256 can never unlink a live referenced file.
	s.assetMu.Lock()
	defer s.assetMu.Unlock()

	origCreated, err := writeFileIfMissingAtomic(origFull, origBytes)
	if err != nil {
		return database.PageFavorite{}, false, fmt.Errorf("write favorite original: %w", err)
	}
	thumbCreated, err := writeFileIfMissingAtomic(thumbFull, thumbBytes)
	if err != nil {
		if origCreated {
			_ = os.Remove(origFull)
		}
		return database.PageFavorite{}, false, fmt.Errorf("write favorite thumbnail: %w", err)
	}

	saved, created, err := s.store.CreatePageFavorite(ctx, fav)
	if err != nil {
		// Clean up newly written files only if no existing DB row references them.
		hasImg, hasThumb, refErr := s.store.HasPageFavoriteAssetRef(ctx, fav.ImageRelPath, fav.ThumbRelPath)
		if refErr == nil {
			if origCreated && !hasImg {
				_ = os.Remove(origFull)
			}
			if thumbCreated && !hasThumb {
				_ = os.Remove(thumbFull)
			}
		}
		return database.PageFavorite{}, false, err
	}
	saved.SourceAvailable = true
	saved.BookPublicID = bookPubID
	saved.SeriesPublicID = seriesPubID
	return saved, created, nil
}

// DeleteByID removes favID owned by the caller and unlinks disk files only when global refcount == 0.
func (s *Service) DeleteByID(ctx context.Context, favID string) (bool, error) {
	userID := database.UserIDFromContext(ctx)
	s.assetMu.Lock()
	defer s.assetMu.Unlock()
	deleted, orphanImg, orphanThumb, err := s.store.DeletePageFavoriteByID(ctx, userID, favID)
	if err != nil || !deleted {
		return deleted, err
	}
	s.removeOrphanAssetLocked(orphanImg)
	s.removeOrphanAssetLocked(orphanThumb)
	return true, nil
}

// DeleteByBookPage removes the caller's full-page favorite for (bookID, pageNumber).
func (s *Service) DeleteByBookPage(ctx context.Context, bookID string, pageNumber int) (bool, error) {
	if pageNumber < 1 {
		return false, ErrPageOutOfRange
	}
	book, err := s.store.BookByID(ctx, bookID)
	if err != nil {
		return false, err
	}
	userID := database.UserIDFromContext(ctx)
	s.assetMu.Lock()
	defer s.assetMu.Unlock()
	deleted, orphanImg, orphanThumb, err := s.store.DeletePageFavoriteByBookPage(ctx, userID, book.ID, pageNumber, DefaultFullPageCrop)
	if err != nil || !deleted {
		return deleted, err
	}
	s.removeOrphanAssetLocked(orphanImg)
	s.removeOrphanAssetLocked(orphanThumb)
	return true, nil
}

// RemoveOrphanAssets removes disk copies whose global SQLite refcount is verified zero under assetMu.
func (s *Service) RemoveOrphanAssets(rels []string) {
	if s == nil || len(rels) == 0 || s.rootDir == "" || s.store == nil {
		return
	}
	s.assetMu.Lock()
	defer s.assetMu.Unlock()
	ctx := context.Background()
	for _, rel := range rels {
		if rel == "" {
			continue
		}
		hasImg, hasThumb, err := s.store.HasPageFavoriteAssetRef(ctx, rel, rel)
		if err != nil || hasImg || hasThumb {
			continue
		}
		s.removeOrphanAssetLocked(rel)
	}
}

// ReadAsset reads either the thumbnail or full original image directly from <dataDir>/page-favorites/
// with strict owner & live NSFW verification and zero archive/remote I/O (UD-01).
func (s *Service) ReadAsset(ctx context.Context, favID string, thumb bool) ([]byte, string, database.PageFavorite, error) {
	userID := database.UserIDFromContext(ctx)
	fav, err := s.store.GetPageFavoriteByID(ctx, userID, favID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", database.PageFavorite{}, ErrFavoriteNotFound
	}
	if err != nil {
		return nil, "", database.PageFavorite{}, err
	}
	effectiveNSFW, err := s.store.IsPageFavoriteEffectiveNSFW(ctx, fav)
	if err != nil {
		return nil, "", database.PageFavorite{}, err
	}
	fav.IsNSFW = effectiveNSFW
	if effectiveNSFW && !s.store.ShowNSFW(ctx) {
		return nil, "", database.PageFavorite{}, ErrFavoriteNotFound
	}

	rel := fav.ImageRelPath
	mimeType := fav.MimeType
	if thumb {
		rel = fav.ThumbRelPath
		mimeType = "image/jpeg"
	}
	fullPath, err := s.resolveAssetPath(rel)
	if err != nil {
		return nil, "", database.PageFavorite{}, ErrAssetMissing
	}
	data, err := os.ReadFile(fullPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", database.PageFavorite{}, ErrAssetMissing
	}
	if err != nil {
		return nil, "", database.PageFavorite{}, err
	}
	return data, mimeType, fav, nil
}

func (s *Service) removeOrphanAssetLocked(rel string) {
	if rel == "" || s.rootDir == "" {
		return
	}
	full, err := s.resolveAssetPath(rel)
	if err != nil {
		return
	}
	_ = os.Remove(full)
}

func (s *Service) resolveAssetPath(rel string) (string, error) {
	if s.rootDir == "" || strings.TrimSpace(rel) == "" {
		return "", errors.New("empty asset path")
	}
	cleaned := filepath.Clean(filepath.FromSlash(rel))
	if filepath.IsAbs(cleaned) || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", errors.New("invalid relative asset path")
	}
	full := filepath.Join(s.rootDir, cleaned)
	relCheck, err := filepath.Rel(s.rootDir, full)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", errors.New("asset path escapes root directory")
	}
	return full, nil
}

func writeFileIfMissingAtomic(targetPath string, data []byte) (created bool, err error) {
	if info, statErr := os.Stat(targetPath); statErr == nil && !info.IsDir() && info.Size() == int64(len(data)) {
		return false, nil
	}
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(dir, ".pf-*.tmp")
	if err != nil {
		return false, err
	}
	tmpName := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if err := os.Rename(tmpName, targetPath); err != nil {
		return false, err
	}
	renamed = true
	return true, nil
}
