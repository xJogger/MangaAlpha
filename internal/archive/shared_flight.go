package archive

// INVARIANT(§3.4)

import (
	"context"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/netlimit"
)

// serviceLifecycle bounds detached singleflight index/downurl goroutines to Service.Close()
// so teardown aborts in-flight remote work immediately and waits for goroutines to exit.
type serviceLifecycle struct {
	mu     sync.Mutex
	closed bool
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func newServiceLifecycle() *serviceLifecycle {
	ctx, cancel := context.WithCancel(context.Background())
	return &serviceLifecycle{
		ctx:    ctx,
		cancel: cancel,
	}
}

func (l *serviceLifecycle) start() (context.Context, func(), bool) {
	if l == nil {
		return context.Background(), func() {}, true
	}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil, nil, false
	}
	l.wg.Add(1)
	ctx := l.ctx
	l.mu.Unlock()
	return ctx, l.wg.Done, true
}

func (l *serviceLifecycle) cancelOnly() {
	if l == nil {
		return
	}
	l.mu.Lock()
	if !l.closed {
		l.closed = true
		l.cancel()
	}
	l.mu.Unlock()
}

func (l *serviceLifecycle) wait() {
	if l == nil {
		return
	}
	l.wg.Wait()
}

type serviceLifecycleKey struct{}

func withServiceLifecycle(ctx context.Context, lc *serviceLifecycle) context.Context {
	if lc == nil {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, serviceLifecycleKey{}, lc)
}

func serviceLifecycleFromContext(ctx context.Context) *serviceLifecycle {
	if ctx == nil {
		return nil
	}
	lc, _ := ctx.Value(serviceLifecycleKey{}).(*serviceLifecycle)
	return lc
}

type sharedFlight struct {
	done    chan struct{}
	val     any
	err     error
	lowPrio bool
	promote func()
}

// sharedFlightGroup coalesces concurrent detached archive index builds and 115 downurl
// refreshes while eliminating priority inversion (a joining high-priority caller promotes
// an in-flight low-priority execution via netlimit) and bounding lifetime to serviceLifecycle.
type sharedFlightGroup struct {
	mu      sync.Mutex
	flights map[string]*sharedFlight
}

func (g *sharedFlightGroup) do(
	ctx context.Context,
	lifecycle *serviceLifecycle,
	timeout time.Duration,
	key string,
	fn func(context.Context) (any, error),
) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	callerLow := netlimit.IsLowPriority(ctx)

	g.mu.Lock()
	if existing := g.flights[key]; existing != nil {
		needPromote := !callerLow && existing.lowPrio
		promoteFn := existing.promote
		g.mu.Unlock()
		if needPromote && promoteFn != nil {
			promoteFn()
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-existing.done:
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return existing.val, existing.err
		}
	}

	lifeCtx, doneWG, ok := lifecycle.start()
	if !ok {
		g.mu.Unlock()
		return nil, context.Canceled
	}
	detached := context.WithoutCancel(ctx)
	buildCtx, timeoutCancel := context.WithTimeout(detached, timeout)
	stopLife := context.AfterFunc(lifeCtx, timeoutCancel)
	buildCtx, promoteFn := netlimit.PropagatePriority(buildCtx, ctx)

	flight := &sharedFlight{
		done:    make(chan struct{}),
		lowPrio: callerLow,
		promote: promoteFn,
	}
	if g.flights == nil {
		g.flights = make(map[string]*sharedFlight)
	}
	g.flights[key] = flight
	g.mu.Unlock()

	go func() {
		defer doneWG()
		defer stopLife()
		defer timeoutCancel()
		val, err := fn(buildCtx)
		g.mu.Lock()
		flight.val = val
		flight.err = err
		if g.flights[key] == flight {
			delete(g.flights, key)
		}
		close(flight.done)
		g.mu.Unlock()
	}()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-lifeCtx.Done():
		return nil, context.Canceled
	case <-flight.done:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return flight.val, flight.err
	}
}
