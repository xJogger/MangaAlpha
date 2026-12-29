package pipeline

// INVARIANT(§2.9, §5.13)

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	"github.com/xJogger/fake-komga-115/internal/providercap"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
)

var (
	ErrAlreadyQueued = errors.New("a pipeline job is already queued or running for this library")
	ErrLibraryHidden = errors.New("library is disabled")
)

// SweepOptions explicitly configures a manual one-click sweep pipeline run,
// completely decoupled from library_schedules.
type SweepOptions struct {
	Trigger              string
	ScanMemberLibraryIDs []string
	AutoScrape           bool
	ExtractLocalCover    bool
	ExtractRemoteCover   bool
	RemoteCoverLimit     int // -1 = unlimited, 1..10000 = per-run remote cap
}

type pipelineJob struct {
	runID     string
	libraryID string
	sweep     *SweepOptions
}

type Manager struct {
	store    *database.Store
	scanner  *scanner.Manager
	bangumi  *bangumi.Service
	covers   *thumbnail.BatchManager
	logger   *slog.Logger
	metadata atomic.Pointer[extmeta.Manager]

	nowFunc      func() time.Time
	pollInterval time.Duration

	ctx    context.Context
	cancel context.CancelFunc
	jobs   chan pipelineJob
	wg     sync.WaitGroup
	stop   sync.Once

	mu                sync.Mutex
	closed            bool
	schedulerStarted  bool
	queued            map[string]string
	activeRunID       string
	activeStop        context.CancelFunc
	activeChildCancel func()
}

func New(
	store *database.Store,
	scanMgr *scanner.Manager,
	bgmSvc *bangumi.Service,
	coverMgr *thumbnail.BatchManager,
	logger *slog.Logger,
) *Manager {
	return newManager(store, scanMgr, bgmSvc, coverMgr, logger, true)
}

// NewDeferred constructs a pipeline Manager without starting its periodic
// scheduler loop until StartScheduler is called, allowing callers to gate
// scheduled library runs behind UpgradeMaintenanceGate.
func NewDeferred(
	store *database.Store,
	scanMgr *scanner.Manager,
	bgmSvc *bangumi.Service,
	coverMgr *thumbnail.BatchManager,
	logger *slog.Logger,
) *Manager {
	return newManager(store, scanMgr, bgmSvc, coverMgr, logger, false)
}

func newManager(
	store *database.Store,
	scanMgr *scanner.Manager,
	bgmSvc *bangumi.Service,
	coverMgr *thumbnail.BatchManager,
	logger *slog.Logger,
	startScheduler bool,
) *Manager {
	ctx, cancel := context.WithCancel(context.Background())
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, _ = store.DB().ExecContext(ctx, `
UPDATE pipeline_runs SET status='failed',completed_at=?,
 error='service restarted before pipeline completed'
WHERE status IN ('queued','running')`, now)

	m := &Manager{
		store:        store,
		scanner:      scanMgr,
		bangumi:      bgmSvc,
		covers:       coverMgr,
		logger:       logger,
		nowFunc:      time.Now,
		pollInterval: 250 * time.Millisecond,
		ctx:          ctx,
		cancel:       cancel,
		jobs:         make(chan pipelineJob, 64),
		queued:       make(map[string]string),
	}
	m.wg.Add(1)
	go m.worker()
	if startScheduler {
		m.StartScheduler()
	}
	return m
}

// StartScheduler launches the periodic library schedule loop at most once.
// Safe to call concurrently with Close; returns without starting if closed.
func (m *Manager) StartScheduler() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.closed || m.schedulerStarted || m.ctx.Err() != nil {
		m.mu.Unlock()
		return
	}
	m.schedulerStarted = true
	m.wg.Add(1)
	m.mu.Unlock()
	go m.scheduler()
}

// SchedulerStarted reports whether StartScheduler has launched the periodic
// library schedule loop.
func (m *Manager) SchedulerStarted() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.schedulerStarted
}

func (m *Manager) SetMetadataManager(meta *extmeta.Manager) {
	m.metadata.Store(meta)
}

// Stop cancels queued and active work. Close waits for it to finish.
func (m *Manager) Stop() {
	m.cancel()
}

func (m *Manager) Close() {
	m.stop.Do(func() {
		m.cancel()
		m.mu.Lock()
		m.closed = true
		stop := m.activeStop
		childCancel := m.activeChildCancel
		m.mu.Unlock()
		if childCancel != nil {
			childCancel()
		}
		if stop != nil {
			stop()
		}
		m.wg.Wait()
		m.cancelQueuedRunsOnShutdown()
	})
}

func (m *Manager) cancelQueuedRunsOnShutdown() {
	for {
		select {
		case <-m.jobs:
		default:
			goto drained
		}
	}
drained:
	m.mu.Lock()
	runIDs := make([]string, 0, len(m.queued))
	for libID, runID := range m.queued {
		if runID != "" {
			runIDs = append(runIDs, runID)
		}
		delete(m.queued, libID)
	}
	m.mu.Unlock()
	if m.store == nil || len(runIDs) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, runID := range runIDs {
		_, _ = m.store.DB().ExecContext(ctx, `
UPDATE pipeline_runs
SET status='canceled',completed_at=?,error='service stopped before pipeline started'
WHERE id=? AND status='queued'`, now, runID)
	}
}

func (m *Manager) Start(ctx context.Context, libraryID, trigger string) (database.PipelineRun, error) {
	if strings.TrimSpace(trigger) == "" {
		trigger = "manual"
	}
	return m.enqueue(ctx, libraryID, trigger, nil)
}

func (m *Manager) StartSweep(ctx context.Context, libraryID string, opts SweepOptions) (database.PipelineRun, error) {
	limit, err := database.ValidateSweepRemoteCoverLimit(opts.ExtractRemoteCover, opts.RemoteCoverLimit)
	if err != nil {
		return database.PipelineRun{}, err
	}
	trigger := strings.TrimSpace(opts.Trigger)
	if trigger == "" {
		trigger = "sweep"
	}
	optsCopy := opts
	optsCopy.Trigger = trigger
	optsCopy.RemoteCoverLimit = limit
	if len(opts.ScanMemberLibraryIDs) > 0 {
		optsCopy.ScanMemberLibraryIDs = append([]string(nil), opts.ScanMemberLibraryIDs...)
	} else {
		optsCopy.ScanMemberLibraryIDs = nil
	}
	return m.enqueue(ctx, libraryID, trigger, &optsCopy)
}

func (m *Manager) enqueue(ctx context.Context, libraryID, trigger string, sweep *SweepOptions) (database.PipelineRun, error) {
	lib, err := m.store.LibraryBasic(ctx, libraryID)
	if err != nil {
		return database.PipelineRun{}, err
	}
	if !lib.Enabled {
		return database.PipelineRun{}, ErrLibraryHidden
	}
	m.mu.Lock()
	if _, exists := m.queued[libraryID]; exists {
		m.mu.Unlock()
		return database.PipelineRun{}, ErrAlreadyQueued
	}
	runID := randomPipelineID()
	m.queued[libraryID] = runID
	m.mu.Unlock()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := m.store.DB().ExecContext(ctx, `
INSERT INTO pipeline_runs(id,library_id,trigger_type,status,stage,created_at)
VALUES(?,?,?,'queued','queued',?)`, runID, libraryID, trigger, now); err != nil {
		m.releaseQueued(libraryID)
		return database.PipelineRun{}, err
	}
	run, err := m.store.PipelineRunByID(ctx, runID)
	if err != nil {
		m.abortUnqueuedRun(libraryID, runID, err)
		return database.PipelineRun{}, err
	}
	select {
	case m.jobs <- pipelineJob{runID: runID, libraryID: libraryID, sweep: sweep}:
		return run, nil
	case <-ctx.Done():
		m.abortUnqueuedRun(libraryID, runID, ctx.Err())
		return database.PipelineRun{}, ctx.Err()
	case <-m.ctx.Done():
		m.abortUnqueuedRun(libraryID, runID, context.Canceled)
		return database.PipelineRun{}, context.Canceled
	}
}

func (m *Manager) abortUnqueuedRun(libraryID, runID string, reason error) {
	m.releaseQueued(libraryID)
	if m.store == nil || runID == "" {
		return
	}
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	msg := "pipeline enqueue canceled"
	if reason != nil {
		msg = reason.Error()
	}
	_, _ = m.store.DB().ExecContext(cleanupCtx, `
UPDATE pipeline_runs
SET status='canceled',completed_at=?,error=?
WHERE id=? AND status='queued'`, now, msg, runID)
}

func (m *Manager) Cancel(ctx context.Context, runID string) error {
	res, err := m.store.DB().ExecContext(ctx, `
UPDATE pipeline_runs SET cancel_requested=1
WHERE id=? AND status IN ('queued','running')`, strings.TrimSpace(runID))
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return sql.ErrNoRows
	}
	m.mu.Lock()
	var stop context.CancelFunc
	var childCancel func()
	if m.activeRunID == runID {
		stop = m.activeStop
		childCancel = m.activeChildCancel
	}
	m.mu.Unlock()
	if childCancel != nil {
		childCancel()
	}
	if stop != nil {
		stop()
	}
	return nil
}

func (m *Manager) CancelLibrary(ctx context.Context, libraryID string) {
	rows, err := m.store.DB().QueryContext(ctx,
		`SELECT id FROM pipeline_runs WHERE library_id=? AND status IN ('queued','running')`, libraryID)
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

func (m *Manager) Runs(ctx context.Context, limit int) ([]database.PipelineRun, error) {
	return m.store.PipelineRuns(ctx, limit)
}

func (m *Manager) Run(ctx context.Context, runID string) (database.PipelineRun, error) {
	return m.store.PipelineRunByID(ctx, runID)
}

func (m *Manager) worker() {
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

func (m *Manager) scheduler() {
	defer m.wg.Done()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-ticker.C:
			m.CheckSchedulesOnce(m.ctx)
		}
	}
}

// ScheduleSlotDue evaluates whether a library schedule should fire at `now` (in server local time).
func ScheduleSlotDue(sched database.LibrarySchedule, now time.Time) (string, bool) {
	if !sched.Enabled {
		return "", false
	}
	local := now.Local()
	parts := strings.Split(strings.TrimSpace(sched.TimeOfDay), ":")
	if len(parts) != 2 {
		return "", false
	}
	hour, err1 := strconv.Atoi(parts[0])
	minute, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return "", false
	}
	freq := strings.ToLower(strings.TrimSpace(sched.Frequency))
	if freq == "weekly" && int(local.Weekday()) != sched.Weekday {
		return "", false
	}
	target := time.Date(local.Year(), local.Month(), local.Day(), hour, minute, 0, 0, local.Location())
	delta := local.Sub(target)
	if delta < 0 || delta >= 10*time.Minute {
		return "", false
	}
	var slotKey string
	if freq == "weekly" {
		slotKey = fmt.Sprintf("%s-w%d@%02d:%02d", local.Format("2006-01-02"), sched.Weekday, hour, minute)
	} else {
		slotKey = fmt.Sprintf("%s@%02d:%02d", local.Format("2006-01-02"), hour, minute)
	}
	if sched.LastSlotKey == slotKey {
		return "", false
	}
	return slotKey, true
}

func (m *Manager) CheckSchedulesOnce(ctx context.Context) {
	schedules, err := m.store.LibrarySchedules(ctx)
	if err != nil {
		if m.logger != nil {
			m.logger.Error("load library schedules", "error", err)
		}
		return
	}
	now := m.nowFunc()
	for _, sched := range schedules {
		slotKey, due := ScheduleSlotDue(sched, now)
		if !due {
			continue
		}
		if !m.store.IsLibraryEnabled(ctx, sched.LibraryID) {
			continue
		}
		enqueueCtx, enqueueCancel := context.WithTimeout(ctx, 2*time.Second)
		_, err := m.Start(enqueueCtx, sched.LibraryID, "scheduled")
		enqueueCancel()
		if err != nil {
			if !errors.Is(err, ErrAlreadyQueued) && m.logger != nil {
				m.logger.Error("trigger scheduled pipeline", "library", sched.LibraryID, "error", err)
			}
			continue
		}
		_ = m.store.MarkScheduleSlotTriggered(ctx, sched.LibraryID, slotKey)
	}
}

func (m *Manager) setChildCancel(fn func()) {
	m.mu.Lock()
	m.activeChildCancel = fn
	m.mu.Unlock()
}

func (m *Manager) execute(item pipelineJob) {
	ctx, cancel := context.WithCancel(m.ctx)
	m.mu.Lock()
	m.activeRunID = item.runID
	m.activeStop = cancel
	m.activeChildCancel = nil
	m.mu.Unlock()

	defer func() {
		cancel()
		m.mu.Lock()
		delete(m.queued, item.libraryID)
		m.activeRunID = ""
		m.activeStop = nil
		m.activeChildCancel = nil
		m.mu.Unlock()
	}()

	run, err := m.store.PipelineRunByID(ctx, item.runID)
	if err != nil {
		return
	}
	if run.CancelRequested {
		m.finish(item.runID, "canceled", "queued", run.ScanRunIDs, "", "", "任务启动前已取消", "pipeline canceled")
		return
	}
	lib, err := m.store.LibraryBasic(ctx, item.libraryID)
	if err != nil || !lib.Enabled {
		msg := "library is disabled"
		if err != nil {
			msg = err.Error()
		}
		m.finish(item.runID, "canceled", "queued", run.ScanRunIDs, "", "", "", msg)
		return
	}
	var (
		sched         database.LibrarySchedule
		scanMemberIDs []string
		autoScrape    bool
	)
	if item.sweep != nil {
		scanMemberIDs = item.sweep.ScanMemberLibraryIDs
		autoScrape = item.sweep.AutoScrape
	} else {
		sched, err = m.store.LibrarySchedule(ctx, item.libraryID)
		if err != nil {
			sched = database.DefaultLibrarySchedule(item.libraryID)
		}
		scanMemberIDs = sched.ScanMemberLibraryIDs
		autoScrape = sched.AutoBangumi
	}

	startedAt := time.Now().UTC().Format(time.RFC3339Nano)
	_, _ = m.store.DB().ExecContext(ctx,
		`UPDATE pipeline_runs SET status='running',stage='scan',started_at=? WHERE id=?`,
		startedAt, item.runID)

	var (
		scanRunIDs   []string
		bgmRunID     string
		coverRunID   string
		summaryParts []string
		hasPartial   bool
	)

	// Stage 1: Scan (physical library or selected sub-libraries of a union library)
	if lib.IsUnion() {
		selected := scanMemberIDs
		validMember := map[string]bool{}
		for _, layer := range lib.UnionLayers {
			validMember[layer.MemberLibraryID] = true
		}
		scannedMembers := 0
		for _, memberID := range selected {
			if !validMember[memberID] || !m.store.IsLibraryEnabled(ctx, memberID) {
				continue
			}
			m.updateProgress(item.runID, "scan", scanRunIDs, bgmRunID, coverRunID, strings.Join(summaryParts, "；"))
			attached := false
			sRun, sErr := m.runAndWaitScan(ctx, memberID, func(runID string) {
				attached = true
				scanRunIDs = append(scanRunIDs, runID)
				m.updateProgress(item.runID, "scan", scanRunIDs, bgmRunID, coverRunID, strings.Join(summaryParts, "；"))
			})
			if !attached && sRun.ID != "" {
				scanRunIDs = append(scanRunIDs, sRun.ID)
			}
			if sErr != nil {
				if errors.Is(sErr, context.Canceled) || ctx.Err() != nil {
					m.finish(item.runID, "canceled", "scan", scanRunIDs, bgmRunID, coverRunID, strings.Join(summaryParts, "；"), "pipeline canceled during scan")
					return
				}
				m.finish(item.runID, "failed", "scan", scanRunIDs, bgmRunID, coverRunID, strings.Join(summaryParts, "；"), sErr.Error())
				return
			}
			scannedMembers++
		}
		if scannedMembers > 0 {
			summaryParts = append(summaryParts, fmt.Sprintf("扫描 %d 个子库完成", scannedMembers))
		} else {
			summaryParts = append(summaryParts, "未勾选扫子库，直接刷新联合库")
		}

		// Stage 2 (union): Refresh materialized union library
		m.updateProgress(item.runID, "union_refresh", scanRunIDs, bgmRunID, coverRunID, strings.Join(summaryParts, "；"))
		uRun, uErr := m.runAndWaitUnionRefresh(ctx, lib.ID)
		if uErr != nil {
			status := "failed"
			if errors.Is(uErr, context.Canceled) || ctx.Err() != nil {
				status = "canceled"
			}
			m.finish(item.runID, status, "union_refresh", scanRunIDs, bgmRunID, coverRunID, strings.Join(summaryParts, "；"), uErr.Error())
			return
		}
		summaryParts = append(summaryParts, fmt.Sprintf("联合库合并 %d 部/%d 册", uRun.SeriesSeen, uRun.BooksSeen))
	} else {
		// Physical library scan
		attached := false
		sRun, sErr := m.runAndWaitScan(ctx, lib.ID, func(runID string) {
			attached = true
			scanRunIDs = append(scanRunIDs, runID)
			m.updateProgress(item.runID, "scan", scanRunIDs, bgmRunID, coverRunID, strings.Join(summaryParts, "；"))
		})
		if !attached && sRun.ID != "" {
			scanRunIDs = append(scanRunIDs, sRun.ID)
		}
		if sErr != nil {
			if errors.Is(sErr, context.Canceled) || ctx.Err() != nil {
				m.finish(item.runID, "canceled", "scan", scanRunIDs, bgmRunID, coverRunID, strings.Join(summaryParts, "；"), "pipeline canceled during scan")
				return
			}
			m.finish(item.runID, "failed", "scan", scanRunIDs, bgmRunID, coverRunID, strings.Join(summaryParts, "；"), sErr.Error())
			return
		}
		summaryParts = append(summaryParts, fmt.Sprintf("扫库完成（%d 部/%d 册）", sRun.SeriesSeen, sRun.BooksSeen))

		if m.finishUnionMemberPostScan(ctx, item.runID, lib.ID, scanRunIDs, bgmRunID, coverRunID, summaryParts) {
			return
		}
	}

	if ctx.Err() != nil {
		m.finish(item.runID, "canceled", "scan", scanRunIDs, bgmRunID, coverRunID, strings.Join(summaryParts, "；"), "pipeline canceled")
		return
	}

	// Stage 3: Offline incremental scrape (never early-returns or blocks Stage 4 cover extraction when offline index is absent).
	// Same-family remote_ma libraries mirror upstream metadata and skip local batch scrape by default; suwayomi stays eligible.
	if autoScrape && !lib.Caps().DefaultAutoScrapeEnabled {
		summaryParts = append(summaryParts, "同族远端书库已跳过本地刮削")
	} else if autoScrape {
		metadata := m.metadata.Load()
		skipMessage := "未就绪 Bangumi 离线库，已跳过增量刮削"
		var ready bool
		if metadata != nil {
			var readyErr error
			ready, readyErr = metadata.HasReadySourcesForLibrary(ctx, lib.ID, false)
			if readyErr != nil {
				status := "failed"
				if ctx.Err() != nil {
					status = "canceled"
				}
				m.finish(item.runID, status, "bangumi", scanRunIDs, bgmRunID, coverRunID, strings.Join(summaryParts, "；"), readyErr.Error())
				return
			}
			skipMessage = "无已就绪离线元数据索引，已跳过增量刮削"
		} else {
			ready = m.bangumi != nil && m.bangumi.ArchiveStatus().Ready
		}
		if !ready {
			summaryParts = append(summaryParts, skipMessage)
		} else {
			m.updateProgress(item.runID, "bangumi", scanRunIDs, bgmRunID, coverRunID, strings.Join(summaryParts, "；"))
			errorLabel := "元数据刮削异常"
			cancelMessage := "pipeline canceled during Bangumi scrape"
			summaryFormat := "Bangumi 命中 %d / 未命中 %d"
			var (
				status             string
				matched, unmatched int
				scrapeErr          error
			)
			if metadata != nil {
				errorLabel = "多源刮削异常"
				cancelMessage = "pipeline canceled during metadata scrape"
				summaryFormat = "多源刮削命中 %d / 未命中 %d"
				run, err := m.runAndWaitMetadata(ctx, lib.ID)
				bgmRunID, status, matched, unmatched, scrapeErr = run.ID, run.Status, run.Matched, run.Unmatched, err
			} else {
				run, err := m.runAndWaitBangumi(ctx, lib.ID)
				bgmRunID, status, matched, unmatched, scrapeErr = run.ID, run.Status, run.MatchedCount, run.UnmatchedCount, err
			}
			if scrapeErr != nil {
				if errors.Is(scrapeErr, context.Canceled) || ctx.Err() != nil {
					m.finish(item.runID, "canceled", "bangumi", scanRunIDs, bgmRunID, coverRunID, strings.Join(summaryParts, "；"), cancelMessage)
					return
				}
				if errors.Is(scrapeErr, extmeta.ErrNoReadySources) {
					summaryParts = append(summaryParts, skipMessage)
				} else {
					hasPartial = true
					summaryParts = append(summaryParts, errorLabel+"："+scrapeErr.Error())
				}
			} else {
				hasPartial = status == "partial"
				summaryParts = append(summaryParts, fmt.Sprintf(summaryFormat, matched, unmatched))
			}
		}
	}

	if ctx.Err() != nil {
		m.finish(item.runID, "canceled", "bangumi", scanRunIDs, bgmRunID, coverRunID, strings.Join(summaryParts, "；"), "pipeline canceled")
		return
	}

	// Stage 4: Missing-unbound cover extraction (runs even when Stage 3 skipped due to no offline index;
	// skipped for virtual remote mount libraries whose covers come from upstream proxy cache).
	if m.covers != nil && (lib.Caps().SupportsBatchArchiveCoverSweep || lib.IsUnion()) {
		var (
			cRun     thumbnail.BatchRun
			cErr     error
			runCover bool
		)
		if item.sweep != nil {
			var layerProviders []database.UnionLayerProviderSummary
			if lib.IsUnion() {
				layerProviders, _ = m.store.UnionLibraryLayerProviders(ctx, lib.ID)
			}
			incLocal, incRemote := sweepCoverApplicability(lib, item.sweep.ExtractLocalCover, item.sweep.ExtractRemoteCover, layerProviders...)
			if incLocal || incRemote {
				runCover = true
				m.updateProgress(item.runID, "cover", scanRunIDs, bgmRunID, coverRunID, strings.Join(summaryParts, "；"))
				cRun, cErr = m.runAndWaitCoverFiltered(ctx, lib.ID, thumbnail.MissingUnboundOptions{
					IncludeLocal:  incLocal,
					IncludeRemote: incRemote,
					RemoteAll:     item.sweep.RemoteCoverLimit < 0,
					RemoteLimit:   item.sweep.RemoteCoverLimit,
				})
			}
		} else if sched.AutoCoverLimit != 0 {
			runCover = true
			m.updateProgress(item.runID, "cover", scanRunIDs, bgmRunID, coverRunID, strings.Join(summaryParts, "；"))
			all := sched.AutoCoverLimit < 0
			limit := sched.AutoCoverLimit
			if all {
				limit = 0
			}
			cRun, cErr = m.runAndWaitCover(ctx, lib.ID, all, limit)
		}
		if runCover {
			coverRunID = cRun.ID
			if cErr != nil {
				if errors.Is(cErr, context.Canceled) || ctx.Err() != nil {
					m.finish(item.runID, "canceled", "cover", scanRunIDs, bgmRunID, coverRunID, strings.Join(summaryParts, "；"), "pipeline canceled during cover generation")
					return
				}
				hasPartial = true
				summaryParts = append(summaryParts, "补封面异常: "+cErr.Error())
			} else {
				if cRun.Status == "partial" {
					hasPartial = true
				}
				summaryParts = append(summaryParts, fmt.Sprintf("补封面生成 %d / 跳过 %d", cRun.GeneratedCount, cRun.SkippedCount))
			}
		}
	}

	finalStatus := "success"
	if hasPartial {
		finalStatus = "partial"
	}
	m.finish(item.runID, finalStatus, "done", scanRunIDs, bgmRunID, coverRunID, strings.Join(summaryParts, "；"), "")
}

func (m *Manager) runAndWaitScan(ctx context.Context, libraryID string, onStarted func(string)) (database.ScanRun, error) {
	if m.scanner == nil {
		return database.ScanRun{}, errors.New("scanner service unavailable")
	}
	return m.runAndWaitScanJob(ctx, libraryID, m.scanner.StartLibrary, onStarted)
}

func (m *Manager) runAndWaitUnionRefresh(ctx context.Context, libraryID string) (database.ScanRun, error) {
	if m.scanner == nil {
		stats, err := m.store.RefreshUnionLibrary(ctx, libraryID)
		return database.ScanRun{SeriesSeen: int64(stats.SeriesCount), BooksSeen: int64(stats.BooksCount)}, err
	}
	return m.runAndWaitScanJob(ctx, libraryID, m.scanner.StartUnionRefresh, nil)
}

func (m *Manager) runAndWaitScanJob(ctx context.Context, libraryID string,
	start func(context.Context, string, string) (database.ScanRun, error),
	onStarted func(string),
) (database.ScanRun, error) {
	run, err := start(ctx, libraryID, "pipeline")
	owned := err == nil
	if errors.Is(err, scanner.ErrAlreadyQueued) {
		// The run can complete between Start and the lookup. Start includes the
		// conflicting ID so we can still read the terminal result in that case.
		if activeID := m.scanner.ActiveOrQueuedRunID(libraryID); run.ID == "" {
			run.ID = activeID
		}
		if run.ID != "" {
			err = nil
		}
	}
	if err != nil {
		return database.ScanRun{}, err
	}
	if onStarted != nil && run.ID != "" {
		onStarted(run.ID)
	}
	cancelRun := func() {
		if owned {
			_ = m.scanner.Cancel(context.Background(), run.ID)
		}
	}
	if owned {
		m.setChildCancel(cancelRun)
		defer m.setChildCancel(nil)
	}

	ticker := time.NewTicker(m.pollInterval)
	defer ticker.Stop()
	for {
		cur, err := m.scanner.Run(ctx, run.ID)
		if err != nil {
			if ctx.Err() != nil {
				cancelRun()
			}
			return run, err
		}
		switch cur.Status {
		case "success":
			return cur, nil
		case "canceled":
			return cur, context.Canceled
		case "failed":
			msg := cur.Error
			if msg == "" {
				msg = "library scan failed"
			}
			return cur, errors.New(msg)
		}
		select {
		case <-ctx.Done():
			cancelRun()
			return cur, context.Canceled
		case <-ticker.C:
		}
	}
}

func (m *Manager) runAndWaitBangumi(ctx context.Context, libraryID string) (database.BangumiScrapeRun, error) {
	run, err := m.bangumi.StartBatchWithMode(ctx, libraryID, bangumi.ScrapeModeIncremental)
	if err != nil {
		return database.BangumiScrapeRun{}, err
	}
	m.setChildCancel(func() {
		_ = m.bangumi.CancelBatch(context.Background(), run.ID)
	})
	defer m.setChildCancel(nil)

	ticker := time.NewTicker(m.pollInterval)
	defer ticker.Stop()
	for {
		cur, err := m.bangumi.Run(context.Background(), run.ID)
		if err != nil {
			return run, err
		}
		switch cur.Status {
		case "success", "partial":
			return cur, nil
		case "canceled":
			return cur, context.Canceled
		case "failed":
			msg := "Bangumi scrape failed"
			if len(cur.Errors) > 0 {
				msg = cur.Errors[0]
			}
			return cur, errors.New(msg)
		}
		select {
		case <-ctx.Done():
			_ = m.bangumi.CancelBatch(context.Background(), run.ID)
			return cur, context.Canceled
		case <-ticker.C:
		}
	}
}

func (m *Manager) runAndWaitMetadata(ctx context.Context, libraryID string) (extmeta.ScrapeRun, error) {
	metadata := m.metadata.Load()
	if metadata == nil {
		return extmeta.ScrapeRun{}, extmeta.ErrUnavailable
	}
	run, err := metadata.StartMultiScrape(ctx, libraryID, bangumi.ScrapeModeIncremental, false)
	if err != nil {
		return run, err
	}
	cancel := func() { _ = metadata.CancelScrape(run.ID) }
	m.setChildCancel(cancel)
	defer m.setChildCancel(nil)

	ticker := time.NewTicker(m.pollInterval)
	defer ticker.Stop()
	for {
		cur, err := metadata.ScrapeRunByID(ctx, run.ID)
		if err != nil {
			cancel()
			return run, err
		}
		switch cur.Status {
		case "success", "partial":
			return cur, nil
		case "canceled":
			return cur, context.Canceled
		case "failed":
			if cur.Error == "" {
				cur.Error = "metadata scrape failed"
			}
			return cur, errors.New(cur.Error)
		}
		select {
		case <-ctx.Done():
			cancel()
			return cur, ctx.Err()
		case <-ticker.C:
		}
	}
}

func sweepCoverApplicability(lib database.Library, wantLocal, wantRemote bool, layerProviders ...database.UnionLayerProviderSummary) (includeLocal, includeRemote bool) {
	caps := lib.Caps()
	switch {
	case caps.SupportsLocalDirectFD:
		return wantLocal, false
	case caps.IsVirtualRemoteMount:
		return false, false
	case caps.IsUnion:
		var hasLocal, hasRemote bool
		if len(layerProviders) > 0 {
			for _, layer := range layerProviders {
				if !layer.Enabled {
					continue
				}
				lc := providercap.Spec(layer.ProviderType)
				if lc.SupportsLocalDirectFD {
					hasLocal = true
				} else if lc.SupportsBatchArchiveCoverSweep {
					hasRemote = true
				}
			}
		} else {
			for _, layer := range lib.UnionLayers {
				lc := providercap.Spec(layer.ProviderType)
				if lc.SupportsLocalDirectFD {
					hasLocal = true
				} else if lc.SupportsBatchArchiveCoverSweep {
					hasRemote = true
				}
			}
		}
		return wantLocal && hasLocal, wantRemote && hasRemote
	case caps.SupportsBatchArchiveCoverSweep:
		return false, wantRemote
	default:
		return false, false
	}
}

func (m *Manager) runAndWaitCover(ctx context.Context, libraryID string, all bool, limit int) (thumbnail.BatchRun, error) {
	run, err := m.covers.StartMissingUnbound(ctx, libraryID, all, limit)
	if err != nil {
		return thumbnail.BatchRun{}, err
	}
	return m.waitCoverRun(ctx, run)
}

func (m *Manager) runAndWaitCoverFiltered(ctx context.Context, libraryID string, opts thumbnail.MissingUnboundOptions) (thumbnail.BatchRun, error) {
	run, err := m.covers.StartMissingUnboundFiltered(ctx, libraryID, opts)
	if err != nil {
		return thumbnail.BatchRun{}, err
	}
	return m.waitCoverRun(ctx, run)
}

func (m *Manager) waitCoverRun(ctx context.Context, run thumbnail.BatchRun) (thumbnail.BatchRun, error) {
	m.setChildCancel(func() {
		_ = m.covers.Cancel(context.Background(), run.ID)
	})
	defer m.setChildCancel(nil)

	ticker := time.NewTicker(m.pollInterval)
	defer ticker.Stop()
	for {
		cur, err := m.covers.Run(context.Background(), run.ID)
		if err != nil {
			return run, err
		}
		switch cur.Status {
		case "success", "partial":
			return cur, nil
		case "canceled":
			return cur, context.Canceled
		case "failed":
			msg := "cover batch job failed"
			if len(cur.Errors) > 0 {
				msg = cur.Errors[0]
			}
			return cur, errors.New(msg)
		}
		select {
		case <-ctx.Done():
			_ = m.covers.Cancel(context.Background(), run.ID)
			return cur, context.Canceled
		case <-ticker.C:
		}
	}
}

func (m *Manager) updateProgress(runID, stage string, scanRunIDs []string, bgmRunID, coverRunID, summary string) {
	if scanRunIDs == nil {
		scanRunIDs = []string{}
	}
	scanJSON, _ := json.Marshal(scanRunIDs)
	_, _ = m.store.DB().ExecContext(context.Background(), `
UPDATE pipeline_runs SET stage=?,scan_run_ids_json=?,bangumi_run_id=?,cover_run_id=?,summary=?
WHERE id=?`, stage, string(scanJSON), bgmRunID, coverRunID, summary, runID)
}

func (m *Manager) finish(runID, status, stage string, scanRunIDs []string, bgmRunID, coverRunID, summary, errMsg string) {
	if scanRunIDs == nil {
		scanRunIDs = []string{}
	}
	scanJSON, _ := json.Marshal(scanRunIDs)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, _ = m.store.DB().ExecContext(context.Background(), `
UPDATE pipeline_runs
SET status=?,stage=?,scan_run_ids_json=?,bangumi_run_id=?,cover_run_id=?,summary=?,error=?,completed_at=?
WHERE id=?`, status, stage, string(scanJSON), bgmRunID, coverRunID, summary, errMsg, now, runID)
	if m.logger != nil {
		m.logger.Info("pipeline completed", "run", runID, "status", status, "stage", stage, "summary", summary, "error", errMsg)
	}
}

func (m *Manager) releaseQueued(libraryID string) {
	m.mu.Lock()
	delete(m.queued, libraryID)
	m.mu.Unlock()
}

// finishUnionMemberPostScan handles Stage-1 completion for physical libraries that
// belong to a parent union library (excluded from top-level scrape/cover filters).
// Returns true when the pipeline run was concluded here.
func (m *Manager) finishUnionMemberPostScan(
	ctx context.Context,
	runID, libraryID string,
	scanRunIDs []string,
	bgmRunID, coverRunID string,
	summaryParts []string,
) bool {
	parentID, isSub, parentEnabled := m.unionParentState(ctx, libraryID)
	if !isSub || parentID == "" {
		return false
	}
	if !parentEnabled {
		summaryParts = append(summaryParts, "所属联合库已停用，已跳过联合刷新")
		m.finish(runID, "success", "done", scanRunIDs, bgmRunID, coverRunID, strings.Join(summaryParts, "；"), "")
		return true
	}
	m.updateProgress(runID, "union_refresh", scanRunIDs, bgmRunID, coverRunID, strings.Join(summaryParts, "；"))
	uRun, uErr := m.runAndWaitUnionRefresh(ctx, parentID)
	if uErr != nil {
		status := "failed"
		if errors.Is(uErr, context.Canceled) || ctx.Err() != nil {
			status = "canceled"
		}
		m.finish(runID, status, "union_refresh", scanRunIDs, bgmRunID, coverRunID, strings.Join(summaryParts, "；"), uErr.Error())
		return true
	}
	summaryParts = append(summaryParts, fmt.Sprintf("已刷新所属联合库（%d 部/%d 册）", uRun.SeriesSeen, uRun.BooksSeen))
	m.finish(runID, "success", "done", scanRunIDs, bgmRunID, coverRunID, strings.Join(summaryParts, "；"), "")
	return true
}

func (m *Manager) unionParentState(ctx context.Context, libraryID string) (parentID string, isSub bool, parentEnabled bool) {
	parentID, isSub, err := m.store.UnionParentLibraryID(ctx, libraryID)
	if err != nil || !isSub || parentID == "" {
		return "", false, false
	}
	parentLib, err := m.store.LibraryBasic(ctx, parentID)
	if err != nil {
		return parentID, true, false
	}
	return parentID, true, parentLib.Enabled
}

func randomPipelineID() string {
	var value [12]byte
	if _, err := rand.Read(value[:]); err != nil {
		return fmt.Sprintf("pl_%d", time.Now().UnixNano())
	}
	return "pl_" + hex.EncodeToString(value[:])
}
