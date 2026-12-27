package scanner

// INVARIANT(§2.6, §2.8, §2.9, §5.1)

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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cryptwrap"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/gdrive"
	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/localfs"
	"github.com/xJogger/fake-komga-115/internal/natsort"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

// RemoteMountSyncer syncs a virtual remote mount library (remote_ma / suwayomi).
// Implementations persist remote catalog updates directly and return the synced series/book totals.
type RemoteMountSyncer interface {
	SyncRemoteLibrary(ctx context.Context, lib database.Library) (seriesCount, bookCount int, err error)
}

// ErrRemoteMountSyncerUnavailable is returned when a remote mount scan runs without a registered syncer.
var ErrRemoteMountSyncerUnavailable = errors.New("remote mount syncer is not configured")

type Manager struct {
	store  *database.Store
	client *oneonefive.Client
	webdav *webdav.Manager
	gdrive *gdrive.Manager
	logger *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc
	notify chan struct{}
	wg     sync.WaitGroup
	stop   sync.Once

	localIOSlot chan struct{}
	// Serialize submissions with the worker's deferred union enqueue decision.
	enqueueMu         sync.Mutex
	mu                sync.Mutex
	remoteSyncer      RemoteMountSyncer
	pending           []job
	queued            map[string]string
	deferredUnions    map[string]bool
	activeRunID       string
	activeStop        context.CancelFunc
	listeners         []func(libraryID, runID, trigger, status string)
	progressListeners []func(ScanProgressEvent)
	progressInterval  time.Duration
	nowFn             func() time.Time
}

// ScanProgressEvent represents a source-throttled progress update for a scan run.
type ScanProgressEvent struct {
	RunID       string
	LibraryID   string
	Trigger     string
	Status      string
	CurrentPath string
	Directories int64
	Files       int64
	Series      int64
	Books       int64
	Terminal    bool
}

type scanProgressSnapshot struct {
	currentPath string
	counts      counters
}

type job struct {
	runID     string
	library   database.Library
	trigger   string
	batchTime time.Time
	progress  *ProgressThrottle[scanProgressSnapshot]
}

func (j job) effectiveBatchTime() time.Time {
	if !j.batchTime.IsZero() {
		return j.batchTime.UTC()
	}
	return time.Now().UTC()
}

type queueDir struct {
	CID          string
	Name         string
	RelativePath string
	ModifiedAt   time.Time
	RealKey      string
}

type counters struct {
	directories int64
	files       int64
	series      int64
	books       int64
}

const unionRefreshTrigger = "union_refresh"

func New(store *database.Store, client *oneonefive.Client, logger *slog.Logger) *Manager {
	return NewWithWebDAV(store, client, webdav.NewManager(), logger)
}

func NewWithWebDAV(
	store *database.Store,
	client *oneonefive.Client,
	webdavManager *webdav.Manager,
	logger *slog.Logger,
) *Manager {
	if webdavManager == nil {
		webdavManager = webdav.NewManager()
	}
	ctx, cancel := context.WithCancel(context.Background())
	if logger == nil {
		logger = slog.Default()
	}
	m := &Manager{
		store:          store,
		client:         client,
		webdav:         webdavManager,
		logger:         logger,
		ctx:            ctx,
		cancel:         cancel,
		notify:         make(chan struct{}, 1),
		localIOSlot:    make(chan struct{}, 1),
		queued:         make(map[string]string),
		deferredUnions: make(map[string]bool),
	}
	if err := m.recoverRuns(ctx); err != nil {
		logger.Error("recover scan queue", "error", err)
	}
	m.wg.Add(1)
	go m.worker()
	return m
}

// WithGDrive attaches a shared lazy Google Drive manager to the scanner.
func (m *Manager) WithGDrive(mgr *gdrive.Manager) *Manager {
	if m != nil && mgr != nil {
		m.gdrive = mgr
	}
	return m
}

// SetRemoteMountSyncer registers the remote mount syncer used for remote_ma and suwayomi libraries.
func (m *Manager) SetRemoteMountSyncer(syncer RemoteMountSyncer) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.remoteSyncer = syncer
	m.mu.Unlock()
}

func (m *Manager) remoteMountSyncer() RemoteMountSyncer {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.remoteSyncer
}

func (m *Manager) AddCompletionListener(fn func(libraryID, runID, trigger, status string)) {
	if fn == nil {
		return
	}
	m.mu.Lock()
	m.listeners = append(m.listeners, fn)
	m.mu.Unlock()
}

// AddProgressListener registers a callback for source-throttled (<= 10 Hz) scan
// progress updates. The first progress frame and the terminal frame are always delivered.
func (m *Manager) AddProgressListener(fn func(ScanProgressEvent)) {
	if m == nil || fn == nil {
		return
	}
	m.mu.Lock()
	m.progressListeners = append(m.progressListeners, fn)
	m.mu.Unlock()
}

func (m *Manager) notifyProgress(evt ScanProgressEvent) {
	m.mu.Lock()
	cbs := make([]func(ScanProgressEvent), len(m.progressListeners))
	copy(cbs, m.progressListeners)
	m.mu.Unlock()
	for _, fn := range cbs {
		fn(evt)
	}
}

func (m *Manager) effectiveProgressInterval() time.Duration {
	m.mu.Lock()
	d := m.progressInterval
	m.mu.Unlock()
	if d <= 0 {
		return DefaultProgressThrottleInterval
	}
	return d
}

func (m *Manager) effectiveNow() func() time.Time {
	m.mu.Lock()
	fn := m.nowFn
	m.mu.Unlock()
	if fn == nil {
		return time.Now
	}
	return fn
}

func (m *Manager) notifyCompleted(libraryID, runID, trigger, status string) {
	m.mu.Lock()
	cbs := make([]func(string, string, string, string), len(m.listeners))
	copy(cbs, m.listeners)
	m.mu.Unlock()
	for _, fn := range cbs {
		fn(libraryID, runID, trigger, status)
	}
}

// Stop cancels queued and active work. Close waits for it to finish.
func (m *Manager) Stop() {
	m.cancel()
}

func (m *Manager) Close() {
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

func (m *Manager) recoverRuns(ctx context.Context) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var recovered []job
	err := m.writeTx(ctx, func(tx *sql.Tx) error {
		recovered = nil
		if _, err := tx.ExecContext(ctx, `
UPDATE scan_runs SET status='failed',completed_at=?,error='service restarted before scan completed'
WHERE status IN ('queued','running') AND (trigger_type<>? OR library_id IS NULL);
UPDATE libraries SET last_scan_status='failed',last_scan_completed_at=?,
 last_scan_error='service restarted before scan completed'
WHERE last_scan_status='running' AND provider_type<>'union';
DELETE FROM scan_books_staging;
DELETE FROM scan_series_staging;`, now, unionRefreshTrigger, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE scan_runs SET status='queued',started_at=NULL
WHERE status IN ('queued','running') AND trigger_type=?`, unionRefreshTrigger); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `
SELECT r.id,r.library_id,l.name FROM scan_runs r JOIN libraries l ON l.id=r.library_id
WHERE r.status='queued' AND r.trigger_type=? ORDER BY r.created_at,r.id`, unionRefreshTrigger)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item job
			if err := rows.Scan(&item.runID, &item.library.ID, &item.library.Name); err != nil {
				return err
			}
			item.library.ProviderType = database.ProviderUnion
			item.trigger = unionRefreshTrigger
			recovered = append(recovered, item)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	m.publishJobs(recovered, false)
	return nil
}

func (m *Manager) StartAll(ctx context.Context, trigger string) ([]database.ScanRun, error) {
	libraries, err := m.store.LibrariesBasic(ctx, false)
	if err != nil {
		return nil, err
	}
	m.enqueueMu.Lock()
	defer m.enqueueMu.Unlock()
	var jobs []job
	runs := make([]database.ScanRun, 0)
	defer func() { m.publishJobs(jobs, false) }()
	for _, library := range libraries {
		if !library.Enabled || library.EffectiveProvider() == database.ProviderUnion {
			continue
		}
		run, err := m.createRun(ctx, library, scanTrigger(trigger))
		if errors.Is(err, ErrAlreadyQueued) {
			continue
		}
		if err != nil {
			return runs, err
		}
		runs = append(runs, run)
		jobs = append(jobs, job{runID: run.ID, library: library, trigger: run.TriggerType})
	}
	return runs, nil
}

var (
	ErrAlreadyQueued            = errors.New("library scan is already queued or running")
	ErrLibraryHidden            = errors.New("library is hidden")
	ErrUnionLibraryNotScannable = errors.New("union library cannot be scanned directly; scan member libraries or refresh the union")
)

func scanTrigger(trigger string) string {
	if trigger == "" || trigger == unionRefreshTrigger {
		return "manual"
	}
	return trigger
}

// StartLibraries publishes a selection together so related jobs can be coalesced
// even when a physical scan finishes before the next job could be submitted.
func (m *Manager) StartLibraries(ctx context.Context, libraryIDs []string, trigger string) (runs []database.ScanRun, alreadyQueued, failed int) {
	m.enqueueMu.Lock()
	defer m.enqueueMu.Unlock()
	var jobs []job
	seen := make(map[string]bool, len(libraryIDs))
	for _, libraryID := range libraryIDs {
		if seen[libraryID] {
			continue
		}
		seen[libraryID] = true
		library, err := m.physicalLibrary(ctx, libraryID)
		if err != nil {
			failed++
			continue
		}
		run, err := m.createRun(ctx, library, scanTrigger(trigger))
		switch {
		case errors.Is(err, ErrAlreadyQueued):
			alreadyQueued++
		case err != nil:
			failed++
		default:
			runs = append(runs, run)
			jobs = append(jobs, job{runID: run.ID, library: library, trigger: run.TriggerType})
		}
	}
	m.publishJobs(jobs, false)
	return runs, alreadyQueued, failed
}

func (m *Manager) physicalLibrary(ctx context.Context, libraryID string) (database.Library, error) {
	library, err := m.store.LibraryBasic(ctx, libraryID)
	if err == nil {
		switch {
		case !library.Enabled:
			err = ErrLibraryHidden
		case library.EffectiveProvider() == database.ProviderUnion:
			err = ErrUnionLibraryNotScannable
		}
	}
	return library, err
}

func (m *Manager) StartLibrary(ctx context.Context, libraryID, trigger string) (database.ScanRun, error) {
	library, err := m.physicalLibrary(ctx, libraryID)
	if err != nil {
		return database.ScanRun{}, err
	}
	m.enqueueMu.Lock()
	defer m.enqueueMu.Unlock()
	return m.enqueueLibrary(ctx, library, scanTrigger(trigger), false)
}

// StartUnionRefresh queues a union materialization on the same worker as physical scans.
// All refreshes use the same persisted trigger type.
func (m *Manager) StartUnionRefresh(ctx context.Context, unionLibraryID, _ string) (database.ScanRun, error) {
	m.enqueueMu.Lock()
	defer m.enqueueMu.Unlock()
	return m.enqueueUnionRefresh(ctx, unionLibraryID, false)
}

func (m *Manager) enqueueUnionRefresh(ctx context.Context, libraryID string, front bool) (database.ScanRun, error) {
	library, err := m.store.LibraryBasic(ctx, libraryID)
	if err != nil {
		return database.ScanRun{}, err
	}
	if !library.Enabled {
		return database.ScanRun{}, ErrLibraryHidden
	}
	if library.EffectiveProvider() != database.ProviderUnion {
		return database.ScanRun{}, errors.New("target library is not a union library")
	}
	return m.enqueueLibrary(ctx, library, unionRefreshTrigger, front)
}

func (m *Manager) enqueueLibrary(ctx context.Context, library database.Library, trigger string, front bool) (database.ScanRun, error) {
	run, err := m.createRun(ctx, library, trigger)
	if err != nil {
		return run, err
	}
	m.publishJobs([]job{{runID: run.ID, library: library, trigger: trigger}}, front)
	return run, nil
}

// createRun is called with enqueueMu held. Jobs are published only after their rows are durable.
func (m *Manager) createRun(ctx context.Context, library database.Library, trigger string) (database.ScanRun, error) {
	if err := m.ctx.Err(); err != nil {
		return database.ScanRun{}, err
	}
	if existing := m.ActiveOrQueuedRunID(library.ID); existing != "" {
		return database.ScanRun{ID: existing}, ErrAlreadyQueued
	}
	run := database.ScanRun{
		ID: randomID(), LibraryID: &library.ID, LibraryName: library.Name,
		ProviderType: library.EffectiveProvider(), WebDAVAccountName: library.WebDAVAccountName,
		GDriveAccountName: library.GDriveAccountName, RemoteAccountName: library.RemoteAccountName,
		TriggerType: trigger, Status: "queued", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}
	err := database.RetryOnBusyDefault(ctx, func() error {
		_, err := m.store.DB().ExecContext(ctx, `
INSERT INTO scan_runs(id,library_id,status,trigger_type,created_at)
VALUES(?,?,'queued',?,?)`, run.ID, library.ID, trigger, run.CreatedAt)
		return err
	})
	if err != nil {
		return database.ScanRun{}, err
	}
	return run, nil
}

func (m *Manager) publishJobs(jobs []job, front bool) {
	if len(jobs) == 0 {
		return
	}
	m.mu.Lock()
	if front {
		m.pending = slices.Insert(m.pending, 0, jobs...)
	} else {
		m.pending = append(m.pending, jobs...)
	}
	for _, item := range jobs {
		m.queued[item.library.ID] = item.runID
	}
	m.mu.Unlock()
	select {
	case m.notify <- struct{}{}:
	default:
	}
}

func (m *Manager) ActiveOrQueuedRunID(libraryID string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.queued[libraryID]
}

func (m *Manager) Cancel(ctx context.Context, runID string) error {
	var result sql.Result
	err := database.RetryOnBusyDefault(ctx, func() error {
		var err error
		result, err = m.store.DB().ExecContext(ctx,
			`UPDATE scan_runs SET cancel_requested=1 WHERE id=? AND status IN ('queued','running')`, runID)
		return err
	})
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
	rows, err := m.store.DB().QueryContext(ctx,
		`SELECT id FROM scan_runs WHERE library_id=? AND status IN ('queued','running')`, libraryID)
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

const scanRunSelect = `
SELECT r.id,r.library_id,coalesce(l.name,''),coalesce(l.provider_type,''),
 CASE WHEN coalesce(l.webdav_account_id,'')<>'' THEN coalesce((SELECT w.name FROM webdav_accounts w WHERE w.id=l.webdav_account_id),'') ELSE '' END,
 CASE WHEN coalesce(l.gdrive_account_id,'')<>'' THEN coalesce((SELECT g.name FROM gdrive_accounts g WHERE g.id=l.gdrive_account_id),'') ELSE '' END,
 CASE WHEN coalesce(l.remote_account_id,'')<>'' THEN coalesce((SELECT rm.name FROM remote_accounts rm WHERE rm.id=l.remote_account_id),'') ELSE '' END,
 r.status,r.trigger_type,r.started_at,r.completed_at,r.directories_seen,r.files_seen,
 r.series_seen,r.books_seen,r.current_path,r.error,r.cancel_requested,r.created_at
FROM scan_runs r LEFT JOIN libraries l ON l.id=r.library_id`

func (m *Manager) Runs(ctx context.Context, limit int) ([]database.ScanRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := m.store.DB().QueryContext(ctx, scanRunSelect+` ORDER BY r.created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]database.ScanRun, 0)
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

func (m *Manager) Run(ctx context.Context, id string) (database.ScanRun, error) {
	return scanRun(m.store.DB().QueryRowContext(ctx, scanRunSelect+` WHERE r.id=?`, id))
}

func scanRun(row interface{ Scan(...any) error }) (database.ScanRun, error) {
	var run database.ScanRun
	err := row.Scan(
		&run.ID, &run.LibraryID, &run.LibraryName, &run.ProviderType, &run.WebDAVAccountName, &run.GDriveAccountName, &run.RemoteAccountName,
		&run.Status, &run.TriggerType, &run.StartedAt, &run.CompletedAt, &run.DirectoriesSeen, &run.FilesSeen,
		&run.SeriesSeen, &run.BooksSeen, &run.CurrentPath, &run.Error, &run.CancelRequested, &run.CreatedAt,
	)
	return run, err
}

func (m *Manager) worker() {
	defer m.wg.Done()
	for m.ctx.Err() == nil {
		m.mu.Lock()
		if len(m.pending) > 0 {
			item := m.pending[0]
			m.pending[0] = job{}
			m.pending = m.pending[1:]
			m.mu.Unlock()
			m.execute(item)
			continue
		}
		m.mu.Unlock()
		select {
		case <-m.ctx.Done():
			return
		case <-m.notify:
		}
	}
}

func (m *Manager) execute(item job) {
	ctx, cancel := context.WithCancel(m.ctx)
	defer cancel()
	item.progress = NewProgressThrottle[scanProgressSnapshot](m.effectiveProgressInterval(), m.effectiveNow())
	m.mu.Lock()
	m.activeRunID = item.runID
	m.activeStop = cancel
	m.mu.Unlock()

	status, counts, message := m.runJob(ctx, item)
	if status != "success" && item.trigger != unionRefreshTrigger {
		if err := m.discardStaging(item); err != nil {
			m.logger.Error("discard scan staging", "run", item.runID, "error", err)
			message += "; clean staged data: " + err.Error()
		}
	}

	m.enqueueMu.Lock()
	// Leave an interrupted union refresh recoverable at the next startup.
	var finishErr error
	if item.trigger != unionRefreshTrigger || m.ctx.Err() == nil || status != "canceled" {
		finishErr = m.finish(item, status, counts, message)
	}
	m.mu.Lock()
	delete(m.queued, item.library.ID)
	m.activeRunID = ""
	m.activeStop = nil
	m.mu.Unlock()
	if item.trigger != unionRefreshTrigger {
		m.scheduleParentRefresh(item, status)
	}
	m.enqueueMu.Unlock()
	if finishErr != nil {
		m.logger.Error("finish scan job", "run", item.runID, "error", finishErr)
	} else if status == "success" {
		m.logger.Info("scan completed", "run", item.runID, "library", item.library.ID, "trigger", item.trigger,
			"directories", counts.directories, "files", counts.files, "series", counts.series, "books", counts.books)
	}
	_ = item.progress.EmitTerminal(scanProgressSnapshot{counts: counts}, func(s scanProgressSnapshot) error {
		m.notifyProgress(ScanProgressEvent{
			RunID:       item.runID,
			LibraryID:   item.library.ID,
			Trigger:     item.trigger,
			Status:      status,
			Directories: s.counts.directories,
			Files:       s.counts.files,
			Series:      s.counts.series,
			Books:       s.counts.books,
			Terminal:    true,
		})
		return nil
	})
	m.notifyCompleted(item.library.ID, item.runID, item.trigger, status)
}

func (m *Manager) scheduleParentRefresh(item job, status string) {
	if m.ctx.Err() != nil {
		return
	}
	parentID, isSub, err := m.store.UnionParentLibraryID(m.ctx, item.library.ID)
	if err != nil {
		m.logger.Error("look up union parent after scan", "library", item.library.ID, "error", err)
		return
	}
	if isSub && status == "success" && item.trigger != "pipeline" {
		m.deferredUnions[parentID] = true
	}
	if !m.deferredUnions[parentID] {
		return
	}
	parent, err := m.store.LibraryBasic(m.ctx, parentID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !parent.Enabled) {
		delete(m.deferredUnions, parentID)
		return
	}
	if err != nil {
		m.logger.Error("load union after member scan", "library", parentID, "error", err)
		return
	}
	m.mu.Lock()
	siblingsPending := slices.ContainsFunc(parent.UnionLayers, func(layer database.UnionLayer) bool {
		return m.queued[layer.MemberLibraryID] != ""
	})
	m.mu.Unlock()
	if siblingsPending {
		return
	}
	_, err = m.enqueueLibrary(m.ctx, parent, unionRefreshTrigger, true)
	if err == nil || errors.Is(err, ErrAlreadyQueued) {
		delete(m.deferredUnions, parentID)
	} else {
		m.logger.Error("queue union refresh after member scan", "library", parentID, "error", err)
	}
}

func (m *Manager) runJob(ctx context.Context, item job) (string, counters, string) {
	batchTime := time.Now().UTC()
	item.batchTime = batchTime
	now := batchTime.Format(time.RFC3339Nano)
	err := m.writeTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
UPDATE scan_runs SET status='running',started_at=?
WHERE id=? AND status='queued' AND cancel_requested=0
  AND EXISTS (SELECT 1 FROM libraries WHERE id=? AND enabled=1)`, now, item.runID, item.library.ID)
		if err != nil {
			return err
		}
		if affected, _ := result.RowsAffected(); affected == 0 {
			return context.Canceled
		}
		_, err = tx.ExecContext(ctx, `
UPDATE libraries SET last_scan_status='running',last_scan_started_at=?,last_scan_error='' WHERE id=?`, now, item.library.ID)
		return err
	})
	if errors.Is(err, context.Canceled) || ctx.Err() != nil {
		return "canceled", counters{}, "scan canceled before start or library is hidden"
	}
	if err != nil {
		return "failed", counters{}, err.Error()
	}

	startedAt := time.Now()
	provider := item.library.EffectiveProvider()
	m.logger.Info("scan started", "run", item.runID, "library", item.library.ID, "trigger", item.trigger)
	diagnostics.Default().Record(diagnostics.Event{
		Level: diagnostics.LevelInfo, Component: "scanner", Stage: "scan_start",
		Action: "start", CorrelationID: item.runID, Meta: map[string]any{"provider": provider},
	})

	var counts counters
	stage := "scan"
	scanCtx := netlimit.WithLowPriority(ctx)
	if item.trigger == unionRefreshTrigger {
		stage = unionRefreshTrigger
		var stats database.UnionRefreshStats
		stats, err = m.store.RefreshUnionLibrary(ctx, item.library.ID)
		counts.series, counts.books = int64(stats.SeriesCount), int64(stats.BooksCount)
	} else if database.IsRemoteMountProvider(provider) {
		stage = "remote_sync"
		counts, err = m.scanRemoteMount(scanCtx, item)
		if err == nil {
			stage = "fts_drain"
			if drainErr := m.store.DrainSearchFTSDirty(ctx); drainErr != nil && ctx.Err() == nil {
				m.logger.Warn("drain search FTS after remote mount sync failed", "run", item.runID, "library", item.library.ID, "error", drainErr)
				m.store.NotifyBookSearchDirty()
			}
		}
	} else {
		counts, err = m.scan(scanCtx, item)
		if err == nil {
			err = m.flushProgress(ctx, item)
		}
		if err == nil {
			stage = "commit"
			err = database.RetryOnBusyDefault(ctx, func() error {
				return m.store.CommitLibraryScan(ctx, item.library.ID, item.runID)
			})
		}
		if err == nil {
			stage = "fts_drain"
			// Drain search_fts_dirty synchronously with zero locks held before marking the scan completed or emitting SSE.
			if drainErr := m.store.DrainSearchFTSDirty(ctx); drainErr != nil && ctx.Err() == nil {
				m.logger.Warn("drain search FTS after library scan failed", "run", item.runID, "library", item.library.ID, "error", drainErr)
				m.store.NotifyBookSearchDirty()
			}
		}
	}

	event := diagnostics.Event{
		Level: diagnostics.LevelInfo, Component: "scanner", Stage: "scan_done", Action: "success",
		DurationMs: time.Since(startedAt).Milliseconds(), CorrelationID: item.runID,
		Meta: map[string]any{"provider": provider, "directories": counts.directories, "files": counts.files, "series": counts.series, "books": counts.books},
	}
	status, message := "success", ""
	if errors.Is(err, context.Canceled) || (err != nil && ctx.Err() != nil) {
		status, message = "canceled", "scan canceled"
		event.Level, event.Action, event.Code = diagnostics.LevelWarn, "canceled", "CANCELED"
	} else if err != nil {
		status, message = "failed", err.Error()
		event.Level, event.Action, event.Code, event.Detail = diagnostics.LevelError, stage, diagnostics.ClassifyError(err), message
		m.logger.Error("scan failed", "run", item.runID, "library", item.library.ID, "stage", stage, "error", err)
	}
	diagnostics.Default().Record(event)
	return status, counts, message
}

func (m *Manager) scan(ctx context.Context, item job) (counters, error) {
	provider := item.library.EffectiveProvider()
	if database.IsRemoteMountProvider(provider) {
		return m.scanRemoteMount(ctx, item)
	}
	dec, err := m.loadLibraryCryptDecorator(ctx, item.library)
	if err != nil {
		return counters{}, err
	}
	switch provider {
	case database.ProviderLocal:
		return m.scanLocal(ctx, item, dec)
	case database.ProviderWebDAV:
		return m.scanWebDAV(ctx, item, dec)
	case database.ProviderGDrive:
		return m.scanGDrive(ctx, item, dec)
	case database.Provider115:
		return m.scan115(ctx, item, dec)
	case database.ProviderRemoteMA, database.ProviderSuwayomi:
		return m.scanRemoteMount(ctx, item)
	default:
		return counters{}, fmt.Errorf("unsupported library provider %q", provider)
	}
}

func (m *Manager) scanRemoteMount(ctx context.Context, item job) (counters, error) {
	syncer := m.remoteMountSyncer()
	if syncer == nil {
		return counters{}, fmt.Errorf("%w (provider=%s)", ErrRemoteMountSyncerUnavailable, item.library.EffectiveProvider())
	}
	seriesCount, bookCount, err := syncer.SyncRemoteLibrary(ctx, item.library)
	if err != nil {
		return counters{}, err
	}
	return counters{series: int64(seriesCount), books: int64(bookCount)}, nil
}

func (m *Manager) scan115(ctx context.Context, item job, dec *cryptwrap.Decorator) (counters, error) {
	rootInfo, err := m.client.FolderInfo(ctx, item.library.RootCID)
	if err != nil {
		return counters{}, fmt.Errorf("read root folder: %w", err)
	}
	rootName := rootInfo.Name
	if item.library.RootCID == "0" || strings.TrimSpace(rootName) == "" {
		rootName = item.library.Name
	}
	visitedCID := map[string]bool{
		item.library.RootCID: true,
	}
	batchTime := item.effectiveBatchTime()
	queue := []queueDir{{
		CID:          item.library.RootCID,
		Name:         rootName,
		RelativePath: rootName,
		ModifiedAt:   batchTime,
	}}
	var counts counters
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return counts, err
		}
		current := queue[0]
		queue = queue[1:]
		files, err := m.client.ListDirectory(ctx, current.CID)
		if err != nil {
			return counts, fmt.Errorf("list %s: %w", current.RelativePath, err)
		}
		if current.CID == item.library.RootCID && len(files) == 0 {
			// Refuse scan commit on an empty root when books already exist so auth/API glitches cannot wipe the catalog.
			var existingBooks int64
			if err := m.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM books WHERE library_id=?`, item.library.ID).Scan(&existingBooks); err != nil {
				return counts, err
			}
			if existingBooks > 0 {
				return counts, fmt.Errorf("115 library root appears empty (0 entries) while %d books exist in database; refusing to wipe catalog (check 115 account auth or directory status)", existingBooks)
			}
		}
		counts.directories++
		var comics []scannedBookFile
		for _, file := range files {
			if file.IsDir {
				childCID := strings.TrimSpace(file.ID)
				if childCID == "" {
					return counts, fmt.Errorf("list %s: directory %q returned empty cid", current.RelativePath, file.Name)
				}
				if visitedCID[childCID] {
					continue
				}
				visitedCID[childCID] = true
				dirName := file.Name
				if dec != nil {
					decName, derr := dec.DecryptDirSegment(file.Name)
					if derr != nil {
						continue
					}
					dirName = decName
				}
				if hasIgnoredSystemPathSegment(dirName) {
					continue
				}
				queue = append(queue, queueDir{
					CID:          childCID,
					Name:         dirName,
					RelativePath: path.Join(current.RelativePath, dirName),
					ModifiedAt:   file.ModifiedAt,
				})
				continue
			}
			counts.files++
			// Filter only incomplete uploads; keep complete Size==0 files aligned with ingest to avoid dropping history.
			if file.Incomplete {
				continue
			}
			logicalName := file.Name
			plainSize := file.Size
			needCal := false
			if dec != nil {
				meta, derr := dec.DecryptEntryMeta(file.Name, file.Size, false)
				if derr != nil {
					continue
				}
				if hasIgnoredSystemPathSegment(meta.LogicalRelPath) {
					continue
				}
				logicalName = path.Base(meta.LogicalRelPath)
				plainSize = meta.PlainSize
				needCal = meta.NeedSizeCalibration
			} else if hasIgnoredSystemPathSegment(logicalName) {
				continue
			}
			if isComic(logicalName) {
				comics = append(comics, scannedBookFile{
					ID:                  file.ID,
					ParentID:            file.ParentID,
					Name:                logicalName,
					Size:                plainSize,
					RawSize:             file.Size,
					NeedSizeCalibration: needCal,
					PickCode:            file.PickCode,
					SHA1:                file.SHA1,
					CreatedAt:           file.CreatedAt,
					ModifiedAt:          file.ModifiedAt,
				})
			}
		}
		if err := m.persistDirComics(ctx, item, current, comics, &counts); err != nil {
			return counts, err
		}
	}
	return counts, nil
}

// readLocalScanFS isolates blocking local/SMB directory reads behind a bounded
// concurrency slot with zero scanner lock or database state ownership so context
// cancellation releases promptly without accumulating stuck readers.
func readLocalScanFS[T any](ctx context.Context, slot chan struct{}, read func() (T, error)) (T, error) {
	var zero T
	select {
	case slot <- struct{}{}:
	case <-ctx.Done():
		return zero, ctx.Err()
	}
	type result struct {
		value T
		err   error
	}
	done := make(chan result, 1)
	go func() {
		defer func() { <-slot }()
		if err := ctx.Err(); err != nil {
			done <- result{err: err}
			return
		}
		value, err := read()
		done <- result{value, err}
	}()
	select {
	case <-ctx.Done():
		return zero, ctx.Err()
	case res := <-done:
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		return res.value, res.err
	}
}

func (m *Manager) scanLocal(ctx context.Context, item job, dec *cryptwrap.Decorator) (counters, error) {
	type localRoot struct{ clean, resolved string }
	root, err := readLocalScanFS(ctx, m.localIOSlot, func() (localRoot, error) {
		clean, err := localfs.CleanRoot(item.library.RootPath)
		if err != nil {
			return localRoot{}, err
		}
		resolved, err := filepath.EvalSymlinks(clean)
		if err != nil || resolved == "" {
			resolved = clean
		}
		return localRoot{clean, resolved}, nil
	})
	if err != nil {
		return counters{}, fmt.Errorf("local library root: %w", err)
	}
	rootClean, rootResolved := root.clean, root.resolved
	rootName := path.Base(strings.ReplaceAll(rootClean, "\\", "/"))
	if localfs.IsDocumentRoot(rootClean) || rootName == "" || rootName == "/" || rootName == "." {
		rootName = item.library.Name
	}
	visitedReal := map[string]bool{
		rootClean:    true,
		rootResolved: true,
	}
	batchTime := item.effectiveBatchTime()
	queue := []queueDir{{
		CID:          ".",
		Name:         rootName,
		RelativePath: rootName,
		ModifiedAt:   batchTime,
		RealKey:      rootResolved,
	}}
	var counts counters
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return counts, err
		}
		current := queue[0]
		queue = queue[1:]
		entries, err := readLocalScanFS(ctx, m.localIOSlot, func() ([]localfs.Entry, error) {
			return localfs.ListDirectory(rootClean, current.CID)
		})
		if err != nil {
			return counts, fmt.Errorf("list %s: %w", current.RelativePath, err)
		}
		if current.CID == "." && len(entries) == 0 {
			// Refuse scan commit on an empty local/SMB root when books already exist to protect against unmounted shares wiping history.
			var existingBooks int64
			if err := m.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM books WHERE library_id=?`, item.library.ID).Scan(&existingBooks); err != nil {
				return counts, err
			}
			if existingBooks > 0 {
				return counts, fmt.Errorf("local library root appears empty (0 entries) while %d books exist in database; refusing to wipe catalog (check source availability or directory permission)", existingBooks)
			}
		}
		counts.directories++
		var comics []scannedBookFile
		for _, entry := range entries {
			if entry.IsDir {
				realKey := entry.RealDirKey
				if realKey == "" && current.RealKey != "" {
					realKey = filepath.Join(current.RealKey, entry.Name)
				}
				if realKey != "" {
					if visitedReal[realKey] {
						continue
					}
					visitedReal[realKey] = true
				}
				dirName := entry.Name
				relPath := path.Join(current.RelativePath, entry.Name)
				if dec != nil {
					meta, derr := dec.DecryptEntryMeta(entry.RelPath, 0, true)
					if derr != nil {
						continue
					}
					if hasIgnoredSystemPathSegment(meta.LogicalRelPath) {
						continue
					}
					dirName = path.Base(meta.LogicalRelPath)
					relPath = path.Join(rootName, meta.LogicalRelPath)
				} else if hasIgnoredSystemPathSegment(entry.RelPath) {
					continue
				}
				queue = append(queue, queueDir{
					CID:          entry.RelPath,
					Name:         dirName,
					RelativePath: relPath,
					ModifiedAt:   entry.ModifiedAt,
					RealKey:      realKey,
				})
				continue
			}
			counts.files++
			logicalName := entry.Name
			plainSize := entry.Size
			needCal := false
			if dec != nil {
				meta, derr := dec.DecryptEntryMeta(entry.RelPath, entry.Size, false)
				if derr != nil {
					continue
				}
				if hasIgnoredSystemPathSegment(meta.LogicalRelPath) {
					continue
				}
				logicalName = path.Base(meta.LogicalRelPath)
				plainSize = meta.PlainSize
				needCal = meta.NeedSizeCalibration
			} else if hasIgnoredSystemPathSegment(entry.RelPath) {
				continue
			}
			if isComic(logicalName) {
				comics = append(comics, scannedBookFile{
					ID:                  entry.RelPath,
					ParentID:            current.CID,
					Name:                logicalName,
					Size:                plainSize,
					RawSize:             entry.Size,
					NeedSizeCalibration: needCal,
					CreatedAt:           entry.ModifiedAt,
					ModifiedAt:          entry.ModifiedAt,
				})
			}
		}
		if err := m.persistDirComics(ctx, item, current, comics, &counts); err != nil {
			return counts, err
		}
	}
	return counts, nil
}

func (m *Manager) scanWebDAV(ctx context.Context, item job, dec *cryptwrap.Decorator) (counters, error) {
	if m.webdav == nil {
		m.webdav = webdav.NewManager()
	}
	account, err := m.store.WebDAVAccountSecret(ctx, item.library.WebDAVAccountID)
	if err != nil {
		return counters{}, fmt.Errorf("load WebDAV account: %w", err)
	}
	rootRemote := webdav.CleanRemotePath(item.library.RootPath)
	rootName := path.Base(rootRemote)
	if rootName == "" || rootName == "/" || rootName == "." {
		rootName = item.library.Name
	}
	batchTime := item.effectiveBatchTime()
	queue := []queueDir{{
		CID:          ".",
		Name:         rootName,
		RelativePath: rootName,
		ModifiedAt:   batchTime,
	}}
	var counts counters
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return counts, err
		}
		current := queue[0]
		queue = queue[1:]
		targetRemote := webdav.JoinRemotePath(rootRemote, current.CID)
		entries, err := m.webdav.ListDirectory(ctx, account, targetRemote, rootRemote)
		if err != nil {
			return counts, fmt.Errorf("list %s: %w", current.RelativePath, err)
		}
		if current.CID == "." && len(entries) == 0 {
			// Refuse scan commit on an empty WebDAV root when books already exist to protect against upstream outages wiping history.
			var existingBooks int64
			if err := m.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM books WHERE library_id=?`, item.library.ID).Scan(&existingBooks); err != nil {
				return counts, err
			}
			if existingBooks > 0 {
				return counts, fmt.Errorf("WebDAV library root appears empty (0 entries) while %d books exist in database; refusing to wipe catalog (check WebDAV source availability)", existingBooks)
			}
		}
		counts.directories++
		var comics []scannedBookFile
		for _, entry := range entries {
			if entry.IsDir {
				dirName := entry.Name
				relPath := path.Join(current.RelativePath, entry.Name)
				if dec != nil {
					meta, derr := dec.DecryptEntryMeta(entry.RelPath, 0, true)
					if derr != nil {
						continue
					}
					if hasIgnoredSystemPathSegment(meta.LogicalRelPath) {
						continue
					}
					dirName = path.Base(meta.LogicalRelPath)
					relPath = path.Join(rootName, meta.LogicalRelPath)
				} else if hasIgnoredSystemPathSegment(entry.RelPath) {
					continue
				}
				queue = append(queue, queueDir{
					CID:          entry.RelPath,
					Name:         dirName,
					RelativePath: relPath,
					ModifiedAt:   entry.ModifiedAt,
				})
				continue
			}
			counts.files++
			logicalName := entry.Name
			plainSize := entry.Size
			needCal := false
			if dec != nil {
				meta, derr := dec.DecryptEntryMeta(entry.RelPath, entry.Size, false)
				if derr != nil {
					continue
				}
				if hasIgnoredSystemPathSegment(meta.LogicalRelPath) {
					continue
				}
				logicalName = path.Base(meta.LogicalRelPath)
				plainSize = meta.PlainSize
				needCal = meta.NeedSizeCalibration
			} else if hasIgnoredSystemPathSegment(entry.RelPath) {
				continue
			}
			if isComic(logicalName) {
				comics = append(comics, scannedBookFile{
					ID:                  entry.RelPath,
					ParentID:            current.CID,
					Name:                logicalName,
					Size:                plainSize,
					RawSize:             entry.Size,
					NeedSizeCalibration: needCal,
					SHA1:                entry.ETag,
					CreatedAt:           entry.ModifiedAt,
					ModifiedAt:          entry.ModifiedAt,
				})
			}
		}
		if err := m.persistDirComics(ctx, item, current, comics, &counts); err != nil {
			return counts, err
		}
	}
	return counts, nil
}

func (m *Manager) persistDirComics(
	ctx context.Context,
	item job,
	current queueDir,
	comics []scannedBookFile,
	counts *counters,
) error {
	if len(comics) > 0 {
		slices.SortFunc(comics, func(a, b scannedBookFile) int {
			if natsort.Less(a.Name, b.Name) {
				return -1
			}
			if natsort.Less(b.Name, a.Name) {
				return 1
			}
			return strings.Compare(a.ID, b.ID)
		})
		_, relativeDir, _ := strings.Cut(current.RelativePath, "/")
		if item.library.OneShot || matchesOneshotsDirectory(relativeDir, item.library.OneshotsDirectory) {
			if err := m.saveOneShots(ctx, item, current, comics); err != nil {
				return err
			}
			counts.series += int64(len(comics))
			counts.books += int64(len(comics))
		} else {
			if err := m.saveSeries(ctx, item, current, comics); err != nil {
				return err
			}
			counts.series++
			counts.books += int64(len(comics))
		}
	}
	return m.reportProgress(ctx, item, current.RelativePath, *counts)
}

func (m *Manager) reportProgress(ctx context.Context, item job, currentPath string, counts counters) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	snap := scanProgressSnapshot{currentPath: currentPath, counts: counts}
	if item.progress == nil {
		return m.emitRunningProgress(ctx, item, snap)
	}
	_, err := item.progress.Emit(snap, func(s scanProgressSnapshot) error {
		return m.emitRunningProgress(ctx, item, s)
	})
	return err
}

func (m *Manager) flushProgress(ctx context.Context, item job) error {
	if item.progress == nil {
		return nil
	}
	_, err := item.progress.Flush(func(s scanProgressSnapshot) error {
		return m.emitRunningProgress(ctx, item, s)
	})
	return err
}

func (m *Manager) emitRunningProgress(ctx context.Context, item job, snap scanProgressSnapshot) error {
	if err := m.updateProgress(ctx, item.runID, snap.currentPath, snap.counts); err != nil {
		return err
	}
	m.notifyProgress(ScanProgressEvent{
		RunID:       item.runID,
		LibraryID:   item.library.ID,
		Trigger:     item.trigger,
		Status:      "running",
		CurrentPath: snap.currentPath,
		Directories: snap.counts.directories,
		Files:       snap.counts.files,
		Series:      snap.counts.series,
		Books:       snap.counts.books,
		Terminal:    false,
	})
	return nil
}

func (m *Manager) saveSeries(
	ctx context.Context,
	item job,
	dir queueDir,
	files []scannedBookFile,
) error {
	return m.saveScannedSeries(ctx, item, scannedSeries{
		ID:           id.NewTSID(),
		CID:          dir.CID,
		Name:         dir.Name,
		RelativePath: dir.RelativePath,
		ModifiedAt:   dir.ModifiedAt,
		OneShot:      false,
		ParentCID:    dir.CID,
		Files:        files,
	})
}

func matchesOneshotsDirectory(relDir, configuredDir string) bool {
	configuredDir = strings.TrimSpace(configuredDir)
	if configuredDir == "" {
		return false
	}
	relDir = strings.ReplaceAll(relDir, "\\", "/")
	for _, segment := range strings.Split(relDir, "/") {
		if strings.EqualFold(segment, configuredDir) {
			return true
		}
	}
	return false
}

func (m *Manager) saveOneShots(
	ctx context.Context,
	item job,
	dir queueDir,
	files []scannedBookFile,
) error {
	return m.writeTx(ctx, func(tx *sql.Tx) error {
		for _, file := range files {
			if err := m.saveScannedSeriesTx(ctx, tx, item, oneShotSeries(item, dir, file)); err != nil {
				return err
			}
		}
		return nil
	})
}

func oneShotSeries(item job, dir queueDir, file scannedBookFile) scannedSeries {
	return scannedSeries{
		ID:           id.NewTSID(),
		CID:          id.OneShotCID(file.ID),
		Name:         database.StripArchiveExt(file.Name),
		RelativePath: path.Join(dir.RelativePath, file.Name),
		ModifiedAt:   file.ModifiedAt,
		OneShot:      true,
		ParentCID:    dir.CID,
		Files:        []scannedBookFile{file},
	}
}

type scannedSeries struct {
	ID           string
	CID          string
	Name         string
	RelativePath string
	ModifiedAt   time.Time
	OneShot      bool
	ParentCID    string
	Files        []scannedBookFile
}

func (m *Manager) saveScannedSeries(
	ctx context.Context,
	item job,
	series scannedSeries,
) error {
	return m.writeTx(ctx, func(tx *sql.Tx) error {
		return m.saveScannedSeriesTx(ctx, tx, item, series)
	})
}

func nullableTimestampString(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

func (m *Manager) saveScannedSeriesTx(
	ctx context.Context,
	tx *sql.Tx,
	item job,
	series scannedSeries,
) error {
	batchTime := item.effectiveBatchTime()
	now := database.FormatBatchMillis(batchTime)
	modified := nullableTimestampString(database.SanitizeFileTime(series.ModifiedAt, batchTime))
	var stagedSeriesID string
	err := tx.QueryRowContext(ctx, `
INSERT INTO scan_series_staging(
 run_id,id,library_id,cid,name,relative_path,one_shot,file_modified_at,created_at,updated_at
) VALUES(?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(run_id,library_id,cid) DO UPDATE SET
 name=excluded.name,relative_path=excluded.relative_path,one_shot=excluded.one_shot,
 file_modified_at=excluded.file_modified_at,updated_at=excluded.updated_at
RETURNING id`,
		item.runID, series.ID, item.library.ID, series.CID, series.Name, series.RelativePath,
		series.OneShot, modified, now, now).Scan(&stagedSeriesID)
	if err != nil {
		return err
	}
	series.ID = stagedSeriesID
	for index, file := range series.Files {
		bookID := id.NewTSID()
		fileCreated := nullableTimestampString(database.SanitizeFileTime(file.CreatedAt, batchTime))
		fileModified := nullableTimestampString(database.SanitizeFileTime(file.ModifiedAt, batchTime))
		_, err = tx.ExecContext(ctx, `
INSERT INTO scan_books_staging(
 run_id,id,series_id,library_id,file_id,parent_cid,name,size,raw_size,need_size_calibration,resource_key,pick_code,sha1,
 file_created_at,file_modified_at,number_sort,created_at,updated_at
) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(run_id,library_id,file_id) DO UPDATE SET
 series_id=excluded.series_id,parent_cid=excluded.parent_cid,
 name=excluded.name,size=excluded.size,raw_size=excluded.raw_size,
 need_size_calibration=excluded.need_size_calibration,resource_key=excluded.resource_key,
 pick_code=excluded.pick_code,sha1=excluded.sha1,
 file_created_at=excluded.file_created_at,file_modified_at=excluded.file_modified_at,
 number_sort=excluded.number_sort,updated_at=excluded.updated_at`,
			item.runID, bookID, series.ID, item.library.ID, file.ID, series.ParentCID,
			file.Name, file.Size, file.RawSize, file.NeedSizeCalibration, file.ResourceKey, file.PickCode, file.SHA1,
			fileCreated, fileModified,
			float64(index+1), now, now)
		if err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) updateProgress(ctx context.Context, runID, currentPath string, counts counters) error {
	return database.RetryOnBusyDefault(ctx, func() error {
		result, err := m.store.DB().ExecContext(ctx, `
UPDATE scan_runs SET directories_seen=?,files_seen=?,series_seen=?,books_seen=?,current_path=?
WHERE id=? AND cancel_requested=0`,
			counts.directories, counts.files, counts.series, counts.books, currentPath, runID)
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

func (m *Manager) writeTx(ctx context.Context, write func(*sql.Tx) error) error {
	return database.RetryOnBusyDefault(ctx, func() error {
		return m.store.WithTx(ctx, write)
	})
}

func (m *Manager) discardStaging(item job) error {
	return m.writeTx(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM scan_books_staging WHERE run_id=?`, item.runID); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM scan_series_staging WHERE run_id=?`, item.runID)
		return err
	})
}

func (m *Manager) finish(item job, status string, counts counters, message string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	ctx := context.Background()
	return m.writeTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
UPDATE scan_runs SET status=?,completed_at=?,directories_seen=?,files_seen=?,series_seen=?,
 books_seen=?,error=? WHERE id=?`,
			status, now, counts.directories, counts.files, counts.series, counts.books, message, item.runID)
		if err != nil {
			return err
		}
		if affected, _ := result.RowsAffected(); affected == 0 {
			return nil
		}
		_, err = tx.ExecContext(ctx, `
UPDATE libraries SET last_scan_status=?,last_scan_completed_at=?,last_scan_error=? WHERE id=?`,
			status, now, message, item.library.ID)
		return err
	})
}

func isComic(name string) bool {
	name = strings.ToLower(name)
	if strings.HasSuffix(name, ".cbz") || strings.HasSuffix(name, ".zip") || strings.HasSuffix(name, ".pdf") || strings.HasSuffix(name, ".epub") {
		return true
	}
	if !strings.HasSuffix(name, ".cbr") && !strings.HasSuffix(name, ".rar") {
		return false
	}
	return !isSecondaryRARVolume(name)
}

func isSecondaryRARVolume(name string) bool {
	extension := path.Ext(name)
	stem := strings.TrimSuffix(name, extension)
	index := strings.LastIndex(stem, ".part")
	if index < 0 {
		return false
	}
	number := strings.TrimPrefix(stem[index:], ".part")
	if number == "" {
		return false
	}
	volume, err := strconv.Atoi(number)
	return err == nil && volume > 1
}

func randomID() string {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(value[:])
}
