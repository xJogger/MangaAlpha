package database

import (
	"path/filepath"
	"testing"
	"time"
)

func TestSearchFTSVersionV4AndUpgradeRebuild(t *testing.T) {
	t.Parallel()
	if currentSearchFTSVersion != "v4" {
		t.Fatalf("currentSearchFTSVersion = %q, want %q", currentSearchFTSVersion, "v4")
	}

	dbPath := filepath.Join(t.TempDir(), "search-fts-v4.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	if err := store.UpsertLibrary(ctx, Library{ID: "lib-fts", Name: "FTS", RootCID: "r-fts", Enabled: true}); err != nil {
		store.Close()
		t.Fatal(err)
	}
	insertCatalogSeries(t, store, "lib-fts", "s-fts-1", "Starlight Atelier", []catalogBookTime{{}})

	// Downgrade stored version markers to v3 to simulate upgrading an existing v4.5.1 database.
	if err := store.SetSetting(ctx, searchFTSSeriesVersionKey, "v3"); err != nil {
		store.Close()
		t.Fatal(err)
	}
	if err := store.SetSetting(ctx, searchFTSBooksVersionKey, "v3"); err != nil {
		store.Close()
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		sv, _ := reopened.GetSetting(ctx, searchFTSSeriesVersionKey)
		bv, _ := reopened.GetSetting(ctx, searchFTSBooksVersionKey)
		if sv == "v4" && bv == "v4" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	sv, err := reopened.GetSetting(ctx, searchFTSSeriesVersionKey)
	if err != nil || sv != "v4" {
		t.Fatalf("series FTS version after reopen = %q (err=%v), want v4", sv, err)
	}
	bv, err := reopened.GetSetting(ctx, searchFTSBooksVersionKey)
	if err != nil || bv != "v4" {
		t.Fatalf("books FTS version after reopen = %q (err=%v), want v4", bv, err)
	}

	items, total, err := reopened.SeriesPage(ctx, SeriesQuery{Search: "Starlight", Size: 10})
	if err != nil || total != 1 || len(items) != 1 || items[0].ID != "s-fts-1" {
		t.Fatalf("FTS search after v3->v4 rebuild: total=%d items=%+v err=%v", total, items, err)
	}
}
