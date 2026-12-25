package scanner

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

type stubRemoteMountSyncer struct {
	calls atomic.Int32
	fn    func(ctx context.Context, lib database.Library) (int, int, error)
}

func (s *stubRemoteMountSyncer) SyncRemoteLibrary(ctx context.Context, lib database.Library) (int, int, error) {
	s.calls.Add(1)
	return s.fn(ctx, lib)
}

func TestRemoteMountScannerStubDispatch(t *testing.T) {
	ctx := context.Background()
	store, err := database.Open(filepath.Join(t.TempDir(), "scanner-remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	maAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "Upstream MA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: "https://ma.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_rma", Name: "RMA", ProviderType: database.ProviderRemoteMA,
		RemoteAccountID: maAcct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + maAcct.ID + ":L1", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := New(store, nil, logger)
	defer mgr.Close()

	// Without syncer registered, remote_ma must fail with clear error and NEVER panic/fallback to scan115.
	run1, err := mgr.StartLibrary(ctx, "lib_rma", "manual")
	if err != nil {
		t.Fatalf("StartLibrary without syncer: %v", err)
	}
	res1 := waitScannerRun(t, ctx, mgr, run1.ID)
	if res1.Status != "failed" || !strings.Contains(res1.Error, ErrRemoteMountSyncerUnavailable.Error()) {
		t.Fatalf("expected failed run with ErrRemoteMountSyncerUnavailable, got %+v", res1)
	}
	if res1.RemoteAccountName != "Upstream MA" {
		t.Fatalf("expected RemoteAccountName='Upstream MA', got %q", res1.RemoteAccountName)
	}

	// Register syncer stub that persists a series+book directly and returns counts.
	stub := &stubRemoteMountSyncer{
		fn: func(ctx context.Context, lib database.Library) (int, int, error) {
			now := time.Now().UTC().Format(time.RFC3339Nano)
			if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id)
VALUES('ser_sync_1','SERSYNC000001',?,'rma:s1','SyncedSeries','RMA/SyncedSeries',0,1,?,?,'remote')`, lib.ID, now, now); err != nil {
				return 0, 0, err
			}
			if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
VALUES('bk_sync_1','BKSYNC0000001','ser_sync_1',?,'rma:b1','rma:s1','Vol01.cbz',512,'','',1,?,?,'remote')`, lib.ID, now, now); err != nil {
				return 0, 0, err
			}
			return 1, 1, nil
		},
	}
	mgr.SetRemoteMountSyncer(stub)

	run2, err := mgr.StartLibrary(ctx, "lib_rma", "manual")
	if err != nil {
		t.Fatalf("StartLibrary with syncer: %v", err)
	}
	res2 := waitScannerRun(t, ctx, mgr, run2.ID)
	if res2.Status != "success" || res2.SeriesSeen != 1 || res2.BooksSeen != 1 || stub.calls.Load() != 1 {
		t.Fatalf("unexpected remote sync run: %+v calls=%d", res2, stub.calls.Load())
	}
	// Ensure CommitLibraryScan did NOT wipe the directly synced rows!
	var bookCnt int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM books WHERE library_id='lib_rma'`).Scan(&bookCnt); err != nil || bookCnt != 1 {
		t.Fatalf("synced books wiped or missing: count=%d err=%v", bookCnt, err)
	}
}
