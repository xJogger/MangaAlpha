package scanner

import (
	"sync"
	"time"
)

// DefaultProgressThrottleInterval enforces <= 10 Hz source-side emission for
// high-frequency progress streams while preserving immediate delivery of the
// first and terminal frames.
const DefaultProgressThrottleInterval = 100 * time.Millisecond

// ProgressThrottleState models the lifecycle of a ProgressThrottle using a narrow enum.
type ProgressThrottleState uint8

const (
	ProgressStateIdle ProgressThrottleState = iota
	ProgressStateActive
	ProgressStateFinished
)

// ProgressThrottle throttles high-frequency progress updates at the data source:
//   - The first frame is always emitted immediately.
//   - Intermediate frames are emitted at most once per minInterval (default 100ms, <= 10 Hz);
//     suppressed updates overwrite a single pending slot without spawning goroutines.
//   - Terminal frames (completed / failed / canceled) are unconditionally emitted
//     immediately with exact final values and are never dropped.
type ProgressThrottle[T any] struct {
	mu          sync.Mutex
	minInterval time.Duration
	nowFn       func() time.Time
	state       ProgressThrottleState
	lastEmit    time.Time
	hasPending  bool
	pending     T
}

// NewProgressThrottle creates a thread-safe, leak-free source-side progress throttler.
// When minInterval <= 0, DefaultProgressThrottleInterval (100ms / 10 Hz) is used.
// When nowFn is nil, time.Now is used.
func NewProgressThrottle[T any](minInterval time.Duration, nowFn func() time.Time) *ProgressThrottle[T] {
	if minInterval <= 0 {
		minInterval = DefaultProgressThrottleInterval
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	return &ProgressThrottle[T]{
		minInterval: minInterval,
		nowFn:       nowFn,
		state:       ProgressStateIdle,
	}
}

// Emit invokes emit immediately for the first frame or once minInterval has elapsed
// since the previous emission; otherwise it coalesces value into the pending slot.
func (p *ProgressThrottle[T]) Emit(value T, emit func(T) error) (bool, error) {
	if p == nil || emit == nil {
		return false, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state == ProgressStateFinished {
		return false, nil
	}
	now := p.nowFn()
	if p.state == ProgressStateIdle || now.Sub(p.lastEmit) >= p.minInterval {
		p.state = ProgressStateActive
		p.lastEmit = now
		p.hasPending = false
		var zero T
		p.pending = zero
		return true, emit(value)
	}
	p.pending = value
	p.hasPending = true
	return false, nil
}

// Flush immediately delivers the latest coalesced pending frame (if any) without
// closing the stream, so pre-commit checkpoints observe exact latest counters.
func (p *ProgressThrottle[T]) Flush(emit func(T) error) (bool, error) {
	if p == nil || emit == nil {
		return false, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state == ProgressStateFinished || !p.hasPending {
		return false, nil
	}
	val := p.pending
	var zero T
	p.pending = zero
	p.hasPending = false
	p.lastEmit = p.nowFn()
	return true, emit(val)
}

// EmitTerminal unconditionally delivers the final frame once and transitions the
// throttler to ProgressStateFinished so no later stale frames can follow it.
func (p *ProgressThrottle[T]) EmitTerminal(value T, emit func(T) error) error {
	if p == nil || emit == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state == ProgressStateFinished {
		return nil
	}
	p.state = ProgressStateFinished
	p.lastEmit = p.nowFn()
	p.hasPending = false
	var zero T
	p.pending = zero
	return emit(value)
}

// State returns the current lifecycle state of the throttler.
func (p *ProgressThrottle[T]) State() ProgressThrottleState {
	if p == nil {
		return ProgressStateFinished
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state
}
