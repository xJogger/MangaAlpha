package database

import (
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
	} {
		if got := NormalizeCoverSizePreset(tc.raw); got != tc.norm {
			t.Fatalf("NormalizeCoverSizePreset(%q) = %q, want %q", tc.raw, got, tc.norm)
		}
		if got := IsValidCoverSizePreset(tc.raw); got != tc.valid {
			t.Fatalf("IsValidCoverSizePreset(%q) = %v, want %v", tc.raw, got, tc.valid)
		}
	}

	// 2. Fresh DB defaults: preset=hd, epoch=0.
	preset, err := store.CoverSizePreset(ctx)
	if err != nil || preset != CoverSizePresetHD {
		t.Fatalf("default CoverSizePreset = (%q, %v), want (%q, nil)", preset, err, CoverSizePresetHD)
	}
	epoch, err := store.CoverPresetEpoch(ctx)
	if err != nil || epoch != 0 {
		t.Fatalf("default CoverPresetEpoch = (%d, %v), want (0, nil)", epoch, err)
	}
	rev0, err := store.CatalogRevision(ctx)
	if err != nil {
		t.Fatalf("CatalogRevision: %v", err)
	}

	// 3. Invalid preset is rejected via both SetCoverSizePreset and generic SetSetting without mutating epoch/catalog.
	for _, bad := range []string{"", "4k", "high", "low", "auto"} {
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

	// 4. Setting hd when already effectively hd is a strict no-op (epoch +0, catalog +0).
	changed, newEpoch, err := store.SetCoverSizePreset(ctx, "HD")
	if err != nil || changed || newEpoch != 0 {
		t.Fatalf("no-op SetCoverSizePreset(HD) = (%v, %d, %v), want (false, 0, nil)", changed, newEpoch, err)
	}
	if gotRev, _ := store.CatalogRevision(ctx); gotRev != rev0 {
		t.Fatalf("no-op SetCoverSizePreset bumped catalog %d -> %d", rev0, gotRev)
	}
	if err := store.SetSetting(ctx, CoverSizePresetKey, CoverSizePresetHD); err != nil {
		t.Fatalf("no-op SetSetting(hd): %v", err)
	}
	if gotEpoch, _ := store.CoverPresetEpoch(ctx); gotEpoch != 0 {
		t.Fatalf("no-op SetSetting bumped epoch to %d", gotEpoch)
	}
	if gotRev, _ := store.CatalogRevision(ctx); gotRev != rev0 {
		t.Fatalf("no-op SetSetting bumped catalog %d -> %d", rev0, gotRev)
	}

	// 5. Transition hd -> uhd atomically advances epoch 0->1 and catalog +1.
	changed, newEpoch, err = store.SetCoverSizePreset(ctx, "UHD")
	if err != nil || !changed || newEpoch != 1 {
		t.Fatalf("SetCoverSizePreset(UHD) = (%v, %d, %v), want (true, 1, nil)", changed, newEpoch, err)
	}
	if gotPreset, _ := store.CoverSizePreset(ctx); gotPreset != CoverSizePresetUHD {
		t.Fatalf("CoverSizePreset = %q, want %q", gotPreset, CoverSizePresetUHD)
	}
	if gotEpoch, _ := store.CoverPresetEpoch(ctx); gotEpoch != 1 {
		t.Fatalf("CoverPresetEpoch = %d, want 1", gotEpoch)
	}
	if gotRev, _ := store.CatalogRevision(ctx); gotRev != rev0+1 {
		t.Fatalf("CatalogRevision = %d, want %d", gotRev, rev0+1)
	}

	// 6. Generic SetSetting(cover_size_preset, compact) goes through the same atomic path (epoch 1->2, catalog +1).
	if err := store.SetSetting(ctx, CoverSizePresetKey, "compact"); err != nil {
		t.Fatalf("SetSetting(compact): %v", err)
	}
	if gotPreset, _ := store.CoverSizePreset(ctx); gotPreset != CoverSizePresetCompact {
		t.Fatalf("CoverSizePreset = %q, want %q", gotPreset, CoverSizePresetCompact)
	}
	if gotEpoch, _ := store.CoverPresetEpoch(ctx); gotEpoch != 2 {
		t.Fatalf("CoverPresetEpoch = %d, want 2", gotEpoch)
	}
	if gotRev, _ := store.CatalogRevision(ctx); gotRev != rev0+2 {
		t.Fatalf("CatalogRevision = %d, want %d", gotRev, rev0+2)
	}

	// 7. Re-saving compact via SetSetting is no-op.
	if err := store.SetSetting(ctx, CoverSizePresetKey, " COMPACT "); err != nil {
		t.Fatalf("no-op SetSetting(compact): %v", err)
	}
	if gotEpoch, _ := store.CoverPresetEpoch(ctx); gotEpoch != 2 {
		t.Fatalf("no-op SetSetting bumped epoch to %d", gotEpoch)
	}
	if gotRev, _ := store.CatalogRevision(ctx); gotRev != rev0+2 {
		t.Fatalf("no-op SetSetting bumped catalog to %d", gotRev)
	}
}
