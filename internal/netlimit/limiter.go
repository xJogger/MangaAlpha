// Package netlimit provides a pure-stdlib two-priority token-bucket rate limiter
// shared across remote storage sources (115, WebDAV, Google Drive, remote mounts)
// so interactive foreground reads preempt background scans, prefetches, covers,
// and Kobo preconversion without token leaks.

package netlimit

import (
	"context"
	"math"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultRatePerSecond = 8.0
	minRatePerSecond     = 0.05
	maxRatePerSecond     = 1000.0
	maxAutoBurst         = 1_000_000
	tokenEpsilon         = 1e-9
	maxRefillWait        = time.Hour
)

type priorityKey struct{}

type priorityMode uint8

const (
	priorityModeHigh priorityMode = 1
	priorityModeLow  priorityMode = 2
)

type priorityState struct {
	promoted atomic.Bool
	mu       sync.Mutex
	nextID   uint64
	hooks    map[uint64]func()
}

func (s *priorityState) promote() {
	if s == nil || !s.promoted.CompareAndSwap(false, true) {
		return
	}
	s.mu.Lock()
	hooks := s.hooks
	s.hooks = nil
	s.mu.Unlock()
	for _, fn := range hooks {
		fn()
	}
}

func (s *priorityState) register(fn func()) (unregister func(), alreadyPromoted bool) {
	if s == nil || fn == nil {
		return nil, false
	}
	if s.promoted.Load() {
		return nil, true
	}
	s.mu.Lock()
	if s.promoted.Load() {
		s.mu.Unlock()
		return nil, true
	}
	if s.hooks == nil {
		s.hooks = make(map[uint64]func(), 1)
	}
	s.nextID++
	id := s.nextID
	s.hooks[id] = fn
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.hooks, id)
		s.mu.Unlock()
	}, false
}

// WithHighPriority explicitly tags ctx as high-priority, overriding any inherited
// low-priority tag on parent contexts.
func WithHighPriority(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, priorityKey{}, priorityModeHigh)
}

// WithLowPriority tags ctx so DualChannelLimiter.Wait routes through the low-priority channel.
func WithLowPriority(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, priorityKey{}, priorityModeLow)
}

// WithPromotableLowPriority tags ctx as low-priority and returns an idempotent promote
// function that atomically upgrades this context—and any waiter already queued in
// DualChannelLimiter.lowQueue—into the high-priority channel.
func WithPromotableLowPriority(ctx context.Context) (context.Context, func()) {
	if ctx == nil {
		ctx = context.Background()
	}
	st := &priorityState{}
	return context.WithValue(ctx, priorityKey{}, st), st.promote
}

// PropagatePriority copies priority semantics (including dynamic promotion) from src onto dst.
// When src is low-priority, dst becomes promotable low-priority and promoting either src or the
// returned promote callback upgrades dst. When src is high-priority, dst is tagged WithHighPriority.
func PropagatePriority(dst, src context.Context) (context.Context, func()) {
	if dst == nil {
		dst = context.Background()
	}
	if !IsLowPriority(src) {
		return WithHighPriority(dst), func() {}
	}
	out, promote := WithPromotableLowPriority(dst)
	if parent, ok := src.Value(priorityKey{}).(*priorityState); ok && parent != nil {
		unreg, already := parent.register(promote)
		if already {
			promote()
		} else if unreg != nil && dst.Done() != nil {
			context.AfterFunc(dst, unreg)
		}
	}
	return out, promote
}

// IsLowPriority reports whether ctx is currently tagged for background/low-priority pacing.
func IsLowPriority(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	switch v := ctx.Value(priorityKey{}).(type) {
	case priorityMode:
		return v == priorityModeLow
	case *priorityState:
		return v != nil && !v.promoted.Load()
	default:
		return false
	}
}

type tokenWaiter struct {
	ch   chan struct{}
	high bool // guarded by DualChannelLimiter.mu
}

// DualChannelLimiter implements a strict two-priority token bucket using only the
// Go standard library. WaitHigh callers always receive refilled tokens before WaitLow
// callers, even when low-priority callers entered the queue earlier.
type DualChannelLimiter struct {
	rps   float64
	burst int

	highWaiters atomic.Int32

	mu          sync.Mutex
	tokens      float64
	last        time.Time
	highQueue   []*tokenWaiter
	lowQueue    []*tokenWaiter
	refillTimer *time.Timer
	timerGen    uint64
}

func clampRatePerSecond(rps float64) float64 {
	if math.IsNaN(rps) || math.IsInf(rps, 0) || rps <= 0 {
		return defaultRatePerSecond
	}
	if rps < minRatePerSecond {
		return minRatePerSecond
	}
	if rps > maxRatePerSecond {
		return maxRatePerSecond
	}
	return rps
}

// NewDualChannelLimiter creates a DualChannelLimiter at rps requests/second.
// When burst <= 0, burst defaults to max(2, ceil(rps)).
// When burst >= 1, the explicit burst size is preserved verbatim (clamped at maxAutoBurst).
func NewDualChannelLimiter(rps float64, burst int) *DualChannelLimiter {
	rps = clampRatePerSecond(rps)
	if burst <= 0 {
		if rps >= float64(maxAutoBurst) {
			burst = maxAutoBurst
		} else {
			burst = max(2, int(math.Ceil(rps)))
		}
	} else if burst > maxAutoBurst {
		burst = maxAutoBurst
	}
	return &DualChannelLimiter{
		rps:    rps,
		burst:  burst,
		tokens: float64(burst),
		last:   time.Now(),
	}
}

// Burst returns the configured token-bucket burst capacity.
func (l *DualChannelLimiter) Burst() int {
	if l == nil {
		return 0
	}
	return l.burst
}

// HighWaiters reports the number of currently queued high-priority waiters.
func (l *DualChannelLimiter) HighWaiters() int32 {
	if l == nil {
		return 0
	}
	return l.highWaiters.Load()
}

// Wait acquires a token using WaitLow when ctx carries a low-priority tag (supporting
// dynamic in-flight promotion for WithPromotableLowPriority), otherwise WaitHigh.
func (l *DualChannelLimiter) Wait(ctx context.Context) error {
	if ctx != nil {
		switch v := ctx.Value(priorityKey{}).(type) {
		case priorityMode:
			if v == priorityModeLow {
				return l.waitPriority(ctx, false, nil)
			}
		case *priorityState:
			if v != nil && !v.promoted.Load() {
				return l.waitPriority(ctx, false, v)
			}
		}
	}
	return l.waitPriority(ctx, true, nil)
}

// WaitHigh acquires a token on the interactive high-priority channel.
func (l *DualChannelLimiter) WaitHigh(ctx context.Context) error {
	return l.waitPriority(ctx, true, nil)
}

// WaitLow acquires a token on the background low-priority channel, yielding to all
// queued high-priority callers.
func (l *DualChannelLimiter) WaitLow(ctx context.Context) error {
	var state *priorityState
	if ctx != nil {
		if st, ok := ctx.Value(priorityKey{}).(*priorityState); ok {
			state = st
		}
	}
	return l.waitPriority(ctx, false, state)
}

func (l *DualChannelLimiter) waitPriority(ctx context.Context, high bool, state *priorityState) error {
	if l == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !high && state != nil && state.promoted.Load() {
		high = true
		state = nil
	}

	now := time.Now()
	l.mu.Lock()
	l.refillLocked(now)

	if high {
		if len(l.highQueue) == 0 && l.tokens >= 1.0-tokenEpsilon {
			l.tokens = max(0, l.tokens-1.0)
			l.mu.Unlock()
			return nil
		}
	} else {
		if len(l.highQueue) == 0 && len(l.lowQueue) == 0 && l.tokens >= 1.0-tokenEpsilon {
			l.tokens = max(0, l.tokens-1.0)
			l.mu.Unlock()
			return nil
		}
	}

	w := &tokenWaiter{ch: make(chan struct{}), high: high}
	if high {
		l.highQueue = append(l.highQueue, w)
		l.highWaiters.Add(1)
	} else {
		l.lowQueue = append(l.lowQueue, w)
	}
	l.dispatchLocked(now)
	l.mu.Unlock()

	if !high && state != nil {
		unreg, already := state.register(func() { l.promoteWaiter(w) })
		if already {
			l.promoteWaiter(w)
		} else if unreg != nil {
			defer unreg()
		}
	}

	select {
	case <-w.ch:
		return nil
	case <-ctx.Done():
		l.mu.Lock()
		select {
		case <-w.ch:
			// Token was concurrently granted right as ctx canceled: refund it so
			// canceled callers never leak bucket capacity.
			l.tokens = min(float64(l.burst), l.tokens+1.0)
			l.dispatchLocked(time.Now())
			l.mu.Unlock()
			return ctx.Err()
		default:
			isHigh := w.high
			if l.removeWaiterLocked(w, isHigh) && isHigh {
				l.highWaiters.Add(-1)
			}
			l.dispatchLocked(time.Now())
			l.mu.Unlock()
			return ctx.Err()
		}
	}
}

// promoteWaiter atomically moves a still-queued waiter from lowQueue to highQueue
// and re-runs dispatchLocked so foreground callers joining a low-priority flight
// are never stuck behind background traffic.
func (l *DualChannelLimiter) promoteWaiter(w *tokenWaiter) {
	if l == nil || w == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	select {
	case <-w.ch:
		return
	default:
	}
	if w.high {
		return
	}
	if !l.removeWaiterLocked(w, false) {
		return
	}
	w.high = true
	l.highQueue = append(l.highQueue, w)
	l.highWaiters.Add(1)
	l.dispatchLocked(time.Now())
}

func (l *DualChannelLimiter) refillLocked(now time.Time) {
	if now.After(l.last) {
		elapsed := now.Sub(l.last).Seconds()
		l.tokens = min(float64(l.burst), l.tokens+elapsed*l.rps)
		l.last = now
	}
}

func (l *DualChannelLimiter) dispatchLocked(now time.Time) {
	l.refillLocked(now)
	for l.tokens >= 1.0-tokenEpsilon {
		var next *tokenWaiter
		if len(l.highQueue) > 0 {
			next = l.highQueue[0]
			l.highQueue[0] = nil
			l.highQueue = l.highQueue[1:]
			if len(l.highQueue) == 0 {
				l.highQueue = nil
			}
			l.highWaiters.Add(-1)
		} else if len(l.lowQueue) > 0 {
			next = l.lowQueue[0]
			l.lowQueue[0] = nil
			l.lowQueue = l.lowQueue[1:]
			if len(l.lowQueue) == 0 {
				l.lowQueue = nil
			}
		} else {
			break
		}
		l.tokens = max(0, l.tokens-1.0)
		close(next.ch)
	}

	if len(l.highQueue) == 0 && len(l.lowQueue) == 0 {
		if l.refillTimer != nil {
			l.refillTimer.Stop()
			l.refillTimer = nil
			l.timerGen++
		}
		return
	}

	need := 1.0 - l.tokens
	if need < 0 {
		need = 0
	}
	waitSec := need / l.rps
	var waitDur time.Duration
	if math.IsNaN(waitSec) || math.IsInf(waitSec, 0) || waitSec*float64(time.Second) >= float64(maxRefillWait) {
		waitDur = maxRefillWait
	} else {
		waitDur = time.Duration(math.Ceil(waitSec * float64(time.Second)))
	}
	if waitDur < time.Microsecond {
		waitDur = time.Microsecond
	}
	l.scheduleTimerLocked(waitDur)
}

func (l *DualChannelLimiter) scheduleTimerLocked(wait time.Duration) {
	if l.refillTimer != nil {
		l.refillTimer.Stop()
	}
	l.timerGen++
	gen := l.timerGen
	l.refillTimer = time.AfterFunc(wait, func() {
		l.mu.Lock()
		if l.timerGen != gen {
			l.mu.Unlock()
			return
		}
		l.refillTimer = nil
		l.dispatchLocked(time.Now())
		l.mu.Unlock()
	})
}

func (l *DualChannelLimiter) removeWaiterLocked(target *tokenWaiter, high bool) bool {
	if high {
		for i, w := range l.highQueue {
			if w == target {
				copy(l.highQueue[i:], l.highQueue[i+1:])
				l.highQueue[len(l.highQueue)-1] = nil
				l.highQueue = l.highQueue[:len(l.highQueue)-1]
				if len(l.highQueue) == 0 {
					l.highQueue = nil
				}
				return true
			}
		}
		return false
	}
	for i, w := range l.lowQueue {
		if w == target {
			copy(l.lowQueue[i:], l.lowQueue[i+1:])
			l.lowQueue[len(l.lowQueue)-1] = nil
			l.lowQueue = l.lowQueue[:len(l.lowQueue)-1]
			if len(l.lowQueue) == 0 {
				l.lowQueue = nil
			}
			return true
		}
	}
	return false
}
