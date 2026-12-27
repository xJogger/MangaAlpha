package netlimit

import (
	"context"
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewDualChannelLimiterBurstDefaultsAndExplicit(t *testing.T) {
	if got := NewDualChannelLimiter(1, 1).Burst(); got != 1 {
		t.Fatalf("explicit burst=1: got %d, want 1", got)
	}
	if got := NewDualChannelLimiter(5, 1).Burst(); got != 1 {
		t.Fatalf("explicit burst=1 with rps=5: got %d, want 1", got)
	}
	if got := NewDualChannelLimiter(1, 20).Burst(); got != 20 {
		t.Fatalf("explicit burst=20: got %d, want 20", got)
	}
	if got := NewDualChannelLimiter(0.5, 0).Burst(); got != 2 {
		t.Fatalf("auto burst for rps=0.5: got %d, want 2", got)
	}
	if got := NewDualChannelLimiter(6.2, 0).Burst(); got != 7 {
		t.Fatalf("auto burst for rps=6.2: got %d, want 7", got)
	}
	if got := NewDualChannelLimiter(math.NaN(), 0).Burst(); got != 8 {
		t.Fatalf("auto burst for NaN rps: got %d, want 8", got)
	}
	if got := NewDualChannelLimiter(math.Inf(1), -1).Burst(); got != 8 {
		t.Fatalf("auto burst for +Inf rps: got %d, want 8", got)
	}
	var nilLim *DualChannelLimiter
	if nilLim.Burst() != 0 || nilLim.HighWaiters() != 0 {
		t.Fatal("nil limiter must return zero Burst and HighWaiters")
	}
	if err := nilLim.Wait(context.Background()); err != nil {
		t.Fatalf("nil limiter Wait: %v", err)
	}
}

func TestContextPriorityTagging(t *testing.T) {
	var nilCtx context.Context
	if IsLowPriority(nilCtx) {
		t.Fatal("nil context must not be low priority")
	}
	bg := context.Background()
	if IsLowPriority(bg) {
		t.Fatal("background context must default to high priority")
	}
	low := WithLowPriority(bg)
	if !IsLowPriority(low) {
		t.Fatal("WithLowPriority context must report IsLowPriority=true")
	}
	derived, cancel := context.WithTimeout(low, time.Second)
	defer cancel()
	if !IsLowPriority(derived) {
		t.Fatal("derived context must inherit low priority")
	}
	if !IsLowPriority(WithLowPriority(nilCtx)) {
		t.Fatal("WithLowPriority(nil) must return valid low-priority context")
	}
	hi := WithHighPriority(low)
	if IsLowPriority(hi) {
		t.Fatal("WithHighPriority must override inherited WithLowPriority")
	}
	if IsLowPriority(WithHighPriority(nilCtx)) {
		t.Fatal("WithHighPriority(nil) must not be low priority")
	}
	prom, promote := WithPromotableLowPriority(bg)
	if !IsLowPriority(prom) {
		t.Fatal("WithPromotableLowPriority must start as low priority")
	}
	propCtx, propCancel := context.WithCancel(bg)
	defer propCancel()
	child, _ := PropagatePriority(propCtx, prom)
	if !IsLowPriority(child) {
		t.Fatal("PropagatePriority from low-priority parent must start low priority")
	}
	promote()
	promote() // idempotent
	if IsLowPriority(prom) || IsLowPriority(child) {
		t.Fatal("promoting parent must upgrade both parent and propagated child to high priority")
	}
	hiChild, _ := PropagatePriority(WithLowPriority(bg), hi)
	if IsLowPriority(hiChild) {
		t.Fatal("PropagatePriority from high-priority src must yield high-priority dst")
	}
}

func TestDualChannelLimiter_HighPreemptsAlreadyQueuedLow(t *testing.T) {
	// rps=10 (100ms/token), burst=1 -> consume initial token immediately.
	lim := NewDualChannelLimiter(10, 1)
	if err := lim.WaitHigh(context.Background()); err != nil {
		t.Fatalf("drain initial token: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	var (
		mu    sync.Mutex
		order []string
	)
	record := func(tag string) {
		mu.Lock()
		order = append(order, tag)
		mu.Unlock()
	}

	var wg sync.WaitGroup
	// Queue low-priority caller FIRST before high-priority caller arrives.
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := lim.Wait(WithLowPriority(ctx)); err != nil {
			t.Errorf("WaitLow: %v", err)
			return
		}
		record("low")
	}()

	// Wait until low waiter is queued.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		lim.mu.Lock()
		lowLen := len(lim.lowQueue)
		lim.mu.Unlock()
		if lowLen == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}

	// Enqueue high-priority caller AFTER low-priority caller; high MUST still win the next token.
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := lim.Wait(ctx); err != nil {
			t.Errorf("WaitHigh: %v", err)
			return
		}
		record("high")
	}()

	wg.Wait()
	if len(order) != 2 || order[0] != "high" || order[1] != "low" {
		t.Fatalf("expected high to preempt already-queued low, got order=%v", order)
	}
}

func TestDualChannelLimiter_LowCancelReleasesImmediatelyWithoutTokenLeak(t *testing.T) {
	// rps=5 (200ms/token), burst=1 -> consume initial token.
	lim := NewDualChannelLimiter(5, 1)
	if err := lim.WaitHigh(context.Background()); err != nil {
		t.Fatalf("drain token: %v", err)
	}

	lowCtx, lowCancel := context.WithCancel(WithLowPriority(context.Background()))
	lowErrCh := make(chan error, 1)
	go func() {
		lowErrCh <- lim.Wait(lowCtx)
	}()

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		lim.mu.Lock()
		n := len(lim.lowQueue)
		lim.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}

	cancelStart := time.Now()
	lowCancel()
	select {
	case err := <-lowErrCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if elapsed := time.Since(cancelStart); elapsed > 20*time.Millisecond {
			t.Fatalf("canceled WaitLow took %v to return, want < 20ms", elapsed)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled WaitLow did not return promptly")
	}

	// Wait slightly past 1 token refill interval and verify the bucket still holds a full token
	// (the canceled low waiter did not consume or leak it).
	time.Sleep(240 * time.Millisecond)
	hiStart := time.Now()
	if err := lim.WaitHigh(context.Background()); err != nil {
		t.Fatalf("WaitHigh after canceled WaitLow: %v", err)
	}
	if elapsed := time.Since(hiStart); elapsed > 30*time.Millisecond {
		t.Fatalf("WaitHigh waited %v after full refill; canceled WaitLow leaked a token", elapsed)
	}

	// Ensure timer is cleaned up when idle.
	lim.mu.Lock()
	hasTimer := lim.refillTimer != nil
	queued := len(lim.highQueue) + len(lim.lowQueue)
	lim.mu.Unlock()
	if hasTimer || queued != 0 {
		t.Fatalf("expected clean idle state, hasTimer=%v queued=%d", hasTimer, queued)
	}
}

func TestDualChannelLimiter_BurstOneThrottling(t *testing.T) {
	// rps=20 (50ms/token), burst=1 -> 1st immediate, 2nd..5th require >= 4*50ms = 200ms (with clock margin).
	lim := NewDualChannelLimiter(20, 1)
	start := time.Now()
	for i := range 5 {
		if err := lim.WaitHigh(context.Background()); err != nil {
			t.Fatalf("WaitHigh #%d: %v", i, err)
		}
	}
	elapsed := time.Since(start)
	if elapsed < 170*time.Millisecond {
		t.Fatalf("burst=1 rps=20 allowed 5 tokens in %v, want >= 170ms", elapsed)
	}
}

func TestDualChannelLimiter_ConcurrentCancelAndRaceStress(t *testing.T) {
	lim := NewDualChannelLimiter(200, 2)
	var (
		wg        sync.WaitGroup
		succeeded atomic.Int32
		canceled  atomic.Int32
	)
	for i := range 40 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			base := context.Background()
			if idx%2 == 0 {
				base = WithLowPriority(base)
			}
			var (
				ctx    context.Context
				cancel context.CancelFunc
			)
			if idx%3 == 0 {
				ctx, cancel = context.WithTimeout(base, 5*time.Millisecond)
			} else {
				ctx, cancel = context.WithTimeout(base, 2*time.Second)
			}
			defer cancel()
			if err := lim.Wait(ctx); err != nil {
				canceled.Add(1)
			} else {
				succeeded.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if succeeded.Load() == 0 {
		t.Fatal("expected at least some concurrent waiters to succeed")
	}
	if lim.HighWaiters() != 0 {
		t.Fatalf("expected 0 remaining HighWaiters, got %d", lim.HighWaiters())
	}
}

func TestDualChannelLimiter_DynamicPromoteMovesQueuedLowAheadOfEarlierLow(t *testing.T) {
	// rps=12 (~83ms/token), burst=1 -> consume initial token immediately.
	lim := NewDualChannelLimiter(12, 1)
	if err := lim.WaitHigh(context.Background()); err != nil {
		t.Fatalf("drain initial token: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	var (
		mu    sync.Mutex
		order []string
	)
	record := func(tag string) {
		mu.Lock()
		order = append(order, tag)
		mu.Unlock()
	}

	var wg sync.WaitGroup
	// Enqueue low-A FIRST.
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := lim.Wait(WithLowPriority(ctx)); err != nil {
			t.Errorf("low-A Wait: %v", err)
			return
		}
		record("low-A")
	}()

	waitLowQueueLen := func(want int) {
		t.Helper()
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			lim.mu.Lock()
			n := len(lim.lowQueue)
			lim.mu.Unlock()
			if n >= want {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatalf("timed out waiting for lowQueue len >= %d", want)
	}
	waitLowQueueLen(1)

	// Enqueue promotable low-B SECOND (behind low-A in lowQueue).
	promCtx, promoteB := WithPromotableLowPriority(ctx)
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := lim.Wait(promCtx); err != nil {
			t.Errorf("low-B Wait: %v", err)
			return
		}
		record("promoted-B")
	}()
	waitLowQueueLen(2)

	// Promote low-B while still queued -> must jump to highQueue and beat low-A.
	promoteB()
	if got := lim.HighWaiters(); got != 1 {
		t.Fatalf("expected HighWaiters=1 immediately after promoteB, got %d", got)
	}

	wg.Wait()
	if len(order) != 2 || order[0] != "promoted-B" || order[1] != "low-A" {
		t.Fatalf("expected promoted-B to leapfrog earlier low-A, got order=%v", order)
	}
	if lim.HighWaiters() != 0 {
		t.Fatalf("expected HighWaiters=0 after completion, got %d", lim.HighWaiters())
	}
}

func TestDualChannelLimiter_ConcurrentPromoteAndCancelRaceStress(t *testing.T) {
	lim := NewDualChannelLimiter(120, 1)
	if err := lim.WaitHigh(context.Background()); err != nil {
		t.Fatalf("drain token: %v", err)
	}

	var wg sync.WaitGroup
	for i := range 60 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			base, cancel := context.WithTimeout(context.Background(), time.Duration(3+(idx%7))*time.Millisecond)
			defer cancel()
			pCtx, promote := WithPromotableLowPriority(base)
			go func() {
				time.Sleep(time.Duration(idx%5) * time.Millisecond)
				promote()
			}()
			_ = lim.Wait(pCtx)
		}(i)
	}
	wg.Wait()

	if lim.HighWaiters() != 0 {
		t.Fatalf("expected HighWaiters=0 after concurrent promote/cancel stress, got %d", lim.HighWaiters())
	}
	lim.mu.Lock()
	queued := len(lim.highQueue) + len(lim.lowQueue)
	hasTimer := lim.refillTimer != nil
	lim.mu.Unlock()
	if queued != 0 || hasTimer {
		t.Fatalf("expected clean idle limiter after stress, queued=%d hasTimer=%v", queued, hasTimer)
	}
}

func TestDualChannelLimiter_ExtremeRatesAndBurstDoNotOverflowOrSpin(t *testing.T) {
	// Tiny positive rate (1e-15) must clamp instead of overflowing int64 duration into a 1us spin loop.
	tiny := NewDualChannelLimiter(1e-15, 1)
	if tiny.rps < minRatePerSecond {
		t.Fatalf("tiny rps = %v, want >= %v", tiny.rps, minRatePerSecond)
	}
	if err := tiny.WaitHigh(context.Background()); err != nil {
		t.Fatalf("drain tiny initial token: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := tiny.WaitHigh(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second WaitHigh on clamped slow limiter = %v, want DeadlineExceeded", err)
	}

	// Huge rate and huge explicit burst must clamp safely.
	huge := NewDualChannelLimiter(1e30, math.MaxInt)
	if huge.rps > maxRatePerSecond {
		t.Fatalf("huge rps = %v, want <= %v", huge.rps, maxRatePerSecond)
	}
	if huge.Burst() != maxAutoBurst {
		t.Fatalf("huge burst = %d, want %d", huge.Burst(), maxAutoBurst)
	}
}
