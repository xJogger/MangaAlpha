package database

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestCoverSizePresetDefaultsNormalizationAndAtomicTransitions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := Open(filepath.Join(t.TempDir(), "cover-preset.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// 1. Helpers: NormalizeCoverSizePreset & IsValidCoverSizePreset.
	for _, tc := range []struct {
		raw   string
		norm  string
		valid bool
	}{
		{"", CoverSizePresetHD, false},
		{"compact", CoverSizePresetCompact, true},
		{" COMPACT ", CoverSizePresetCompact, true},
		{"hd", CoverSizePresetHD, true},
		{"HD", CoverSizePresetHD, true},
		{"uhd", CoverSizePresetUHD, true},
		{"UHD", CoverSizePresetUHD, true},
		{"4k", CoverSizePresetHD, false},
		{"ultra", CoverSizePresetHD, false},
		{"medium", CoverSizePresetHD, false},
		{"legacy_400", CoverSizePresetHD, false},
	} {
		if got := NormalizeCoverSizePreset(tc.raw); got != tc.norm {
			t.Fatalf("NormalizeCoverSizePreset(%q) = %q, want %q", tc.raw, got, tc.norm)
		}
		if got := IsValidCoverSizePreset(tc.raw); got != tc.valid {
			t.Fatalf("IsValidCoverSizePreset(%q) = %v, want %v", tc.raw, got, tc.valid)
		}
	}

	// 2. Uninitialized/legacy DB defaults: preset=hd, epoch=0, legacy=true.
	preset, err := store.CoverSizePreset(ctx)
	if err != nil || preset != CoverSizePresetHD {
		t.Fatalf("default CoverSizePreset = (%q, %v), want (%q, nil)", preset, err, CoverSizePresetHD)
	}
	epoch, err := store.CoverPresetEpoch(ctx)
	if err != nil || epoch != 0 {
		t.Fatalf("default CoverPresetEpoch = (%d, %v), want (0, nil)", epoch, err)
	}
	legacy, err := store.CoverSizePresetLegacy(ctx)
	if err != nil || !legacy {
		t.Fatalf("default CoverSizePresetLegacy = (%v, %v), want (true, nil)", legacy, err)
	}
	rev0, err := store.CatalogRevision(ctx)
	if err != nil {
		t.Fatalf("CatalogRevision: %v", err)
	}

	// 3. Invalid preset is rejected via both SetCoverSizePreset and generic SetSetting without mutating epoch/catalog.
	for _, bad := range []string{"", "4k", "high", "low", "auto", "legacy_400"} {
		if changed, ep, err := store.SetCoverSizePreset(ctx, bad); !errors.Is(err, ErrInvalidCoverSizePreset) || changed || ep != 0 {
			t.Fatalf("SetCoverSizePreset(%q) = (%v, %d, %v), want ErrInvalidCoverSizePreset", bad, changed, ep, err)
		}
		if err := store.SetSetting(ctx, CoverSizePresetKey, bad); !errors.Is(err, ErrInvalidCoverSizePreset) {
			t.Fatalf("SetSetting(cover_size_preset, %q) = %v, want ErrInvalidCoverSizePreset", bad, err)
		}
	}
	if gotEpoch, _ := store.CoverPresetEpoch(ctx); gotEpoch != 0 {
		t.Fatalf("invalid preset mutated epoch to %d", gotEpoch)
	}
	if gotRev, _ := store.CatalogRevision(ctx); gotRev != rev0 {
		t.Fatalf("invalid preset bumped catalog %d -> %d", rev0, gotRev)
	}

	// 4. Transitioning out of legacy epoch==0 by explicitly selecting "hd" MUST advance epoch 0->1,
	//    bump catalog +1, and permanently clear legacy status.
	changed, newEpoch, err := store.SetCoverSizePreset(ctx, "HD")
	if err != nil || !changed || newEpoch != 1 {
		t.Fatalf("legacy->hd SetCoverSizePreset(HD) = (%v, %d, %v), want (true, 1, nil)", changed, newEpoch, err)
	}
	if gotRev, _ := store.CatalogRevision(ctx); gotRev != rev0+1 {
		t.Fatalf("legacy->hd SetCoverSizePreset catalog = %d, want %d", gotRev, rev0+1)
	}
	if gotLegacy, _ := store.CoverSizePresetLegacy(ctx); gotLegacy {
		t.Fatal("CoverSizePresetLegacy remained true after epoch advanced to 1")
	}

	// 5. Re-saving "hd" once epoch >= 1 is a strict no-op (epoch +0, catalog +0).
	changed, newEpoch, err = store.SetCoverSizePreset(ctx, "HD")
	if err != nil || changed || newEpoch != 1 {
		t.Fatalf("no-op SetCoverSizePreset(HD) = (%v, %d, %v), want (false, 1, nil)", changed, newEpoch, err)
	}
	if gotRev, _ := store.CatalogRevision(ctx); gotRev != rev0+1 {
		t.Fatalf("no-op SetCoverSizePreset bumped catalog %d -> %d", rev0+1, gotRev)
	}
	if err := store.SetSetting(ctx, CoverSizePresetKey, CoverSizePresetHD); err != nil {
		t.Fatalf("no-op SetSetting(hd): %v", err)
	}
	if gotEpoch, _ := store.CoverPresetEpoch(ctx); gotEpoch != 1 {
		t.Fatalf("no-op SetSetting bumped epoch to %d", gotEpoch)
	}
	if gotRev, _ := store.CatalogRevision(ctx); gotRev != rev0+1 {
		t.Fatalf("no-op SetSetting bumped catalog %d -> %d", rev0+1, gotRev)
	}

	// 6. Transition hd -> uhd atomically advances epoch 1->2 and catalog +1.
	changed, newEpoch, err = store.SetCoverSizePreset(ctx, "UHD")
	if err != nil || !changed || newEpoch != 2 {
		t.Fatalf("SetCoverSizePreset(UHD) = (%v, %d, %v), want (true, 2, nil)", changed, newEpoch, err)
	}
	if gotPreset, _ := store.CoverSizePreset(ctx); gotPreset != CoverSizePresetUHD {
		t.Fatalf("CoverSizePreset = %q, want %q", gotPreset, CoverSizePresetUHD)
	}
	if gotEpoch, _ := store.CoverPresetEpoch(ctx); gotEpoch != 2 {
		t.Fatalf("CoverPresetEpoch = %d, want 2", gotEpoch)
	}
	if gotRev, _ := store.CatalogRevision(ctx); gotRev != rev0+2 {
		t.Fatalf("CatalogRevision = %d, want %d", gotRev, rev0+2)
	}

	// 7. Generic SetSetting(cover_size_preset, compact) goes through the same atomic path (epoch 2->3, catalog +1).
	if err := store.SetSetting(ctx, CoverSizePresetKey, "compact"); err != nil {
		t.Fatalf("SetSetting(compact): %v", err)
	}
	if gotPreset, _ := store.CoverSizePreset(ctx); gotPreset != CoverSizePresetCompact {
		t.Fatalf("CoverSizePreset = %q, want %q", gotPreset, CoverSizePresetCompact)
	}
	if gotEpoch, _ := store.CoverPresetEpoch(ctx); gotEpoch != 3 {
		t.Fatalf("CoverPresetEpoch = %d, want 3", gotEpoch)
	}
	if gotRev, _ := store.CatalogRevision(ctx); gotRev != rev0+3 {
		t.Fatalf("CatalogRevision = %d, want %d", gotRev, rev0+3)
	}

	// 8. Re-saving compact via SetSetting is no-op.
	if err := store.SetSetting(ctx, CoverSizePresetKey, " COMPACT "); err != nil {
		t.Fatalf("no-op SetSetting(compact): %v", err)
	}
	if gotEpoch, _ := store.CoverPresetEpoch(ctx); gotEpoch != 3 {
		t.Fatalf("no-op SetSetting bumped epoch to %d", gotEpoch)
	}
	if gotRev, _ := store.CatalogRevision(ctx); gotRev != rev0+3 {
		t.Fatalf("no-op SetSetting bumped catalog to %d", gotRev)
	}
}

func TestEnsureFreshCoverSizePresetDistinguishesFreshFromLegacy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. Fresh empty DB with no legacy flat covers -> initializes hd + epoch=1 without bumping catalog.
	freshStore, err := Open(filepath.Join(t.TempDir(), "fresh.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer freshStore.Close()

	rev0, _ := freshStore.CatalogRevision(ctx)
	var freshProbeCalls int
	init1, err := freshStore.EnsureFreshCoverSizePreset(ctx, func() bool {
		freshProbeCalls++
		return false
	})
	if err != nil || !init1 {
		t.Fatalf("EnsureFreshCoverSizePreset(fresh) = (%v, %v), want (true, nil)", init1, err)
	}
	if freshProbeCalls != 1 {
		t.Fatalf("fresh DB disk probe calls = %d, want 1", freshProbeCalls)
	}
	if ep, _ := freshStore.CoverPresetEpoch(ctx); ep != 1 {
		t.Fatalf("fresh epoch = %d, want 1", ep)
	}
	if leg, _ := freshStore.CoverSizePresetLegacy(ctx); leg {
		t.Fatal("fresh DB should have CoverSizePresetLegacy=false")
	}
	if rev1, _ := freshStore.CatalogRevision(ctx); rev1 != rev0 {
		t.Fatalf("EnsureFreshCoverSizePreset bumped catalog %d -> %d", rev0, rev1)
	}
	// Second call is idempotent no-op and MUST invoke the disk probe 0 times (existing settings short-circuit).
	var repeatProbeCalls int
	init2, err := freshStore.EnsureFreshCoverSizePreset(ctx, func() bool {
		repeatProbeCalls++
		return true
	})
	if err != nil || init2 {
		t.Fatalf("repeat EnsureFreshCoverSizePreset = (%v, %v), want (false, nil)", init2, err)
	}
	if repeatProbeCalls != 0 {
		t.Fatalf("already-initialized DB disk probe calls = %d, want 0", repeatProbeCalls)
	}

	// 2. Empty DB with legacy flat covers on disk -> stays legacy (epoch=0).
	flatDiskStore, err := Open(filepath.Join(t.TempDir(), "legacy-disk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer flatDiskStore.Close()
	var flatProbeCalls int
	if initFlat, err := flatDiskStore.EnsureFreshCoverSizePreset(ctx, func() bool {
		flatProbeCalls++
		return true
	}); err != nil || initFlat {
		t.Fatalf("EnsureFreshCoverSizePreset(hasLegacyFlatCovers=true) = (%v, %v), want (false, nil)", initFlat, err)
	}
	if flatProbeCalls != 1 {
		t.Fatalf("empty DB disk probe calls = %d, want 1", flatProbeCalls)
	}
	if leg, _ := flatDiskStore.CoverSizePresetLegacy(ctx); !leg {
		t.Fatal("DB with legacy flat covers on disk must remain legacy")
	}

	// 3. Upgraded DB with existing books -> stays legacy (epoch=0) and MUST invoke disk probe 0 times.
	upgradedStore, err := Open(filepath.Join(t.TempDir(), "upgraded.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer upgradedStore.Close()
	if err := upgradedStore.UpsertLibrary(ctx, Library{
		ID: "lib1", Name: "Lib1", ProviderType: ProviderLocal, RootCID: "local:/tmp/a", RootPath: "/tmp/a", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := nowText()
	if _, err := upgradedStore.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('s1','lib1','c1','S1','S1',?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := upgradedStore.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_created_at,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b1','s1','lib1','S1/01.cbz','c1','01.cbz',100,'','',?,?,1,?,?,'scan')`, now, now, now, now); err != nil {
		t.Fatal(err)
	}
	var upgradedProbeCalls int
	if initUp, err := upgradedStore.EnsureFreshCoverSizePreset(ctx, func() bool {
		upgradedProbeCalls++
		return false
	}); err != nil || initUp {
		t.Fatalf("EnsureFreshCoverSizePreset(books>0) = (%v, %v), want (false, nil)", initUp, err)
	}
	if upgradedProbeCalls != 0 {
		t.Fatalf("non-empty DB disk probe calls = %d, want 0", upgradedProbeCalls)
	}
	if ep, _ := upgradedStore.CoverPresetEpoch(ctx); ep != 0 {
		t.Fatalf("upgraded DB epoch = %d, want 0", ep)
	}
	if leg, _ := upgradedStore.CoverSizePresetLegacy(ctx); !leg {
		t.Fatal("upgraded DB must remain legacy until explicit preset save")
	}
}
