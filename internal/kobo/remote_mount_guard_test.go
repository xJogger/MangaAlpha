package kobo

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestRemoteMountKoboSyncAndPreconvertGuard(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "kobo-remote-guard.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if hard, pw := classifyPreconvertHardError(archive.ErrVirtualRemoteBook); !hard || pw {
		t.Fatalf("classifyPreconvertHardError(ErrVirtualRemoteBook) = (%v,%v), want (true,false)", hard, pw)
	}

	suwAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "Suw", Kind: database.RemoteAccountKindSuwayomi, BaseURL: "http://suw.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_suw", Name: "SUW", ProviderType: database.ProviderSuwayomi,
		RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id)
		 VALUES('ser_suw','SERSUW0000001','lib_suw','c1','SuwManga','SUW/SuwManga',0,1,'` + now + `','` + now + `','s1')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
		 VALUES('bk_suw','BKSUW00000001','ser_suw','lib_suw','suwayomi:ch:1','c1','Ch01.cbz',0,'','',1,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	user, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "kobo-remote-owner", Password: t.Name() + "-pass", AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx = database.WithUserScope(ctx, user.Scope())

	col, err := store.CreateCollection(ctx, "KoboRemoteCol", false, []string{"ser_suw"})
	if err != nil {
		t.Fatal(err)
	}
	koboOn := true
	if _, err := store.UpdateCollection(ctx, col.ID, nil, nil, nil, &koboOn); err != nil {
		t.Fatal(err)
	}
	dev, err := store.CreateKoboDevice(ctx, "Clara", "kobo-remote-digest", "")
	if err != nil {
		t.Fatal(err)
	}

	// nil archive service proves PlanSync and background enqueue NEVER touch archive bytes.
	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	archSvc := archive.NewService(store, nil, cacheMgr, nil)
	defer archSvc.Close()

	svc, err := NewService(ctx, dir, store, archSvc)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	plan, err := svc.PlanSync(ctx, dev.ID)
	if err != nil {
		t.Fatalf("PlanSync: %v", err)
	}
	if len(plan.Books) != 1 || plan.Books[0].ID != "bk_suw" {
		t.Fatalf("PlanSync books = %+v, want [bk_suw]", plan.Books)
	}
	if enq := svc.EnqueueSyncedWindowForDevice(ctx, dev.ID); enq != 0 {
		t.Fatalf("EnqueueSyncedWindowForDevice enqueued %d remote mount books, want 0", enq)
	}
	if err := svc.EnqueueSyncedBooks(ctx, dev.ID); err != nil {
		t.Fatalf("EnqueueSyncedBooks: %v", err)
	}
}

func TestRemoteMountKoboSubAccountAdminOnlyIsolationAndWindowGuard(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "kobo-remote-isolation.db"))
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

	localRoot := t.TempDir()
	for _, lib := range []database.Library{
		{ID: "lib_loc", Name: "Loc", ProviderType: database.ProviderLocal, RootCID: "local:" + localRoot, RootPath: localRoot, Enabled: true},
		{ID: "lib_rma", Name: "RMA", ProviderType: database.ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + maAcct.ID + ":L1", Enabled: true},
		{ID: "lib_suw", Name: "SUW", ProviderType: database.ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	// Virtual members are rejected from Union libraries.
	if _, _, err := store.CreateUnionLibrary(ctx, "BadUnion", true, []string{"lib_loc", "lib_suw"}); err == nil {
		t.Fatal("expected CreateUnionLibrary(local+suw) to fail")
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id) VALUES
 ('s_loc','SLOC000000001','lib_loc','ca','SeriesA','Loc/SeriesA',0,1,?,?,'s1'),
 ('s_suw','SSUW000000001','lib_suw','cb','SeriesSuw','SUW/SeriesSuw',0,12,?,?,'s1'),
 ('s_rma','SRMA000000001','lib_rma','cc','SeriesRMA','RMA/SeriesRMA',0,1,?,?,'s1')`,
		now, now, now, now, now, now); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 12; i++ {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?, ?, 's_suw', 'lib_suw', ?, 'cb', ?, 0, '', '', ?, ?, ?, 's1')`,
			fmt.Sprintf("bk_suw_%02d", i), fmt.Sprintf("BKSUW000000%02d", i),
			fmt.Sprintf("suwayomi:ch:%d", i), fmt.Sprintf("Ch%02d.cbz", i), float64(i), now, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id) VALUES
 ('bk_loc_13','BKLOC00000013','s_loc','lib_loc','/SeriesA/Vol13.cbz','ca','Vol13.cbz',2048,'','',13,?,?,'s1'),
 ('bk_rma_01','BKRMA00000001','s_rma','lib_rma','rma:book:1','cc','SecretMA.cbz',0,'','',1,?,?,'s1')`,
		now, now, now, now); err != nil {
		t.Fatal(err)
	}

	user, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "kobo-sub-alllibs", Password: t.Name() + "-pass", AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	userCtx := database.WithUserScope(ctx, user.Scope())

	// Even with AllLibraries=true, non-admin cannot sync remote_ma books via Kobo, while local + suwayomi stay syncable.
	col, err := store.CreateCollection(userCtx, "SubKoboCol", false, []string{"s_loc", "s_suw", "s_rma"})
	if err != nil {
		t.Fatal(err)
	}
	koboOn := true
	if _, err := store.UpdateCollection(userCtx, col.ID, nil, nil, nil, &koboOn); err != nil {
		t.Fatal(err)
	}
	dev, err := store.CreateKoboDevice(userCtx, "Libra", "kobo-sub-digest", "")
	if err != nil {
		t.Fatal(err)
	}

	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	archSvc := archive.NewService(store, nil, cacheMgr, nil)
	defer archSvc.Close()

	svc, err := NewService(ctx, dir, store, archSvc)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	plan, err := svc.PlanSync(userCtx, dev.ID)
	if err != nil {
		t.Fatalf("PlanSync: %v", err)
	}
	if len(plan.Books) != 13 {
		t.Fatalf("PlanSync expected 13 books (12 suwayomi + 1 local, 0 remote_ma), got %d", len(plan.Books))
	}
	for _, b := range plan.Books {
		if b.LibraryID == "lib_rma" {
			t.Fatalf("PlanSync leaked admin-only remote_ma book to sub-user: %+v", b)
		}
	}

	// Speculative auto-preconvert window skips the 12 virtual suwayomi chapters and enqueues the 1 physical local book!
	if enq := svc.EnqueueSyncedWindowForDevice(userCtx, dev.ID); enq != 1 {
		t.Fatalf("EnqueueSyncedWindowForDevice = %d, want 1 (Vol13.cbz only)", enq)
	}
}
