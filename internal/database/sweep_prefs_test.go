package database

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
)

func TestLibrarySweepPrefsMigrationCRUDValidationAndScheduleIsolation(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "sweep-prefs.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	// Simulate legacy DB upgrade where library_sweep_prefs did not exist yet, then re-open.
	if _, err := store.DB().ExecContext(ctx, `DROP TABLE library_sweep_prefs`); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	store, err = Open(dbPath)
	if err != nil {
		t.Fatalf("reopen migrate: %v", err)
	}
	defer store.Close()

	// Create standalone local, remote, and union libraries.
	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib-local", Name: "Local", ProviderType: ProviderLocal, RootCID: "local:/a", RootPath: "/a", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib-remote", Name: "Remote", ProviderType: Provider115, RootCID: "115-root", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib-m1", Name: "Member Local", ProviderType: ProviderLocal, RootCID: "local:/m1", RootPath: "/m1", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib-m2", Name: "Member 115", ProviderType: Provider115, RootCID: "115-m2", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	unionLib, _, err := store.CreateUnionLibrary(ctx, "Mixed Union", true, []string{"lib-m1", "lib-m2"})
	if err != nil {
		t.Fatal(err)
	}

	// Default when no row exists.
	def, err := store.LibrarySweepPref(ctx, "lib-local")
	if err != nil {
		t.Fatal(err)
	}
	if def.Remembered || def.ExtractLocalCover || def.ExtractRemoteCover || def.RemoteCoverLimit != 5 || len(def.ScanMemberLibraryIDs) != 0 {
		t.Fatalf("unexpected default sweep pref: %+v", def)
	}

	// Capture shelf_revision.catalog before writes; sweep prefs must never bump catalog.
	var catalogBefore int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&catalogBefore); err != nil {
		t.Fatal(err)
	}

	// Save schedule on union library first; sweep pref changes must not alter schedule and vice versa.
	origSched, err := store.UpsertLibrarySchedule(ctx, LibrarySchedule{
		LibraryID:            unionLib.ID,
		Enabled:              true,
		Frequency:            "daily",
		TimeOfDay:            "04:30",
		ScanMemberLibraryIDs: []string{"lib-m1"},
		AutoBangumi:          true,
		AutoCoverLimit:       10,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Standalone physical library strips scanMemberLibraryIds and normalizes remoteCoverLimit=0 when extractRemote=false.
	savedLocal, err := store.UpsertLibrarySweepPref(ctx, LibrarySweepPref{
		LibraryID:            "lib-local",
		Remembered:           true,
		ExtractLocalCover:    true,
		ExtractRemoteCover:   false,
		RemoteCoverLimit:     0,
		ScanMemberLibraryIDs: []string{"lib-m1", "bogus"},
	})
	if err != nil {
		t.Fatalf("UpsertLibrarySweepPref standalone: %v", err)
	}
	if !savedLocal.Remembered || !savedLocal.ExtractLocalCover || savedLocal.ExtractRemoteCover ||
		savedLocal.RemoteCoverLimit != 5 || len(savedLocal.ScanMemberLibraryIDs) != 0 {
		t.Fatalf("unexpected saved local pref: %+v", savedLocal)
	}

	// Union library filters scanMemberLibraryIds against existing union members only.
	savedUnion, err := store.UpsertLibrarySweepPref(ctx, LibrarySweepPref{
		LibraryID:            unionLib.ID,
		Remembered:           true,
		ExtractLocalCover:    true,
		ExtractRemoteCover:   true,
		RemoteCoverLimit:     12,
		ScanMemberLibraryIDs: []string{"lib-m2", "nonexistent", "lib-m2", "lib-local"},
	})
	if err != nil {
		t.Fatalf("UpsertLibrarySweepPref union: %v", err)
	}
	if !reflect.DeepEqual(savedUnion.ScanMemberLibraryIDs, []string{"lib-m2"}) || savedUnion.RemoteCoverLimit != 12 {
		t.Fatalf("unexpected saved union pref: %+v", savedUnion)
	}

	// Unlimited (-1) remote cover limit is allowed.
	savedRemote, err := store.UpsertLibrarySweepPref(ctx, LibrarySweepPref{
		LibraryID:          "lib-remote",
		Remembered:         true,
		ExtractRemoteCover: true,
		RemoteCoverLimit:   -1,
	})
	if err != nil || savedRemote.RemoteCoverLimit != -1 {
		t.Fatalf("expected -1 remoteCoverLimit to succeed, got %+v, err=%v", savedRemote, err)
	}

	// Validation errors: remoteCoverLimit=0 when ExtractRemoteCover=true, out-of-range, sub-library.
	if _, err := store.UpsertLibrarySweepPref(ctx, LibrarySweepPref{
		LibraryID: "lib-remote", ExtractRemoteCover: true, RemoteCoverLimit: 0,
	}); err == nil {
		t.Fatal("expected error for extractRemoteCover=true with remoteCoverLimit=0")
	}
	if _, err := store.UpsertLibrarySweepPref(ctx, LibrarySweepPref{
		LibraryID: "lib-remote", ExtractRemoteCover: true, RemoteCoverLimit: -2,
	}); err == nil {
		t.Fatal("expected error for remoteCoverLimit=-2")
	}
	if _, err := store.UpsertLibrarySweepPref(ctx, LibrarySweepPref{
		LibraryID: "lib-remote", ExtractRemoteCover: false, RemoteCoverLimit: 10001,
	}); err == nil {
		t.Fatal("expected error for remoteCoverLimit=10001")
	}
	if _, err := store.UpsertLibrarySweepPref(ctx, LibrarySweepPref{
		LibraryID: "lib-m1", Remembered: true,
	}); err == nil {
		t.Fatal("expected error when saving sweep pref on union sub-library")
	}

	// Verify schedule remained completely untouched after saving union sweep pref.
	schedAfter, err := store.LibrarySchedule(ctx, unionLib.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(schedAfter.ScanMemberLibraryIDs, origSched.ScanMemberLibraryIDs) ||
		schedAfter.AutoCoverLimit != origSched.AutoCoverLimit || schedAfter.TimeOfDay != origSched.TimeOfDay {
		t.Fatalf("schedule mutated by sweep pref write: before=%+v after=%+v", origSched, schedAfter)
	}

	// Mutating schedule must NOT alter sweep pref.
	if _, err := store.UpsertLibrarySchedule(ctx, LibrarySchedule{
		LibraryID: unionLib.ID, Enabled: false, Frequency: "weekly", Weekday: 2, TimeOfDay: "06:00",
		ScanMemberLibraryIDs: []string{"lib-m1", "lib-m2"}, AutoBangumi: false, AutoCoverLimit: 0,
	}); err != nil {
		t.Fatal(err)
	}
	unionPrefAfter, err := store.LibrarySweepPref(ctx, unionLib.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(unionPrefAfter.ScanMemberLibraryIDs, []string{"lib-m2"}) ||
		unionPrefAfter.RemoteCoverLimit != 12 || !unionPrefAfter.Remembered {
		t.Fatalf("sweep pref mutated by schedule write: %+v", unionPrefAfter)
	}

	// Map read returns all saved rows.
	allPrefs, err := store.LibrarySweepPrefs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(allPrefs) != 3 {
		t.Fatalf("expected 3 saved sweep prefs, got %d: %+v", len(allPrefs), allPrefs)
	}

	// Resetting remembered=false preserves settings cleanly.
	savedLocal.Remembered = false
	resetLocal, err := store.UpsertLibrarySweepPref(ctx, savedLocal)
	if err != nil || resetLocal.Remembered {
		t.Fatalf("reset remembered failed: %+v, err=%v", resetLocal, err)
	}

	var catalogAfter int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&catalogAfter); err != nil {
		t.Fatal(err)
	}
	if catalogAfter != catalogBefore {
		t.Fatalf("sweep pref writes unexpectedly bumped shelf_revision.catalog: before=%d after=%d", catalogBefore, catalogAfter)
	}
}
