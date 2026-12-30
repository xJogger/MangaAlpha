package thumbnail

// INVARIANT(§1.4, §5.14)

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
	"github.com/xJogger/fake-komga-115/internal/providercap"
)

const (
	defaultBatchLimit = 50
	maxBatchLimit     = 10000
	maxStoredErrors   = 20
)

var (
	ErrBatchAlreadyQueued = errors.New("thumbnail job is already queued or running for this library")
	ErrLibraryHidden      = errors.New("library is hidden")
	urlPattern            = regexp.MustCompile(`https?://\S+`)
)

type BatchRun struct {
	ID                string   `json:"id"`
	LibraryID         string   `json:"libraryId"`
	LibraryName       string   `json:"libraryName"`
	ProviderType      string   `json:"providerType,omitempty"`
	WebDAVAccountName string   `json:"webdavAccountName,omitempty"`
	GDriveAccountName string   `json:"gdriveAccountName,omitempty"`
	RemoteAccountName string   `json:"remoteAccountName,omitempty"`
	Mode              string   `json:"mode"`
	RequestedLimit    int      `json:"requestedLimit"`
	Status            string   `json:"status"`
	TotalSeries       int      `json:"totalSeries"`
	ProcessedSeries   int      `json:"processedSeries"`
	GeneratedCount    int      `json:"generatedCount"`
	SkippedCount      int      `json:"skippedCount"`
	FailedCount       int      `json:"failedCount"`
	CurrentSeries     string   `json:"currentSeries"`
	Errors            []string `json:"errors"`
	CancelRequested   bool     `json:"cancelRequested"`
	StartedAt         *string  `json:"startedAt"`
	CompletedAt       *string  `json:"completedAt"`
	CreatedAt         string   `json:"createdAt"`
}

// MissingUnboundOptions controls source-aware cover extraction for missing unbound series.
// Local/SMB series are processed without cap when IncludeLocal is true; remote (115/WebDAV)
// series respect RemoteAll / RemoteLimit when IncludeRemote is true.
type MissingUnboundOptions struct {
	IncludeLocal  bool
	IncludeRemote bool
	RemoteAll     bool
	RemoteLimit   int
}

type batchJob struct {
	runID          string
	libraryID      string
	all            bool
	limit          int
	missingUnbound bool
	force          bool
	filtered       *MissingUnboundOptions
}

type batchSeries struct {
	ID        string
	Name      string
	localOnly bool
}

type ensureCoverFunc func(context.Context, string) (bool, error)
type ensureCoverForceFunc func(context.Context, string, bool) (bool, error)

type BatchManager struct {
	store           *database.Store
	ensure          ensureCoverFunc
	ensureWithForce ensureCoverForceFunc
	hasValid        func(context.Context, string) (bool, error)
	logger          *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc
	jobs   chan batchJob
	wg     sync.WaitGroup
	stop   sync.Once

	mu          sync.Mutex
	queued      map[string]string
	activeRunID string
	activeStop  context.CancelFunc
}

func NewBatchManager(
	store *database.Store,
	archiveService *archive.Service,
	service *Service,
	logger *slog.Logger,
) *BatchManager {
	ensureFn := func(ctx context.Context, seriesID string, force bool) (bool, error) {
		return ensureSeriesCover(ctx, store, archiveService, service, logger, seriesID, force)
	}
	mgr := newBatchManager(store, func(ctx context.Context, seriesID string) (bool, error) {
		return ensureFn(ctx, seriesID, false)
	}, logger)
	mgr.ensureWithForce = ensureFn
	mgr.hasValid = service.HasValid
	return mgr
}

func isSkippableBatchCoverError(err error) bool {
	return errors.Is(err, archive.ErrSolidRAR) ||
		errors.Is(err, archive.ErrUnsupportedArchive) ||
		errors.Is(err, archive.ErrArchivePasswordRequired) ||
		errors.Is(err, archive.ErrArchivePasswordInvalid) ||
		errors.Is(err, archive.ErrEncryptedPDF) ||
		errors.Is(err, archive.ErrEPUBDRMUnsupported) ||
		errors.Is(err, archive.ErrLocalReplicaUnavailable) ||
		errors.Is(err, archive.ErrVirtualRemoteBook) ||
		errors.Is(err, sql.ErrNoRows)
}

func readFirstBookCoverBytes(ctx context.Context, archiveService *archive.Service, book database.Book) ([]byte, bool, error) {
	physCtx := archive.WithPhysicalArchiveOnly(ctx)
	page, err := archiveService.ReadPage(archive.WithoutComicInfoCaching(physCtx), book, 1)
	if err == nil {
		return page.Data, true, nil
	}
	if errors.Is(err, archive.ErrEPUBReflowUnsupported) {
		coverData, epubErr := archiveService.ReadEPUBCover(physCtx, book)
		if epubErr == nil {
			return coverData, true, nil
		}
		if errors.Is(epubErr, sql.ErrNoRows) || errors.Is(epubErr, archive.ErrEPUBDRMUnsupported) ||
			errors.Is(epubErr, archive.ErrLocalReplicaUnavailable) || errors.Is(epubErr, archive.ErrVirtualRemoteBook) {
			return nil, false, nil
		}
		return nil, false, epubErr
	}
	if isSkippableBatchCoverError(err) {
		// Skip locked/unsupported/solid/unavailable-local/virtual archives silently during background cover generation.
		return nil, false, nil
	}
	return nil, false, err
}

func ensureSeriesCover(
	ctx context.Context,
	store *database.Store,
	archiveService *archive.Service,
	service *Service,
	logger *slog.Logger,
	seriesID string,
	force bool,
) (bool, error) {
	if !force {
		valid, err := service.HasValid(ctx, seriesID)
		if err != nil || valid {
			return false, err
		}
	}
	book, err := store.FirstBookInSeries(ctx, seriesID)
	if err != nil {
		return false, err
	}
	started := time.Now()
	coverData, ok, err := readFirstBookCoverBytes(ctx, archiveService, book)
	if err != nil || !ok {
		return false, err
	}
	if err := service.GenerateWithOptions(ctx, book, coverData, force); err != nil {
		return false, err
	}
	if err := service.GenerateBookThumbnailWithOptions(ctx, book, coverData, force); err != nil && !errors.Is(err, context.Canceled) && logger != nil {
		logger.Warn("generate first-volume book thumbnail during series cover batch", "book_id", book.ID, "series_id", seriesID, "error", err)
	}
	if err := service.SetGenerationDuration(ctx, seriesID, time.Since(started)); err != nil {
		return false, err
	}
	return true, nil
}

func newBatchManager(
	store *database.Store,
	ensure ensureCoverFunc,
	logger *slog.Logger,
) *BatchManager {
	ctx, cancel := context.WithCancel(context.Background())
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, _ = store.DB().ExecContext(ctx, `
UPDATE thumbnail_runs SET status='failed',completed_at=?,
 errors_json='["service restarted before thumbnail job completed"]'
WHERE status IN ('queued','running')`, now)
	manager := &BatchManager{
		store: store, ensure: ensure, logger: logger,
		ctx: ctx, cancel: cancel, jobs: make(chan batchJob, 64),
		queued: make(map[string]string),
	}
	manager.wg.Add(1)
	go manager.worker()
	return manager
}

// Stop cancels queued and active work. Close waits for it to finish.
func (m *BatchManager) Stop() {
	m.cancel()
}

func (m *BatchManager) Close() {
	m.stop.Do(func() {
		m.cancel()
		m.mu.Lock()
		if m.activeStop != nil {
			m.activeStop()
		}
		m.mu.Unlock()
		m.wg.Wait()
	})
}

// BatchOptions configures a series first-volume cover extraction job.
type BatchOptions struct {
	All            bool
	Limit          int
	MissingUnbound bool
	IncludeMatched bool
	Force          bool
}

func (m *BatchManager) Start(
	ctx context.Context,
	libraryID string,
	all bool,
	limit int,
) (BatchRun, error) {
	return m.startWithForce(ctx, libraryID, all, limit, false, false)
}

func (m *BatchManager) StartWithOptions(ctx context.Context, libraryID string, opts BatchOptions) (BatchRun, error) {
	if opts.Force {
		return m.startWithForce(ctx, libraryID, true, 0, false, true)
	}
	missingUnbound := opts.MissingUnbound && !opts.IncludeMatched
	return m.startWithForce(ctx, libraryID, opts.All, opts.Limit, missingUnbound, false)
}

func (m *BatchManager) StartMissingUnbound(ctx context.Context, libraryID string, all bool, limit int) (BatchRun, error) {
	return m.startWithForce(ctx, libraryID, all, limit, true, false)
}

func (m *BatchManager) StartMissingUnboundFiltered(ctx context.Context, libraryID string, opts MissingUnboundOptions) (BatchRun, error) {
	lib, err := m.store.LibraryBasic(ctx, libraryID)
	if err != nil {
		return BatchRun{}, err
	}
	if !lib.Enabled || lib.UnionParentID != "" {
		return BatchRun{}, ErrLibraryHidden
	}
	if !opts.IncludeLocal && !opts.IncludeRemote {
		return BatchRun{}, errors.New("at least one cover source (local or remote) must be enabled")
	}
	if opts.IncludeRemote && !opts.RemoteAll {
		if opts.RemoteLimit <= 0 {
			opts.RemoteLimit = 5
		}
		if opts.RemoteLimit > maxBatchLimit {
			return BatchRun{}, fmt.Errorf("thumbnail limit cannot exceed %d", maxBatchLimit)
		}
	} else if opts.RemoteAll {
		opts.RemoteLimit = 0
	}

	m.mu.Lock()
	if _, exists := m.queued[libraryID]; exists {
		m.mu.Unlock()
		return BatchRun{}, ErrBatchAlreadyQueued
	}
	runID := randomBatchID()
	m.queued[libraryID] = runID
	m.mu.Unlock()

	mode := "unbound_local_all"
	requestedLimit := 0
	switch {
	case opts.IncludeLocal && opts.IncludeRemote:
		if opts.RemoteAll {
			mode = "unbound_mixed_all"
		} else {
			mode = "unbound_mixed"
			requestedLimit = opts.RemoteLimit
		}
	case opts.IncludeRemote:
		if opts.RemoteAll {
			mode = "unbound_remote_all"
		} else {
			mode = "unbound_remote_latest"
			requestedLimit = opts.RemoteLimit
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = m.store.DB().ExecContext(ctx, `
INSERT INTO thumbnail_runs(
 id,library_id,mode,requested_limit,status,total_series,created_at
) VALUES(?,?,?,?, 'queued',0,?)`,
		runID, libraryID, mode, requestedLimit, now)
	if err != nil {
		m.releaseQueued(libraryID, runID)
		return BatchRun{}, err
	}
	run, err := m.Run(ctx, runID)
	if err != nil {
		m.releaseQueued(libraryID, runID)
		return BatchRun{}, err
	}
	optsCopy := opts
	select {
	case m.jobs <- batchJob{
		runID:          runID,
		libraryID:      libraryID,
		missingUnbound: true,
		filtered:       &optsCopy,
	}:
		return run, nil
	case <-m.ctx.Done():
		m.releaseQueued(libraryID, runID)
		return BatchRun{}, context.Canceled
	}
}

func normalizeBatchStartParams(lib database.Library, all bool, limit int, missingUnbound, force bool) (bool, int, bool, string, error) {
	if force {
		return true, 0, false, "force_all", nil
	}
	if !all && limit <= 0 {
		if missingUnbound && lib.Caps().SupportsLocalDirectFD {
			all = true
		} else if missingUnbound {
			limit = 5
		} else {
			limit = defaultBatchLimit
		}
	}
	if all {
		limit = 0
	} else if limit > maxBatchLimit {
		return false, 0, false, "", fmt.Errorf("thumbnail limit cannot exceed %d", maxBatchLimit)
	}
	mode := "latest"
	if all {
		mode = "all"
	}
	if missingUnbound {
		mode = "unbound_" + mode
	}
	return all, limit, missingUnbound, mode, nil
}

func (m *BatchManager) startWithForce(ctx context.Context, libraryID string, all bool, limit int, missingUnbound, force bool) (BatchRun, error) {
	lib, err := m.store.LibraryBasic(ctx, libraryID)
	if err != nil {
		return BatchRun{}, err
	}
	if !lib.Enabled || lib.UnionParentID != "" {
		return BatchRun{}, ErrLibraryHidden
	}
	all, limit, missingUnbound, mode, err := normalizeBatchStartParams(lib, all, limit, missingUnbound, force)
	if err != nil {
		return BatchRun{}, err
	}

	m.mu.Lock()
	if _, exists := m.queued[libraryID]; exists {
		m.mu.Unlock()
		return BatchRun{}, ErrBatchAlreadyQueued
	}
	runID := randomBatchID()
	m.queued[libraryID] = runID
	m.mu.Unlock()

	total := 0
	if !missingUnbound {
		total, err = m.selectedCount(ctx, libraryID, all, limit)
	}
	if err != nil {
		m.releaseQueued(libraryID, runID)
		return BatchRun{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = m.store.DB().ExecContext(ctx, `
INSERT INTO thumbnail_runs(
 id,library_id,mode,requested_limit,status,total_series,created_at
) VALUES(?,?,?,?, 'queued',?,?)`,
		runID, libraryID, mode, limit, total, now)
	if err != nil {
		m.releaseQueued(libraryID, runID)
		return BatchRun{}, err
	}
	run, err := m.Run(ctx, runID)
	if err != nil {
		m.releaseQueued(libraryID, runID)
		return BatchRun{}, err
	}
	select {
	case m.jobs <- batchJob{runID: runID, libraryID: libraryID, all: all, limit: limit, missingUnbound: missingUnbound, force: force}:
		return run, nil
	case <-m.ctx.Done():
		m.releaseQueued(libraryID, runID)
		return BatchRun{}, context.Canceled
	}
}

func (m *BatchManager) Cancel(ctx context.Context, runID string) error {
	result, err := m.store.DB().ExecContext(ctx, `
UPDATE thumbnail_runs SET cancel_requested=1
WHERE id=? AND status IN ('queued','running')`, runID)
	if err != nil {
		return err
	}
	affected, _ := result.RowsAffected()
	if affected == 0 {
		return sql.ErrNoRows
	}
	m.mu.Lock()
	if m.activeRunID == runID && m.activeStop != nil {
		m.activeStop()
	}
	m.mu.Unlock()
	return nil
}

func (m *BatchManager) CancelLibrary(ctx context.Context, libraryID string) {
	rows, err := m.store.DB().QueryContext(ctx,
		`SELECT id FROM thumbnail_runs WHERE library_id=? AND status IN ('queued','running')`, libraryID)
	if err != nil {
		return
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	_ = rows.Err()
	_ = rows.Close()
	for _, id := range ids {
		_ = m.Cancel(ctx, id)
	}
}

const batchRunSelect = `
SELECT r.id,r.library_id,coalesce(l.name,''),coalesce(l.provider_type,''),
 CASE WHEN coalesce(l.webdav_account_id,'')<>'' THEN coalesce((SELECT w.name FROM webdav_accounts w WHERE w.id=l.webdav_account_id),'') ELSE '' END,
 CASE WHEN coalesce(l.gdrive_account_id,'')<>'' THEN coalesce((SELECT g.name FROM gdrive_accounts g WHERE g.id=l.gdrive_account_id),'') ELSE '' END,
 CASE WHEN coalesce(l.remote_account_id,'')<>'' THEN coalesce((SELECT rm.name FROM remote_accounts rm WHERE rm.id=l.remote_account_id),'') ELSE '' END,
 r.mode,r.requested_limit,r.status,
 r.total_series,r.processed_series,r.generated_count,r.skipped_count,r.failed_count,
 r.current_series,r.errors_json,r.cancel_requested,r.started_at,r.completed_at,r.created_at
FROM thumbnail_runs r LEFT JOIN libraries l ON l.id=r.library_id`

func (m *BatchManager) Runs(ctx context.Context, limit int) ([]BatchRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := m.store.DB().QueryContext(ctx, batchRunSelect+` ORDER BY r.created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := make([]BatchRun, 0)
	for rows.Next() {
		run, err := scanBatchRun(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

func (m *BatchManager) Run(ctx context.Context, runID string) (BatchRun, error) {
	row := m.store.DB().QueryRowContext(ctx, batchRunSelect+` WHERE r.id=?`, runID)
	return scanBatchRun(row)
}

type rowScanner interface {
	Scan(...any) error
}

func scanBatchRun(row rowScanner) (BatchRun, error) {
	var run BatchRun
	var errorsJSON string
	err := row.Scan(
		&run.ID, &run.LibraryID, &run.LibraryName, &run.ProviderType, &run.WebDAVAccountName, &run.GDriveAccountName, &run.RemoteAccountName,
		&run.Mode, &run.RequestedLimit,
		&run.Status, &run.TotalSeries, &run.ProcessedSeries, &run.GeneratedCount,
		&run.SkippedCount, &run.FailedCount, &run.CurrentSeries, &errorsJSON,
		&run.CancelRequested, &run.StartedAt, &run.CompletedAt, &run.CreatedAt,
	)
	if err != nil {
		return BatchRun{}, err
	}
	_ = json.Unmarshal([]byte(errorsJSON), &run.Errors)
	if run.Errors == nil {
		run.Errors = []string{}
	}
	return run, nil
}

func (m *BatchManager) worker() {
	defer m.wg.Done()
	for {
		select {
		case <-m.ctx.Done():
			return
		case item := <-m.jobs:
			m.execute(item)
		}
	}
}

func (m *BatchManager) execute(item batchJob) {
	ctx, cancel := context.WithCancel(netlimit.WithLowPriority(m.ctx))
	m.mu.Lock()
	m.activeRunID = item.runID
	m.activeStop = cancel
	m.mu.Unlock()
	defer m.finishExecution(item.libraryID, item.runID, cancel)

	run, err := m.Run(ctx, item.runID)
	if err != nil {
		return
	}
	if run.CancelRequested || !m.store.IsLibraryVisible(ctx, item.libraryID) {
		m.finish(item, run, "canceled")
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, _ = m.store.DB().ExecContext(ctx,
		`UPDATE thumbnail_runs SET status='running',started_at=? WHERE id=?`,
		now, item.runID)

	var series []batchSeries
	if item.filtered != nil {
		series, err = m.selectMissingUnboundFiltered(ctx, item.libraryID, *item.filtered)
	} else if item.missingUnbound {
		series, err = m.selectMissingUnbound(ctx, item.libraryID, item.all, item.limit)
	} else {
		series, err = m.selectSeries(ctx, item.libraryID, item.all, item.limit)
	}
	if err != nil {
		run.Errors = append(run.Errors, safeBatchError(err))
		m.finish(item, run, "failed")
		return
	}
	run.TotalSeries = len(series)
	_, _ = m.store.DB().ExecContext(ctx,
		`UPDATE thumbnail_runs SET total_series=? WHERE id=?`, run.TotalSeries, item.runID)

	for _, current := range series {
		if err := ctx.Err(); err != nil {
			m.finish(item, run, "canceled")
			return
		}
		seriesCtx := ctx
		if current.localOnly {
			seriesCtx = archive.WithLocalReplicaOnly(ctx)
		}
		generated, err := m.runSeriesWithForce(seriesCtx, current.ID, item.missingUnbound, item.force)
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			m.finish(item, run, "canceled")
			return
		}
		run.ProcessedSeries++
		run.CurrentSeries = current.Name
		switch {
		case err != nil:
			run.FailedCount++
			if len(run.Errors) < maxStoredErrors {
				run.Errors = append(run.Errors, current.Name+": "+safeBatchError(err))
			}
		case generated:
			run.GeneratedCount++
		default:
			run.SkippedCount++
		}
		if err := m.updateProgress(ctx, item.runID, run); err != nil {
			status := "canceled"
			if !errors.Is(err, context.Canceled) {
				status = "failed"
				run.Errors = append(run.Errors, safeBatchError(err))
			}
			m.finish(item, run, status)
			return
		}
	}
	status := "success"
	if run.FailedCount > 0 {
		status = "partial"
	}
	m.finish(item, run, status)
	if m.logger != nil {
		m.logger.Info("thumbnail job completed",
			"run", item.runID, "library", item.libraryID, "status", status,
			"generated", run.GeneratedCount, "skipped", run.SkippedCount, "failed", run.FailedCount)
	}
}

func (m *BatchManager) updateProgress(
	ctx context.Context,
	runID string,
	run BatchRun,
) error {
	errorsJSON, _ := json.Marshal(run.Errors)
	return database.RetryOnBusyDefault(ctx, func() error {
		result, err := m.store.DB().ExecContext(ctx, `
UPDATE thumbnail_runs SET processed_series=?,generated_count=?,skipped_count=?,
 failed_count=?,current_series=?,errors_json=?
WHERE id=? AND cancel_requested=0`,
			run.ProcessedSeries, run.GeneratedCount, run.SkippedCount, run.FailedCount,
			run.CurrentSeries, string(errorsJSON), runID)
		if err != nil {
			return err
		}
		affected, _ := result.RowsAffected()
		if affected == 0 {
			return context.Canceled
		}
		return nil
	})
}

func (m *BatchManager) finish(item batchJob, run BatchRun, status string) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	errorsJSON, _ := json.Marshal(run.Errors)
	ctx := context.Background()
	if run.GeneratedCount > 0 {
		if bErr := database.RetryOnBusyDefault(ctx, func() error {
			return m.store.BumpCatalogRevision(ctx)
		}); bErr != nil && m.logger != nil {
			m.logger.Warn("bump catalog revision after thumbnail batch", "run", item.runID, "error", bErr)
		}
	}
	// Release the per-library queued slot before exposing the terminal DB status so
	// callers polling terminal status can immediately start a subsequent batch for
	// the same library without racing execute()'s deferred cleanup into a spurious
	// ErrBatchAlreadyQueued. Because worker() consumes m.jobs sequentially in FIFO
	// order, any newly enqueued job waits cleanly until execute() returns.
	m.releaseQueued(item.libraryID, item.runID)
	err := database.RetryOnBusyDefault(ctx, func() error {
		_, err := m.store.DB().ExecContext(ctx, `
UPDATE thumbnail_runs SET status=?,completed_at=?,total_series=?,processed_series=?,
 generated_count=?,skipped_count=?,failed_count=?,current_series=?,errors_json=?
WHERE id=?`,
			status, now, run.TotalSeries, run.ProcessedSeries, run.GeneratedCount,
			run.SkippedCount, run.FailedCount, run.CurrentSeries, string(errorsJSON), item.runID)
		return err
	})
	if err != nil && m.logger != nil {
		m.logger.Error("finish thumbnail job", "run", item.runID, "error", err)
	}
}

const unionFirstBookWinningProviderSQL = `COALESCE((
  SELECT CASE WHEN trim(coalesce(l.provider_type,''))='' THEN '115' ELSE lower(trim(l.provider_type)) END
  FROM union_book_sources ubs
  JOIN libraries l ON l.id=ubs.source_library_id AND l.enabled=1
  WHERE ubs.union_book_id=(
   SELECT b.id FROM books b INDEXED BY idx_books_series_eff_number
   WHERE b.series_id=s.id
   ORDER BY b.effective_number_sort ASC, b.name COLLATE NOCASE ASC, b.id ASC
   LIMIT 1
  )
  ORDER BY ubs.priority ASC
  LIMIT 1
 ), 'none')`

const unionFirstBookHasPhysicalProviderSQL = unionFirstBookWinningProviderSQL + ` IN ('115','local','webdav','gdrive')`

func (m *BatchManager) librarySkipsPhysicalCoverBatch(_ context.Context, lib database.Library) bool {
	caps := lib.Caps()
	return !caps.SupportsBatchArchiveCoverSweep && !caps.IsUnion
}

func (m *BatchManager) selectedCount(
	ctx context.Context,
	libraryID string,
	all bool,
	limit int,
) (int, error) {
	isUnion := false
	if lib, err := m.store.LibraryBasic(ctx, libraryID); err == nil {
		if m.librarySkipsPhysicalCoverBatch(ctx, lib) {
			return 0, nil
		}
		isUnion = lib.IsUnion()
	}
	query := `
SELECT count(*) FROM series s
WHERE s.library_id=? AND EXISTS (SELECT 1 FROM books b WHERE b.series_id=s.id)`
	if isUnion {
		query += ` AND ` + unionFirstBookHasPhysicalProviderSQL
	}
	var total int
	err := m.store.DB().QueryRowContext(ctx, query, libraryID).Scan(&total)
	if !all && total > limit {
		total = limit
	}
	return total, err
}

func (m *BatchManager) selectSeries(
	ctx context.Context,
	libraryID string,
	all bool,
	limit int,
) ([]batchSeries, error) {
	isUnion := false
	if lib, err := m.store.LibraryBasic(ctx, libraryID); err == nil {
		if m.librarySkipsPhysicalCoverBatch(ctx, lib) {
			return nil, nil
		}
		isUnion = lib.IsUnion()
	}
	query := `
SELECT s.id,s.name FROM series s
WHERE s.library_id=? AND EXISTS (SELECT 1 FROM books existing_book WHERE existing_book.series_id=s.id)`
	if isUnion {
		query += ` AND ` + unionFirstBookHasPhysicalProviderSQL
	}
	query += `
ORDER BY s.sort_modified_at DESC,s.name COLLATE NOCASE ASC,s.id ASC`
	args := []any{libraryID}
	if !all {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := m.store.DB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []batchSeries
	for rows.Next() {
		var item batchSeries
		if err := rows.Scan(&item.ID, &item.Name); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (m *BatchManager) releaseQueued(libraryID, runID string) {
	m.mu.Lock()
	if m.queued[libraryID] == runID {
		delete(m.queued, libraryID)
	}
	m.mu.Unlock()
}

func (m *BatchManager) finishExecution(libraryID, runID string, cancel context.CancelFunc) {
	cancel()
	m.mu.Lock()
	if m.queued[libraryID] == runID {
		delete(m.queued, libraryID)
	}
	if m.activeRunID == runID {
		m.activeRunID = ""
		m.activeStop = nil
	}
	m.mu.Unlock()
}

func safeBatchError(err error) string {
	message := urlPattern.ReplaceAllString(err.Error(), "[redacted-url]")
	message = strings.TrimSpace(message)
	if len(message) > 300 {
		message = message[:300] + "..."
	}
	return message
}

func randomBatchID() string {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(value[:])
}

const batchBoundCover = `EXISTS(SELECT 1 FROM series_cover_candidates c WHERE c.series_id=s.id) OR coalesce(sm.bgm_subject_id,0)>0 OR
 (coalesce(sm.ext_source_id,'')<>'' AND coalesce(sm.ext_entry_id,'')<>'' AND coalesce(sm.ext_cover_url,'')<>'')`

func (m *BatchManager) selectMissingUnbound(ctx context.Context, libraryID string, all bool, limit int) ([]batchSeries, error) {
	isUnion := false
	if lib, err := m.store.LibraryBasic(ctx, libraryID); err == nil {
		if m.librarySkipsPhysicalCoverBatch(ctx, lib) {
			return nil, nil
		}
		isUnion = lib.IsUnion()
	}
	hasThumbExpr := `c.series_id IS NOT NULL`
	if isUnion {
		hasThumbExpr = `(c.series_id IS NOT NULL OR EXISTS (SELECT 1 FROM union_series_sources uss JOIN series_thumbnails mct ON mct.series_id=uss.source_series_id WHERE uss.union_series_id=s.id))`
	}
	query := `
SELECT s.id,s.name,` + hasThumbExpr + `
FROM series s LEFT JOIN series_metadata sm ON sm.series_id=s.id
LEFT JOIN series_thumbnails c ON c.series_id=s.id
WHERE s.library_id=? AND NOT (` + batchBoundCover + `)
AND EXISTS (SELECT 1 FROM books existing_book WHERE existing_book.series_id=s.id)`
	if isUnion {
		query += ` AND ` + unionFirstBookHasPhysicalProviderSQL
	}
	query += `
ORDER BY s.sort_modified_at DESC,s.name COLLATE NOCASE ASC,s.id ASC`
	rows, err := m.store.DB().QueryContext(ctx, query, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type candidate struct {
		batchSeries
		hasMetadata bool
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.ID, &c.Name, &c.hasMetadata); err != nil {
			return nil, err
		}
		candidates = append(candidates, c)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []batchSeries
	for _, c := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if c.hasMetadata && m.hasValid != nil {
			valid, err := m.hasValid(ctx, c.ID)
			if err == nil && valid {
				continue
			}
		}
		out = append(out, c.batchSeries)
		if !all && len(out) == limit {
			break
		}
	}
	return out, nil
}

func (m *BatchManager) selectMissingUnboundFiltered(ctx context.Context, libraryID string, opts MissingUnboundOptions) ([]batchSeries, error) {
	lib, err := m.store.LibraryBasic(ctx, libraryID)
	if err != nil {
		return nil, err
	}
	if m.librarySkipsPhysicalCoverBatch(ctx, lib) {
		return nil, nil
	}
	if !lib.IsUnion() {
		if lib.Caps().SupportsLocalDirectFD {
			if !opts.IncludeLocal {
				return nil, nil
			}
			out, err := m.selectMissingUnbound(ctx, libraryID, true, 0)
			for i := range out {
				out[i].localOnly = true
			}
			return out, err
		}
		if !opts.IncludeRemote {
			return nil, nil
		}
		return m.selectMissingUnbound(ctx, libraryID, opts.RemoteAll, opts.RemoteLimit)
	}

	query := `
SELECT s.id,s.name,
 (c.series_id IS NOT NULL OR EXISTS (SELECT 1 FROM union_series_sources uss JOIN series_thumbnails mct ON mct.series_id=uss.source_series_id WHERE uss.union_series_id=s.id)),
 ` + unionFirstBookWinningProviderSQL + `
FROM series s LEFT JOIN series_metadata sm ON sm.series_id=s.id
LEFT JOIN series_thumbnails c ON c.series_id=s.id
WHERE s.library_id=? AND NOT (` + batchBoundCover + `)
AND EXISTS (SELECT 1 FROM books existing_book WHERE existing_book.series_id=s.id)
ORDER BY s.sort_modified_at DESC,s.name COLLATE NOCASE ASC,s.id ASC`
	rows, err := m.store.DB().QueryContext(ctx, query, libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type candidate struct {
		batchSeries
		hasMetadata   bool
		firstProvider string
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.ID, &c.Name, &c.hasMetadata, &c.firstProvider); err != nil {
			return nil, err
		}
		candidates = append(candidates, c)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var out []batchSeries
	remoteSelected := 0
	for _, c := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		provider := strings.ToLower(strings.TrimSpace(c.firstProvider))
		if provider == "" || provider == "none" {
			continue
		}
		pcaps := providercap.Spec(provider)
		if !pcaps.SupportsBatchArchiveCoverSweep {
			continue
		}
		isLocal := pcaps.SupportsLocalDirectFD
		if isLocal {
			if !opts.IncludeLocal {
				continue
			}
		} else {
			if !opts.IncludeRemote {
				continue
			}
			if !opts.RemoteAll && remoteSelected >= opts.RemoteLimit {
				if !opts.IncludeLocal {
					break
				}
				continue
			}
		}
		if c.hasMetadata && m.hasValid != nil {
			valid, err := m.hasValid(ctx, c.ID)
			if err == nil && valid {
				continue
			}
		}
		entry := c.batchSeries
		entry.localOnly = !opts.IncludeRemote || (isLocal && !opts.RemoteAll)
		out = append(out, entry)
		if !isLocal {
			remoteSelected++
			if !opts.IncludeLocal && !opts.RemoteAll && remoteSelected >= opts.RemoteLimit {
				break
			}
		}
	}
	return out, nil
}

func (m *BatchManager) runSeries(ctx context.Context, seriesID string, missingUnbound bool) (bool, error) {
	return m.runSeriesWithForce(ctx, seriesID, missingUnbound, false)
}

func (m *BatchManager) runSeriesWithForce(ctx context.Context, seriesID string, missingUnbound, force bool) (bool, error) {
	if missingUnbound && !force {
		var bound bool
		err := m.store.DB().QueryRowContext(ctx,
			"SELECT EXISTS(SELECT 1 FROM series s LEFT JOIN series_metadata sm ON sm.series_id=s.id WHERE s.id=? AND ("+batchBoundCover+"))", seriesID).Scan(&bound)
		if err != nil || bound {
			return false, err
		}
	}
	if m.ensureWithForce != nil {
		return m.ensureWithForce(ctx, seriesID, force)
	}
	return m.ensure(ctx, seriesID)
}
