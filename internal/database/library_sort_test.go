package database

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestLibrariesNaturalSortingAcrossGroups(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := Open(filepath.Join(t.TempDir(), "library-sort.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// Seed top-level libraries (including numeric 1/2/10/14, Chinese numbered names,
	// same-name tie-breaker, disabled libraries, and union member libraries).
	seed := []Library{
		{ID: "lib_14", Name: "14", ProviderType: ProviderLocal, RootCID: "local:/14", RootPath: "/14", Enabled: true},
		{ID: "lib_2", Name: "2", ProviderType: ProviderLocal, RootCID: "local:/2", RootPath: "/2", Enabled: true},
		{ID: "lib_10", Name: "10", ProviderType: ProviderLocal, RootCID: "local:/10", RootPath: "/10", Enabled: true},
		{ID: "lib_1", Name: "1", ProviderType: ProviderLocal, RootCID: "local:/1", RootPath: "/1", Enabled: true},
		{ID: "lib_zh10", Name: "漫画库 10", ProviderType: ProviderLocal, RootCID: "local:/zh10", RootPath: "/zh10", Enabled: true},
		{ID: "lib_zh2", Name: "漫画库 2", ProviderType: ProviderLocal, RootCID: "local:/zh2", RootPath: "/zh2", Enabled: true},
		{ID: "lib_zh1", Name: "漫画库 1", ProviderType: ProviderLocal, RootCID: "local:/zh1", RootPath: "/zh1", Enabled: true},
		{ID: "lib_dup_b", Name: "Same", ProviderType: ProviderLocal, RootCID: "local:/sb", RootPath: "/sb", Enabled: true},
		{ID: "lib_dup_a", Name: "same", ProviderType: ProviderLocal, RootCID: "local:/sa", RootPath: "/sa", Enabled: true},
		{ID: "lib_dis_10", Name: "停用 10", ProviderType: ProviderLocal, RootCID: "local:/d10", RootPath: "/d10", Enabled: false},
		{ID: "lib_dis_2", Name: "停用 2", ProviderType: ProviderLocal, RootCID: "local:/d2", RootPath: "/d2", Enabled: false},
		{ID: "lib_mem_10", Name: "成员 10", ProviderType: ProviderLocal, RootCID: "local:/m10", RootPath: "/m10", Enabled: true},
		{ID: "lib_mem_2", Name: "成员 2", ProviderType: ProviderLocal, RootCID: "local:/m2", RootPath: "/m2", Enabled: true},
	}
	for _, lib := range seed {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatalf("UpsertLibrary(%s): %v", lib.ID, err)
		}
	}
	unionLib, _, err := store.CreateUnionLibrary(ctx, "联合 3", true, []string{"lib_mem_10", "lib_mem_2"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}

	assertOrder := func(label string, libs []Library, wantIDs []string) {
		t.Helper()
		gotIDs := make([]string, len(libs))
		for i, l := range libs {
			gotIDs[i] = l.ID
		}
		if !slices.Equal(gotIDs, wantIDs) {
			t.Fatalf("%s order mismatch:\n got: %v\nwant: %v", label, gotIDs, wantIDs)
		}
	}

	// Enabled top-level only (enabledOnly=true): 1 -> 2 -> 10 -> 14 -> same(a) -> Same(b) -> 漫画库 1 -> 漫画库 2 -> 漫画库 10 -> 联合 3
	wantVisible := []string{
		"lib_1", "lib_2", "lib_10", "lib_14",
		"lib_dup_a", "lib_dup_b",
		"lib_zh1", "lib_zh2", "lib_zh10",
		unionLib.ID,
	}
	basicVisible, err := store.LibrariesBasic(ctx, true)
	if err != nil {
		t.Fatalf("LibrariesBasic(true): %v", err)
	}
	assertOrder("LibrariesBasic(true)", basicVisible, wantVisible)

	fullVisible, err := store.Libraries(ctx, true)
	if err != nil {
		t.Fatalf("Libraries(true): %v", err)
	}
	assertOrder("Libraries(true)", fullVisible, wantVisible)

	// All libraries (enabledOnly=false):
	// Group 1: enabled top-level (natural)
	// Group 2: enabled union members (natural: 成员 2 -> 成员 10)
	// Group 3: disabled libraries (natural: 停用 2 -> 停用 10)
	wantAll := append(slices.Clone(wantVisible), "lib_mem_2", "lib_mem_10", "lib_dis_2", "lib_dis_10")

	basicAll, err := store.LibrariesBasic(ctx, false)
	if err != nil {
		t.Fatalf("LibrariesBasic(false): %v", err)
	}
	assertOrder("LibrariesBasic(false)", basicAll, wantAll)

	fullAll, err := store.Libraries(ctx, false)
	if err != nil {
		t.Fatalf("Libraries(false): %v", err)
	}
	assertOrder("Libraries(false)", fullAll, wantAll)
}
