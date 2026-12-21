package upgrade

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestGateInitiallyReadyPassThrough(t *testing.T) {
	t.Parallel()
	g := NewGate(nil)
	if !g.Ready() {
		t.Fatal("new Gate must start Ready() == true")
	}
	if err := g.WaitReady(t.Context()); err != nil {
		t.Fatalf("WaitReady on fresh Gate = %v, want nil", err)
	}
	snap := g.Snapshot()
	if snap.Upgrading || snap.StepTotal != 0 || snap.RowsDone != 0 || snap.RowsTotal != 0 {
		t.Fatalf("unexpected fresh snapshot: %+v", snap)
	}
}

func TestGateMultiTaskAggregationThrottleAndBroadcast(t *testing.T) {
	t.Parallel()
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	var mu sync.Mutex
	curTime := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	advance := func(d time.Duration) {
		mu.Lock()
		curTime = curTime.Add(d)
		mu.Unlock()
	}

	g := NewGate(logger)
	g.nowFn = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return curTime
	}

	g.BeginUpgrade()
	if g.Ready() {
		t.Fatal("Gate must not be ready after BeginUpgrade")
	}
	g.RegisterTask("main_db", "主数据库升级")
	g.RegisterTask("bangumi_db", "Bangumi 索引升级")

	// Start 8 concurrent WaitReady goroutines.
	var waitWG sync.WaitGroup
	waitErrs := make(chan error, 8)
	for range 8 {
		waitWG.Add(1)
		go func() {
			defer waitWG.Done()
			waitErrs <- g.WaitReady(t.Context())
		}()
	}

	// Canceled waiter exits immediately without unblocking the gate.
	cancelCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := g.WaitReady(cancelCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("WaitReady(canceled) = %v, want context.Canceled", err)
	}

	// Update progress rapidly within < 1s: only 1 INFO progress log should fire.
	g.UpdateProgress("main_db", 100, 1000, "scanning books")
	advance(200 * time.Millisecond)
	g.UpdateProgress("main_db", 250, 1000, "scanning books")
	advance(200 * time.Millisecond)
	g.UpdateProgress("main_db", 500, 1000, "scanning books")

	snap := g.Snapshot()
	if !snap.Upgrading || snap.Phase != "main_db" || snap.UpgradeTask != "主数据库升级" ||
		snap.StepIndex != 1 || snap.StepTotal != 2 || snap.RowsDone != 500 || snap.RowsTotal != 1000 ||
		snap.UpgradePercent != 50 || snap.ElapsedMs != 400 || snap.Message != "scanning books" {
		t.Fatalf("mid-progress snapshot = %+v", snap)
	}

	// Advance past 1s throttle window and update task 2.
	advance(1100 * time.Millisecond)
	g.UpdateProgress("bangumi_db", 500, 1000, "building FTS")
	snap = g.Snapshot()
	if snap.Phase != "bangumi_db" || snap.StepIndex != 2 || snap.RowsDone != 1000 || snap.RowsTotal != 2000 || snap.UpgradePercent != 50 {
		t.Fatalf("two-task aggregated snapshot = %+v", snap)
	}

	// Finish task 1 (done advances to 1000/1000); task 2 still pending so pct capped at <100 if all rows hit.
	g.FinishTask("main_db", nil)
	g.UpdateProgress("bangumi_db", 1000, 1000, "finalizing")
	snap = g.Snapshot()
	if snap.UpgradePercent != 99 {
		t.Fatalf("percent while task 2 not finished = %d, want 99", snap.UpgradePercent)
	}
	g.FinishTask("bangumi_db", nil)

	// MarkReady is idempotent and wakes all waiters.
	advance(500 * time.Millisecond)
	g.MarkReady()
	g.MarkReady()

	waitWG.Wait()
	close(waitErrs)
	for err := range waitErrs {
		if err != nil {
			t.Fatalf("WaitReady returned unexpected error: %v", err)
		}
	}

	if !g.Ready() {
		t.Fatal("Gate must be ready after MarkReady")
	}
	finalSnap := g.Snapshot()
	if finalSnap.Upgrading || finalSnap.UpgradePercent != 100 || finalSnap.StepIndex != 2 || finalSnap.StepTotal != 2 || finalSnap.Err != "" {
		t.Fatalf("final snapshot = %+v", finalSnap)
	}

	logs := logBuf.String()
	if strings.Contains(logs, "level=WARN") || strings.Contains(logs, "level=ERROR") {
		t.Fatalf("normal progress must never emit WARN/ERROR logs:\n%s", logs)
	}
	progressLines := strings.Count(logs, `msg="startup upgrade progress"`)
	if progressLines != 2 {
		t.Fatalf("expected 2 throttled progress logs (t=0 and t=1.5s), got %d:\n%s", progressLines, logs)
	}
}

func TestGateConcurrentUpdatesAndErrorRecording(t *testing.T) {
	t.Parallel()
	g := NewGate(nil)
	g.BeginUpgrade()
	g.RegisterTask("t1", "Task 1")
	g.RegisterTask("t2", "Task 2")

	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			name := "t1"
			if worker%2 == 1 {
				name = "t2"
			}
			for step := int64(1); step <= 50; step++ {
				g.UpdateProgress(name, step, 50, "working")
				_ = g.Snapshot()
				_ = g.Ready()
			}
		}(i)
	}
	wg.Wait()

	boom := errors.New("synthetic upgrade failure")
	g.FinishTask("t1", boom)
	g.FinishTask("t2", nil)
	g.MarkReady()

	snap := g.Snapshot()
	if snap.Upgrading || snap.Err != boom.Error() {
		t.Fatalf("snapshot after failed task = %+v, want err=%q", snap, boom.Error())
	}
}

func TestGateUpdateProgressNoOpWhenNotUpgrading(t *testing.T) {
	t.Parallel()

	// 1. Fresh ready gate: stray UpdateProgress must remain a complete no-op and never close the gate.
	fresh := NewGate(nil)
	fresh.UpdateProgress("stray_task", 5, 100, "should be ignored")
	if !fresh.Ready() {
		t.Fatal("UpdateProgress on fresh ready Gate must not close the gate")
	}
	if err := fresh.WaitReady(t.Context()); err != nil {
		t.Fatalf("WaitReady on fresh Gate after UpdateProgress = %v, want nil", err)
	}
	if snap := fresh.Snapshot(); snap.Upgrading || snap.StepTotal != 0 || snap.RowsDone != 0 || snap.Message != "" {
		t.Fatalf("fresh Gate snapshot mutated by stray UpdateProgress: %+v", snap)
	}

	// 2. Late UpdateProgress after MarkReady must never re-close the gate or mutate ready state.
	g := NewGate(nil)
	g.BeginUpgrade()
	g.RegisterTask("main_db", "主库升级")
	g.UpdateProgress("main_db", 50, 100, "halfway")
	g.FinishTask("main_db", nil)
	g.MarkReady()

	before := g.Snapshot()
	g.UpdateProgress("main_db", 10, 100, "late callback after MarkReady")
	g.UpdateProgress("other_task", 1, 10, "late callback for unregistered task")
	if !g.Ready() {
		t.Fatal("late UpdateProgress after MarkReady re-closed UpgradeMaintenanceGate")
	}
	if err := g.WaitReady(t.Context()); err != nil {
		t.Fatalf("WaitReady after late UpdateProgress = %v, want nil", err)
	}
	after := g.Snapshot()
	if after != before {
		t.Fatalf("Snapshot mutated by late UpdateProgress:\nbefore=%+v\nafter =%+v", before, after)
	}
}

func TestGateSubStageProgressAndMarkFailed(t *testing.T) {
	t.Parallel()
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	g := NewGate(logger)
	g.BeginUpgrade()
	g.RegisterTask("main_db_upgrade", "升级主数据库索引与短 ID")
	g.UpdateSubStageProgress("main_db_upgrade", "对齐归档索引版本 (3/5)", 400, 1000, "aligning derived book versions")

	mid := g.Snapshot()
	if !mid.Upgrading || mid.Failed || mid.ErrorCode != "" || mid.SubStage != "对齐归档索引版本 (3/5)" || mid.RowsDone != 400 || mid.RowsTotal != 1000 || mid.UpgradePercent != 40 {
		t.Fatalf("mid sub-stage snapshot = %+v", mid)
	}

	// Start concurrent WaitReady callers before failure occurs.
	var waitWG sync.WaitGroup
	waitErrs := make(chan error, 4)
	for range 4 {
		waitWG.Add(1)
		go func() {
			defer waitWG.Done()
			waitErrs <- g.WaitReady(t.Context())
		}()
	}

	rawErr := errors.New("sqlite IO error on /var/lib/private/manga.db: UPDATE zip_indexes failed")
	g.FinishTask("main_db_upgrade", rawErr)
	g.MarkFailed(rawErr)
	// Repeated MarkFailed and subsequent MarkReady / UpdateSubStageProgress must be no-ops.
	g.MarkFailed(errors.New("secondary error should be ignored"))
	g.MarkReady()
	g.UpdateSubStageProgress("main_db_upgrade", "should-not-overwrite", 999, 1000, "ignored")

	waitWG.Wait()
	close(waitErrs)
	for err := range waitErrs {
		if !errors.Is(err, ErrUpgradeFailed) {
			t.Fatalf("WaitReady after MarkFailed = %v, want ErrUpgradeFailed", err)
		}
	}

	// Subsequent WaitReady callers must also immediately see ErrUpgradeFailed.
	if err := g.WaitReady(t.Context()); !errors.Is(err, ErrUpgradeFailed) {
		t.Fatalf("post-failure WaitReady = %v, want ErrUpgradeFailed", err)
	}
	if g.Ready() {
		t.Fatal("Gate.Ready() must remain false after MarkFailed")
	}

	snap := g.Snapshot()
	if snap.Upgrading || !snap.Failed || snap.ErrorCode != ErrorCodeUpgradeFailed || snap.Phase != "failed" {
		t.Fatalf("failed snapshot = %+v", snap)
	}
	if snap.SubStage != "对齐归档索引版本 (3/5)" {
		t.Fatalf("failed snapshot lost subStage: got %q", snap.SubStage)
	}
	if strings.Contains(snap.Message, "/var/lib/private") || strings.Contains(snap.Message, "UPDATE zip_indexes") {
		t.Fatalf("public snapshot message leaked internal error: %q", snap.Message)
	}
	detail := g.FailureDetail()
	if !strings.Contains(detail, "[redacted-path]") || strings.Contains(detail, "/var/lib/private/manga.db") {
		t.Fatalf("FailureDetail must be sanitized: %q", detail)
	}
	if !strings.Contains(logBuf.String(), "startup upgrade gate failed") || strings.Contains(logBuf.String(), "/var/lib/private/manga.db") {
		t.Fatalf("expected sanitized error log, got:\n%s", logBuf.String())
	}

	// Post-failure BeginUpgrade / RegisterTask must NEVER clear terminal failed state or re-block WaitReady.
	g.BeginUpgrade()
	g.RegisterTask("late_task", "late task after failure")
	snapAfter := g.Snapshot()
	if snapAfter.Upgrading || !snapAfter.Failed || snapAfter.ErrorCode != ErrorCodeUpgradeFailed {
		t.Fatalf("post-failure BeginUpgrade/RegisterTask mutated failed latch: %+v", snapAfter)
	}
	if g.Ready() {
		t.Fatal("Gate.Ready() became true after post-failure BeginUpgrade/RegisterTask")
	}
	if err := g.WaitReady(t.Context()); !errors.Is(err, ErrUpgradeFailed) {
		t.Fatalf("WaitReady after post-failure RegisterTask = %v, want ErrUpgradeFailed", err)
	}
}
