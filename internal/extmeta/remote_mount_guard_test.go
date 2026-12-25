package extmeta

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestRemoteMountExportAndDefaultScrapeIsolation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "extmeta-remote-guard.db"))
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
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id) VALUES
		 ('s_loc','SLOC000000001','lib_loc','c1','LocalSeries','Local/LocalSeries',0,1,'` + now + `','` + now + `','s1'),
		 ('s_rma','SRMA000000001','lib_rma','c1','RemoteMASeries','RMA/RemoteMASeries',0,1,'` + now + `','` + now + `','s1'),
		 ('s_suw','SSUW000000001','lib_suw','c1','SuwayomiSeries','SUW/SuwayomiSeries',0,1,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr, err := NewManager(store, nil, nil, dir, logger, ManagerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	// 1. resolveExportPhysicalLibraries strictly includes only physical archive libraries (excludes remote_ma & suwayomi).
	allExportLibs, err := mgr.resolveExportPhysicalLibraries(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(allExportLibs) != 1 || allExportLibs[0] != "lib_loc" {
		t.Fatalf("resolveExportPhysicalLibraries(all) = %v, want [lib_loc]", allExportLibs)
	}
	explicitVirtual, err := mgr.resolveExportPhysicalLibraries(ctx, []string{"lib_rma", "lib_suw"})
	if err != nil || len(explicitVirtual) != 0 {
		t.Fatalf("resolveExportPhysicalLibraries(virtual) = %v err=%v, want empty", explicitVirtual, err)
	}

	// 2. Default incremental scrapeTargets skips remote_ma while keeping local and suwayomi eligible.
	targets, err := mgr.scrapeTargets(ctx, []string{"lib_loc", "lib_rma", "lib_suw"}, nil, bangumi.ScrapeModeIncremental)
	if err != nil {
		t.Fatal(err)
	}
	seenLibs := map[string]bool{}
	for _, tgt := range targets {
		seenLibs[tgt.series.LibraryID] = true
	}
	if !seenLibs["lib_loc"] || !seenLibs["lib_suw"] || seenLibs["lib_rma"] {
		t.Fatalf("scrapeTargets(incremental) libraries = %v, want lib_loc+lib_suw and NOT lib_rma", seenLibs)
	}
}
