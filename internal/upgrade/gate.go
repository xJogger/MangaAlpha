package upgrade

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// Status is an immutable snapshot of the startup UpgradeMaintenanceGate state.
type Status struct {
	Upgrading      bool   `json:"upgrading"`
	Phase          string `json:"phase"`
	UpgradeTask    string `json:"upgradeTask"`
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
	name    string
	label   string
	done    int64
	total   int64
	message string
	started bool
	finish  bool
	err     string
}

// Gate coordinates one-time heavy major-version startup migrations across the
// main, Bangumi, and external-metadata SQLite databases. Routine upstream
// metadata updates must never engage Gate. INVARIANT(§2.9)
type Gate struct {
	mu         sync.Mutex
	logger     *slog.Logger
	nowFn      func() time.Time
	upgrading  bool
	readyCh    chan struct{}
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
		taskByName: make(map[string]*taskState),
	}
}

// Ready reports whether the gate is open (no startup upgrade currently running).
func (g *Gate) Ready() bool {
	if g == nil {
		return true
	}
	g.mu.Lock()
	ready := !g.upgrading
	g.mu.Unlock()
	return ready
}

// WaitReady blocks until the gate becomes ready or ctx is canceled.
// When Ready() is true it returns nil immediately.
func (g *Gate) WaitReady(ctx context.Context) error {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	if !g.upgrading || g.readyCh == nil {
		g.mu.Unlock()
		return nil
	}
	ch := g.readyCh
	g.mu.Unlock()

	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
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
	if g.upgrading {
		return
	}
	g.upgrading = true
	g.readyCh = make(chan struct{})
	g.startedAt = g.nowFn()
	g.finishedAt = time.Time{}
	g.lastLogAt = time.Time{}
	g.tasks = g.tasks[:0]
	clear(g.taskByName)
	g.activeName = ""
	g.lastMsg = ""
	g.errMsg = ""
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
	ts.started = true
	ts.done = done
	if total > 0 || ts.total == 0 {
		ts.total = total
	}
	if message != "" {
		ts.message = message
		g.lastMsg = message
	}
	g.activeName = name
	now := g.nowFn()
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
// The coordinator must call MarkReady after all registered tasks complete.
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
	ts.started = true
	ts.finish = true
	if err == nil && ts.total > 0 && ts.done < ts.total {
		ts.done = ts.total
	}
	if err != nil {
		ts.err = err.Error()
		if g.errMsg == "" {
			g.errMsg = err.Error()
		}
	}
	// Advance activeName to the next unfinished task if available.
	if g.activeName == name {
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
				"step", snap.StepIndex,
				"step_total", snap.StepTotal,
				"elapsed_ms", snap.ElapsedMs,
				"error", err,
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

// MarkReady opens the gate and broadcasts wakeup to all WaitReady callers.
// Calling MarkReady repeatedly is safe and idempotent.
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
	if g.upgrading {
		g.upgrading = false
		g.finishedAt = g.nowFn()
		if g.readyCh != nil {
			close(g.readyCh)
			g.readyCh = nil
		}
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
	msg := g.lastMsg
	if activeTask != nil {
		phase = activeTask.name
		upgradeTask = activeTask.label
		if activeTask.message != "" {
			msg = activeTask.message
		}
	} else if g.upgrading {
		phase = "upgrading"
	}

	stepIndex := activeIdx
	if !g.upgrading && stepTotal > 0 {
		stepIndex = stepTotal
		phase = "ready"
	}

	percent := 0
	if !g.upgrading {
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
		if pct == 100 && finishedCnt < stepTotal {
			pct = 99
		}
		percent = pct
	} else if stepTotal > 0 {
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
		Phase:          phase,
		UpgradeTask:    upgradeTask,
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
