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
	maxAutoBurst         = 1_000_000
	tokenEpsilon         = 1e-9
)

type priorityKey struct{}

// WithLowPriority tags ctx so DualChannelLimiter.Wait routes through the low-priority channel.
func WithLowPriority(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, priorityKey{}, true)
}

// IsLowPriority reports whether ctx is tagged for background/low-priority pacing.
func IsLowPriority(ctx context.Context) bool {
	return ctx != nil && ctx.Value(priorityKey{}) == true
}

type tokenWaiter struct {
	ch chan struct{}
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

// NewDualChannelLimiter creates a DualChannelLimiter at rps requests/second.
// When burst <= 0, burst defaults to max(2, ceil(rps)).
// When burst >= 1, the explicit burst size is preserved verbatim (e.g. burst=1 for 115).
func NewDualChannelLimiter(rps float64, burst int) *DualChannelLimiter {
	if math.IsNaN(rps) || math.IsInf(rps, 0) || rps <= 0 {
		rps = defaultRatePerSecond
	}
	if burst <= 0 {
		if rps >= float64(maxAutoBurst) {
			burst = maxAutoBurst
		} else {
			burst = max(2, int(math.Ceil(rps)))
		}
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

// Wait acquires a token using WaitLow when ctx carries WithLowPriority, otherwise WaitHigh.
func (l *DualChannelLimiter) Wait(ctx context.Context) error {
	if IsLowPriority(ctx) {
		return l.WaitLow(ctx)
	}
	return l.WaitHigh(ctx)
}

// WaitHigh acquires a token on the interactive high-priority channel.
func (l *DualChannelLimiter) WaitHigh(ctx context.Context) error {
	return l.waitPriority(ctx, true)
}

// WaitLow acquires a token on the background low-priority channel, yielding to all
// queued high-priority callers.
func (l *DualChannelLimiter) WaitLow(ctx context.Context) error {
	return l.waitPriority(ctx, false)
}

func (l *DualChannelLimiter) waitPriority(ctx context.Context, high bool) error {
	if l == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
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

	w := &tokenWaiter{ch: make(chan struct{})}
	if high {
		l.highQueue = append(l.highQueue, w)
		l.highWaiters.Add(1)
	} else {
		l.lowQueue = append(l.lowQueue, w)
	}
	l.dispatchLocked(now)
	l.mu.Unlock()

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
			if l.removeWaiterLocked(w, high) && high {
				l.highWaiters.Add(-1)
			}
			l.dispatchLocked(time.Now())
			l.mu.Unlock()
			return ctx.Err()
		}
	}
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
	waitDur := time.Duration(math.Ceil((need / l.rps) * float64(time.Second)))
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
