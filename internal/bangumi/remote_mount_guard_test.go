package bangumi

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestBangumiLoadTargetSeries_SkipsRemoteMAByDefaultAllowsSuwayomi(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "bgm-remote-guard.db"))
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
		{ID: "lib_loc", Name: "Local", ProviderType: database.ProviderLocal, RootCID: "local:/a", RootPath: "/a", Enabled: true},
		{ID: "lib_rma", Name: "RMA", ProviderType: database.ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + maAcct.ID + ":L1", Enabled: true},
		{ID: "lib_suw", Name: "SUW", ProviderType: database.ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id) VALUES
 ('s_loc','SLOC000000001','lib_loc','c1','LocalSeries','Local/LocalSeries',0,1,'`+now+`','`+now+`','s1'),
 ('s_rma','SRMA000000001','lib_rma','c1','RemoteMASeries','RMA/RemoteMASeries',0,1,'`+now+`','`+now+`','s1'),
 ('s_suw','SSUW000000001','lib_suw','c1','SuwayomiSeries','SUW/SuwayomiSeries',0,1,'`+now+`','`+now+`','s1')`); err != nil {
		t.Fatal(err)
	}

	svc, err := NewServiceDeferred(store, dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	// All-libraries batch scrape excludes remote_ma while keeping local + suwayomi.
	allTargets, err := svc.loadTargetSeries(ctx, "", ScrapeModeIncremental)
	if err != nil {
		t.Fatal(err)
	}
	gotLibs := map[string]bool{}
	for _, tgt := range allTargets {
		gotLibs[tgt.series.LibraryID] = true
	}
	if !gotLibs["lib_loc"] || !gotLibs["lib_suw"] || gotLibs["lib_rma"] {
		t.Fatalf("all-libraries targets = %v, want lib_loc+lib_suw and NOT lib_rma", gotLibs)
	}

	// Default incremental targeting remote_ma directly yields 0 targets.
	rmaInc, err := svc.loadTargetSeries(ctx, "lib_rma", ScrapeModeIncremental)
	if err != nil || len(rmaInc) != 0 {
		t.Fatalf("remote_ma incremental targets = %d err=%v, want 0", len(rmaInc), err)
	}
	// Default incremental targeting suwayomi yields its series.
	suwInc, err := svc.loadTargetSeries(ctx, "lib_suw", ScrapeModeIncremental)
	if err != nil || len(suwInc) != 1 || suwInc[0].series.ID != "s_suw" {
		t.Fatalf("suwayomi incremental targets = %+v err=%v, want [s_suw]", suwInc, err)
	}
}
