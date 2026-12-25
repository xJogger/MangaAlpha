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

func TestRemoteMountCustomizedChainForceScrapeClearsRematchBanner(t *testing.T) {
	ctx := context.Background()
	store, m, root := newTestManager(t, ManagerOptions{})

	maAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: "https://ma.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, lib := range []database.Library{
		{ID: "lib_loc", Name: "Local", ProviderType: database.ProviderLocal, RootCID: "local:/loc", RootPath: "/loc", Enabled: true},
		{ID: "lib_rma_default", Name: "RMA Default", ProviderType: database.ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + maAcct.ID + ":L1", Enabled: true},
		{ID: "lib_rma_custom", Name: "RMA Custom", ProviderType: database.ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L2", RootCID: "remotema:" + maAcct.ID + ":L2", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id) VALUES
		 ('s_loc','SLOC000000011','lib_loc','c1','Blue River','Local/Blue River',0,1,'` + now + `','` + now + `','s1'),
		 ('s_rma_default','SRMAD00000011','lib_rma_default','rma:series:1','Blue River','RMA Default/Blue River',0,1,'` + now + `','` + now + `','s1'),
		 ('s_rma_custom','SRMAC00000011','lib_rma_custom','rma:series:2','Blue River','RMA Custom/Blue River',0,1,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	upstream := filepath.Join(root, "upstream-rma.sqlite")
	createManagerGallery(t, upstream, "Blue River")
	src := addManagerSource(t, m, database.MetadataSource{Name: "Gallery", Kind: KindOfflineSQLite, LocalPath: upstream})
	syncManagerFixture(t, m, src, false, "success")

	// Configure a custom chain ONLY on lib_rma_custom (and lib_loc). Leave lib_rma_default uncustomized.
	if _, err := m.SetLibrarySources(ctx, "lib_loc", []string{src.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetLibrarySources(ctx, "lib_rma_custom", []string{src.ID}); err != nil {
		t.Fatal(err)
	}

	stCustomBefore, err := store.GetLibraryMetadataChainState(ctx, "lib_rma_custom")
	if err != nil || !stCustomBefore.NeedsRematch {
		t.Fatalf("lib_rma_custom state before force scrape = %+v err=%v, want NeedsRematch=true", stCustomBefore, err)
	}
	stDefaultBefore, err := store.GetLibraryMetadataChainState(ctx, "lib_rma_default")
	if err != nil || stDefaultBefore.NeedsRematch {
		t.Fatalf("lib_rma_default state before force scrape = %+v err=%v, want NeedsRematch=false", stDefaultBefore, err)
	}

	// Incremental scrapeTargets allows customized remote_ma while still skipping uncustomized remote_ma.
	incTargets, err := m.scrapeTargets(ctx, []string{"lib_loc", "lib_rma_default", "lib_rma_custom"}, nil, bangumi.ScrapeModeIncremental)
	if err != nil {
		t.Fatal(err)
	}
	seenInc := map[string]bool{}
	for _, tgt := range incTargets {
		seenInc[tgt.series.LibraryID] = true
	}
	if !seenInc["lib_loc"] || !seenInc["lib_rma_custom"] || seenInc["lib_rma_default"] {
		t.Fatalf("scrapeTargets(incremental) = %v, want lib_loc+lib_rma_custom and NOT lib_rma_default", seenInc)
	}

	// Full-library Force scrape (libraryID=="") must include lib_rma_custom, skip lib_rma_default,
	// match s_loc + s_rma_custom, and advance applied_chain_version to clear lib_rma_custom's rematch banner!
	run, err := m.StartMultiScrape(ctx, "", bangumi.ScrapeModeForce, false)
	if err != nil {
		t.Fatalf("StartMultiScrape(all, force): %v", err)
	}
	waitForManager(t, func() bool {
		runs := m.ScrapeRuns()
		return len(runs) > 0 && runs[0].ID == run.ID && runs[0].CompletedAt != ""
	})
	done := m.ScrapeRuns()[0]
	if done.Status != "success" || done.TotalSeries != 2 || done.Matched != 2 {
		t.Fatalf("all-library force scrape result = %+v, want status=success total=2 matched=2", done)
	}

	stCustomAfter, err := store.GetLibraryMetadataChainState(ctx, "lib_rma_custom")
	if err != nil || stCustomAfter.NeedsRematch || stCustomAfter.AppliedChainVersion != stCustomAfter.ChainVersion {
		t.Fatalf("lib_rma_custom state after force scrape = %+v err=%v, want NeedsRematch=false and AppliedChainVersion==ChainVersion", stCustomAfter, err)
	}

	// Uncustomized remote_ma series must remain untouched.
	defaultMeta := readMetadata(t, store, "s_rma_default")
	if defaultMeta.ExtEntryID != "" || defaultMeta.ScrapeStatus == database.ScrapeStatusMatched {
		t.Fatalf("uncustomized remote_ma series was unexpectedly scraped: %+v", defaultMeta)
	}
	customMeta := readMetadata(t, store, "s_rma_custom")
	if customMeta.ExtEntryID == "" || customMeta.ScrapeStatus != database.ScrapeStatusMatched {
		t.Fatalf("customized remote_ma series was not matched: %+v", customMeta)
	}
}
