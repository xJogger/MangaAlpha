package database

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"
)

func seedRetainedTestSeries(t *testing.T, store *Store, libID, seriesID, seriesName, bookID, bookName string, size int64) {
	t.Helper()
	now := FormatBatchMillis(time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC))
	r1aExec(t, store, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,'`+strings.ReplaceAll(seriesName, "'", "''")+`',?,0,1,?,?,?)`,
		seriesID, "", libID, "cid-"+seriesID, libID+"/"+seriesName, now, now, "seed")
	r1aExec(t, store, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,?,?,'sha-'+?,1,?,?,?)`,
		bookID, "", seriesID, libID, "fid-"+bookID, "cid-"+seriesID, bookName, size, "pc-"+bookID, bookID, now, now, "seed")
}

func TestRetainedRecordsThreeDeletePathsAndBlankFilterAndCoverProtection(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)

	var cleanedImported []string
	var cleanedBookCustom []string
	store.SetImportedCoverCleanup(func(_ context.Context, refs []string) {
		cleanedImported = append(cleanedImported, refs...)
	})
	store.SetBookCustomCoverCleanup(func(_ context.Context, refs []string) {
		cleanedBookCustom = append(cleanedBookCustom, refs...)
	})

	// Seed users & collections/readlists
	col, err := store.CreateCollection(ctx, "Favorites", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	rl, err := store.CreateReadList(ctx, "WeekendReads", "", true, nil)
	if err != nil {
		t.Fatal(err)
	}

	// ---- Path 1: CommitLibraryScan removes books & series ----
	if err := store.UpsertLibrary(ctx, Library{ID: "lib-scan", Name: "ScanLib", RootCID: "r-scan", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	// Blank series + blank book -> MUST produce 0 retained records.
	seedRetainedTestSeries(t, store, "lib-scan", "s-blank", "Blank Manga", "b-blank", "Vol01.cbz", 111)
	// Rich series + rich book -> MUST retain both and protect imported cover ref.
	seedRetainedTestSeries(t, store, "lib-scan", "s-rich", "Rich Manga", "b-rich", "Rich Vol01.cbz", 2222)
	scanCoverRef := strings.Repeat("1", 64) + ".jpg"
	r1aExec(t, store, `
INSERT INTO series_metadata(series_id,bgm_subject_id,title,title_lock,summary,summary_lock,match_origin,updated_at)
VALUES('s-rich', 12345, 'Rich Manga Custom', 1, 'Handcrafted summary', 1, 'manual', '2026-04-01T10:00:00Z')`)
	if err := store.UpsertSeriesCoverCandidates(ctx, []SeriesCoverCandidate{{
		SeriesID: "s-rich", SourceID: CoverCandidateSourceManual, CoverKind: CoverKindImportedFile, CoverRef: scanCoverRef,
	}}); err != nil {
		t.Fatal(err)
	}
	r1aExec(t, store, `INSERT INTO collection_series(collection_id, series_id, position) VALUES(?, 's-rich', 1)`, col.ID)
	r1aExec(t, store, `
INSERT INTO book_metadata(book_id, title, title_lock, custom_cover_path, cover_source, match_origin, updated_at)
VALUES('b-rich', 'Custom Vol 1', 1, 'b-rich.jpg', 'custom', 'manual', '2026-04-01T10:00:00Z')`)
	r1aExec(t, store, `INSERT INTO readlist_books(readlist_id, book_id, position) VALUES(?, 'b-rich', 2)`, rl.ID)
	r1aExec(t, store, `
INSERT INTO book_read_progress(user_id, book_id, series_id, completed, page, updated_at) VALUES
('admin', 'b-rich', 's-rich', 0, 15, '2026-04-01T11:00:00Z'),
('u-bob', 'b-rich', 's-rich', 1, 40, '2026-04-01T12:00:00Z')`)

	// Commit a scan that keeps only a brand-new unrelated series, deleting both s-blank and s-rich.
	now := FormatBatchMillis(time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC))
	r1aExec(t, store, `INSERT INTO scan_runs(id,library_id,status,trigger_type,created_at,started_at) VALUES('run-1','lib-scan','running','manual',?,?)`, now, now)
	r1aExec(t, store, `INSERT INTO scan_series_staging(run_id,id,library_id,cid,name,relative_path,one_shot,created_at,updated_at) VALUES('run-1','s-keep','lib-scan','cid-keep','Keep','ScanLib/Keep',0,?,?)`, now, now)
	r1aExec(t, store, `INSERT INTO scan_books_staging(run_id,id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at) VALUES('run-1','b-keep','s-keep','lib-scan','fid-keep','cid-keep','Keep01.cbz',500,'pc-k','',1,?,?)`, now, now)
	if err := store.CommitLibraryScan(ctx, "lib-scan", "run-1"); err != nil {
		t.Fatalf("CommitLibraryScan: %v", err)
	}

	// Blank series/book must NOT be retained; rich series + rich book MUST be retained.
	list, err := store.ListRetainedRecords(ctx, "", 0, 50)
	if err != nil {
		t.Fatalf("ListRetainedRecords after scan: %v", err)
	}
	if list.Total != 2 {
		t.Fatalf("expected exactly 2 retained records (blank skipped), got %d: %+v", list.Total, list.Items)
	}
	// Protected imported cover MUST NOT be passed to cleanup AND IsImportedCoverRefReferenced MUST be true!
	if slices.Contains(cleanedImported, scanCoverRef) {
		t.Fatalf("retained imported cover %q must NOT be cleaned up while retained", scanCoverRef)
	}
	if refd, err := store.IsImportedCoverRefReferenced(ctx, scanCoverRef); err != nil || !refd {
		t.Fatalf("IsImportedCoverRefReferenced(%q) = %v, %v, want true", scanCoverRef, refd, err)
	}
	if refd, err := store.IsBookCustomCoverRefRetained(ctx, "b-rich.jpg"); err != nil || !refd {
		t.Fatalf("IsBookCustomCoverRefRetained(b-rich.jpg) = %v, %v, want true", refd, err)
	}

	// ---- Path 2: CommitScopedRefresh removes directory ----
	if err := store.UpsertLibrary(ctx, Library{ID: "lib-watch", Name: "WatchLib", RootCID: "r-watch", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	t1 := time.Date(2026, 4, 2, 12, 0, 0, 0, time.UTC)
	if _, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{
		LibraryID: "lib-watch",
		Dirs: []ScopedRefreshDir{
			{
				ParentCID: "dir-w1", DirName: "Watched Work", RelativePath: "WatchLib/Watched Work", ModifiedAt: t1,
				Files: []ScopedRefreshFile{
					{FileID: "wf-1", Name: "Ch01.cbz", Size: 3333, FileModifiedAt: t1},
					{FileID: "wf-blank", Name: "Ch02.cbz", Size: 4444, FileModifiedAt: t1},
				},
			},
		},
	}); err != nil {
		t.Fatalf("seed CommitScopedRefresh: %v", err)
	}
	wSeriesID := mustSeriesIDByCID(t, store, "lib-watch", "dir-w1")
	wBookID := mustBookIDByFileID(t, store, "lib-watch", "wf-1")
	watchCoverRef := strings.Repeat("2", 64) + ".png"
	if err := store.UpsertSeriesCoverCandidates(ctx, []SeriesCoverCandidate{{
		SeriesID: wSeriesID, SourceID: CoverCandidateSourceManual, CoverKind: CoverKindImportedFile, CoverRef: watchCoverRef,
	}}); err != nil {
		t.Fatal(err)
	}
	r1aExec(t, store, `INSERT INTO book_read_progress(user_id, book_id, series_id, completed, page, updated_at) VALUES('u-alice', ?, ?, 0, 9, '2026-04-02T13:00:00Z')`, wBookID, wSeriesID)

	// Delete directory via empty Files
	if _, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{
		LibraryID: "lib-watch",
		Dirs:      []ScopedRefreshDir{{ParentCID: "dir-w1", DirName: "Watched Work", RelativePath: "WatchLib/Watched Work", ModifiedAt: t1.Add(time.Hour), Files: nil}},
	}); err != nil {
		t.Fatalf("delete CommitScopedRefresh: %v", err)
	}
	list2, err := store.ListRetainedRecords(ctx, "", 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	// +2 (wSeries with manual cover + wBook with progress; wf-blank skipped!) = 4 total
	if list2.Total != 4 {
		t.Fatalf("expected 4 retained records after scoped refresh delete, got %d", list2.Total)
	}
	if slices.Contains(cleanedImported, watchCoverRef) {
		t.Fatalf("watchCoverRef %q must stay protected while retained", watchCoverRef)
	}

	// ---- Path 3a: DeleteLibrary default (retain_user_records=true) ----
	if err := store.UpsertLibrary(ctx, Library{ID: "lib-del-keep", Name: "DelKeepLib", RootCID: "r-dk", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedRetainedTestSeries(t, store, "lib-del-keep", "s-dk-blank", "DK Blank", "b-dk-blank", "DKBlank.cbz", 100)
	seedRetainedTestSeries(t, store, "lib-del-keep", "s-dk-keep", "DK Precious", "b-dk-keep", "DKPrecious.cbz", 5555)
	dkCoverRef := strings.Repeat("3", 64) + ".webp"
	if err := store.UpsertSeriesCoverCandidates(ctx, []SeriesCoverCandidate{{
		SeriesID: "s-dk-keep", SourceID: CoverCandidateSourceManual, CoverKind: CoverKindImportedFile, CoverRef: dkCoverRef,
	}}); err != nil {
		t.Fatal(err)
	}
	r1aExec(t, store, `INSERT INTO book_read_progress(user_id, book_id, series_id, completed, page, updated_at) VALUES('admin', 'b-dk-keep', 's-dk-keep', 1, 20, '2026-04-02T14:00:00Z')`)

	if err := store.DeleteLibrary(ctx, "lib-del-keep"); err != nil {
		t.Fatalf("DeleteLibrary default: %v", err)
	}
	list3, err := store.ListRetainedRecords(ctx, "", 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	// +2 (s-dk-keep + b-dk-keep; blank skipped) = 6 total
	if list3.Total != 6 {
		t.Fatalf("expected 6 retained records after default DeleteLibrary, got %d", list3.Total)
	}
	if slices.Contains(cleanedImported, dkCoverRef) {
		t.Fatalf("dkCoverRef %q must stay protected while retained", dkCoverRef)
	}

	// ---- Path 3b: DeleteLibraryWithOptions(RetainUserRecords: false) destroys completely ----
	if err := store.UpsertLibrary(ctx, Library{ID: "lib-del-purge", Name: "DelPurgeLib", RootCID: "r-dp", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedRetainedTestSeries(t, store, "lib-del-purge", "s-dp", "DP Purge", "b-dp", "DPPurge.cbz", 6666)
	dpCoverRef := strings.Repeat("4", 64) + ".jpg"
	if err := store.UpsertSeriesCoverCandidates(ctx, []SeriesCoverCandidate{{
		SeriesID: "s-dp", SourceID: CoverCandidateSourceManual, CoverKind: CoverKindImportedFile, CoverRef: dpCoverRef,
	}}); err != nil {
		t.Fatal(err)
	}
	r1aExec(t, store, `INSERT INTO book_read_progress(user_id, book_id, series_id, completed, page, updated_at) VALUES('admin', 'b-dp', 's-dp', 1, 30, '2026-04-02T15:00:00Z')`)

	if err := store.DeleteLibraryWithOptions(ctx, "lib-del-purge", DeleteLibraryOptions{RetainUserRecords: false}); err != nil {
		t.Fatalf("DeleteLibraryWithOptions(false): %v", err)
	}
	list4, err := store.ListRetainedRecords(ctx, "", 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if list4.Total != 6 {
		t.Fatalf("RetainUserRecords=false must add 0 retained records, got total=%d", list4.Total)
	}
	if !slices.Contains(cleanedImported, dpCoverRef) {
		t.Fatalf("RetainUserRecords=false must pass %q to imported cover cleanup, got %v", dpCoverRef, cleanedImported)
	}

	// ---- Path 3c: Virtual union library deletion must NOT duplicate into retained_user_records ----
	if err := store.UpsertLibrary(ctx, Library{ID: "lib-u-m1", Name: "UM1", RootCID: "r-um1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedRetainedTestSeries(t, store, "lib-u-m1", "s-um1", "UnionWork", "b-um1", "Union01.cbz", 7777)
	r1aExec(t, store, `INSERT INTO book_read_progress(user_id, book_id, series_id, completed, page, updated_at) VALUES('admin', 'b-um1', 's-um1', 1, 10, '2026-04-02T16:00:00Z')`)
	unionLib, _, err := store.CreateUnionLibrary(ctx, "MyUnion", true, []string{"lib-u-m1"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}
	if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
		t.Fatalf("DeleteLibrary(union): %v", err)
	}
	list5, err := store.ListRetainedRecords(ctx, "", 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if list5.Total != 6 {
		t.Fatalf("deleting virtual union library must not add retained records, got total=%d", list5.Total)
	}

	// ---- Permanent deletion from vault MUST release cover refs & invoke cleanups ----
	if _, err := store.ClearRetainedRecords(ctx); err != nil {
		t.Fatalf("ClearRetainedRecords: %v", err)
	}
	for _, ref := range []string{scanCoverRef, watchCoverRef, dkCoverRef} {
		if !slices.Contains(cleanedImported, ref) {
			t.Fatalf("expected ClearRetainedRecords to clean freed imported cover %q, got %v", ref, cleanedImported)
		}
		if refd, err := store.IsImportedCoverRefReferenced(ctx, ref); err != nil || refd {
			t.Fatalf("IsImportedCoverRefReferenced(%q) after clear = %v, %v, want false", ref, refd, err)
		}
	}
	if !slices.Contains(cleanedBookCustom, "b-rich.jpg") {
		t.Fatalf("expected ClearRetainedRecords to clean freed book custom cover b-rich.jpg, got %v", cleanedBookCustom)
	}
	if refd, err := store.IsBookCustomCoverRefRetained(ctx, "b-rich.jpg"); err != nil || refd {
		t.Fatalf("IsBookCustomCoverRefRetained(b-rich.jpg) after clear = %v, %v, want false", refd, err)
	}
}

func TestRetainedRecordsRestoreSemanticsAndNonAdminSelfIsolation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)

	col, err := store.CreateCollection(ctx, "KeepCol", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	rl, err := store.CreateReadList(ctx, "KeepRL", "", true, nil)
	if err != nil {
		t.Fatal(err)
	}

	if err := store.UpsertLibrary(ctx, Library{ID: "lib-old", Name: "OldLib", RootCID: "r-old", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedRetainedTestSeries(t, store, "lib-old", "s-old", "Dragon Quest", "b-old", "DQ Vol 01.cbz", 8888)
	coverRef := strings.Repeat("a", 64) + ".jpg"
	r1aExec(t, store, `
INSERT INTO series_metadata(series_id,bgm_subject_id,title,title_lock,summary,summary_lock,match_origin,updated_at)
VALUES('s-old', 99001, 'DQ 人工标题', 1, '人工简介', 1, 'manual', '2026-04-01T10:00:00Z')`)
	if err := store.UpsertSeriesCoverCandidates(ctx, []SeriesCoverCandidate{{
		SeriesID: "s-old", SourceID: CoverCandidateSourceManual, CoverKind: CoverKindImportedFile, CoverRef: coverRef,
	}}); err != nil {
		t.Fatal(err)
	}
	r1aExec(t, store, `INSERT INTO collection_series(collection_id, series_id, position) VALUES(?, 's-old', 3)`, col.ID)
	r1aExec(t, store, `
INSERT INTO book_metadata(book_id, title, title_lock, custom_cover_path, cover_source, match_origin, updated_at)
VALUES('b-old', '第一卷精装', 1, 'dq-custom.jpg', 'custom', 'manual', '2026-04-01T10:00:00Z')`)
	r1aExec(t, store, `INSERT INTO readlist_books(readlist_id, book_id, position) VALUES(?, 'b-old', 4)`, rl.ID)
	r1aExec(t, store, `
INSERT INTO book_read_progress(user_id, book_id, series_id, completed, page, updated_at) VALUES
('admin', 'b-old', 's-old', 0, 12, '2026-04-01T10:00:00Z'),
('u-bob', 'b-old', 's-old', 0, 25, '2026-04-01T11:00:00Z'),
('u-carol', 'b-old', 's-old', 1, 50, '2026-04-01T12:00:00Z')`)

	if err := store.DeleteLibrary(ctx, "lib-old"); err != nil {
		t.Fatal(err)
	}

	// Re-import into a brand-new library under new IDs!
	if err := store.UpsertLibrary(ctx, Library{ID: "lib-new", Name: "NewLib", RootCID: "r-new", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedRetainedTestSeries(t, store, "lib-new", "s-new", "Dragon Quest", "b-new", "DQ Vol 01.cbz", 8888)
	// Seed NEWER progress for admin on b-new so restore MUST NOT overwrite admin's newer progress!
	r1aExec(t, store, `
INSERT INTO book_read_progress(user_id, book_id, series_id, completed, page, updated_at)
VALUES('admin', 'b-new', 's-new', 0, 99, '2026-04-05T10:00:00Z')`)

	newSeries, err := store.SeriesByID(ctx, "s-new")
	if err != nil {
		t.Fatal(err)
	}
	matches, err := store.MatchRetainedForSeries(ctx, newSeries)
	if err != nil || len(matches) != 2 {
		t.Fatalf("MatchRetainedForSeries = %d matches, err=%v; want 2 (series + book)", len(matches), err)
	}

	// 1. Non-admin Bob restores ONLY his own progress: must NOT touch meta/cover/collections/Carol/admin, and must keep records in vault!
	bobRes, err := store.RestoreRetainedRecordsForUser(ctx, "u-bob", false, matches, nil)
	if err != nil {
		t.Fatalf("Bob self restore: %v", err)
	}
	if bobRes.RestoredCount != 1 {
		t.Fatalf("expected Bob to restore 1 book record, got %+v", bobRes)
	}
	var bobPage int
	if err := store.DB().QueryRowContext(ctx, `SELECT page FROM book_read_progress WHERE user_id='u-bob' AND book_id='b-new'`).Scan(&bobPage); err != nil || bobPage != 25 {
		t.Fatalf("Bob progress after self-restore = %d, err=%v; want 25", bobPage, err)
	}
	// Carol's progress & manual metadata must remain untouched!
	var carolExists int
	_ = store.DB().QueryRowContext(ctx, `SELECT count(*) FROM book_read_progress WHERE user_id='u-carol' AND book_id='b-new'`).Scan(&carolExists)
	if carolExists != 0 {
		t.Fatalf("Bob self-restore must NOT restore Carol's progress")
	}
	if bm, found, _ := store.BookMetadataByID(ctx, "b-new"); found && bm.Title != "" {
		t.Fatalf("Bob self-restore must NOT restore book metadata: %+v", bm)
	}
	// Both retained records must still exist (book record still has Carol + manual meta + readlist)
	listAfterBob, err := store.ListRetainedRecords(ctx, "", 0, 50)
	if err != nil || listAfterBob.Total != 2 {
		t.Fatalf("after Bob self-restore expected 2 retained records remaining, got %d err=%v", listAfterBob.Total, err)
	}

	// 2. Admin batch-restores all matched records: restores series meta+cover+collection, book meta+custom cover+readlist+Carol, preserves admin's NEWER page=99, and consumes both records!
	batchRes, err := store.RestoreMatchedRetainedRecords(ctx)
	if err != nil {
		t.Fatalf("RestoreMatchedRetainedRecords: %v", err)
	}
	if batchRes.RestoredCount != 2 {
		t.Fatalf("expected 2 restored, got %+v", batchRes)
	}
	// Verify series metadata, cover candidate, and collection restored
	sm, err := store.SeriesMetadataByID(ctx, newSeries)
	if err != nil || sm.Title != "DQ 人工标题" || !sm.TitleLock || sm.Summary != "人工简介" || sm.BgmSubjectID == nil || *sm.BgmSubjectID != 99001 {
		t.Fatalf("restored series metadata mismatch: %+v err=%v", sm, err)
	}
	if refd, err := store.IsImportedCoverRefReferenced(ctx, coverRef); err != nil || !refd {
		t.Fatalf("restored series coverRef %q must stay referenced: %v %v", coverRef, refd, err)
	}
	var colLink int
	_ = store.DB().QueryRowContext(ctx, `SELECT count(*) FROM collection_series WHERE collection_id=? AND series_id='s-new'`, col.ID).Scan(&colLink)
	if colLink != 1 {
		t.Fatalf("expected collection_series restored, count=%d", colLink)
	}
	// Verify book metadata, custom cover, readlist, Carol restored, and Admin's NEWER page=99 NOT overwritten!
	bm, found, err := store.BookMetadataByID(ctx, "b-new")
	if err != nil || !found || bm.Title != "第一卷精装" || !bm.TitleLock || bm.CustomCoverPath != "dq-custom.jpg" || bm.CoverSource != "custom" {
		t.Fatalf("restored book metadata mismatch: found=%v %+v err=%v", found, bm, err)
	}
	var rlLink int
	_ = store.DB().QueryRowContext(ctx, `SELECT count(*) FROM readlist_books WHERE readlist_id=? AND book_id='b-new'`, rl.ID).Scan(&rlLink)
	if rlLink != 1 {
		t.Fatalf("expected readlist_books restored, count=%d", rlLink)
	}
	var adminPage int
	if err := store.DB().QueryRowContext(ctx, `SELECT page FROM book_read_progress WHERE user_id='admin' AND book_id='b-new'`).Scan(&adminPage); err != nil || adminPage != 99 {
		t.Fatalf("admin newer progress MUST NOT be overwritten: got page=%d err=%v, want 99", adminPage, err)
	}
	var carolDone int
	if err := store.DB().QueryRowContext(ctx, `SELECT completed FROM book_read_progress WHERE user_id='u-carol' AND book_id='b-new'`).Scan(&carolDone); err != nil || carolDone != 1 {
		t.Fatalf("Carol progress should be restored completed=1, got %d err=%v", carolDone, err)
	}
	// Vault must now be empty (both records consumed)
	finalList, err := store.ListRetainedRecords(ctx, "", 0, 50)
	if err != nil || finalList.Total != 0 {
		t.Fatalf("expected 0 retained records after full restore, got %d err=%v", finalList.Total, err)
	}
}

func TestRetainedRecordsAutoConsumeWhenLastSelfProgressRestored(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)

	if err := store.UpsertLibrary(ctx, Library{ID: "lib-1", Name: "L1", RootCID: "r1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedRetainedTestSeries(t, store, "lib-1", "s1", "SoloProg", "b1", "SoloVol1.cbz", 4096)
	r1aExec(t, store, `INSERT INTO book_read_progress(user_id, book_id, series_id, completed, page, updated_at) VALUES('u-solo', 'b1', 's1', 0, 7, '2026-04-01T09:00:00Z')`)
	if err := store.DeleteLibrary(ctx, "lib-1"); err != nil {
		t.Fatal(err)
	}

	if err := store.UpsertLibrary(ctx, Library{ID: "lib-2", Name: "L2", RootCID: "r2", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedRetainedTestSeries(t, store, "lib-2", "s2", "SoloProg", "b2", "SoloVol1.cbz", 4096)
	b2, err := store.BookByID(ctx, "b2")
	if err != nil {
		t.Fatal(err)
	}
	matches, err := store.MatchRetainedForBook(ctx, b2)
	if err != nil || len(matches) != 1 {
		t.Fatalf("MatchRetainedForBook = %d err=%v, want 1", len(matches), err)
	}
	res, err := store.RestoreRetainedRecordsForUser(ctx, "u-solo", false, matches, nil)
	if err != nil || res.RestoredCount != 1 || !res.Results[0].Consumed {
		t.Fatalf("expected auto-consume on last user progress, got %+v err=%v", res, err)
	}
	list, err := store.ListRetainedRecords(ctx, "", 0, 20)
	if err != nil || list.Total != 0 {
		t.Fatalf("expected 0 remaining retained records, got %d err=%v", list.Total, err)
	}
}

func TestRetainedRecordsQueryPlanUsesPartialIndexes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)

	// Ensure NO sqlite_stat1 exists (worst-case fresh planner gate).
	_, _ = store.DB().ExecContext(ctx, `DROP TABLE IF EXISTS sqlite_stat1`)
	now := nowText()
	r1aExec(t, store, `
INSERT INTO retained_user_records(
  id,record_kind,orig_library_id,orig_library_name,orig_series_id,orig_book_id,
  norm_title,orig_name,orig_file_name,file_size,file_sha1,bgm_subject_id,ext_source_id,ext_entry_id,
  has_progress,has_manual_meta,has_collections,payload_json,deleted_at,updated_at
) VALUES
('ret_1','series','l1','L1','s1','','dragonquest','Dragon Quest','',0,'',12345,'ext1','e1',0,1,0,'{}',?,?),
('ret_2','book','l1','L1','s1','b1','dragonquestvol1','Vol 1','Vol 1.cbz',999,'abc',54321,'ext1','eb1',1,0,0,'{}',?,?)`,
		now, now, now, now)

	checks := []struct {
		name      string
		query     string
		args      []any
		wantIndex string
	}{
		{
			name:      "idx_retained_bgm",
			query:     `SELECT id FROM retained_user_records INDEXED BY idx_retained_bgm WHERE bgm_subject_id=? AND bgm_subject_id > 0 AND record_kind='series'`,
			args:      []any{12345},
			wantIndex: "USING INDEX idx_retained_bgm",
		},
		{
			name:      "idx_retained_ext",
			query:     `SELECT id FROM retained_user_records INDEXED BY idx_retained_ext WHERE ext_source_id=? AND ext_entry_id=? AND ext_entry_id <> '' AND record_kind='book'`,
			args:      []any{"ext1", "eb1"},
			wantIndex: "USING INDEX idx_retained_ext",
		},
		{
			name:      "idx_retained_file",
			query:     `SELECT id FROM retained_user_records INDEXED BY idx_retained_file WHERE orig_file_name=? AND file_size=? AND orig_file_name <> '' AND record_kind='book'`,
			args:      []any{"Vol 1.cbz", 999},
			wantIndex: "USING INDEX idx_retained_file",
		},
		{
			name:      "idx_retained_norm_title",
			query:     `SELECT id FROM retained_user_records INDEXED BY idx_retained_norm_title WHERE norm_title=? AND norm_title <> '' AND record_kind='series'`,
			args:      []any{"dragonquest"},
			wantIndex: "USING INDEX idx_retained_norm_title",
		},
		{
			name:      "idx_retained_deleted_at",
			query:     `SELECT id FROM retained_user_records INDEXED BY idx_retained_deleted_at ORDER BY deleted_at DESC LIMIT 20`,
			args:      nil,
			wantIndex: "USING INDEX idx_retained_deleted_at",
		},
		{
			name:      "idx_retained_orig_series",
			query:     `SELECT id FROM retained_user_records INDEXED BY idx_retained_orig_series WHERE orig_library_id=? AND orig_series_id=? AND record_kind='series' AND orig_series_id <> ''`,
			args:      []any{"l1", "s1"},
			wantIndex: "USING INDEX idx_retained_orig_series",
		},
		{
			name:      "idx_retained_orig_book",
			query:     `SELECT id FROM retained_user_records INDEXED BY idx_retained_orig_book WHERE orig_library_id=? AND orig_book_id=? AND record_kind='book' AND orig_book_id <> ''`,
			args:      []any{"l1", "b1"},
			wantIndex: "USING INDEX idx_retained_orig_book",
		},
		{
			name:      "retained_cover_refs_pk",
			query:     `SELECT 1 FROM retained_cover_refs WHERE cover_kind='imported_file' AND cover_ref=?`,
			args:      []any{"abc"},
			wantIndex: "USING PRIMARY KEY (cover_kind=? AND cover_ref=?)",
		},
	}

	for _, tc := range checks {
		t.Run(tc.name, func(t *testing.T) {
			plan := explainR1A(t, store, tc.query, tc.args...)
			if !strings.Contains(plan, tc.wantIndex) {
				t.Fatalf("%s expected %q in plan, got:\n%s", tc.name, tc.wantIndex, plan)
			}
			if strings.Contains(plan, "SCAN retained_user_records\n") || strings.HasSuffix(strings.TrimSpace(plan), "SCAN retained_user_records") {
				t.Fatalf("%s performed full table SCAN on retained_user_records:\n%s", tc.name, plan)
			}
		})
	}
}

func TestRetainedRecordsDeleteNotFound(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)
	if err := store.DeleteRetainedRecord(ctx, "ret_nonexistent"); err != ErrRetainedRecordNotFound {
		t.Fatalf("DeleteRetainedRecord(missing) = %v, want ErrRetainedRecordNotFound", err)
	}
	if _, err := store.RestoreRetainedRecord(ctx, "ret_nonexistent", ""); err != ErrRetainedRecordNotFound {
		t.Fatalf("RestoreRetainedRecord(missing) = %v, want ErrRetainedRecordNotFound", err)
	}
	if _, err := store.SeriesByID(ctx, "missing"); err != sql.ErrNoRows {
		t.Fatalf("sanity check SeriesByID(missing) = %v", err)
	}
}
