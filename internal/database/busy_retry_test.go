package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"modernc.org/sqlite"
)

func TestIsBusyError(t *testing.T) {
	for _, message := range []string{"database is locked", "SQLITE_BUSY_SNAPSHOT", "database table is locked", "SQLITE_LOCKED"} {
		if !IsBusyError(fmt.Errorf("write: %w", errors.New(message))) {
			t.Errorf("did not recognize %q", message)
		}
	}
	if IsBusyError(nil) || IsBusyError(sql.ErrNoRows) || IsBusyError(errors.New("database is closed")) {
		t.Fatal("classified an unrelated error as busy")
	}

	ctx := t.Context()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(t.TempDir(), "busy.db"))+"?_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	other, err := db.BeginTx(ctx, nil)
	if err == nil {
		_ = other.Rollback()
		t.Fatal("two simultaneous SQLite transactions acquired the write lock")
	}
	if !IsBusyError(fmt.Errorf("begin transaction: %w", err)) {
		t.Fatalf("did not recognize the SQLite driver error: %v", err)
	}
}

func TestRetryOnBusy(t *testing.T) {
	busy := errors.New("SQLITE_BUSY")
	t.Run("eventual success", func(t *testing.T) {
		attempts := 0
		err := RetryOnBusyDefault(t.Context(), func() error {
			attempts++
			if attempts < 3 {
				return busy
			}
			return nil
		})
		if err != nil || attempts != 3 {
			t.Fatalf("attempts=%d err=%v", attempts, err)
		}
	})
	t.Run("non-busy and exhaustion", func(t *testing.T) {
		for _, test := range []struct {
			err  error
			want int
		}{{sql.ErrNoRows, 1}, {busy, 2}} {
			attempts := 0
			err := RetryOnBusy(t.Context(), 2, func() error {
				attempts++
				return test.err
			})
			if !errors.Is(err, test.err) || attempts != test.want {
				t.Fatalf("attempts=%d want=%d err=%v", attempts, test.want, err)
			}
		}
	})
	t.Run("cancel before attempting", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := RetryOnBusyDefault(ctx, func() error {
			t.Fatal("callback called for a canceled context")
			return nil
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("cancel during backoff", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer cancel()
		attempts := 0
		err := RetryOnBusyDefault(ctx, func() error {
			attempts++
			return busy
		})
		if !errors.Is(err, context.DeadlineExceeded) || attempts != 1 {
			t.Fatalf("attempts=%d err=%v", attempts, err)
		}
	})
}

func progressWALStore(t *testing.T, connections int) *Store {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "progress.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	store.fts.stopCancel()
	store.fts.wg.Wait()
	ctx := t.Context()
	if _, err := store.ClaimAdmin(ctx, "owner", "test-password"); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, Library{ID: "fixture", Name: "Fixture", RootCID: "fixture", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"native", "web"} {
		seedV33Book(t, store, "fixture", "series", id)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(store.Path())+"?_txlock=immediate&_pragma=journal_mode(WAL)&_pragma=busy_timeout(0)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(connections)
	db.SetMaxIdleConns(connections)
	// Warm every connection before entering synctest so users of the pool
	// cannot block on the opener goroutine outside the test bubble.
	warm := make([]*sql.Conn, 0, connections)
	defer func() {
		for _, conn := range warm {
			_ = conn.Close()
		}
	}()
	for range connections {
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		warm = append(warm, conn)
	}
	return &Store{db: db}
}

func TestBookReadProgressRetriesWALWriterContention(t *testing.T) {
	store := progressWALStore(t, 3)
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		writer, err := store.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = writer.Rollback() }()

		result := make(chan error, 2)
		page := 2
		go func() { result <- store.UpdateBookReadProgress(ctx, Book{ID: "native"}, nil, &page) }()
		ordered := WithBookProgressOrder(ctx, "reader-tab", 1)
		go func() { result <- store.UpdateBookReadProgress(ordered, Book{ID: "web"}, nil, &page) }()

		synctest.Wait() // Both writes must reach their retry timers while the writer holds the lock.
		select {
		case err := <-result:
			t.Fatalf("progress write finished while the WAL writer held the lock: %v", err)
		default:
		}
		if err := writer.Commit(); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := <-result; err != nil {
				t.Fatal(err)
			}
		}
		for _, id := range []string{"native", "web"} {
			progress, ok, err := store.BookReadProgress(ctx, id)
			if err != nil || !ok || progress.Page == nil || *progress.Page != page {
				t.Fatalf("book %s progress: %+v, found=%v, err=%v", id, progress, ok, err)
			}
		}
		if err := store.UpdateBookReadProgress(ordered, Book{ID: "web"}, nil, &page); !errors.Is(err, ErrStaleBookProgressWrite) {
			t.Fatalf("same web sequence accepted twice: %v", err)
		}
	})
}

func TestBookProgressRetryRollsBackOrder(t *testing.T) {
	store := progressWALStore(t, 2)
	synctest.Test(t, func(t *testing.T) {
		ctx := WithBookProgressOrder(t.Context(), "reader-tab", 1)
		writer, err := store.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = writer.Rollback() }()
		unexpected, busy := store.db.BeginTx(ctx, nil)
		if !IsBusyError(busy) {
			if unexpected != nil {
				_ = unexpected.Rollback()
			}
			t.Fatalf("expected a competing writer to return SQLite busy: %v", busy)
		}
		if err := writer.Commit(); err != nil {
			t.Fatal(err)
		}

		attempts := 0
		write := func(tx *sql.Tx) error {
			attempts++
			if err := acceptBookProgressWrite(ctx, tx, PrimaryAdminUserID, "web", nowText()); err != nil {
				return err
			}
			if attempts == 1 {
				return busy
			}
			return nil
		}
		if err := store.writeBookProgress(ctx, "test ordered write", write); err != nil || attempts != 2 {
			t.Fatalf("retry rejected its own rolled-back order: attempts=%d err=%v", attempts, err)
		}
		page := 2
		if err := store.UpdateBookReadProgress(ctx, Book{ID: "web"}, nil, &page); !errors.Is(err, ErrStaleBookProgressWrite) {
			t.Fatalf("same web sequence accepted after commit: %v", err)
		}
	})
}

var (
	registerCancelWALQuery sync.Once
	cancelWALQueries       sync.Map
)

func TestCanceledSQLiteQueriesReleaseWALSnapshot(t *testing.T) {
	registerCancelWALQuery.Do(func() {
		sqlite.MustRegisterScalarFunction("cancel_wal_query_for_test", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			fn, ok := cancelWALQueries.Load(args[0])
			if !ok {
				return nil, errors.New("unknown WAL cancellation fixture")
			}
			fn.(func())()
			return args[0], nil
		})
	})
	for _, rowOnly := range []bool{false, true} {
		name := "QueryContext"
		if rowOnly {
			name = "QueryRowContext"
		}
		t.Run(name, func(t *testing.T) {
			store := progressWALStore(t, 8)
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				conn, err := store.db.Conn(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				queryCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				started := make(chan struct{})
				written := make(chan error, 1)
				cancelWALQueries.Store(name, func() {
					close(started)
					writeErr := <-written // Advance WAL after the reader owns its snapshot.
					written <- writeErr
					cancel()
					synctest.Wait() // Deliver sqlite3_interrupt before SQLite returns the first row.
				})
				defer cancelWALQueries.Delete(name)

				book := Book{ID: "native"}
				go func() {
					<-started
					page := 1
					written <- errors.Join(
						store.UpdateBookReadProgress(ctx, book, nil, &page),
						store.RecordBookDownload(ctx, book, 512, time.Millisecond),
						upsertTestCacheEntry(ctx, store.db),
					)
				}()
				const query = "SELECT cancel_wal_query_for_test(?) FROM books"
				var queryErr error
				if rowOnly {
					var value string
					queryErr = conn.QueryRowContext(queryCtx, query, name).Scan(&value)
				} else {
					queryErr = func() error {
						rows, err := conn.QueryContext(queryCtx, query, name)
						if rows != nil {
							defer rows.Close()
							if err == nil {
								err = rows.Err()
							}
						}
						return err
					}()
				}
				if !errors.Is(queryErr, context.Canceled) {
					t.Fatalf("query returned %v, want cancellation", queryErr)
				}
				if err := <-written; err != nil {
					t.Fatalf("concurrent writes failed (SQLite code %d): %v", SQLiteErrorCode(err), err)
				}

				// Check while the canceled reader is still checked out. A pool
				// that discards the bad connection would otherwise mask the leak.
				var busy, frames, checkpointed int
				if err := store.db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(PASSIVE)").Scan(&busy, &frames, &checkpointed); err != nil {
					t.Fatal(err)
				}
				if busy != 0 || frames == 0 || frames != checkpointed {
					t.Fatalf("canceled query still pins WAL: busy=%d frames=%d checkpointed=%d", busy, frames, checkpointed)
				}
				if err := upsertTestCacheEntry(ctx, conn); err != nil {
					t.Fatalf("reuse canceled query connection (SQLite code %d): %v", SQLiteErrorCode(err), err)
				}
				if err := conn.Close(); err != nil {
					t.Fatal(err)
				}
				page := 2
				if err := errors.Join(
					store.UpdateBookReadProgress(ctx, book, nil, &page),
					store.RecordBookDownload(ctx, book, 512, time.Millisecond),
					upsertTestCacheEntry(ctx, store.db),
				); err != nil {
					t.Fatalf("pool reuse failed (SQLite code %d): %v", SQLiteErrorCode(err), err)
				}
			})
		})
	}
}

func upsertTestCacheEntry(ctx context.Context, conn interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}) error {
	_, err := conn.ExecContext(ctx, `
INSERT INTO cache_entries(cache_key,cache_type,path,size,last_access_at,created_at)
VALUES('fixture','range','fixture.cache',1,?,?)
ON CONFLICT(cache_key) DO UPDATE SET size=cache_entries.size+1`, nowText(), nowText())
	return err
}

func TestWithTxRollsBackDirtyCommitOnSingleConn(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "dirty-commit.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	store.db.SetMaxOpenConns(1)
	store.db.SetMaxIdleConns(1)

	// Trigger a commit-time error via PRAGMA defer_foreign_keys = ON so tx.Commit() fails
	// inside SQLite. Without explicit ROLLBACK on the pinned connection, the next WithTx
	// on this single-connection pool would fail with "cannot start a transaction within a transaction".
	err = store.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `PRAGMA defer_foreign_keys = ON`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('orphan','missing-library','cid','Orphan','Orphan','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan')`)
		return err
	})
	if err == nil {
		t.Fatal("expected deferred foreign key failure at commit time")
	}

	// Next transaction on the exact same single-connection pool MUST succeed cleanly.
	if err := store.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO settings(key,value,updated_at) VALUES('after_dirty_commit','ok',?)`, nowText())
		return err
	}); err != nil {
		t.Fatalf("subsequent WithTx after failed Commit failed: %v", err)
	}
	got, err := store.GetSetting(ctx, "after_dirty_commit")
	if err != nil || got != "ok" {
		t.Fatalf("setting after recovery = %q, err=%v", got, err)
	}
}

func TestRecordBookDownloadOptionalCoalescingUnderWriteLock(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "dl-coalesce.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	store.fts.stopCancel()
	store.fts.wg.Wait()
	if err := store.UpsertLibrary(ctx, Library{ID: "lib", Name: "Lib", RootCID: "lib", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedV33Book(t, store, "lib", "ser", "bk")

	// Hold an exclusive SQLite write lock from an independent connection.
	locker, err := sql.Open("sqlite", SQLiteFileURI(dbPath, "_txlock=immediate&_pragma=busy_timeout(0)"))
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close()
	lockTx, err := locker.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lockTx.Rollback() }()

	optCtx := WithOptionalCacheWrites(ctx, nil)
	book := Book{ID: "bk", SeriesID: "ser"}
	started := time.Now()
	for range 5 {
		if err := store.RecordBookDownload(optCtx, book, 1024, 2*time.Millisecond); err != nil {
			t.Fatalf("optional RecordBookDownload failed under write lock: %v", err)
		}
	}
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("optional RecordBookDownload blocked under write lock for %s", elapsed)
	}

	// BookDownloadStats must reflect coalesced in-memory deltas immediately.
	live, ok, err := store.BookDownloadStats(ctx, "bk")
	if err != nil || !ok || live.Bytes != 5*1024 || live.Samples != 5 || live.Duration != 10*time.Millisecond {
		t.Fatalf("live coalesced BookDownloadStats = %+v, ok=%v, err=%v", live, ok, err)
	}

	// Release write lock and close store so async batch worker flushes cleanly to SQLite.
	if err := lockTx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reopened.fts.stopCancel()
	reopened.fts.wg.Wait()
	persisted, ok, err := reopened.BookDownloadStats(ctx, "bk")
	if err != nil || !ok || persisted.Bytes != 5*1024 || persisted.Samples != 5 || persisted.Duration != 10*time.Millisecond {
		t.Fatalf("persisted BookDownloadStats after Close = %+v, ok=%v, err=%v", persisted, ok, err)
	}
}

func TestRecordBookDownloadNonOptionalRequeueStartsWorkerAndPreservesQueuedOnNonBusyError(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "dl-requeue.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	store.fts.stopCancel()
	store.fts.wg.Wait()
	if err := store.UpsertLibrary(ctx, Library{ID: "lib", Name: "Lib", RootCID: "lib", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedV33Book(t, store, "lib", "ser", "bk-busy")
	seedV33Book(t, store, "lib", "ser", "bk-cancel")

	locker, err := sql.Open("sqlite", SQLiteFileURI(dbPath, "_txlock=immediate&_pragma=busy_timeout(0)"))
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close()

	// Part 1: Non-optional RecordBookDownload hits SQLITE_BUSY when worker is idle.
	// It must requeue via enqueueDownloadStat (starting the worker) so stats flush once lock clears.
	lockTx, err := locker.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordBookDownload(ctx, Book{ID: "bk-busy", SeriesID: "ser"}, 2048, 3*time.Millisecond); !IsBusyError(err) {
		_ = lockTx.Rollback()
		t.Fatalf("expected SQLITE_BUSY on locked non-optional write, got %v", err)
	}
	store.downloadStats.mu.Lock()
	running := store.downloadStats.workerRunning
	store.downloadStats.mu.Unlock()
	if !running {
		_ = lockTx.Rollback()
		t.Fatal("requeued non-optional download stat did not start background worker")
	}
	if err := lockTx.Rollback(); err != nil {
		t.Fatal(err)
	}

	// Wait for the background worker to flush directly into SQLite (without calling store.Close).
	deadline := time.Now().Add(4 * time.Second)
	for {
		var dbBytes, dbSamples int64
		qErr := store.db.QueryRowContext(ctx, `SELECT bytes, samples FROM book_download_stats WHERE book_id='bk-busy'`).Scan(&dbBytes, &dbSamples)
		if qErr == nil && dbBytes == 2048 && dbSamples == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("background worker failed to flush requeued non-optional stat: bytes=%d samples=%d err=%v", dbBytes, dbSamples, qErr)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Part 2: An earlier optional write queued 1024 bytes; a subsequent non-optional write fails
	// with a non-BUSY error (context.DeadlineExceeded). Previously queued 1024 bytes MUST NOT be lost!
	lockTx2, err := locker.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	optCtx := WithOptionalCacheWrites(ctx, nil)
	if err := store.RecordBookDownload(optCtx, Book{ID: "bk-cancel", SeriesID: "ser"}, 1024, 2*time.Millisecond); err != nil {
		_ = lockTx2.Rollback()
		t.Fatalf("optional enqueue failed: %v", err)
	}

	// Use a tiny deadline so connWithBoundedBusy / ExecContext fails with DeadlineExceeded (non-BUSY)
	// after taking the previously queued delta from s.downloadPending.
	shortCtx, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	writeErr := store.RecordBookDownload(shortCtx, Book{ID: "bk-cancel", SeriesID: "ser"}, 4096, 4*time.Millisecond)
	if writeErr == nil {
		_ = lockTx2.Rollback()
		t.Fatal("expected error when SQLite is locked and context has 10ms timeout")
	}
	if err := lockTx2.Rollback(); err != nil {
		t.Fatal(err)
	}

	// Wait for background worker to persist at least the preserved 1024-byte queued delta.
	deadline = time.Now().Add(4 * time.Second)
	for {
		var dbBytes, dbSamples int64
		qErr := store.db.QueryRowContext(ctx, `SELECT bytes, samples FROM book_download_stats WHERE book_id='bk-cancel'`).Scan(&dbBytes, &dbSamples)
		if qErr == nil && dbBytes >= 1024 && dbSamples >= 1 {
			if !IsBusyError(writeErr) && (dbBytes != 1024 || dbSamples != 1) {
				t.Fatalf("non-BUSY failure expected only preserved queued delta (1024/1), got bytes=%d samples=%d (writeErr=%v)", dbBytes, dbSamples, writeErr)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("previously queued download stat was lost after non-BUSY error (%v): bytes=%d samples=%d err=%v", writeErr, dbBytes, dbSamples, qErr)
		}
		time.Sleep(25 * time.Millisecond)
	}
}
