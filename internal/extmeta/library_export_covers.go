// Dual-layer disk-only cover reader for offline SQLite library export (originals first, legacy fallback).
// INVARIANT(§2.7)

package extmeta

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"image"
	"image/color"
	stddraw "image/draw"
	"image/jpeg"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	xdraw "golang.org/x/image/draw"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/einkimg"
	"github.com/xJogger/fake-komga-115/internal/importedcover"
)

const (
	CoverQualityDerived  = "derived"
	CoverQualityOriginal = "original"

	maxExportDerivedCoverBytes int64 = 1 << 20 // 1 MiB compact sharing cap
)

func initExportMetaV2SchemaWithQuality(ctx context.Context, db *sql.DB, coverMode, coverQuality string, includeProgress bool) error {
	if err := initExportMetaV2Schema(ctx, db, coverMode, includeProgress); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `INSERT OR REPLACE INTO meta(key, value) VALUES('cover_quality', ?)`, coverQuality); err != nil {
		return fmt.Errorf("write export cover quality meta: %w", err)
	}
	return nil
}

// NormalizeExportCoverQuality validates and normalizes the SQLite export cover quality enum.
func NormalizeExportCoverQuality(raw string) (string, error) {
	q := strings.ToLower(strings.TrimSpace(raw))
	if q == "" {
		return CoverQualityDerived, nil
	}
	switch q {
	case CoverQualityDerived, CoverQualityOriginal:
		return q, nil
	default:
		return "", fmt.Errorf("%w: unsupported coverQuality %q", ErrInvalidConfig, raw)
	}
}

type exportCoverConfig struct {
	Quality     string
	MaxEdge     int
	JPEGQuality int
}

func (m *Manager) resolveExportCoverConfig(ctx context.Context, rawQuality string) exportCoverConfig {
	quality, err := NormalizeExportCoverQuality(rawQuality)
	if err != nil {
		quality = CoverQualityDerived
	}
	preset := database.CoverSizePresetHD
	if m != nil && m.store != nil {
		if p, pErr := m.store.CoverSizePreset(ctx); pErr == nil {
			preset = database.NormalizeCoverSizePreset(p)
		}
	}
	maxEdge, jpegQ := exportDerivedSpecForPreset(preset)
	return exportCoverConfig{Quality: quality, MaxEdge: maxEdge, JPEGQuality: jpegQ}
}

func exportDerivedSpecForPreset(preset string) (int, int) {
	switch preset {
	case database.CoverSizePresetCompact:
		return 420, 78
	case database.CoverSizePresetUHD:
		return 800, 85
	default:
		return 600, 82
	}
}

func finalizeExportCoverBlob(raw []byte, cfg exportCoverConfig) []byte {
	if len(raw) == 0 || int64(len(raw)) > maxSQLiteBlobCoverBytes {
		return nil
	}
	if cfg.Quality == CoverQualityOriginal {
		return raw
	}
	return compactDerivedExportCover(raw, cfg.MaxEdge, cfg.JPEGQuality)
}

func compactDerivedExportCover(raw []byte, maxEdge, quality int) []byte {
	if maxEdge <= 0 {
		maxEdge = 600
	}
	if quality <= 0 || quality > 100 {
		quality = 82
	}
	imgCfg, _, err := einkimg.CheckImageSafe(raw)
	if err != nil {
		return nil
	}
	if imgCfg.Width <= maxEdge && imgCfg.Height <= maxEdge && int64(len(raw)) <= maxExportDerivedCoverBytes {
		return raw
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	dstW, dstH := exportScaledDims(imgCfg.Width, imgCfg.Height, maxEdge)
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	stddraw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.White}, image.Point{}, stddraw.Src)
	if dstW != imgCfg.Width || dstH != imgCfg.Height {
		xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), stddraw.Over, nil)
	} else {
		stddraw.Draw(dst, dst.Bounds(), src, src.Bounds().Min, stddraw.Over)
	}
	return encodeExportJPEGWithinCap(dst, quality)
}

func exportScaledDims(width, height, maxEdge int) (int, int) {
	if width <= 0 || height <= 0 || maxEdge <= 0 || (width <= maxEdge && height <= maxEdge) {
		return width, height
	}
	if width >= height {
		return maxEdge, max(1, (height*maxEdge+width/2)/width)
	}
	return max(1, (width*maxEdge+height/2)/height), maxEdge
}

func encodeExportJPEGWithinCap(dst image.Image, initialQuality int) []byte {
	qualities := []int{initialQuality}
	for _, fallback := range []int{70, 55, 42} {
		if fallback < initialQuality {
			qualities = append(qualities, fallback)
		}
	}
	for _, q := range qualities {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: q}); err != nil {
			return nil
		}
		if int64(buf.Len()) <= maxExportDerivedCoverBytes {
			return buf.Bytes()
		}
	}
	return nil
}

var (
	exportBangumiOrigTiers = []string{database.BangumiCoverTierLarge, database.BangumiCoverTierCommon}
	exportBangumiOrigExts  = []string{".jpg", ".png", ".webp", ".gif"}
	exportBangumiFlatExts  = []string{".jpg", ".webp", ".png", ".gif"}
)

type exportCoverCandidate struct {
	SourceID  string
	EntryID   string
	CoverKind string
	CoverRef  string
}

// readExportSeriesCover strictly reads pre-cached covers on disk in 3-tier priority:
//  1. Custom / imported covers
//  2. Scraped / Bangumi / extmeta disk-cached covers (zero network fetches)
//  3. Local thumbnail cache directory already-extracted covers (originals first, legacy fallback; zero archive unpacking)
func (m *Manager) readExportSeriesCover(ctx context.Context, s exportSeriesRow, sm exportSeriesMeta, books []exportBookRow, cfg exportCoverConfig) []byte {
	candidates := m.loadSeriesCoverCandidates(ctx, s.ID)
	if raw := m.readExportSeriesTier1Cover(s, books, candidates); len(raw) > 0 {
		return finalizeExportCoverBlob(raw, cfg)
	}
	if raw := m.readExportSeriesTier2Cover(sm, candidates); len(raw) > 0 {
		return finalizeExportCoverBlob(raw, cfg)
	}
	return finalizeExportCoverBlob(m.readExportSeriesTier3Cover(ctx, s.ID, books), cfg)
}

func (m *Manager) readExportSeriesTier1Cover(s exportSeriesRow, books []exportBookRow, candidates []exportCoverCandidate) []byte {
	if raw := m.readExportImportedCandidate(candidates); len(raw) > 0 {
		return raw
	}
	if (s.OneShot || len(books) == 1) && len(books) > 0 && strings.TrimSpace(books[0].CustomCoverPath) != "" {
		return readValidatedLocalCover(filepath.Join(m.opts.BookCoversDir, filepath.Base(books[0].CustomCoverPath)))
	}
	return nil
}

func (m *Manager) readExportSeriesTier2Cover(sm exportSeriesMeta, candidates []exportCoverCandidate) []byte {
	if raw := m.readExportScrapedCandidate(candidates); len(raw) > 0 {
		return raw
	}
	if sm.BgmSubjectID > 0 {
		if raw := m.readBangumiDiskCover(sm.BgmSubjectID); len(raw) > 0 {
			return raw
		}
	}
	if sm.ExtCoverURL != "" && sm.ExtSourceID != "" && sm.ExtEntryID != "" {
		return m.readExportCachedExtCover(sm.ExtSourceID, sm.ExtEntryID, sm.ExtCoverURL)
	}
	return nil
}

func (m *Manager) readExportSeriesTier3Cover(ctx context.Context, seriesID string, books []exportBookRow) []byte {
	var thumbPath string
	if err := m.store.DB().QueryRowContext(ctx, `SELECT COALESCE(path,'') FROM series_thumbnails WHERE series_id=?`, seriesID).Scan(&thumbPath); err == nil && strings.TrimSpace(thumbPath) != "" {
		if raw := m.readLocalSeriesThumbCover(thumbPath); len(raw) > 0 {
			return raw
		}
	}
	if len(books) > 0 {
		return m.readExportBookTier3Cover(ctx, books[0].ID)
	}
	return nil
}

// readExportBookCover strictly reads pre-cached single-volume covers on disk in 3-tier priority.
func (m *Manager) readExportBookCover(ctx context.Context, b exportBookRow, cfg exportCoverConfig) []byte {
	candidates := m.loadBookCoverCandidates(ctx, b.ID)
	if raw := m.readExportBookTier1Cover(b, candidates); len(raw) > 0 {
		return finalizeExportCoverBlob(raw, cfg)
	}
	if raw := m.readExportBookTier2Cover(b, candidates); len(raw) > 0 {
		return finalizeExportCoverBlob(raw, cfg)
	}
	return finalizeExportCoverBlob(m.readExportBookTier3Cover(ctx, b.ID), cfg)
}

func (m *Manager) readExportBookTier1Cover(b exportBookRow, candidates []exportCoverCandidate) []byte {
	if strings.TrimSpace(b.CustomCoverPath) != "" {
		if raw := readValidatedLocalCover(filepath.Join(m.opts.BookCoversDir, filepath.Base(b.CustomCoverPath))); len(raw) > 0 {
			return raw
		}
	}
	return m.readExportImportedCandidate(candidates)
}

func (m *Manager) readExportBookTier2Cover(b exportBookRow, candidates []exportCoverCandidate) []byte {
	if raw := m.readExportScrapedCandidate(candidates); len(raw) > 0 {
		return raw
	}
	if b.BgmSubjectID > 0 {
		if raw := m.readBangumiDiskCover(b.BgmSubjectID); len(raw) > 0 {
			return raw
		}
	}
	if b.ExtCoverURL != "" {
		srcID := firstNonEmpty(b.ExtSourceID, "book-custom")
		entryID := firstNonEmpty(b.ExtEntryID, b.ID)
		return m.readExportCachedExtCover(srcID, entryID, b.ExtCoverURL)
	}
	return nil
}

func (m *Manager) readExportBookTier3Cover(ctx context.Context, bookID string) []byte {
	var thumbPath string
	if err := m.store.DB().QueryRowContext(ctx, `SELECT COALESCE(path,'') FROM book_thumbnails WHERE book_id=?`, bookID).Scan(&thumbPath); err == nil && strings.TrimSpace(thumbPath) != "" {
		return m.readLocalBookThumbCover(thumbPath)
	}
	return nil
}

func (m *Manager) readExportImportedCandidate(candidates []exportCoverCandidate) []byte {
	for _, c := range candidates {
		if c.CoverKind != database.CoverKindImportedFile {
			continue
		}
		if raw := m.readImportedCoverBytes(c.CoverRef); len(raw) > 0 {
			return raw
		}
	}
	return nil
}

func (m *Manager) readExportScrapedCandidate(candidates []exportCoverCandidate) []byte {
	for _, c := range candidates {
		switch c.CoverKind {
		case database.CoverKindBangumi:
			id, err := strconv.ParseInt(strings.TrimSpace(c.EntryID), 10, 64)
			if err != nil || id <= 0 {
				continue
			}
			if raw := m.readBangumiDiskCover(id); len(raw) > 0 {
				return raw
			}
		case database.CoverKindHTTPURL:
			if raw := m.readExportCachedExtCover(c.SourceID, c.EntryID, c.CoverRef); len(raw) > 0 {
				return raw
			}
		}
	}
	return nil
}

func (m *Manager) readExportCachedExtCover(sourceID, entryID, coverRef string) []byte {
	if m.covers == nil {
		return nil
	}
	data, ok := m.covers.ReadCachedFromDisk(sourceID, entryID, coverRef)
	if !ok || len(data.Bytes) == 0 || int64(len(data.Bytes)) > maxSQLiteBlobCoverBytes {
		return nil
	}
	return data.Bytes
}

func (m *Manager) loadSeriesCoverCandidates(ctx context.Context, seriesID string) []exportCoverCandidate {
	return m.loadExportCoverCandidates(ctx, `
SELECT source_id, entry_id, cover_kind, cover_ref
FROM series_cover_candidates
WHERE series_id = ?
ORDER BY (source_id = 'manual') DESC, rank_order ASC, source_id ASC`, seriesID)
}

func (m *Manager) loadBookCoverCandidates(ctx context.Context, bookID string) []exportCoverCandidate {
	return m.loadExportCoverCandidates(ctx, `
SELECT source_id, entry_id, cover_kind, cover_ref
FROM book_cover_candidates
WHERE book_id = ?
ORDER BY (source_id = 'manual') DESC, rank_order ASC, source_id ASC`, bookID)
}

func (m *Manager) loadExportCoverCandidates(ctx context.Context, query, entityID string) []exportCoverCandidate {
	rows, err := m.store.DB().QueryContext(ctx, query, entityID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []exportCoverCandidate
	for rows.Next() {
		var c exportCoverCandidate
		if err := rows.Scan(&c.SourceID, &c.EntryID, &c.CoverKind, &c.CoverRef); err == nil {
			out = append(out, c)
		}
	}
	_ = rows.Err()
	return out
}

func (m *Manager) readImportedCoverBytes(ref string) []byte {
	if strings.TrimSpace(ref) == "" || m.importedCovers == "" {
		return nil
	}
	raw, _, err := importedcover.Read(m.importedCovers, ref)
	if err != nil || len(raw) == 0 || int64(len(raw)) > maxSQLiteBlobCoverBytes {
		return nil
	}
	if _, _, ok := DetectImageFormat(raw); !ok {
		return nil
	}
	return raw
}

func (m *Manager) readLocalSeriesThumbCover(thumbPath string) []byte {
	base := filepath.Base(strings.TrimSpace(thumbPath))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return nil
	}
	origDir := m.opts.OrigSeriesThumbsDir
	if origDir == "" && m.opts.SeriesThumbsDir != "" {
		origDir = filepath.Join(filepath.Dir(m.opts.SeriesThumbsDir), "originals", "series")
	}
	if origDir != "" {
		if raw := readValidatedLocalCover(filepath.Join(origDir, base)); len(raw) > 0 {
			return raw
		}
	}
	if m.opts.SeriesThumbsDir != "" {
		return readValidatedLocalCover(filepath.Join(m.opts.SeriesThumbsDir, base))
	}
	return nil
}

func (m *Manager) readLocalBookThumbCover(thumbPath string) []byte {
	base := filepath.Base(strings.TrimSpace(thumbPath))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return nil
	}
	origDir := m.opts.OrigBookThumbsDir
	if origDir == "" && m.opts.SeriesThumbsDir != "" {
		origDir = filepath.Join(filepath.Dir(m.opts.SeriesThumbsDir), "originals", "books")
	}
	if origDir != "" {
		if raw := readValidatedLocalCover(filepath.Join(origDir, base)); len(raw) > 0 {
			return raw
		}
	}
	if m.opts.BookThumbsDir != "" {
		return readValidatedLocalCover(filepath.Join(m.opts.BookThumbsDir, base))
	}
	return nil
}

func (m *Manager) readBangumiDiskCover(subjectID int64) []byte {
	if subjectID <= 0 {
		return nil
	}
	if raw := m.readBangumiOriginalCover(subjectID); len(raw) > 0 {
		return raw
	}
	return m.readBangumiLegacyFlatCover(subjectID)
}

func (m *Manager) readBangumiOriginalCover(subjectID int64) []byte {
	origDir := strings.TrimSpace(m.opts.BangumiOrigCoversDir)
	if origDir == "" && strings.TrimSpace(m.opts.BangumiCoversDir) != "" {
		origDir = filepath.Join(m.opts.BangumiCoversDir, "originals")
	}
	if origDir == "" {
		return nil
	}
	for _, tier := range exportBangumiOrigTiers {
		prefix := fmt.Sprintf("bgm_%d.%s", subjectID, tier)
		for _, ext := range exportBangumiOrigExts {
			if raw := readValidatedLocalCover(filepath.Join(origDir, prefix+ext)); len(raw) > 0 {
				return raw
			}
		}
	}
	return nil
}

func (m *Manager) readBangumiLegacyFlatCover(subjectID int64) []byte {
	baseName := fmt.Sprintf("bgm_%d", subjectID)
	dirs := []string{m.opts.BangumiCoversDir, m.opts.LegacyBgmCoversDir}
	for _, dir := range dirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		for _, ext := range exportBangumiFlatExts {
			if raw := readValidatedLocalCover(filepath.Join(dir, baseName+ext)); len(raw) > 0 {
				return raw
			}
		}
	}
	return nil
}

func readValidatedLocalCover(filePath string) []byte {
	filePath = strings.TrimSpace(filePath)
	if filePath == "" {
		return nil
	}
	fi, err := os.Stat(filePath)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > maxSQLiteBlobCoverBytes {
		return nil
	}
	raw, err := os.ReadFile(filePath)
	if err != nil || len(raw) == 0 || int64(len(raw)) > maxSQLiteBlobCoverBytes {
		return nil
	}
	if _, _, ok := DetectImageFormat(raw); !ok {
		return nil
	}
	return raw
}
