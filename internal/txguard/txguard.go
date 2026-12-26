// Package txguard provides lightweight, zero-dependency context tainting to
// detect deadlock-prone or blocking I/O operations invoked while holding a
// main SQLite database write transaction.
package txguard

// INVARIANT(§2.1)

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"testing"
)

type mainDBTxKey struct{}

var (
	violationHookMu sync.RWMutex
	violationHook   func(op string)
)

// SetViolationHook registers an optional callback invoked on violations when
// running in non-panic (production) mode. Passing nil clears the hook.
func SetViolationHook(fn func(op string)) {
	violationHookMu.Lock()
	violationHook = fn
	violationHookMu.Unlock()
}

// MarkMainDBTx returns a derived context tagged as holding an active main
// SQLite database write transaction.
func MarkMainDBTx(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if InMainDBTx(ctx) {
		return ctx
	}
	return context.WithValue(ctx, mainDBTxKey{}, true)
}

// InMainDBTx reports whether ctx is tagged as holding an active main SQLite
// database write transaction.
func InMainDBTx(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(mainDBTxKey{}).(bool)
	return v
}

// AssertNoMainDBTx guards deadlock-prone or blocking I/O entry points against
// being called inside a main SQLite transaction. Under go test or -race builds
// it panics immediately with the full call stack; in production builds it
// records a diagnostic warning without crashing the process.
func AssertNoMainDBTx(ctx context.Context, op string) {
	if !InMainDBTx(ctx) {
		return
	}
	if op == "" {
		op = "forbidden operation"
	}
	handleViolation(op, raceEnabled || testing.Testing())
}

func handleViolation(op string, panicMode bool) {
	if panicMode {
		panic(fmt.Sprintf("txguard violation: %s called while holding main DB tx", op))
	}
	violationHookMu.RLock()
	hook := violationHook
	violationHookMu.RUnlock()
	if hook != nil {
		hook(op)
		return
	}
	slog.Warn("txguard violation: operation called while holding main DB tx", "op", op)
}
