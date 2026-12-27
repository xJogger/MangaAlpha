package maintenance

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
)

const (
	OperationBookIndex       = "book_index"
	OperationSeriesIndex     = "series_index"
	OperationSeriesThumbnail = "series_thumbnail"

	TargetBook   = "book"
	TargetSeries = "series"

	maxStoredErrors = 20
)

var (
	ErrJobAlreadyQueued = errors.New("maintenance job is already queued or running for this target")
	ErrInvalidOperation = errors.New("invalid maintenance operation")
)

type Run struct {
	ID              string   `json:"id"`
	Operation       string   `json:"operation"`
	TargetType      string   `json:"targetType"`
	TargetID        string   `json:"targetId"`
	TargetName      string   `json:"targetName"`
	SeriesID        string   `json:"seriesId,omitempty"`
	BookID          string   `json:"bookId,omitempty"`
	Force           bool     `json:"force"`
	Status          string   `json:"status"`
	TotalItems      int      `json:"totalItems"`
	ProcessedItems  int      `json:"processedItems"`
	GeneratedCount  int      `json:"generatedCount"`
	SkippedCount    int      `json:"skippedCount"`
	FailedCount     int      `json:"failedCount"`
	CurrentItem     string   `json:"currentItem"`
	Errors          []string `json:"errors"`
	CancelRequested bool     `json:"cancelRequested"`
	StartedAt       *string  `json:"startedAt"`
	CompletedAt     *string  `json:"completedAt"`
	CreatedAt       string   `json:"createdAt"`
}

type ListFilter struct {
	TargetType string
	TargetID   string
	Limit      int
}

type job struct {
	runID   string
	options JobOptions
}

type indexFunc func(context.Context, database.Book, bool) (bool, error)
type coverFunc func(context.Context, string, bool) (bool, error)

type Manager struct {
	store      *database.Store
	buildIndex indexFunc
	buildCover coverFunc
	logger     *slog.Logger
	archive    *archive.Service
	thumbs     *thumbnail.Service

	ctx    context.Context
	cancel context.CancelFunc
	jobs   chan job
	done   chan struct{}

	mu          sync.Mutex
	queued      map[string]string
	activeRunID string
	activeStop  context.CancelFunc
}

func New(
	store *database.Store,
	archiveService *archive.Service,
	thumbnailService *thumbnail.Service,
	logger *slog.Logger,
) *Manager {
	manager := newManager(
		store,
		func(ctx context.Context, book database.Book, force bool) (bool, error) {
			// Force rebuild must also purge UnionBookSourceIDs so stale source indexes are not
			// re-inherited, and must pass WithoutComicInfoCaching + WithPhysicalArchiveOnly to avoid
			// implicit metadata writes or waking remote mount upstreams. INVARIANT(§4.2, §5.1)
			if virt, vErr := isVirtualRemoteBook(ctx, store, book); vErr == nil && virt {
				return false, nil
			}
			version := archive.BookVersion(book)
			if !force {
				valid, err := store.HasArchiveIndexVersion(ctx, book.ID, version)
				if err != nil || valid {
					return false, err
				}
			}
			if force {
				if err := store.DeleteArchiveIndex(ctx, book.ID); err != nil {
					return false, err
				}
				if srcIDs, uErr := store.UnionBookSourceIDs(ctx, book.ID); uErr == nil {
					for _, srcID := range srcIDs {
						_ = store.DeleteArchiveIndex(ctx, srcID)
					}
				}
			}
			if _, err := archiveService.ListPages(archive.WithPhysicalArchiveOnly(archive.WithoutComicInfoCaching(ctx)), book); err != nil {
				if errors.Is(err, archive.ErrVirtualRemoteBook) {
					return false, nil
				}
				return false, err
			}
			return true, nil
		},
		func(ctx context.Context, seriesID string, force bool) (bool, error) {
			if !force {
				valid, err := thumbnailService.HasValid(ctx, seriesID)
				if err != nil || valid {
					return false, err
				}
			}
			book, err := store.FirstBookInSeries(ctx, seriesID)
			if err != nil {
				return false, err
			}
			started := time.Now()
			coverData, skipped, err := readPhysicalCoverData(ctx, archiveService, book)
			if err != nil || skipped {
				return false, err
			}
			if err := thumbnailService.GenerateWithOptions(ctx, book, coverData, force); err != nil {
				return false, err
			}
			if err := thumbnailService.GenerateBookThumbnailWithOptions(ctx, book, coverData, force); err != nil && !errors.Is(err, context.Canceled) && logger != nil {
				logger.Warn("generate first-volume book thumbnail during series thumbnail maintenance", "book_id", book.ID, "series_id", seriesID, "error", err)
			}
			if err := thumbnailService.SetGenerationDuration(ctx, seriesID, time.Since(started)); err != nil {
				return false, err
			}
			return true, nil
		},
		logger,
	)
	manager.archive, manager.thumbs = archiveService, thumbnailService
	return manager
}

func newManager(
	store *database.Store,
	buildIndex indexFunc,
	buildCover coverFunc,
	logger *slog.Logger,
) *Manager {
	ctx, cancel := context.WithCancel(context.Background())
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, _ = store.DB().ExecContext(ctx, `
UPDATE maintenance_runs SET status='failed',completed_at=?,
 errors_json='["service restarted before maintenance job completed"]'
WHERE status IN ('queued','running')`, now)
	manager := &Manager{
		store: store, buildIndex: buildIndex, buildCover: buildCover, logger: logger,
		ctx: ctx, cancel: cancel, jobs: make(chan job, 64), done: make(chan struct{}), queued: make(map[string]string),
	}
	go manager.worker()
	return manager
}

// Stop cancels queued and active work. Close waits for it to finish.
func (m *Manager) Stop() {
	m.cancel()
}

func (m *Manager) Close() {
	m.cancel()
	m.mu.Lock()
	if m.activeStop != nil {
		m.activeStop()
	}
	m.mu.Unlock()
	<-m.done
}

func (m *Manager) StartBookIndex(
	ctx context.Context,
	bookID string,
	force bool,
) (Run, error) {
	book, err := m.store.BookByID(ctx, bookID)
	if err != nil {
		return Run{}, err
	}
	return m.start(ctx, OperationBookIndex, TargetBook, book.ID, book.Name, book.SeriesID, book.ID, force, 1)
}

func (m *Manager) countSeriesBooks(ctx context.Context, seriesID string) (int, error) {
	var total int
	err := m.store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM books WHERE series_id=?`, seriesID).Scan(&total)
	return total, err
}

func (m *Manager) StartSeriesIndex(
	ctx context.Context,
	seriesID string,
	force bool,
) (Run, error) {
	series, err := m.store.SeriesByID(ctx, seriesID)
	if err != nil {
		return Run{}, err
	}
	total, err := m.countSeriesBooks(ctx, series.ID)
	if err != nil {
		return Run{}, err
	}
	return m.start(ctx, OperationSeriesIndex, TargetSeries, series.ID, series.Name, series.ID, "", force, total)
}

func (m *Manager) StartSeriesThumbnail(
	ctx context.Context,
	seriesID string,
	force bool,
) (Run, error) {
	series, err := m.store.SeriesByID(ctx, seriesID)
	if err != nil {
		return Run{}, err
	}
	if _, err := m.store.FirstBookInSeries(ctx, seriesID); err != nil {
		return Run{}, err
	}
	return m.start(ctx, OperationSeriesThumbnail, TargetSeries, series.ID, series.Name, series.ID, "", force, 1)
}

func (m *Manager) start(
	ctx context.Context,
	operation, targetType, targetID, targetName, seriesID, bookID string,
	force bool,
	totalItems int,
) (Run, error) {
	return m.enqueue(ctx, operation, targetType, targetID, targetName, seriesID, bookID, JobOptions{Force: force}, totalItems)
}

func (m *Manager) enqueue(
	ctx context.Context,
	operation, targetType, targetID, targetName, seriesID, bookID string,
	options JobOptions,
	totalItems int,
) (Run, error) {
	key := operation + ":" + targetType + ":" + targetID
	m.mu.Lock()
	if _, exists := m.queued[key]; exists {
		m.mu.Unlock()
		return Run{}, ErrJobAlreadyQueued
	}
	runID := randomRunID()
	m.queued[key] = runID
	m.mu.Unlock()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := m.store.DB().ExecContext(ctx, `
INSERT INTO maintenance_runs(
 id,operation,target_type,target_id,target_name,series_id,book_id,force,status,total_items,created_at
) VALUES(?,?,?,?,?,?,?,?, 'queued',?,?)`,
		runID, operation, targetType, targetID, targetName,
		nullIfEmpty(seriesID), nullIfEmpty(bookID), options.Force, totalItems, now)
	if err != nil {
		m.releaseQueued(key)
		return Run{}, err
	}
	run, err := m.Run(ctx, runID)
	if err != nil {
		m.releaseQueued(key)
		return Run{}, err
	}
	select {
	case m.jobs <- job{runID: runID, options: options}:
		return run, nil
	case <-m.ctx.Done():
		m.releaseQueued(key)
		return Run{}, context.Canceled
	}
}

func (m *Manager) Cancel(ctx context.Context, runID string) error {
	result, err := m.store.DB().ExecContext(ctx, `
UPDATE maintenance_runs SET cancel_requested=1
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

func (m *Manager) CancelLibrary(ctx context.Context, libraryID string) {
	rows, err := m.store.DB().QueryContext(ctx, `
UPDATE maintenance_runs SET cancel_requested=1
WHERE status IN ('queued','running')
 AND (
  (target_type='library' AND target_id=?)
  OR EXISTS (SELECT 1 FROM series s WHERE s.id=maintenance_runs.series_id AND s.library_id=?)
  OR EXISTS (SELECT 1 FROM books b WHERE b.id=maintenance_runs.book_id AND b.library_id=?)
 )
RETURNING id`, libraryID, libraryID, libraryID)
	if err != nil {
		return
	}
	defer rows.Close()
	ids := make(map[string]struct{})
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids[id] = struct{}{}
		}
	}
	_ = rows.Err()
	_ = rows.Close()
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := ids[m.activeRunID]; ok && m.activeStop != nil {
		m.activeStop()
	}
}

func (m *Manager) Runs(ctx context.Context, filter ListFilter) ([]Run, error) {
	if filter.Limit <= 0 || filter.Limit > 200 {
		filter.Limit = 20
	}
	query := `
SELECT id,operation,target_type,target_id,target_name,
 coalesce(series_id,''),coalesce(book_id,''),force,status,total_items,processed_items,
 generated_count,skipped_count,failed_count,current_item,errors_json,cancel_requested,
 started_at,completed_at,created_at
FROM maintenance_runs`
	var clauses []string
	var args []any
	if filter.TargetType != "" {
		clauses = append(clauses, "target_type=?")
		args = append(args, filter.TargetType)
	}
	if filter.TargetID != "" {
		clauses = append(clauses, "target_id=?")
		args = append(args, filter.TargetID)
	}
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY created_at DESC LIMIT ?"
	args = append(args, filter.Limit)
	rows, err := m.store.DB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := make([]Run, 0)
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

func (m *Manager) Run(ctx context.Context, runID string) (Run, error) {
	row := m.store.DB().QueryRowContext(ctx, `
SELECT id,operation,target_type,target_id,target_name,
 coalesce(series_id,''),coalesce(book_id,''),force,status,total_items,processed_items,
 generated_count,skipped_count,failed_count,current_item,errors_json,cancel_requested,
 started_at,completed_at,created_at
FROM maintenance_runs WHERE id=?`, runID)
	return scanRun(row)
}

type rowScanner interface {
	Scan(...any) error
}

func scanRun(row rowScanner) (Run, error) {
	var run Run
	var errorsJSON string
	err := row.Scan(
		&run.ID, &run.Operation, &run.TargetType, &run.TargetID, &run.TargetName,
		&run.SeriesID, &run.BookID, &run.Force, &run.Status, &run.TotalItems,
		&run.ProcessedItems, &run.GeneratedCount, &run.SkippedCount, &run.FailedCount,
		&run.CurrentItem, &errorsJSON, &run.CancelRequested, &run.StartedAt,
		&run.CompletedAt, &run.CreatedAt,
	)
	if err != nil {
		return Run{}, err
	}
	_ = json.Unmarshal([]byte(errorsJSON), &run.Errors)
	if run.Errors == nil {
		run.Errors = []string{}
	}
	return run, nil
}

func (m *Manager) worker() {
	defer close(m.done)
	for m.ctx.Err() == nil {
		select {
		case <-m.ctx.Done():
			return
		case item := <-m.jobs:
			m.execute(item)
		}
	}
}

func (m *Manager) execute(item job) {
	adminCtx := database.WithUserScope(netlimit.WithLowPriority(m.ctx), database.UserScope{
		UserID:    database.PrimaryAdminUserID,
		IsAdmin:   true,
		AllowNSFW: true,
		ShowNSFW:  true,
	})
	ctx, cancel := context.WithCancel(adminCtx)
	m.mu.Lock()
	m.activeRunID = item.runID
	m.activeStop = cancel
	m.mu.Unlock()
	defer func() {
		cancel()
		m.mu.Lock()
		m.activeRunID = ""
		m.activeStop = nil
		m.mu.Unlock()
	}()

	run, err := m.Run(m.ctx, item.runID)
	if err != nil {
		return
	}
	defer m.releaseQueued(run.Operation + ":" + run.TargetType + ":" + run.TargetID)
	if run.CancelRequested {
		m.finish(run, "canceled")
		return
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, _ = m.store.DB().ExecContext(m.ctx,
		`UPDATE maintenance_runs SET status='running',started_at=? WHERE id=?`,
		now, run.ID)

	switch run.Operation {
	case OperationBookIndex:
		m.executeBookIndex(ctx, &run)
	case OperationSeriesIndex:
		m.executeSeriesIndex(ctx, &run)
	case OperationSeriesThumbnail:
		m.executeSeriesThumbnail(ctx, &run)
	case OperationBatchBookCovers, OperationBatchComicInfo:
		m.executeBookBatch(ctx, &run, item.options)
	default:
		run.Errors = append(run.Errors, "invalid operation")
		m.finish(run, "failed")
	}
}

func (m *Manager) executeBookIndex(ctx context.Context, run *Run) {
	book, err := m.store.BookByID(ctx, run.BookID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, context.Canceled) || ctx.Err() != nil || m.cancelRequested(m.ctx, run.ID) {
			m.finish(*run, "canceled")
			return
		}
		run.Errors = append(run.Errors, safeError(err))
		m.finish(*run, "failed")
		return
	}
	m.processBook(ctx, run, book)
	if ctx.Err() != nil || m.cancelRequested(m.ctx, run.ID) {
		m.finish(*run, "canceled")
		return
	}
	m.finishWithCounts(*run)
}

var errMaintenanceCanceled = errors.New("maintenance run canceled")

func (m *Manager) executeSeriesIndex(ctx context.Context, run *Run) {
	series, err := m.store.SeriesByID(ctx, run.SeriesID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, context.Canceled) || ctx.Err() != nil {
			m.finish(*run, "canceled")
			return
		}
		run.Errors = append(run.Errors, safeError(err))
		m.finish(*run, "failed")
		return
	}
	total, err := m.countSeriesBooks(ctx, series.ID)
	if err != nil {
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			m.finish(*run, "canceled")
			return
		}
		run.Errors = append(run.Errors, safeError(err))
		m.finish(*run, "failed")
		return
	}
	run.TotalItems = total
	if err := m.updateProgress(m.ctx, run); err != nil {
		m.finish(*run, "canceled")
		return
	}
	err = m.eachBookPage(ctx, series, func(books []database.Book) error {
		for _, book := range books {
			if ctx.Err() != nil || m.cancelRequested(m.ctx, run.ID) {
				return errMaintenanceCanceled
			}
			m.processBook(ctx, run, book)
			if ctx.Err() != nil || m.updateProgress(m.ctx, run) != nil {
				return errMaintenanceCanceled
			}
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, errMaintenanceCanceled) || errors.Is(err, context.Canceled) || ctx.Err() != nil {
			m.finish(*run, "canceled")
			return
		}
		run.Errors = append(run.Errors, safeError(err))
		m.finish(*run, "failed")
		return
	}
	m.finishWithCounts(*run)
}

func (m *Manager) executeSeriesThumbnail(ctx context.Context, run *Run) {
	if ctx.Err() != nil || m.cancelRequested(m.ctx, run.ID) {
		m.finish(*run, "canceled")
		return
	}
	if _, err := m.store.SeriesByID(ctx, run.SeriesID); err != nil {
		m.finish(*run, "canceled")
		return
	}
	run.CurrentItem = run.TargetName
	generated, err := m.buildCover(ctx, run.SeriesID, run.Force)
	if errors.Is(err, context.Canceled) || ctx.Err() != nil || m.cancelRequested(m.ctx, run.ID) {
		m.finish(*run, "canceled")
		return
	}
	run.ProcessedItems++
	switch {
	case err != nil:
		run.FailedCount++
		run.Errors = append(run.Errors, run.TargetName+": "+safeError(err))
	case generated:
		run.GeneratedCount++
	default:
		run.SkippedCount++
	}
	if err := m.updateProgress(ctx, run); err != nil {
		m.finish(*run, "canceled")
		return
	}
	m.finishWithCounts(*run)
}

func (m *Manager) processBook(ctx context.Context, run *Run, book database.Book) {
	run.CurrentItem = book.Name
	generated, err := m.buildIndex(ctx, book, run.Force)
	recordBookResult(run, book, generated, err)
}

func recordBookResult(run *Run, book database.Book, generated bool, err error) {
	run.ProcessedItems++
	switch {
	case err != nil:
		run.FailedCount++
		if len(run.Errors) < maxStoredErrors {
			run.Errors = append(run.Errors, book.Name+": "+safeError(err))
		}
	case generated:
		run.GeneratedCount++
	default:
		run.SkippedCount++
	}
}

func (m *Manager) updateProgress(ctx context.Context, run *Run) error {
	errorsJSON, _ := json.Marshal(run.Errors)
	result, err := m.store.DB().ExecContext(ctx, `
UPDATE maintenance_runs SET total_items=?,processed_items=?,generated_count=?,
 skipped_count=?,failed_count=?,current_item=?,errors_json=?
WHERE id=? AND cancel_requested=0`,
		run.TotalItems, run.ProcessedItems, run.GeneratedCount, run.SkippedCount,
		run.FailedCount, run.CurrentItem, string(errorsJSON), run.ID)
	if err != nil {
		return err
	}
	affected, _ := result.RowsAffected()
	if affected == 0 {
		return context.Canceled
	}
	return nil
}

func (m *Manager) finishWithCounts(run Run) {
	status := "success"
	if run.FailedCount > 0 {
		status = "partial"
		if run.GeneratedCount == 0 && run.SkippedCount == 0 {
			status = "failed"
		}
	}
	m.finish(run, status)
	if m.logger != nil {
		m.logger.Info(
			"maintenance job completed",
			"run", run.ID, "operation", run.Operation, "target", run.TargetID,
			"status", status, "generated", run.GeneratedCount,
			"skipped", run.SkippedCount, "failed", run.FailedCount,
		)
	}
}

func (m *Manager) finish(run Run, status string) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	errorsJSON, _ := json.Marshal(run.Errors)
	ctx := context.Background()
	if run.GeneratedCount > 0 && (run.Operation == OperationSeriesThumbnail || run.Operation == OperationBatchBookCovers) {
		_ = database.RetryOnBusyDefault(ctx, func() error {
			return m.store.BumpCatalogRevision(ctx)
		})
	}
	_, _ = m.store.DB().ExecContext(ctx, `
UPDATE maintenance_runs SET status=CASE WHEN cancel_requested=1 THEN 'canceled' ELSE ? END,completed_at=?,total_items=?,processed_items=?,
 generated_count=?,skipped_count=?,failed_count=?,current_item=?,errors_json=?
WHERE id=?`,
		status, now, run.TotalItems, run.ProcessedItems, run.GeneratedCount,
		run.SkippedCount, run.FailedCount, run.CurrentItem, string(errorsJSON), run.ID)
}

func (m *Manager) cancelRequested(ctx context.Context, runID string) bool {
	var cancel bool
	err := m.store.DB().QueryRowContext(ctx,
		`SELECT cancel_requested FROM maintenance_runs WHERE id=?`, runID).Scan(&cancel)
	return err != nil || cancel
}

func (m *Manager) releaseQueued(key string) {
	m.mu.Lock()
	delete(m.queued, key)
	m.mu.Unlock()
}

func safeError(err error) string {
	message := diagnostics.SanitizeText(err.Error())
	runes := []rune(message)
	if len(runes) > 300 {
		message = string(runes[:300]) + "..."
	}
	return message
}

func randomRunID() string {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(value[:])
}

func readPhysicalCoverData(ctx context.Context, archiveService *archive.Service, book database.Book) ([]byte, bool, error) {
	physCtx := archive.WithPhysicalArchiveOnly(ctx)
	page, err := archiveService.ReadPage(archive.WithoutComicInfoCaching(physCtx), book, 1)
	if err == nil {
		return page.Data, false, nil
	}
	if errors.Is(err, archive.ErrVirtualRemoteBook) {
		return nil, true, nil
	}
	if !errors.Is(err, archive.ErrEPUBReflowUnsupported) {
		return nil, false, err
	}
	coverData, err := archiveService.ReadEPUBCover(physCtx, book)
	if errors.Is(err, archive.ErrVirtualRemoteBook) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	return coverData, false, nil
}

func nullIfEmpty(value string) any {
	if value == "" {
		return nil
	}
	return value
}
