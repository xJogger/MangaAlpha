// Dual-channel per-account priority rate limiter shared between background Google Drive
// scanning/covers/Kobo (low priority) and interactive page reading (high priority).
// INVARIANT(§3.4, §5.1)

package gdrive

import (
	"context"
	"math"
	"sync"
	"sync/atomic"

	"golang.org/x/time/rate"
)

const (
	defaultRatePerSecond = 8.0
	minRatePerSecond     = 0.5
	maxRatePerSecond     = 100.0
)

// DualChannelLimiter prioritizes interactive high-priority readers ahead of background
// ListR scans, cover extraction, and Kobo preconversion on the same Google Drive account.
type DualChannelLimiter struct {
	lim *rate.Limiter

	highWaiters atomic.Int32
	mu          sync.Mutex
	highIdle    chan struct{}
}

// NewDualChannelLimiter creates a DualChannelLimiter configured at rps requests/second.
func NewDualChannelLimiter(rps float64) *DualChannelLimiter {
	rps = clampRatePerSecond(rps)
	burst := max(2, int(math.Ceil(rps)))
	ch := make(chan struct{})
	close(ch)
	return &DualChannelLimiter{
		lim:      rate.NewLimiter(rate.Limit(rps), burst),
		highIdle: ch,
	}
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

// WaitHigh acquires a rate token on the interactive high-priority channel.
// While any high-priority caller is waiting, WaitLow callers yield until highWaiters drains.
func (l *DualChannelLimiter) WaitHigh(ctx context.Context) error {
	if l == nil || l.lim == nil {
		return nil
	}
	l.mu.Lock()
	if l.highWaiters.Add(1) == 1 {
		l.highIdle = make(chan struct{})
	}
	l.mu.Unlock()

	defer func() {
		l.mu.Lock()
		if l.highWaiters.Add(-1) == 0 {
			close(l.highIdle)
		}
		l.mu.Unlock()
	}()

	return l.lim.Wait(ctx)
}

// WaitLow yields whenever interactive high-priority reads are active, then acquires a token.
func (l *DualChannelLimiter) WaitLow(ctx context.Context) error {
	if l == nil || l.lim == nil {
		return nil
	}
	for {
		if l.highWaiters.Load() == 0 {
			break
		}
		l.mu.Lock()
		waitCh := l.highIdle
		active := l.highWaiters.Load() > 0
		l.mu.Unlock()
		if !active {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-waitCh:
		}
	}
	return l.lim.Wait(ctx)
}
