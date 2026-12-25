package archive

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestRemoteMountGuard_OpenBookRejectsVirtualProviders(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "archive-remote-guard.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	maAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: "https://ma.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	suwAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "Suw", Kind: database.RemoteAccountKindSuwayomi, BaseURL: "http://suw.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, lib := range []database.Library{
		{ID: "lib_rma", Name: "RMA", ProviderType: database.ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + maAcct.ID + ":L1", Enabled: true},
		{ID: "lib_suw", Name: "SUW", ProviderType: database.ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id) VALUES
		 ('ser_rma','SERRMA0000001','lib_rma','c1','S1','RMA/S1',0,1,'` + now + `','` + now + `','s1'),
		 ('ser_suw','SERSUW0000001','lib_suw','c1','S1','SUW/S1',0,1,'` + now + `','` + now + `','s1')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id) VALUES
		 ('bk_rma','BKRMA00000001','ser_rma','lib_rma','rma:1','c1','Vol01.cbz',100,'','',1,'` + now + `','` + now + `','s1'),
		 ('bk_suw','BKSUW00000001','ser_suw','lib_suw','suwayomi:ch:1','c1','Ch01.cbz',0,'','',1,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := NewService(store, nil, cacheMgr, logger)
	defer svc.Close()

	for _, bookID := range []string{"bk_rma", "bk_suw"} {
		book, err := store.BookByID(ctx, bookID)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, _, _, err := svc.OpenBookStream(ctx, book); !errors.Is(err, ErrVirtualRemoteBook) {
			t.Fatalf("OpenBookStream(%s) = %v, want ErrVirtualRemoteBook", bookID, err)
		}
		if _, err := svc.ListPages(ctx, book); !errors.Is(err, ErrVirtualRemoteBook) {
			t.Fatalf("ListPages(%s) = %v, want ErrVirtualRemoteBook", bookID, err)
		}
		if _, err := svc.ReadPage(ctx, book, 1); !errors.Is(err, ErrVirtualRemoteBook) {
			t.Fatalf("ReadPage(%s) = %v, want ErrVirtualRemoteBook", bookID, err)
		}
		// WithLocalReplicaOnly must also strictly reject virtual remote mounts.
		if _, err := svc.ReadPage(WithLocalReplicaOnly(ctx), book, 1); !errors.Is(err, ErrLocalReplicaUnavailable) {
			t.Fatalf("ReadPage(localOnly, %s) = %v, want ErrLocalReplicaUnavailable", bookID, err)
		}
	}
}
