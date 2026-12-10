package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

type stubShutdownCloser struct {
	onShutdown func(context.Context) error
	onClose    func(context.Context) error
}

func (s stubShutdownCloser) Shutdown(ctx context.Context) error     { return s.onShutdown(ctx) }
func (s stubShutdownCloser) CloseContext(ctx context.Context) error { return s.onClose(ctx) }

func TestShutdownAndCloseAppUsesIndependentCloseTimeout(t *testing.T) {
	var shutdownErr error
	var closeCtxErr error
	var closeRemaining time.Duration

	stub := stubShutdownCloser{
		onShutdown: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		},
		onClose: func(ctx context.Context) error {
			closeCtxErr = ctx.Err()
			if deadline, ok := ctx.Deadline(); ok {
				closeRemaining = time.Until(deadline)
			}
			return ctx.Err()
		},
	}

	closeErr := shutdownAndCloseApp(stub, 20*time.Millisecond, 2*time.Second, func(err error) {
		shutdownErr = err
	})
	if !errors.Is(shutdownErr, context.DeadlineExceeded) {
		t.Fatalf("shutdownErr = %v, want context.DeadlineExceeded", shutdownErr)
	}
	if closeErr != nil || closeCtxErr != nil {
		t.Fatalf("CloseContext received expired context: closeErr=%v closeCtxErr=%v", closeErr, closeCtxErr)
	}
	if closeRemaining < time.Second {
		t.Fatalf("CloseContext deadline remaining = %v, want independent close budget", closeRemaining)
	}
}
