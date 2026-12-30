// Dual-layer cover master vault (originals/{series,books}, bangumi/originals),
// D-08 Bangumi tier state machine with .public cleanup, and dual-layer orphan cleanup.
// INVARIANT(§2.7)

package thumbnail

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/einkimg"
)

var coverImageExts = []string{".jpg", ".png", ".webp", ".gif"}

func coverExtForFormat(format string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "jpeg", "jpg":
		return ".jpg", true
	case "png":
		return ".png", true
	case "webp":
		return ".webp", true
	case "gif":
		return ".gif", true
	default:
		return "", false
	}
}

func coverMediaTypeForFormat(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "png":
		return "image/png"
	case "webp":
		return "image/webp"
	case "gif":
		return "image/gif"
	default:
		return "image/jpeg"
	}
}

func masterFileName(key, ext string) string {
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:]) + ext
}

// validateRawCoverOriginal validates raw cover bytes via CheckImageSafe + full decode
// so zero-transcode master storage never persists corrupt payloads or pixel bombs.
func validateRawCoverOriginal(raw []byte) (mediaType, ext string, width, height int, err error) {
	cfg, format, cErr := einkimg.CheckImageSafe(raw)
	if cErr != nil {
		return "", "", 0, 0, fmt.Errorf("%w: validate cover image: %w", ErrInvalidCoverImage, cErr)
	}
	ext, ok := coverExtForFormat(format)
	if !ok {
		return "", "", 0, 0, fmt.Errorf("%w: unsupported format %q", ErrInvalidCoverImage, format)
	}
	if _, _, dErr := image.Decode(bytes.NewReader(raw)); dErr != nil {
		return "", "", 0, 0, fmt.Errorf("%w: decode cover image: %w", ErrInvalidCoverImage, dErr)
	}
	return coverMediaTypeForFormat(format), ext, cfg.Width, cfg.Height, nil
}

// prepareLocalArchiveMaster builds the 1600px/Q92 local archive master:
// keeps raw bytes verbatim if <= 1600px, safe web format, <= 2 MiB, and non-huge PNG;
// otherwise scales proportionally to <= 1600px with CatmullRom and JPEG Q=92.
func prepareLocalArchiveMaster(raw []byte) (master []byte, mediaType, ext string, width, height int, err error) {
	cfg, format, cErr := einkimg.CheckImageSafe(raw)
	if cErr != nil {
		return nil, "", "", 0, 0, fmt.Errorf("%w: validate cover image: %w", ErrInvalidCoverImage, cErr)
	}
	if formatExt, ok := coverExtForFormat(format); ok &&
		cfg.Width <= CoverMasterMaxEdge && cfg.Height <= CoverMasterMaxEdge &&
		len(raw) <= CoverMasterPassthroughMax &&
		(format != "png" || len(raw) <= CoverMasterPNGPassthroughMax) {
		if _, _, dErr := image.Decode(bytes.NewReader(raw)); dErr != nil {
			return nil, "", "", 0, 0, fmt.Errorf("%w: decode cover image: %w", ErrInvalidCoverImage, dErr)
		}
		return raw, coverMediaTypeForFormat(format), formatExt, cfg.Width, cfg.Height, nil
	}
	jpg, w, h, encErr := encodeCoverJPEG(raw, CoverMasterMaxEdge, CoverMasterJPEGQuality)
	if encErr != nil {
		return nil, "", "", 0, 0, encErr
	}
	return jpg, "image/jpeg", ".jpg", w, h, nil
}

func (s *Service) origSeriesPath(name string) string {
	return filepath.Join(s.origSeriesDir, filepath.Base(name))
}

func (s *Service) origBookPath(name string) string {
	return filepath.Join(s.origBooksDir, filepath.Base(name))
}

func (s *Service) findSeriesThumbOnDisk(name string) (diskPath string, isOriginal bool, exists bool, err error) {
	if s.origSeriesDir != "" {
		p := s.origSeriesPath(name)
		if info, sErr := os.Stat(p); sErr == nil && !info.IsDir() {
			return p, true, true, nil
		} else if sErr != nil && !errors.Is(sErr, fs.ErrNotExist) {
			return "", false, false, sErr
		}
	}
	legacy := s.path(name)
	if info, sErr := os.Stat(legacy); sErr == nil && !info.IsDir() {
		return legacy, false, true, nil
	} else if sErr != nil && !errors.Is(sErr, fs.ErrNotExist) {
		return "", false, false, sErr
	}
	return "", false, false, nil
}

func (s *Service) findBookThumbOnDisk(name string) (diskPath string, isOriginal bool, exists bool, err error) {
	if s.origBooksDir != "" {
		p := s.origBookPath(name)
		if info, sErr := os.Stat(p); sErr == nil && !info.IsDir() {
			return p, true, true, nil
		} else if sErr != nil && !errors.Is(sErr, fs.ErrNotExist) {
			return "", false, false, sErr
		}
	}
	if s.bookThumbnailDir != "" {
		legacy := filepath.Join(s.bookThumbnailDir, filepath.Base(name))
		if info, sErr := os.Stat(legacy); sErr == nil && !info.IsDir() {
			return legacy, false, true, nil
		} else if sErr != nil && !errors.Is(sErr, fs.ErrNotExist) {
			return "", false, false, sErr
		}
	}
	return "", false, false, nil
}

func (s *Service) bgmMasterFilePath(subjectID int64, tier, ext string) string {
	return filepath.Join(s.bgmOrigDir, fmt.Sprintf("bgm_%d.%s%s", subjectID, tier, ext))
}

func (s *Service) readBangumiMasterLocked(subjectID int64, tier string, publicOnly bool) (raw []byte, path string, exists bool) {
	if s.bgmOrigDir == "" || subjectID <= 0 {
		return nil, "", false
	}
	for _, ext := range coverImageExts {
		p := s.bgmMasterFilePath(subjectID, tier, ext)
		if data, hit := readBangumiCoverFileStatus(p, publicOnly); hit {
			return data, p, true
		}
	}
	return nil, "", false
}

// resolveBangumiDiskCacheLocked implements the D-08 Bangumi read hierarchy:
//   - uhd (800): only originals/bgm_<id>.large.<ext> is eligible (skips legacy 420 and common).
//   - compact/hd: prefers originals/bgm_<id>.large.<ext> (zero-network downgrade reuse),
//     then originals/bgm_<id>.common.<ext>, then legacy bgm_<id>.jpg ONLY when epoch == 0.
func (s *Service) resolveBangumiDiskCacheLocked(subjectID int64, preset CoverPresetSpec, epoch uint64, publicOnly bool) (raw []byte, tier string, isLegacy bool, found bool) {
	if data, _, exists := s.readBangumiMasterLocked(subjectID, database.BangumiCoverTierLarge, publicOnly); exists {
		if len(data) > 0 {
			return data, database.BangumiCoverTierLarge, false, true
		}
		// Private large master exists on disk; never fall back to lower/legacy public files.
		return nil, "", false, false
	}
	if preset.Name == database.CoverSizePresetUHD {
		return nil, "", false, false
	}
	if data, _, exists := s.readBangumiMasterLocked(subjectID, database.BangumiCoverTierCommon, publicOnly); exists {
		if len(data) > 0 {
			return data, database.BangumiCoverTierCommon, false, true
		}
		return nil, "", false, false
	}
	if epoch == 0 {
		legacyPath := filepath.Join(s.bgmDir, fmt.Sprintf("bgm_%d.jpg", subjectID))
		if data := s.readBangumiCoverLocked(legacyPath, publicOnly); len(data) > 0 {
			return data, "", true, true
		}
	}
	return nil, "", false, false
}

// hasCachedBangumiCover reports read-only whether a cached Bangumi cover is
// currently available for subjectID under the active preset and visibility scope.
func (s *Service) hasCachedBangumiCover(subjectID int64, publicOnly bool) bool {
	if s == nil || subjectID <= 0 {
		return false
	}
	preset := s.ActiveCoverPreset()
	epoch := s.ActiveCoverPresetEpoch()
	s.bgmMu.RLock()
	_, _, _, found := s.resolveBangumiDiskCacheLocked(subjectID, preset, epoch, publicOnly)
	s.bgmMu.RUnlock()
	return found
}

func (s *Service) removeBangumiStatLocked(key string) {
	if !s.bgmStatsLoaded || s.bgmStatsSizes == nil {
		return
	}
	if prev, ok := s.bgmStatsSizes[key]; ok {
		delete(s.bgmStatsSizes, key)
		s.bgmStatsTotalBytes -= prev
		if s.bgmStatsTotalBytes < 0 {
			s.bgmStatsTotalBytes = 0
		}
	}
}

func (s *Service) cleanupBangumiTierFilesLocked(subjectID int64, tier, keepExt string) {
	if s.bgmOrigDir == "" || subjectID <= 0 {
		return
	}
	for _, ext := range coverImageExts {
		if keepExt != "" && ext == keepExt {
			continue
		}
		p := s.bgmMasterFilePath(subjectID, tier, ext)
		_ = os.Remove(p)
		_ = os.Remove(p + ".public")
		s.removeBangumiStatLocked("originals/" + filepath.Base(p))
	}
}

func (s *Service) cleanupLegacyBangumiFlatLocked(subjectID int64) {
	if subjectID <= 0 {
		return
	}
	base := fmt.Sprintf("bgm_%d.jpg", subjectID)
	p := filepath.Join(s.bgmDir, base)
	_ = os.Remove(p)
	_ = os.Remove(p + ".public")
	s.removeBangumiStatLocked(base)
	if s.legacyBgmDir != "" && filepath.Clean(s.legacyBgmDir) != filepath.Clean(s.bgmDir) {
		lp := filepath.Join(s.legacyBgmDir, base)
		_ = os.Remove(lp)
		_ = os.Remove(lp + ".public")
	}
}

func (s *Service) fetchCanonicalBangumiCover(ctx context.Context, subjectID int64, coverURL string, nsfwSeries, knownPublic bool) (Data, error) {
	if subjectID <= 0 {
		return Data{}, errors.New("invalid Bangumi subject ID")
	}
	scope, _ := database.UserScopeFromContext(ctx)
	publicOnly := knownPublic || !scope.EffectiveShowNSFW()
	preset := s.ActiveCoverPreset()
	epoch := s.ActiveCoverPresetEpoch()

	s.bgmMu.RLock()
	cachedRaw, cachedTier, isLegacy, hit := s.resolveBangumiDiskCacheLocked(subjectID, preset, epoch, publicOnly)
	s.bgmMu.RUnlock()
	if hit {
		if isLegacy {
			return Data{Bytes: cachedRaw, MediaType: "image/jpeg"}, nil
		}
		key := hashDerivedKeyWithBytes(fmt.Sprintf("bgm:%d:%s", subjectID, cachedTier), cachedRaw)
		return s.deriveCover(ctx, "bangumi", key, cachedRaw)
	}

	if nsfwSeries && s.bangumiNSFWCoolingDown(scope.UserID) {
		return Data{}, errBangumiCoverUnavailable
	}
	if s.bgmFetcher == nil && (!knownPublic || s.publicBgmFetcher == nil) {
		return Data{}, errors.New("Bangumi cover fetcher is not configured")
	}

	targetTier := database.BangumiCoverTierCommon
	if preset.Name == database.CoverSizePresetUHD {
		targetTier = database.BangumiCoverTierLarge
	}
	legacyDiskPath := filepath.Join(s.bgmDir, fmt.Sprintf("bgm_%d.jpg", subjectID))
	flightKey := "pub:" + legacyDiskPath
	if targetTier == database.BangumiCoverTierLarge {
		flightKey = "pub:large:" + legacyDiskPath
	}
	if !publicOnly {
		if targetTier == database.BangumiCoverTierLarge {
			flightKey = fmt.Sprintf("%s:false:large:%s", scope.UserID, legacyDiskPath)
		} else {
			flightKey = fmt.Sprintf("%s:false:%s", scope.UserID, legacyDiskPath)
		}
	}

	probe := coverWarmProbeFromContext(ctx)
	s.bgmSlots.enter(flightKey, probe)
	var leaveOnce sync.Once
	leave := func() {
		leaveOnce.Do(func() {
			s.bgmSlots.leave(flightKey)
		})
	}
	defer leave()
	unregisterAbort := probe.setOnAbort(leave)
	defer unregisterAbort()

	type fetchedMaster struct {
		raw      []byte
		tier     string
		isLegacy bool
	}

	result := s.bgmFlight.DoChan(flightKey, func() (any, error) {
		if !s.tryTrackBackground() {
			return nil, context.Canceled
		}
		defer s.finishBackground()
		s.bgmMu.RLock()
		failureUntil, bgmEpoch, userEpoch, clearEpoch := s.bgmFailures[flightKey], s.bgmEpoch, s.bgmUserEpoch[scope.UserID], s.bgmClearEpoch
		rawHit, tierHit, legacyHit, okHit := s.resolveBangumiDiskCacheLocked(subjectID, preset, epoch, publicOnly)
		s.bgmMu.RUnlock()
		if okHit {
			return fetchedMaster{raw: rawHit, tier: tierHit, isLegacy: legacyHit}, nil
		}
		if time.Now().Before(failureUntil) {
			return nil, errBangumiCoverUnavailable
		}
		queueCtx, queueCleanup := s.detachWithServiceLifecycle(ctx, 20*time.Second)
		releaseSlot, err := s.bgmSlots.acquire(queueCtx, flightKey)
		queueCleanup()
		if err != nil {
			return nil, err
		}
		defer releaseSlot()

		dlCtx, dlCleanup := s.detachWithServiceLifecycle(ctx, 20*time.Second)
		defer dlCleanup()
		s.bgmMu.RLock()
		rawHit, tierHit, legacyHit, okHit = s.resolveBangumiDiskCacheLocked(subjectID, preset, epoch, publicOnly)
		s.bgmMu.RUnlock()
		if okHit {
			return fetchedMaster{raw: rawHit, tier: tierHit, isLegacy: legacyHit}, nil
		}
		if nsfwSeries && s.bangumiNSFWCoolingDown(scope.UserID) {
			return nil, errBangumiCoverUnavailable
		}

		tierCtx := database.WithBangumiCoverTier(dlCtx, targetTier)
		fetched, err := s.fetchBangumiCoverRaw(tierCtx, scope, coverURL, subjectID, knownPublic)
		if err != nil {
			if nsfwSeries {
				s.recordBangumiNSFWResult(scope.UserID, bgmEpoch, userEpoch, err)
			}
			if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				ttl := bgmTransientFailureTTL
				if isPermanentBangumiCoverError(err) {
					ttl = bgmFailureTTL
				}
				s.cacheBangumiCoverFailure(flightKey, scope.UserID, publicOnly, bgmEpoch, userEpoch, ttl)
			}
			return nil, err
		}
		_, ext, _, _, vErr := validateRawCoverOriginal(fetched)
		if nsfwSeries {
			s.recordBangumiNSFWResult(scope.UserID, bgmEpoch, userEpoch, vErr)
		}
		if vErr != nil {
			s.cacheBangumiCoverFailure(flightKey, scope.UserID, publicOnly, bgmEpoch, userEpoch, bgmFailureTTL)
			return nil, vErr
		}

		// Write temp files outside s.bgmMu so concurrent hot cover reads are never blocked by disk I/O.
		tmpCover, err := writeTempCacheFile(s.bgmOrigDir, ".bgm-orig-*", fetched)
		if err != nil {
			return nil, err
		}
		defer os.Remove(tmpCover)
		var tmpPub string
		if publicOnly {
			tmpPub, err = writeTempCacheFile(s.bgmOrigDir, ".bgm-pub-*", nil)
			if err != nil {
				return nil, err
			}
			defer os.Remove(tmpPub)
		}

		targetPath := s.bgmMasterFilePath(subjectID, targetTier, ext)

		s.bgmMu.Lock()
		defer s.bgmMu.Unlock()
		if s.bgmClearEpoch != clearEpoch {
			return fetchedMaster{raw: fetched, tier: targetTier}, nil
		}
		if existing, _, exists := s.readBangumiMasterLocked(subjectID, targetTier, publicOnly); exists && len(existing) > 0 {
			return fetchedMaster{raw: existing, tier: targetTier}, nil
		}
		// Clean any older extension for this same tier before installing the new master.
		s.cleanupBangumiTierFilesLocked(subjectID, targetTier, ext)
		if !publicOnly {
			if err := os.Remove(targetPath + ".public"); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
		}
		if err := os.Rename(tmpCover, targetPath); err != nil {
			return nil, err
		}
		if s.bgmStatsLoaded {
			s.recordBangumiCoverStatLocked("originals/"+filepath.Base(targetPath), int64(len(fetched)))
		}
		if publicOnly {
			if err := os.Rename(tmpPub, targetPath+".public"); err != nil {
				return nil, err
			}
		}
		if targetTier == database.BangumiCoverTierLarge {
			// P2-4: Upgrading to UHD large cleans old common master AND its .public sidecar, plus legacy flat file.
			s.cleanupBangumiTierFilesLocked(subjectID, database.BangumiCoverTierCommon, "")
			s.cleanupLegacyBangumiFlatLocked(subjectID)
		} else if epoch > 0 {
			s.cleanupLegacyBangumiFlatLocked(subjectID)
		}
		delete(s.bgmFailures, flightKey)
		return fetchedMaster{raw: fetched, tier: targetTier}, nil
	})

	abortedCh := probe.abortedChan()
	for {
		select {
		case <-ctx.Done():
			leave()
			return Data{}, ctx.Err()
		case <-abortedCh:
			abortedCh = nil
			leave()
		case fetched := <-result:
			if fetched.Err != nil {
				return Data{}, fetched.Err
			}
			m := fetched.Val.(fetchedMaster)
			if m.isLegacy {
				return Data{Bytes: m.raw, MediaType: "image/jpeg"}, nil
			}
			key := hashDerivedKeyWithBytes(fmt.Sprintf("bgm:%d:%s", subjectID, m.tier), m.raw)
			return s.deriveCover(ctx, "bangumi", key, m.raw)
		}
	}
}

func isBangumiImageExt(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return ext == ".jpg" || ext == ".jpeg" || ext == ".png" || ext == ".webp" || ext == ".gif"
}

func (s *Service) recordBangumiCoverStatLocked(key string, size int64) {
	if !s.bgmStatsLoaded || !isBangumiImageExt(key) {
		return
	}
	if s.bgmStatsSizes == nil {
		s.bgmStatsSizes = make(map[string]int64)
	}
	if size < 0 {
		size = 0
	}
	if prev, exists := s.bgmStatsSizes[key]; exists {
		s.bgmStatsTotalBytes -= prev
	}
	s.bgmStatsSizes[key] = size
	s.bgmStatsTotalBytes += size
}

func (s *Service) recordBangumiCoverLocked(name string, size int64) {
	s.recordBangumiCoverStatLocked(name, size)
}

func (s *Service) BangumiStats(ctx context.Context) (Stats, error) {
	s.bgmMu.RLock()
	if s.bgmStatsLoaded {
		st := Stats{
			Files: int64(len(s.bgmStatsSizes)),
			Bytes: s.bgmStatsTotalBytes,
		}
		s.bgmMu.RUnlock()
		return st, nil
	}
	s.bgmMu.RUnlock()

	s.bgmMu.Lock()
	defer s.bgmMu.Unlock()
	if s.bgmStatsLoaded {
		return Stats{
			Files: int64(len(s.bgmStatsSizes)),
			Bytes: s.bgmStatsTotalBytes,
		}, nil
	}
	sizes := make(map[string]int64)
	var totalBytes int64

	scanDir := func(dir, keyPrefix string, requireLegacyPattern bool) error {
		if dir == "" {
			return nil
		}
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || strings.HasPrefix(name, ".") || !isBangumiImageExt(name) {
				continue
			}
			if requireLegacyPattern && !isBangumiCoverFile(name) {
				continue
			}
			key := keyPrefix + name
			if _, dup := sizes[key]; dup {
				continue
			}
			if info, err := entry.Info(); err == nil {
				sz := info.Size()
				if sz < 0 {
					sz = 0
				}
				sizes[key] = sz
				totalBytes += sz
			}
		}
		return nil
	}

	if err := scanDir(s.bgmOrigDir, "originals/", false); err != nil {
		return Stats{}, err
	}
	if err := scanDir(s.bgmDir, "", false); err != nil {
		return Stats{}, err
	}
	if s.legacyBgmDir != "" && filepath.Clean(s.legacyBgmDir) != filepath.Clean(s.bgmDir) {
		if err := scanDir(s.legacyBgmDir, "", true); err != nil {
			return Stats{}, err
		}
	}
	s.bgmStatsSizes = sizes
	s.bgmStatsTotalBytes = totalBytes
	s.bgmStatsLoaded = true
	return Stats{
		Files: int64(len(sizes)),
		Bytes: totalBytes,
	}, nil
}

func (s *Service) ClearBangumiCovers(ctx context.Context) error {
	defer s.statsCleanup.Add(1)
	defer s.invalidateFallbackCoverCache()
	s.clearBookMatchCache()
	if err := s.clearBangumiCoverFiles(); err != nil {
		return err
	}
	s.clearDerivedBucket("bangumi")
	return s.store.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE series_metadata SET bgm_cover_path='' WHERE bgm_cover_path<>''`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE book_metadata SET bgm_cover_path='' WHERE bgm_cover_path<>''`)
		return err
	})
}

func (s *Service) clearBangumiCoverFiles() error {
	s.bgmMu.Lock()
	defer s.bgmMu.Unlock()
	s.bgmClearEpoch++
	// Invalidate in-memory stats BEFORE removing files so any partial failure forces
	// the next BangumiStats call to rescan disk instead of serving drifted counts.
	s.bgmStatsLoaded = false
	s.bgmStatsSizes = nil
	s.bgmStatsTotalBytes = 0
	s.invalidateBangumiCoverFailuresLocked()
	if err := os.RemoveAll(s.bgmDir); err != nil {
		return err
	}
	if err := os.MkdirAll(s.bgmDir, 0o700); err != nil {
		return err
	}
	if s.bgmOrigDir != "" {
		if err := os.MkdirAll(s.bgmOrigDir, 0o700); err != nil {
			return err
		}
	}
	if s.legacyBgmDir != "" && filepath.Clean(s.legacyBgmDir) != filepath.Clean(s.bgmDir) {
		entries, err := os.ReadDir(s.legacyBgmDir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		for _, entry := range entries {
			if entry.IsDir() || !isBangumiCoverFile(strings.TrimSuffix(entry.Name(), ".public")) {
				continue
			}
			if err := os.Remove(filepath.Join(s.legacyBgmDir, entry.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	s.bgmStatsSizes = make(map[string]int64)
	s.bgmStatsTotalBytes = 0
	s.bgmStatsLoaded = true
	return nil
}

func isBangumiCoverFile(name string) bool {
	if !strings.HasPrefix(name, "bgm_") || !strings.HasSuffix(name, ".jpg") {
		return false
	}
	id, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(name, "bgm_"), ".jpg"), "_unverified"), 10, 64)
	return err == nil && id > 0
}

func (s *Service) cleanupOrphans(ctx context.Context) error {
	if s == nil || s.store == nil || s.store.DB() == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	cleanupStartedAt := time.Now()
	cutoff := cleanupStartedAt.Add(-orphanMinAge)

	s.cleanupStaleDerivedDirs(ctx)

	rows, err := s.store.DB().QueryContext(ctx, `SELECT path FROM series_thumbnails`)
	if err != nil {
		return err
	}
	defer rows.Close()
	known := make(map[string]struct{})
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		known[filepath.Base(name)] = struct{}{}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, dir := range []string{s.origSeriesDir, s.root} {
		if dir == "" {
			continue
		}
		if err := s.sweepOrphanDir(ctx, dir, known, cutoff, s.removeOrphanIfUnreferenced); err != nil {
			return err
		}
	}
	return s.cleanupBookThumbnailOrphans(ctx, cutoff)
}

func (s *Service) sweepOrphanDir(
	ctx context.Context,
	dir string,
	known map[string]struct{},
	cutoff time.Time,
	removeFn func(ctx context.Context, name, fullPath string, cutoff time.Time),
) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		// Skip dotfiles (including concurrent writeAtomic ".thumbnail-*" temp files).
		if strings.HasPrefix(name, ".") {
			continue
		}
		if _, ok := known[name]; ok {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		removeFn(ctx, name, filepath.Join(dir, name), cutoff)
	}
	return nil
}

func (s *Service) cleanupBookThumbnailOrphans(ctx context.Context, cutoff time.Time) error {
	if s.bookThumbnailDir == "" && s.origBooksDir == "" {
		return nil
	}
	rows, err := s.store.DB().QueryContext(ctx, `SELECT path FROM book_thumbnails`)
	if err != nil {
		return err
	}
	defer rows.Close()
	known := make(map[string]struct{})
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		known[filepath.Base(name)] = struct{}{}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, dir := range []string{s.origBooksDir, s.bookThumbnailDir} {
		if dir == "" {
			continue
		}
		if err := s.sweepOrphanDir(ctx, dir, known, cutoff, s.removeBookOrphanIfUnreferenced); err != nil {
			return err
		}
	}
	return nil
}
