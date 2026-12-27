package thumbnail

// INVARIANT(§2.7, §3.3)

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
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
	"golang.org/x/sync/singleflight"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/einkimg"
	"github.com/xJogger/fake-komga-115/internal/importedcover"
)

type ExternalCoverFetcher func(ctx context.Context, sourceID, entryID, coverURL string) ([]byte, string, error)

type NSFWFallbackCoverFetcher func(ctx context.Context, seriesID string) ([]byte, string, error)

type CoverFetcher func(ctx context.Context, coverURL string, subjectID int64) ([]byte, error)

const (
	defaultMaxEdge         = 300
	jpegQuality            = 75
	bgmFailureTTL          = 5 * time.Minute
	bgmTransientFailureTTL = 15 * time.Second
	maxBgmFailures         = 2048
	maxBookMatchCache      = 2048
	bgmNSFWCooldown        = 30 * time.Minute
)

var errBangumiCoverUnavailable = errors.New("Bangumi cover unavailable")

// ErrCoverWarming indicates that cover resolution is continuing in the background.
var ErrCoverWarming = errors.New("cover is warming")

// ErrInvalidCoverImage indicates that uploaded or fetched cover image bytes are invalid,
// unsupported, or exceed safe image dimension limits.
var ErrInvalidCoverImage = errors.New("invalid or unsupported cover image")

const (
	defaultForegroundBudget   = 1500 * time.Millisecond
	localDiskForegroundBudget = 15 * time.Second
)

var foregroundBudget = defaultForegroundBudget

var nonDeferForegroundBudget = 4 * time.Second

var queuedForegroundBudget = 60 * time.Millisecond

var (
	orphanCleanupDelay = 5 * time.Second
	orphanMinAge       = 2 * time.Minute
)

type bgmNSFWFailure struct {
	consecutive int
	until       time.Time
}

type Data struct {
	Bytes     []byte
	MediaType string
	Width     int
	Height    int
}

type Stats struct {
	Files int64 `json:"files"`
	Bytes int64 `json:"bytes"`
}

type SeriesStats struct {
	SourceBookID       string
	SourceVersion      string
	MediaType          string
	Width              int
	Height             int
	Size               int
	GenerationDuration time.Duration
	UpdatedAt          time.Time
}

type Service struct {
	store  *database.Store
	root   string
	bgmDir string
	logger *slog.Logger

	bgmFetcher         CoverFetcher
	publicBgmFetcher   CoverFetcher
	bgmFlight          singleflight.Group
	importedFlight     singleflight.Group
	importedSem        chan struct{}
	bgmSlots           *bgmSlotPool
	bgmMu              sync.RWMutex
	bgmFailures        map[string]time.Time
	bgmNSFWFailures    map[string]bgmNSFWFailure
	bgmUserEpoch       map[string]uint64
	bgmEpoch           uint64
	bgmClearEpoch      uint64
	bgmStatsLoaded     bool
	bgmStatsSizes      map[string]int64
	bgmStatsTotalBytes int64

	externalMu             sync.RWMutex
	externalFetcher        ExternalCoverFetcher
	bookExternalFetcher    BookExternalCoverFetcher
	tankobonMatcher        TankobonMatcher
	nsfwFallbackFetcher    NSFWFallbackCoverFetcher
	invalidateNSFWFallback func()
	virtualCoverFetcher    VirtualCoverFetcher

	remoteCoverDir        string
	remoteCoverMu         sync.RWMutex
	remoteCoverFlight     singleflight.Group
	remoteCoverSem        chan struct{}
	remoteCoverFailures   map[string]time.Time
	remoteCoverClearEpoch uint64

	importedCoversDir string
	bookThumbnailDir  string
	bookCoverDir      string
	bookBgmDir        string
	legacyBgmDir      string
	bookCoverMu       sync.RWMutex
	bookThumbnailMu   sync.RWMutex
	bookMatchMu       sync.RWMutex
	bookMatchCache    map[string]VolumeMatchResult

	bgCtx         context.Context
	bgCancel      context.CancelFunc
	cleanupCancel context.CancelFunc
	cleanupDone   chan struct{}
	migrateCancel context.CancelFunc
	migrateDone   chan struct{}
	closeOnce     sync.Once

	operationMu    sync.RWMutex
	statsCleanup   atomic.Uint64
	inflightMu     sync.Mutex
	inflight       map[string]struct{}
	inflightCount  int
	inflightDone   chan struct{}
	inflightClosed bool
	inflightWG     sync.WaitGroup
}

func New(store *database.Store, root string, logger *slog.Logger) (*Service, error) {
	return NewWithDataDir(store, root, filepath.Dir(root), logger)
}

func NewWithDataDir(store *database.Store, root, dataDir string, logger *slog.Logger) (*Service, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	bgmDir := filepath.Join(filepath.Dir(root), "bangumi")
	if err := os.MkdirAll(bgmDir, 0o700); err != nil {
		return nil, err
	}
	remoteCoverDir := filepath.Join(filepath.Dir(root), "remote-covers")
	if err := os.MkdirAll(remoteCoverDir, 0o700); err != nil {
		return nil, err
	}
	legacyBgmDir := filepath.Join(dataDir, "bangumi")
	bgCtx, bgCancel := context.WithCancel(context.Background())
	service := &Service{
		store: store, root: root, bgmDir: bgmDir, logger: logger,
		remoteCoverDir:      remoteCoverDir,
		remoteCoverSem:      make(chan struct{}, defaultVirtualCoverConcurrency),
		remoteCoverFailures: make(map[string]time.Time),
		importedCoversDir:   filepath.Join(dataDir, "imported-covers"),
		bookThumbnailDir:    filepath.Join(dataDir, "book-thumbnails"),
		bookCoverDir:        filepath.Join(dataDir, "book-covers"),
		bookBgmDir:          bgmDir,
		legacyBgmDir:        legacyBgmDir,
		bgmSlots:            newBgmSlotPool(defaultBgmConcurrency, defaultBgmMaxQueue),
		importedSem:         make(chan struct{}, max(2, min(4, runtime.NumCPU()))),
		bgmFailures:         make(map[string]time.Time),
		bgmNSFWFailures:     make(map[string]bgmNSFWFailure),
		bgmUserEpoch:        make(map[string]uint64),
		bookMatchCache:      make(map[string]VolumeMatchResult),
		bgCtx:               bgCtx,
		bgCancel:            bgCancel,
		inflight:            make(map[string]struct{}),
	}
	cleanupCtx, cleanupCancel := context.WithCancel(context.Background())
	service.cleanupCancel = cleanupCancel
	service.cleanupDone = make(chan struct{})
	go service.runStartupOrphanCleanup(cleanupCtx, orphanCleanupDelay)
	if filepath.Clean(legacyBgmDir) != filepath.Clean(bgmDir) {
		migrateCtx, migrateCancel := context.WithCancel(context.Background())
		service.migrateCancel = migrateCancel
		service.migrateDone = make(chan struct{})
		go service.migrateLegacyBangumiCovers(migrateCtx)
	}
	return service, nil
}

// Close stops background cover maintenance and drains in-flight thumbnail generation.
func (s *Service) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		s.inflightMu.Lock()
		s.inflightClosed = true
		s.inflightMu.Unlock()
		if s.bgCancel != nil {
			s.bgCancel()
		}
		if s.cleanupCancel != nil {
			s.cleanupCancel()
		}
		if s.migrateCancel != nil {
			s.migrateCancel()
		}
		if s.cleanupDone != nil {
			<-s.cleanupDone
		}
		if s.migrateDone != nil {
			<-s.migrateDone
		}
		s.inflightWG.Wait()
	})
}

// WaitOrphanCleanup blocks until the startup orphan thumbnail cleanup finishes or ctx ends.
func (s *Service) WaitOrphanCleanup(ctx context.Context) error {
	if s == nil || s.cleanupDone == nil {
		return nil
	}
	select {
	case <-s.cleanupDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// WaitLegacyMigration blocks until the startup legacy Bangumi cover migration finishes or ctx ends.
func (s *Service) WaitLegacyMigration(ctx context.Context) error {
	if s == nil || s.migrateDone == nil {
		return nil
	}
	select {
	case <-s.migrateDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// WaitInflight blocks until all active asynchronous thumbnail generation tasks finish or ctx ends.
func (s *Service) WaitInflight(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		s.inflightMu.Lock()
		done := s.inflightDone
		s.inflightMu.Unlock()
		if done == nil {
			return nil
		}
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *Service) SetBangumiCoverFetcher(fetcher CoverFetcher) {
	s.bgmFetcher = fetcher
}

func (s *Service) SetPublicBangumiCoverFetcher(fetcher CoverFetcher) {
	s.publicBgmFetcher = fetcher
}

func (s *Service) SetExternalCoverFetcher(fetcher ExternalCoverFetcher) {
	s.externalMu.Lock()
	defer s.externalMu.Unlock()
	s.externalFetcher = fetcher
	s.bookExternalFetcher = nil
	if fetcher != nil {
		s.bookExternalFetcher = func(ctx context.Context, sourceID, entryID, parentEntryID, coverURL string) ([]byte, string, error) {
			if parentEntryID != "" {
				entryID = parentEntryID
			}
			return fetcher(ctx, sourceID, entryID, coverURL)
		}
	}
}

func (s *Service) SetNSFWFallbackCoverFetcher(fetcher NSFWFallbackCoverFetcher, invalidate func()) {
	s.externalMu.Lock()
	defer s.externalMu.Unlock()
	s.nsfwFallbackFetcher, s.invalidateNSFWFallback = fetcher, invalidate
}

// SetLocalFirstPageFetcher is retained for callers built against the old
// thumbnail API. Archive pages are supplied by a reader or a maintenance task.
func (s *Service) SetLocalFirstPageFetcher(func(context.Context, database.Book) ([]byte, error)) {}

func (s *Service) MaybeGenerate(book database.Book, pageNumber int, page []byte) {
	if s == nil || pageNumber != 1 || len(page) == 0 {
		return
	}
	key := book.ID + "\x00" + archive.BookVersion(book)
	if !s.claim(key) {
		return
	}
	go func() {
		defer s.inflightWG.Done()
		defer s.release(key)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := s.GenerateBookThumbnail(ctx, book, page); err != nil && s.logger != nil {
			s.logger.Warn("could not cache book thumbnail", "book", book.ID)
		}
		if err := s.Generate(ctx, book, page); err != nil && s.logger != nil {
			s.logger.Warn("could not cache series thumbnail", "series", book.SeriesID)
		}
	}()
}

func (s *Service) Generate(ctx context.Context, book database.Book, page []byte) error {
	return s.GenerateWithOptions(ctx, book, page, false)
}

// calibratedBookMatches reports whether current matches candidate's file identity,
// allowing a post-first-read size calibration transition (Size<=0 or NeedSizeCalibration
// -> calibrated Size>0) without dropping the generated cover.
func calibratedBookMatches(candidate, current database.Book) bool {
	if candidate.ID == "" || candidate.ID != current.ID {
		return false
	}
	if archive.BookVersion(candidate) == archive.BookVersion(current) {
		return true
	}
	if (candidate.Size <= 0 || candidate.NeedSizeCalibration) && current.Size > 0 && !current.NeedSizeCalibration {
		candidate.Size = current.Size
		return archive.BookVersion(candidate) == archive.BookVersion(current)
	}
	return false
}

func (s *Service) GenerateWithOptions(
	ctx context.Context,
	book database.Book,
	page []byte,
	force bool,
) error {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	started := time.Now()

	first, err := s.store.FirstBookInSeries(ctx, book.SeriesID)
	if err != nil {
		return err
	}
	if !calibratedBookMatches(book, first) {
		return nil
	}
	version := archive.BookVersion(first)
	if current, ok, err := s.metadata(ctx, book.SeriesID); err != nil {
		return err
	} else if !force && ok && current.SourceBookID == first.ID && current.SourceVersion == version {
		if _, err := os.Stat(s.path(current.Path)); err == nil {
			return nil
		}
	}

	thumbnail, width, height, err := compress(page)
	if err != nil {
		return err
	}
	name := fileName(book.SeriesID)
	if err := writeAtomic(s.path(name), thumbnail); err != nil {
		return err
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = s.store.DB().ExecContext(ctx, `
INSERT INTO series_thumbnails(
 series_id,source_book_id,source_version,path,media_type,width,height,size,
 generation_duration_ns,created_at,updated_at
) VALUES(?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(series_id) DO UPDATE SET
 source_book_id=excluded.source_book_id,source_version=excluded.source_version,
 path=excluded.path,media_type=excluded.media_type,width=excluded.width,height=excluded.height,
 size=excluded.size,generation_duration_ns=excluded.generation_duration_ns,
 updated_at=excluded.updated_at`,
		book.SeriesID, first.ID, version, name, "image/jpeg", width, height,
		len(thumbnail), time.Since(started).Nanoseconds(), now, now)
	if err != nil {
		_ = os.Remove(s.path(name))
		return err
	}
	s.store.InvalidateGlobalPerformance()
	if s.logger != nil {
		s.logger.Info("series thumbnail generated", "series", book.SeriesID, "book", book.ID, "width", width, "height", height)
	}
	return nil
}

func (s *Service) SetGenerationDuration(
	ctx context.Context,
	seriesID string,
	duration time.Duration,
) error {
	if duration <= 0 {
		return nil
	}
	_, err := s.store.DB().ExecContext(ctx, `
UPDATE series_thumbnails SET generation_duration_ns=? WHERE series_id=?`,
		duration.Nanoseconds(), seriesID)
	return err
}

type thumbnailBudgetStartKey struct{}

// WithThumbnailBudgetStart attaches a shared foreground wait budget start timestamp
// so chained cover lookups (e.g. book cover -> series cover fallback) share a single budget.
func WithThumbnailBudgetStart(ctx context.Context, started time.Time) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, exists := ctx.Value(thumbnailBudgetStartKey{}).(time.Time); exists {
		return ctx
	}
	return context.WithValue(ctx, thumbnailBudgetStartKey{}, started)
}

func thumbnailBudgetStartFromContext(ctx context.Context) (time.Time, bool) {
	if ctx == nil {
		return time.Time{}, false
	}
	started, ok := ctx.Value(thumbnailBudgetStartKey{}).(time.Time)
	return started, ok && !started.IsZero()
}

// GetCachedBookThumbnail reads only an already-cached on-disk book thumbnail
// (checking union source layers read-only) without opening archives or making network requests.
func (s *Service) GetCachedBookThumbnail(ctx context.Context, book database.Book) (Data, bool, error) {
	candidates, err := s.bookCoverCandidates(ctx, book)
	if err != nil {
		return Data{}, false, err
	}
	for _, item := range candidates {
		data, ok, err := s.readBookThumbnail(ctx, item.book)
		if err != nil || ok {
			return data, ok, err
		}
	}
	return Data{}, false, nil
}

// GetForThumbnail limits the HTTP wait while a cold cover warms its disk cache.
func (s *Service) GetForThumbnail(ctx context.Context, seriesID string) (Data, bool, error) {
	return s.waitForThumbnailWithMeta(ctx, "series", seriesID, func(ctx context.Context) (Data, bool, error) {
		return s.Get(ctx, seriesID)
	})
}

func waitForThumbnail(ctx context.Context, resolve func(context.Context) (Data, bool, error)) (Data, bool, error) {
	return (*Service)(nil).waitForThumbnailWithMeta(ctx, "cover", "", resolve)
}

func waitForThumbnailWithMeta(ctx context.Context, targetKind, targetID string, resolve func(context.Context) (Data, bool, error)) (Data, bool, error) {
	return (*Service)(nil).waitForThumbnailWithMeta(ctx, targetKind, targetID, resolve)
}

func (s *Service) detachWithServiceLifecycle(ctx context.Context, timeout time.Duration) (context.Context, func()) {
	dlCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	if s == nil || s.bgCtx == nil {
		return dlCtx, cancel
	}
	stop := context.AfterFunc(s.bgCtx, cancel)
	return dlCtx, func() {
		stop()
		cancel()
	}
}

func resolveForegroundWaitPlan(ctx context.Context, probe *coverWarmProbe) (started, deadline time.Time, localCh, queuedCh <-chan struct{}) {
	deferEnabled, deferSet := thumbnailDeferFromContext(ctx)
	customBudget := foregroundBudget != defaultForegroundBudget
	budget := foregroundBudget
	if deferSet && !deferEnabled && !customBudget {
		budget = nonDeferForegroundBudget
	}
	started = time.Now()
	if sharedStart, ok := thumbnailBudgetStartFromContext(ctx); ok {
		started = sharedStart
	}
	deadline = started.Add(budget)
	if !customBudget {
		localCh = probe.localDisk
	}
	if !deferSet || deferEnabled || customBudget {
		// Non-defer clients (Mihon, OPDS, raw <img>) receive a 200 placeholder on
		// timeout and do not auto-retry, so never fast-bail them in 60ms.
		queuedCh = probe.queued
	}
	return started, deadline, localCh, queuedCh
}

func recordCoverWaitTimeout(ctx context.Context, queuedFastBailed bool, targetKind, targetID string, started time.Time) {
	if queuedFastBailed || ctx.Err() != nil {
		return
	}
	diagnostics.Default().Record(diagnostics.Event{
		Level:         diagnostics.LevelWarn,
		Component:     "thumbnail",
		Stage:         "cover_timeout",
		Action:        targetKind,
		Code:          "COVER_WAIT_TIMEOUT",
		DurationMs:    time.Since(started).Milliseconds(),
		CorrelationID: targetID,
		Detail:        "cover resolution exceeded foreground wait budget",
		Meta:          map[string]any{"reason": "foreground_timeout"},
	})
}

func resetWaitTimer(timer *time.Timer, d time.Duration) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	timer.Reset(max(time.Millisecond, d))
}

func (s *Service) waitForThumbnailWithMeta(ctx context.Context, targetKind, targetID string, resolve func(context.Context) (Data, bool, error)) (Data, bool, error) {
	const backgroundBudget = 20 * time.Second
	if err := ctx.Err(); err != nil {
		return Data{}, false, err
	}
	if !s.tryTrackBackground() {
		return Data{}, false, context.Canceled
	}
	type result struct {
		data  Data
		found bool
		err   error
	}
	probe := newCoverWarmProbe()
	ready := make(chan result, 1)
	started, deadline, localCh, queuedCh := resolveForegroundWaitPlan(ctx, probe)
	timer := time.NewTimer(max(time.Millisecond, time.Until(deadline)))
	defer timer.Stop()
	go func() {
		defer s.finishBackground()
		downloadCtx, cleanup := s.detachWithServiceLifecycle(withCoverWarmProbe(ctx, probe), backgroundBudget)
		defer cleanup()
		data, found, err := resolve(downloadCtx)
		ready <- result{data, found, err}
	}()
	queuedFastBailed := false
	for {
		select {
		case <-ctx.Done():
			probe.abort()
			return Data{}, false, ctx.Err()
		case <-localCh:
			localCh = nil
			queuedCh = nil
			if localDeadline := started.Add(localDiskForegroundBudget); localDeadline.After(deadline) {
				deadline = localDeadline
				resetWaitTimer(timer, time.Until(deadline))
			}
		case <-queuedCh:
			queuedCh = nil
			if queuedWait := queuedForegroundBudget; queuedWait > 0 && time.Now().Add(queuedWait).Before(deadline) {
				queuedFastBailed = true
				resetWaitTimer(timer, queuedWait)
			}
		case <-timer.C:
			select {
			case result := <-ready:
				return result.data, result.found, result.err
			default:
				recordCoverWaitTimeout(ctx, queuedFastBailed, targetKind, targetID, started)
				return Data{}, false, ErrCoverWarming
			}
		case result := <-ready:
			return result.data, result.found, result.err
		}
	}
}

func (s *Service) Get(ctx context.Context, seriesID string) (Data, bool, error) {
	series, err := s.store.SeriesByID(ctx, seriesID)
	if err != nil {
		return Data{}, false, err
	}
	seriesID = series.ID
	preferred, oneShotCustomChecked, localChecked, err := s.getPreferredCover(ctx, series)
	if err != nil {
		return Data{}, false, err
	}
	if len(preferred.Bytes) > 0 {
		if _, err := s.store.SeriesByID(ctx, seriesID); err != nil {
			return Data{}, false, err
		}
		return preferred, true, nil
	}
	if !oneShotCustomChecked {
		if custom := s.getOneShotBookCustomCover(ctx, series, false); len(custom.Bytes) > 0 {
			if _, err := s.store.SeriesByID(ctx, seriesID); err != nil {
				return Data{}, false, err
			}
			return custom, true, nil
		}
	}
	if !localChecked {
		data, ok, err := s.getBookCover(ctx, seriesID)
		if err != nil || ok {
			return data, ok, err
		}
	}
	vdata, ok, err := s.getVirtualSeriesCover(ctx, series)
	if err != nil {
		return Data{}, false, err
	}
	if ok && len(vdata.Bytes) > 0 {
		if _, err := s.store.SeriesByID(ctx, seriesID); err != nil {
			return Data{}, false, err
		}
		return vdata, true, nil
	}
	return Data{}, false, nil
}

func (s *Service) getBookCover(ctx context.Context, seriesID string) (Data, bool, error) {
	s.operationMu.RLock()
	defer s.operationMu.RUnlock()

	if data, ok, err := s.getOwnBookCover(ctx, seriesID, false); err != nil || ok {
		return data, ok, err
	}
	// Union library fallback: reuse existing physical source series cover read-only (zero duplicate disk files).
	if fallbackIDs, err := s.store.UnionSeriesCoverFallback(ctx, seriesID); err == nil {
		for _, srcSeriesID := range fallbackIDs {
			if data, ok, fErr := s.getOwnBookCover(ctx, srcSeriesID, true); fErr == nil && ok {
				return data, true, nil
			}
		}
	}
	return Data{}, false, nil
}

func (s *Service) getOwnBookCover(ctx context.Context, seriesID string, includeHidden bool) (Data, bool, error) {
	var (
		first database.Book
		err   error
	)
	if includeHidden {
		first, err = s.store.FirstBookInSeriesAny(ctx, seriesID)
	} else {
		first, err = s.store.FirstBookInSeries(ctx, seriesID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return Data{}, false, nil
	}
	if err != nil {
		return Data{}, false, err
	}
	item, ok, err := s.metadata(ctx, seriesID)
	if err != nil {
		return Data{}, false, err
	}
	if !ok {
		return s.readBookThumbnail(ctx, first)
	}
	if item.SourceBookID != first.ID || item.SourceVersion != archive.BookVersion(first) {
		s.delete(ctx, seriesID, item)
		return s.readBookThumbnail(ctx, first)
	}
	data, err := os.ReadFile(s.path(item.Path))
	if errors.Is(err, fs.ErrNotExist) {
		s.delete(ctx, seriesID, item)
		return s.readBookThumbnail(ctx, first)
	}
	if err != nil {
		return Data{}, false, err
	}
	return Data{
		Bytes: data, MediaType: item.MediaType, Width: item.Width, Height: item.Height,
	}, true, nil
}

func (s *Service) GetOrFetchBangumiCover(ctx context.Context, subjectID int64, coverURL string) (Data, error) {
	scope, ok := database.UserScopeFromContext(ctx)
	if !ok || !scope.IsAdmin {
		return Data{}, sql.ErrNoRows
	}
	scope.AllowNSFW, scope.ShowNSFW = true, true
	return s.getOrFetchBangumiCover(database.WithUserScope(ctx, scope), subjectID, coverURL, false)
}

func (s *Service) getOrFetchBangumiCover(ctx context.Context, subjectID int64, previewURL string, nsfwSeries bool) (Data, error) {
	return s.getOrFetchBangumiCoverWithPublic(ctx, subjectID, previewURL, nsfwSeries, false)
}

func (s *Service) getOrFetchBangumiCoverWithPublic(ctx context.Context, subjectID int64, previewURL string, nsfwSeries, knownPublic bool) (Data, error) {
	if subjectID <= 0 {
		return Data{}, errors.New("invalid Bangumi subject ID")
	}
	expectedFile := fmt.Sprintf("bgm_%d.jpg", subjectID)
	diskFull := filepath.Join(s.bgmDir, expectedFile)
	if previewURL != "" {
		// A preview URL supplied by the caller must never replace the canonical
		// image subsequently served from a series thumbnail endpoint.
		sum := sha256.Sum256([]byte(previewURL))
		diskFull = filepath.Join(s.bgmDir, fmt.Sprintf("preview_%d_%x.jpg", subjectID, sum))
	}
	return s.fetchBangumiCover(ctx, subjectID, previewURL, diskFull, nsfwSeries, knownPublic)
}

func (s *Service) fetchBangumiCoverRaw(dlCtx context.Context, scope database.UserScope, coverURL string, subjectID int64, knownPublic bool) ([]byte, error) {
	if knownPublic && s.publicBgmFetcher != nil {
		return s.publicBgmFetcher(dlCtx, coverURL, subjectID)
	}
	if knownPublic {
		fetchScope := scope
		fetchScope.AllowNSFW, fetchScope.ShowNSFW = false, false
		dlCtx = database.WithUserScope(dlCtx, fetchScope)
	}
	return s.bgmFetcher(dlCtx, coverURL, subjectID)
}

func (s *Service) fetchBangumiCover(ctx context.Context, subjectID int64, coverURL, diskFull string, nsfwSeries, knownPublic bool) (Data, error) {
	scope, _ := database.UserScopeFromContext(ctx)
	publicOnly := knownPublic || !scope.EffectiveShowNSFW()
	if raw := s.readBangumiCover(diskFull, publicOnly); len(raw) > 0 {
		return Data{Bytes: raw, MediaType: "image/jpeg"}, nil
	}
	if nsfwSeries && s.bangumiNSFWCoolingDown(scope.UserID) {
		return Data{}, errBangumiCoverUnavailable
	}
	if s.bgmFetcher == nil && (!knownPublic || s.publicBgmFetcher == nil) {
		return Data{}, errors.New("Bangumi cover fetcher is not configured")
	}
	flightKey := "pub:" + diskFull
	if !publicOnly {
		flightKey = fmt.Sprintf("%s:false:%s", scope.UserID, diskFull)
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

	result := s.bgmFlight.DoChan(flightKey, func() (any, error) {
		if !s.tryTrackBackground() {
			return nil, context.Canceled
		}
		defer s.finishBackground()
		s.bgmMu.RLock()
		failureUntil, epoch, userEpoch, clearEpoch := s.bgmFailures[flightKey], s.bgmEpoch, s.bgmUserEpoch[scope.UserID], s.bgmClearEpoch
		s.bgmMu.RUnlock()
		if raw := s.readBangumiCover(diskFull, publicOnly); len(raw) > 0 {
			return raw, nil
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
		if raw := s.readBangumiCover(diskFull, publicOnly); len(raw) > 0 {
			return raw, nil
		}
		if nsfwSeries && s.bangumiNSFWCoolingDown(scope.UserID) {
			return nil, errBangumiCoverUnavailable
		}
		fetched, err := s.fetchBangumiCoverRaw(dlCtx, scope, coverURL, subjectID, knownPublic)
		if err != nil {
			if nsfwSeries {
				s.recordBangumiNSFWResult(scope.UserID, epoch, userEpoch, err)
			}
			if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				ttl := bgmTransientFailureTTL
				if isPermanentBangumiCoverError(err) {
					ttl = bgmFailureTTL
				}
				s.cacheBangumiCoverFailure(flightKey, scope.UserID, publicOnly, epoch, userEpoch, ttl)
			}
			return nil, err
		}
		compressed, _, _, err := compressWithMaxEdge(fetched, 420)
		if nsfwSeries {
			s.recordBangumiNSFWResult(scope.UserID, epoch, userEpoch, err)
		}
		if err != nil {
			s.cacheBangumiCoverFailure(flightKey, scope.UserID, publicOnly, epoch, userEpoch, bgmFailureTTL)
			return nil, err
		}
		// Write temp files outside s.bgmMu so concurrent hot cover reads are never blocked by disk I/O.
		dir := filepath.Dir(diskFull)
		tmpCover, err := writeTempCacheFile(dir, ".bgm-*", compressed)
		if err != nil {
			return nil, err
		}
		defer os.Remove(tmpCover)
		var tmpPub string
		if publicOnly {
			tmpPub, err = writeTempCacheFile(dir, ".bgm-pub-*", nil)
			if err != nil {
				return nil, err
			}
			defer os.Remove(tmpPub)
		}

		s.bgmMu.Lock()
		defer s.bgmMu.Unlock()
		if s.bgmClearEpoch != clearEpoch {
			return compressed, nil
		}
		if raw := s.readBangumiCoverLocked(diskFull, publicOnly); len(raw) > 0 {
			return raw, nil
		}
		if !publicOnly {
			if err := os.Remove(diskFull + ".public"); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
		}
		if err := os.Rename(tmpCover, diskFull); err != nil {
			return nil, err
		}
		if s.bgmStatsLoaded && filepath.Ext(diskFull) == ".jpg" {
			s.recordBangumiCoverLocked(filepath.Base(diskFull), int64(len(compressed)))
		}
		if publicOnly {
			if err := os.Rename(tmpPub, diskFull+".public"); err != nil {
				return nil, err
			}
		}
		delete(s.bgmFailures, flightKey)
		return compressed, nil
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
			return Data{Bytes: fetched.Val.([]byte), MediaType: "image/jpeg"}, nil
		}
	}
}

func (s *Service) bangumiNSFWCoolingDown(userID string) bool {
	s.bgmMu.RLock()
	defer s.bgmMu.RUnlock()
	return time.Now().Before(s.bgmNSFWFailures[userID].until)
}

func (s *Service) recordBangumiNSFWResult(userID string, epoch, userEpoch uint64, err error) {
	s.bgmMu.Lock()
	defer s.bgmMu.Unlock()
	if epoch != s.bgmEpoch || userEpoch != s.bgmUserEpoch[userID] {
		return
	}
	var unavailable interface{ CoverUnavailable() bool }
	failure := s.bgmNSFWFailures[userID]
	now := time.Now()
	if errors.As(err, &unavailable) && unavailable.CoverUnavailable() {
		if now.Before(failure.until) {
			return
		}
		if !failure.until.IsZero() {
			failure = bgmNSFWFailure{}
		}
		failure.consecutive++
		if failure.consecutive >= 2 {
			failure.until = now.Add(bgmNSFWCooldown)
		}
		s.bgmNSFWFailures[userID] = failure
	} else if err == nil || !now.Before(failure.until) {
		delete(s.bgmNSFWFailures, userID)
	}
}

func (s *Service) readBangumiCover(path string, publicOnly bool) []byte {
	s.bgmMu.RLock()
	defer s.bgmMu.RUnlock()
	return s.readBangumiCoverLocked(path, publicOnly)
}

func (s *Service) readBangumiCoverLocked(path string, publicOnly bool) []byte {
	if raw, exists := readBangumiCoverFileStatus(path, publicOnly); exists {
		return raw
	}
	if s.legacyBgmDir != "" && filepath.Clean(s.legacyBgmDir) != filepath.Clean(s.bgmDir) &&
		filepath.Clean(filepath.Dir(path)) == filepath.Clean(s.bgmDir) {
		base := filepath.Base(path)
		if canonicalBangumiCoverPattern.MatchString(base) {
			return readBangumiCoverFile(filepath.Join(s.legacyBgmDir, base), publicOnly)
		}
	}
	return nil
}

func readBangumiCoverFileStatus(path string, publicOnly bool) ([]byte, bool) {
	if publicOnly {
		if _, err := os.Stat(path + ".public"); err != nil {
			_, existErr := os.Stat(path)
			return nil, existErr == nil
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	return raw, true
}

func readBangumiCoverFile(path string, publicOnly bool) []byte {
	if publicOnly {
		if _, err := os.Stat(path + ".public"); err != nil {
			return nil
		}
	}
	raw, _ := os.ReadFile(path)
	return raw
}

func isPermanentBangumiCoverError(err error) bool {
	var unavailable interface{ CoverUnavailable() bool }
	return errors.As(err, &unavailable) && unavailable.CoverUnavailable()
}

func (s *Service) cacheBangumiCoverFailure(key, userID string, publicOnly bool, epoch, userEpoch uint64, ttl time.Duration) {
	s.bgmMu.Lock()
	defer s.bgmMu.Unlock()
	if epoch != s.bgmEpoch || (!publicOnly && userEpoch != s.bgmUserEpoch[userID]) {
		return
	}
	now := time.Now()
	if len(s.bgmFailures) >= maxBgmFailures {
		for existing, until := range s.bgmFailures {
			if !now.Before(until) {
				delete(s.bgmFailures, existing)
			}
		}
		if len(s.bgmFailures) >= maxBgmFailures {
			for existing := range s.bgmFailures {
				delete(s.bgmFailures, existing)
				break
			}
		}
	}
	s.bgmFailures[key] = now.Add(ttl)
}

func (s *Service) InvalidateBangumiCoverFailures() {
	s.bgmMu.Lock()
	s.invalidateBangumiCoverFailuresLocked()
	s.bgmMu.Unlock()
	s.invalidateFallbackCoverCache()
}

func (s *Service) InvalidateUserBangumiCoverFailures(userID string) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		s.InvalidateBangumiCoverFailures()
		return
	}
	prefix := userID + ":"
	s.bgmMu.Lock()
	for key := range s.bgmFailures {
		if strings.HasPrefix(key, prefix) {
			delete(s.bgmFailures, key)
		}
	}
	delete(s.bgmNSFWFailures, userID)
	s.bgmUserEpoch[userID]++
	s.bgmMu.Unlock()
}

func (s *Service) invalidateBangumiCoverFailuresLocked() {
	clear(s.bgmFailures)
	clear(s.bgmNSFWFailures)
	s.bgmEpoch++
}

func (s *Service) invalidateFallbackCoverCache() {
	s.externalMu.RLock()
	invalidate := s.invalidateNSFWFallback
	s.externalMu.RUnlock()
	if invalidate != nil {
		invalidate()
	}
}

func (s *Service) importedCover(ctx context.Context, ref string) Data {
	// The reference includes the original content hash and format.
	path, ok := importedcover.ThumbnailPath(s.importedCoversDir, ref)
	if !ok {
		return Data{}
	}
	if cached, err := os.ReadFile(path); err == nil && len(cached) > 0 {
		return Data{Bytes: cached, MediaType: detectImageMediaType(cached)}
	}
	coverWarmProbeFromContext(ctx).markLocalDisk()
	for ctx.Err() == nil {
		result := s.importedFlight.DoChan(ref, func() (any, error) {
			if !s.tryTrackBackground() {
				return Data{}, context.Canceled
			}
			defer s.finishBackground()
			return s.generateImportedCover(ctx, ref, path)
		})
		select {
		case <-ctx.Done():
			return Data{}
		case value := <-result:
			if value.Err == nil {
				return value.Val.(Data)
			}
			// The request that started this flight may have canceled while queued.
		}
	}
	return Data{}
}

func (s *Service) generateImportedCover(ctx context.Context, ref, path string) (Data, error) {
	if cached, err := os.ReadFile(path); err == nil && len(cached) > 0 {
		return Data{Bytes: cached, MediaType: detectImageMediaType(cached)}, nil
	}
	select {
	case <-ctx.Done():
		return Data{}, ctx.Err()
	case s.importedSem <- struct{}{}:
		defer func() { <-s.importedSem }()
	}
	if err := ctx.Err(); err != nil {
		return Data{}, err
	}
	raw, mediaType, err := importedcover.Read(s.importedCoversDir, ref)
	original := Data{Bytes: raw, MediaType: mediaType}
	if err != nil {
		return original, nil
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return original, nil
	}
	jpg, width, height, err := compressWithMaxEdge(raw, 420)
	if err != nil {
		return original, nil
	}
	chosen := Data{Bytes: jpg, MediaType: "image/jpeg", Width: width, Height: height}
	if len(jpg) >= len(raw) && mediaType != "image/png" && config.Width <= 420 && config.Height <= 420 {
		chosen = Data{Bytes: raw, MediaType: mediaType, Width: config.Width, Height: config.Height}
	}
	if len(chosen.Bytes) > 0 {
		if writeAtomic(path, chosen.Bytes) == nil {
			originalPath, _ := importedcover.Path(s.importedCoversDir, ref)
			if _, err := os.Stat(originalPath); os.IsNotExist(err) {
				_ = os.Remove(path)
			}
		}
	}
	return chosen, nil
}

func (s *Service) coverRatingAllowed(ctx context.Context, nsfw, known bool) bool {
	return s.store.ShowNSFW(ctx) || (known && !nsfw)
}

func (s *Service) getOneShotBookCustomCover(ctx context.Context, series database.Series, onlyExplicit bool) Data {
	if !series.EffectiveOneShot() || series.BooksCount != 1 {
		return Data{}
	}
	first, err := s.store.FirstBookInSeries(ctx, series.ID)
	if err != nil {
		return Data{}
	}
	if _, scoped := database.UserScopeFromContext(ctx); !scoped {
		ctx = database.WithUserScope(ctx, database.UserScope{
			UserID: database.PrimaryAdminUserID, IsAdmin: true, AllowNSFW: true, ShowNSFW: s.store.ShowNSFW(ctx),
		})
	}
	candidates, err := s.bookCoverCandidates(ctx, first)
	if err != nil {
		return Data{}
	}
	s.externalMu.RLock()
	external := s.bookExternalFetcher
	s.externalMu.RUnlock()
	resolver := bookCoverResolver{Service: s, external: external}
	for _, item := range candidates {
		if !item.allowed {
			continue
		}
		if item.meta.CustomCoverPath == "" && item.meta.CustomCoverURL == "" {
			continue
		}
		if onlyExplicit && item.meta.CoverSource != "custom" {
			continue
		}
		if hit := resolver.fetchBookUserCover(ctx, item.book, item.meta, "custom"); len(hit.Bytes) > 0 {
			return hit.Data
		}
	}
	return Data{}
}

func (s *Service) unionSeriesCoverCandidates(ctx context.Context, unionSeriesID string) []database.SeriesCoverCandidate {
	scope, scoped := database.UserScopeFromContext(ctx)
	showNSFW := s.store.ShowNSFW(ctx)
	rows, err := s.store.DB().QueryContext(ctx, `
SELECT uss.source_series_id,uss.source_library_id,l.enabled,coalesce(sm.is_nsfw,0)
FROM union_series_sources uss
JOIN libraries l ON l.id=uss.source_library_id
LEFT JOIN series_metadata sm ON sm.series_id=uss.source_series_id
WHERE uss.union_series_id=?
ORDER BY uss.priority ASC`, unionSeriesID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	type memberRef struct {
		seriesID string
	}
	var members []memberRef
	for rows.Next() {
		var srcSeriesID, srcLibID string
		var enabled, memberNSFW bool
		if err := rows.Scan(&srcSeriesID, &srcLibID, &enabled, &memberNSFW); err != nil {
			return nil
		}
		if !enabled || (memberNSFW && !showNSFW) || (scoped && !scope.AllowsLibrary(srcLibID)) {
			continue
		}
		members = append(members, memberRef{seriesID: srcSeriesID})
	}
	if err := rows.Close(); err != nil || rows.Err() != nil || len(members) == 0 {
		return nil
	}
	var out []database.SeriesCoverCandidate
	for _, member := range members {
		list, err := s.store.ListSeriesCoverCandidates(ctx, member.seriesID)
		if err != nil {
			continue
		}
		out = append(out, list...)
	}
	return out
}

func isExplicitLocalCoverMode(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case database.CoverSourceBook, "archive", "first_book", "page1":
		return true
	default:
		return false
	}
}

func (s *Service) getPreferredCover(ctx context.Context, series database.Series) (Data, bool, bool, error) {
	seriesID := series.ID
	var bgmID sql.NullInt64
	var mode, sourceID, entryID, coverURL string
	var nsfw, nsfwLock bool
	err := s.store.DB().QueryRowContext(ctx, `
SELECT bgm_subject_id,cover_source,ext_source_id,ext_entry_id,ext_cover_url,is_nsfw,nsfw_lock
FROM series_metadata WHERE series_id=?`, seriesID).Scan(&bgmID, &mode, &sourceID, &entryID, &coverURL, &nsfw, &nsfwLock)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Data{}, false, false, nil
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	if _, scoped := database.UserScopeFromContext(ctx); !scoped {
		ctx = database.WithUserScope(ctx, database.UserScope{UserID: database.PrimaryAdminUserID, IsAdmin: true, AllowNSFW: true, ShowNSFW: s.store.ShowNSFW(ctx)})
	}
	candidates, err := s.store.ListSeriesCoverCandidates(ctx, seriesID)
	if err != nil {
		return Data{}, false, false, nil
	}
	memberCandidatesLoaded := false
	var memberCandidates []database.SeriesCoverCandidate
	loadMemberCandidates := func() []database.SeriesCoverCandidate {
		if !memberCandidatesLoaded {
			memberCandidatesLoaded = true
			memberCandidates = s.unionSeriesCoverCandidates(ctx, seriesID)
		}
		return memberCandidates
	}

	s.externalMu.RLock()
	fetch := s.externalFetcher
	fallback := s.nsfwFallbackFetcher
	s.externalMu.RUnlock()

	fetchExternal := func(sourceID, entryID, ref string) Data {
		if fetch == nil || sourceID == "" || entryID == "" || ref == "" {
			return Data{}
		}
		raw, mediaType, _ := fetch(ctx, sourceID, entryID, ref)
		return Data{Bytes: raw, MediaType: mediaType}
	}
	fetchBangumi := func(subjectID int64, isNSFW, knownPublic bool) Data {
		data, _ := s.getOrFetchBangumiCoverWithPublic(ctx, subjectID, "", isNSFW && s.store.ShowNSFW(ctx), knownPublic)
		return data
	}
	fetchCandidate := func(c database.SeriesCoverCandidate) Data {
		if !s.coverRatingAllowed(ctx, c.IsNSFW, c.NSFWKnown) {
			return Data{}
		}
		switch c.CoverKind {
		case database.CoverKindImportedFile:
			return s.importedCover(ctx, c.CoverRef)
		case database.CoverKindBangumi:
			id, _ := strconv.ParseInt(c.EntryID, 10, 64)
			return fetchBangumi(id, c.IsNSFW, c.NSFWKnown && !c.IsNSFW)
		case database.CoverKindHTTPURL:
			return fetchExternal(c.SourceID, c.EntryID, c.CoverRef)
		}
		return Data{}
	}
	for _, candidate := range candidates {
		if candidate.SourceID == database.CoverCandidateSourceManual {
			if data := fetchCandidate(candidate); len(data.Bytes) > 0 {
				return data, false, false, nil
			}
		}
	}
	if len(candidates) == 0 {
		for _, candidate := range loadMemberCandidates() {
			if candidate.SourceID == database.CoverCandidateSourceManual {
				if data := fetchCandidate(candidate); len(data.Bytes) > 0 {
					return data, false, false, nil
				}
			}
		}
	}
	oneShotCustomChecked := false
	if series.EffectiveOneShot() && series.BooksCount == 1 {
		preferBookCustom := mode == "" || mode == database.CoverSourceAuto || isExplicitLocalCoverMode(mode)
		if custom := s.getOneShotBookCustomCover(ctx, series, !preferBookCustom); len(custom.Bytes) > 0 {
			return custom, true, false, nil
		}
		oneShotCustomChecked = preferBookCustom
	}
	if isExplicitLocalCoverMode(mode) {
		return Data{}, oneShotCustomChecked, false, nil
	}
	localChecked := false
	if mode == "" || mode == database.CoverSourceAuto {
		if policy, pErr := s.store.EffectiveLibraryCoverPolicy(ctx, series.LibraryID); pErr == nil && policy == database.CoverPolicyLocalFirst {
			localChecked = true
			localData, ok, lErr := s.getBookCover(ctx, seriesID)
			if lErr != nil {
				return Data{}, oneShotCustomChecked, true, lErr
			}
			if ok && len(localData.Bytes) > 0 {
				return localData, oneShotCustomChecked, true, nil
			}
		}
	}
	preferred := func(c database.SeriesCoverCandidate) bool {
		switch mode {
		case database.CoverSourceBangumi:
			return c.CoverKind == database.CoverKindBangumi
		case "external", "ext":
			return c.CoverKind != database.CoverKindBangumi
		default:
			return true
		}
	}
	hasOwnImported := slices.ContainsFunc(candidates, func(c database.SeriesCoverCandidate) bool {
		return c.CoverKind == database.CoverKindImportedFile
	})
	for _, candidate := range candidates {
		if candidate.SourceID != database.CoverCandidateSourceManual && preferred(candidate) {
			if !hasOwnImported && mode != database.CoverSourceBangumi && candidate.RankOrder > 0 {
				for _, mc := range loadMemberCandidates() {
					if mc.RankOrder < candidate.RankOrder && preferred(mc) {
						if data := fetchCandidate(mc); len(data.Bytes) > 0 {
							return data, oneShotCustomChecked, localChecked, nil
						}
					}
				}
			}
			if data := fetchCandidate(candidate); len(data.Bytes) > 0 {
				return data, oneShotCustomChecked, localChecked, nil
			}
		}
	}
	// An explicit legacy Bangumi choice still applies when a series gains its first external candidate.
	if mode == database.CoverSourceBangumi && bgmID.Int64 > 0 &&
		!slices.ContainsFunc(candidates, func(c database.SeriesCoverCandidate) bool { return c.CoverKind == database.CoverKindBangumi }) {
		if data := fetchBangumi(bgmID.Int64, nsfw, !nsfw && !nsfwLock); len(data.Bytes) > 0 {
			return data, oneShotCustomChecked, localChecked, nil
		}
	}
	for _, candidate := range candidates {
		if candidate.SourceID != database.CoverCandidateSourceManual && !preferred(candidate) {
			if data := fetchCandidate(candidate); len(data.Bytes) > 0 {
				return data, oneShotCustomChecked, localChecked, nil
			}
		}
	}
	if len(candidates) == 0 {
		for _, candidate := range loadMemberCandidates() {
			if candidate.SourceID != database.CoverCandidateSourceManual && preferred(candidate) {
				if data := fetchCandidate(candidate); len(data.Bytes) > 0 {
					return data, oneShotCustomChecked, localChecked, nil
				}
			}
		}
		if mode != database.CoverSourceBangumi {
			if data := fetchExternal(sourceID, entryID, coverURL); len(data.Bytes) > 0 {
				return data, oneShotCustomChecked, localChecked, nil
			}
			if bgmID.Int64 > 0 {
				if data := fetchBangumi(bgmID.Int64, nsfw, !nsfw && !nsfwLock); len(data.Bytes) > 0 {
					return data, oneShotCustomChecked, localChecked, nil
				}
			}
		} else if coverURL != "" {
			if data := fetchExternal(sourceID, entryID, coverURL); len(data.Bytes) > 0 {
				return data, oneShotCustomChecked, localChecked, nil
			}
		}
		for _, candidate := range loadMemberCandidates() {
			if candidate.SourceID != database.CoverCandidateSourceManual && !preferred(candidate) {
				if data := fetchCandidate(candidate); len(data.Bytes) > 0 {
					return data, oneShotCustomChecked, localChecked, nil
				}
			}
		}
	} else {
		for _, candidate := range loadMemberCandidates() {
			if preferred(candidate) {
				if data := fetchCandidate(candidate); len(data.Bytes) > 0 {
					return data, oneShotCustomChecked, localChecked, nil
				}
			}
		}
		for _, candidate := range loadMemberCandidates() {
			if !preferred(candidate) {
				if data := fetchCandidate(candidate); len(data.Bytes) > 0 {
					return data, oneShotCustomChecked, localChecked, nil
				}
			}
		}
	}
	if nsfw && bgmID.Int64 > 0 && s.store.ShowNSFW(ctx) && fallback != nil {
		raw, mediaType, err := fallback(ctx, seriesID)
		if err == nil {
			if _, _, err := image.DecodeConfig(bytes.NewReader(raw)); err == nil {
				return Data{Bytes: raw, MediaType: mediaType}, oneShotCustomChecked, localChecked, nil
			}
		}
	}
	return Data{}, oneShotCustomChecked, localChecked, nil
}

func (s *Service) recordBangumiCoverLocked(name string, size int64) {
	if !s.bgmStatsLoaded || filepath.Ext(name) != ".jpg" {
		return
	}
	if s.bgmStatsSizes == nil {
		s.bgmStatsSizes = make(map[string]int64)
	}
	if size < 0 {
		size = 0
	}
	if prev, exists := s.bgmStatsSizes[name]; exists {
		s.bgmStatsTotalBytes -= prev
	}
	s.bgmStatsSizes[name] = size
	s.bgmStatsTotalBytes += size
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
	dirs := []string{s.bgmDir}
	if s.legacyBgmDir != "" && filepath.Clean(s.legacyBgmDir) != filepath.Clean(s.bgmDir) {
		dirs = append(dirs, s.legacyBgmDir)
	}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return Stats{}, err
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || filepath.Ext(name) != ".jpg" || (dir != s.bgmDir && !isBangumiCoverFile(name)) {
				continue
			}
			if _, dup := sizes[name]; dup {
				continue
			}
			if info, err := entry.Info(); err == nil {
				sz := info.Size()
				if sz < 0 {
					sz = 0
				}
				sizes[name] = sz
				totalBytes += sz
			}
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

// StatsCleanupRevision changes when a cleanup may have removed cached covers.
func (s *Service) StatsCleanupRevision() uint64 {
	return s.statsCleanup.Load()
}

func (s *Service) clearBookMatchCache() {
	if s == nil {
		return
	}
	s.bookMatchMu.Lock()
	clear(s.bookMatchCache)
	s.bookMatchMu.Unlock()
}

func (s *Service) ClearBangumiCovers(ctx context.Context) error {
	defer s.statsCleanup.Add(1)
	defer s.invalidateFallbackCoverCache()
	s.clearBookMatchCache()
	if err := s.clearBangumiCoverFiles(); err != nil {
		return err
	}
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

func (s *Service) HasValid(ctx context.Context, seriesID string) (bool, error) {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()

	if ok, err := s.hasValidOwnLocked(ctx, seriesID, false); err != nil || ok {
		return ok, err
	}
	if fallbackIDs, err := s.store.UnionSeriesCoverFallback(ctx, seriesID); err == nil {
		for _, srcSeriesID := range fallbackIDs {
			if ok, fErr := s.hasValidOwnLocked(ctx, srcSeriesID, true); fErr == nil && ok {
				return true, nil
			}
		}
	}
	return false, nil
}

func (s *Service) hasValidOwnLocked(ctx context.Context, seriesID string, includeHidden bool) (bool, error) {
	var (
		first database.Book
		err   error
	)
	if includeHidden {
		first, err = s.store.FirstBookInSeriesAny(ctx, seriesID)
	} else {
		first, err = s.store.FirstBookInSeries(ctx, seriesID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	item, ok, err := s.metadata(ctx, seriesID)
	if err != nil || !ok {
		return false, err
	}
	if item.SourceBookID != first.ID || item.SourceVersion != archive.BookVersion(first) {
		s.delete(ctx, seriesID, item)
		return false, nil
	}
	if _, err := os.Stat(s.path(item.Path)); errors.Is(err, fs.ErrNotExist) {
		s.delete(ctx, seriesID, item)
		return false, nil
	} else if err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) Stats(ctx context.Context) (Stats, error) {
	var stats Stats
	err := s.store.DB().QueryRowContext(ctx,
		`SELECT thumb_count,thumb_bytes FROM global_stats_rollup WHERE id=1`).
		Scan(&stats.Files, &stats.Bytes)
	return stats, err
}

func (s *Service) SeriesStats(
	ctx context.Context,
	seriesID string,
) (SeriesStats, bool, error) {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()

	first, err := s.store.FirstBookInSeries(ctx, seriesID)
	if errors.Is(err, sql.ErrNoRows) {
		return SeriesStats{}, false, nil
	}
	if err != nil {
		return SeriesStats{}, false, err
	}
	item, ok, err := s.metadata(ctx, seriesID)
	if err != nil || !ok {
		return SeriesStats{}, false, err
	}
	if item.SourceBookID != first.ID || item.SourceVersion != archive.BookVersion(first) {
		s.delete(ctx, seriesID, item)
		return SeriesStats{}, false, nil
	}
	if _, err := os.Stat(s.path(item.Path)); errors.Is(err, fs.ErrNotExist) {
		s.delete(ctx, seriesID, item)
		return SeriesStats{}, false, nil
	} else if err != nil {
		return SeriesStats{}, false, err
	}
	return SeriesStats{
		SourceBookID:       item.SourceBookID,
		SourceVersion:      item.SourceVersion,
		MediaType:          item.MediaType,
		Width:              item.Width,
		Height:             item.Height,
		Size:               item.Size,
		GenerationDuration: item.GenerationDuration,
		UpdatedAt:          item.UpdatedAt,
	}, true, nil
}

func (s *Service) Clear(ctx context.Context) error {
	defer s.statsCleanup.Add(1)
	s.clearBookMatchCache()
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	s.bookThumbnailMu.Lock()
	defer s.bookThumbnailMu.Unlock()
	if err := os.RemoveAll(s.root); err != nil {
		return err
	}
	if err := os.MkdirAll(s.root, 0o700); err != nil {
		return err
	}
	if s.bookThumbnailDir != "" {
		if err := os.RemoveAll(s.bookThumbnailDir); err != nil {
			return err
		}
		if err := os.MkdirAll(s.bookThumbnailDir, 0o700); err != nil {
			return err
		}
	}
	if err := s.clearRemoteCoverFiles(); err != nil {
		return err
	}
	err := s.store.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM series_thumbnails`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM book_thumbnails`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE global_stats_rollup SET thumb_count=0,thumb_bytes=0 WHERE id=1`)
		return err
	})
	if err == nil {
		s.store.InvalidateGlobalPerformance()
	}
	return err
}

type metadata struct {
	SourceBookID       string
	SourceVersion      string
	Path               string
	MediaType          string
	Width              int
	Height             int
	Size               int
	GenerationDuration time.Duration
	UpdatedAt          time.Time
}

func (s *Service) metadata(ctx context.Context, seriesID string) (metadata, bool, error) {
	var item metadata
	var durationNS int64
	var updated string
	err := s.store.DB().QueryRowContext(ctx, `
SELECT source_book_id,source_version,path,media_type,width,height,size,generation_duration_ns,updated_at
FROM series_thumbnails WHERE series_id=?`, seriesID).Scan(
		&item.SourceBookID, &item.SourceVersion, &item.Path,
		&item.MediaType, &item.Width, &item.Height, &item.Size, &durationNS, &updated,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return metadata{}, false, nil
	}
	item.GenerationDuration = time.Duration(durationNS)
	item.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
	return item, err == nil, err
}

func (s *Service) delete(ctx context.Context, seriesID string, item metadata) {
	_ = os.Remove(s.path(item.Path))
	if _, err := s.store.DB().ExecContext(ctx,
		`DELETE FROM series_thumbnails WHERE series_id=?`, seriesID); err == nil {
		s.store.InvalidateGlobalPerformance()
		s.statsCleanup.Add(1)
	}
}

func (s *Service) path(name string) string {
	return filepath.Join(s.root, filepath.Base(name))
}

func (s *Service) tryTrackBackground() bool {
	if s == nil {
		return true
	}
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	if s.inflightClosed {
		return false
	}
	if len(s.inflight) == 0 && s.inflightCount == 0 {
		s.inflightDone = make(chan struct{})
	}
	s.inflightCount++
	s.inflightWG.Add(1)
	return true
}

func (s *Service) finishBackground() {
	if s == nil {
		return
	}
	s.inflightMu.Lock()
	s.inflightCount--
	if len(s.inflight) == 0 && s.inflightCount == 0 && s.inflightDone != nil {
		close(s.inflightDone)
		s.inflightDone = nil
	}
	s.inflightMu.Unlock()
	s.inflightWG.Done()
}

func (s *Service) claim(seriesID string) bool {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	if s.inflightClosed {
		return false
	}
	if s.inflight == nil {
		s.inflight = make(map[string]struct{})
	}
	if _, exists := s.inflight[seriesID]; exists {
		return false
	}
	if len(s.inflight) == 0 && s.inflightCount == 0 {
		s.inflightDone = make(chan struct{})
	}
	s.inflight[seriesID] = struct{}{}
	s.inflightWG.Add(1)
	return true
}

func (s *Service) release(seriesID string) {
	s.inflightMu.Lock()
	delete(s.inflight, seriesID)
	if len(s.inflight) == 0 && s.inflightCount == 0 && s.inflightDone != nil {
		close(s.inflightDone)
		s.inflightDone = nil
	}
	s.inflightMu.Unlock()
}

func (s *Service) runStartupOrphanCleanup(ctx context.Context, delay time.Duration) {
	defer close(s.cleanupDone)
	if delay > 0 {
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
	if ctx.Err() != nil {
		return
	}
	if err := s.cleanupOrphans(ctx); err != nil &&
		!errors.Is(err, context.Canceled) &&
		!errors.Is(err, context.DeadlineExceeded) &&
		!strings.Contains(err.Error(), "database is closed") &&
		s.logger != nil {
		s.logger.Warn("clean orphan series thumbnails", "error", err)
	}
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
	entries, err := os.ReadDir(s.root)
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
		s.removeOrphanIfUnreferenced(ctx, name, filepath.Join(s.root, name), cutoff)
	}
	return s.cleanupBookThumbnailOrphans(ctx, cutoff)
}

func (s *Service) cleanupBookThumbnailOrphans(ctx context.Context, cutoff time.Time) error {
	if s.bookThumbnailDir == "" {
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
	entries, err := os.ReadDir(s.bookThumbnailDir)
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
		s.removeBookOrphanIfUnreferenced(ctx, name, filepath.Join(s.bookThumbnailDir, name), cutoff)
	}
	return nil
}

func (s *Service) removeBookOrphanIfUnreferenced(ctx context.Context, name, fullPath string, cutoff time.Time) {
	s.bookThumbnailMu.RLock()
	defer s.bookThumbnailMu.RUnlock()
	if ctx.Err() != nil {
		return
	}
	info, err := os.Stat(fullPath)
	if err != nil || info.IsDir() || !info.ModTime().Before(cutoff) {
		return
	}
	var exists bool
	if err := s.store.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM book_thumbnails WHERE path=?)`, name).Scan(&exists); err != nil || exists {
		return
	}
	_ = os.Remove(fullPath)
}

func (s *Service) removeOrphanIfUnreferenced(ctx context.Context, name, fullPath string, cutoff time.Time) {
	s.operationMu.RLock()
	defer s.operationMu.RUnlock()
	if ctx.Err() != nil {
		return
	}
	info, err := os.Stat(fullPath)
	if err != nil || info.IsDir() || !info.ModTime().Before(cutoff) {
		return
	}
	var exists bool
	if err := s.store.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM series_thumbnails WHERE path=?)`, name).Scan(&exists); err != nil || exists {
		return
	}
	_ = os.Remove(fullPath)
}

func fileName(seriesID string) string {
	sum := sha256.Sum256([]byte(seriesID))
	return hex.EncodeToString(sum[:]) + ".jpg"
}

func writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".thumbnail-*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(tempName, path)
}

func compress(data []byte) ([]byte, int, int, error) {
	return compressWithMaxEdge(data, defaultMaxEdge)
}

func compressWithMaxEdge(data []byte, maxEdge int) ([]byte, int, int, error) {
	if maxEdge <= 0 {
		maxEdge = defaultMaxEdge
	}
	config, _, err := einkimg.CheckImageSafe(data)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("%w: validate cover image: %w", ErrInvalidCoverImage, err)
	}
	source, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, 0, 0, fmt.Errorf("%w: decode cover image: %w", ErrInvalidCoverImage, err)
	}
	width, height := scaledSize(config.Width, config.Height, maxEdge)
	target := image.NewRGBA(image.Rect(0, 0, width, height))
	stddraw.Draw(target, target.Bounds(), &image.Uniform{C: color.White}, image.Point{}, stddraw.Src)
	xdraw.CatmullRom.Scale(target, target.Bounds(), source, source.Bounds(), stddraw.Over, nil)

	var output bytes.Buffer
	if err := jpeg.Encode(&output, target, &jpeg.Options{Quality: jpegQuality}); err != nil {
		return nil, 0, 0, err
	}
	return output.Bytes(), width, height, nil
}

func scaledSize(width, height, maxEdge int) (int, int) {
	if width <= maxEdge && height <= maxEdge {
		return width, height
	}
	if width >= height {
		return maxEdge, max(1, height*maxEdge/width)
	}
	return max(1, width*maxEdge/height), maxEdge
}
