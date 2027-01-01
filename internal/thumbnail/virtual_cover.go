// Virtual remote cover proxy honoring defer=1 fast-fallback without opening remote pages.
// INVARIANT(§5.1)

package thumbnail

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
)

const (
	defaultVirtualCoverConcurrency = 4
	virtualCoverMaxEdge            = 420
	virtualCoverFailureTTL         = 15 * time.Second
	maxVirtualCoverFailures        = 2048
	prefixSuwayomiSeriesCID        = "suwayomi:manga:"
)

// VirtualCoverResult carries validated cover bytes or a 304 NotModified response
// returned by a remote virtual cover fetcher.
type VirtualCoverResult struct {
	Data        []byte
	ContentType string
	ETag        string
	NotModified bool
}

// VirtualCoverFetcher proxies series or book covers from remote mount backends
// (remote_ma, suwayomi) via a narrow interface so internal/thumbnail never
// imports internal/remotemount.
type VirtualCoverFetcher interface {
	FetchVirtualCover(ctx context.Context, lib database.Library, seriesOrBook, remoteID, ifNoneMatch string) (VirtualCoverResult, error)
}

// WithVirtualCoverFetcher attaches a remote virtual cover fetcher to the service.
func (s *Service) WithVirtualCoverFetcher(f VirtualCoverFetcher) *Service {
	if s == nil {
		return s
	}
	s.externalMu.Lock()
	s.virtualCoverFetcher = f
	s.externalMu.Unlock()
	return s
}

func (s *Service) virtualCoverFetcherRef() VirtualCoverFetcher {
	if s == nil {
		return nil
	}
	s.externalMu.RLock()
	f := s.virtualCoverFetcher
	s.externalMu.RUnlock()
	return f
}

func virtualCoverBaseName(libraryID, seriesOrBook, remoteID string) string {
	sum := sha256.Sum256([]byte(libraryID + "\x00" + seriesOrBook + "\x00" + remoteID))
	return hex.EncodeToString(sum[:])
}

func virtualCoverFileName(libraryID, seriesOrBook, remoteID string) string {
	return virtualCoverBaseName(libraryID, seriesOrBook, remoteID) + ".jpg"
}

func (s *Service) remoteCoverPath(name string) string {
	return filepath.Join(s.remoteCoverDir, filepath.Base(name))
}

func (s *Service) remoteOrigPath(base, ext string) string {
	dir := s.remoteOrigDir
	if dir == "" {
		dir = filepath.Join(s.remoteCoverDir, "originals")
	}
	return filepath.Join(dir, filepath.Base(base)+ext)
}

func (s *Service) readCachedVirtualCover(ctx context.Context, base, legacyPath string, cacheOnly bool) (Data, bool) {
	s.remoteCoverMu.RLock()
	var origRaw []byte
	for _, ext := range coverImageExts {
		if raw, err := os.ReadFile(s.remoteOrigPath(base, ext)); err == nil && len(raw) > 0 {
			origRaw = raw
			break
		}
	}
	if len(origRaw) == 0 {
		legacyRaw, err := os.ReadFile(legacyPath)
		s.remoteCoverMu.RUnlock()
		if err != nil || len(legacyRaw) == 0 {
			return Data{}, false
		}
		return Data{Bytes: legacyRaw, MediaType: "image/jpeg"}, true
	}
	s.remoteCoverMu.RUnlock()
	if cacheOnly {
		return Data{Bytes: origRaw, MediaType: detectImageMediaType(origRaw)}, true
	}
	derived, err := s.deriveCover(ctx, "remote", hashDerivedKeyWithBytes("remote:"+base, origRaw), origRaw)
	if err != nil || len(derived.Bytes) == 0 {
		return Data{}, false
	}
	return derived, true
}

func (s *Service) isVirtualCoverCoolingDown(diskName string) bool {
	now := time.Now()
	s.remoteCoverMu.RLock()
	until, ok := s.remoteCoverFailures[diskName]
	s.remoteCoverMu.RUnlock()
	return ok && now.Before(until)
}

func (s *Service) recordVirtualCoverFailure(diskName string) {
	now := time.Now()
	s.remoteCoverMu.Lock()
	defer s.remoteCoverMu.Unlock()
	if s.remoteCoverFailures == nil {
		s.remoteCoverFailures = make(map[string]time.Time)
	}
	if len(s.remoteCoverFailures) >= maxVirtualCoverFailures {
		for k, until := range s.remoteCoverFailures {
			if !now.Before(until) {
				delete(s.remoteCoverFailures, k)
			}
		}
		if len(s.remoteCoverFailures) >= maxVirtualCoverFailures {
			for k := range s.remoteCoverFailures {
				delete(s.remoteCoverFailures, k)
				break
			}
		}
	}
	s.remoteCoverFailures[diskName] = now.Add(virtualCoverFailureTTL)
}

func (s *Service) clearRemoteCoverFiles() error {
	if s.remoteCoverDir == "" {
		return nil
	}
	s.remoteCoverMu.Lock()
	defer s.remoteCoverMu.Unlock()
	s.remoteCoverClearEpoch++
	clear(s.remoteCoverFailures)
	if err := os.RemoveAll(s.remoteCoverDir); err != nil {
		return err
	}
	if err := os.MkdirAll(s.remoteCoverDir, 0o700); err != nil {
		return err
	}
	if s.remoteOrigDir != "" {
		return os.MkdirAll(s.remoteOrigDir, 0o700)
	}
	return nil
}

// InvalidateVirtualCover removes the cached remote cover file and failure-cooldown
// entry for (libraryID, seriesOrBook, remoteID) so subsequent thumbnail requests
// fetch fresh cover bytes from the upstream server.
func (s *Service) InvalidateVirtualCover(libraryID, seriesOrBook, remoteID string) {
	if s == nil || s.remoteCoverDir == "" {
		return
	}
	libraryID = strings.TrimSpace(libraryID)
	seriesOrBook = strings.TrimSpace(seriesOrBook)
	remoteID = strings.TrimSpace(remoteID)
	if libraryID == "" || seriesOrBook == "" || remoteID == "" {
		return
	}
	base := virtualCoverBaseName(libraryID, seriesOrBook, remoteID)
	diskName := base + ".jpg"
	legacyPath := s.remoteCoverPath(diskName)
	s.remoteCoverMu.Lock()
	s.remoteCoverClearEpoch++
	delete(s.remoteCoverFailures, diskName)
	for _, ext := range coverImageExts {
		if err := os.Remove(s.remoteOrigPath(base, ext)); err != nil && !errors.Is(err, os.ErrNotExist) && s.logger != nil {
			s.logger.Warn("remove invalidated virtual cover original", "file", base+ext, "error", err)
		}
	}
	err := os.Remove(legacyPath)
	s.remoteCoverMu.Unlock()
	if err != nil && !errors.Is(err, os.ErrNotExist) && s.logger != nil {
		s.logger.Warn("remove invalidated virtual cover", "file", diskName, "error", err)
	}
}

func (s *Service) isSeriesNSFWFailClosed(ctx context.Context, seriesID string) bool {
	if s.store == nil || strings.TrimSpace(seriesID) == "" {
		return true
	}
	var isNSFW int
	err := s.store.DB().QueryRowContext(ctx, `SELECT coalesce(is_nsfw, 0) FROM series_metadata WHERE series_id=?`, seriesID).Scan(&isNSFW)
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	if err != nil {
		return true
	}
	return isNSFW != 0
}

func (s *Service) getVirtualSeriesCover(ctx context.Context, series database.Series) (Data, bool, error) {
	if s.virtualCoverFetcherRef() == nil || s.store == nil {
		return Data{}, false, nil
	}
	lib, err := s.store.LibraryBasic(ctx, series.LibraryID)
	if err != nil || !lib.Enabled || !lib.Caps().IsVirtualRemoteMount {
		return Data{}, false, nil
	}
	if !s.store.ShowNSFW(ctx) && s.isSeriesNSFWFailClosed(ctx, series.ID) {
		return Data{}, false, nil
	}
	remoteID := strings.TrimSpace(series.CID)
	if remoteID == "" {
		return Data{}, false, nil
	}
	return s.getVirtualCover(ctx, lib, "series", remoteID, false)
}

func (s *Service) resolveSuwayomiBookSeriesCID(ctx context.Context, book database.Book) string {
	parent := strings.TrimSpace(book.ParentCID)
	if strings.HasPrefix(parent, prefixSuwayomiSeriesCID) {
		return parent
	}
	if s.store != nil && book.SeriesID != "" {
		if ser, err := s.store.SeriesByIDAny(ctx, book.SeriesID, true); err == nil {
			if cid := strings.TrimSpace(ser.CID); cid != "" {
				return cid
			}
		}
	}
	return parent
}

func (s *Service) resolveVirtualBookCover(ctx context.Context, candidates []bookCoverCandidate, cacheOnly bool) (bookCoverHit, error) {
	if s.virtualCoverFetcherRef() == nil || s.store == nil {
		return bookCoverHit{}, nil
	}
	showNSFW := s.store.ShowNSFW(ctx)
	for _, item := range candidates {
		if !showNSFW && (item.meta.BgmIsNSFW || s.isSeriesNSFWFailClosed(ctx, item.book.SeriesID)) {
			continue
		}
		lib, err := s.store.LibraryBasic(ctx, item.book.LibraryID)
		if err != nil || !lib.Enabled || !lib.Caps().IsVirtualRemoteMount {
			continue
		}
		var (
			kind     string
			remoteID string
		)
		if lib.Caps().SupportsVirtualBookCover {
			kind = "book"
			remoteID = strings.TrimSpace(item.book.FileID)
		} else {
			// Suwayomi chapters have no independent chapter cover; fall back to the parent manga cover.
			kind = "series"
			remoteID = s.resolveSuwayomiBookSeriesCID(ctx, item.book)
		}
		if remoteID == "" {
			continue
		}
		data, ok, vErr := s.getVirtualCover(ctx, lib, kind, remoteID, cacheOnly)
		if errors.Is(vErr, ErrCoverWarming) || errors.Is(vErr, context.Canceled) || errors.Is(vErr, context.DeadlineExceeded) {
			return bookCoverHit{}, vErr
		}
		if ok && len(data.Bytes) > 0 {
			return bookCoverHit{Data: data, source: "remote"}, nil
		}
	}
	return bookCoverHit{}, nil
}

func (s *Service) getVirtualCover(
	ctx context.Context,
	lib database.Library,
	seriesOrBook, remoteID string,
	cacheOnly bool,
) (Data, bool, error) {
	fetcher := s.virtualCoverFetcherRef()
	if fetcher == nil || s.remoteCoverDir == "" {
		return Data{}, false, nil
	}
	base := virtualCoverBaseName(lib.ID, seriesOrBook, remoteID)
	diskName := base + ".jpg"
	legacyPath := s.remoteCoverPath(diskName)
	if cached, hit := s.readCachedVirtualCover(ctx, base, legacyPath, cacheOnly); hit {
		return cached, true, nil
	}
	if cacheOnly {
		return Data{}, false, nil
	}
	if s.isVirtualCoverCoolingDown(diskName) {
		return Data{}, false, nil
	}

	// Defer mode (?defer=1): never block the foreground HTTP request on a cold
	// remote cover fetch; schedule bounded background warming and return ErrCoverWarming.
	if deferEnabled, deferSet := thumbnailDeferFromContext(ctx); deferSet && deferEnabled {
		s.scheduleVirtualCoverWarm(lib, seriesOrBook, remoteID, base, diskName, legacyPath, fetcher)
		return Data{}, false, ErrCoverWarming
	}

	data, err := s.fetchAndCacheVirtualCover(ctx, lib, seriesOrBook, remoteID, base, diskName, legacyPath, fetcher)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return Data{}, false, err
		}
		return Data{}, false, nil
	}
	if len(data.Bytes) == 0 {
		return Data{}, false, nil
	}
	return data, true, nil
}

func (s *Service) scheduleVirtualCoverWarm(
	lib database.Library,
	seriesOrBook, remoteID, base, diskName, legacyPath string,
	fetcher VirtualCoverFetcher,
) {
	warmKey := "vcover:" + diskName
	if !s.claim(warmKey) {
		return
	}
	go func() {
		defer s.inflightWG.Done()
		defer s.release(warmKey)
		baseCtx := s.bgCtx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		warmCtx, cancel := context.WithTimeout(netlimit.WithLowPriority(baseCtx), 20*time.Second)
		defer cancel()
		_, _ = s.fetchAndCacheVirtualCover(warmCtx, lib, seriesOrBook, remoteID, base, diskName, legacyPath, fetcher)
	}()
}

func (s *Service) commitVirtualCoverFile(base, ext, diskName, legacyPath, tmpPath string, clearEpoch uint64) error {
	s.remoteCoverMu.Lock()
	defer s.remoteCoverMu.Unlock()
	if s.remoteCoverClearEpoch != clearEpoch {
		return nil
	}
	for _, oldExt := range coverImageExts {
		if oldExt != ext {
			_ = os.Remove(s.remoteOrigPath(base, oldExt))
		}
	}
	if err := os.Rename(tmpPath, s.remoteOrigPath(base, ext)); err != nil {
		return err
	}
	_ = os.Remove(legacyPath)
	delete(s.remoteCoverFailures, diskName)
	return nil
}

func (s *Service) fetchAndCacheVirtualCover(
	ctx context.Context,
	lib database.Library,
	seriesOrBook, remoteID, base, diskName, legacyPath string,
	fetcher VirtualCoverFetcher,
) (Data, error) {
	ch := s.remoteCoverFlight.DoChan(diskName, func() (any, error) {
		return s.loadOrFetchVirtualCover(ctx, lib, seriesOrBook, remoteID, base, diskName, legacyPath, fetcher)
	})

	select {
	case <-ctx.Done():
		return Data{}, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return Data{}, res.Err
		}
		data, _ := res.Val.(Data)
		return data, nil
	}
}

func (s *Service) loadOrFetchVirtualCover(
	ctx context.Context,
	lib database.Library,
	seriesOrBook, remoteID, base, diskName, legacyPath string,
	fetcher VirtualCoverFetcher,
) (Data, error) {
	if !s.tryTrackBackground() {
		return Data{}, context.Canceled
	}
	defer s.finishBackground()
	if cached, hit := s.readCachedVirtualCover(ctx, base, legacyPath, false); hit {
		return cached, nil
	}
	if s.isVirtualCoverCoolingDown(diskName) {
		return Data{}, nil
	}
	s.remoteCoverMu.RLock()
	clearEpoch := s.remoteCoverClearEpoch
	s.remoteCoverMu.RUnlock()

	// Preserve request context values (e.g., X-MA-Mount-Chain) while detaching
	// from caller cancellation and binding lifetime to service shutdown.
	dlCtx, dlCleanup := s.detachWithServiceLifecycle(ctx, 20*time.Second)
	defer dlCleanup()

	select {
	case s.remoteCoverSem <- struct{}{}:
		defer func() { <-s.remoteCoverSem }()
	case <-dlCtx.Done():
		return Data{}, dlCtx.Err()
	}
	if cached, hit := s.readCachedVirtualCover(dlCtx, base, legacyPath, false); hit {
		return cached, nil
	}

	res, err := fetcher.FetchVirtualCover(dlCtx, lib, seriesOrBook, remoteID, "")
	if err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			s.recordVirtualCoverFailure(diskName)
		}
		return Data{}, err
	}
	if res.NotModified || len(res.Data) == 0 {
		return Data{}, nil
	}
	return s.persistAndDeriveVirtualCover(dlCtx, base, diskName, legacyPath, clearEpoch, res.Data)
}

func (s *Service) persistAndDeriveVirtualCover(
	dlCtx context.Context,
	base, diskName, legacyPath string,
	clearEpoch uint64,
	raw []byte,
) (Data, error) {
	decoded, format, _, ext, width, height, vErr := validateAndDecodeCoverOriginal(raw)
	if vErr != nil {
		s.recordVirtualCoverFailure(diskName)
		return Data{}, vErr
	}
	origDir := s.remoteOrigDir
	if origDir == "" {
		origDir = filepath.Join(s.remoteCoverDir, "originals")
	}
	tmpPath, err := writeTempCacheFile(origDir, ".rcover-*", raw)
	if err != nil {
		return Data{}, err
	}
	defer os.Remove(tmpPath)

	if err := s.commitVirtualCoverFile(base, ext, diskName, legacyPath, tmpPath, clearEpoch); err != nil {
		return Data{}, err
	}
	return s.deriveCoverWithDecoded(dlCtx, "remote", hashDerivedKeyWithBytes("remote:"+base, raw), raw, decoded, format, width, height)
}
