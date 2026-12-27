package scanner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestProgressThrottle_VirtualClock500PushesIn100ms(t *testing.T) {
	base := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	var curNanos atomic.Int64
	curNanos.Store(base.UnixNano())
	nowFn := func() time.Time { return time.Unix(0, curNanos.Load()).UTC() }

	type frame struct {
		count    int
		terminal bool
		at       time.Time
	}
	var emitted []frame
	th := NewProgressThrottle[int](DefaultProgressThrottleInterval, nowFn)

	// Push 500 intermediate updates spread across [0ms, 99.8ms] (strictly < 100ms):
	// only frame #1 (first frame) may be emitted; frames #2..#500 are coalesced at the source.
	for i := 1; i <= 500; i++ {
		offset := time.Duration(i-1) * 199 * time.Microsecond // 499 * 199us = 99.301ms < 100ms
		curNanos.Store(base.Add(offset).UnixNano())
		_, err := th.Emit(i, func(v int) error {
			emitted = append(emitted, frame{count: v, at: nowFn()})
			return nil
		})
		if err != nil {
			t.Fatalf("Emit(%d): %v", i, err)
		}
	}
	if len(emitted) != 1 {
		t.Fatalf("emitted within <100ms = %d frames (%+v), want exactly 1 (first frame only, <= 10 Hz)", len(emitted), emitted)
	}
	if emitted[0].count != 1 {
		t.Fatalf("first emitted count = %d, want 1", emitted[0].count)
	}

	// Advance virtual clock to exactly 100ms: next intermediate push MUST emit.
	curNanos.Store(base.Add(100 * time.Millisecond).UnixNano())
	if sent, err := th.Emit(501, func(v int) error {
		emitted = append(emitted, frame{count: v, at: nowFn()})
		return nil
	}); err != nil || !sent {
		t.Fatalf("Emit(501) at 100ms: sent=%v err=%v, want true/nil", sent, err)
	}

	// Emit terminal frame only 1ms later (well inside 100ms window): MUST NOT be swallowed.
	curNanos.Store(base.Add(101 * time.Millisecond).UnixNano())
	if err := th.EmitTerminal(550, func(v int) error {
		emitted = append(emitted, frame{count: v, terminal: true, at: nowFn()})
		return nil
	}); err != nil {
		t.Fatalf("EmitTerminal: %v", err)
	}
	if th.State() != ProgressStateFinished {
		t.Fatalf("state after EmitTerminal = %v, want ProgressStateFinished", th.State())
	}

	// Any stale Emit or duplicate EmitTerminal after terminal is ignored.
	curNanos.Store(base.Add(500 * time.Millisecond).UnixNano())
	if sent, err := th.Emit(999, func(v int) error {
		emitted = append(emitted, frame{count: v, at: nowFn()})
		return nil
	}); err != nil || sent {
		t.Fatalf("post-terminal Emit: sent=%v err=%v, want false/nil", sent, err)
	}
	if err := th.EmitTerminal(999, func(v int) error {
		emitted = append(emitted, frame{count: v, terminal: true, at: nowFn()})
		return nil
	}); err != nil {
		t.Fatalf("duplicate EmitTerminal: %v", err)
	}

	if len(emitted) != 3 {
		t.Fatalf("total emitted frames = %d (%+v), want 3 (first + 100ms tick + terminal)", len(emitted), emitted)
	}
	last := emitted[len(emitted)-1]
	if !last.terminal || last.count != 550 {
		t.Fatalf("last frame = %+v, want terminal count=550", last)
	}
}

func TestProgressThrottle_MultiSecondRateBoundAndConcurrentRace(t *testing.T) {
	base := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	var curNanos atomic.Int64
	curNanos.Store(base.UnixNano())
	nowFn := func() time.Time { return time.Unix(0, curNanos.Load()).UTC() }

	th := NewProgressThrottle[int](DefaultProgressThrottleInterval, nowFn)
	var emitted []int
	// Simulate 1,000 pushes across 1,000ms (1ms apart):
	// t=0, 100, 200, ..., 900 -> exactly 10 frames (<= 10 Hz) + 1 terminal frame.
	for i := 0; i < 1000; i++ {
		curNanos.Store(base.Add(time.Duration(i) * time.Millisecond).UnixNano())
		_, _ = th.Emit(i+1, func(v int) error {
			emitted = append(emitted, v)
			return nil
		})
	}
	if len(emitted) != 10 {
		t.Fatalf("emitted over 1s = %d, want 10 (<= 10 Hz)", len(emitted))
	}
	if emitted[0] != 1 {
		t.Fatalf("first frame = %d, want 1", emitted[0])
	}
	if err := th.EmitTerminal(1000, func(v int) error {
		emitted = append(emitted, v)
		return nil
	}); err != nil {
		t.Fatalf("EmitTerminal: %v", err)
	}
	if emitted[len(emitted)-1] != 1000 {
		t.Fatalf("terminal frame = %d, want 1000", emitted[len(emitted)-1])
	}

	// Concurrent race check across goroutines pushing intermediate updates + terminal frame.
	raceTh := NewProgressThrottle[int](10*time.Millisecond, nil)
	var (
		mu       sync.Mutex
		sawFirst bool
		sawTerm  bool
		termVal  int
	)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				_, _ = raceTh.Emit(id*100+j, func(int) error {
					mu.Lock()
					sawFirst = true
					mu.Unlock()
					return nil
				})
			}
		}(g)
	}
	wg.Wait()
	_ = raceTh.EmitTerminal(7777, func(v int) error {
		mu.Lock()
		sawTerm = true
		termVal = v
		mu.Unlock()
		return nil
	})
	if !sawFirst || !sawTerm || termVal != 7777 {
		t.Fatalf("concurrent throttle: sawFirst=%v sawTerm=%v termVal=%d", sawFirst, sawTerm, termVal)
	}
}

func TestScannerManager_SourceThrottlesScanProgressAt10Hz(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	store, _, _ := scannerTestStore(t, false)

	// Build a local library with 60 series directories scanned within a frozen virtual clock (< 100ms).
	rootDir := t.TempDir()
	for i := 1; i <= 60; i++ {
		dir := filepath.Join(rootDir, fmt.Sprintf("Series-%03d", i))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "vol01.cbz"), []byte("PK"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lib := database.Library{
		ID:           "lib-throttle-scan",
		Name:         "ThrottleScan",
		ProviderType: database.ProviderLocal,
		RootCID:      "local:" + rootDir,
		RootPath:     rootDir,
		Enabled:      true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}

	base := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	mgr := New(store, nil, nil)
	defer mgr.Close()
	mgr.mu.Lock()
	mgr.progressInterval = DefaultProgressThrottleInterval
	mgr.nowFn = func() time.Time { return base } // frozen clock -> entire scan runs in 0ms virtual time
	mgr.mu.Unlock()

	var (
		evMu   sync.Mutex
		events []ScanProgressEvent
	)
	mgr.AddProgressListener(func(evt ScanProgressEvent) {
		evMu.Lock()
		events = append(events, evt)
		evMu.Unlock()
	})

	run, err := mgr.StartLibrary(ctx, lib.ID, "manual")
	if err != nil {
		t.Fatal(err)
	}
	done := waitScannerRun(t, ctx, mgr, run.ID)
	if done.Status != "success" || done.SeriesSeen != 60 || done.BooksSeen != 60 {
		t.Fatalf("unexpected scan result: %+v", done)
	}

	// Wait briefly for terminal progress listener after finish.
	deadline := time.Now().Add(2 * time.Second)
	for {
		evMu.Lock()
		hasTerminal := len(events) > 0 && events[len(events)-1].Terminal
		evMu.Unlock()
		if hasTerminal || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	evMu.Lock()
	got := append([]ScanProgressEvent(nil), events...)
	evMu.Unlock()

	// With 61 directories (root + 60 series) scanned in 0ms virtual time:
	// - Frame 1: first directory emitted immediately (Directories=1)
	// - Intermediate 60 directories: throttled at source (0 extra DB/listener writes!)
	// - Pre-commit Flush: 1 flushed frame (Directories=61, Series=60, Books=60)
	// - Terminal frame: 1 terminal frame (Terminal=true, Status=success, Series=60, Books=60)
	// Total <= 3 frames instead of 61!
	if len(got) < 2 || len(got) > 3 {
		t.Fatalf("throttled scan emitted %d frames (%+v), want 2..3 (first + optional pre-commit flush + terminal)", len(got), got)
	}
	if got[0].Terminal || got[0].Directories != 1 {
		t.Fatalf("first frame = %+v, want non-terminal Directories=1", got[0])
	}
	last := got[len(got)-1]
	if !last.Terminal || last.Status != "success" || last.Series != 60 || last.Books != 60 || last.Directories != 61 {
		t.Fatalf("terminal frame = %+v, want terminal success with 61 dirs / 60 series / 60 books", last)
	}
}
