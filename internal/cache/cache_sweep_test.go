package cache

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestOptionalPageCacheWritesDoNotStallUnderRealBusyTimeout(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "page-busy-30s.db")
	store, err := database.OpenTestStore(t, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	mgr, err := New(store, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	_ = store.DrainSearchFTSDirty(ctx)
	locker, err := sql.Open("sqlite", database.SQLiteFileURI(dbPath, "_txlock=immediate&_pragma=busy_timeout(5000)"))
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close()
	lockTx, err := locker.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lockTx.Rollback() }()

	// Caller has WithOptionalCacheWrites and NO deadline, while pool has 30s busy_timeout.
	optCtx := database.WithOptionalCacheWrites(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)))
	start := time.Now()
	data, hit, err := mgr.GetOrLoad(optCtx, TypePage, "book1:v1:1", 1<<20, func(context.Context) ([]byte, error) {
		return []byte("page-bytes"), nil
	})
	elapsed := time.Since(start)
	if err != nil || hit || string(data) != "page-bytes" {
		t.Fatalf("GetOrLoad(TypePage, optCtx) = (%q, hit=%v, err=%v), want (page-bytes, false, nil)", data, hit, err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("GetOrLoad(TypePage, optCtx) stalled for %v (>2s)", elapsed)
	}
}

func TestPutDifferentSizeOverwritePreservesOldFileAndStatsOnBusy(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "diff-size-busy.db")
	store, err := database.OpenTestStore(t, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	mgr, err := New(store, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	const key = "page:diff-size"
	initial := bytes.Repeat([]byte("A"), 128)
	if err := mgr.Put(ctx, TypePage, key, initial, 0); err != nil {
		t.Fatal(err)
	}

	_ = store.DrainSearchFTSDirty(ctx)
	locker, err := sql.Open("sqlite", database.SQLiteFileURI(dbPath, "_txlock=immediate&_pragma=busy_timeout(5000)"))
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close()
	lockTx, err := locker.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Attempt a DIFFERENT-size overwrite (256 bytes) while SQLite is write-locked.
	shortCtx, cancel := context.WithTimeout(database.WithOptionalCacheWrites(ctx, nil), 120*time.Millisecond)
	err = mgr.Put(shortCtx, TypePage, key, bytes.Repeat([]byte("B"), 256), 0)
	cancel()
	if err == nil {
		_ = lockTx.Rollback()
		t.Fatal("expected busy/timeout error on different-size overwrite under lock")
	}
	if err := lockTx.Rollback(); err != nil {
		t.Fatal(err)
	}

	// Old 128-byte disk file MUST remain intact and match cache_stats_rollup (zero drift).
	diskData, err := os.ReadFile(mgr.path(TypePage, key))
	if err != nil {
		t.Fatalf("different-size overwrite deleted existing disk file: %v", err)
	}
	if !bytes.Equal(diskData, initial) {
		t.Fatalf("disk content changed on failed overwrite: len=%d want %d", len(diskData), len(initial))
	}
	stats, err := mgr.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats[1].Files != 1 || stats[1].Bytes != 128 {
		t.Fatalf("cache_stats_rollup drifted: %+v, want page(1, 128)", stats)
	}
}

func TestCacheSQLPlansAvoidFullScanAndTempBTree(t *testing.T) {
	ctx := t.Context()
	store, err := database.OpenTestStore(t, filepath.Join(t.TempDir(), "cache-plans.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	explain := func(query string, args ...any) string {
		t.Helper()
		rows, err := store.DB().QueryContext(ctx, "EXPLAIN QUERY PLAN "+query, args...)
		if err != nil {
			t.Fatalf("EXPLAIN %q: %v", query, err)
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, detail)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return strings.Join(lines, "\n")
	}

	delPlan := explain(`SELECT cache_key, cache_type FROM cache_entries WHERE +cache_type IN (?,?) AND cache_key >= ? AND cache_key < ?`,
		TypePage, TypePDFPage, "book1:", "book1;")
	if strings.Contains(delPlan, "idx_cache_entries_type_access") {
		t.Fatalf("DeleteBookPages chose idx_cache_entries_type_access instead of PK range scan:\n%s", delPlan)
	}
	if !strings.Contains(delPlan, "cache_key") && !strings.Contains(delPlan, "sqlite_autoindex_cache_entries_1") {
		t.Fatalf("DeleteBookPages did not use primary key range scan:\n%s", delPlan)
	}

	evictPlan := explain(`SELECT cache_key,cache_type,size,last_access_at FROM cache_entries WHERE cache_type=? ORDER BY last_access_at ASC LIMIT ?`,
		TypePage, 64)
	if strings.Contains(strings.ToUpper(evictPlan), "TEMP B-TREE") {
		t.Fatalf("eviction query used TEMP B-TREE:\n%s", evictPlan)
	}
	if !strings.Contains(evictPlan, "idx_cache_entries_type_access") {
		t.Fatalf("eviction query did not use idx_cache_entries_type_access:\n%s", evictPlan)
	}

	// Functional dual-type LRU eviction across TypePage + TypePDFPage.
	mgr, err := New(store, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	payload := bytes.Repeat([]byte("X"), 100)
	for i := range 6 {
		ct := TypePage
		if i%2 == 1 {
			ct = TypePDFPage
		}
		key := fmt.Sprintf("b:%d", i)
		if err := mgr.Put(ctx, ct, key, payload, 0); err != nil {
			t.Fatal(err)
		}
		ts := fmt.Sprintf("2026-01-01T00:00:%02dZ", i)
		if _, err := store.DB().ExecContext(ctx, `UPDATE cache_entries SET last_access_at=? WHERE cache_key=?`, ts, key); err != nil {
			t.Fatal(err)
		}
	}
	if err := mgr.EnforceLimit(ctx, TypePage, 250); err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		ct := TypePage
		if i%2 == 1 {
			ct = TypePDFPage
		}
		_, hit, err := mgr.Get(ctx, ct, fmt.Sprintf("b:%d", i))
		if err != nil {
			t.Fatal(err)
		}
		wantHit := i >= 4 // oldest 4 (0,1,2,3) evicted, newest 2 (4,5) kept = 200B <= 250B
		if hit != wantHit {
			t.Fatalf("entry b:%d (%s) hit=%v, want %v", i, ct, hit, wantHit)
		}
	}
}

func TestPutCrossTypeSameKeyRemovesPreviousDiskBucket(t *testing.T) {
	ctx := t.Context()
	store, err := database.OpenTestStore(t, filepath.Join(t.TempDir(), "cross-type.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	mgr, err := New(store, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	const sharedKey = "shared-key-1"
	if err := mgr.Put(ctx, TypeRange, sharedKey, []byte("range-body"), 0); err != nil {
		t.Fatal(err)
	}
	oldPath := mgr.path(TypeRange, sharedKey)
	if _, err := os.Stat(oldPath); err != nil {
		t.Fatalf("expected range file on disk: %v", err)
	}

	if err := mgr.Put(ctx, TypePage, sharedKey, []byte("page-body-longer"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(oldPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("superseded TypeRange disk file leaked as orphan: stat err=%v", err)
	}
	got, hit, err := mgr.Get(ctx, TypePage, sharedKey)
	if err != nil || !hit || string(got) != "page-body-longer" {
		t.Fatalf("TypePage Get = (%q, hit=%v, err=%v)", got, hit, err)
	}
	stats, err := mgr.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats[0].Files != 0 || stats[1].Files != 1 {
		t.Fatalf("unexpected stats after cross-type overwrite: %+v", stats)
	}
}

func TestGetOrLoadRetriesMultipleConsecutiveCanceledCoalescedFlights(t *testing.T) {
	ctx := t.Context()
	store, err := database.OpenTestStore(t, filepath.Join(t.TempDir(), "multi-cancel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	mgr, err := New(store, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	const key = "multi-cancel-page"
	bg1Started := make(chan struct{})
	bg2Started := make(chan struct{})
	bg1Ctx, cancelBG1 := context.WithCancel(ctx)
	bg2Ctx, cancelBG2 := context.WithCancel(ctx)
	defer cancelBG1()
	defer cancelBG2()

	go func() {
		_, _, _ = mgr.GetOrLoad(bg1Ctx, TypePage, key, 0, func(loadCtx context.Context) ([]byte, error) {
			close(bg1Started)
			<-loadCtx.Done()
			return nil, loadCtx.Err()
		})
	}()
	<-bg1Started

	var fgDone atomic.Bool
	fgErrCh := make(chan error, 1)
	fgDataCh := make(chan []byte, 1)
	go func() {
		// Foreground caller joins bg1, then on retry joins bg2, then runs its own attempt 3!
		data, _, err := mgr.GetOrLoad(ctx, TypePage, key, 0, func(context.Context) ([]byte, error) {
			return []byte("attempt-3-ok"), nil
		})
		fgDone.Store(true)
		fgDataCh <- data
		fgErrCh <- err
	}()

	// Wait until foreground is waiting on bg1, then launch bg2 right as bg1 cancels.
	time.Sleep(30 * time.Millisecond)
	cancelBG1()
	// Immediately race a second short-lived flight before fg wins or let fg win; either way fg MUST succeed!
	go func() {
		_, _, _ = mgr.GetOrLoad(bg2Ctx, TypePage, key, 0, func(loadCtx context.Context) ([]byte, error) {
			select {
			case <-bg2Started:
			default:
				close(bg2Started)
			}
			<-loadCtx.Done()
			return nil, loadCtx.Err()
		})
	}()
	time.Sleep(20 * time.Millisecond)
	cancelBG2()

	select {
	case err := <-fgErrCh:
		data := <-fgDataCh
		if err != nil || string(data) != "attempt-3-ok" {
			t.Fatalf("foreground GetOrLoad after consecutive bg cancels = (%q, %v), want (attempt-3-ok, nil)", data, err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("foreground GetOrLoad timed out (fgDone=%v)", fgDone.Load())
	}
}

// Mutation Blind Spot #1: rangeWriteConnection MUST restore PRAGMA busy_timeout on pool release.
func TestRangeWriteConnectionRestoresPoolBusyTimeout(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "busy-restore.db")
	store, err := database.OpenTestStore(t, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// Pin pool to a single connection so any un-restored busy_timeout poisons the very next WithTx.
	store.DB().SetMaxOpenConns(1)
	var origBusy int64
	if err := store.DB().QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&origBusy); err != nil || origBusy < 5000 {
		t.Fatalf("unexpected initial busy_timeout = %d (err=%v)", origBusy, err)
	}

	_ = store.DrainSearchFTSDirty(ctx)
	locker, err := sql.Open("sqlite", database.SQLiteFileURI(dbPath, "_txlock=immediate&_pragma=busy_timeout(5000)"))
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close()

	// 1. Hold write lock and trigger a bounded 50ms rangeWriteConnection timeout.
	lockTx, err := locker.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	shortCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	conn, release, err := rangeWriteConnection(shortCtx, store.DB())
	if err != nil {
		cancel()
		_ = lockTx.Rollback()
		t.Fatalf("rangeWriteConnection: %v", err)
	}
	_, execErr := conn.ExecContext(shortCtx, `DELETE FROM cache_entries`)
	release()
	cancel()
	_ = lockTx.Rollback()
	if execErr == nil {
		t.Fatal("expected busy/timeout error while external write lock held")
	}

	// 2. Verify PRAGMA busy_timeout was restored to origBusy.
	var afterBusy int64
	if err := store.DB().QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&afterBusy); err != nil || afterBusy != origBusy {
		t.Fatalf("PRAGMA busy_timeout after release = %d, want %d (err=%v)", afterBusy, origBusy, err)
	}

	// 3. Hold a 150ms external write lock while running store.WithTx: MUST wait and succeed (never early SQLITE_BUSY!).
	lockTx2, err := locker.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		_ = lockTx2.Rollback()
	}()
	if err := store.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO settings(key,value,updated_at) VALUES('busy_restore_ok','1','2026-01-01T00:00:00Z')`)
		return err
	}); err != nil {
		t.Fatalf("WithTx failed early on 150ms lock (poisoned busy_timeout): %v", err)
	}
}
