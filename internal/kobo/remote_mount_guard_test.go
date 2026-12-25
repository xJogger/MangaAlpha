package kobo

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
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
	svc, err := NewService(ctx, dir, store, nil)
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
