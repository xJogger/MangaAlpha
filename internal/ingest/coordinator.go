package ingest

// INVARIANT(§2.6, §2.8, §2.9)

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/localfs"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

const (
	ActionRefresh = "refresh"
	ActionDelete  = "delete"

	StatusQueued      = "queued"
	StatusRunning     = "running"
	StatusRetrying    = "retrying"
	StatusWaitingScan = "waiting_scan"
	StatusSuccess     = "success"
	StatusPartial     = "partial"
	StatusFailed      = "failed"
	StatusCanceled    = "canceled"

	DefaultDelaySec             = 3
	MinDelaySec                 = 0
	MaxDelaySec                 = 300
	MaxPathsPerReq              = 100
	DefaultMaxQueue             = 2000
	MaxRecursiveDepth           = 3
	MaxRecursiveDirs            = 50
	DefaultRoot115TTL           = 5 * time.Minute
	MaxJobCacheSize             = 500
	LocalIOSlotCap              = 4
	DefaultLocalIOTimeout       = 15 * time.Second
	DefaultActiveWriteDelay     = 5 * time.Second
	DefaultMaxActiveWriteWait   = 30 * time.Minute
	DefaultFallbackScanCooldown = 5 * time.Minute
)

var (
	ErrInvalidRequest                   = errors.New("invalid ingest request")
	ErrInvalidPath                      = errors.New("invalid path: control characters and '..' traversal are not allowed")
	ErrTooManyPaths                     = errors.New("too many paths in a single request (maximum 100)")
	ErrPathOutsideLibrary               = errors.New("target path is outside the library root")
	ErrLibraryNotFound                  = errors.New("library not found")
	ErrNoMatchingLibrary                = errors.New("no enabled physical library matches the provided path")
	ErrLibraryHidden                    = errors.New("library is hidden")
	ErrUnionNotDirectlyIngestible       = errors.New("union library cannot be ingested directly; notify a physical member library")
	ErrCryptNotDirectlyIngestible       = errors.New("incremental path ingest is not supported for encrypted (Rclone Crypt) libraries; trigger a full library scan instead")
	ErrRemoteMountNotDirectlyIngestible = errors.New("incremental path ingest is not supported for remote mount libraries; trigger a remote sync instead")
	ErrQueueFull                        = errors.New("ingest queue is full")
	ErrEmptyMountpoint                  = errors.New("library root appears empty while books exist in database; refusing to wipe catalog")
	ErrNotFound                         = errors.New("ingest job not found")
)

var defaultRetryDelays = []time.Duration{
	5 * time.Second,
	15 * time.Second,
	30 * time.Second,
	60 * time.Second,
}

// SeriesScraper is implemented by the metadata scraper (wired in app.go by Wave 2).
type SeriesScraper interface {
	ScrapeSeriesIDsOffline(ctx context.Context, seriesIDs []string)
}

type OneOneFiveClient interface {
	FolderInfoWithPaths(ctx context.Context, cid string) (oneonefive.FolderDetail, error)
	FolderInfoByPath(ctx context.Context, absPath string) (oneonefive.FolderDetail, error)
	ListDirectory(ctx context.Context, cid string) ([]oneonefive.File, error)
}

type WebDAVClient interface {
	ListDirectory(ctx context.Context, account database.WebDAVAccountSecret, targetRemoteDir, libraryRootPath string) ([]webdav.Entry, error)
}

type FullScanner interface {
	ActiveOrQueuedRunID(libraryID string) string
	AddCompletionListener(fn func(libraryID, runID, trigger, status string))
}

// FullScanStarter is an optional extension interface satisfied by *scanner.Manager.
// When a recursive ingest refresh hits MaxRecursiveDirs or MaxRecursiveDepth,
// Coordinator escalates to an incremental full library scan via StartLibrary.
type FullScanStarter interface {
	StartLibrary(ctx context.Context, libraryID, trigger string) (database.ScanRun, error)
}

type Options struct {
	MaxQueueSize         int
	MinAggregateWindow   time.Duration
	MaxAggregateWindow   time.Duration
	RetryDelays          []time.Duration
	Root115CacheTTL      time.Duration
	DelayUnit            time.Duration
	LocalIOTimeout       time.Duration
	ActiveWriteDelay     time.Duration
	MaxActiveWriteWait   time.Duration
	FallbackScanCooldown time.Duration
	NowFunc              func() time.Time
}

type NotifyRequest struct {
	Source        string   `json:"source"`
	LibraryID     string   `json:"libraryId"`
	Action        string   `json:"action"`
	Paths         []string `json:"paths"`
	Path          string   `json:"path"`
	CIDs          []string `json:"cids"`
	ExpectFiles   []string `json:"expectFiles"`
	DelaySec      *int     `json:"delaySec"`
	Recursive     bool     `json:"recursive"`
	TriggerScrape *bool    `json:"triggerScrape"`
}

type NotifyReceipt struct {
	IngestID      string `json:"ingestId"`
	Status        string `json:"status"`
	LibraryID     string `json:"libraryId"`
	LibraryName   string `json:"libraryName"`
	ProviderType  string `json:"providerType"`
	Action        string `json:"action"`
	DelaySec      int    `json:"delaySec"`
	AcceptedPaths int    `json:"acceptedPaths"`
	PathsSummary  string `json:"pathsSummary"`
}

type pendingKey struct {
	libraryID string
	dirKey    string
}

type targetSpec struct {
	isCID      bool
	cid        string
	relPath    string // relative to library root (Local/WebDAV/115 relative), "." for root
	abs115Path string // normalized 115 absolute path when known
	displayRel string // sanitized library-relative display label for paths_summary
}

type localFileStat struct {
	size    int64
	modTime time.Time
}

type pendingEntry struct {
	key            pendingKey
	library        database.Library
	target         targetSpec
	action         string
	recursive      bool
	triggerScrape  bool
	watchTriggered bool
	localFileSnap  map[string]localFileStat
	expectFiles    map[string]struct{}
	retryCount     int
	firstSeen      time.Time
	runAt          time.Time
	maxDeadline    time.Time
	ingestIDs      []string
}

type ingestJobState struct {
	log         database.ExternalIngestLog
	remaining   int
	hadSuccess  bool
	hadPartial  bool
	hadFailure  bool
	hadCanceled bool
	firstError  string
	keys        map[pendingKey]struct{}
}

type cached115Root struct {
	absPath   string
	rootName  string
	fetchedAt time.Time
}

type Coordinator struct {
	store   *database.Store
	one115  OneOneFiveClient
	webdav  WebDAVClient
	scanner FullScanner
	logger  *slog.Logger

	maxQueueSize         int
	maxJobCacheSize      int
	minAggregateWindow   time.Duration
	maxAggregateWindow   time.Duration
	retryDelays          []time.Duration
	root115TTL           time.Duration
	delayUnit            time.Duration
	localIOTimeout       time.Duration
	activeWriteDelay     time.Duration
	maxActiveWriteWait   time.Duration
	fallbackScanCooldown time.Duration
	localIOSlot          chan struct{}
	nowFn                func() time.Time

	// Overridable local filesystem hooks for isolated hung-I/O unit tests.
	localCleanRootFn    func(string) (string, error)
	localEvalSymlinksFn func(string) (string, error)
	localStatFn         func(string) (interface {
		IsDir() bool
		ModTime() time.Time
	}, error)
	localListDirFn func(rootPath, relDir string) ([]localfs.Entry, error)

	ctx         context.Context
	cancel      context.CancelFunc
	notify      chan struct{}
	wg          sync.WaitGroup
	stop        sync.Once
	lifecycleMu sync.RWMutex

	scraperMu        sync.RWMutex
	scraper          SeriesScraper
	onLibraryChanged func(libraryID string)

	rootCacheMu sync.Mutex
	root115     map[string]cached115Root

	mu             sync.Mutex
	pending        map[pendingKey]*pendingEntry
	waitingScan    map[string]map[pendingKey]*pendingEntry // libraryID -> parked entries waiting for full scan
	jobs           map[string]*ingestJobState
	jobOrder       []string
	lastFallbackAt map[string]time.Time
	fallbackTimers map[string]*time.Timer
	activeLibID    string
	activeStop     context.CancelFunc
	activeEntry    *pendingEntry
}

func New(
	store *database.Store,
	client OneOneFiveClient,
	webdavMgr WebDAVClient,
	scanMgr FullScanner,
	logger *slog.Logger,
) *Coordinator {
	return NewWithOptions(store, client, webdavMgr, scanMgr, logger, Options{})
}

func NewWithOptions(
	store *database.Store,
	client OneOneFiveClient,
	webdavMgr WebDAVClient,
	scanMgr FullScanner,
	logger *slog.Logger,
	opts Options,
) *Coordinator {
	if logger == nil {
		logger = slog.Default()
	}
	if opts.MaxQueueSize <= 0 {
		opts.MaxQueueSize = DefaultMaxQueue
	}
	if opts.MinAggregateWindow <= 0 {
		opts.MinAggregateWindow = 3 * time.Second
	}
	if opts.MaxAggregateWindow <= 0 {
		opts.MaxAggregateWindow = 15 * time.Second
	}
	if opts.MaxAggregateWindow < opts.MinAggregateWindow {
		opts.MaxAggregateWindow = opts.MinAggregateWindow
	}
	retryDelays := opts.RetryDelays
	if retryDelays == nil {
		retryDelays = slices.Clone(defaultRetryDelays)
	}
	if opts.Root115CacheTTL <= 0 {
		opts.Root115CacheTTL = DefaultRoot115TTL
	}
	if opts.DelayUnit <= 0 {
		opts.DelayUnit = time.Second
	}
	if opts.LocalIOTimeout <= 0 {
		opts.LocalIOTimeout = DefaultLocalIOTimeout
	}
	if opts.ActiveWriteDelay <= 0 {
		opts.ActiveWriteDelay = DefaultActiveWriteDelay
	}
	if opts.MaxActiveWriteWait <= 0 {
		opts.MaxActiveWriteWait = DefaultMaxActiveWriteWait
	}
	if opts.FallbackScanCooldown <= 0 {
		opts.FallbackScanCooldown = DefaultFallbackScanCooldown
	}
	if opts.NowFunc == nil {
		opts.NowFunc = func() time.Time { return time.Now().UTC() }
	}

	ctx, cancel := context.WithCancel(context.Background())
	c := &Coordinator{
		store:                store,
		one115:               client,
		webdav:               webdavMgr,
		scanner:              scanMgr,
		logger:               logger,
		maxQueueSize:         opts.MaxQueueSize,
		maxJobCacheSize:      MaxJobCacheSize,
		minAggregateWindow:   opts.MinAggregateWindow,
		maxAggregateWindow:   opts.MaxAggregateWindow,
		retryDelays:          retryDelays,
		root115TTL:           opts.Root115CacheTTL,
		delayUnit:            opts.DelayUnit,
		localIOTimeout:       opts.LocalIOTimeout,
		activeWriteDelay:     opts.ActiveWriteDelay,
		maxActiveWriteWait:   opts.MaxActiveWriteWait,
		fallbackScanCooldown: opts.FallbackScanCooldown,
		localIOSlot:          make(chan struct{}, LocalIOSlotCap),
		nowFn:                opts.NowFunc,
		ctx:                  ctx,
		cancel:               cancel,
		notify:               make(chan struct{}, 1),
		root115:              make(map[string]cached115Root),
		pending:              make(map[pendingKey]*pendingEntry),
		waitingScan:          make(map[string]map[pendingKey]*pendingEntry),
		jobs:                 make(map[string]*ingestJobState),
		lastFallbackAt:       make(map[string]time.Time),
		fallbackTimers:       make(map[string]*time.Timer),
	}
	if store != nil {
		if n, err := store.CancelActiveExternalIngestLogs(context.Background(), "service restarted"); err != nil {
			logger.Warn("cancel stale external ingest logs on startup", "error", diagnostics.SanitizeText(err.Error()))
		} else if n > 0 {
			logger.Info("canceled stale external ingest logs on startup", "count", n)
		}
	}
	if scanMgr != nil {
		scanMgr.AddCompletionListener(c.onFullScanCompleted)
	}
	c.wg.Add(1)
	go c.worker()
	return c
}

func (c *Coordinator) SetScraper(scraper SeriesScraper) {
	c.scraperMu.Lock()
	c.scraper = scraper
	c.scraperMu.Unlock()
}

func (c *Coordinator) getScraper() SeriesScraper {
	c.scraperMu.RLock()
	s := c.scraper
	c.scraperMu.RUnlock()
	return s
}

// SetOnLibraryChanged registers a post-commit notification callback fired when
// scoped ingest mutates a physical library or refreshes its parent union library.
func (c *Coordinator) SetOnLibraryChanged(fn func(libraryID string)) {
	c.scraperMu.Lock()
	c.onLibraryChanged = fn
	c.scraperMu.Unlock()
}

func (c *Coordinator) notifyLibraryChanged(libraryID string) {
	if strings.TrimSpace(libraryID) == "" {
		return
	}
	c.scraperMu.RLock()
	fn := c.onLibraryChanged
	c.scraperMu.RUnlock()
	if fn != nil {
		fn(libraryID)
	}
}

func (c *Coordinator) Stop() {
	c.cancel()
	c.mu.Lock()
	if c.activeStop != nil {
		c.activeStop()
	}
	for libID, t := range c.fallbackTimers {
		if t != nil {
			t.Stop()
		}
		delete(c.fallbackTimers, libID)
	}
	c.mu.Unlock()
}

func (c *Coordinator) Close() {
	c.stop.Do(func() {
		c.Stop()
		c.wg.Wait()
		c.lifecycleMu.Lock()
		c.cancelAllRemainingOnShutdown()
		c.lifecycleMu.Unlock()
	})
}

func (c *Coordinator) cancelAllRemainingOnShutdown() {
	const shutdownReason = "service shutting down"
	now := c.nowFn().Format(time.RFC3339Nano)
	var snapshots []database.ExternalIngestLog

	c.mu.Lock()
	clear(c.pending)
	clear(c.waitingScan)
	for _, st := range c.jobs {
		if st.remaining > 0 || st.log.CompletedAt == "" || isActiveIngestStatus(st.log.Status) {
			st.remaining = 0
			clear(st.keys)
			st.hadCanceled = true
			st.log.Status = StatusCanceled
			st.log.Error = shutdownReason
			st.log.CompletedAt = now
			snapshots = append(snapshots, st.log)
		}
	}
	c.pruneJobCacheLocked()
	c.mu.Unlock()

	if c.store == nil {
		return
	}
	for _, snap := range snapshots {
		if err := c.store.UpsertExternalIngestLog(context.Background(), snap); err != nil {
			c.logger.Warn("persist canceled external ingest log on shutdown", "ingest_id", snap.IngestID, "error", diagnostics.SanitizeText(err.Error()))
		}
	}
	if _, err := c.store.CancelActiveExternalIngestLogs(context.Background(), shutdownReason); err != nil {
		c.logger.Warn("cancel active external ingest logs on shutdown", "error", diagnostics.SanitizeText(err.Error()))
	}
}

func isActiveIngestStatus(status string) bool {
	switch status {
	case StatusQueued, StatusRunning, StatusRetrying, StatusWaitingScan:
		return true
	default:
		return false
	}
}

func (c *Coordinator) signalWorker() {
	select {
	case c.notify <- struct{}{}:
	default:
	}
}

func (c *Coordinator) onFullScanCompleted(libraryID, _, _, _ string) {
	if c.ctx.Err() != nil {
		return
	}
	now := c.nowFn()
	c.mu.Lock()
	parked := c.waitingScan[libraryID]
	delete(c.waitingScan, libraryID)
	requeued := 0
	for key, entry := range parked {
		entry.runAt = now
		entry.maxDeadline = now
		if existing, ok := c.pending[key]; ok {
			mergePendingEntries(existing, entry, now)
		} else {
			c.pending[key] = entry
		}
		requeued++
	}
	c.mu.Unlock()
	if requeued > 0 {
		c.signalWorker()
	}
}

// CancelLibrary cancels all queued, waiting-for-scan, and in-flight ingest work for libraryID.
func (c *Coordinator) CancelLibrary(libraryID string) {
	libraryID = strings.TrimSpace(libraryID)
	if libraryID == "" {
		return
	}
	var canceled []struct {
		key       pendingKey
		ingestIDs []string
	}
	c.mu.Lock()
	for key, entry := range c.pending {
		if key.libraryID == libraryID {
			canceled = append(canceled, struct {
				key       pendingKey
				ingestIDs []string
			}{key: key, ingestIDs: slices.Clone(entry.ingestIDs)})
			delete(c.pending, key)
		}
	}
	if parked, ok := c.waitingScan[libraryID]; ok {
		for key, entry := range parked {
			canceled = append(canceled, struct {
				key       pendingKey
				ingestIDs []string
			}{key: key, ingestIDs: slices.Clone(entry.ingestIDs)})
		}
		delete(c.waitingScan, libraryID)
	}
	if t := c.fallbackTimers[libraryID]; t != nil {
		t.Stop()
		delete(c.fallbackTimers, libraryID)
	}
	if c.activeLibID == libraryID && c.activeStop != nil {
		c.activeStop()
	}
	c.mu.Unlock()

	for _, item := range canceled {
		c.completeEntryForJobs(item.key, item.ingestIDs, entryOutcome{status: StatusCanceled, errMsg: "library hidden or deleted"})
	}
}

// Notify validates, resolves target libraries/paths, enqueues debounced refresh items,
// persists the initial external_ingest_logs record, and returns a 202 receipt immediately.
func (c *Coordinator) Notify(ctx context.Context, req NotifyRequest) (NotifyReceipt, error) {
	if c.ctx.Err() != nil {
		return NotifyReceipt{}, context.Canceled
	}
	action, err := normalizeAction(req.Action)
	if err != nil {
		return NotifyReceipt{}, err
	}
	delaySec := DefaultDelaySec
	if req.DelaySec != nil {
		delaySec = *req.DelaySec
	}
	if delaySec < MinDelaySec || delaySec > MaxDelaySec {
		return NotifyReceipt{}, fmt.Errorf("%w: delaySec must be between %d and %d", ErrInvalidRequest, MinDelaySec, MaxDelaySec)
	}
	triggerScrape := true
	if req.TriggerScrape != nil {
		triggerScrape = *req.TriggerScrape
	}
	if err := validateControlChars(req.Source); err != nil {
		return NotifyReceipt{}, fmt.Errorf("%w: invalid source", ErrInvalidRequest)
	}

	rawPaths := make([]string, 0, len(req.Paths)+1)
	if strings.TrimSpace(req.Path) != "" {
		rawPaths = append(rawPaths, req.Path)
	}
	rawPaths = append(rawPaths, req.Paths...)

	cleanPaths := make([]string, 0, len(rawPaths))
	seenRawPath := make(map[string]struct{}, len(rawPaths))
	for _, raw := range rawPaths {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if err := validateSafePathInput(trimmed); err != nil {
			return NotifyReceipt{}, err
		}
		if _, dup := seenRawPath[trimmed]; dup {
			continue
		}
		seenRawPath[trimmed] = struct{}{}
		cleanPaths = append(cleanPaths, trimmed)
	}

	cleanCIDs := make([]string, 0, len(req.CIDs))
	seenRawCID := make(map[string]struct{}, len(req.CIDs))
	for _, raw := range req.CIDs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if err := validateSafeCID(trimmed); err != nil {
			return NotifyReceipt{}, err
		}
		if _, dup := seenRawCID[trimmed]; dup {
			continue
		}
		seenRawCID[trimmed] = struct{}{}
		cleanCIDs = append(cleanCIDs, trimmed)
	}

	if len(cleanPaths)+len(cleanCIDs) == 0 {
		return NotifyReceipt{}, fmt.Errorf("%w: at least one path or cid is required", ErrInvalidRequest)
	}
	if len(cleanPaths)+len(cleanCIDs) > MaxPathsPerReq {
		return NotifyReceipt{}, ErrTooManyPaths
	}

	expectSet := make(map[string]struct{}, len(req.ExpectFiles))
	for _, ef := range req.ExpectFiles {
		trimmed := strings.TrimSpace(ef)
		if trimmed == "" {
			continue
		}
		if err := validateControlChars(trimmed); err != nil || strings.ContainsAny(trimmed, "/\\") {
			return NotifyReceipt{}, fmt.Errorf("%w: invalid expectFiles entry", ErrInvalidPath)
		}
		expectSet[trimmed] = struct{}{}
	}

	type resolvedItem struct {
		library database.Library
		key     pendingKey
		target  targetSpec
	}

	var resolved []resolvedItem
	explicitLibID := strings.TrimSpace(req.LibraryID)
	if explicitLibID != "" {
		lib, err := c.store.LibraryBasic(ctx, explicitLibID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return NotifyReceipt{}, ErrLibraryNotFound
			}
			return NotifyReceipt{}, err
		}
		if lib.EffectiveProvider() == database.ProviderUnion {
			return NotifyReceipt{}, ErrUnionNotDirectlyIngestible
		}
		if lib.IsRemoteMount() {
			return NotifyReceipt{}, ErrRemoteMountNotDirectlyIngestible
		}
		if !lib.Enabled {
			return NotifyReceipt{}, ErrLibraryHidden
		}
		if lib.CryptEnabled {
			return NotifyReceipt{}, ErrCryptNotDirectlyIngestible
		}
		for _, p := range cleanPaths {
			spec, dirKey, err := c.resolvePathForLibrary(ctx, lib, p)
			if err != nil {
				return NotifyReceipt{}, err
			}
			resolved = append(resolved, resolvedItem{
				library: lib,
				key:     pendingKey{libraryID: lib.ID, dirKey: dirKey},
				target:  spec,
			})
		}
		for _, cid := range cleanCIDs {
			if lib.EffectiveProvider() != database.Provider115 {
				return NotifyReceipt{}, fmt.Errorf("%w: cids are only supported for 115 libraries", ErrInvalidRequest)
			}
			spec := targetSpec{isCID: true, cid: cid, displayRel: "cid:" + cid}
			resolved = append(resolved, resolvedItem{
				library: lib,
				key:     pendingKey{libraryID: lib.ID, dirKey: "cid:" + cid},
				target:  spec,
			})
		}
	} else {
		if len(cleanCIDs) > 0 {
			return NotifyReceipt{}, fmt.Errorf("%w: libraryId is required when specifying cids", ErrInvalidRequest)
		}
		libs, err := c.store.LibrariesBasic(ctx, false)
		if err != nil {
			return NotifyReceipt{}, err
		}
		for _, p := range cleanPaths {
			lib, spec, dirKey, err := c.autoMatchLibraryForPath(ctx, libs, p)
			if err != nil {
				return NotifyReceipt{}, err
			}
			resolved = append(resolved, resolvedItem{
				library: lib,
				key:     pendingKey{libraryID: lib.ID, dirKey: dirKey},
				target:  spec,
			})
		}
	}

	// Deduplicate resolved items by pendingKey.
	uniqueItems := make([]resolvedItem, 0, len(resolved))
	seenKeys := make(map[pendingKey]struct{}, len(resolved))
	displayPaths := make([]string, 0, len(resolved))
	for _, item := range resolved {
		if _, dup := seenKeys[item.key]; dup {
			continue
		}
		seenKeys[item.key] = struct{}{}
		uniqueItems = append(uniqueItems, item)
		displayPaths = append(displayPaths, item.target.displayRel)
	}

	ingestID := newIngestID()
	now := c.nowFn()
	delay := time.Duration(delaySec) * c.delayUnit
	pathsSummary := database.SanitizeIngestPathsSummary(displayPaths)
	primaryLib := uniqueItems[0].library
	libID := primaryLib.ID
	libName := primaryLib.Name
	providerType := primaryLib.EffectiveProvider()
	for _, item := range uniqueItems[1:] {
		if item.library.ID != libID {
			libName = primaryLib.Name + " (+" + fmt.Sprintf("%d", len(uniqueItems)-1) + ")"
			break
		}
	}

	logEntry := database.ExternalIngestLog{
		IngestID:     ingestID,
		Source:       strings.TrimSpace(req.Source),
		LibraryID:    libID,
		LibraryName:  libName,
		ProviderType: providerType,
		Action:       action,
		PathsSummary: pathsSummary,
		Status:       StatusQueued,
		CreatedAt:    now.Format(time.RFC3339Nano),
	}

	// Hold lifecycleMu.RLock across enqueue + initial DB log insert so Close() never races
	// with a concurrent Notify writing status='queued' after shutdown cancellation.
	c.lifecycleMu.RLock()
	defer c.lifecycleMu.RUnlock()

	// Enqueue into sliding debounce queue atomically under queue cap check.
	c.mu.Lock()
	if c.ctx.Err() != nil {
		c.mu.Unlock()
		return NotifyReceipt{}, context.Canceled
	}
	newSlotsNeeded := 0
	for _, item := range uniqueItems {
		if _, exists := c.pending[item.key]; !exists {
			newSlotsNeeded++
		}
	}
	if len(c.pending)+newSlotsNeeded > c.maxQueueSize {
		c.mu.Unlock()
		return NotifyReceipt{}, ErrQueueFull
	}

	watchTriggered := isWatchIngestSource(req.Source)
	jobKeys := make(map[pendingKey]struct{}, len(uniqueItems))
	for _, item := range uniqueItems {
		jobKeys[item.key] = struct{}{}
		if existing, ok := c.pending[item.key]; ok {
			existing.action = action
			existing.recursive = existing.recursive || req.Recursive
			existing.triggerScrape = existing.triggerScrape || triggerScrape
			existing.watchTriggered = existing.watchTriggered || watchTriggered
			for ef := range expectSet {
				if existing.expectFiles == nil {
					existing.expectFiles = make(map[string]struct{})
				}
				existing.expectFiles[ef] = struct{}{}
			}
			existing.ingestIDs = appendUniqueString(existing.ingestIDs, ingestID)
			// Sliding debounce capped by maxDeadline (3s..15s aggregation window, or explicit delay if larger).
			nextRun := now.Add(delay)
			if nextRun.After(existing.maxDeadline) {
				nextRun = existing.maxDeadline
			}
			if delay == 0 {
				nextRun = now
			}
			existing.runAt = nextRun
		} else {
			maxWin := c.maxAggregateWindow
			if delay > maxWin {
				maxWin = delay
			}
			if delay == 0 {
				maxWin = 0
			}
			var clonedExpect map[string]struct{}
			if len(expectSet) > 0 {
				clonedExpect = make(map[string]struct{}, len(expectSet))
				for ef := range expectSet {
					clonedExpect[ef] = struct{}{}
				}
			}
			c.pending[item.key] = &pendingEntry{
				key:            item.key,
				library:        item.library,
				target:         item.target,
				action:         action,
				recursive:      req.Recursive,
				triggerScrape:  triggerScrape,
				watchTriggered: watchTriggered,
				expectFiles:    clonedExpect,
				firstSeen:      now,
				runAt:          now.Add(delay),
				maxDeadline:    now.Add(maxWin),
				ingestIDs:      []string{ingestID},
			}
		}
	}
	c.jobs[ingestID] = &ingestJobState{
		log:       logEntry,
		remaining: len(jobKeys),
		keys:      jobKeys,
	}
	c.jobOrder = append(c.jobOrder, ingestID)
	c.pruneJobCacheLocked()
	c.mu.Unlock()

	if err := c.store.UpsertExternalIngestLog(ctx, logEntry); err != nil {
		c.logger.Warn("persist initial external ingest log", "ingest_id", ingestID, "error", diagnostics.SanitizeText(err.Error()))
	}
	c.signalWorker()

	return NotifyReceipt{
		IngestID:      ingestID,
		Status:        StatusQueued,
		LibraryID:     libID,
		LibraryName:   libName,
		ProviderType:  providerType,
		Action:        action,
		DelaySec:      delaySec,
		AcceptedPaths: len(uniqueItems),
		PathsSummary:  pathsSummary,
	}, nil
}

// GetStatus returns the live or persisted status of an ingest job.
func (c *Coordinator) GetStatus(ctx context.Context, ingestID string) (database.ExternalIngestLog, error) {
	ingestID = strings.TrimSpace(ingestID)
	if ingestID == "" {
		return database.ExternalIngestLog{}, ErrNotFound
	}
	c.mu.Lock()
	if st, ok := c.jobs[ingestID]; ok {
		copyLog := st.log
		c.mu.Unlock()
		return copyLog, nil
	}
	c.mu.Unlock()

	entry, err := c.store.GetExternalIngestLog(ctx, ingestID)
	if errors.Is(err, sql.ErrNoRows) {
		return database.ExternalIngestLog{}, ErrNotFound
	}
	return entry, err
}

// PendingCount returns the current number of queued debounced entries (useful for diagnostics/tests).
func (c *Coordinator) PendingCount() int {
	c.mu.Lock()
	n := len(c.pending)
	c.mu.Unlock()
	return n
}

func (c *Coordinator) pruneJobCacheLocked() {
	limit := c.maxJobCacheSize
	if limit <= 0 {
		limit = MaxJobCacheSize
	}
	if len(c.jobs) <= limit {
		return
	}
	writeIdx := 0
	for _, id := range c.jobOrder {
		st, ok := c.jobs[id]
		if !ok {
			continue
		}
		if len(c.jobs) > limit && st.remaining == 0 {
			delete(c.jobs, id)
			continue
		}
		c.jobOrder[writeIdx] = id
		writeIdx++
	}
	clear(c.jobOrder[writeIdx:])
	c.jobOrder = c.jobOrder[:writeIdx]
}

func (c *Coordinator) worker() {
	defer c.wg.Done()
	for c.ctx.Err() == nil {
		entry, waitFor := c.nextReadyEntry()
		if entry != nil {
			c.executeEntry(entry)
			continue
		}
		if waitFor < 0 {
			select {
			case <-c.ctx.Done():
				return
			case <-c.notify:
			}
			continue
		}
		timer := time.NewTimer(waitFor)
		select {
		case <-c.ctx.Done():
			timer.Stop()
			return
		case <-c.notify:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (c *Coordinator) nextReadyEntry() (*pendingEntry, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) == 0 {
		return nil, -1
	}
	now := c.nowFn()
	var earliest *pendingEntry
	for _, entry := range c.pending {
		if earliest == nil || entry.runAt.Before(earliest.runAt) ||
			(entry.runAt.Equal(earliest.runAt) && entry.key.libraryID < earliest.key.libraryID) {
			earliest = entry
		}
	}
	if !earliest.runAt.After(now) {
		delete(c.pending, earliest.key)
		return earliest, 0
	}
	return nil, earliest.runAt.Sub(now)
}

type entryOutcome struct {
	status          string
	seriesAdded     int
	booksAdded      int
	booksRemoved    int
	scrapeTriggered bool
	errMsg          string
}

func (c *Coordinator) executeEntry(entry *pendingEntry) {
	if c.ctx.Err() != nil {
		c.completeEntryForJobs(entry.key, entry.ingestIDs, entryOutcome{status: StatusCanceled, errMsg: "service shutting down"})
		return
	}

	// 1. Full-scan race protection: if a full scan is active/queued for this library, park entry
	// so it is neither dropped nor racing the full scan.
	if c.parkIfFullScanActive(entry) {
		return
	}

	execCtx, cancel := context.WithCancel(netlimit.WithLowPriority(c.ctx))
	c.mu.Lock()
	c.activeLibID = entry.key.libraryID
	c.activeStop = cancel
	c.activeEntry = entry
	c.mu.Unlock()
	defer func() {
		cancel()
		c.mu.Lock()
		c.activeLibID = ""
		c.activeStop = nil
		c.activeEntry = nil
		c.mu.Unlock()
	}()

	c.markJobsIntermediateStatus(entry.ingestIDs, StatusRunning, 0, 0, 0, "")

	// Re-load current library config right before listing so OneShot/enabled changes are observed.
	lib, err := c.store.LibraryBasic(execCtx, entry.key.libraryID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, context.Canceled) {
			c.completeEntryForJobs(entry.key, entry.ingestIDs, entryOutcome{status: StatusCanceled, errMsg: "library removed or canceled"})
			return
		}
		c.completeEntryForJobs(entry.key, entry.ingestIDs, entryOutcome{status: StatusFailed, errMsg: err.Error()})
		return
	}
	if !lib.Enabled {
		c.completeEntryForJobs(entry.key, entry.ingestIDs, entryOutcome{status: StatusCanceled, errMsg: ErrLibraryHidden.Error()})
		return
	}
	if lib.CryptEnabled {
		c.completeEntryForJobs(entry.key, entry.ingestIDs, entryOutcome{status: StatusFailed, errMsg: ErrCryptNotDirectlyIngestible.Error()})
		return
	}
	entry.library = lib

	isFinalAttempt := entry.retryCount >= len(c.retryDelays)
	dirs, notReady, makingProgress, truncated, notReadyReason, err := c.collectScopedDirs(execCtx, entry, isFinalAttempt)
	if err != nil {
		if errors.Is(err, context.Canceled) || execCtx.Err() != nil {
			c.completeEntryForJobs(entry.key, entry.ingestIDs, entryOutcome{status: StatusCanceled, errMsg: "ingest canceled"})
			return
		}
		c.completeEntryForJobs(entry.key, entry.ingestIDs, entryOutcome{status: StatusFailed, errMsg: err.Error()})
		return
	}

	var outcome entryOutcome
	outcome.status = StatusSuccess

	if len(dirs) > 0 {
		commitRes, cErr := c.store.CommitScopedRefresh(execCtx, database.ScopedRefreshRequest{
			LibraryID:           lib.ID,
			ExpectedOneShot:     lib.OneShot,
			ExpectedOneshotsDir: lib.OneshotsDirectory,
			Dirs:                dirs,
			SeenScanID:          firstOrDefault(entry.ingestIDs, "ingest"),
		})
		if errors.Is(cErr, database.ErrScopedRefreshScanActive) {
			// A full scan started between our check and commit: park/replay safely without dropping!
			c.parkOrRescheduleForScan(entry)
			return
		}
		if errors.Is(cErr, database.ErrScopedRefreshLibraryHidden) || errors.Is(cErr, context.Canceled) || execCtx.Err() != nil {
			c.completeEntryForJobs(entry.key, entry.ingestIDs, entryOutcome{status: StatusCanceled, errMsg: "ingest canceled or library hidden"})
			return
		}
		if cErr != nil {
			c.completeEntryForJobs(entry.key, entry.ingestIDs, entryOutcome{status: StatusFailed, errMsg: cErr.Error()})
			return
		}

		outcome.seriesAdded = commitRes.SeriesAdded
		outcome.booksAdded = commitRes.BooksAdded
		outcome.booksRemoved = commitRes.BooksRemoved

		if commitRes.Changed {
			// Drain search_fts_dirty synchronously with zero locks held after CommitScopedRefresh before completing ingest.
			if drainErr := c.store.DrainSearchFTSDirty(execCtx); drainErr != nil && execCtx.Err() == nil {
				c.logger.Warn("drain search FTS after scoped refresh failed", "library", lib.ID, "error", diagnostics.SanitizeText(drainErr.Error()))
				c.store.NotifyBookSearchDirty()
			}
			scrapeIDs := commitRes.AffectedSeriesIDs
			var refreshedUnionID string
			parentUnionID, isSub, uLookupErr := c.store.UnionParentLibraryID(execCtx, lib.ID)
			if uLookupErr != nil {
				c.logger.Warn("lookup union parent after scoped refresh", "library", lib.ID, "error", diagnostics.SanitizeText(uLookupErr.Error()))
			} else if isSub {
				unionRes, uErr := c.store.RefreshUnionSeriesKeys(execCtx, parentUnionID, commitRes.AffectedUnionKeys)
				if uErr != nil {
					if errors.Is(uErr, context.Canceled) || execCtx.Err() != nil {
						c.completeEntryForJobs(entry.key, entry.ingestIDs, entryOutcome{status: StatusCanceled, errMsg: "ingest canceled"})
						return
					}
					c.notifyLibraryChanged(lib.ID)
					if truncated {
						c.scheduleFallbackFullScan(lib.ID)
					}
					c.completeEntryForJobs(entry.key, entry.ingestIDs, entryOutcome{
						status:       StatusPartial,
						seriesAdded:  outcome.seriesAdded,
						booksAdded:   outcome.booksAdded,
						booksRemoved: outcome.booksRemoved,
						errMsg:       "union refresh failed: " + uErr.Error(),
					})
					return
				}
				refreshedUnionID = parentUnionID
				parentLib, pErr := c.store.LibraryBasic(execCtx, parentUnionID)
				if pErr == nil && parentLib.Enabled {
					scrapeIDs = unionRes.AffectedSeriesIDs
				} else {
					scrapeIDs = nil
				}
			}

			if entry.triggerScrape && len(scrapeIDs) > 0 {
				if scraper := c.getScraper(); scraper != nil {
					scraper.ScrapeSeriesIDsOffline(execCtx, scrapeIDs)
					outcome.scrapeTriggered = true
				}
			}
			c.notifyLibraryChanged(lib.ID)
			if refreshedUnionID != "" {
				c.notifyLibraryChanged(refreshedUnionID)
			}
		}
	}

	// Active-write deferral (makingProgress == true): re-enqueue without incrementing retryCount,
	// bounded only by the 30-minute total safety cap from firstSeen.
	if notReady && makingProgress {
		now := c.nowFn()
		if now.Sub(entry.firstSeen) < c.maxActiveWriteWait && execCtx.Err() == nil {
			entry.runAt = now.Add(c.activeWriteDelay)
			entry.maxDeadline = entry.runAt
			c.markJobsIntermediateStatus(entry.ingestIDs, StatusRetrying, outcome.seriesAdded, outcome.booksAdded, outcome.booksRemoved, notReadyReason)
			c.mu.Lock()
			if existing, ok := c.pending[entry.key]; ok {
				mergePendingEntries(existing, entry, now)
			} else {
				c.pending[entry.key] = entry
			}
			c.mu.Unlock()
			c.signalWorker()
			return
		}
	}

	// Bounded backoff retry when 115 folder/files are not yet ready (CD2 -> 115 sync lag).
	if notReady {
		if entry.retryCount < len(c.retryDelays) && execCtx.Err() == nil {
			backoff := c.retryDelays[entry.retryCount]
			entry.retryCount++
			now := c.nowFn()
			entry.runAt = now.Add(backoff)
			entry.maxDeadline = entry.runAt
			c.markJobsIntermediateStatus(entry.ingestIDs, StatusRetrying, outcome.seriesAdded, outcome.booksAdded, outcome.booksRemoved, notReadyReason)
			c.mu.Lock()
			if existing, ok := c.pending[entry.key]; ok {
				mergePendingEntries(existing, entry, now)
			} else {
				c.pending[entry.key] = entry
			}
			c.mu.Unlock()
			c.signalWorker()
			return
		}
		if len(dirs) == 0 {
			outcome.status = StatusFailed
			outcome.errMsg = notReadyReason
		} else {
			outcome.status = StatusPartial
			outcome.errMsg = notReadyReason
		}
	}

	if truncated {
		c.handleTruncatedRefresh(lib, len(dirs), &outcome)
	}

	c.completeEntryForJobs(entry.key, entry.ingestIDs, outcome)
}

func (c *Coordinator) handleTruncatedRefresh(lib database.Library, dirsCommitted int, outcome *entryOutcome) {
	escalated := c.scheduleFallbackFullScan(lib.ID)
	detail := fmt.Sprintf("recursive refresh truncated (exceeded %d dirs or depth %d cap)", MaxRecursiveDirs, MaxRecursiveDepth)
	if escalated {
		detail += "; escalated to incremental full library scan"
	}
	diagnostics.Default().Record(diagnostics.Event{
		Level:         diagnostics.LevelWarn,
		Component:     "ingest",
		Stage:         "scoped_refresh",
		Action:        "truncated_fallback",
		Code:          "INGEST_RECURSIVE_TRUNCATED",
		CorrelationID: lib.ID,
		Detail:        detail,
		Meta: map[string]any{
			"providerType":  lib.EffectiveProvider(),
			"dirsCommitted": dirsCommitted,
			"escalated":     escalated,
		},
	})
	c.logger.Warn("recursive ingest truncated; partial refresh committed",
		"library_id", lib.ID, "provider", lib.EffectiveProvider(), "dirs_committed", dirsCommitted, "escalated", escalated)
	if outcome.status != StatusFailed {
		outcome.status = StatusPartial
	}
	if outcome.errMsg == "" {
		outcome.errMsg = detail
	} else {
		outcome.errMsg += "; " + detail
	}
}

// scheduleFallbackFullScan implements leading + trailing coalescing per library:
// the first truncation outside cooldown immediately starts an incremental full scan;
// subsequent truncations inside the cooldown arm a single trailing timer for the
// remaining duration so a second wave of bulk drops is never permanently missed.
func (c *Coordinator) scheduleFallbackFullScan(libraryID string) bool {
	starter, ok := c.scanner.(FullScanStarter)
	if !ok || starter == nil {
		return false
	}
	now := c.nowFn()
	c.mu.Lock()
	if c.ctx.Err() != nil {
		c.mu.Unlock()
		return false
	}
	last, hasLast := c.lastFallbackAt[libraryID]
	elapsed := now.Sub(last)
	if !hasLast || elapsed >= c.fallbackScanCooldown {
		c.lastFallbackAt[libraryID] = now
		if existing := c.fallbackTimers[libraryID]; existing != nil {
			existing.Stop()
			delete(c.fallbackTimers, libraryID)
		}
		c.mu.Unlock()
		c.triggerFallbackFullScan(starter, libraryID)
		return true
	}
	if c.fallbackTimers[libraryID] == nil {
		rem := c.fallbackScanCooldown - elapsed
		if rem <= 0 {
			rem = time.Millisecond
		}
		var timer *time.Timer
		timer = time.AfterFunc(rem, func() {
			c.onFallbackTimerFired(libraryID, &timer, starter)
		})
		c.fallbackTimers[libraryID] = timer
	}
	c.mu.Unlock()
	return true
}

func (c *Coordinator) onFallbackTimerFired(libraryID string, selfPtr **time.Timer, starter FullScanStarter) {
	c.lifecycleMu.RLock()
	defer c.lifecycleMu.RUnlock()
	c.mu.Lock()
	if c.ctx.Err() != nil || selfPtr == nil || *selfPtr == nil || c.fallbackTimers[libraryID] != *selfPtr {
		c.mu.Unlock()
		return
	}
	delete(c.fallbackTimers, libraryID)
	c.lastFallbackAt[libraryID] = c.nowFn()
	c.mu.Unlock()
	c.triggerFallbackFullScan(starter, libraryID)
}

func (c *Coordinator) triggerFallbackFullScan(starter FullScanStarter, libraryID string) {
	if c.ctx.Err() != nil {
		return
	}
	if _, err := starter.StartLibrary(c.ctx, libraryID, "ingest_fallback"); err != nil {
		if errors.Is(err, scanner.ErrAlreadyQueued) || errors.Is(err, context.Canceled) {
			return
		}
		c.logger.Warn("fallback full library scan failed after truncated ingest",
			"library_id", libraryID, "error", diagnostics.SanitizeText(err.Error()))
	}
}

func (c *Coordinator) parkIfFullScanActive(entry *pendingEntry) bool {
	if c.scanner == nil || c.scanner.ActiveOrQueuedRunID(entry.key.libraryID) == "" {
		return false
	}
	c.mu.Lock()
	// Re-check under mutex to eliminate any race with onFullScanCompleted!
	if c.scanner.ActiveOrQueuedRunID(entry.key.libraryID) == "" {
		c.mu.Unlock()
		return false
	}
	c.parkEntryLocked(entry)
	c.mu.Unlock()
	c.markJobsIntermediateStatus(entry.ingestIDs, StatusWaitingScan, 0, 0, 0, "")
	return true
}

func (c *Coordinator) parkOrRescheduleForScan(entry *pendingEntry) {
	now := c.nowFn()
	c.mu.Lock()
	if c.scanner != nil && c.scanner.ActiveOrQueuedRunID(entry.key.libraryID) != "" {
		c.parkEntryLocked(entry)
		c.mu.Unlock()
		c.markJobsIntermediateStatus(entry.ingestIDs, StatusWaitingScan, 0, 0, 0, "")
		return
	}
	if c.ctx.Err() != nil {
		c.mu.Unlock()
		c.completeEntryForJobs(entry.key, entry.ingestIDs, entryOutcome{status: StatusCanceled, errMsg: "service shutting down"})
		return
	}
	// DB reports an active scan_runs row without an in-memory tracked scan (e.g., transient
	// createRun/publishJobs window or stale row after a failed finish): apply bounded increasing
	// backoff rather than spinning forever every 200ms.
	if entry.retryCount >= len(c.retryDelays) {
		c.mu.Unlock()
		c.completeEntryForJobs(entry.key, entry.ingestIDs, entryOutcome{
			status: StatusFailed,
			errMsg: database.ErrScopedRefreshScanActive.Error(),
		})
		return
	}
	backoff := c.retryDelays[entry.retryCount]
	if backoff <= 0 {
		backoff = time.Duration(entry.retryCount+1) * 200 * time.Millisecond
	}
	entry.retryCount++
	entry.runAt = now.Add(backoff)
	entry.maxDeadline = entry.runAt
	if existing, ok := c.pending[entry.key]; ok {
		mergePendingEntries(existing, entry, now)
	} else {
		c.pending[entry.key] = entry
	}
	c.mu.Unlock()
	c.markJobsIntermediateStatus(entry.ingestIDs, StatusWaitingScan, 0, 0, 0, database.ErrScopedRefreshScanActive.Error())
	c.signalWorker()
}

func (c *Coordinator) parkEntryLocked(entry *pendingEntry) {
	byLib := c.waitingScan[entry.key.libraryID]
	if byLib == nil {
		byLib = make(map[pendingKey]*pendingEntry)
		c.waitingScan[entry.key.libraryID] = byLib
	}
	if existing, ok := byLib[entry.key]; ok {
		mergePendingEntries(existing, entry, c.nowFn())
	} else {
		byLib[entry.key] = entry
	}
}

func mergePendingEntries(dst, src *pendingEntry, now time.Time) {
	dst.recursive = dst.recursive || src.recursive
	dst.triggerScrape = dst.triggerScrape || src.triggerScrape
	dst.watchTriggered = dst.watchTriggered || src.watchTriggered
	if !src.firstSeen.IsZero() && (dst.firstSeen.IsZero() || src.firstSeen.Before(dst.firstSeen)) {
		dst.firstSeen = src.firstSeen
	}
	if len(src.localFileSnap) > 0 {
		if dst.localFileSnap == nil {
			dst.localFileSnap = make(map[string]localFileStat, len(src.localFileSnap))
		}
		for k, v := range src.localFileSnap {
			dst.localFileSnap[k] = v
		}
	}
	if src.retryCount > dst.retryCount {
		dst.retryCount = src.retryCount
	}
	for ef := range src.expectFiles {
		if dst.expectFiles == nil {
			dst.expectFiles = make(map[string]struct{})
		}
		dst.expectFiles[ef] = struct{}{}
	}
	for _, id := range src.ingestIDs {
		dst.ingestIDs = appendUniqueString(dst.ingestIDs, id)
	}
	if src.runAt.Before(dst.runAt) {
		dst.runAt = src.runAt
	}
	if dst.runAt.Before(now) {
		dst.runAt = now
	}
}

func isWatchIngestSource(source string) bool {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "local_watch", "watch-agent", "clouddrive2":
		return true
	default:
		return false
	}
}

func (c *Coordinator) markJobsIntermediateStatus(ingestIDs []string, status string, addSeries, addBooks, remBooks int, errMsg string) {
	var snapshots []database.ExternalIngestLog
	c.mu.Lock()
	for _, id := range ingestIDs {
		st, ok := c.jobs[id]
		if !ok || st.remaining <= 0 {
			continue
		}
		st.log.Status = status
		st.log.SeriesAdded += addSeries
		st.log.BooksAdded += addBooks
		st.log.BooksRemoved += remBooks
		if errMsg != "" {
			st.log.Error = diagnostics.SanitizeText(errMsg)
		}
		snapshots = append(snapshots, st.log)
	}
	c.mu.Unlock()

	for _, snap := range snapshots {
		_ = c.store.UpsertExternalIngestLog(context.Background(), snap)
	}
}

func (c *Coordinator) completeEntryForJobs(key pendingKey, ingestIDs []string, out entryOutcome) {
	now := c.nowFn().Format(time.RFC3339Nano)
	var snapshots []database.ExternalIngestLog
	c.mu.Lock()
	for _, id := range ingestIDs {
		st, ok := c.jobs[id]
		if !ok || st.remaining <= 0 {
			continue
		}
		if _, tracked := st.keys[key]; !tracked {
			continue
		}
		delete(st.keys, key)
		st.remaining--
		st.log.SeriesAdded += out.seriesAdded
		st.log.BooksAdded += out.booksAdded
		st.log.BooksRemoved += out.booksRemoved
		if out.scrapeTriggered {
			st.log.ScrapeTriggered = true
		}
		switch out.status {
		case StatusSuccess:
			st.hadSuccess = true
		case StatusPartial:
			st.hadPartial = true
		case StatusCanceled:
			st.hadCanceled = true
		default:
			st.hadFailure = true
		}
		if out.errMsg != "" && st.firstError == "" {
			st.firstError = diagnostics.SanitizeText(out.errMsg)
		}
		if st.remaining == 0 {
			switch {
			case st.hadCanceled && !st.hadSuccess && !st.hadPartial:
				st.log.Status = StatusCanceled
			case st.hadFailure && !st.hadSuccess && !st.hadPartial:
				st.log.Status = StatusFailed
			case st.hadFailure || st.hadPartial || st.hadCanceled:
				st.log.Status = StatusPartial
			default:
				st.log.Status = StatusSuccess
			}
			st.log.Error = st.firstError
			st.log.CompletedAt = now
			snapshots = append(snapshots, st.log)
		}
	}
	if len(snapshots) > 0 {
		c.pruneJobCacheLocked()
	}
	c.mu.Unlock()

	for _, snap := range snapshots {
		_ = c.store.UpsertExternalIngestLog(context.Background(), snap)
	}
}

func normalizeAction(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", ActionRefresh:
		return ActionRefresh, nil
	case ActionDelete:
		return ActionDelete, nil
	default:
		return "", fmt.Errorf("%w: action must be refresh or delete", ErrInvalidRequest)
	}
}

func validateControlChars(s string) error {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return ErrInvalidPath
		}
	}
	return nil
}

func validateSafePathInput(raw string) error {
	if err := validateControlChars(raw); err != nil {
		return err
	}
	norm := strings.ReplaceAll(raw, "\\", "/")
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return ErrInvalidPath
		}
	}
	return nil
}

func validateSafeCID(raw string) error {
	if err := validateControlChars(raw); err != nil {
		return err
	}
	if strings.ContainsAny(raw, "/\\") || raw == ".." || raw == "." {
		return ErrInvalidPath
	}
	return nil
}

func appendUniqueString(list []string, val string) []string {
	if slices.Contains(list, val) {
		return list
	}
	return append(list, val)
}

func firstOrDefault(list []string, fallback string) string {
	if len(list) > 0 && list[0] != "" {
		return list[0]
	}
	return fallback
}

func newIngestID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("ing_%d", time.Now().UnixNano())
	}
	return "ing_" + hex.EncodeToString(b[:])
}

func (c *Coordinator) resolvePathForLibrary(ctx context.Context, lib database.Library, rawPath string) (targetSpec, string, error) {
	if lib.CryptEnabled {
		return targetSpec{}, "", ErrCryptNotDirectlyIngestible
	}
	switch lib.EffectiveProvider() {
	case database.ProviderLocal:
		return resolveLocalPathForLibrary(lib, rawPath)
	case database.ProviderWebDAV:
		return resolveWebDAVPathForLibrary(lib, rawPath)
	case database.ProviderGDrive:
		return targetSpec{}, "", errors.New("incremental path ingest is not supported for Google Drive libraries; trigger a library scan instead")
	case database.ProviderRemoteMA, database.ProviderSuwayomi:
		return targetSpec{}, "", ErrRemoteMountNotDirectlyIngestible
	case database.Provider115:
		return c.resolve115PathForLibrary(ctx, lib, rawPath)
	default:
		return targetSpec{}, "", fmt.Errorf("%w: unsupported provider %q", ErrInvalidRequest, lib.EffectiveProvider())
	}
}

func isAbsoluteInputPath(raw string) bool {
	if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "\\") {
		return true
	}
	if len(raw) >= 2 && ((raw[0] >= 'a' && raw[0] <= 'z') || (raw[0] >= 'A' && raw[0] <= 'Z')) && raw[1] == ':' {
		return true
	}
	return false
}

func resolveLocalPathForLibrary(lib database.Library, rawPath string) (targetSpec, string, error) {
	rootSlash := cleanSlashPath(lib.RootPath)
	if rootSlash == "" {
		return targetSpec{}, "", ErrPathOutsideLibrary
	}
	if isAbsoluteInputPath(rawPath) {
		inSlash := cleanSlashPath(rawPath)
		rel, ok := stripPathPrefix(inSlash, rootSlash)
		if !ok {
			return targetSpec{}, "", ErrPathOutsideLibrary
		}
		if rel == "" {
			rel = "."
		}
		return targetSpec{relPath: rel, displayRel: rel}, "local:" + rel, nil
	}
	rel := strings.Trim(path.Clean("/"+strings.ReplaceAll(rawPath, "\\", "/")), "/")
	if rel == "" || rel == "." {
		rel = "."
	}
	if _, err := localfs.ResolveSafePath(lib.RootPath, rel); err != nil {
		return targetSpec{}, "", ErrPathOutsideLibrary
	}
	return targetSpec{relPath: rel, displayRel: rel}, "local:" + rel, nil
}

func resolveWebDAVPathForLibrary(lib database.Library, rawPath string) (targetSpec, string, error) {
	rootRemote := webdav.CleanRemotePath(lib.RootPath)
	if isAbsoluteInputPath(rawPath) {
		inClean := webdav.CleanRemotePath(rawPath)
		rel, ok := stripPathPrefix(inClean, rootRemote)
		if !ok {
			return targetSpec{}, "", ErrPathOutsideLibrary
		}
		if rel == "" {
			rel = "."
		}
		return targetSpec{relPath: rel, displayRel: rel}, "webdav:" + rel, nil
	}
	rel := strings.Trim(path.Clean("/"+strings.ReplaceAll(rawPath, "\\", "/")), "/")
	if rel == "" || rel == "." {
		rel = "."
	}
	return targetSpec{relPath: rel, displayRel: rel}, "webdav:" + rel, nil
}

func (c *Coordinator) cached115RootPath(ctx context.Context, lib database.Library, forceRefresh bool) (cached115Root, error) {
	if lib.RootCID == "" || lib.RootCID == "0" {
		return cached115Root{absPath: "/", rootName: lib.Name, fetchedAt: c.nowFn()}, nil
	}
	now := c.nowFn()
	if !forceRefresh {
		c.rootCacheMu.Lock()
		cached, ok := c.root115[lib.ID]
		c.rootCacheMu.Unlock()
		if ok && now.Sub(cached.fetchedAt) < c.root115TTL {
			return cached, nil
		}
	}
	if c.one115 == nil {
		return cached115Root{}, errors.New("115 client is not configured")
	}
	detail, err := c.one115.FolderInfoWithPaths(netlimit.WithLowPriority(ctx), lib.RootCID)
	if err != nil {
		return cached115Root{}, err
	}
	rootName := strings.TrimSpace(detail.Name)
	if rootName == "" {
		rootName = lib.Name
	}
	entry := cached115Root{
		absPath:   detail.FullAbsPath(),
		rootName:  rootName,
		fetchedAt: now,
	}
	c.rootCacheMu.Lock()
	c.root115[lib.ID] = entry
	c.rootCacheMu.Unlock()
	return entry, nil
}

func (c *Coordinator) resolve115PathForLibrary(ctx context.Context, lib database.Library, rawPath string) (targetSpec, string, error) {
	rootInfo, err := c.cached115RootPath(ctx, lib, false)
	if err != nil {
		return targetSpec{}, "", err
	}
	if isAbsoluteInputPath(rawPath) {
		inClean := oneonefive.NormalizeAbsPath(rawPath)
		rel, ok := stripPathPrefix(inClean, rootInfo.absPath)
		if !ok {
			// Refresh cached 115 root path once in case the root folder was renamed/moved.
			if refreshed, rErr := c.cached115RootPath(ctx, lib, true); rErr == nil {
				rootInfo = refreshed
				rel, ok = stripPathPrefix(inClean, rootInfo.absPath)
			}
		}
		if !ok {
			return targetSpec{}, "", ErrPathOutsideLibrary
		}
		if rel == "" {
			rel = "."
		}
		return targetSpec{
			relPath:    rel,
			abs115Path: inClean,
			displayRel: rel,
		}, "115:" + inClean, nil
	}
	rel := strings.Trim(path.Clean("/"+strings.ReplaceAll(rawPath, "\\", "/")), "/")
	if rel == "" || rel == "." {
		rel = "."
	}
	absPath := rootInfo.absPath
	if rel != "." {
		absPath = oneonefive.NormalizeAbsPath(path.Join(rootInfo.absPath, rel))
	}
	return targetSpec{
		relPath:    rel,
		abs115Path: absPath,
		displayRel: rel,
	}, "115:" + absPath, nil
}

func (c *Coordinator) autoMatchLibraryForPath(ctx context.Context, libs []database.Library, rawPath string) (database.Library, targetSpec, string, error) {
	if !isAbsoluteInputPath(rawPath) {
		return database.Library{}, targetSpec{}, "", fmt.Errorf("%w: absolute path is required when libraryId is omitted", ErrInvalidRequest)
	}
	inLocal := cleanSlashPath(rawPath)
	inRemote := oneonefive.NormalizeAbsPath(rawPath)

	type candidate struct {
		lib       database.Library
		prefixLen int
		spec      targetSpec
		dirKey    string
	}
	var bestEnabled *candidate
	var bestHidden *candidate

	consider := func(lib database.Library, rootStr, inStr, keyPrefix string, abs115 bool) {
		rel, ok := stripPathPrefix(inStr, rootStr)
		if !ok {
			return
		}
		if rel == "" {
			rel = "."
		}
		pLen := len(rootStr)
		if rootStr == "/" {
			pLen = 1
		}
		spec := targetSpec{relPath: rel, displayRel: rel}
		dirKey := keyPrefix + rel
		if abs115 {
			spec.abs115Path = inStr
			dirKey = keyPrefix + inStr
		}
		cand := &candidate{lib: lib, prefixLen: pLen, spec: spec, dirKey: dirKey}
		if lib.Enabled {
			if bestEnabled == nil || cand.prefixLen > bestEnabled.prefixLen {
				bestEnabled = cand
			}
		} else {
			if bestHidden == nil || cand.prefixLen > bestHidden.prefixLen {
				bestHidden = cand
			}
		}
	}

	for _, lib := range libs {
		prov := lib.EffectiveProvider()
		if !database.IsPhysicalArchiveProvider(prov) {
			continue
		}
		switch prov {
		case database.ProviderLocal:
			rootSlash := cleanSlashPath(lib.RootPath)
			if rootSlash != "" {
				consider(lib, rootSlash, inLocal, "local:", false)
			}
		case database.ProviderWebDAV:
			rootRemote := webdav.CleanRemotePath(lib.RootPath)
			consider(lib, rootRemote, inRemote, "webdav:", false)
		case database.Provider115:
			// Never let a root-level 115 library (cid=0, absPath="/") participate in
			// cross-provider auto-matching when libraryId is omitted; otherwise unmatched
			// or hidden local/WebDAV paths would be swallowed as 115 ingest tasks.
			if lib.RootCID == "" || lib.RootCID == "0" {
				continue
			}
			rootInfo, err := c.cached115RootPath(ctx, lib, false)
			if err != nil || rootInfo.absPath == "" || rootInfo.absPath == "/" {
				continue
			}
			consider(lib, rootInfo.absPath, inRemote, "115:", true)
		}
	}

	if bestEnabled != nil {
		if bestEnabled.lib.CryptEnabled {
			return database.Library{}, targetSpec{}, "", ErrCryptNotDirectlyIngestible
		}
		return bestEnabled.lib, bestEnabled.spec, bestEnabled.dirKey, nil
	}
	if bestHidden != nil {
		return database.Library{}, targetSpec{}, "", ErrLibraryHidden
	}
	return database.Library{}, targetSpec{}, "", ErrNoMatchingLibrary
}

func cleanSlashPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if localfs.IsDocumentRoot(trimmed) {
		return trimmed
	}
	cleaned := strings.ReplaceAll(filepath.Clean(trimmed), "\\", "/")
	if len(cleaned) > 1 {
		cleaned = strings.TrimRight(cleaned, "/")
	}
	return cleaned
}

func stripPathPrefix(target, root string) (string, bool) {
	if root == "" {
		return "", false
	}
	if root == "/" {
		if !strings.HasPrefix(target, "/") {
			return "", false
		}
		rel := strings.TrimPrefix(target, "/")
		if rel == "" {
			return ".", true
		}
		return rel, true
	}
	if target == root {
		return ".", true
	}
	if strings.HasPrefix(target, root+"/") {
		return strings.TrimPrefix(target, root+"/"), true
	}
	return "", false
}
