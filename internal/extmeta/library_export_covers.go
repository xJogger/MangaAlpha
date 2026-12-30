// Dual-layer disk-only cover reader for offline SQLite library export (originals first, legacy fallback).
// INVARIANT(§2.7)

package extmeta

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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
	Quality       string
	MaxEdge       int
	JPEGQuality   int
	DerivedGenDir string
}

func (m *Manager) exportDerivedRoot() string {
	if m == nil {
		return ""
	}
	if strings.TrimSpace(m.opts.SeriesThumbsDir) != "" {
		return filepath.Join(filepath.Dir(m.opts.SeriesThumbsDir), "derived")
	}
	if strings.TrimSpace(m.dataDir) != "" {
		return filepath.Join(m.dataDir, "thumbnails", "derived")
	}
	return ""
}

func parseDerivedGenRev(name, revPrefix string) (uint64, bool) {
	if !strings.HasPrefix(name, revPrefix) {
		return 0, false
	}
	rev, err := strconv.ParseUint(strings.TrimPrefix(name, revPrefix), 10, 64)
	return rev, err == nil && rev > 0
}

func resolveActiveDerivedGenDir(derivedRoot string, epoch uint64) string {
	derivedRoot = strings.TrimSpace(derivedRoot)
	if derivedRoot == "" {
		return ""
	}
	entries, err := os.ReadDir(derivedRoot)
	if err != nil {
		return ""
	}
	baseName := fmt.Sprintf("e%d", epoch)
	revPrefix := baseName + "_r"
	bestName := ""
	var bestRev uint64
	hasBase := false
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name == baseName {
			hasBase = true
		} else if rev, ok := parseDerivedGenRev(name, revPrefix); ok && (bestName == "" || rev > bestRev) {
			bestName = name
			bestRev = rev
		}
	}
	if bestName != "" {
		return filepath.Join(derivedRoot, bestName)
	}
	if hasBase {
		return filepath.Join(derivedRoot, baseName)
	}
	return ""
}

func (m *Manager) resolveExportCoverConfig(ctx context.Context, rawQuality string) exportCoverConfig {
	quality, err := NormalizeExportCoverQuality(rawQuality)
	if err != nil {
		quality = CoverQualityDerived
	}
	preset := database.CoverSizePresetHD
	var epoch uint64
	if m != nil && m.store != nil {
		if p, pErr := m.store.CoverSizePreset(ctx); pErr == nil {
			preset = database.NormalizeCoverSizePreset(p)
		}
		if ep, epErr := m.store.CoverPresetEpoch(ctx); epErr == nil {
			epoch = ep
		}
	}
	maxEdge, jpegQ := exportDerivedSpecForPreset(preset)
	derivedGenDir := ""
	if quality == CoverQualityDerived {
		derivedGenDir = resolveActiveDerivedGenDir(m.exportDerivedRoot(), epoch)
	}
	return exportCoverConfig{
		Quality:       quality,
		MaxEdge:       maxEdge,
		JPEGQuality:   jpegQ,
		DerivedGenDir: derivedGenDir,
	}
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

func exportHashDerivedKey(parts ...string) string {
	h := sha256.New()
	for i, part := range parts {
		if i > 0 {
			_, _ = h.Write([]byte{0})
		}
		_, _ = h.Write([]byte(part))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func exportHashDerivedKeyWithBytes(prefix string, raw []byte) string {
	h := sha256.New()
	_, _ = h.Write([]byte(prefix))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(raw)
	return hex.EncodeToString(h.Sum(nil))
}

func readExportDerivedCacheFile(cfg exportCoverConfig, bucket, key string) []byte {
	if cfg.Quality != CoverQualityDerived || cfg.DerivedGenDir == "" || bucket == "" || key == "" {
		return nil
	}
	safeKey := filepath.Base(strings.TrimSpace(key))
	if safeKey == "" || safeKey == "." || safeKey == string(filepath.Separator) {
		return nil
	}
	if !strings.HasSuffix(strings.ToLower(safeKey), ".jpg") {
		safeKey += ".jpg"
	}
	return readValidatedBoundedCover(filepath.Join(cfg.DerivedGenDir, bucket, safeKey), maxExportDerivedCoverBytes)
}

func finalizeExportCoverBlob(raw []byte, cfg exportCoverConfig) []byte {
	if len(raw) == 0 || int64(len(raw)) > maxSQLiteBlobCoverBytes {
		return nil
	}
	if cfg.Quality == CoverQualityOriginal {
		return raw
	}
	if compacted := compactDerivedExportCover(raw, cfg.MaxEdge, cfg.JPEGQuality); len(compacted) > 0 {
		return compacted
	}
	// Pass through animated/uncompactable images within the 1 MiB derived cap instead of
	// silently dropping them; oversized ones return nil so callers fall through to lower tiers.
	if int64(len(raw)) <= maxExportDerivedCoverBytes {
		return raw
	}
	return nil
}

func finalizeExportCoverWithDerived(raw []byte, bucket, derivedKey string, cfg exportCoverConfig) []byte {
	if cfg.Quality == CoverQualityDerived && derivedKey != "" {
		if cached := readExportDerivedCacheFile(cfg, bucket, derivedKey); len(cached) > 0 {
			return cached
		}
	}
	return finalizeExportCoverBlob(raw, cfg)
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
//  3. Local thumbnail cache directory already-extracted covers (active derived cache first in derived mode, originals with legacy fallback; zero archive unpacking)
func (m *Manager) readExportSeriesCover(ctx context.Context, s exportSeriesRow, sm exportSeriesMeta, books []exportBookRow, cfg exportCoverConfig) []byte {
	candidates := m.loadSeriesCoverCandidates(ctx, s.ID)
	if out := m.readExportSeriesTier1Cover(s, books, candidates, cfg); len(out) > 0 {
		return out
	}
	if out := m.readExportSeriesTier2Cover(sm, candidates, cfg); len(out) > 0 {
		return out
	}
	return m.readExportSeriesTier3Cover(ctx, s.ID, books, cfg)
}

func (m *Manager) readExportSeriesTier1Cover(s exportSeriesRow, books []exportBookRow, candidates []exportCoverCandidate, cfg exportCoverConfig) []byte {
	if out := m.readExportImportedCandidate(candidates, cfg); len(out) > 0 {
		return out
	}
	if (s.OneShot || len(books) == 1) && len(books) > 0 && strings.TrimSpace(books[0].CustomCoverPath) != "" {
		return m.readExportCustomBookCover(books[0].CustomCoverPath, cfg)
	}
	return nil
}

func (m *Manager) readExportCustomBookCover(customPath string, cfg exportCoverConfig) []byte {
	base := filepath.Base(strings.TrimSpace(customPath))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return nil
	}
	raw := readValidatedLocalCover(filepath.Join(m.opts.BookCoversDir, base))
	if len(raw) == 0 {
		return nil
	}
	derivedKey := ""
	if cfg.Quality == CoverQualityDerived && cfg.DerivedGenDir != "" {
		derivedKey = exportHashDerivedKeyWithBytes("custom:"+base, raw)
	}
	return finalizeExportCoverWithDerived(raw, "custom", derivedKey, cfg)
}

func (m *Manager) readExportSeriesTier2Cover(sm exportSeriesMeta, candidates []exportCoverCandidate, cfg exportCoverConfig) []byte {
	if out := m.readExportScrapedCandidate(candidates, "ext:", cfg); len(out) > 0 {
		return out
	}
	if sm.BgmSubjectID > 0 {
		if out := m.readExportBangumiCover(sm.BgmSubjectID, cfg); len(out) > 0 {
			return out
		}
	}
	if sm.ExtCoverURL != "" && sm.ExtSourceID != "" && sm.ExtEntryID != "" {
		return m.readExportCachedExtCoverFinalized("ext:", sm.ExtSourceID, sm.ExtEntryID, sm.ExtCoverURL, cfg)
	}
	return nil
}

func (m *Manager) readExportSeriesTier3Cover(ctx context.Context, seriesID string, books []exportBookRow, cfg exportCoverConfig) []byte {
	var sourceVersion, thumbPath string
	if err := m.store.DB().QueryRowContext(ctx, `SELECT COALESCE(source_version,''), COALESCE(path,'') FROM series_thumbnails WHERE series_id=?`, seriesID).Scan(&sourceVersion, &thumbPath); err == nil && strings.TrimSpace(thumbPath) != "" {
		if out := m.readLocalSeriesThumbCover(seriesID, sourceVersion, thumbPath, cfg); len(out) > 0 {
			return out
		}
	}
	if len(books) > 0 {
		return m.readExportBookTier3Cover(ctx, books[0].ID, cfg)
	}
	return nil
}

// readExportBookCover strictly reads pre-cached single-volume covers on disk in 3-tier priority.
func (m *Manager) readExportBookCover(ctx context.Context, b exportBookRow, cfg exportCoverConfig) []byte {
	candidates := m.loadBookCoverCandidates(ctx, b.ID)
	if out := m.readExportBookTier1Cover(b, candidates, cfg); len(out) > 0 {
		return out
	}
	if out := m.readExportBookTier2Cover(b, candidates, cfg); len(out) > 0 {
		return out
	}
	return m.readExportBookTier3Cover(ctx, b.ID, cfg)
}

func (m *Manager) readExportBookTier1Cover(b exportBookRow, candidates []exportCoverCandidate, cfg exportCoverConfig) []byte {
	if strings.TrimSpace(b.CustomCoverPath) != "" {
		if out := m.readExportCustomBookCover(b.CustomCoverPath, cfg); len(out) > 0 {
			return out
		}
	}
	return m.readExportImportedCandidate(candidates, cfg)
}

func (m *Manager) readExportBookTier2Cover(b exportBookRow, candidates []exportCoverCandidate, cfg exportCoverConfig) []byte {
	if out := m.readExportScrapedCandidate(candidates, "extbook:", cfg); len(out) > 0 {
		return out
	}
	if b.BgmSubjectID > 0 {
		if out := m.readExportBangumiCover(b.BgmSubjectID, cfg); len(out) > 0 {
			return out
		}
	}
	if b.ExtCoverURL != "" {
		srcID := firstNonEmpty(b.ExtSourceID, "book-custom")
		entryID := firstNonEmpty(b.ExtEntryID, b.ID)
		return m.readExportCachedExtCoverFinalized("extbook:", srcID, entryID, b.ExtCoverURL, cfg)
	}
	return nil
}

func (m *Manager) readExportBookTier3Cover(ctx context.Context, bookID string, cfg exportCoverConfig) []byte {
	var sourceVersion, thumbPath string
	if err := m.store.DB().QueryRowContext(ctx, `SELECT COALESCE(source_version,''), COALESCE(path,'') FROM book_thumbnails WHERE book_id=?`, bookID).Scan(&sourceVersion, &thumbPath); err == nil && strings.TrimSpace(thumbPath) != "" {
		return m.readLocalBookThumbCover(bookID, sourceVersion, thumbPath, cfg)
	}
	return nil
}

func (m *Manager) readExportImportedCandidate(candidates []exportCoverCandidate, cfg exportCoverConfig) []byte {
	for _, c := range candidates {
		if c.CoverKind != database.CoverKindImportedFile {
			continue
		}
		if cfg.Quality == CoverQualityDerived && strings.TrimSpace(c.CoverRef) != "" {
			if cached := readExportDerivedCacheFile(cfg, "imported", exportHashDerivedKey("imported", c.CoverRef)); len(cached) > 0 {
				return cached
			}
		}
		if raw := m.readImportedCoverBytes(c.CoverRef); len(raw) > 0 {
			if out := finalizeExportCoverBlob(raw, cfg); len(out) > 0 {
				return out
			}
		}
	}
	return nil
}

func (m *Manager) readExportScrapedCandidate(candidates []exportCoverCandidate, extKeyPrefix string, cfg exportCoverConfig) []byte {
	for _, c := range candidates {
		switch c.CoverKind {
		case database.CoverKindBangumi:
			id, err := strconv.ParseInt(strings.TrimSpace(c.EntryID), 10, 64)
			if err != nil || id <= 0 {
				continue
			}
			if out := m.readExportBangumiCover(id, cfg); len(out) > 0 {
				return out
			}
		case database.CoverKindHTTPURL:
			if out := m.readExportCachedExtCoverFinalized(extKeyPrefix, c.SourceID, c.EntryID, c.CoverRef, cfg); len(out) > 0 {
				return out
			}
		}
	}
	return nil
}

func (m *Manager) readExportCachedExtCoverFinalized(keyPrefix, sourceID, entryID, coverRef string, cfg exportCoverConfig) []byte {
	raw := m.readExportCachedExtCover(sourceID, entryID, coverRef)
	if len(raw) == 0 {
		return nil
	}
	derivedKey := ""
	if cfg.Quality == CoverQualityDerived && cfg.DerivedGenDir != "" {
		derivedKey = exportHashDerivedKeyWithBytes(keyPrefix+sourceID+":"+entryID, raw)
	}
	return finalizeExportCoverWithDerived(raw, "extmeta", derivedKey, cfg)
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

func (m *Manager) readLocalSeriesThumbCover(seriesID, sourceVersion, thumbPath string, cfg exportCoverConfig) []byte {
	base := filepath.Base(strings.TrimSpace(thumbPath))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return nil
	}
	if cfg.Quality == CoverQualityDerived && sourceVersion != "" {
		if cached := readExportDerivedCacheFile(cfg, "series", exportHashDerivedKey(seriesID, sourceVersion, thumbPath)); len(cached) > 0 {
			return cached
		}
	}
	origDir := m.opts.OrigSeriesThumbsDir
	if origDir == "" && m.opts.SeriesThumbsDir != "" {
		origDir = filepath.Join(filepath.Dir(m.opts.SeriesThumbsDir), "originals", "series")
	}
	if origDir != "" {
		if raw := readValidatedLocalCover(filepath.Join(origDir, base)); len(raw) > 0 {
			if out := finalizeExportCoverBlob(raw, cfg); len(out) > 0 {
				return out
			}
		}
	}
	if m.opts.SeriesThumbsDir != "" {
		if raw := readValidatedLocalCover(filepath.Join(m.opts.SeriesThumbsDir, base)); len(raw) > 0 {
			return finalizeExportCoverBlob(raw, cfg)
		}
	}
	return nil
}

func (m *Manager) readLocalBookThumbCover(bookID, sourceVersion, thumbPath string, cfg exportCoverConfig) []byte {
	base := filepath.Base(strings.TrimSpace(thumbPath))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return nil
	}
	if cfg.Quality == CoverQualityDerived && sourceVersion != "" {
		if cached := readExportDerivedCacheFile(cfg, "books", exportHashDerivedKey(bookID, sourceVersion, thumbPath)); len(cached) > 0 {
			return cached
		}
	}
	origDir := m.opts.OrigBookThumbsDir
	if origDir == "" && m.opts.SeriesThumbsDir != "" {
		origDir = filepath.Join(filepath.Dir(m.opts.SeriesThumbsDir), "originals", "books")
	}
	if origDir != "" {
		if raw := readValidatedLocalCover(filepath.Join(origDir, base)); len(raw) > 0 {
			if out := finalizeExportCoverBlob(raw, cfg); len(out) > 0 {
				return out
			}
		}
	}
	if m.opts.BookThumbsDir != "" {
		if raw := readValidatedLocalCover(filepath.Join(m.opts.BookThumbsDir, base)); len(raw) > 0 {
			return finalizeExportCoverBlob(raw, cfg)
		}
	}
	return nil
}

func (m *Manager) readExportBangumiCover(subjectID int64, cfg exportCoverConfig) []byte {
	if subjectID <= 0 {
		return nil
	}
	if raw, tier := m.readBangumiOriginalCoverWithTier(subjectID); len(raw) > 0 {
		derivedKey := ""
		if cfg.Quality == CoverQualityDerived && cfg.DerivedGenDir != "" {
			derivedKey = exportHashDerivedKeyWithBytes(fmt.Sprintf("bgm:%d:%s", subjectID, tier), raw)
		}
		if out := finalizeExportCoverWithDerived(raw, "bangumi", derivedKey, cfg); len(out) > 0 {
			return out
		}
	}
	if raw := m.readBangumiLegacyFlatCover(subjectID); len(raw) > 0 {
		return finalizeExportCoverBlob(raw, cfg)
	}
	return nil
}

func (m *Manager) readBangumiOriginalCoverWithTier(subjectID int64) ([]byte, string) {
	origDir := strings.TrimSpace(m.opts.BangumiOrigCoversDir)
	if origDir == "" && strings.TrimSpace(m.opts.BangumiCoversDir) != "" {
		origDir = filepath.Join(m.opts.BangumiCoversDir, "originals")
	}
	if origDir == "" {
		return nil, ""
	}
	for _, tier := range exportBangumiOrigTiers {
		prefix := fmt.Sprintf("bgm_%d.%s", subjectID, tier)
		for _, ext := range exportBangumiOrigExts {
			if raw := readValidatedLocalCover(filepath.Join(origDir, prefix+ext)); len(raw) > 0 {
				return raw, tier
			}
		}
	}
	return nil, ""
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
	return readValidatedBoundedCover(filePath, maxSQLiteBlobCoverBytes)
}

func readValidatedBoundedCover(filePath string, maxBytes int64) []byte {
	filePath = strings.TrimSpace(filePath)
	if filePath == "" || maxBytes <= 0 {
		return nil
	}
	fi, err := os.Stat(filePath)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 || fi.Size() > maxBytes {
		return nil
	}
	raw, err := os.ReadFile(filePath)
	if err != nil || len(raw) == 0 || int64(len(raw)) > maxBytes {
		return nil
	}
	if _, _, ok := DetectImageFormat(raw); !ok {
		return nil
	}
	return raw
}
