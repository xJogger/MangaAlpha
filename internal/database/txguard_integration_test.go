package database

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/netguard"
	"github.com/xJogger/fake-komga-115/internal/txguard"
)

func assertPanicsWithSubstring(t *testing.T, label, wantSubstr string, fn func()) {
	t.Helper()
	var recovered any
	func() {
		defer func() {
			recovered = recover()
		}()
		fn()
	}()
	msg, ok := recovered.(string)
	if !ok {
		t.Fatalf("%s: expected panic string containing %q, got %T (%v)", label, wantSubstr, recovered, recovered)
	}
	if !strings.Contains(msg, wantSubstr) {
		t.Fatalf("%s: panic message = %q, want substring %q", label, msg, wantSubstr)
	}
}

func TestTxGuardIntegrationBlocksForbiddenCallsInsideMainDBTx(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "txguard.db")
	store, err := OpenTestStore(t, dbPath)
	if err != nil {
		t.Fatalf("OpenTestStore: %v", err)
	}
	defer store.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	safeClient := netguard.NewSafeHTTPClientWithOptions("", 5*time.Second, netguard.WithAllowLoopbackForTest(true))
	defer safeClient.CloseIdleConnections()

	pinnedClient, err := netguard.NewPinnedOriginClient(srv.URL, 5*time.Second, netguard.WithAllowLoopbackForTest(true))
	if err != nil {
		t.Fatalf("NewPinnedOriginClient: %v", err)
	}
	defer pinnedClient.CloseIdleConnections()

	// 1. Store.WithTxCtx taints txCtx and panics immediately on forbidden calls.
	if err := store.WithTxCtx(ctx, func(txCtx context.Context, _ *sql.Tx) error {
		if !txguard.InMainDBTx(txCtx) {
			t.Fatal("WithTxCtx must pass a txguard-marked context")
		}
		assertPanicsWithSubstring(t, "DrainSearchFTSDirty under WithTxCtx", "txguard violation: database.Store.DrainSearchFTSDirty", func() {
			_ = store.DrainSearchFTSDirty(txCtx)
		})
		assertPanicsWithSubstring(t, "FlushSearchFTSDirtyBatch under WithTxCtx", "txguard violation: database.Store.FlushSearchFTSDirtyBatch", func() {
			_, _ = store.FlushSearchFTSDirtyBatch(txCtx, "s", 10)
		})
		assertPanicsWithSubstring(t, "withHeavyTaskDB under WithTxCtx", "txguard violation: database.withHeavyTaskDB", func() {
			_ = withHeavyTaskDB(txCtx, dbPath, heavyTaskConnOptions{}, func(*sql.DB) error { return nil })
		})
		assertPanicsWithSubstring(t, "store.withHeavyTaskConn under WithTxCtx", "txguard violation: database.Store.withHeavyTaskConn", func() {
			_ = store.withHeavyTaskConn(txCtx, heavyTaskConnOptions{}, func(*sql.Conn) error { return nil })
		})
		assertPanicsWithSubstring(t, "store.withHeavyTaskConnIfLarge under WithTxCtx", "txguard violation: database.Store.withHeavyTaskConnIfLarge", func() {
			_ = store.withHeavyTaskConnIfLarge(txCtx, heavyTaskConnOptions{}, func(*sql.Conn) error { return nil })
		})
		assertPanicsWithSubstring(t, "SafeRoundTripper.RoundTrip under WithTxCtx", "txguard violation: netguard.SafeRoundTripper.RoundTrip", func() {
			req, reqErr := http.NewRequestWithContext(txCtx, http.MethodGet, srv.URL+"/safe", nil)
			if reqErr != nil {
				t.Fatalf("NewRequestWithContext: %v", reqErr)
			}
			resp, _ := safeClient.Do(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
		})
		assertPanicsWithSubstring(t, "pinnedOriginRoundTripper.RoundTrip under WithTxCtx", "txguard violation: netguard.pinnedOriginRoundTripper.RoundTrip", func() {
			req, reqErr := http.NewRequestWithContext(txCtx, http.MethodGet, srv.URL+"/pinned", nil)
			if reqErr != nil {
				t.Fatalf("NewRequestWithContext: %v", reqErr)
			}
			resp, _ := pinnedClient.Do(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
		})
		return nil
	}); err != nil {
		t.Fatalf("WithTxCtx: %v", err)
	}

	// 2. beginTx also marks mtx.Context().
	mtx, err := store.beginTx(ctx)
	if err != nil {
		t.Fatalf("beginTx: %v", err)
	}
	if !txguard.InMainDBTx(mtx.Context()) {
		mtx.Rollback()
		t.Fatal("beginTx managedTx.Context() must be txguard-marked")
	}
	assertPanicsWithSubstring(t, "DrainSearchFTSDirty under beginTx", "txguard violation: database.Store.DrainSearchFTSDirty", func() {
		_ = store.DrainSearchFTSDirty(mtx.Context())
	})
	mtx.Rollback()

	// 3. Outside any transaction (plain ctx), all guarded operations succeed cleanly.
	if err := store.DrainSearchFTSDirty(ctx); err != nil {
		t.Fatalf("DrainSearchFTSDirty outside tx: %v", err)
	}
	if err := withHeavyTaskDB(ctx, dbPath, heavyTaskConnOptions{}, func(db *sql.DB) error {
		var one int
		return db.QueryRowContext(ctx, `SELECT 1`).Scan(&one)
	}); err != nil {
		t.Fatalf("withHeavyTaskDB outside tx: %v", err)
	}
	reqSafe, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/safe-ok", nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}
	respSafe, err := safeClient.Do(reqSafe)
	if err != nil {
		t.Fatalf("safeClient.Do outside tx: %v", err)
	}
	_ = respSafe.Body.Close()

	reqPinned, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/pinned-ok", nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}
	respPinned, err := pinnedClient.Do(reqPinned)
	if err != nil {
		t.Fatalf("pinnedClient.Do outside tx: %v", err)
	}
	_ = respPinned.Body.Close()
}
