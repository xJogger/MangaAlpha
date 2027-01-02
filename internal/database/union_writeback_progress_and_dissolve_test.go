package database

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestUnionWritebackDisableSingleMemberLibrary(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "wb-disable.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	coverRoot := t.TempDir()
	deletedRefs := wbInstallCleanupTracker(t, store, coverRoot)

	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib_a", Name: "Lib A", ProviderType: ProviderLocal, RootCID: "local:/a", RootPath: "/a", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	wbInsertPhysicalSeriesAndBook(t, store, "lib_a", "s_a", "RootA/Manga1", "b_a1", "Vol 01.cbz", 1024)

	unionLib, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{"lib_a"})
	if err != nil {
		t.Fatal(err)
	}
	uSeriesList, _, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 10})
	if err != nil || len(uSeriesList) != 1 {
		t.Fatalf("union series: len=%d err=%v", len(uSeriesList), err)
	}
	uBooks, _, err := store.BooksPage(ctx, BookQuery{SeriesID: uSeriesList[0].ID, Unpaged: true})
	if err != nil || len(uBooks) != 1 {
		t.Fatalf("union books: len=%d err=%v", len(uBooks), err)
	}

	sCoverRef := wbImportedCoverRef("a")
	bCoverRef := wbImportedCoverRef("b")
	col, rl := wbCurateFullUnionState(t, store, ctx, coverRoot, uSeriesList[0], uBooks[0], sCoverRef, bCoverRef)

	// Disable the sole member library and refresh the union (triggers deleteUnionCatalogRows).
	if _, err := store.DB().ExecContext(ctx, `UPDATE libraries SET enabled=0 WHERE id='lib_a'`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RefreshUnionLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	if len(*deletedRefs) != 0 {
		t.Fatalf("imported covers were erroneously deleted on disable: %v", *deletedRefs)
	}

	// While disabled, physical library must not ghost in visible collections/readlists.
	nsfwCtx := WithUserScope(ctx, UserScope{UserID: "admin", IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
	colWhileDisabled, err := store.CollectionByID(nsfwCtx, col.ID)
	if err != nil || len(colWhileDisabled.SeriesIDs) != 0 || !colWhileDisabled.Filtered {
		t.Fatalf("disabled physical series leaked into visible collection: %+v err=%v", colWhileDisabled, err)
	}

	// Dissolve union and re-enable lib_a -> everything immediately visible!
	if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE libraries SET enabled=1 WHERE id='lib_a'`); err != nil {
		t.Fatal(err)
	}
	wbAssertPhysicalStatePreserved(t, store, ctx, coverRoot, "s_a", "b_a1", col.ID, rl.ID, sCoverRef, bCoverRef)
}

func TestUnionWritebackRemoveMemberLibrary(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "wb-remove.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	coverRoot := t.TempDir()
	deletedRefs := wbInstallCleanupTracker(t, store, coverRoot)

	for _, id := range []string{"lib_a", "lib_b"} {
		if err := store.UpsertLibrary(ctx, Library{
			ID: id, Name: id, ProviderType: ProviderLocal, RootCID: "local:/" + id, RootPath: "/" + id, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	wbInsertPhysicalSeriesAndBook(t, store, "lib_a", "s_a_only", "RootA/OnlyA", "b_a_only", "Vol 01.cbz", 1024)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_b", "s_b_only", "RootB/OnlyB", "b_b_only", "Vol 01.cbz", 1024)

	unionLib, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{"lib_a", "lib_b"})
	if err != nil {
		t.Fatal(err)
	}
	uSeriesList, _, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 10})
	if err != nil || len(uSeriesList) != 2 {
		t.Fatalf("union series: len=%d err=%v", len(uSeriesList), err)
	}
	var uSeriesA Series
	for _, s := range uSeriesList {
		if s.Name == "OnlyA" {
			uSeriesA = s
		}
	}
	uBooksA, _, err := store.BooksPage(ctx, BookQuery{SeriesID: uSeriesA.ID, Unpaged: true})
	if err != nil || len(uBooksA) != 1 {
		t.Fatalf("union books A: len=%d err=%v", len(uBooksA), err)
	}

	sCoverRef := wbImportedCoverRef("c")
	bCoverRef := wbImportedCoverRef("d")
	col, rl := wbCurateFullUnionState(t, store, ctx, coverRoot, uSeriesA, uBooksA[0], sCoverRef, bCoverRef)

	// Remove lib_a from the union while keeping lib_b.
	if _, _, err := store.UpdateUnionLibrary(ctx, unionLib.ID, nil, nil, []string{"lib_b"}); err != nil {
		t.Fatal(err)
	}
	if len(*deletedRefs) != 0 {
		t.Fatalf("imported covers were erroneously deleted on member removal: %v", *deletedRefs)
	}
	wbAssertPhysicalStatePreserved(t, store, ctx, coverRoot, "s_a_only", "b_a_only", col.ID, rl.ID, sCoverRef, bCoverRef)
}

func TestUnionWritebackDeleteUnionLibrary(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "wb-delete-union.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	coverRoot := t.TempDir()
	deletedRefs := wbInstallCleanupTracker(t, store, coverRoot)

	for _, id := range []string{"lib_a", "lib_b"} {
		if err := store.UpsertLibrary(ctx, Library{
			ID: id, Name: id, ProviderType: ProviderLocal, RootCID: "local:/" + id, RootPath: "/" + id, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	wbInsertPhysicalSeriesAndBook(t, store, "lib_a", "s_a", "RootA/Shared", "b_a1", "Vol 01.cbz", 2048)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_b", "s_b", "RootB/Shared", "b_b1", "Vol 01.cbz", 1024)

	unionLib, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{"lib_a", "lib_b"})
	if err != nil {
		t.Fatal(err)
	}
	uSeriesList, _, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 10})
	if err != nil || len(uSeriesList) != 1 {
		t.Fatalf("union series: len=%d err=%v", len(uSeriesList), err)
	}
	uBooks, _, err := store.BooksPage(ctx, BookQuery{SeriesID: uSeriesList[0].ID, Unpaged: true})
	if err != nil || len(uBooks) != 1 {
		t.Fatalf("union books: len=%d err=%v", len(uBooks), err)
	}

	sCoverRef := wbImportedCoverRef("e")
	bCoverRef := wbImportedCoverRef("f")
	col, rl := wbCurateFullUnionState(t, store, ctx, coverRoot, uSeriesList[0], uBooks[0], sCoverRef, bCoverRef)

	// Delete the entire union library directly -> writeback must preserve state on BOTH physical layers!
	if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	if len(*deletedRefs) != 0 {
		t.Fatalf("imported covers were erroneously deleted on union DeleteLibrary: %v", *deletedRefs)
	}
	wbAssertPhysicalStatePreserved(t, store, ctx, coverRoot, "s_a", "b_a1", col.ID, rl.ID, sCoverRef, bCoverRef)
	wbAssertPhysicalStatePreserved(t, store, ctx, coverRoot, "s_b", "b_b1", col.ID, rl.ID, sCoverRef, bCoverRef)
}

func TestCollectionAndReadListPatchPreservesInvisibleEntries(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "patch-preserve.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	for _, lib := range []Library{
		{ID: "lib_vis", Name: "Visible", ProviderType: ProviderLocal, RootCID: "local:/vis", RootPath: "/vis", Enabled: true},
		{ID: "lib_off", Name: "Offline", ProviderType: ProviderLocal, RootCID: "local:/off", RootPath: "/off", Enabled: true},
		{ID: "lib_scope", Name: "OutOfScope", ProviderType: ProviderLocal, RootCID: "local:/scope", RootPath: "/scope", Enabled: true},
		{ID: "lib_member", Name: "UnionMember", ProviderType: ProviderLocal, RootCID: "local:/member", RootPath: "/member", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	wbInsertPhysicalSeriesAndBook(t, store, "lib_vis", "s_v1", "Vis/S1", "b_v1", "V1.cbz", 100)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_vis", "s_v2", "Vis/S2", "b_v2", "V2.cbz", 100)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_vis", "s_nsfw", "Vis/NSFW", "b_nsfw", "N1.cbz", 100)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_off", "s_off", "Off/S", "b_off", "O1.cbz", 100)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_scope", "s_scope", "Scope/S", "b_scope", "SC1.cbz", 100)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_member", "s_mem", "Mem/S", "b_mem", "M1.cbz", 100)

	if err := store.SaveSeriesMetadata(ctx, SeriesMetadata{SeriesID: "s_nsfw", IsNSFW: true, NSFWLock: true}); err != nil {
		t.Fatal(err)
	}

	// Create collection & readlist with all 5 initial items while everything is visible to admin.
	adminAllCtx := WithUserScope(ctx, UserScope{UserID: "admin", IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
	col, err := store.CreateCollection(adminAllCtx, "保护测试收藏夹", true, []string{"s_v1", "s_off", "s_scope", "s_mem", "s_nsfw"})
	if err != nil {
		t.Fatal(err)
	}
	rl, err := store.CreateReadList(adminAllCtx, "保护测试阅读列表", "", true, []string{"b_v1", "b_off", "b_scope", "b_mem", "b_nsfw"})
	if err != nil {
		t.Fatal(err)
	}

	// Make 4 items invisible:
	// 1. lib_off disabled
	if _, err := store.DB().ExecContext(ctx, `UPDATE libraries SET enabled=0 WHERE id='lib_off'`); err != nil {
		t.Fatal(err)
	}
	// 2. lib_member enrolled in an active union (re-insert physical membership row to simulate written-back hidden member)
	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionMem", true, []string{"lib_member"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `INSERT OR IGNORE INTO collection_series(collection_id,series_id,position) VALUES(?,'s_mem',99)`, col.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `INSERT OR IGNORE INTO readlist_books(readlist_id,book_id,position) VALUES(?,'b_mem',99)`, rl.ID); err != nil {
		t.Fatal(err)
	}

	// 3 & 4. Caller context hides lib_scope (via HiddenLibraries) and disables ShowNSFW.
	patchCtx := WithUserScope(ctx, UserScope{
		UserID:          "admin",
		IsAdmin:         true,
		AllLibraries:    true,
		HiddenLibraries: map[string]struct{}{"lib_scope": {}},
		AllowNSFW:       true,
		ShowNSFW:        false,
	})

	// PATCH collection & readlist: replace s_v1 -> s_v2 and b_v1 -> b_v2.
	newSeries := []string{"s_v2"}
	updatedCol, err := store.UpdateCollection(patchCtx, col.ID, nil, nil, &newSeries)
	if err != nil {
		t.Fatal(err)
	}
	if !updatedCol.Filtered || !slices.Equal(updatedCol.SeriesIDs, []string{"s_v2"}) {
		t.Fatalf("updatedCol visible = %+v, want Filtered=true SeriesIDs=[s_v2]", updatedCol)
	}
	newBooks := []string{"b_v2"}
	updatedRL, err := store.UpdateReadList(patchCtx, rl.ID, nil, nil, nil, &newBooks)
	if err != nil {
		t.Fatal(err)
	}
	if !updatedRL.Filtered || !slices.Equal(updatedRL.BookIDs, []string{"b_v2"}) {
		t.Fatalf("updatedRL visible = %+v, want Filtered=true BookIDs=[b_v2]", updatedRL)
	}

	// Re-enable lib_off, dissolve unionLib, and inspect with full admin NSFW context:
	// s_v1/b_v1 must be replaced by s_v2/b_v2, while ALL 4 invisible items MUST survive!
	if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE libraries SET enabled=1 WHERE id='lib_off'`); err != nil {
		t.Fatal(err)
	}
	restoredCol, err := store.CollectionByID(adminAllCtx, col.ID)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(restoredCol.SeriesIDs, "s_v1") {
		t.Fatalf("visible removed s_v1 should not remain: %v", restoredCol.SeriesIDs)
	}
	for _, want := range []string{"s_v2", "s_off", "s_scope", "s_mem", "s_nsfw"} {
		if !slices.Contains(restoredCol.SeriesIDs, want) {
			t.Fatalf("restored collection lost %q: %v", want, restoredCol.SeriesIDs)
		}
	}
	restoredRL, err := store.ReadListByID(adminAllCtx, rl.ID)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(restoredRL.BookIDs, "b_v1") {
		t.Fatalf("visible removed b_v1 should not remain: %v", restoredRL.BookIDs)
	}
	for _, want := range []string{"b_v2", "b_off", "b_scope", "b_mem", "b_nsfw"} {
		if !slices.Contains(restoredRL.BookIDs, want) {
			t.Fatalf("restored readlist lost %q: %v", want, restoredRL.BookIDs)
		}
	}
}

func TestClearArchiveIndexesBulkModeAndPartialIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "clear-archive-indexes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib1", Name: "Lib 1", ProviderType: ProviderLocal, RootCID: "local:/l1", RootPath: "/l1", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	insertCatalogSeries(t, store, "lib1", "s1", "Work", make([]catalogBookTime, 10))
	books, _, err := store.BooksPage(ctx, BookQuery{SeriesID: "s1", Unpaged: true})
	if err != nil || len(books) != 10 {
		t.Fatalf("books = %d, err=%v", len(books), err)
	}
	for i, b := range books {
		if err := store.RecordArchiveIndexBuild(ctx, b.ID, "v1", `["p1.jpg"]`, 1, 0); err != nil {
			t.Fatal(err)
		}
		if i < 2 {
			if err := store.RecordBookEPUBState(ctx, b.ID, "v1", EPUBLayoutComic, "rtl", EPUBModeAuto); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Verify idx_books_epub_state_nonempty exists and is chosen by SQLite planner.
	plan := explainR1A(t, store, `
UPDATE books SET epub_layout='',epub_layout_version='',reading_dir_hint=''
WHERE epub_layout<>'' OR epub_layout_version<>'' OR reading_dir_hint<>''`)
	if !strings.Contains(plan, "idx_books_epub_state_nonempty") {
		t.Fatalf("EPUB reset UPDATE did not hit idx_books_epub_state_nonempty:\n%s", plan)
	}

	var catBefore, progBefore, bulkBefore int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog, progress, bulk_mode FROM shelf_revision WHERE id=1`).Scan(&catBefore, &progBefore, &bulkBefore); err != nil {
		t.Fatal(err)
	}
	if bulkBefore != 0 {
		t.Fatalf("bulk_mode before clear = %d, want 0", bulkBefore)
	}

	if err := store.ClearArchiveIndexes(ctx); err != nil {
		t.Fatal(err)
	}

	var catAfter, progAfter, bulkAfter, zipCount, epubNonEmpty int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog, progress, bulk_mode FROM shelf_revision WHERE id=1`).Scan(&catAfter, &progAfter, &bulkAfter); err != nil {
		t.Fatal(err)
	}
	if bulkAfter != 0 {
		t.Fatalf("bulk_mode after clear = %d, want 0", bulkAfter)
	}
	if catAfter != catBefore {
		t.Fatalf("shelf_revision.catalog bumped unexpectedly: %d -> %d", catBefore, catAfter)
	}
	if progAfter != progBefore+1 {
		t.Fatalf("shelf_revision.progress = %d -> %d, want single +1 bump (not per-book)", progBefore, progAfter)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT zip_index_count FROM global_stats_rollup WHERE id=1`).Scan(&zipCount); err != nil {
		t.Fatal(err)
	}
	if zipCount != 0 {
		t.Fatalf("global_stats_rollup.zip_index_count = %d, want 0", zipCount)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM books WHERE epub_layout<>'' OR epub_layout_version<>'' OR reading_dir_hint<>''`).Scan(&epubNonEmpty); err != nil {
		t.Fatal(err)
	}
	if epubNonEmpty != 0 {
		t.Fatalf("remaining non-empty EPUB state rows = %d, want 0", epubNonEmpty)
	}

	// Second ClearArchiveIndexes with 0 affected rows must NOT bump progress or leave bulk_mode=1.
	if err := store.ClearArchiveIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	var progAfter2, bulkAfter2 int64
	if err := store.DB().QueryRowContext(ctx, `SELECT progress, bulk_mode FROM shelf_revision WHERE id=1`).Scan(&progAfter2, &bulkAfter2); err != nil {
		t.Fatal(err)
	}
	if bulkAfter2 != 0 || progAfter2 != progAfter {
		t.Fatalf("empty ClearArchiveIndexes: bulk_mode=%d progress=%d (want 0, %d)", bulkAfter2, progAfter2, progAfter)
	}
}

func TestCollectionAndReadListRejectHiddenUnionMemberForNonAdmin(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "hidden-union-member-probe.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	for _, lib := range []Library{
		{ID: "lib_vis", Name: "Visible", ProviderType: ProviderLocal, RootCID: "local:/vis", RootPath: "/vis", Enabled: true},
		{ID: "lib_member", Name: "HiddenMember", ProviderType: ProviderLocal, RootCID: "local:/member", RootPath: "/member", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	wbInsertPhysicalSeriesAndBook(t, store, "lib_vis", "s_vis", "Vis/Work", "b_vis", "V1.cbz", 128)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_member", "s_mem", "Mem/Secret", "b_mem", "M1.cbz", 256)

	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionTop", true, []string{"lib_member"})
	if err != nil {
		t.Fatal(err)
	}

	userAll, err := store.CreateUser(ctx, CreateUserInput{
		Username: "member_probe_all", Password: "TestPassword!2026", AllLibraries: true, AllowNSFW: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	userWhitelist, err := store.CreateUser(ctx, CreateUserInput{
		Username:          "member_probe_wl",
		Password:          "TestPassword!2026",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{"lib_vis", "lib_member", unionLib.ID},
		AllowNSFW:         true,
	})
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name  string
		scope UserScope
	}{
		{name: "all-libraries", scope: userAll.Scope()},
		{name: "member-whitelist", scope: userWhitelist.Scope()},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			uCtx := WithUserScope(ctx, tc.scope)

			// Create with hidden union member ID must silently drop it without writing or leaking filtered=true.
			col, err := store.CreateCollection(uCtx, "Col-"+tc.name, true, []string{"s_vis", "s_mem"})
			if err != nil {
				t.Fatal(err)
			}
			if col.Filtered || !slices.Equal(col.SeriesIDs, []string{"s_vis"}) {
				t.Fatalf("CreateCollection = %+v, want Filtered=false SeriesIDs=[s_vis]", col)
			}
			var hiddenSeriesRows int
			if err := store.DB().QueryRowContext(ctx,
				`SELECT count(*) FROM collection_series WHERE collection_id=? AND series_id='s_mem'`, col.ID,
			).Scan(&hiddenSeriesRows); err != nil {
				t.Fatal(err)
			}
			if hiddenSeriesRows != 0 {
				t.Fatalf("CreateCollection wrote %d hidden union member series rows, want 0", hiddenSeriesRows)
			}

			// PATCH/Update passing hidden union member series ID must also silently reject it.
			probeSeries := []string{"s_vis", "s_mem"}
			updatedCol, err := store.UpdateCollection(uCtx, col.ID, nil, nil, &probeSeries)
			if err != nil {
				t.Fatal(err)
			}
			if updatedCol.Filtered || !slices.Equal(updatedCol.SeriesIDs, []string{"s_vis"}) {
				t.Fatalf("UpdateCollection = %+v, want Filtered=false SeriesIDs=[s_vis]", updatedCol)
			}
			if err := store.DB().QueryRowContext(ctx,
				`SELECT count(*) FROM collection_series WHERE collection_id=? AND series_id='s_mem'`, col.ID,
			).Scan(&hiddenSeriesRows); err != nil {
				t.Fatal(err)
			}
			if hiddenSeriesRows != 0 {
				t.Fatalf("UpdateCollection wrote %d hidden union member series rows, want 0", hiddenSeriesRows)
			}

			// Create ReadList with hidden union member book ID must silently drop it without writing or leaking filtered=true.
			rl, err := store.CreateReadList(uCtx, "RL-"+tc.name, "", true, []string{"b_vis", "b_mem"})
			if err != nil {
				t.Fatal(err)
			}
			if rl.Filtered || !slices.Equal(rl.BookIDs, []string{"b_vis"}) {
				t.Fatalf("CreateReadList = %+v, want Filtered=false BookIDs=[b_vis]", rl)
			}
			var hiddenBookRows int
			if err := store.DB().QueryRowContext(ctx,
				`SELECT count(*) FROM readlist_books WHERE readlist_id=? AND book_id='b_mem'`, rl.ID,
			).Scan(&hiddenBookRows); err != nil {
				t.Fatal(err)
			}
			if hiddenBookRows != 0 {
				t.Fatalf("CreateReadList wrote %d hidden union member book rows, want 0", hiddenBookRows)
			}

			// PATCH/Update passing hidden union member book ID must also silently reject it.
			probeBooks := []string{"b_vis", "b_mem"}
			updatedRL, err := store.UpdateReadList(uCtx, rl.ID, nil, nil, nil, &probeBooks)
			if err != nil {
				t.Fatal(err)
			}
			if updatedRL.Filtered || !slices.Equal(updatedRL.BookIDs, []string{"b_vis"}) {
				t.Fatalf("UpdateReadList = %+v, want Filtered=false BookIDs=[b_vis]", updatedRL)
			}
			if err := store.DB().QueryRowContext(ctx,
				`SELECT count(*) FROM readlist_books WHERE readlist_id=? AND book_id='b_mem'`, rl.ID,
			).Scan(&hiddenBookRows); err != nil {
				t.Fatal(err)
			}
			if hiddenBookRows != 0 {
				t.Fatalf("UpdateReadList wrote %d hidden union member book rows, want 0", hiddenBookRows)
			}
		})
	}
}

func TestUnionWritebackCollectionReadListUserLibraryIsolationAndDeterministicOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "wb-col-rl-perm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	for _, id := range []string{"lib_other", "lib_top", "lib_low"} {
		if err := store.UpsertLibrary(ctx, Library{
			ID: id, Name: id, ProviderType: ProviderLocal, RootCID: "local:/" + id, RootPath: "/" + id, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	wbInsertPhysicalSeriesAndBook(t, store, "lib_other", "s_pre", "Other/Pre", "b_pre", "Pre.cbz", 100)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_other", "s_post", "Other/Post", "b_post", "Post.cbz", 100)
	// Deliberately give top-priority layer a lexicographically LARGER ID than lower layer to verify layer priority ordering.
	wbInsertPhysicalSeriesAndBook(t, store, "lib_top", "s_z_top", "Top/Shared", "b_z_top", "Vol 01.cbz", 2048)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_low", "s_a_low", "Low/Shared", "b_a_low", "Vol 01.cbz", 1024)

	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionPerm", true, []string{"lib_top", "lib_low"})
	if err != nil {
		t.Fatal(err)
	}
	uSeriesList, _, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 10})
	if err != nil || len(uSeriesList) != 1 {
		t.Fatalf("union series: len=%d err=%v", len(uSeriesList), err)
	}
	uBooks, _, err := store.BooksPage(ctx, BookQuery{SeriesID: uSeriesList[0].ID, Unpaged: true})
	if err != nil || len(uBooks) != 1 {
		t.Fatalf("union books: len=%d err=%v", len(uBooks), err)
	}
	uSeries, uBook := uSeriesList[0], uBooks[0]

	userPartial, err := store.CreateUser(ctx, CreateUserInput{
		Username:          "restricted_top_only",
		Password:          "TestPassword!2026",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{"lib_other", unionLib.ID, "lib_top"},
	})
	if err != nil {
		t.Fatal(err)
	}
	userUnionOnly, err := store.CreateUser(ctx, CreateUserInput{
		Username:          "restricted_union_only",
		Password:          "TestPassword!2026",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{"lib_other", unionLib.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	userRevoked, err := store.CreateUser(ctx, CreateUserInput{
		Username:          "restricted_revoked",
		Password:          "TestPassword!2026",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{"lib_other", unionLib.ID},
	})
	if err != nil {
		t.Fatal(err)
	}

	adminCtx := WithUserScope(ctx, UserScope{UserID: PrimaryAdminUserID, IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
	partialCtx := WithUserScope(ctx, userPartial.Scope())
	unionOnlyCtx := WithUserScope(ctx, userUnionOnly.Scope())
	revokedCtx := WithUserScope(ctx, userRevoked.Scope())

	adminCol, err := store.CreateCollection(adminCtx, "AdminCol", true, []string{"s_pre", uSeries.ID, "s_post"})
	if err != nil {
		t.Fatal(err)
	}
	adminRL, err := store.CreateReadList(adminCtx, "AdminRL", "", true, []string{"b_pre", uBook.ID, "b_post"})
	if err != nil {
		t.Fatal(err)
	}
	partialCol, err := store.CreateCollection(partialCtx, "PartialCol", true, []string{"s_pre", uSeries.ID, "s_post"})
	if err != nil {
		t.Fatal(err)
	}
	partialRL, err := store.CreateReadList(partialCtx, "PartialRL", "", true, []string{"b_pre", uBook.ID, "b_post"})
	if err != nil {
		t.Fatal(err)
	}
	unionOnlyCol, err := store.CreateCollection(unionOnlyCtx, "UnionOnlyCol", true, []string{"s_pre", uSeries.ID, "s_post"})
	if err != nil {
		t.Fatal(err)
	}
	unionOnlyRL, err := store.CreateReadList(unionOnlyCtx, "UnionOnlyRL", "", true, []string{"b_pre", uBook.ID, "b_post"})
	if err != nil {
		t.Fatal(err)
	}
	revokedCol, err := store.CreateCollection(revokedCtx, "RevokedCol", true, []string{"s_pre", uSeries.ID, "s_post"})
	if err != nil {
		t.Fatal(err)
	}
	revokedRL, err := store.CreateReadList(revokedCtx, "RevokedRL", "", true, []string{"b_pre", uBook.ID, "b_post"})
	if err != nil {
		t.Fatal(err)
	}

	// Revoke userRevoked's access to unionLib BEFORE dissolution (neither physical nor union access).
	if _, err := store.DB().ExecContext(ctx, `DELETE FROM user_library_access WHERE user_id=? AND library_id=?`, userRevoked.ID, unionLib.ID); err != nil {
		t.Fatal(err)
	}

	// Dissolve union library -> writeback must enforce per-owner library permissions & compact 0..N-1 positions.
	if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}

	queryColPositions := func(colID string) ([]string, []int) {
		t.Helper()
		rows, err := store.DB().QueryContext(ctx,
			`SELECT series_id, position FROM collection_series WHERE collection_id=? ORDER BY position ASC, series_id ASC`, colID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var ids []string
		var pos []int
		for rows.Next() {
			var id string
			var p int
			if err := rows.Scan(&id, &p); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
			pos = append(pos, p)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return ids, pos
	}
	queryRLPositions := func(rlID string) ([]string, []int) {
		t.Helper()
		rows, err := store.DB().QueryContext(ctx,
			`SELECT book_id, position FROM readlist_books WHERE readlist_id=? ORDER BY position ASC, book_id ASC`, rlID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var ids []string
		var pos []int
		for rows.Next() {
			var id string
			var p int
			if err := rows.Scan(&id, &p); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
			pos = append(pos, p)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return ids, pos
	}

	// 1. Admin gets both physical copies in union layer priority order (lib_top before lib_low), positions 0..3.
	gotAdminCol, err := store.CollectionByID(adminCtx, adminCol.ID)
	if err != nil || gotAdminCol.Filtered || !slices.Equal(gotAdminCol.SeriesIDs, []string{"s_pre", "s_z_top", "s_a_low", "s_post"}) {
		t.Fatalf("admin collection = %+v err=%v", gotAdminCol, err)
	}
	if ids, pos := queryColPositions(adminCol.ID); !slices.Equal(ids, []string{"s_pre", "s_z_top", "s_a_low", "s_post"}) || !slices.Equal(pos, []int{0, 1, 2, 3}) {
		t.Fatalf("admin collection raw rows ids=%v pos=%v", ids, pos)
	}
	gotAdminRL, err := store.ReadListByID(adminCtx, adminRL.ID)
	if err != nil || gotAdminRL.Filtered || !slices.Equal(gotAdminRL.BookIDs, []string{"b_pre", "b_z_top", "b_a_low", "b_post"}) {
		t.Fatalf("admin readlist = %+v err=%v", gotAdminRL, err)
	}
	if ids, pos := queryRLPositions(adminRL.ID); !slices.Equal(ids, []string{"b_pre", "b_z_top", "b_a_low", "b_post"}) || !slices.Equal(pos, []int{0, 1, 2, 3}) {
		t.Fatalf("admin readlist raw rows ids=%v pos=%v", ids, pos)
	}

	// 2. Partial user gets ONLY authorized lib_top copy (no unauthorized lib_low row, Filtered=false), positions 0..2.
	gotPartialCol, err := store.CollectionByID(partialCtx, partialCol.ID)
	if err != nil || gotPartialCol.Filtered || !slices.Equal(gotPartialCol.SeriesIDs, []string{"s_pre", "s_z_top", "s_post"}) {
		t.Fatalf("partial collection = %+v err=%v", gotPartialCol, err)
	}
	if ids, pos := queryColPositions(partialCol.ID); !slices.Equal(ids, []string{"s_pre", "s_z_top", "s_post"}) || !slices.Equal(pos, []int{0, 1, 2}) {
		t.Fatalf("partial collection raw rows ids=%v pos=%v", ids, pos)
	}
	gotPartialRL, err := store.ReadListByID(partialCtx, partialRL.ID)
	if err != nil || gotPartialRL.Filtered || !slices.Equal(gotPartialRL.BookIDs, []string{"b_pre", "b_z_top", "b_post"}) {
		t.Fatalf("partial readlist = %+v err=%v", gotPartialRL, err)
	}
	if ids, pos := queryRLPositions(partialRL.ID); !slices.Equal(ids, []string{"b_pre", "b_z_top", "b_post"}) || !slices.Equal(pos, []int{0, 1, 2}) {
		t.Fatalf("partial readlist raw rows ids=%v pos=%v", ids, pos)
	}

	// 3. Union-only user (P1-2 lossless contract): had access to unionLib but no direct
	//    grants on hidden physical member libraries. Dissolution MUST write back to physical
	//    sources losslessly; read paths hide them until admin grants physical library access.
	gotUnionOnlyCol, err := store.CollectionByID(unionOnlyCtx, unionOnlyCol.ID)
	if err != nil || !gotUnionOnlyCol.Filtered || !slices.Equal(gotUnionOnlyCol.SeriesIDs, []string{"s_pre", "s_post"}) {
		t.Fatalf("union-only collection before physical grant = %+v err=%v", gotUnionOnlyCol, err)
	}
	if ids, pos := queryColPositions(unionOnlyCol.ID); !slices.Equal(ids, []string{"s_pre", "s_z_top", "s_a_low", "s_post"}) || !slices.Equal(pos, []int{0, 1, 2, 3}) {
		t.Fatalf("union-only collection raw rows lost on dissolve: ids=%v pos=%v", ids, pos)
	}
	gotUnionOnlyRL, err := store.ReadListByID(unionOnlyCtx, unionOnlyRL.ID)
	if err != nil || !gotUnionOnlyRL.Filtered || !slices.Equal(gotUnionOnlyRL.BookIDs, []string{"b_pre", "b_post"}) {
		t.Fatalf("union-only readlist before physical grant = %+v err=%v", gotUnionOnlyRL, err)
	}
	if ids, pos := queryRLPositions(unionOnlyRL.ID); !slices.Equal(ids, []string{"b_pre", "b_z_top", "b_a_low", "b_post"}) || !slices.Equal(pos, []int{0, 1, 2, 3}) {
		t.Fatalf("union-only readlist raw rows lost on dissolve: ids=%v pos=%v", ids, pos)
	}
	// Once admin grants lib_top to userUnionOnly, the written-back series & book immediately reappear!
	unionOnlyGrantedCtx := WithUserScope(ctx, UserScope{
		UserID:            userUnionOnly.ID,
		AllowedLibraryIDs: []string{"lib_other", "lib_top"},
	})
	restoredUnionOnlyCol, err := store.CollectionByID(unionOnlyGrantedCtx, unionOnlyCol.ID)
	if err != nil || !slices.Equal(restoredUnionOnlyCol.SeriesIDs, []string{"s_pre", "s_z_top", "s_post"}) {
		t.Fatalf("union-only collection after granting lib_top = %+v err=%v", restoredUnionOnlyCol, err)
	}
	restoredUnionOnlyRL, err := store.ReadListByID(unionOnlyGrantedCtx, unionOnlyRL.ID)
	if err != nil || !slices.Equal(restoredUnionOnlyRL.BookIDs, []string{"b_pre", "b_z_top", "b_post"}) {
		t.Fatalf("union-only readlist after granting lib_top = %+v err=%v", restoredUnionOnlyRL, err)
	}

	// 3b. User with NEITHER physical source permission NOR union library permission skips writeback.
	revokedReadCtx := WithUserScope(ctx, UserScope{
		UserID:            userRevoked.ID,
		AllowedLibraryIDs: []string{"lib_other"},
	})
	gotRevokedCol, err := store.CollectionByID(revokedReadCtx, revokedCol.ID)
	if err != nil || gotRevokedCol.Filtered || !slices.Equal(gotRevokedCol.SeriesIDs, []string{"s_pre", "s_post"}) {
		t.Fatalf("revoked collection = %+v err=%v", gotRevokedCol, err)
	}
	if ids, pos := queryColPositions(revokedCol.ID); !slices.Equal(ids, []string{"s_pre", "s_post"}) || len(pos) != 2 || pos[0] >= pos[1] {
		t.Fatalf("revoked collection raw rows ids=%v pos=%v", ids, pos)
	}
	gotRevokedRL, err := store.ReadListByID(revokedReadCtx, revokedRL.ID)
	if err != nil || gotRevokedRL.Filtered || !slices.Equal(gotRevokedRL.BookIDs, []string{"b_pre", "b_post"}) {
		t.Fatalf("revoked readlist = %+v err=%v", gotRevokedRL, err)
	}
	if ids, pos := queryRLPositions(revokedRL.ID); !slices.Equal(ids, []string{"b_pre", "b_post"}) || len(pos) != 2 || pos[0] >= pos[1] {
		t.Fatalf("revoked readlist raw rows ids=%v pos=%v", ids, pos)
	}

	// 4. Verify collections.go deterministic secondary tie-break (series_id ASC / book_id ASC) when positions tie.
	if _, err := store.DB().ExecContext(ctx, `UPDATE collection_series SET position=5 WHERE collection_id=? AND series_id IN ('s_z_top','s_a_low')`, adminCol.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE readlist_books SET position=5 WHERE readlist_id=? AND book_id IN ('b_z_top','b_a_low')`, adminRL.ID); err != nil {
		t.Fatal(err)
	}
	tieCol, err := store.CollectionByID(adminCtx, adminCol.ID)
	if err != nil {
		t.Fatal(err)
	}
	idxA := slices.Index(tieCol.SeriesIDs, "s_a_low")
	idxZ := slices.Index(tieCol.SeriesIDs, "s_z_top")
	if idxA < 0 || idxZ < 0 || idxA > idxZ {
		t.Fatalf("expected deterministic tie-break s_a_low before s_z_top, got %v", tieCol.SeriesIDs)
	}
	tieRL, err := store.ReadListByID(adminCtx, adminRL.ID)
	if err != nil {
		t.Fatal(err)
	}
	idxBA := slices.Index(tieRL.BookIDs, "b_a_low")
	idxBZ := slices.Index(tieRL.BookIDs, "b_z_top")
	if idxBA < 0 || idxBZ < 0 || idxBA > idxBZ {
		t.Fatalf("expected deterministic tie-break b_a_low before b_z_top, got %v", tieRL.BookIDs)
	}

	// 5. Departing layer writeback (UpdateUnionLibrary removes lib_top while union survives on lib_low):
	//    admin gets s_z_top/b_z_top right after surviving union item with compact 0..3 positions,
	//    while restricted user without lib_top access stays Filtered=false with 0..2 positions.
	unionLib2, _, err := store.CreateUnionLibrary(ctx, "UnionDepart", true, []string{"lib_top", "lib_low"})
	if err != nil {
		t.Fatal(err)
	}
	uSeries2List, _, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: []string{unionLib2.ID}, Size: 10})
	if err != nil || len(uSeries2List) != 1 {
		t.Fatalf("union2 series: len=%d err=%v", len(uSeries2List), err)
	}
	uBooks2, _, err := store.BooksPage(ctx, BookQuery{SeriesID: uSeries2List[0].ID, Unpaged: true})
	if err != nil || len(uBooks2) != 1 {
		t.Fatalf("union2 books: len=%d err=%v", len(uBooks2), err)
	}
	uSeries2, uBook2 := uSeries2List[0], uBooks2[0]

	userNoTop, err := store.CreateUser(ctx, CreateUserInput{
		Username:          "restricted_no_top",
		Password:          "TestPassword!2026",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{"lib_other", unionLib2.ID, "lib_low"},
	})
	if err != nil {
		t.Fatal(err)
	}
	noTopCtx := WithUserScope(ctx, userNoTop.Scope())

	depAdminCol, err := store.CreateCollection(adminCtx, "DepAdminCol", true, []string{"s_pre", uSeries2.ID, "s_post"})
	if err != nil {
		t.Fatal(err)
	}
	depAdminRL, err := store.CreateReadList(adminCtx, "DepAdminRL", "", true, []string{"b_pre", uBook2.ID, "b_post"})
	if err != nil {
		t.Fatal(err)
	}
	depNoTopCol, err := store.CreateCollection(noTopCtx, "DepNoTopCol", true, []string{"s_pre", uSeries2.ID, "s_post"})
	if err != nil {
		t.Fatal(err)
	}
	depNoTopRL, err := store.CreateReadList(noTopCtx, "DepNoTopRL", "", true, []string{"b_pre", uBook2.ID, "b_post"})
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := store.UpdateUnionLibrary(ctx, unionLib2.ID, nil, nil, []string{"lib_low"}); err != nil {
		t.Fatal(err)
	}

	gotDepAdminCol, err := store.CollectionByID(adminCtx, depAdminCol.ID)
	if err != nil || gotDepAdminCol.Filtered || !slices.Equal(gotDepAdminCol.SeriesIDs, []string{"s_pre", uSeries2.ID, "s_z_top", "s_post"}) {
		t.Fatalf("departing admin collection = %+v err=%v", gotDepAdminCol, err)
	}
	if ids, pos := queryColPositions(depAdminCol.ID); !slices.Equal(ids, []string{"s_pre", uSeries2.ID, "s_z_top", "s_post"}) || !slices.Equal(pos, []int{0, 1, 2, 3}) {
		t.Fatalf("departing admin collection raw rows ids=%v pos=%v", ids, pos)
	}
	gotDepAdminRL, err := store.ReadListByID(adminCtx, depAdminRL.ID)
	if err != nil || gotDepAdminRL.Filtered || !slices.Equal(gotDepAdminRL.BookIDs, []string{"b_pre", uBook2.ID, "b_z_top", "b_post"}) {
		t.Fatalf("departing admin readlist = %+v err=%v", gotDepAdminRL, err)
	}
	if ids, pos := queryRLPositions(depAdminRL.ID); !slices.Equal(ids, []string{"b_pre", uBook2.ID, "b_z_top", "b_post"}) || !slices.Equal(pos, []int{0, 1, 2, 3}) {
		t.Fatalf("departing admin readlist raw rows ids=%v pos=%v", ids, pos)
	}

	gotDepNoTopCol, err := store.CollectionByID(noTopCtx, depNoTopCol.ID)
	if err != nil || gotDepNoTopCol.Filtered || !slices.Equal(gotDepNoTopCol.SeriesIDs, []string{"s_pre", uSeries2.ID, "s_post"}) {
		t.Fatalf("departing no-top collection = %+v err=%v", gotDepNoTopCol, err)
	}
	if ids, pos := queryColPositions(depNoTopCol.ID); !slices.Equal(ids, []string{"s_pre", uSeries2.ID, "s_post"}) || !slices.Equal(pos, []int{0, 1, 2}) {
		t.Fatalf("departing no-top collection raw rows ids=%v pos=%v", ids, pos)
	}
	gotDepNoTopRL, err := store.ReadListByID(noTopCtx, depNoTopRL.ID)
	if err != nil || gotDepNoTopRL.Filtered || !slices.Equal(gotDepNoTopRL.BookIDs, []string{"b_pre", uBook2.ID, "b_post"}) {
		t.Fatalf("departing no-top readlist = %+v err=%v", gotDepNoTopRL, err)
	}
	if ids, pos := queryRLPositions(depNoTopRL.ID); !slices.Equal(ids, []string{"b_pre", uBook2.ID, "b_post"}) || !slices.Equal(pos, []int{0, 1, 2}) {
		t.Fatalf("departing no-top readlist raw rows ids=%v pos=%v", ids, pos)
	}
}

func TestUnionWritebackStaggeredSplitPreservesUnionOnlyUserCollectionsAndReadLists(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "wb-staggered-union-only.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	for _, id := range []string{"lib_other", "lib_top", "lib_low"} {
		if err := store.UpsertLibrary(ctx, Library{
			ID: id, Name: id, ProviderType: ProviderLocal, RootCID: "local:/" + id, RootPath: "/" + id, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	wbInsertPhysicalSeriesAndBook(t, store, "lib_other", "s_other", "Other/Keep", "b_other", "Keep.cbz", 100)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_top", "s_top", "Top/Shared", "b_top", "Vol 01.cbz", 2048)
	wbInsertPhysicalSeriesAndBook(t, store, "lib_low", "s_low", "Low/Shared", "b_low", "Vol 01.cbz", 1024)

	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionStaggeredSplit", true, []string{"lib_top", "lib_low"})
	if err != nil {
		t.Fatal(err)
	}
	uSeriesList, _, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 10})
	if err != nil || len(uSeriesList) != 1 {
		t.Fatalf("union series: len=%d err=%v", len(uSeriesList), err)
	}
	uBooks, _, err := store.BooksPage(ctx, BookQuery{SeriesID: uSeriesList[0].ID, Unpaged: true})
	if err != nil || len(uBooks) != 1 {
		t.Fatalf("union books: len=%d err=%v", len(uBooks), err)
	}
	uSeries, uBook := uSeriesList[0], uBooks[0]

	// Restricted user has access ONLY to lib_other and unionLib (zero direct access to lib_top or lib_low).
	userUnionOnly, err := store.CreateUser(ctx, CreateUserInput{
		Username:          "staggered_union_only",
		Password:          "TestPassword!2026",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{"lib_other", unionLib.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	unionOnlyCtx := WithUserScope(ctx, userUnionOnly.Scope())

	col, err := store.CreateCollection(unionOnlyCtx, "UnionOnlySplitCol", true, []string{"s_other", uSeries.ID})
	if err != nil {
		t.Fatal(err)
	}
	rl, err := store.CreateReadList(unionOnlyCtx, "UnionOnlySplitRL", "", true, []string{"b_other", uBook.ID})
	if err != nil {
		t.Fatal(err)
	}

	// Step 1: Remove upper physical layer lib_top while union survives on lib_low.
	if _, _, err := store.UpdateUnionLibrary(ctx, unionLib.ID, nil, nil, []string{"lib_low"}); err != nil {
		t.Fatalf("UpdateUnionLibrary remove lib_top: %v", err)
	}

	// Before granting lib_top, userUnionOnly MUST NOT see s_top or b_top anywhere!
	midCol, err := store.CollectionByID(unionOnlyCtx, col.ID)
	if err != nil || !midCol.Filtered || !slices.Equal(midCol.SeriesIDs, []string{"s_other", uSeries.ID}) {
		t.Fatalf("mid-split collection leaked unauthorized lib_top: %+v err=%v", midCol, err)
	}
	midRL, err := store.ReadListByID(unionOnlyCtx, rl.ID)
	if err != nil || !midRL.Filtered || !slices.Equal(midRL.BookIDs, []string{"b_other", uBook.ID}) {
		t.Fatalf("mid-split readlist leaked unauthorized lib_top: %+v err=%v", midRL, err)
	}
	if _, err := store.SeriesByID(unionOnlyCtx, "s_top"); err == nil {
		t.Fatal("userUnionOnly must NOT access s_top before grant")
	}
	if _, err := store.BookByID(unionOnlyCtx, "b_top"); err == nil {
		t.Fatal("userUnionOnly must NOT access b_top before grant")
	}

	// Step 2: Dissolve union library completely.
	if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
		t.Fatalf("DeleteLibrary: %v", err)
	}
	preGrantCtx := WithUserScope(ctx, UserScope{
		UserID:            userUnionOnly.ID,
		AllowedLibraryIDs: []string{"lib_other"},
	})
	preCol, err := store.CollectionByID(preGrantCtx, col.ID)
	if err != nil || !preCol.Filtered || !slices.Equal(preCol.SeriesIDs, []string{"s_other"}) {
		t.Fatalf("post-dissolve pre-grant collection = %+v err=%v", preCol, err)
	}
	preRL, err := store.ReadListByID(preGrantCtx, rl.ID)
	if err != nil || !preRL.Filtered || !slices.Equal(preRL.BookIDs, []string{"b_other"}) {
		t.Fatalf("post-dissolve pre-grant readlist = %+v err=%v", preRL, err)
	}

	// Step 3: Admin later grants ONLY lib_top to userUnionOnly -> original s_top & b_top mappings must survive!
	topGrantedCtx := WithUserScope(ctx, UserScope{
		UserID:            userUnionOnly.ID,
		AllowedLibraryIDs: []string{"lib_other", "lib_top"},
	})
	gotCol, err := store.CollectionByID(topGrantedCtx, col.ID)
	if err != nil || !slices.Equal(gotCol.SeriesIDs, []string{"s_other", "s_top"}) {
		t.Fatalf("after granting lib_top, collection = %+v err=%v, want [s_other s_top]", gotCol, err)
	}
	gotRL, err := store.ReadListByID(topGrantedCtx, rl.ID)
	if err != nil || !slices.Equal(gotRL.BookIDs, []string{"b_other", "b_top"}) {
		t.Fatalf("after granting lib_top, readlist = %+v err=%v, want [b_other b_top]", gotRL, err)
	}
}

func TestUnionWritebackKoboDismissedOwnerLibraryPermissionThreeBranches(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "wb-kobo-dismissed-perms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if _, err := store.ClaimAdmin(ctx, "owner", "AdminPass123!"); err != nil {
		t.Fatal(err)
	}
	for _, lib := range []Library{
		{ID: "kd_phys_a", Name: "PhysA", ProviderType: ProviderLocal, RootCID: "local:/a", RootPath: "/a", Enabled: true},
		{ID: "kd_phys_b", Name: "PhysB", ProviderType: ProviderLocal, RootCID: "local:/b", RootPath: "/b", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	wbInsertPhysicalSeriesAndBook(t, store, "kd_phys_a", "kd_sa", "RootA/Shared", "kd_ba", "Vol 01.cbz", 128)
	wbInsertPhysicalSeriesAndBook(t, store, "kd_phys_b", "kd_sb", "RootB/Shared", "kd_bb", "Vol 01.cbz", 128)

	unionLib, _, err := store.CreateUnionLibrary(ctx, "KoboDismissUnion", true, []string{"kd_phys_a", "kd_phys_b"})
	if err != nil {
		t.Fatal(err)
	}
	var uBookID string
	if err := store.DB().QueryRowContext(ctx, `SELECT union_book_id FROM union_book_sources WHERE source_book_id='kd_ba'`).Scan(&uBookID); err != nil {
		t.Fatal(err)
	}

	// Create 3 non-admin users representing the 3 permission branches of §4.4:
	//  - partialUser: direct access to kd_phys_a ONLY (not kd_phys_b) + unionLib
	//  - unionOnlyUser: access to unionLib ONLY (neither kd_phys_a nor kd_phys_b)
	//  - noAccessUser: empty library allowlist (neither unionLib nor physical libs)
	partialUser, err := store.CreateUser(ctx, CreateUserInput{
		Username: "kd_partial", Password: "UserPass123!", AllLibraries: false,
		AllowedLibraryIDs: []string{"kd_phys_a", unionLib.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	unionOnlyUser, err := store.CreateUser(ctx, CreateUserInput{
		Username: "kd_union_only", Password: "UserPass123!", AllLibraries: false,
		AllowedLibraryIDs: []string{unionLib.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	noAccessUser, err := store.CreateUser(ctx, CreateUserInput{
		Username: "kd_no_access", Password: "UserPass123!", AllLibraries: false,
		AllowedLibraryIDs: []string{},
	})
	if err != nil {
		t.Fatal(err)
	}

	mkDevice := func(u User, token string) KoboDevice {
		t.Helper()
		dev, err := store.CreateKoboDevice(WithUserScope(ctx, u.Scope()), u.Username+"-kobo", token, token[:4])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx,
			`INSERT INTO kobo_device_dismissed_items(device_id,item_type,item_id,dismissed_at) VALUES(?,'comic',?,5000)`,
			dev.ID, uBookID,
		); err != nil {
			t.Fatal(err)
		}
		return dev
	}
	devPartial := mkDevice(partialUser, "tok_partial_1111")
	devUnionOnly := mkDevice(unionOnlyUser, "tok_uniononly_2222")
	devNoAccess := mkDevice(noAccessUser, "tok_noaccess_3333")

	dismissedFor := func(deviceID string) []string {
		t.Helper()
		rows, err := store.DB().QueryContext(ctx, `SELECT item_id FROM kobo_device_dismissed_items WHERE device_id=? AND item_type='comic' ORDER BY item_id ASC`, deviceID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			out = append(out, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// Step 1: Staggered removal of unauthorized layer kd_phys_b (keeping kd_phys_a in union).
	if _, _, err := store.UpdateUnionLibrary(ctx, unionLib.ID, nil, nil, []string{"kd_phys_a"}); err != nil {
		t.Fatal(err)
	}
	// partialUser has direct access to retained kd_phys_a -> must NOT write dismissed item into unauthorized departing kd_phys_b!
	if got := dismissedFor(devPartial.ID); !slices.Equal(got, []string{uBookID}) {
		t.Fatalf("partialUser after removing unauthorized kd_phys_b = %v, want [%s]", got, uBookID)
	}
	// unionOnlyUser has no direct access to either physical layer -> lossless writeback to departing kd_phys_b while retaining union row!
	wantUnionOnlyStep1 := []string{"kd_bb", uBookID}
	slices.Sort(wantUnionOnlyStep1)
	if got := dismissedFor(devUnionOnly.ID); !slices.Equal(got, wantUnionOnlyStep1) {
		t.Fatalf("unionOnlyUser after removing kd_phys_b = %v, want %v", got, wantUnionOnlyStep1)
	}
	// noAccessUser has neither permission -> must NOT write dismissed item to kd_phys_b!
	if got := dismissedFor(devNoAccess.ID); !slices.Equal(got, []string{uBookID}) {
		t.Fatalf("noAccessUser after removing kd_phys_b = %v, want [%s]", got, uBookID)
	}

	// Step 2: Dissolve union library completely (DeleteLibrary).
	if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	// partialUser: writes back ONLY to authorized kd_phys_a (kd_ba), never kd_bb!
	if got := dismissedFor(devPartial.ID); !slices.Equal(got, []string{"kd_ba"}) {
		t.Fatalf("partialUser after union dissolve = %v, want [kd_ba]", got)
	}
	// unionOnlyUser: lossless writeback to kd_ba as well (already had kd_bb from step 1)!
	if got := dismissedFor(devUnionOnly.ID); !slices.Equal(got, []string{"kd_ba", "kd_bb"}) {
		t.Fatalf("unionOnlyUser after union dissolve = %v, want [kd_ba kd_bb]", got)
	}
	// noAccessUser: writes back NOTHING (and stale union row deleted)!
	if got := dismissedFor(devNoAccess.ID); len(got) != 0 {
		t.Fatalf("noAccessUser after union dissolve = %v, want empty", got)
	}
}
