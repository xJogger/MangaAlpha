package cache

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestGetOrLoadRetriesAfterBackgroundCancellation(t *testing.T) {
	store, err := database.Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	manager, err := New(store, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{})
	joined := make(chan struct{}, 1)
	backgroundDone := make(chan error, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	prefetchCtx, cancelPrefetch := context.WithCancel(ctx)
	defer cancelPrefetch()
	go func() {
		_, _, err := manager.GetOrLoad(prefetchCtx, TypePage, "page", 0, func(loadCtx context.Context) ([]byte, error) {
			close(started)
			select {
			case <-joined:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			cancelPrefetch()
			return nil, fmt.Errorf("read prefetched page: %w", loadCtx.Err())
		})
		backgroundDone <- err
	}()
	<-started

	foreground := flightWaitContext{Context: ctx, waiting: joined}
	data, hit, err := manager.GetOrLoad(foreground, TypePage, "page", 0, func(ctx context.Context) ([]byte, error) {
		return []byte("foreground page"), ctx.Err()
	})
	if string(data) != "foreground page" || hit || err != nil {
		t.Fatalf("foreground load: data=%q hit=%v err=%v", data, hit, err)
	}
	if err := <-backgroundDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("background load: %v", err)
	}
	if data, hit, err := manager.Get(ctx, TypePage, "page"); string(data) != "foreground page" || !hit || err != nil {
		t.Fatalf("cached page: data=%q hit=%v err=%v", data, hit, err)
	}
}

type flightWaitContext struct {
	context.Context
	waiting chan<- struct{}
}

func (c flightWaitContext) Done() <-chan struct{} {
	select {
	case c.waiting <- struct{}{}:
	default:
	}
	return c.Context.Done()
}

func TestEnforceLimit(t *testing.T) {
	store, err := database.Open(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	manager, err := New(store, t.TempDir()+"/cache")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := manager.Put(ctx, TypeRange, "first", make([]byte, 60), 0); err != nil {
		t.Fatal(err)
	}
	if err := manager.Put(ctx, TypeRange, "second", make([]byte, 60), 0); err != nil {
		t.Fatal(err)
	}
	if err := manager.EnforceLimit(ctx, TypeRange, 100); err != nil {
		t.Fatal(err)
	}
	stats, err := manager.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats[0].Files != 1 || stats[0].Bytes != 60 {
		t.Fatalf("unexpected limited cache stats: %+v", stats[0])
	}
	if err := manager.EnforceLimit(ctx, TypeRange, 0); err != nil {
		t.Fatal(err)
	}
	if err := manager.Put(ctx, TypeRange, "third", make([]byte, 60), 0); err != nil {
		t.Fatal(err)
	}
	stats, err = manager.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats[0].Files != 2 || stats[0].Bytes != 120 {
		t.Fatalf("zero limit should be unlimited: %+v", stats[0])
	}
}

func TestPDFPagesSharePageCacheLimitAndCleanup(t *testing.T) {
	store, err := database.Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	root := t.TempDir()
	manager, err := New(store, root)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	data := make([]byte, 60)
	if err := manager.Put(ctx, TypePage, "zip:page", data, 0); err != nil {
		t.Fatal(err)
	}
	// Make the ZIP entry unambiguously older than the PDF entry.
	if _, err := store.DB().ExecContext(ctx, "UPDATE cache_entries SET last_access_at='2000-01-01T00:00:00Z' WHERE cache_key='zip:page'"); err != nil {
		t.Fatal(err)
	}
	if err := manager.Put(ctx, TypePDFPage, "pdf:render-v1:1", data, 100); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := manager.Get(ctx, TypePage, "zip:page"); ok || err != nil {
		t.Fatalf("old ZIP page survived the shared capacity limit: hit=%v err=%v", ok, err)
	}
	if _, err := os.Stat(manager.path(TypePDFPage, "pdf:render-v1:1")); err != nil {
		t.Fatalf("PDF page not stored under pdf-pages: %v", err)
	}
	if stats, err := manager.Stats(ctx); err != nil || stats[1].Files != 1 || stats[1].Bytes != int64(len(data)) {
		t.Fatalf("page cache stats=%+v err=%v", stats, err)
	}
	if err := manager.DeleteBookPages(ctx, []string{"pdf"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := manager.Get(ctx, TypePDFPage, "pdf:render-v1:1"); ok || err != nil {
		t.Fatalf("deleted book still has a PDF page: hit=%v err=%v", ok, err)
	}
	if err := manager.Put(ctx, TypePDFPage, "pdf:render-v1:1", data, 0); err != nil {
		t.Fatal(err)
	}
	if err := manager.Clear(ctx, "all"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := manager.Get(ctx, TypePDFPage, "pdf:render-v1:1"); ok || err != nil {
		t.Fatalf("clear all left the PDF page: hit=%v err=%v", ok, err)
	}
}

func TestGetOrLoadKeepsBytesAfterBusyCacheWrite(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	store.DB().SetMaxOpenConns(1)
	if _, err := store.DB().ExecContext(ctx, "PRAGMA busy_timeout=0"); err != nil {
		t.Fatal(err)
	}
	writer, err := sql.Open("sqlite", "file:"+filepath.ToSlash(store.Path())+"?_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	tx, err := writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	manager, err := New(store, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	var logs strings.Builder
	optional := database.WithOptionalCacheWrites(ctx, slog.New(slog.NewTextHandler(&logs, nil)))
	load := func(context.Context) ([]byte, error) { return []byte("downloaded bytes"), nil }
	data, hit, err := manager.GetOrLoad(optional, TypeRange, "block", 0, load)
	if err != nil || hit || string(data) != "downloaded bytes" {
		t.Fatalf("optional cache: data=%q hit=%v err=%v", data, hit, err)
	}
	if log := logs.String(); !strings.Contains(log, "upsert range cache entry") || !strings.Contains(log, "sqlite_code=5") {
		t.Fatalf("missing cache operation and SQLite code in warning: %s", log)
	}
	_, _, err = manager.GetOrLoad(ctx, TypeRange, "block", 0, load)
	if !database.IsBusyError(err) {
		t.Fatalf("strict cache load: %v", err)
	}
	if err := manager.Put(optional, TypeRange, "block", []byte("explicit write"), 0); !database.IsBusyError(err) {
		t.Fatalf("explicit cache write: %v", err)
	}
	files, err := os.ReadDir(filepath.Dir(manager.path(TypeRange, "block")))
	if err != nil || len(files) != 0 {
		t.Fatalf("failed cache writes left files: %v, err=%v", files, err)
	}

	// Busy from the loader itself must propagate even on a page request.
	busy := errFromBusyCacheWrite(t, store.DB())
	_, _, err = manager.GetOrLoad(optional, TypeRange, "block", 0, func(context.Context) ([]byte, error) {
		return nil, busy
	})
	if !errors.Is(err, busy) {
		t.Fatalf("loader error was swallowed: %v", err)
	}
	canceled, cancel := context.WithCancel(optional)
	defer cancel()
	var canceledFlight *flight
	_, _, err = manager.GetOrLoad(canceled, TypeRange, "block", 0, func(context.Context) ([]byte, error) {
		manager.mu.Lock()
		canceledFlight = manager.inflight[flightKey{TypeRange, "block", true}]
		manager.mu.Unlock()
		cancel()
		return load(ctx)
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled write was swallowed: %v", err)
	}
	<-canceledFlight.done
}

func errFromBusyCacheWrite(t *testing.T, db *sql.DB) error {
	t.Helper()
	_, err := db.ExecContext(t.Context(), "DELETE FROM cache_entries")
	if !database.IsBusyError(err) {
		t.Fatalf("expected busy write: %v", err)
	}
	return err
}

func TestRangeLoadPersistsAfterCallerCancels(t *testing.T) {
	store, err := database.Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	manager, err := New(store, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	caller, cancelCaller := context.WithCancel(database.WithOptionalCacheWrites(ctx, nil))
	defer cancelCaller()

	started, finish := make(chan struct{}), make(chan struct{})
	returned := make(chan error, 1)
	go func() {
		_, _, err := manager.GetOrLoad(caller, TypeRange, "grace", 1024, func(ctx context.Context) ([]byte, error) {
			close(started)
			<-ctx.Done()
			<-finish // The final read already has the complete block.
			return []byte("complete block"), nil
		})
		returned <- err
	}()
	<-started
	manager.mu.Lock()
	inflight := manager.inflight[flightKey{TypeRange, "grace", true}]
	manager.mu.Unlock()
	defer func() {
		close(finish)
		select {
		case <-inflight.done:
		case <-ctx.Done():
			t.Error("range cache worker did not exit")
		}
	}()

	cancelCaller()
	select {
	case err := <-returned:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("caller returned %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("canceled caller waited for range loader")
	}
	// Let the detached write finish before checking for a durable cache hit.
	finish <- struct{}{}
	select {
	case <-inflight.done:
	case <-ctx.Done():
		t.Fatal("range cache worker did not exit")
	}
	data, hit, err := manager.GetOrLoad(ctx, TypeRange, "grace", 1024, func(context.Context) ([]byte, error) {
		t.Error("a cache hit must not fetch the block again")
		return nil, nil
	})
	if err != nil || !hit || string(data) != "complete block" {
		t.Fatalf("range cache after cancellation: hit=%v, data=%q, err=%v", hit, data, err)
	}
	var size int
	if err := store.DB().QueryRowContext(ctx, "SELECT size FROM cache_entries WHERE cache_key='grace'").Scan(&size); err != nil || size != len(data) {
		t.Fatalf("range cache metadata: size=%d, err=%v", size, err)
	}
}

func TestCacheRelocation(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	old, err := New(store, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	entries := []struct {
		cacheType, key string
	}{
		{TypePage, "book:page"},
		{TypePDFPage, "book:pdf"},
		{TypePage, "unrelated:page"},
		{TypeRange, "first"},
		{TypeRange, "second"},
	}
	raw := []byte("cached")
	for _, entry := range entries {
		if err := old.Put(ctx, entry.cacheType, entry.key, raw, 0); err != nil {
			t.Fatal(err)
		}
		copied, err := os.ReadFile(old.path(entry.cacheType, entry.key))
		if err != nil {
			t.Fatal(err)
		}
		dest := filepath.Join(root, entryPath(entry.cacheType, entry.key))
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dest, copied, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	current, err := New(store, root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		got, hit, err := current.Get(ctx, entry.cacheType, entry.key)
		if err != nil || !hit || string(got) != string(raw) {
			t.Fatalf("moved entry %q: data=%q, hit=%v, err=%v", entry.key, got, hit, err)
		}
	}
	if err := current.DeleteBookPages(ctx, []string{"book"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, "UPDATE cache_entries SET last_access_at='2000-01-01T00:00:00Z' WHERE cache_key='first'"); err != nil {
		t.Fatal(err)
	}
	if err := current.EnforceLimit(ctx, TypeRange, int64(len(raw))); err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		removed := entry.key == "first" || strings.HasPrefix(entry.key, "book:")
		_, err := os.Stat(current.path(entry.cacheType, entry.key))
		if (removed && !errors.Is(err, os.ErrNotExist)) || (!removed && err != nil) {
			t.Errorf("moved entry %q: removed=%v, stat err=%v", entry.key, removed, err)
		}
		original, err := os.ReadFile(old.path(entry.cacheType, entry.key))
		if err != nil || string(original) != string(raw) {
			t.Errorf("original entry %q was changed: %v", entry.key, err)
		}
	}
}

func TestCacheEvictionRejectsSymlinkOutsideRoot(t *testing.T) {
	store, err := database.Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	manager, err := New(store, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	key := "outside"
	if err := manager.Put(ctx, TypeRange, key, []byte("cached"), 0); err != nil {
		t.Fatal(err)
	}
	target := manager.path(TypeRange, key)
	bucket := filepath.Dir(target)
	outside := t.TempDir()
	external := filepath.Join(outside, filepath.Base(target))
	if err := os.Rename(target, external); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(bucket); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, bucket); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := manager.EnforceLimit(ctx, TypeRange, 1); err == nil {
		t.Fatal("eviction accepted an external cache directory")
	}
	if _, err := os.Stat(external); err != nil {
		t.Fatalf("external file was changed: %v", err)
	}
}

func TestGetFreshNonBlockingUnderSQLiteLockAndThrottledFlush(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "cache-nonblock.db")
	store, err := database.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	dir := t.TempDir()
	seedMgr, err := New(store, dir)
	if err != nil {
		t.Fatal(err)
	}
	const key = "range:nonblock"
	if err := seedMgr.Put(ctx, TypeRange, key, []byte("payload-bytes"), 0); err != nil {
		t.Fatal(err)
	}
	if err := seedMgr.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE cache_entries SET last_access_at='2000-01-01T00:00:00Z' WHERE cache_key=?`, key); err != nil {
		t.Fatal(err)
	}

	// Open a fresh Manager so the key is not yet in the 5-minute throttle map.
	mgr, err := New(store, dir)
	if err != nil {
		t.Fatal(err)
	}

	// Hold an exclusive SQLite write lock so any synchronous UPDATE in GetFresh would block or fail.
	locker, err := sql.Open("sqlite", database.SQLiteFileURI(dbPath, "_txlock=immediate&_pragma=busy_timeout(0)"))
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close()
	lockTx, err := locker.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lockTx.Rollback() }()

	// With a short deadline while SQLite holds an exclusive write lock, a disk hit MUST
	// return (data, true, nil) immediately without waiting for SQLite or timing out.
	shortCtx, cancelShort := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancelShort()
	started := time.Now()
	got, hit, err := mgr.GetFresh(shortCtx, TypeRange, key, time.Hour)
	if err != nil || !hit || string(got) != "payload-bytes" {
		t.Fatalf("GetFresh under SQLite write lock: hit=%v data=%q err=%v", hit, got, err)
	}
	if elapsed := time.Since(started); elapsed > 100*time.Millisecond {
		t.Fatalf("GetFresh blocked for %s under SQLite write lock", elapsed)
	}

	// Release lock and Close() to flush the throttled last_access_at asynchronously.
	if err := lockTx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Close(); err != nil {
		t.Fatal(err)
	}

	var updatedAccess string
	if err := store.DB().QueryRowContext(ctx, `SELECT last_access_at FROM cache_entries WHERE cache_key=?`, key).Scan(&updatedAccess); err != nil {
		t.Fatal(err)
	}
	if updatedAccess == "2000-01-01T00:00:00Z" || updatedAccess == "" {
		t.Fatalf("expected Close() to flush throttled last_access_at, still %q", updatedAccess)
	}

	// Verify throttle suppresses immediate re-touch within the 5-minute window.
	mgr2, err := New(store, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr2.Close()
	if _, hit, err := mgr2.GetFresh(ctx, TypeRange, key, time.Hour); err != nil || !hit {
		t.Fatalf("first GetFresh on mgr2: hit=%v err=%v", hit, err)
	}
	mgr2.touchMu.Lock()
	clear(mgr2.touchPending) // Simulate flushed state while keeping touchLast throttle timestamp.
	mgr2.touchMu.Unlock()
	if _, hit, err := mgr2.GetFresh(ctx, TypeRange, key, time.Hour); err != nil || !hit {
		t.Fatalf("second GetFresh on mgr2: hit=%v err=%v", hit, err)
	}
	mgr2.touchMu.Lock()
	pendingAfterThrottle := len(mgr2.touchPending)
	mgr2.touchMu.Unlock()
	if pendingAfterThrottle != 0 {
		t.Fatalf("expected throttled second GetFresh to skip pending queue, got %d pending", pendingAfterThrottle)
	}
}

func TestCacheStatsRollupEnforceLimitAndClearZeroing(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(filepath.Join(t.TempDir(), "cache-rollup.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	mgr, err := New(store, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	// Seed range, page, and pdf-pages (TypePDFPage) entries and verify Stats uses cache_stats_rollup accurately.
	if err := mgr.Put(ctx, TypeRange, "r:1", bytes.Repeat([]byte("a"), 100), 1000); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Put(ctx, TypePage, "p:1", bytes.Repeat([]byte("b"), 200), 1000); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Put(ctx, TypePDFPage, "p:2", bytes.Repeat([]byte("c"), 300), 1000); err != nil {
		t.Fatal(err)
	}
	stats, err := mgr.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(stats) != 2 || stats[0].Type != TypeRange || stats[0].Files != 1 || stats[0].Bytes != 100 ||
		stats[1].Type != TypePage || stats[1].Files != 2 || stats[1].Bytes != 500 {
		t.Fatalf("Stats = %+v, want range(1,100) and page(2,500)", stats)
	}

	// EnforceLimit reads total bytes from cache_stats_rollup and evicts oldest entries down to limit.
	if _, err := store.DB().ExecContext(ctx, `UPDATE cache_entries SET last_access_at='2000-01-01T00:00:00Z' WHERE cache_key='p:1'`); err != nil {
		t.Fatal(err)
	}
	if err := mgr.EnforceLimit(ctx, TypePage, 350); err != nil {
		t.Fatal(err)
	}
	stats, err = mgr.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats[1].Files != 1 || stats[1].Bytes != 300 {
		t.Fatalf("page Stats after EnforceLimit(350) = %+v, want 1 file / 300 bytes", stats[1])
	}

	// Double-insurance Clear zeroing even if cache_stats_rollup had drifted.
	if _, err := store.DB().ExecContext(ctx, `UPDATE cache_stats_rollup SET file_count=99, total_bytes=99999 WHERE cache_type=?`, TypeRange); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Clear(ctx, TypeRange); err != nil {
		t.Fatal(err)
	}
	stats, err = mgr.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats[0].Files != 0 || stats[0].Bytes != 0 || stats[1].Files != 1 || stats[1].Bytes != 300 {
		t.Fatalf("Stats after Clear(range) = %+v, want range(0,0) page(1,300)", stats)
	}
}

func TestPutSameSizeOverwritePreservesDiskFileOnSQLiteBusyTimeout(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "cache-overwrite-busy.db")
	store, err := database.OpenTestStore(t, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	dir := t.TempDir()
	mgr, err := New(store, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	const sameKey = "page:same-size"
	initial := bytes.Repeat([]byte("A"), 128)
	if err := mgr.Put(ctx, TypePage, sameKey, initial, 0); err != nil {
		t.Fatal(err)
	}
	samePath := mgr.path(TypePage, sameKey)

	holdWriteLock := func() *sql.Tx {
		locker, err := sql.Open("sqlite", database.SQLiteFileURI(dbPath, "_txlock=immediate&_pragma=busy_timeout(0)"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = locker.Close() })
		lockTx, err := locker.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		return lockTx
	}

	// 1. Same-size overwrite under SQLite write lock timeout must keep the valid disk file
	// so cache_stats_rollup stays consistent with real disk bytes.
	lockTx := holdWriteLock()
	replaced := bytes.Repeat([]byte("B"), 128)
	shortCtx, cancelShort := context.WithTimeout(database.WithOptionalCacheWrites(ctx, nil), 120*time.Millisecond)
	err = mgr.Put(shortCtx, TypePage, sameKey, replaced, 0)
	cancelShort()
	if err == nil {
		_ = lockTx.Rollback()
		t.Fatal("expected SQLite lock timeout error on same-size overwrite")
	}
	diskData, statErr := os.ReadFile(samePath)
	if statErr != nil {
		_ = lockTx.Rollback()
		t.Fatalf("same-size overwrite unexpectedly deleted disk file: %v", statErr)
	}
	if !bytes.Equal(diskData, replaced) {
		_ = lockTx.Rollback()
		t.Fatalf("same-size overwrite disk content mismatch: got len=%d, want %d", len(diskData), len(replaced))
	}

	// 2. Brand-new key encountering SQLite write lock timeout must still clean up its disk file.
	const newKey = "page:brand-new"
	newPath := mgr.path(TypePage, newKey)
	shortCtx2, cancelShort2 := context.WithTimeout(database.WithOptionalCacheWrites(ctx, nil), 120*time.Millisecond)
	err = mgr.Put(shortCtx2, TypePage, newKey, bytes.Repeat([]byte("C"), 128), 0)
	cancelShort2()
	if err == nil {
		_ = lockTx.Rollback()
		t.Fatal("expected SQLite lock timeout error on new-key Put")
	}
	if _, err := os.Stat(newPath); !errors.Is(err, os.ErrNotExist) {
		_ = lockTx.Rollback()
		t.Fatalf("new-key disk file should be removed after failed DB write, stat err=%v", err)
	}

	if err := lockTx.Rollback(); err != nil {
		t.Fatal(err)
	}

	stats, err := mgr.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(stats) != 2 || stats[1].Type != TypePage || stats[1].Files != 1 || stats[1].Bytes != 128 {
		t.Fatalf("cache_stats_rollup = %+v, want page(1, 128) matching real disk", stats)
	}
}

type stubCodedSQLiteErr struct {
	code int
	msg  string
}

func (e stubCodedSQLiteErr) Error() string { return e.msg }
func (e stubCodedSQLiteErr) Code() int     { return e.code }

func TestIsOptionalDiskSpaceErrorAndSQLiteFullGracefulDegradation(t *testing.T) {
	// 1. Unit matrix: ENOSPC, EDQUOT, SQLITE_FULL (primary & extended), and Windows 112/39.
	if !isOptionalDiskSpaceError(&os.PathError{Op: "write", Path: "x", Err: syscall.ENOSPC}) {
		t.Fatal("expected wrapped ENOSPC to be recognized")
	}
	if !isOptionalDiskSpaceError(&os.PathError{Op: "write", Path: "x", Err: syscall.EDQUOT}) {
		t.Fatal("expected wrapped EDQUOT to be recognized")
	}
	if !isOptionalDiskSpaceError(fmt.Errorf("upsert: %w", stubCodedSQLiteErr{code: 13, msg: "sqlite error 13"})) {
		t.Fatal("expected SQLITE_FULL primary code 13 to be recognized")
	}
	if !isOptionalDiskSpaceError(fmt.Errorf("upsert: %w", stubCodedSQLiteErr{code: 13 | (1 << 8), msg: "sqlite ext error"})) {
		t.Fatal("expected SQLITE_FULL extended code (code&0xff == 13) to be recognized")
	}
	if isOptionalDiskSpaceError(stubCodedSQLiteErr{code: 19, msg: "constraint failed"}) {
		t.Fatal("SQLITE_CONSTRAINT (19) must not be treated as disk-full")
	}
	if isOptionalDiskSpaceError(&os.PathError{Op: "write", Path: "x", Err: os.ErrPermission}) {
		t.Fatal("os.ErrPermission must not be treated as disk-full")
	}

	winFull112 := &os.PathError{Op: "write", Path: "C:\\cache\\x", Err: syscall.Errno(112)}
	winFull39 := &os.PathError{Op: "write", Path: "C:\\cache\\x", Err: syscall.Errno(39)}
	if !isOptionalDiskSpaceErrorForOS(winFull112, "windows") {
		t.Fatal("expected Windows ERROR_DISK_FULL (112) to be recognized on windows")
	}
	if !isOptionalDiskSpaceErrorForOS(winFull39, "windows") {
		t.Fatal("expected Windows ERROR_HANDLE_DISK_FULL (39) to be recognized on windows")
	}
	if isOptionalDiskSpaceErrorForOS(winFull112, "linux") || isOptionalDiskSpaceErrorForOS(winFull39, "linux") {
		t.Fatal("Windows errno 112/39 must not falsely match Linux EHOSTDOWN/ENOTEMPTY")
	}

	// 2. End-to-end real modernc.org/sqlite SQLITE_FULL (code 13) via PRAGMA max_page_count:
	//    Optional cache writes in GetOrLoad MUST degrade gracefully and return payload with nil error.
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "sqlite-full.db")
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

	var curPages int
	if err := store.DB().QueryRowContext(ctx, `PRAGMA page_count`).Scan(&curPages); err != nil {
		t.Fatalf("PRAGMA page_count: %v", err)
	}
	// Cap max_page_count at current page_count so inserting a multi-page row triggers genuine SQLITE_FULL (13).
	if _, err := store.DB().ExecContext(ctx, fmt.Sprintf(`PRAGMA max_page_count = %d`, curPages)); err != nil {
		t.Fatalf("PRAGMA max_page_count: %v", err)
	}

	// Verify direct Put hits real modernc.org/sqlite SQLITE_FULL (code 13) and is recognized.
	bigKey := "range:" + strings.Repeat("k", 16384)
	payload := []byte("valid-comic-range-bytes")
	putErr := mgr.Put(ctx, TypeRange, bigKey, payload, 1<<20)
	if putErr == nil {
		t.Fatal("expected Put to fail with real SQLITE_FULL under capped max_page_count")
	}
	if code := database.SQLiteErrorCode(putErr) & 0xff; code != 13 {
		t.Fatalf("Put SQLiteErrorCode = %d (err=%v), want 13 (SQLITE_FULL)", code, putErr)
	}
	if !isOptionalDiskSpaceError(putErr) {
		t.Fatalf("isOptionalDiskSpaceError(%v) = false, want true", putErr)
	}

	// Under WithOptionalCacheWrites, GetOrLoad MUST degrade cleanly and return payload with err == nil.
	optCtx := database.WithOptionalCacheWrites(ctx, slog.New(slog.DiscardHandler))
	got, hit, err := mgr.GetOrLoad(optCtx, TypeRange, bigKey+"-opt", 1<<20, func(context.Context) ([]byte, error) {
		return payload, nil
	})
	if err != nil {
		t.Fatalf("GetOrLoad with OptionalCacheWrites under SQLITE_FULL failed: %v", err)
	}
	if hit || !bytes.Equal(got, payload) {
		t.Fatalf("GetOrLoad returned (hit=%v, len=%d), want (false, %d)", hit, len(got), len(payload))
	}
}
