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
		// WithPhysicalArchiveOnly must reject virtual remote mounts with ErrVirtualRemoteBook.
		if _, err := svc.ReadPage(WithPhysicalArchiveOnly(ctx), book, 1); !errors.Is(err, ErrVirtualRemoteBook) {
			t.Fatalf("ReadPage(physicalOnly, %s) = %v, want ErrVirtualRemoteBook", bookID, err)
		}
		// ExtractBookComicInfoWithOptions must cleanly return ComicInfoSkippedUnsupported without error.
		if status, parsed, err := svc.ExtractBookComicInfoWithOptions(ctx, book, true); err != nil || parsed || status != ComicInfoSkippedUnsupported {
			t.Fatalf("ExtractBookComicInfoWithOptions(%s) = (%q,%v,%v), want (%q,false,nil)",
				bookID, status, parsed, err, ComicInfoSkippedUnsupported)
		}
	}

	// Virtual remote mount libraries are strictly forbidden from joining Union libraries.
	localRoot := t.TempDir()
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_loc_mix", Name: "LocalMix", ProviderType: database.ProviderLocal,
		RootCID: "local:" + localRoot, RootPath: localRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CreateUnionLibrary(ctx, "RejectedVirtualUnion", true, []string{"lib_rma", "lib_loc_mix"}); !errors.Is(err, database.ErrUnionVirtualMember) {
		t.Fatalf("CreateUnionLibrary(remote_ma+local) = %v, want ErrUnionVirtualMember", err)
	}
	if _, _, err := store.CreateUnionLibrary(ctx, "RejectedSuwUnion", true, []string{"lib_suw"}); !errors.Is(err, database.ErrUnionVirtualMember) {
		t.Fatalf("CreateUnionLibrary(suwayomi) = %v, want ErrUnionVirtualMember", err)
	}

	// Unknown storage provider must fail closed with ErrUnsupportedProvider (zero default-to-115 fallback).
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,short_id,name,provider_type,root_cid,root_path,enabled,created_at,updated_at)
VALUES('lib_unknown','LIBUNK0000001','UnknownProv','future_s3','s3:/bucket','',1,?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id)
VALUES('ser_unk','SERUNK0000001','lib_unknown','c1','UnkS','UnknownProv/UnkS',0,1,?,?,'s1')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
VALUES('bk_unk','BKUNK00000001','ser_unk','lib_unknown','f1','c1','Vol01.cbz',1024,'','',1,?,?,'s1')`, now, now); err != nil {
		t.Fatal(err)
	}
	unkBook, err := store.BookByID(ctx, "bk_unk")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := openBookReaderAtWithSize(ctx, unkBook, store, nil, nil, nil, cacheMgr, logger, 64<<10); !errors.Is(err, ErrUnsupportedProvider) {
		t.Fatalf("openBookReaderAtWithSize(unknown provider) = %v, want ErrUnsupportedProvider", err)
	}
}
