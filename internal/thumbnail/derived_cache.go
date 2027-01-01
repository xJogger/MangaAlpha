// Generational derived thumbnail cache (derived/e<epoch>/<bucket>/<key>.jpg) with
// JPEG-only passthrough, bounded singleflight encoding, and O(1) atomic stats.
// INVARIANT(§2.7)

package thumbnail

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sync/singleflight"

	"github.com/xJogger/fake-komga-115/internal/einkimg"
)

func hashDerivedKey(parts ...string) string {
	h := sha256.New()
	for i, part := range parts {
		if i > 0 {
			_, _ = h.Write([]byte{0})
		}
		_, _ = h.Write([]byte(part))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func hashDerivedKeyWithBytes(prefix string, raw []byte) string {
	h := sha256.New()
	_, _ = h.Write([]byte(prefix))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(raw)
	return hex.EncodeToString(h.Sum(nil))
}

func (s *Service) derivedFilePath(dirName, bucket, key string) string {
	safeKey := filepath.Base(strings.TrimSpace(key))
	if !strings.HasSuffix(strings.ToLower(safeKey), ".jpg") {
		safeKey += ".jpg"
	}
	return filepath.Join(s.derivedDir, dirName, bucket, safeKey)
}

// DerivedStats returns the O(1) atomic file count and byte size of the active
// derived thumbnail cache generation without performing any filesystem walk.
func (s *Service) DerivedStats() Stats {
	if s == nil {
		return Stats{}
	}
	files := s.derivedFiles.Load()
	bytesCnt := s.derivedBytes.Load()
	if files < 0 {
		files = 0
	}
	if bytesCnt < 0 {
		bytesCnt = 0
	}
	return Stats{Files: files, Bytes: bytesCnt}
}

func (s *Service) resetDerivedStats() {
	s.derivedMu.Lock()
	s.derivedGen.Add(1)
	s.derivedWriteSeq.Add(1)
	s.derivedFiles.Store(0)
	s.derivedBytes.Store(0)
	s.derivedMu.Unlock()
}

func (s *Service) recordDerivedWrite(dirName string, existed bool, prevSize, newSize int64) {
	if newSize < 0 {
		newSize = 0
	}
	if prevSize < 0 {
		prevSize = 0
	}
	_, _, activeDir := s.activeDerivedTarget()
	if activeDir != dirName {
		return
	}
	s.derivedMu.Lock()
	defer s.derivedMu.Unlock()
	_, _, activeDir = s.activeDerivedTarget()
	if activeDir != dirName {
		return
	}
	s.derivedWriteSeq.Add(1)
	if existed {
		delta := newSize - prevSize
		if next := s.derivedBytes.Add(delta); next < 0 {
			s.derivedBytes.Store(0)
		}
		return
	}
	s.derivedFiles.Add(1)
	s.derivedBytes.Add(newSize)
}

func (s *Service) recordDerivedRemoval(dirName string, removedFiles, removedBytes int64) {
	if removedFiles <= 0 && removedBytes <= 0 {
		return
	}
	s.derivedMu.Lock()
	defer s.derivedMu.Unlock()
	_, _, activeDir := s.activeDerivedTarget()
	if activeDir != dirName {
		return
	}
	s.derivedWriteSeq.Add(1)
	if next := s.derivedFiles.Add(-removedFiles); next < 0 {
		s.derivedFiles.Store(0)
	}
	if next := s.derivedBytes.Add(-removedBytes); next < 0 {
		s.derivedBytes.Store(0)
	}
}

func (s *Service) getDerivedCachedOnly(bucket, key string) (Data, bool) {
	if s == nil || s.derivedDir == "" {
		return Data{}, false
	}
	_, _, dirName := s.activeDerivedTarget()
	dst := s.derivedFilePath(dirName, bucket, key)
	cached, err := os.ReadFile(dst)
	if err != nil || len(cached) == 0 {
		return Data{}, false
	}
	var width, height int
	if cfg, _, cfgErr := image.DecodeConfig(bytes.NewReader(cached)); cfgErr == nil {
		width, height = cfg.Width, cfg.Height
	}
	return Data{Bytes: cached, MediaType: "image/jpeg", Width: width, Height: height}, true
}

func encodeDerivedInMemory(raw []byte, spec CoverPresetSpec) (Data, error) {
	return encodeDerivedInMemoryWithDecoded(raw, nil, spec)
}

func encodeDerivedInMemoryWithDecoded(raw []byte, decoded image.Image, spec CoverPresetSpec) (Data, error) {
	var (
		jpg  []byte
		w, h int
		err  error
	)
	if decoded != nil {
		jpg, w, h, err = encodeDecodedCoverJPEG(decoded, spec.MaxEdge, spec.Quality)
	} else {
		jpg, w, h, err = encodeCoverJPEG(raw, spec.MaxEdge, spec.Quality)
	}
	if err != nil {
		return Data{}, err
	}
	return Data{Bytes: jpg, MediaType: "image/jpeg", Width: w, Height: h}, nil
}

func readCachedDerivedFile(dst string, origW, origH, maxEdge int) (Data, bool) {
	cached, err := os.ReadFile(dst)
	if err != nil || len(cached) == 0 {
		return Data{}, false
	}
	w, h := scaledSize(origW, origH, maxEdge)
	if dCfg, _, dErr := image.DecodeConfig(bytes.NewReader(cached)); dErr == nil {
		w, h = dCfg.Width, dCfg.Height
	}
	return Data{Bytes: cached, MediaType: "image/jpeg", Width: w, Height: h}, true
}

func (s *Service) serviceClosing() bool {
	return s != nil && s.bgCtx != nil && s.bgCtx.Err() != nil
}

// deriveCover serves a cover derived from master bytes according to the active preset:
//   - Only image/jpeg with max(w,h) <= maxEdge and len(raw) <= 256 KiB passes through zero-reencode.
//   - All other formats (png/webp/gif) or larger JPEGs are never upscaled and are encoded as
//     JPEG at the active preset quality, cached atomically under derived/e<epoch>/<bucket>/<key>.jpg.
func (s *Service) deriveCover(ctx context.Context, bucket, key string, raw []byte) (Data, error) {
	return s.deriveCoverWithDecoded(ctx, bucket, key, raw, nil, "", 0, 0)
}

func (s *Service) deriveCoverWithDecoded(ctx context.Context, bucket, key string, raw []byte, decoded image.Image, format string, origW, origH int) (Data, error) {
	if len(raw) == 0 {
		return Data{}, ErrInvalidCoverImage
	}
	if ctx == nil {
		ctx = context.Background()
	}
	spec, _, dirName := s.activeDerivedTarget()
	if decoded == nil || format == "" || origW <= 0 || origH <= 0 {
		cfg, fmtName, err := einkimg.CheckImageSafe(raw)
		if err != nil {
			return Data{}, fmt.Errorf("%w: validate cover image: %w", ErrInvalidCoverImage, err)
		}
		format, origW, origH = fmtName, cfg.Width, cfg.Height
	}
	if format == "jpeg" && origW <= spec.MaxEdge && origH <= spec.MaxEdge && len(raw) <= CoverDerivedPassthroughMax {
		return Data{Bytes: raw, MediaType: "image/jpeg", Width: origW, Height: origH}, nil
	}
	if s == nil || s.derivedDir == "" {
		return encodeDerivedInMemoryWithDecoded(raw, decoded, spec)
	}
	dst := s.derivedFilePath(dirName, bucket, key)
	if data, hit := readCachedDerivedFile(dst, origW, origH, spec.MaxEdge); hit {
		return data, nil
	}
	coverWarmProbeFromContext(ctx).markLocalDisk()
	flightKey := dirName + "/" + bucket + "/" + key
	return s.runDerivedFlight(ctx, flightKey, dirName, dst, raw, decoded, origW, origH, spec)
}

func (s *Service) runDerivedFlight(ctx context.Context, flightKey, dirName, dst string, raw []byte, decoded image.Image, origW, origH int, spec CoverPresetSpec) (Data, error) {
	for ctx.Err() == nil {
		if s.serviceClosing() {
			// Service is closing/closed: derive purely in memory without spawning
			// untracked goroutines or writing to disk after Close().
			return encodeDerivedInMemoryWithDecoded(raw, decoded, spec)
		}
		ch := s.derivedFlight.DoChan(flightKey, func() (any, error) {
			return s.loadOrEncodeDerived(ctx, dirName, dst, raw, decoded, origW, origH, spec)
		})
		data, retry, err := s.awaitDerivedFlight(ctx, ch, raw, decoded, spec)
		if !retry {
			return data, err
		}
	}
	return Data{}, ctx.Err()
}

func (s *Service) loadOrEncodeDerived(ctx context.Context, dirName, dst string, raw []byte, decoded image.Image, origW, origH int, spec CoverPresetSpec) (Data, error) {
	if !s.tryTrackBackground() {
		return Data{}, context.Canceled
	}
	defer s.finishBackground()
	if data, hit := readCachedDerivedFile(dst, origW, origH, spec.MaxEdge); hit {
		return data, nil
	}
	return s.encodeAndCacheDerived(ctx, dirName, dst, raw, decoded, spec)
}

func (s *Service) awaitDerivedFlight(ctx context.Context, ch <-chan singleflight.Result, raw []byte, decoded image.Image, spec CoverPresetSpec) (Data, bool, error) {
	select {
	case <-ctx.Done():
		return Data{}, false, ctx.Err()
	case res := <-ch:
		if res.Err == nil {
			return res.Val.(Data), false, nil
		}
		if !errors.Is(res.Err, context.Canceled) && !errors.Is(res.Err, context.DeadlineExceeded) {
			return Data{}, false, res.Err
		}
		if ctx.Err() != nil {
			return Data{}, false, ctx.Err()
		}
		if s.serviceClosing() {
			data, err := encodeDerivedInMemoryWithDecoded(raw, decoded, spec)
			return data, false, err
		}
		// Another caller's canceled context aborted the shared flight; retry with ours.
		return Data{}, true, nil
	}
}

func (s *Service) encodeAndCacheDerived(ctx context.Context, dirName, dst string, raw []byte, decoded image.Image, spec CoverPresetSpec) (Data, error) {
	sem := s.derivedSem
	if sem == nil {
		sem = s.importedSem
	}
	if sem != nil {
		select {
		case <-ctx.Done():
			return Data{}, ctx.Err()
		case sem <- struct{}{}:
			defer func() { <-sem }()
		}
	}
	if err := ctx.Err(); err != nil {
		return Data{}, err
	}
	var (
		jpg  []byte
		w, h int
		err  error
	)
	if decoded != nil {
		jpg, w, h, err = encodeDecodedCoverJPEG(decoded, spec.MaxEdge, spec.Quality)
	} else {
		jpg, w, h, err = encodeCoverJPEG(raw, spec.MaxEdge, spec.Quality)
	}
	if err != nil {
		return Data{}, err
	}
	s.persistDerivedIfActive(dirName, dst, jpg)
	return Data{Bytes: jpg, MediaType: "image/jpeg", Width: w, Height: h}, nil
}

func (s *Service) persistDerivedIfActive(dirName, dst string, jpg []byte) {
	// Pre-write check avoids recreating deleted old-epoch dirs on obvious races.
	if _, _, activeDir := s.activeDerivedTarget(); activeDir != dirName {
		return
	}
	var prevSize int64
	existed := false
	if info, statErr := os.Stat(dst); statErr == nil && !info.IsDir() {
		existed = true
		prevSize = info.Size()
	}
	if writeAtomic(dst, jpg) != nil {
		return
	}
	// Post-write recheck eliminates the TOCTOU window where ApplyCoverPreset or ClearDerived
	// advanced the active generation while writeAtomic was in flight.
	if _, _, postDir := s.activeDerivedTarget(); postDir != dirName {
		_ = os.Remove(dst)
		_ = os.Remove(filepath.Dir(dst))
		_ = os.Remove(filepath.Dir(filepath.Dir(dst)))
		return
	}
	s.recordDerivedWrite(dirName, existed, prevSize, int64(len(jpg)))
}

func (s *Service) warmDerivedFromBytes(ctx context.Context, bucket, key string, raw []byte) {
	if s == nil || len(raw) == 0 || ctx.Err() != nil {
		return
	}
	if s.bgCtx != nil && s.bgCtx.Err() != nil {
		return
	}
	_, _ = s.deriveCover(ctx, bucket, key, raw)
}

func (s *Service) removeDerivedFile(bucket, key string) {
	if s == nil || s.derivedDir == "" {
		return
	}
	_, _, dirName := s.activeDerivedTarget()
	dst := s.derivedFilePath(dirName, bucket, key)
	info, statErr := os.Stat(dst)
	if err := os.Remove(dst); err == nil && statErr == nil && !info.IsDir() {
		s.recordDerivedRemoval(dirName, 1, info.Size())
	}
}

func (s *Service) clearDerivedBucket(bucket string) {
	if s == nil || s.derivedDir == "" || bucket == "" {
		return
	}
	_, _, activeDir := s.activeDerivedTarget()
	entries, err := os.ReadDir(s.derivedDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		bucketPath := filepath.Join(s.derivedDir, entry.Name(), bucket)
		var removedFiles, removedBytes int64
		if entry.Name() == activeDir {
			_ = filepath.WalkDir(bucketPath, func(_ string, d fs.DirEntry, walkErr error) error {
				if walkErr != nil || d.IsDir() || strings.HasPrefix(d.Name(), ".") {
					return nil
				}
				if info, iErr := d.Info(); iErr == nil {
					removedFiles++
					removedBytes += info.Size()
				}
				return nil
			})
		}
		_ = os.RemoveAll(bucketPath)
		if entry.Name() == activeDir && (removedFiles > 0 || removedBytes > 0) {
			s.recordDerivedRemoval(activeDir, removedFiles, removedBytes)
		}
	}
}

// ClearDerived removes all cached derived thumbnails across generations, resets atomic
// derived stats, and advances shelf_revision.catalog without altering cover_preset_epoch
// or touching any master covers, book-covers/, or page-favorites/.
func (s *Service) ClearDerived(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.presetMu.Lock()
	s.derivedClearGen++
	activeDir := derivedGenerationDirName(s.coverEpoch, s.derivedClearGen)
	s.presetMu.Unlock()

	s.resetDerivedStats()
	defer s.statsCleanup.Add(1)

	if s.derivedDir != "" {
		entries, err := os.ReadDir(s.derivedDir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		for _, entry := range entries {
			if entry.Name() == activeDir {
				continue
			}
			if err := os.RemoveAll(filepath.Join(s.derivedDir, entry.Name())); err != nil {
				return err
			}
		}
	}
	if s.store != nil {
		return s.store.BumpCatalogRevision(ctx)
	}
	return nil
}

func (s *Service) scheduleStaleDerivedCleanup() {
	if s == nil || s.derivedDir == "" {
		return
	}
	if !s.tryTrackBackground() {
		return
	}
	go func() {
		defer s.finishBackground()
		ctx := s.bgCtx
		if ctx == nil {
			ctx = context.Background()
		}
		s.cleanupStaleDerivedDirs(ctx)
	}()
}

func (s *Service) cleanupStaleDerivedDirs(ctx context.Context) {
	if s == nil {
		return
	}
	if s.derivedDir != "" {
		_, _, activeDir := s.activeDerivedTarget()
		entries, err := os.ReadDir(s.derivedDir)
		if err == nil {
			for _, entry := range entries {
				if ctx != nil && ctx.Err() != nil {
					return
				}
				if entry.Name() == activeDir {
					continue
				}
				_ = os.RemoveAll(filepath.Join(s.derivedDir, entry.Name()))
			}
		}
	}
	// Remove obsolete pre-v4.12 imported-covers/.thumbs/ derivative cache directory.
	if s.importedCoversDir != "" {
		_ = os.RemoveAll(filepath.Join(s.importedCoversDir, ".thumbs"))
	}
}

func (s *Service) runStartupDerivedCalibration(ctx context.Context) {
	if s == nil {
		return
	}
	if s.calibDone != nil {
		defer close(s.calibDone)
	}
	if s.derivedDir == "" {
		return
	}
	for attempt := 0; attempt < 3; attempt++ {
		if ctx.Err() != nil {
			return
		}
		_, _, activeDir := s.activeDerivedTarget()
		genBefore := s.derivedGen.Load()
		seqBefore := s.derivedWriteSeq.Load()
		files, totalBytes, err := scanDerivedDirStats(ctx, filepath.Join(s.derivedDir, activeDir))
		if err != nil || ctx.Err() != nil {
			return
		}
		if s.commitDerivedCalibration(activeDir, genBefore, seqBefore, files, totalBytes, attempt == 2) {
			return
		}
	}
}

func scanDerivedDirStats(ctx context.Context, root string) (files, totalBytes int64, err error) {
	walkErr := filepath.WalkDir(root, func(_ string, d fs.DirEntry, walkErr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil || d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		info, iErr := d.Info()
		if iErr != nil || !info.Mode().IsRegular() {
			return nil
		}
		files++
		if sz := info.Size(); sz > 0 {
			totalBytes += sz
		}
		return nil
	})
	return files, totalBytes, walkErr
}

func (s *Service) commitDerivedCalibration(activeDir string, genBefore, seqBefore uint64, files, totalBytes int64, finalAttempt bool) bool {
	s.derivedMu.Lock()
	defer s.derivedMu.Unlock()
	_, _, nowActiveDir := s.activeDerivedTarget()
	if nowActiveDir != activeDir || s.derivedGen.Load() != genBefore {
		return true
	}
	if s.derivedWriteSeq.Load() == seqBefore {
		s.derivedFiles.Store(files)
		s.derivedBytes.Store(totalBytes)
		return true
	}
	if !finalAttempt {
		return false
	}
	if files > s.derivedFiles.Load() {
		s.derivedFiles.Store(files)
	}
	if totalBytes > s.derivedBytes.Load() {
		s.derivedBytes.Store(totalBytes)
	}
	return true
}
