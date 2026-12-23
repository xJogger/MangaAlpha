package database

import (
	"context"
	"path/filepath"
	"testing"
)

func TestLibraryCoverPolicyAndKoboDescreenDitherMigrations(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "foundation.db")

	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open fresh db: %v", err)
	}
	if _, err := store.ClaimAdmin(ctx, "admin", "TestPass123!"); err != nil {
		t.Fatalf("ClaimAdmin: %v", err)
	}

	// Verify fresh schema supports libraries.cover_policy roundtrip across all library queries.
	lib := Library{
		ID:           "lib_cover_policy",
		Name:         "Cover Policy Lib",
		ProviderType: ProviderLocal,
		RootCID:      "local:/synthetic/cover-policy",
		RootPath:     "/synthetic/cover-policy",
		Enabled:      true,
		CoverPolicy:  CoverPolicyLocalFirst,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}

	gotLib, err := store.Library(ctx, lib.ID)
	if err != nil || gotLib.CoverPolicy != CoverPolicyLocalFirst {
		t.Fatalf("Library() CoverPolicy = %q, err=%v", gotLib.CoverPolicy, err)
	}
	gotBasic, err := store.LibraryBasic(ctx, lib.ID)
	if err != nil || gotBasic.CoverPolicy != CoverPolicyLocalFirst {
		t.Fatalf("LibraryBasic() CoverPolicy = %q, err=%v", gotBasic.CoverPolicy, err)
	}
	allLibs, err := store.Libraries(ctx, false)
	if err != nil || len(allLibs) != 1 || allLibs[0].CoverPolicy != CoverPolicyLocalFirst {
		t.Fatalf("Libraries() = %+v, err=%v", allLibs, err)
	}
	basicLibs, err := store.LibrariesBasic(ctx, false)
	if err != nil || len(basicLibs) != 1 || basicLibs[0].CoverPolicy != CoverPolicyLocalFirst {
		t.Fatalf("LibrariesBasic() = %+v, err=%v", basicLibs, err)
	}

	// Verify kobo_devices descreen + dither_mode defaults, persistence, and validation.
	dev, err := store.CreateKoboDevice(ctx, "Clara BW", "hash-foundation-1", "prev01")
	if err != nil {
		t.Fatalf("CreateKoboDevice: %v", err)
	}
	if dev.Descreen != 0 || dev.DitherMode != "none" {
		t.Fatalf("new KoboDevice defaults = (descreen=%d, dither=%q), want (0, \"none\")", dev.Descreen, dev.DitherMode)
	}

	dev.Descreen = 35
	dev.DitherMode = "floyd16"
	updated, err := store.UpdateKoboDevice(ctx, dev)
	if err != nil {
		t.Fatalf("UpdateKoboDevice valid: %v", err)
	}
	if updated.Descreen != 35 || updated.DitherMode != "floyd16" {
		t.Fatalf("updated KoboDevice = (descreen=%d, dither=%q), want (35, \"floyd16\")", updated.Descreen, updated.DitherMode)
	}

	// Empty dither_mode normalizes to "none" for backwards compatibility with callers omitting it.
	dev.Descreen = 0
	dev.DitherMode = ""
	updated, err = store.UpdateKoboDevice(ctx, dev)
	if err != nil || updated.DitherMode != "none" || updated.Descreen != 0 {
		t.Fatalf("UpdateKoboDevice empty dither_mode = (%d, %q), err=%v", updated.Descreen, updated.DitherMode, err)
	}

	// Invalid descreen / dither_mode must be rejected.
	badDescreen := dev
	badDescreen.Descreen = 101
	if _, err := store.UpdateKoboDevice(ctx, badDescreen); err == nil {
		t.Fatal("expected error for descreen > 100")
	}
	badDescreen.Descreen = -1
	if _, err := store.UpdateKoboDevice(ctx, badDescreen); err == nil {
		t.Fatal("expected error for descreen < 0")
	}
	badDither := dev
	badDither.DitherMode = "invalid_dither"
	if _, err := store.UpdateKoboDevice(ctx, badDither); err == nil {
		t.Fatal("expected error for unsupported dither_mode")
	}

	// Simulate legacy pre-v4.9.0 database missing cover_policy, descreen, and dither_mode
	// (with the pre-v4.9.0 libraries trigger that did not yet reference cover_policy).
	for _, stmt := range []string{
		`DROP TRIGGER IF EXISTS fk115_shelf_libraries_update`,
		`CREATE TRIGGER fk115_shelf_libraries_update AFTER UPDATE OF enabled,name,provider_type,one_shot ON libraries WHEN (SELECT bulk_mode FROM shelf_revision WHERE id=1)=0 BEGIN UPDATE shelf_revision SET catalog=catalog+1 WHERE id=1; END`,
		`ALTER TABLE libraries DROP COLUMN cover_policy`,
		`ALTER TABLE kobo_devices DROP COLUMN descreen`,
		`ALTER TABLE kobo_devices DROP COLUMN dither_mode`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatalf("simulate legacy schema (%s): %v", stmt, err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close before legacy reopen: %v", err)
	}

	// Re-open must idempotently add all 3 columns with zero data loss and default values.
	reopened, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open legacy db: %v", err)
	}
	defer reopened.Close()

	reopenedLib, err := reopened.Library(ctx, lib.ID)
	if err != nil {
		t.Fatalf("reopened.Library: %v", err)
	}
	if reopenedLib.Name != lib.Name || reopenedLib.CoverPolicy != "" {
		t.Fatalf("reopened legacy library = %+v", reopenedLib)
	}

	reopenedDev, err := reopened.KoboDeviceByID(ctx, dev.ID)
	if err != nil {
		t.Fatalf("reopened.KoboDeviceByID: %v", err)
	}
	if reopenedDev.Name != dev.Name || reopenedDev.Descreen != 0 || reopenedDev.DitherMode != "none" {
		t.Fatalf("reopened legacy device = %+v", reopenedDev)
	}

	// Re-open a second time to verify strict idempotency.
	if err := reopened.Close(); err != nil {
		t.Fatalf("Close before second reopen: %v", err)
	}
	reopened2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open second reopen: %v", err)
	}
	defer reopened2.Close()
}
