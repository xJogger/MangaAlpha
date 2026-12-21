package upgrade

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/diagnostics"
)

const (
	// ErrorCodeUpgradeFailed is the static public error code emitted by /health
	// and /api/maintenance/status when a one-time startup migration fails.
	// Raw error text, paths, and SQL strings must never be exposed publicly. INVARIANT(§2.9)
	ErrorCodeUpgradeFailed = "UPGRADE_FAILED"

	publicUpgradeFailedMessage = "数据库升级失败，请导出诊断日志排查原因"
)

// ErrUpgradeFailed is returned by WaitReady when the startup upgrade fails so
// deferred background workers abort cleanly instead of running against a failed DB.
var ErrUpgradeFailed = errors.New("startup upgrade failed")

// Status is an immutable snapshot of the startup UpgradeMaintenanceGate state.
type Status struct {
	Upgrading      bool   `json:"upgrading"`
	Failed         bool   `json:"failed"`
	ErrorCode      string `json:"errorCode,omitempty"`
	Phase          string `json:"phase"`
	UpgradeTask    string `json:"upgradeTask"`
	SubStage       string `json:"subStage,omitempty"`
	StepIndex      int    `json:"stepIndex"`
	StepTotal      int    `json:"stepTotal"`
	RowsDone       int64  `json:"rowsDone"`
	RowsTotal      int64  `json:"rowsTotal"`
	UpgradePercent int    `json:"upgradePercent"`
	ElapsedMs      int64  `json:"elapsedMs"`
	Message        string `json:"message"`
	Err            string `json:"error,omitempty"`
}

type taskState struct {
	name       string
	label      string
	subStage   string
	done       int64
	total      int64
	message    string
	started    bool
	finish     bool
	err        string
	startedAt  time.Time
	finishedAt time.Time
}

// TaskWaterfall is a sanitized per-task timing summary exported to upgrade telemetry.
type TaskWaterfall struct {
	Name       string `json:"name"`
	SubStage   string `json:"subStage,omitempty"`
	DurationMs int64  `json:"durationMs"`
	RowsDone   int64  `json:"rowsDone,omitempty"`
	RowsTotal  int64  `json:"rowsTotal,omitempty"`
	Finished   bool   `json:"finished"`
	Failed     bool   `json:"failed,omitempty"`
}

// WaterfallSnapshot summarizes the latest startup upgrade run without exposing file paths or raw SQL.
type WaterfallSnapshot struct {
	RunID     uint64          `json:"runId,omitempty"`
	HasRun    bool            `json:"hasRun"`
	Upgrading bool            `json:"upgrading"`
	Failed    bool            `json:"failed"`
	ErrorCode string          `json:"errorCode,omitempty"`
	ElapsedMs int64           `json:"elapsedMs"`
	Tasks     []TaskWaterfall `json:"tasks,omitempty"`
}

// Gate coordinates one-time heavy major-version startup migrations across the
// main, Bangumi, and external-metadata SQLite databases. Routine upstream
// metadata updates must never engage Gate. INVARIANT(§2.9)
type Gate struct {
	mu         sync.Mutex
	logger     *slog.Logger
	nowFn      func() time.Time
	upgrading  bool
	failed     bool
	errorCode  string
	readyCh    chan struct{}
	stateCh    chan struct{}
	runSeq     uint64
	startedAt  time.Time
	finishedAt time.Time
	lastLogAt  time.Time
	tasks      []*taskState
	taskByName map[string]*taskState
	activeName string
	lastMsg    string
	errMsg     string
}

// NewGate creates a Gate that starts in the Ready state (Ready() == true,
// WaitReady returns nil immediately) until BeginUpgrade or RegisterTask is called.
func NewGate(logger *slog.Logger) *Gate {
	return &Gate{
		logger:     logger,
		nowFn:      time.Now,
		stateCh:    make(chan struct{}),
		taskByName: make(map[string]*taskState),
	}
}

// StateChanged returns a channel that is closed on the next upgrade lifecycle transition
// (BeginUpgrade, MarkReady, or MarkFailed). Callers should obtain StateChanged before
// reading Snapshot/WaterfallSnapshot to avoid missed wakeups.
func (g *Gate) StateChanged() <-chan struct{} {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	if g.stateCh == nil {
		g.stateCh = make(chan struct{})
	}
	ch := g.stateCh
	g.mu.Unlock()
	return ch
}

func (g *Gate) notifyStateChangedLocked() {
	if g.stateCh != nil {
		close(g.stateCh)
	}
	g.stateCh = make(chan struct{})
}

// Ready reports whether the gate is open (no startup upgrade currently running
// and no terminal startup upgrade failure). INVARIANT(§2.9)
func (g *Gate) Ready() bool {
	if g == nil {
		return true
	}
	g.mu.Lock()
	ready := !g.upgrading && !g.failed
	g.mu.Unlock()
	return ready
}

// WaitReady blocks until the gate becomes ready, fails, or ctx is canceled.
// When Ready() is true it returns nil immediately. When the upgrade fails it
// returns ErrUpgradeFailed so deferred workers never run on a broken database.
func (g *Gate) WaitReady(ctx context.Context) error {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	if g.failed {
		g.mu.Unlock()
		return ErrUpgradeFailed
	}
	if !g.upgrading || g.readyCh == nil {
		g.mu.Unlock()
		return nil
	}
	ch := g.readyCh
	g.mu.Unlock()

	select {
	case <-ch:
		g.mu.Lock()
		failed := g.failed
		g.mu.Unlock()
		if failed {
			return ErrUpgradeFailed
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// FailureDetail returns the sanitized internal failure detail recorded for
// administrator-only diagnostic reports. Never expose this on public endpoints.
func (g *Gate) FailureDetail() string {
	if g == nil {
		return ""
	}
	g.mu.Lock()
	detail := g.errMsg
	g.mu.Unlock()
	return detail
}

// BeginUpgrade places the gate into the upgrading state. It is idempotent while
// an upgrade is already active.
func (g *Gate) BeginUpgrade() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.beginUpgradeLocked()
	g.mu.Unlock()
}

func (g *Gate) beginUpgradeLocked() {
	if g.upgrading || g.failed {
		return
	}
	g.upgrading = true
	g.failed = false
	g.errorCode = ""
	g.readyCh = make(chan struct{})
	g.runSeq++
	g.startedAt = g.nowFn()
	g.finishedAt = time.Time{}
	g.lastLogAt = time.Time{}
	g.tasks = g.tasks[:0]
	clear(g.taskByName)
	g.activeName = ""
	g.lastMsg = ""
	g.errMsg = ""
	g.notifyStateChangedLocked()
}

// RegisterTask registers an ordered upgrade task. Calling RegisterTask enters
// the upgrading state automatically if BeginUpgrade was not called yet.
func (g *Gate) RegisterTask(name, label string) {
	if g == nil || name == "" {
		return
	}
	if label == "" {
		label = name
	}
	g.mu.Lock()
	if g.failed {
		g.mu.Unlock()
		return
	}
	if !g.upgrading {
		g.beginUpgradeLocked()
	}
	if existing, ok := g.taskByName[name]; ok {
		existing.label = label
	} else {
		ts := &taskState{name: name, label: label}
		g.tasks = append(g.tasks, ts)
		g.taskByName[name] = ts
	}
	if g.activeName == "" {
		g.activeName = name
	}
	g.mu.Unlock()
}

// UpdateProgress records row-level progress for task name and emits at most one
// structured INFO progress log per second. Normal progress is never logged as WARN/ERROR.
func (g *Gate) UpdateProgress(name string, done, total int64, message string) {
	g.UpdateSubStageProgress(name, "", done, total, message)
}

// UpdateSubStageProgress records row-level progress and a human-readable
// sub-stage label for task name while preserving the 1/s INFO log throttle.
func (g *Gate) UpdateSubStageProgress(name, subStage string, done, total int64, message string) {
	if g == nil || name == "" {
		return
	}
	if done < 0 {
		done = 0
	}
	if total < 0 {
		total = 0
	}
	if total > 0 && done > total {
		done = total
	}

	var (
		shouldLog bool
		snap      Status
		logger    *slog.Logger
	)
	g.mu.Lock()
	if !g.upgrading {
		g.mu.Unlock()
		return
	}
	ts, ok := g.taskByName[name]
	if !ok {
		ts = &taskState{name: name, label: name}
		g.tasks = append(g.tasks, ts)
		g.taskByName[name] = ts
	}
	now := g.nowFn()
	if !ts.started || ts.startedAt.IsZero() {
		ts.startedAt = now
	}
	ts.started = true
	ts.subStage = subStage
	ts.done = done
	if total > 0 || ts.total == 0 {
		ts.total = total
	}
	if message != "" {
		ts.message = message
		g.lastMsg = message
	}
	g.activeName = name
	if g.logger != nil && (g.lastLogAt.IsZero() || now.Sub(g.lastLogAt) >= time.Second) {
		g.lastLogAt = now
		shouldLog = true
		logger = g.logger
		snap = g.snapshotLocked(now)
	}
	g.mu.Unlock()

	if shouldLog && logger != nil {
		logger.Info(
			"startup upgrade progress",
			"phase", snap.Phase,
			"task", snap.UpgradeTask,
			"sub_stage", snap.SubStage,
			"step", snap.StepIndex,
			"step_total", snap.StepTotal,
			"rows_done", snap.RowsDone,
			"rows_total", snap.RowsTotal,
			"percent", snap.UpgradePercent,
			"elapsed_ms", snap.ElapsedMs,
			"message", snap.Message,
		)
	}
}

// FinishTask marks task name complete and records any terminal error.
// The coordinator must call MarkReady after all registered tasks complete,
// or MarkFailed on a fatal upgrade error.
func (g *Gate) FinishTask(name string, err error) {
	if g == nil || name == "" {
		return
	}
	var (
		snap   Status
		logger *slog.Logger
	)
	g.mu.Lock()
	ts, ok := g.taskByName[name]
	if !ok {
		ts = &taskState{name: name, label: name}
		g.tasks = append(g.tasks, ts)
		g.taskByName[name] = ts
	}
	now := g.nowFn()
	if ts.startedAt.IsZero() {
		if !g.startedAt.IsZero() {
			ts.startedAt = g.startedAt
		} else {
			ts.startedAt = now
		}
	}
	ts.finishedAt = now
	ts.started = true
	ts.finish = true
	if err == nil && ts.total > 0 && ts.done < ts.total {
		ts.done = ts.total
	}
	if err != nil {
		sanitized := diagnostics.SanitizeText(err.Error())
		ts.err = sanitized
		if g.errMsg == "" {
			g.errMsg = sanitized
		}
	}
	// Advance activeName to the next unfinished task only when this task succeeded.
	if err == nil && g.activeName == name {
		for _, cand := range g.tasks {
			if !cand.finish {
				g.activeName = cand.name
				break
			}
		}
	}
	logger = g.logger
	if logger != nil {
		snap = g.snapshotLocked(g.nowFn())
	}
	g.mu.Unlock()

	if logger != nil {
		if err != nil {
			logger.Error(
				"startup upgrade task failed",
				"task_name", name,
				"task", ts.label,
				"sub_stage", ts.subStage,
				"step", snap.StepIndex,
				"step_total", snap.StepTotal,
				"elapsed_ms", snap.ElapsedMs,
				"error", diagnostics.SanitizeText(err.Error()),
			)
		} else {
			logger.Info(
				"startup upgrade task complete",
				"task_name", name,
				"task", ts.label,
				"step", snap.StepIndex,
				"step_total", snap.StepTotal,
				"rows_done", snap.RowsDone,
				"rows_total", snap.RowsTotal,
				"percent", snap.UpgradePercent,
				"elapsed_ms", snap.ElapsedMs,
			)
		}
	}
}

// MarkFailed transitions the gate into a terminal failed state:
//   - upgrading becomes false, failed becomes true, errorCode becomes UPGRADE_FAILED;
//   - Ready() remains false so maintenance middleware keeps blocking business traffic;
//   - readyCh is closed so WaitReady callers wake up immediately with ErrUpgradeFailed.
//
// Calling MarkFailed repeatedly is safe and idempotent. INVARIANT(§2.9)
func (g *Gate) MarkFailed(err error) {
	if g == nil {
		return
	}
	var (
		transitioned bool
		snap         Status
		logger       *slog.Logger
		detail       string
	)
	g.mu.Lock()
	if !g.failed {
		g.upgrading = false
		g.failed = true
		g.errorCode = ErrorCodeUpgradeFailed
		g.finishedAt = g.nowFn()
		if err != nil {
			if sanitized := diagnostics.SanitizeText(err.Error()); sanitized != "" {
				g.errMsg = sanitized
			}
		}
		if g.errMsg == "" {
			g.errMsg = ErrUpgradeFailed.Error()
		}
		detail = g.errMsg
		if g.readyCh != nil {
			close(g.readyCh)
			g.readyCh = nil
		}
		g.notifyStateChangedLocked()
		transitioned = true
		logger = g.logger
		if logger != nil {
			snap = g.snapshotLocked(g.finishedAt)
		}
	}
	g.mu.Unlock()

	if transitioned && logger != nil {
		logger.Error(
			"startup upgrade gate failed",
			"error_code", snap.ErrorCode,
			"task", snap.UpgradeTask,
			"sub_stage", snap.SubStage,
			"step", snap.StepIndex,
			"step_total", snap.StepTotal,
			"rows_done", snap.RowsDone,
			"rows_total", snap.RowsTotal,
			"elapsed_ms", snap.ElapsedMs,
			"detail", detail,
		)
	}
}

// MarkReady opens the gate and broadcasts wakeup to all WaitReady callers.
// Calling MarkReady repeatedly or after MarkFailed is safe and idempotent.
func (g *Gate) MarkReady() {
	if g == nil {
		return
	}
	var (
		opened bool
		snap   Status
		logger *slog.Logger
	)
	g.mu.Lock()
	if g.upgrading && !g.failed {
		g.upgrading = false
		g.finishedAt = g.nowFn()
		if g.readyCh != nil {
			close(g.readyCh)
			g.readyCh = nil
		}
		g.notifyStateChangedLocked()
		opened = true
		logger = g.logger
		if logger != nil {
			snap = g.snapshotLocked(g.finishedAt)
		}
	}
	g.mu.Unlock()

	if opened && logger != nil {
		logger.Info(
			"startup upgrade gate ready",
			"step_total", snap.StepTotal,
			"rows_done", snap.RowsDone,
			"rows_total", snap.RowsTotal,
			"elapsed_ms", snap.ElapsedMs,
			"error", snap.Err,
		)
	}
}

// Snapshot returns a consistent point-in-time copy of the gate's status.
func (g *Gate) Snapshot() Status {
	if g == nil {
		return Status{}
	}
	g.mu.Lock()
	snap := g.snapshotLocked(g.nowFn())
	g.mu.Unlock()
	return snap
}

// WaterfallSnapshot returns a sanitized, path-free timing breakdown of the latest
// startup upgrade run for telemetry summaries and slow-upgrade heartbeats.
func (g *Gate) WaterfallSnapshot() WaterfallSnapshot {
	if g == nil {
		return WaterfallSnapshot{}
	}
	g.mu.Lock()
	defer g.mu.Unlock()

	now := g.nowFn()
	hasRun := g.runSeq > 0 || !g.startedAt.IsZero()
	if !hasRun {
		return WaterfallSnapshot{}
	}
	end := now
	if !g.upgrading && !g.finishedAt.IsZero() {
		end = g.finishedAt
	}
	var elapsedMs int64
	if !g.startedAt.IsZero() {
		if d := end.Sub(g.startedAt); d > 0 {
			elapsedMs = d.Milliseconds()
		}
	}
	tasks := make([]TaskWaterfall, 0, len(g.tasks))
	for _, ts := range g.tasks {
		var durMs int64
		if !ts.startedAt.IsZero() {
			tEnd := end
			if ts.finish && !ts.finishedAt.IsZero() {
				tEnd = ts.finishedAt
			}
			if d := tEnd.Sub(ts.startedAt); d > 0 {
				durMs = d.Milliseconds()
			}
		}
		tasks = append(tasks, TaskWaterfall{
			Name:       diagnostics.SanitizeToken(ts.name),
			SubStage:   diagnostics.SanitizeText(ts.subStage),
			DurationMs: durMs,
			RowsDone:   ts.done,
			RowsTotal:  ts.total,
			Finished:   ts.finish,
			Failed:     ts.err != "",
		})
	}
	return WaterfallSnapshot{
		RunID:     g.runSeq,
		HasRun:    true,
		Upgrading: g.upgrading,
		Failed:    g.failed,
		ErrorCode: diagnostics.SanitizeToken(g.errorCode),
		ElapsedMs: elapsedMs,
		Tasks:     tasks,
	}
}

func (g *Gate) snapshotLocked(now time.Time) Status {
	stepTotal := len(g.tasks)
	var (
		rowsDone    int64
		rowsTotal   int64
		finishedCnt int
		activeIdx   int
		activeTask  *taskState
	)
	for i, ts := range g.tasks {
		rowsDone += ts.done
		rowsTotal += ts.total
		if ts.finish {
			finishedCnt++
		}
		if ts.name == g.activeName {
			activeIdx = i + 1
			activeTask = ts
		}
	}
	if activeTask == nil && stepTotal > 0 {
		for i, ts := range g.tasks {
			if !ts.finish {
				activeIdx = i + 1
				activeTask = ts
				break
			}
		}
		if activeTask == nil {
			activeIdx = stepTotal
			activeTask = g.tasks[stepTotal-1]
		}
	}

	phase := ""
	upgradeTask := ""
	subStage := ""
	msg := g.lastMsg
	if activeTask != nil {
		phase = activeTask.name
		upgradeTask = activeTask.label
		subStage = activeTask.subStage
		if activeTask.message != "" {
			msg = activeTask.message
		}
	} else if g.upgrading {
		phase = "upgrading"
	}

	stepIndex := activeIdx
	if g.failed {
		phase = "failed"
		msg = publicUpgradeFailedMessage
	} else if !g.upgrading && stepTotal > 0 {
		stepIndex = stepTotal
		phase = "ready"
		subStage = ""
	}

	percent := 0
	if !g.upgrading && !g.failed {
		if stepTotal > 0 {
			percent = 100
		}
	} else if rowsTotal > 0 {
		pct := int((rowsDone * 100) / rowsTotal)
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		if pct == 100 && (g.failed || finishedCnt < stepTotal) {
			pct = 99
		}
		percent = pct
	} else if stepTotal > 0 && !g.failed {
		percent = (finishedCnt * 100) / stepTotal
	}

	var elapsedMs int64
	if !g.startedAt.IsZero() {
		end := now
		if !g.upgrading && !g.finishedAt.IsZero() {
			end = g.finishedAt
		}
		if d := end.Sub(g.startedAt); d > 0 {
			elapsedMs = d.Milliseconds()
		}
	}

	return Status{
		Upgrading:      g.upgrading,
		Failed:         g.failed,
		ErrorCode:      g.errorCode,
		Phase:          phase,
		UpgradeTask:    upgradeTask,
		SubStage:       subStage,
		StepIndex:      stepIndex,
		StepTotal:      stepTotal,
		RowsDone:       rowsDone,
		RowsTotal:      rowsTotal,
		UpgradePercent: percent,
		ElapsedMs:      elapsedMs,
		Message:        msg,
		Err:            g.errMsg,
	}
}
