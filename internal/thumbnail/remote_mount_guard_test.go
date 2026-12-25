package thumbnail

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestRemoteMountSkipsBatchCoverExtraction(t *testing.T) {
	ctx := context.Background()
	store, err := database.Open(filepath.Join(t.TempDir(), "thumb-remote-guard.db"))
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
		{ID: "lib_loc", Name: "Local", ProviderType: database.ProviderLocal, RootCID: "local:/a", RootPath: "/a", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id) VALUES
		 ('s_rma','SRMA000000001','lib_rma','c1','RmaSeries','RMA/RmaSeries',0,1,'` + now + `','` + now + `','s1'),
		 ('s_suw','SSUW000000001','lib_suw','c1','SuwSeries','SUW/SuwSeries',0,1,'` + now + `','` + now + `','s1'),
		 ('s_loc','SLOC000000001','lib_loc','c1','LocSeries','Local/LocSeries',0,1,'` + now + `','` + now + `','s1')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id) VALUES
		 ('b_rma','BRMA000000001','s_rma','lib_rma','rma:1','c1','Vol01.cbz',100,'','',1,'` + now + `','` + now + `','s1'),
		 ('b_suw','BSUW000000001','s_suw','lib_suw','suwayomi:ch:1','c1','Ch01.cbz',0,'','',1,'` + now + `','` + now + `','s1'),
		 ('b_loc','BLOC000000001','s_loc','lib_loc','LocSeries/Vol01.cbz','c1','Vol01.cbz',100,'','',1,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	var calls atomic.Int32
	mgr := newBatchManager(store, func(ctx context.Context, seriesID string) (bool, error) {
		calls.Add(1)
		return true, nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer mgr.Close()

	// Standalone remote_ma and suwayomi libraries select zero series across all batch modes.
	for _, libID := range []string{"lib_rma", "lib_suw"} {
		if cnt, err := mgr.selectedCount(ctx, libID, true, 0); err != nil || cnt != 0 {
			t.Fatalf("selectedCount(%s) = %d err=%v, want 0", libID, cnt, err)
		}
		if list, err := mgr.selectSeries(ctx, libID, true, 0); err != nil || len(list) != 0 {
			t.Fatalf("selectSeries(%s) = %v err=%v, want empty", libID, list, err)
		}
		if list, err := mgr.selectMissingUnbound(ctx, libID, true, 0); err != nil || len(list) != 0 {
			t.Fatalf("selectMissingUnbound(%s) = %v err=%v, want empty", libID, list, err)
		}
		if list, err := mgr.selectMissingUnboundFiltered(ctx, libID, MissingUnboundOptions{IncludeLocal: true, IncludeRemote: true, RemoteAll: true}); err != nil || len(list) != 0 {
			t.Fatalf("selectMissingUnboundFiltered(%s) = %v err=%v, want empty", libID, list, err)
		}
	}

	// Mixed union (remote_ma + local): selectMissingUnboundFiltered must skip the remote_ma-only series and keep only the local series.
	unionLib, _, err := store.CreateUnionLibrary(ctx, "MixUnion", true, []string{"lib_rma", "lib_loc"})
	if err != nil {
		t.Fatal(err)
	}
	list, err := mgr.selectMissingUnboundFiltered(ctx, unionLib.ID, MissingUnboundOptions{IncludeLocal: true, IncludeRemote: true, RemoteAll: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Name != "LocSeries" {
		t.Fatalf("union selectMissingUnboundFiltered = %+v, want only LocSeries", list)
	}
	if calls.Load() != 0 {
		t.Fatalf("unexpected ensure calls = %d", calls.Load())
	}
}
