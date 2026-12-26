package txguard

import (
	"context"
	"strings"
	"testing"
)

func TestMarkAndInMainDBTx(t *testing.T) {
	t.Parallel()

	var nilCtx context.Context
	if InMainDBTx(nilCtx) {
		t.Fatal("nil context must not report InMainDBTx")
	}
	base := context.Background()
	if InMainDBTx(base) {
		t.Fatal("plain context must not report InMainDBTx")
	}

	marked := MarkMainDBTx(base)
	if !InMainDBTx(marked) {
		t.Fatal("marked context must report InMainDBTx")
	}
	// Idempotent marking returns the same context without extra wrapping.
	if MarkMainDBTx(marked) != marked {
		t.Fatal("re-marking an already marked context must be idempotent")
	}
	// Derived child contexts inherit the marker.
	child, cancel := context.WithCancel(marked)
	defer cancel()
	if !InMainDBTx(child) {
		t.Fatal("child of marked context must inherit InMainDBTx")
	}
	// Marking nil yields a valid marked context.
	if !InMainDBTx(MarkMainDBTx(nilCtx)) {
		t.Fatal("MarkMainDBTx(nil) must return a marked context")
	}
}

func TestAssertNoMainDBTxAllowsUntaintedContext(t *testing.T) {
	t.Parallel()

	var nilCtx context.Context
	AssertNoMainDBTx(nilCtx, "noop.nil")
	AssertNoMainDBTx(context.Background(), "noop.plain")
}

func TestAssertNoMainDBTxPanicsInTestMode(t *testing.T) {
	t.Parallel()

	marked := MarkMainDBTx(context.Background())

	var recovered any
	func() {
		defer func() {
			recovered = recover()
		}()
		AssertNoMainDBTx(marked, "database.Store.DrainSearchFTSDirty")
	}()

	msg, ok := recovered.(string)
	if !ok {
		t.Fatalf("expected panic string, got %T (%v)", recovered, recovered)
	}
	want := "txguard violation: database.Store.DrainSearchFTSDirty called while holding main DB tx"
	if msg != want {
		t.Fatalf("panic message = %q, want %q", msg, want)
	}
}

func TestAssertNoMainDBTxEmptyOpFallback(t *testing.T) {
	t.Parallel()

	marked := MarkMainDBTx(context.Background())
	var recovered any
	func() {
		defer func() {
			recovered = recover()
		}()
		AssertNoMainDBTx(marked, "")
	}()

	msg, ok := recovered.(string)
	if !ok || !strings.Contains(msg, "forbidden operation") {
		t.Fatalf("expected fallback op panic, got %T (%v)", recovered, recovered)
	}
}

func TestHandleViolationProductionModeDoesNotPanic(t *testing.T) {
	var seen []string
	SetViolationHook(func(op string) {
		seen = append(seen, op)
	})
	t.Cleanup(func() { SetViolationHook(nil) })

	handleViolation("netguard.SafeRoundTripper.RoundTrip", false)
	if len(seen) != 1 || seen[0] != "netguard.SafeRoundTripper.RoundTrip" {
		t.Fatalf("violation hook saw %v, want [netguard.SafeRoundTripper.RoundTrip]", seen)
	}

	// Clearing the hook falls back to slog.Warn without panicking.
	SetViolationHook(nil)
	handleViolation("database.withHeavyTaskDB", false)
}
