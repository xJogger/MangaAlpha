package maintenance

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestManagerRunsSeriesIndexAndSkipsExisting(t *testing.T) {
	store, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	insertMaintenanceCatalog(t, store)

	calls := 0
	manager := newManager(
		store,
		func(ctx context.Context, book database.Book, force bool) (bool, error) {
			calls++
			if !force && book.ID == "book-1" {
				return false, nil
			}
			return true, nil
		},
		func(context.Context, string, bool) (bool, error) {
			return true, nil
		},
		slog.Default(),
	)
	defer manager.Close()

	run, err := manager.StartSeriesIndex(ctx, "series", false)
	if err != nil {
		t.Fatal(err)
	}
	run = waitRun(t, manager, run.ID)
	if run.Status != "success" || run.TotalItems != 2 || run.ProcessedItems != 2 ||
		run.GeneratedCount != 1 || run.SkippedCount != 1 || run.FailedCount != 0 ||
		calls != 2 {
		t.Fatalf("run=%#v calls=%d", run, calls)
	}
}

func TestManagerStartsAndCancelsQueuedBookIndex(t *testing.T) {
	store, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	insertMaintenanceCatalog(t, store)

	block := make(chan struct{})
	manager := newManager(
		store,
		func(ctx context.Context, book database.Book, force bool) (bool, error) {
			<-block
			return true, nil
		},
		func(context.Context, string, bool) (bool, error) {
			return true, nil
		},
		slog.Default(),
	)
	defer manager.Close()

	first, err := manager.StartBookIndex(ctx, "book-1", false)
	if err != nil {
		t.Fatal(err)
	}
	second, err := manager.StartBookIndex(ctx, "book-2", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Cancel(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	close(block)
	first = waitRun(t, manager, first.ID)
	second = waitRun(t, manager, second.ID)
	if first.Status != "success" || second.Status != "canceled" {
		t.Fatalf("first=%#v second=%#v", first, second)
	}
}

func insertMaintenanceCatalog(t *testing.T, store *database.Store) {
	t.Helper()
	ctx := context.Background()
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "library", Name: "Library", RootCID: "root", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().Exec(`
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('series','library','series-cid','Series','Series',?,?,'scan');
INSERT INTO books(
 id,series_id,library_id,file_id,parent_cid,name,size,pick_code,
 number_sort,created_at,updated_at,seen_scan_id
) VALUES
 ('book-1','series','library','file-1','series-cid','Book 1.cbz',1,'pick-1',1,?,?,'scan'),
 ('book-2','series','library','file-2','series-cid','Book 2.cbz',1,'pick-2',2,?,?,'scan')`,
		now, now, now, now, now, now); err != nil {
		t.Fatal(err)
	}
}

func waitRun(t *testing.T, manager *Manager, id string) Run {
	t.Helper()
	return waitRunTimeout(t, manager, id, 3*time.Second)
}

func waitRunTimeout(t *testing.T, manager *Manager, id string, timeout time.Duration) Run {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		run, err := manager.Run(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		switch run.Status {
		case "success", "partial", "failed", "canceled":
			return run
		}
		time.Sleep(10 * time.Millisecond)
	}
	run, _ := manager.Run(context.Background(), id)
	t.Fatalf("run %s did not finish: %#v", id, run)
	return Run{}
}

func TestMaintenanceEachBookPagePreservesRawSizeCalibrationAndResourceKey(t *testing.T) {
	store, err := database.Open(filepath.Join(t.TempDir(), "maint-cols.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	insertMaintenanceCatalog(t, store)

	if _, err := store.DB().ExecContext(ctx, `
UPDATE books SET raw_size=8192, need_size_calibration=1, resource_key='rk-secret-1' WHERE id='book-1'`); err != nil {
		t.Fatal(err)
	}
	series, err := store.SeriesByID(ctx, "series")
	if err != nil {
		t.Fatal(err)
	}
	mgr := newManager(store, nil, nil, slog.Default())
	defer mgr.Close()

	var seen []database.Book
	if err := mgr.eachBookPage(ctx, series, func(books []database.Book) error {
		seen = append(seen, books...)
		return nil
	}); err != nil {
		t.Fatalf("eachBookPage: %v", err)
	}
	if len(seen) != 2 || seen[0].ID != "book-1" || seen[0].RawSize != 8192 || !seen[0].NeedSizeCalibration || seen[0].ResourceKey != "rk-secret-1" {
		t.Fatalf("eachBookPage missed gdrive/crypt columns: %+v", seen)
	}
}

func TestMaintenanceSeriesIndexOver2000BooksAndNSFWAdminScope(t *testing.T) {
	store, err := database.Open(filepath.Join(t.TempDir(), "maint-2050.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,name,root_cid,provider_type,enabled,created_at,updated_at) VALUES('lib1','Lib','0','local',1,?,?);
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id) VALUES('ser-nsfw','lib1','c1','LongNSFW','LongNSFW',?,?,'scan');
INSERT INTO series_metadata(series_id,is_nsfw,updated_at) VALUES('ser-nsfw',1,?);`, now, now, now, now, now); err != nil {
		t.Fatal(err)
	}
	// Disable global show_nsfw so non-scoped execute() would previously fail to see ser-nsfw!
	if err := store.SetSetting(ctx, "show_nsfw", "false"); err != nil {
		t.Fatal(err)
	}
	const totalBooks = 2050
	tx, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,'ser-nsfw','lib1',?,'c1',?,1,'',?,?,?,'scan')`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stmt.Close() }()
	for i := 1; i <= totalBooks; i++ {
		id := fmt.Sprintf("b-%04d", i)
		if _, err := stmt.ExecContext(ctx, id, id, fmt.Sprintf("Ch%04d.cbz", i), float64(i), now, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := stmt.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	var indexed atomic.Int32
	mgr := newManager(
		store,
		func(_ context.Context, _ database.Book, _ bool) (bool, error) {
			indexed.Add(1)
			return true, nil
		},
		func(context.Context, string, bool) (bool, error) { return true, nil },
		slog.Default(),
	)
	defer mgr.Close()

	adminCtx := database.WithUserScope(ctx, database.UserScope{
		UserID: database.PrimaryAdminUserID, IsAdmin: true, AllowNSFW: true, ShowNSFW: true,
	})
	started, err := mgr.StartSeriesIndex(adminCtx, "ser-nsfw", false)
	if err != nil {
		t.Fatalf("StartSeriesIndex: %v", err)
	}
	if started.TotalItems != totalBooks {
		t.Fatalf("StartSeriesIndex TotalItems = %d, want %d (must not truncate at 2000)", started.TotalItems, totalBooks)
	}
	done := waitRunTimeout(t, mgr, started.ID, 15*time.Second)
	if done.Status != "success" || done.ProcessedItems != totalBooks || indexed.Load() != totalBooks {
		t.Fatalf("executeSeriesIndex over 2000 NSFW books = %+v (indexed=%d)", done, indexed.Load())
	}
}

func TestSafeErrorTruncatesAtUTF8RuneBoundary(t *testing.T) {
	longCN := strings.Repeat("中文错误提示", 80) // 480 runes, 1440 bytes
	got := safeError(errors.New(longCN))
	if !utf8.ValidString(got) {
		t.Fatalf("safeError produced invalid UTF-8: %q", got)
	}
	if !strings.HasSuffix(got, "...") {
		t.Fatalf("safeError missing ellipsis: %q", got)
	}
	if gotRunes := utf8.RuneCountInString(strings.TrimSuffix(got, "...")); gotRunes != 300 {
		t.Fatalf("safeError rune count = %d, want 300", gotRunes)
	}
}
