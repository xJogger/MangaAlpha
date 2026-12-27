package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/testsqlplan"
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
			wantIndex: "USING COVERING INDEX idx_retained_deleted_at",
		},
		{
			name:      "idx_retained_deleted_at_paginated",
			query:     `SELECT id, orig_name FROM retained_user_records INDEXED BY idx_retained_deleted_at ORDER BY deleted_at DESC, id DESC LIMIT 20 OFFSET 20`,
			args:      nil,
			wantIndex: "USING INDEX idx_retained_deleted_at",
		},
		{
			name:      "idx_retained_deleted_at_cursor",
			query:     `SELECT id, orig_name FROM retained_user_records INDEXED BY idx_retained_deleted_at WHERE deleted_at <= ? AND (deleted_at < ? OR id < ?) AND record_kind='book' ORDER BY deleted_at DESC, id DESC LIMIT 100`,
			args:      []any{now, now, "ret_2"},
			wantIndex: "USING INDEX idx_retained_deleted_at",
		},
		{
			name:      "idx_retained_book_ext",
			query:     `SELECT id FROM retained_user_records INDEXED BY idx_retained_book_ext WHERE ext_source_id=? AND series_ext_entry_id=? AND ext_entry_id=? AND record_kind='book' AND series_ext_entry_id <> '' AND ext_entry_id <> ''`,
			args:      []any{"ext1", "s1", "eb1"},
			wantIndex: "USING INDEX idx_retained_book_ext",
		},
		{
			name:      "idx_book_metadata_custom_cover_path",
			query:     `SELECT 1 FROM book_metadata INDEXED BY idx_book_metadata_custom_cover_path WHERE custom_cover_path <> '' AND custom_cover_path IN (?, ?)`,
			args:      []any{"cover.jpg", "book-covers/cover.jpg"},
			wantIndex: "USING COVERING INDEX idx_book_metadata_custom_cover_path",
		},
		{
			name:      "retained_progress_users_pk",
			query:     `SELECT 1 FROM retained_progress_users WHERE user_id=? LIMIT 1`,
			args:      []any{"u-1"},
			wantIndex: "USING PRIMARY KEY (user_id=?)",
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
			if strings.Contains(plan, "TEMP B-TREE") {
				t.Fatalf("%s used TEMP B-TREE:\n%s", tc.name, plan)
			}
		})
	}
}

func TestRetainedBookCustomCoverActiveReferenceProtection(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)

	if err := store.UpsertLibrary(ctx, Library{ID: "lib-cov", Name: "CovLib", RootCID: "r-cov", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedRetainedTestSeries(t, store, "lib-cov", "s-cov", "CoverWork", "b-cov-1", "Vol01.cbz", 1000)
	now := FormatBatchMillis(time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC))
	r1aExec(t, store, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b-cov-2','','s-cov','lib-cov','fid-cov-2','cid-s-cov','Vol02.cbz',1000,'pc-2','sha-2',2,?,?,'seed')`, now, now)
	r1aExec(t, store, `
INSERT INTO book_metadata(book_id, custom_cover_path, cover_source, updated_at) VALUES
('b-cov-1', 'shared-cover.jpg', 'custom', ?),
('b-cov-2', 'book-covers/shared-rel.jpg', 'custom', ?)`, now, now)

	// Even with ZERO retained_cover_refs rows, active book_metadata.custom_cover_path MUST protect both forms.
	if refd, err := store.IsBookCustomCoverRefRetained(ctx, "shared-cover.jpg"); err != nil || !refd {
		t.Fatalf("IsBookCustomCoverRefRetained(shared-cover.jpg) = %v, %v; want true", refd, err)
	}
	if refd, err := store.IsBookCustomCoverRefRetained(ctx, "shared-rel.jpg"); err != nil || !refd {
		t.Fatalf("IsBookCustomCoverRefRetained(shared-rel.jpg) = %v, %v; want true (book-covers/ form)", refd, err)
	}
	if refd, err := store.IsBookCustomCoverRefRetained(ctx, "unreferenced.jpg"); err != nil || refd {
		t.Fatalf("IsBookCustomCoverRefRetained(unreferenced.jpg) = %v, %v; want false", refd, err)
	}

	// After clearing live reference, it becomes unreferenced.
	r1aExec(t, store, `UPDATE book_metadata SET custom_cover_path='' WHERE book_id='b-cov-1'`)
	if refd, err := store.IsBookCustomCoverRefRetained(ctx, "shared-cover.jpg"); err != nil || refd {
		t.Fatalf("IsBookCustomCoverRefRetained(shared-cover.jpg) after clear = %v, %v; want false", refd, err)
	}
}

func TestRetainedBookExtEntryIDNoCrossSeriesCollision(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)

	if err := store.UpsertLibrary(ctx, Library{ID: "lib-ext-old", Name: "OldExt", RootCID: "r-ext-old", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	now := FormatBatchMillis(time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC))

	// Series A and Series B share the same open-meta source and BOTH have ext_entry_id="01.zip",
	// filename="01.zip", and identical size=1024 (with empty sha1 like local_fs).
	seedLocalBook := func(libID, sid, sName, bid, fileName, extSrc, sExtID, bExtID string, page int) {
		r1aExec(t, store, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,0,1,?,?,'seed')`,
			sid, "", libID, "cid-"+sid, sName, libID+"/"+sName, now, now)
		r1aExec(t, store, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,1024,'','',1,?,?,'seed')`,
			bid, "", sid, libID, "fid-"+bid, "cid-"+sid, fileName, now, now)
		if sExtID != "" {
			r1aExec(t, store, `
INSERT INTO series_metadata(series_id,ext_source_id,ext_entry_id,title,updated_at) VALUES(?,?,?,?,?)`,
				sid, extSrc, sExtID, sName, now)
		}
		if bExtID != "" {
			r1aExec(t, store, `
INSERT INTO book_metadata(book_id,ext_source_id,ext_entry_id,updated_at) VALUES(?,?,?,?)`,
				bid, extSrc, bExtID, now)
		}
		if sExtID != "" && bExtID != "" {
			r1aExec(t, store, `
INSERT INTO book_source_bindings(book_id,source_id,series_entry_id,entry_id,match_origin,updated_at) VALUES(?,?,?,?,'auto',?)`,
				bid, extSrc, sExtID, bExtID, now)
		}
		if page > 0 {
			r1aExec(t, store, `
INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,updated_at) VALUES('admin',?,?,0,?,?)`,
				bid, sid, page, now)
		}
	}

	seedLocalBook("lib-ext-old", "s-alpha", "Series Alpha", "b-alpha-1", "01.zip", "open_meta_1", "s_000001", "01.zip", 11)
	seedLocalBook("lib-ext-old", "s-beta", "Series Beta", "b-beta-1", "01.zip", "open_meta_1", "s_000002", "01.zip", 22)
	// Also test books with bare ext_entry_id="01.zip" and NO series_ext_entry_id across Series C & D.
	seedLocalBook("lib-ext-old", "s-gamma", "Series Gamma", "b-gamma-1", "01.zip", "open_meta_1", "", "01.zip", 33)
	seedLocalBook("lib-ext-old", "s-delta", "Series Delta", "b-delta-1", "01.zip", "open_meta_1", "", "01.zip", 44)

	if err := store.DeleteLibrary(ctx, "lib-ext-old"); err != nil {
		t.Fatalf("DeleteLibrary: %v", err)
	}

	// All 4 books MUST remain 4 distinct retained records (ZERO cross-series merging!).
	list, err := store.ListRetainedRecords(ctx, "", 0, 50)
	if err != nil {
		t.Fatalf("ListRetainedRecords: %v", err)
	}
	if list.Total != 4 {
		t.Fatalf("expected 4 distinct retained book records (no cross-series ext_entry_id merge), got %d", list.Total)
	}
	var alphaRecID, betaRecID string
	for _, it := range list.Items {
		switch it.Payload.OrigSeriesName {
		case "Series Alpha":
			alphaRecID = it.Record.ID
			if it.Record.SeriesExtEntryID != "s_000001" {
				t.Fatalf("Series Alpha SeriesExtEntryID = %q, want s_000001", it.Record.SeriesExtEntryID)
			}
		case "Series Beta":
			betaRecID = it.Record.ID
			if it.Record.SeriesExtEntryID != "s_000002" {
				t.Fatalf("Series Beta SeriesExtEntryID = %q, want s_000002", it.Record.SeriesExtEntryID)
			}
		}
	}
	if alphaRecID == "" || betaRecID == "" || alphaRecID == betaRecID {
		t.Fatalf("expected distinct alpha/beta retained records, got alpha=%q beta=%q", alphaRecID, betaRecID)
	}

	// Re-import ONLY Series B (with same open_meta_1, s_000002, book ext_entry_id="01.zip") into a new library.
	if err := store.UpsertLibrary(ctx, Library{ID: "lib-ext-new", Name: "NewExt", RootCID: "r-ext-new", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedLocalBook("lib-ext-new", "s-beta-live", "Series Beta", "b-beta-live", "01.zip", "open_meta_1", "s_000002", "01.zip", 0)

	liveBeta, err := store.SeriesByID(ctx, "s-beta-live")
	if err != nil {
		t.Fatal(err)
	}
	matches, err := store.MatchRetainedForSeries(ctx, liveBeta)
	if err != nil {
		t.Fatalf("MatchRetainedForSeries(beta): %v", err)
	}
	if len(matches) != 1 || matches[0].Record.ID != betaRecID {
		t.Fatalf("Series Beta detail matched wrong records: got %d (%+v), want only betaRecID=%q", len(matches), matches, betaRecID)
	}

	liveBetaBook, err := store.BookByID(ctx, "b-beta-live")
	if err != nil {
		t.Fatal(err)
	}
	bMatches, err := store.MatchRetainedForBook(ctx, liveBetaBook)
	if err != nil {
		t.Fatalf("MatchRetainedForBook(beta): %v", err)
	}
	if len(bMatches) != 1 || bMatches[0].Record.ID != betaRecID {
		t.Fatalf("Book Beta detail matched wrong records: got %d, want only betaRecID=%q", len(bMatches), betaRecID)
	}

	// Remove Series B's retained record so ONLY Series A / Gamma / Delta remain in the vault.
	if err := store.DeleteRetainedRecord(ctx, betaRecID); err != nil {
		t.Fatalf("DeleteRetainedRecord(beta): %v", err)
	}

	// Series B MUST NOT match Series A / Gamma / Delta in detail page OR in batch RestoreMatchedRetainedRecords!
	matchesAfter, err := store.MatchRetainedForSeries(ctx, liveBeta)
	if err != nil || len(matchesAfter) != 0 {
		t.Fatalf("Series Beta MUST NOT cross-match Series A/Gamma/Delta: got %d matches, err=%v", len(matchesAfter), err)
	}
	batchRes, err := store.RestoreMatchedRetainedRecords(ctx)
	if err != nil {
		t.Fatalf("RestoreMatchedRetainedRecords: %v", err)
	}
	if batchRes.RestoredCount != 0 {
		t.Fatalf("RestoreMatchedRetainedRecords cross-restored %d unrelated book(s): %+v", batchRes.RestoredCount, batchRes.Results)
	}
	var leakedCount int
	_ = store.DB().QueryRowContext(ctx, `SELECT count(*) FROM book_read_progress WHERE book_id='b-beta-live'`).Scan(&leakedCount)
	if leakedCount != 0 {
		t.Fatalf("Series A progress leaked onto Series B live book!")
	}
}

func TestRetainedProgressRestoreRespectsTombstoneAndClampsPage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)

	if err := store.UpsertLibrary(ctx, Library{ID: "lib-p21-old", Name: "OldP21", RootCID: "r-p21-o", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedRetainedTestSeries(t, store, "lib-p21-old", "s-tomb", "TombstoneManga", "b-tomb", "Tomb01.cbz", 1000)
	seedRetainedTestSeries(t, store, "lib-p21-old", "s-clamp", "ClampManga", "b-clamp", "Clamp01.cbz", 2000)
	seedRetainedTestSeries(t, store, "lib-p21-old", "s-old-tomb", "OldTombManga", "b-old-tomb", "OldTomb01.cbz", 3000)

	r1aExec(t, store, `
INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,updated_at) VALUES
('admin','b-tomb','s-tomb',0,15,'2026-04-01T10:00:00Z'),
('admin','b-clamp','s-clamp',0,80,'2026-04-01T10:00:00Z'),
('admin','b-old-tomb','s-old-tomb',0,25,'2026-04-05T10:00:00Z')`)

	if err := store.DeleteLibrary(ctx, "lib-p21-old"); err != nil {
		t.Fatal(err)
	}

	// Re-import into new library with:
	// 1) b-tomb-new having a NEWER tombstone (2026-04-10 > 2026-04-01) -> MUST NOT resurrect!
	// 2) b-clamp-new having zip_indexes.page_count=50 (< snapshot page 80) -> MUST clamp to 50 & completed=1!
	// 3) b-old-tomb-new having an OLDER tombstone (2026-03-01 < 2026-04-05) -> MUST restore page 25 and clear tombstone!
	if err := store.UpsertLibrary(ctx, Library{ID: "lib-p21-new", Name: "NewP21", RootCID: "r-p21-n", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedRetainedTestSeries(t, store, "lib-p21-new", "s-tomb-new", "TombstoneManga", "b-tomb-new", "Tomb01.cbz", 1000)
	seedRetainedTestSeries(t, store, "lib-p21-new", "s-clamp-new", "ClampManga", "b-clamp-new", "Clamp01.cbz", 2000)
	seedRetainedTestSeries(t, store, "lib-p21-new", "s-old-tomb-new", "OldTombManga", "b-old-tomb-new", "OldTomb01.cbz", 3000)

	now := nowText()
	r1aExec(t, store, `
INSERT INTO book_read_progress_tombstones(user_id,book_id,series_id,deleted_at) VALUES
('admin','b-tomb-new','s-tomb-new','2026-04-10T10:00:00Z'),
('admin','b-old-tomb-new','s-old-tomb-new','2026-03-01T10:00:00Z')`)
	r1aExec(t, store, `
INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at)
VALUES('b-clamp-new','v1',50,'[]',?,?)`, now, now)

	res, err := store.RestoreMatchedRetainedRecords(ctx)
	if err != nil {
		t.Fatalf("RestoreMatchedRetainedRecords: %v", err)
	}
	if res.RestoredCount != 3 {
		t.Fatalf("expected 3 matched records processed, got %+v", res)
	}

	// 1) Newer tombstone MUST prevent resurrecting cleared progress and keep the tombstone intact.
	var tombProgCount, tombStill int
	_ = store.DB().QueryRowContext(ctx, `SELECT count(*) FROM book_read_progress WHERE user_id='admin' AND book_id='b-tomb-new'`).Scan(&tombProgCount)
	_ = store.DB().QueryRowContext(ctx, `SELECT count(*) FROM book_read_progress_tombstones WHERE user_id='admin' AND book_id='b-tomb-new'`).Scan(&tombStill)
	if tombProgCount != 0 || tombStill != 1 {
		t.Fatalf("newer tombstone failed: progCount=%d (want 0), tombStill=%d (want 1)", tombProgCount, tombStill)
	}

	// 2) Snapshot page 80 MUST be clamped to page_count=50 and completed=1.
	var clampPage, clampComp int
	if err := store.DB().QueryRowContext(ctx, `SELECT page, completed FROM book_read_progress WHERE user_id='admin' AND book_id='b-clamp-new'`).Scan(&clampPage, &clampComp); err != nil {
		t.Fatalf("query clamped progress: %v", err)
	}
	if clampPage != 50 || clampComp != 1 {
		t.Fatalf("clamped progress = (page=%d, completed=%d), want (50, 1)", clampPage, clampComp)
	}

	// 3) Older tombstone MUST allow restoring newer snapshot page=25 and remove the obsolete tombstone.
	var oldTombPage, oldTombLeft int
	if err := store.DB().QueryRowContext(ctx, `SELECT page FROM book_read_progress WHERE user_id='admin' AND book_id='b-old-tomb-new'`).Scan(&oldTombPage); err != nil || oldTombPage != 25 {
		t.Fatalf("older tombstone restore page = %d err=%v, want 25", oldTombPage, err)
	}
	_ = store.DB().QueryRowContext(ctx, `SELECT count(*) FROM book_read_progress_tombstones WHERE user_id='admin' AND book_id='b-old-tomb-new'`).Scan(&oldTombLeft)
	if oldTombLeft != 0 {
		t.Fatalf("expected obsolete tombstone removed, count=%d", oldTombLeft)
	}
}

func TestRetainedSeriesNoExternalIDMergeScopedByLibrary(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)

	if err := store.UpsertLibrary(ctx, Library{ID: "lib-zh", Name: "ChineseLib", RootCID: "r-zh", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, Library{ID: "lib-jp", Name: "JapaneseLib", RootCID: "r-jp", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedRetainedTestSeries(t, store, "lib-zh", "s-zh", "Same Title", "b-zh", "ZH01.cbz", 1000)
	seedRetainedTestSeries(t, store, "lib-jp", "s-jp", "Same Title", "b-jp", "JP01.cbz", 2000)
	now := nowText()
	r1aExec(t, store, `
INSERT INTO series_metadata(series_id,title,title_lock,summary,summary_lock,match_origin,updated_at) VALUES
('s-zh','同名漫画（中文版）',1,'中文版手工简介',1,'manual',?),
('s-jp','同名漫画（日文版）',1,'日文版手工简介',1,'manual',?)`, now, now)

	if err := store.DeleteLibrary(ctx, "lib-zh"); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteLibrary(ctx, "lib-jp"); err != nil {
		t.Fatal(err)
	}

	list, err := store.ListRetainedRecords(ctx, "", 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if list.Total != 2 {
		t.Fatalf("expected 2 distinct retained series records across lib-zh and lib-jp (no cross-library fallback clobber), got %d", list.Total)
	}
	summaries := make(map[string]string)
	for _, it := range list.Items {
		if it.Payload.SeriesMeta != nil {
			summaries[it.Record.OrigLibraryID] = it.Payload.SeriesMeta.Summary
		}
	}
	if summaries["lib-zh"] != "中文版手工简介" || summaries["lib-jp"] != "日文版手工简介" {
		t.Fatalf("manual summaries clobbered across libraries: %+v", summaries)
	}

	// Deleting the same series name again from the SAME library lib-zh MUST merge into the lib-zh record.
	if err := store.UpsertLibrary(ctx, Library{ID: "lib-zh", Name: "ChineseLib", RootCID: "r-zh", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedRetainedTestSeries(t, store, "lib-zh", "s-zh-2", "Same Title", "b-zh-2", "ZH02.cbz", 1500)
	r1aExec(t, store, `
INSERT INTO series_metadata(series_id,title,title_lock,summary,summary_lock,match_origin,updated_at)
VALUES('s-zh-2','同名漫画（中文修订）',1,'中文版更新简介',1,'manual',?)`, now)
	if err := store.DeleteLibrary(ctx, "lib-zh"); err != nil {
		t.Fatal(err)
	}
	list2, err := store.ListRetainedRecords(ctx, "", 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if list2.Total != 2 {
		t.Fatalf("same-library fallback merge expected total=2, got %d", list2.Total)
	}
}

func TestRetainedListPaginationBoundedAndRestoreChunked(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "retained-chunk.db")
	restoreDriver := SetTestSQLiteDriver(testsqlplan.Register())
	t.Cleanup(restoreDriver)

	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := store.UpsertLibrary(ctx, Library{ID: "lib-live", Name: "LiveLib", RootCID: "r-live", Enabled: true}); err != nil {
		t.Fatal(err)
	}

	// Seed 230 retained series records (> 200 exact-count cap and > 100 restore chunk size)
	// and create 125 live matching series in lib-live.
	const totalRetained = 230
	const totalLiveMatched = 125
	baseTime := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	if err := store.WithTx(ctx, func(tx *sql.Tx) error {
		for i := 0; i < totalRetained; i++ {
			ts := FormatBatchMillis(baseTime.Add(time.Duration(i) * time.Second))
			name := fmt.Sprintf("BulkSeries_%04d", i)
			norm := RetainedSeriesNormTitle(name)
			rec := RetainedUserRecord{
				RecordKind:      RetainedKindSeries,
				OrigLibraryID:   "lib-gone",
				OrigLibraryName: "GoneLib",
				OrigSeriesID:    fmt.Sprintf("s-old-%04d", i),
				NormTitle:       norm,
				OrigName:        name,
				HasManualMeta:   true,
				DeletedAt:       ts,
				UpdatedAt:       ts,
			}
			payload := RetainedPayload{
				SeriesMeta: &RetainedSeriesMetaSnapshot{
					Title:       fmt.Sprintf("Restored Title %04d", i),
					TitleLock:   true,
					MatchOrigin: "manual",
				},
			}
			if _, err := upsertRetainedRecordTx(ctx, tx, rec, payload); err != nil {
				return err
			}
			if i < totalLiveMatched {
				sid := fmt.Sprintf("s-live-%04d", i)
				if _, err := tx.ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,'','lib-live',?,?,?,0,0,?,?,'seed')`,
					sid, "cid-"+sid, name, "LiveLib/"+name, ts, ts); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed bulk retained: %v", err)
	}

	// 1. Page through > 200 records: must resolve ONLY current page (<= 20) and set MatchedCountApprox=true.
	tr := testsqlplan.NewSession(t, testsqlplan.Config{
		DSNContains: filepath.ToSlash(dbPath),
		LargeTables: []string{"series", "books", "series_metadata", "book_metadata", "zip_indexes", "retained_user_records"},
	})
	page0, err := store.ListRetainedRecords(ctx, "", 0, 20)
	if err != nil {
		t.Fatalf("ListRetainedRecords(page=0): %v", err)
	}
	page0Queries := tr.Count()
	if page0.Total != totalRetained || len(page0.Items) != 20 || !page0.MatchedCountApprox {
		t.Fatalf("page0 = (total=%d items=%d approx=%v), want (230, 20, true)", page0.Total, len(page0.Items), page0.MatchedCountApprox)
	}
	// Each page has <= 20 records, so queries must stay well below an O(230) explosion.
	if page0Queries > 90 {
		t.Fatalf("ListRetainedRecords(page=0, size=20) executed %d SQL queries (O(N) regression!)", page0Queries)
	}

	// 2. Filtered subset <= 200 returns exact matchedCount with MatchedCountApprox=false.
	sub, err := store.ListRetainedRecords(ctx, "BulkSeries_000", 0, 5)
	if err != nil {
		t.Fatalf("ListRetainedRecords(filtered): %v", err)
	}
	if sub.Total != 10 || len(sub.Items) != 5 || sub.MatchedCount != 10 || sub.MatchedCountApprox {
		t.Fatalf("filtered sub = (total=%d items=%d matched=%d approx=%v), want (10, 5, 10, false)",
			sub.Total, len(sub.Items), sub.MatchedCount, sub.MatchedCountApprox)
	}

	// 3. Chunked RestoreMatchedRetainedRecords restores all 125 matched records across > 1 batch (batchSize=100)
	//    and leaves the 105 unmatched records intact.
	batchRes, err := store.RestoreMatchedRetainedRecords(ctx)
	if err != nil {
		t.Fatalf("RestoreMatchedRetainedRecords: %v", err)
	}
	if batchRes.RestoredCount != totalLiveMatched || batchRes.SkippedCount != totalRetained-totalLiveMatched {
		t.Fatalf("batchRes = (restored=%d skipped=%d), want (%d, %d)",
			batchRes.RestoredCount, batchRes.SkippedCount, totalLiveMatched, totalRetained-totalLiveMatched)
	}
	after, err := store.ListRetainedRecords(ctx, "", 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	if after.Total != totalRetained-totalLiveMatched || after.MatchedCount != 0 || after.MatchedCountApprox {
		t.Fatalf("after batch restore = (total=%d matched=%d approx=%v), want (%d, 0, false)",
			after.Total, after.MatchedCount, after.MatchedCountApprox, totalRetained-totalLiveMatched)
	}
	// Spot-check a series from the second chunk (> 100) was truly restored!
	var title120 string
	if err := store.DB().QueryRowContext(ctx, `SELECT title FROM series_metadata WHERE series_id='s-live-0120'`).Scan(&title120); err != nil || title120 != "Restored Title 0120" {
		t.Fatalf("second-chunk series metadata = %q (err=%v), want 'Restored Title 0120'", title120, err)
	}
}

func TestRetainedMatchForSeriesFastPathAndBatchQueryCount(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "retained-500.db")
	restoreDriver := SetTestSQLiteDriver(testsqlplan.Register())
	t.Cleanup(restoreDriver)

	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := store.UpsertLibrary(ctx, Library{ID: "lib-500", Name: "BigSeriesLib", RootCID: "r-500", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	now := FormatBatchMillis(time.Date(2026, 5, 2, 10, 0, 0, 0, time.UTC))
	const volCount = 500
	if err := store.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id)
VALUES('s-500','','lib-500','cid-500','Epic500','BigSeriesLib/Epic500',0,?,?,?,'seed')`, volCount, now, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO series_metadata(series_id,bgm_subject_id,ext_source_id,ext_entry_id,title,updated_at)
VALUES('s-500',777001,'src_500','ext_s_500','Epic500',?)`, now); err != nil {
			return err
		}
		for i := 1; i <= volCount; i++ {
			bid := fmt.Sprintf("b-500-%03d", i)
			fname := fmt.Sprintf("Epic500 Vol %03d.cbz", i)
			if _, err := tx.ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,'','s-500','lib-500',?,'cid-500',?,2048,'','',?,?,?,'seed')`,
				bid, "fid-"+bid, fname, float64(i), now, now); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
INSERT INTO book_metadata(book_id,bgm_subject_id,ext_source_id,ext_entry_id,updated_at)
VALUES(?,?,'src_500',?,?)`, bid, int64(800000+i), fname, now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed 500-volume series: %v", err)
	}
	series500, err := store.SeriesByID(ctx, "s-500")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Empty vault O(1) fast path: exactly 1 query!
	planCfg := testsqlplan.Config{
		DSNContains: filepath.ToSlash(dbPath),
		LargeTables: []string{"series", "books", "series_metadata", "book_metadata", "zip_indexes", "retained_user_records"},
	}
	trEmpty := testsqlplan.NewSession(t, planCfg)
	emptyMatches, err := store.MatchRetainedForSeries(ctx, series500)
	if err != nil || len(emptyMatches) != 0 {
		t.Fatalf("empty MatchRetainedForSeries = %d err=%v, want 0", len(emptyMatches), err)
	}
	if qCount := trEmpty.Count(); qCount != 1 {
		t.Fatalf("empty vault MatchRetainedForSeries executed %d queries, want 1", qCount)
	}

	// Seed retained records for 1 series + 4 books (covering BGM, Ext, File, NormTitle) with progress for user u-alice only.
	if err := store.WithTx(ctx, func(tx *sql.Tx) error {
		p10 := 10
		if _, err := upsertRetainedRecordTx(ctx, tx, RetainedUserRecord{
			RecordKind: RetainedKindSeries, OrigLibraryID: "lib-old", OrigSeriesID: "s-old",
			NormTitle: RetainedSeriesNormTitle("Epic500"), OrigName: "Epic500",
			BgmSubjectID: 777001, HasManualMeta: true, DeletedAt: now, UpdatedAt: now,
		}, RetainedPayload{
			SeriesMeta: &RetainedSeriesMetaSnapshot{Title: "Epic500 Manual", TitleLock: true, MatchOrigin: "manual"},
		}); err != nil {
			return err
		}
		for _, idx := range []int{1, 150, 350, 500} {
			fname := fmt.Sprintf("Epic500 Vol %03d.cbz", idx)
			if _, err := upsertRetainedRecordTx(ctx, tx, RetainedUserRecord{
				RecordKind: RetainedKindBook, OrigLibraryID: "lib-old", OrigSeriesID: "s-old", OrigBookID: fmt.Sprintf("old-%d", idx),
				NormTitle: RetainedBookNormTitle("Epic500", fname), OrigName: fname, OrigFileName: fname, FileSize: 2048,
				BgmSubjectID: int64(800000 + idx), ExtSourceID: "src_500", SeriesExtEntryID: "ext_s_500", ExtEntryID: fname,
				HasProgress: true, DeletedAt: now, UpdatedAt: now,
			}, RetainedPayload{
				OrigSeriesName: "Epic500", SeriesBgmSubjectID: 777001, SeriesExtSourceID: "src_500", SeriesExtEntryID: "ext_s_500",
				Progress: []RetainedProgressEntry{{UserID: "u-alice", Page: &p10, UpdatedAt: now}},
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed retained records: %v", err)
	}

	// 2. Non-admin user u-bob with 0 retained progress rows: O(1) fast path = exactly 1 query!
	bobCtx := WithUserScope(ctx, UserScope{UserID: "u-bob", IsAdmin: false, AllLibraries: true})
	trBob := testsqlplan.NewSession(t, planCfg)
	bobMatches, err := store.MatchRetainedForSeries(bobCtx, series500)
	if err != nil || len(bobMatches) != 0 {
		t.Fatalf("u-bob MatchRetainedForSeries = %d err=%v, want 0", len(bobMatches), err)
	}
	if qCount := trBob.Count(); qCount != 1 {
		t.Fatalf("non-admin without retained progress executed %d queries, want 1", qCount)
	}

	// 3. Admin on 500-volume series: batched IN(...) must execute <= 10 queries total (down from ~2,500)
	//    and accurately match the series record + all 4 book records!
	trAdmin := testsqlplan.NewSession(t, planCfg)
	adminMatches, err := store.MatchRetainedForSeries(ctx, series500)
	if err != nil {
		t.Fatalf("admin MatchRetainedForSeries(500 vols): %v", err)
	}
	adminQueries := trAdmin.Count()
	if len(adminMatches) != 5 {
		t.Fatalf("admin MatchRetainedForSeries(500 vols) matched %d records, want 5 (1 series + 4 books)", len(adminMatches))
	}
	if adminQueries > 10 {
		t.Fatalf("admin MatchRetainedForSeries(500 vols) executed %d queries, want <= 10 (N+1 regression!)", adminQueries)
	}
	t.Logf("MatchRetainedForSeries(500 vols): queries=%d (empty=1, nonAdminNoProg=1)", adminQueries)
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
		t.Fatalf("sanity check SeriesByID(missing) = %v, want sql.ErrNoRows", err)
	}
}

func TestRetainedRestoreCH21SmartCustomTitlePreservation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)

	// 0. Helper unit boundary assertions: known archive extensions vs meaningful dots.
	if got := stripKnownArchiveStem("  Dr. Stone  "); got != "Dr. Stone" {
		t.Fatalf("stripKnownArchiveStem(Dr. Stone) = %q, want %q", got, "Dr. Stone")
	}
	if got := stripKnownArchiveStem("Book 01.kepub.epub"); got != "Book 01" {
		t.Fatalf("stripKnownArchiveStem(.kepub.epub) = %q, want %q", got, "Book 01")
	}
	if got := stripKnownArchiveStem("Vol.01.cbz"); got != "Vol.01" {
		t.Fatalf("stripKnownArchiveStem(Vol.01.cbz) = %q, want %q", got, "Vol.01")
	}
	if isCustomRetainedTitle("  Vol.01  ", "Vol.01.cbz") {
		t.Fatal("expected title matching filename stem (ignoring ext/whitespace) NOT to be custom")
	}
	if isCustomRetainedTitle("Dr. Stone", "Dr. Stone") {
		t.Fatal("expected series title matching folder name with dot NOT to be custom")
	}
	if !isCustomRetainedTitle("石纪元", "Dr. Stone") {
		t.Fatal("expected distinct series title to be recognized as custom")
	}
	if !isCustomRetainedTitle("第一卷 序章", "Vol.01.cbz") {
		t.Fatal("expected distinct book title to be recognized as custom")
	}
	if isCustomRetainedTitle("", "Vol.01.cbz") {
		t.Fatal("expected empty title NOT to be custom")
	}

	if err := store.UpsertLibrary(ctx, Library{ID: "lib-ch21-old", Name: "CH21Old", RootCID: "r-ch21-old", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, Library{ID: "lib-ch21-new", Name: "CH21New", RootCID: "r-ch21-new", Enabled: true}); err != nil {
		t.Fatal(err)
	}

	// Case 1: Unlocked custom title ONLY (no locks, no progress, match_origin='auto')
	// must be captured via CommitLibraryScan and smart-preserved on restore.
	seedRetainedTestSeries(t, store, "lib-ch21-old", "s-custom-auto", "RawFolderA", "b-custom-auto", "raw_01.cbz", 1001)
	r1aExec(t, store, `
INSERT INTO series_metadata(series_id, title, title_lock, title_sort, title_sort_lock, match_origin, updated_at)
VALUES('s-custom-auto', '自定义刮削主标题', 0, '自定义刮削主标题', 0, 'auto', '2026-04-01T10:00:00Z')`)
	r1aExec(t, store, `
INSERT INTO book_metadata(book_id, title, title_lock, match_origin, updated_at)
VALUES('b-custom-auto', '第一卷：特别篇', 0, 'auto', '2026-04-01T10:00:00Z')`)

	// Case 1b: Pure default title (old_title == old_filename_stem, unlocked, auto) must NOT create retained records.
	seedRetainedTestSeries(t, store, "lib-ch21-old", "s-default-auto", "Dr. Stone", "b-default-auto", "Dr. Stone Vol.01.cbz", 1002)
	r1aExec(t, store, `
INSERT INTO series_metadata(series_id, title, title_lock, match_origin, updated_at)
VALUES('s-default-auto', '  Dr. Stone  ', 0, 'auto', '2026-04-01T10:00:00Z')`)
	r1aExec(t, store, `
INSERT INTO book_metadata(book_id, title, title_lock, match_origin, updated_at)
VALUES('b-default-auto', 'Dr. Stone Vol.01', 0, 'auto', '2026-04-01T10:00:00Z')`)

	// Case 2: Unlocked default title (old_title == old_filename_stem) + OTHER locked/manual fields ->
	// must be captured, and on restore must restore summary WITHOUT overwriting new folder/filename title.
	seedRetainedTestSeries(t, store, "lib-ch21-old", "s-default-manual", "OldFolderB", "b-default-manual", "OldVol 01.kepub.epub", 1003)
	r1aExec(t, store, `
INSERT INTO series_metadata(series_id, title, title_lock, summary, summary_lock, match_origin, updated_at)
VALUES('s-default-manual', 'OldFolderB', 0, '手工简介B', 1, 'manual', '2026-04-01T10:00:00Z')`)
	r1aExec(t, store, `
INSERT INTO book_metadata(book_id, title, title_lock, summary, summary_lock, match_origin, updated_at)
VALUES('b-default-manual', '  OldVol 01  ', 0, '单册手工简介B', 1, 'manual', '2026-04-01T10:00:00Z')`)

	// Case 3: Locked title even when old_title == old_filename_stem ->
	// explicit title_lock has highest priority and MUST overwrite renamed live target.
	seedRetainedTestSeries(t, store, "lib-ch21-old", "s-locked-same", "LockedFolderC", "b-locked-same", "LockedVol01.cbz", 1004)
	r1aExec(t, store, `
INSERT INTO series_metadata(series_id, title, title_lock, match_origin, updated_at)
VALUES('s-locked-same', 'LockedFolderC', 1, 'manual', '2026-04-01T10:00:00Z')`)
	r1aExec(t, store, `
INSERT INTO book_metadata(book_id, title, title_lock, match_origin, updated_at)
VALUES('b-locked-same', 'LockedVol01', 1, 'manual', '2026-04-01T10:00:00Z')`)

	// CommitLibraryScan deletes all four series/books above (keeping only a sentinel series).
	now := FormatBatchMillis(time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC))
	r1aExec(t, store, `INSERT INTO scan_runs(id,library_id,status,trigger_type,created_at,started_at) VALUES('run-ch21','lib-ch21-old','running','manual',?,?)`, now, now)
	r1aExec(t, store, `INSERT INTO scan_series_staging(run_id,id,library_id,cid,name,relative_path,one_shot,created_at,updated_at) VALUES('run-ch21','s-ch21-keep','lib-ch21-old','cid-ch21-keep','Keep','CH21Old/Keep',0,?,?)`, now, now)
	r1aExec(t, store, `INSERT INTO scan_books_staging(run_id,id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at) VALUES('run-ch21','b-ch21-keep','s-ch21-keep','lib-ch21-old','fid-ch21-keep','cid-ch21-keep','Keep.cbz',100,'pc-k','',1,?,?)`, now, now)
	if err := store.CommitLibraryScan(ctx, "lib-ch21-old", "run-ch21"); err != nil {
		t.Fatalf("CommitLibraryScan: %v", err)
	}

	list, err := store.ListRetainedRecords(ctx, "", 0, 50)
	if err != nil {
		t.Fatalf("ListRetainedRecords: %v", err)
	}
	recByOrig := make(map[string]RetainedRecordSummary, len(list.Items))
	for _, it := range list.Items {
		origID := it.Record.OrigSeriesID
		if it.Record.RecordKind == RetainedKindBook {
			origID = it.Record.OrigBookID
		}
		key := it.Record.RecordKind + ":" + origID
		recByOrig[key] = it
	}
	// Case 1b blank default-title rows must NOT be retained.
	if _, found := recByOrig["series:s-default-auto"]; found {
		t.Fatal("default-title unlocked auto series should NOT be retained")
	}
	if _, found := recByOrig["book:b-default-auto"]; found {
		t.Fatal("default-title unlocked auto book should NOT be retained")
	}
	for _, wantKey := range []string{
		"series:s-custom-auto", "book:b-custom-auto",
		"series:s-default-manual", "book:b-default-manual",
		"series:s-locked-same", "book:b-locked-same",
	} {
		if _, ok := recByOrig[wantKey]; !ok {
			t.Fatalf("expected retained record %q, got keys=%v", wantKey, recByOrig)
		}
	}

	// Seed renamed live targets in lib-ch21-new.
	seedRetainedTestSeries(t, store, "lib-ch21-new", "s-new-1", "RenamedFolderA", "b-new-1", "renamed_01.cbz", 1001)
	seedRetainedTestSeries(t, store, "lib-ch21-new", "s-new-2", "RenamedFolderB", "b-new-2", "RenamedVol 01.kepub.epub", 1003)
	seedRetainedTestSeries(t, store, "lib-ch21-new", "s-new-3", "RenamedFolderC", "b-new-3", "RenamedVol01.cbz", 1004)
	// Case 4: Live target with explicit title_lock=1 must NOT be overwritten by unlocked retained custom title.
	seedRetainedTestSeries(t, store, "lib-ch21-new", "s-new-locked-live", "LiveLockedFolder", "b-new-locked-live", "live_locked_01.cbz", 1005)
	r1aExec(t, store, `
INSERT INTO series_metadata(series_id, title, title_lock, match_origin, updated_at)
VALUES('s-new-locked-live', '当前库已锁定系列名', 1, 'manual', '2026-04-02T10:00:00Z')`)
	r1aExec(t, store, `
INSERT INTO book_metadata(book_id, title, title_lock, match_origin, updated_at)
VALUES('b-new-locked-live', '当前库已锁定单册名', 1, 'manual', '2026-04-02T10:00:00Z')`)

	// Restore Case 1 (unlocked custom title -> smart preserved, remains unlocked).
	if _, err := store.RestoreRetainedRecord(ctx, recByOrig["series:s-custom-auto"].Record.ID, "s-new-1"); err != nil {
		t.Fatalf("restore s-custom-auto: %v", err)
	}
	if _, err := store.RestoreRetainedRecord(ctx, recByOrig["book:b-custom-auto"].Record.ID, "b-new-1"); err != nil {
		t.Fatalf("restore b-custom-auto: %v", err)
	}
	s1, err := store.SeriesByID(ctx, "s-new-1")
	if err != nil {
		t.Fatal(err)
	}
	sm1, err := store.SeriesMetadataByID(ctx, s1)
	if err != nil {
		t.Fatal(err)
	}
	if sm1.Title != "自定义刮削主标题" || sm1.TitleLock {
		t.Fatalf("Case 1 series = (%q, lock=%v), want (%q, lock=false)", sm1.Title, sm1.TitleLock, "自定义刮削主标题")
	}
	bm1, ok1, err := store.BookMetadataByID(ctx, "b-new-1")
	if err != nil || !ok1 {
		t.Fatalf("Case 1 BookMetadataByID: ok=%v err=%v", ok1, err)
	}
	if bm1.Title != "第一卷：特别篇" || bm1.TitleLock {
		t.Fatalf("Case 1 book = (%q, lock=%v), want (%q, lock=false)", bm1.Title, bm1.TitleLock, "第一卷：特别篇")
	}

	// Restore Case 2 (unlocked default title -> follows new folder/filename; summary still restored).
	if _, err := store.RestoreRetainedRecord(ctx, recByOrig["series:s-default-manual"].Record.ID, "s-new-2"); err != nil {
		t.Fatalf("restore s-default-manual: %v", err)
	}
	if _, err := store.RestoreRetainedRecord(ctx, recByOrig["book:b-default-manual"].Record.ID, "b-new-2"); err != nil {
		t.Fatalf("restore b-default-manual: %v", err)
	}
	s2, err := store.SeriesByID(ctx, "s-new-2")
	if err != nil {
		t.Fatal(err)
	}
	sm2, err := store.SeriesMetadataByID(ctx, s2)
	if err != nil {
		t.Fatal(err)
	}
	if sm2.Title != "RenamedFolderB" || sm2.TitleLock || sm2.Summary != "手工简介B" || !sm2.SummaryLock {
		t.Fatalf("Case 2 series = (title=%q lock=%v summary=%q slock=%v), want title=RenamedFolderB lock=false summary=手工简介B slock=true",
			sm2.Title, sm2.TitleLock, sm2.Summary, sm2.SummaryLock)
	}
	bm2, ok2, err := store.BookMetadataByID(ctx, "b-new-2")
	if err != nil || !ok2 {
		t.Fatalf("Case 2 BookMetadataByID: ok=%v err=%v", ok2, err)
	}
	if bm2.Title != "" || bm2.TitleLock || bm2.Summary != "单册手工简介B" || !bm2.SummaryLock {
		t.Fatalf("Case 2 book = (title=%q lock=%v summary=%q slock=%v), want empty title (follows new filename) + summary restored",
			bm2.Title, bm2.TitleLock, bm2.Summary, bm2.SummaryLock)
	}

	// Restore Case 3 (locked title even when old_title == old_filename_stem -> highest priority).
	if _, err := store.RestoreRetainedRecord(ctx, recByOrig["series:s-locked-same"].Record.ID, "s-new-3"); err != nil {
		t.Fatalf("restore s-locked-same: %v", err)
	}
	if _, err := store.RestoreRetainedRecord(ctx, recByOrig["book:b-locked-same"].Record.ID, "b-new-3"); err != nil {
		t.Fatalf("restore b-locked-same: %v", err)
	}
	s3, err := store.SeriesByID(ctx, "s-new-3")
	if err != nil {
		t.Fatal(err)
	}
	sm3, err := store.SeriesMetadataByID(ctx, s3)
	if err != nil {
		t.Fatal(err)
	}
	if sm3.Title != "LockedFolderC" || !sm3.TitleLock {
		t.Fatalf("Case 3 series = (%q, lock=%v), want (%q, lock=true)", sm3.Title, sm3.TitleLock, "LockedFolderC")
	}
	bm3, ok3, err := store.BookMetadataByID(ctx, "b-new-3")
	if err != nil || !ok3 {
		t.Fatalf("Case 3 BookMetadataByID: ok=%v err=%v", ok3, err)
	}
	if bm3.Title != "LockedVol01" || !bm3.TitleLock {
		t.Fatalf("Case 3 book = (%q, lock=%v), want (%q, lock=true)", bm3.Title, bm3.TitleLock, "LockedVol01")
	}

	// Restore Case 4: delete a fresh unlocked custom-title pair via DeleteLibrary and restore onto live-locked target.
	if err := store.UpsertLibrary(ctx, Library{ID: "lib-ch21-del", Name: "CH21Del", RootCID: "r-ch21-del", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedRetainedTestSeries(t, store, "lib-ch21-del", "s-del-custom", "DelFolderD", "b-del-custom", "del_01.cbz", 1005)
	r1aExec(t, store, `
INSERT INTO series_metadata(series_id, title, title_lock, match_origin, updated_at)
VALUES('s-del-custom', '被删旧自定义系列名', 0, 'auto', '2026-04-01T10:00:00Z')`)
	r1aExec(t, store, `
INSERT INTO book_metadata(book_id, title, title_lock, match_origin, updated_at)
VALUES('b-del-custom', '被删旧自定义单册名', 0, 'auto', '2026-04-01T10:00:00Z')`)
	if err := store.DeleteLibrary(ctx, "lib-ch21-del"); err != nil {
		t.Fatalf("DeleteLibrary(lib-ch21-del): %v", err)
	}
	listAfterDel, err := store.ListRetainedRecords(ctx, "", 0, 50)
	if err != nil {
		t.Fatalf("ListRetainedRecords(after del): %v", err)
	}
	var delSeriesRecID, delBookRecID string
	for _, it := range listAfterDel.Items {
		if it.Record.RecordKind == RetainedKindSeries && it.Record.OrigSeriesID == "s-del-custom" {
			delSeriesRecID = it.Record.ID
		}
		if it.Record.RecordKind == RetainedKindBook && it.Record.OrigBookID == "b-del-custom" {
			delBookRecID = it.Record.ID
		}
	}
	if delSeriesRecID == "" || delBookRecID == "" {
		t.Fatalf("expected DeleteLibrary to retain unlocked custom titles: series=%q book=%q", delSeriesRecID, delBookRecID)
	}
	if _, err := store.RestoreRetainedRecord(ctx, delSeriesRecID, "s-new-locked-live"); err != nil {
		t.Fatalf("restore onto locked series: %v", err)
	}
	if _, err := store.RestoreRetainedRecord(ctx, delBookRecID, "b-new-locked-live"); err != nil {
		t.Fatalf("restore onto locked book: %v", err)
	}
	sLive, err := store.SeriesByID(ctx, "s-new-locked-live")
	if err != nil {
		t.Fatal(err)
	}
	smLive, err := store.SeriesMetadataByID(ctx, sLive)
	if err != nil {
		t.Fatal(err)
	}
	if smLive.Title != "当前库已锁定系列名" || !smLive.TitleLock {
		t.Fatalf("Case 4 live locked series overwritten: (%q, lock=%v)", smLive.Title, smLive.TitleLock)
	}
	bmLive, okLive, err := store.BookMetadataByID(ctx, "b-new-locked-live")
	if err != nil || !okLive {
		t.Fatalf("Case 4 BookMetadataByID: ok=%v err=%v", okLive, err)
	}
	if bmLive.Title != "当前库已锁定单册名" || !bmLive.TitleLock {
		t.Fatalf("Case 4 live locked book overwritten: (%q, lock=%v)", bmLive.Title, bmLive.TitleLock)
	}
}

func TestRetainedRestoreR1P2_1_AllDstLocksAndMergedOrigFileName(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)

	// Part 1: Every locked field on live SeriesMetadata & BookMetadata MUST be
	// strictly protected even when the retained snapshot ALSO has src.*Lock=true
	// and match_origin='manual'.
	t.Run("LiveDstLocksNeverOverwrittenEvenByLockedRetainedSnapshot", func(t *testing.T) {
		ageLive := 15
		ageRet := 18
		totalLive := 12
		totalRet := 99
		epRet := 120
		dstSeries := SeriesMetadata{
			SeriesID:            "s-live",
			Status:              "ONGOING",
			StatusLock:          true,
			Title:               "LiveLockedTitle",
			TitleLock:           true,
			TitleSort:           "LiveLockedSort",
			TitleSortLock:       true,
			Summary:             "LiveLockedSummary",
			SummaryLock:         true,
			ReadingDirection:    "RIGHT_TO_LEFT",
			ReadingDirLock:      true,
			Publisher:           "LiveLockedPub",
			PublisherLock:       true,
			AgeRating:           &ageLive,
			AgeRatingLock:       true,
			Language:            "zh-CN",
			LanguageLock:        true,
			TotalBookCount:      &totalLive,
			TotalBookCountLock:  true,
			ReleaseDate:         "2020-01-01",
			ReleaseDateLock:     true,
			Genres:              []string{"LiveGenre"},
			GenresLock:          true,
			Tags:                []string{"LiveTag"},
			TagsLock:            true,
			Authors:             []Author{{Name: "LiveAuthor", Role: "writer"}},
			AuthorsLock:         true,
			AlternateTitles:     []AlternateTitle{{Label: "live", Title: "LiveAlt"}},
			AlternateTitlesLock: true,
			Links:               []WebLink{{Label: "live", URL: "https://example.test/live"}},
			LinksLock:           true,
			SharingLabels:       []string{"LiveShare"},
			SharingLabelsLock:   true,
			IsNSFW:              false,
			NSFWLock:            true,
		}
		srcSeries := &RetainedSeriesMetaSnapshot{
			MatchOrigin:         "manual",
			Status:              "ENDED",
			StatusLock:          true,
			Title:               "RetainedTitle",
			TitleLock:           true,
			TitleSort:           "RetainedSort",
			TitleSortLock:       true,
			Summary:             "RetainedSummary",
			SummaryLock:         true,
			ReadingDirection:    "LEFT_TO_RIGHT",
			ReadingDirLock:      true,
			Publisher:           "RetainedPub",
			PublisherLock:       true,
			AgeRating:           &ageRet,
			AgeRatingLock:       true,
			Language:            "ja",
			LanguageLock:        true,
			TotalBookCount:      &totalRet,
			TotalEpisodeCount:   &epRet,
			TotalBookCountLock:  true,
			ReleaseDate:         "1999-12-31",
			ReleaseDateLock:     true,
			Genres:              []string{"RetGenre"},
			GenresLock:          true,
			Tags:                []string{"RetTag"},
			TagsLock:            true,
			Authors:             []Author{{Name: "RetAuthor", Role: "writer"}},
			AuthorsLock:         true,
			AlternateTitles:     []AlternateTitle{{Label: "ret", Title: "RetAlt"}},
			AlternateTitlesLock: true,
			Links:               []WebLink{{Label: "ret", URL: "https://example.test/ret"}},
			LinksLock:           true,
			SharingLabels:       []string{"RetShare"},
			SharingLabelsLock:   true,
			IsNSFW:              true,
			NSFWLock:            true,
		}
		applyRetainedSeriesMeta(&dstSeries, srcSeries, "LiveSeries", "OldSeries")

		if dstSeries.Status != "ONGOING" || dstSeries.Title != "LiveLockedTitle" || dstSeries.TitleSort != "LiveLockedSort" ||
			dstSeries.Summary != "LiveLockedSummary" || dstSeries.ReadingDirection != "RIGHT_TO_LEFT" ||
			dstSeries.Publisher != "LiveLockedPub" || dstSeries.AgeRating == nil || *dstSeries.AgeRating != 15 ||
			dstSeries.Language != "zh-CN" || dstSeries.TotalBookCount == nil || *dstSeries.TotalBookCount != 12 ||
			dstSeries.TotalEpisodeCount != nil || dstSeries.ReleaseDate != "2020-01-01" ||
			len(dstSeries.Genres) != 1 || dstSeries.Genres[0] != "LiveGenre" ||
			len(dstSeries.Tags) != 1 || dstSeries.Tags[0] != "LiveTag" ||
			len(dstSeries.Authors) != 1 || dstSeries.Authors[0].Name != "LiveAuthor" ||
			len(dstSeries.AlternateTitles) != 1 || dstSeries.AlternateTitles[0].Title != "LiveAlt" ||
			len(dstSeries.Links) != 1 || dstSeries.Links[0].Label != "live" ||
			len(dstSeries.SharingLabels) != 1 || dstSeries.SharingLabels[0] != "LiveShare" ||
			dstSeries.IsNSFW {
			t.Fatalf("live locked series fields were overwritten: %+v", dstSeries)
		}

		numLive := 2.0
		numRet := 9.0
		dstBook := BookMetadata{
			BookID:          "b-live",
			Title:           "LiveLockedBook",
			TitleLock:       true,
			Summary:         "LiveBookSummary",
			SummaryLock:     true,
			Number:          "2",
			NumberLock:      true,
			NumberSort:      &numLive,
			NumberSortLock:  true,
			ReleaseDate:     "2021-05-01",
			ReleaseDateLock: true,
			ISBN:            "9780000000001",
			ISBNLock:        true,
			Authors:         []Author{{Name: "LiveBookAuthor", Role: "writer"}},
			AuthorsLock:     true,
			Tags:            []string{"LiveBookTag"},
			TagsLock:        true,
			Links:           []Link{{Label: "live", URL: "https://example.test/book-live"}},
			LinksLock:       true,
		}
		srcBook := &RetainedBookMetaSnapshot{
			MatchOrigin:     "manual",
			Title:           "RetBookTitle",
			TitleLock:       true,
			Summary:         "RetBookSummary",
			SummaryLock:     true,
			Number:          "9",
			NumberLock:      true,
			NumberSort:      &numRet,
			NumberSortLock:  true,
			ReleaseDate:     "1998-01-01",
			ReleaseDateLock: true,
			ISBN:            "9789999999999",
			ISBNLock:        true,
			Authors:         []Author{{Name: "RetBookAuthor", Role: "writer"}},
			AuthorsLock:     true,
			Tags:            []string{"RetBookTag"},
			TagsLock:        true,
			Links:           []Link{{Label: "ret", URL: "https://example.test/book-ret"}},
			LinksLock:       true,
			ExplicitEmpty:   bookTitleOverride | bookSummaryOverride | bookNumberOverride | bookReleaseDateOverride | bookISBNOverride | bookAuthorsOverride | bookTagsOverride | bookLinksOverride,
		}
		applyRetainedBookMeta(&dstBook, srcBook, "OldVol.cbz")

		if dstBook.Title != "LiveLockedBook" || dstBook.Summary != "LiveBookSummary" ||
			dstBook.Number != "2" || dstBook.NumberSort == nil || *dstBook.NumberSort != 2.0 ||
			dstBook.ReleaseDate != "2021-05-01" || dstBook.ISBN != "9780000000001" ||
			len(dstBook.Authors) != 1 || dstBook.Authors[0].Name != "LiveBookAuthor" ||
			len(dstBook.Tags) != 1 || dstBook.Tags[0] != "LiveBookTag" ||
			len(dstBook.Links) != 1 || dstBook.Links[0].Label != "live" ||
			dstBook.explicitEmpty != 0 {
			t.Fatalf("live locked book fields were overwritten: %+v", dstBook)
		}
	})

	// Part 2: Merging a second progress-only deletion with a renamed OrigFileName
	// must NOT cause the first deletion's default title to be misclassified as custom.
	t.Run("MergedProgressChangesOrigFileNameDoesNotMisclassifyDefaultTitle", func(t *testing.T) {
		for _, libID := range []string{"lib-merge-1", "lib-merge-2", "lib-merge-live"} {
			if err := store.UpsertLibrary(ctx, Library{ID: libID, Name: libID, RootCID: "r-" + libID, Enabled: true}); err != nil {
				t.Fatal(err)
			}
		}

		// Deletion 1: default title "OrigVol 01" (unlocked) + locked summary + bgm_subject_id=880001.
		seedRetainedTestSeries(t, store, "lib-merge-1", "s-m1", "MergeSeries", "b-m1", "OrigVol 01.cbz", 2001)
		r1aExec(t, store, `
INSERT INTO series_metadata(series_id, title, bgm_subject_id, updated_at)
VALUES('s-m1', 'MergeSeries', 880000, '2026-04-01T10:00:00Z')`)
		r1aExec(t, store, `
INSERT INTO book_metadata(book_id, title, title_lock, summary, summary_lock, bgm_subject_id, match_origin, updated_at)
VALUES('b-m1', 'OrigVol 01', 0, '保留手工简介', 1, 880001, 'manual', '2026-04-01T10:00:00Z')`)
		if err := store.DeleteLibrary(ctx, "lib-merge-1"); err != nil {
			t.Fatalf("DeleteLibrary(lib-merge-1): %v", err)
		}

		// Deletion 2: same book (same parent bgm_subject_id + book bgm_subject_id=880001) with
		// RENAMED filename "RenamedCopy 01.cbz" and progress-only (no manual book_metadata).
		seedRetainedTestSeries(t, store, "lib-merge-2", "s-m2", "MergeSeries", "b-m2", "RenamedCopy 01.cbz", 2002)
		r1aExec(t, store, `
INSERT INTO series_metadata(series_id, title, bgm_subject_id, updated_at)
VALUES('s-m2', 'MergeSeries', 880000, '2026-04-02T10:00:00Z')`)
		r1aExec(t, store, `
INSERT INTO book_metadata(book_id, bgm_subject_id, updated_at)
VALUES('b-m2', 880001, '2026-04-02T10:00:00Z')`)
		r1aExec(t, store, `
INSERT INTO book_read_progress(user_id, book_id, series_id, completed, page, updated_at)
VALUES('admin', 'b-m2', 's-m2', 0, 12, '2026-04-02T10:00:00Z')`)
		if err := store.DeleteLibrary(ctx, "lib-merge-2"); err != nil {
			t.Fatalf("DeleteLibrary(lib-merge-2): %v", err)
		}

		list, err := store.ListRetainedRecords(ctx, "", 0, 50)
		if err != nil {
			t.Fatalf("ListRetainedRecords: %v", err)
		}
		var mergedBook RetainedRecordSummary
		foundMerged := false
		for _, it := range list.Items {
			if it.Record.RecordKind == RetainedKindBook && it.Record.BgmSubjectID == 880001 {
				mergedBook = it
				foundMerged = true
				break
			}
		}
		if !foundMerged {
			t.Fatalf("expected merged book retained record for bgm_subject_id=880001, got %+v", list.Items)
		}
		if mergedBook.Record.OrigFileName != "RenamedCopy 01.cbz" {
			t.Fatalf("merged rec.OrigFileName = %q, want RenamedCopy 01.cbz", mergedBook.Record.OrigFileName)
		}
		if mergedBook.Payload.BookMeta == nil || mergedBook.Payload.BookMeta.OrigFileName != "OrigVol 01.cbz" {
			t.Fatalf("BookMeta.OrigFileName = %+v, want OrigVol 01.cbz", mergedBook.Payload.BookMeta)
		}

		// Restore onto live book with yet another filename "FinalLive 01.cbz".
		seedRetainedTestSeries(t, store, "lib-merge-live", "s-live-m", "MergeSeries", "b-live-m", "FinalLive 01.cbz", 2003)
		if _, err := store.RestoreRetainedRecord(ctx, mergedBook.Record.ID, "b-live-m"); err != nil {
			t.Fatalf("RestoreRetainedRecord(mergedBook): %v", err)
		}
		bm, ok, err := store.BookMetadataByID(ctx, "b-live-m")
		if err != nil || !ok {
			t.Fatalf("BookMetadataByID(b-live-m): ok=%v err=%v", ok, err)
		}
		if bm.Title != "" || bm.TitleLock {
			t.Fatalf("old default title misclassified as custom after merge: title=%q lock=%v, want empty (follows FinalLive 01.cbz)", bm.Title, bm.TitleLock)
		}
		if bm.Summary != "保留手工简介" || !bm.SummaryLock {
			t.Fatalf("locked summary not restored: summary=%q lock=%v", bm.Summary, bm.SummaryLock)
		}
		var page int
		if err := store.DB().QueryRowContext(ctx, `SELECT page FROM book_read_progress WHERE user_id='admin' AND book_id='b-live-m'`).Scan(&page); err != nil || page != 12 {
			t.Fatalf("merged progress page = %d err=%v, want 12", page, err)
		}
	})
}

func TestRetainedRestoreAutoScrapedNSFWPreservesFlagOriginAndHidesFromChild(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)

	if err := store.UpsertLibrary(ctx, Library{ID: "lib-r18-old", Name: "R18Old", RootCID: "r-r18-old", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	// Seed an auto-scraped R18 series (match_origin='auto', is_nsfw=1, nsfw_lock=0) whose
	// scraped title differs from its folder name so CH-21 custom-title capture retains it.
	seedRetainedTestSeries(t, store, "lib-r18-old", "s-r18-old", "秘密漫畫", "b-r18-old", "秘密漫畫 01.cbz", 4096)
	r1aExec(t, store, `
INSERT INTO series_metadata(series_id,bgm_subject_id,title,title_lock,is_nsfw,nsfw_lock,match_origin,scrape_status,scrape_confidence,updated_at)
VALUES('s-r18-old', 551818, '秘密漫画（完整版）', 0, 1, 0, 'auto', 'matched', 0.95, '2026-04-01T10:00:00Z')`)
	r1aExec(t, store, `
INSERT INTO book_metadata(book_id,title,title_lock,bgm_subject_id,bgm_is_nsfw,match_origin,updated_at)
VALUES('b-r18-old', '秘密漫画 第一卷特别版', 0, 551819, 1, 'auto', '2026-04-01T10:00:00Z')`)

	// Also seed an existing manual target test case to prove auto retained restore never clobbers manual bindings.
	seedRetainedTestSeries(t, store, "lib-r18-old", "s-auto-clash", "自動刮削衝突", "b-auto-clash", "clash01.cbz", 2048)
	r1aExec(t, store, `
INSERT INTO series_metadata(series_id,bgm_subject_id,title,title_lock,is_nsfw,nsfw_lock,match_origin,scrape_status,updated_at)
VALUES('s-auto-clash', 771818, '自动刮削冲突（刮削名）', 0, 1, 0, 'auto', 'matched', '2026-04-01T10:00:00Z')`)

	// 1. Delete library (retaining user records).
	if err := store.DeleteLibrary(ctx, "lib-r18-old"); err != nil {
		t.Fatalf("DeleteLibrary(lib-r18-old): %v", err)
	}

	// 2. Re-scan into a new library with CJK-renamed folder ("秘密漫畫" -> "秘密漫画").
	if err := store.UpsertLibrary(ctx, Library{ID: "lib-r18-new", Name: "R18New", RootCID: "r-r18-new", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedRetainedTestSeries(t, store, "lib-r18-new", "s-r18-new", "秘密漫画", "b-r18-new", "秘密漫画 01.cbz", 4096)
	seedRetainedTestSeries(t, store, "lib-r18-new", "s-manual-live", "自动刮削冲突", "b-manual-live", "clash01.cbz", 2048)
	r1aExec(t, store, `
INSERT INTO series_metadata(series_id,ext_source_id,ext_entry_id,title,title_lock,is_nsfw,nsfw_lock,match_origin,scrape_status,updated_at)
VALUES('s-manual-live', 'manual_src', 'manual-entry-1', '手工锁定作品', 1, 0, 1, 'manual', 'matched', '2026-04-02T10:00:00Z')`)

	if err := store.DrainSearchFTSDirty(ctx); err != nil {
		t.Fatalf("DrainSearchFTSDirty: %v", err)
	}

	// 3. Batch-restore matched retained records.
	res, err := store.RestoreMatchedRetainedRecords(ctx)
	if err != nil {
		t.Fatalf("RestoreMatchedRetainedRecords: %v", err)
	}
	if res.RestoredCount < 2 {
		t.Fatalf("RestoredCount = %d, want >= 2 (results=%+v)", res.RestoredCount, res.Results)
	}

	// 4. Restored auto-scraped R18 series MUST keep IsNSFW=true, MatchOrigin="auto", ScrapeStatus=matched.
	adultCtx := WithUserScope(ctx, UserScope{
		UserID:       PrimaryAdminUserID,
		IsAdmin:      true,
		AllLibraries: true,
		AllowNSFW:    true,
		ShowNSFW:     true,
	})
	newSeries, err := store.SeriesByID(adultCtx, "s-r18-new")
	if err != nil {
		t.Fatalf("SeriesByID(adult, s-r18-new): %v", err)
	}
	sm, err := store.SeriesMetadataByID(adultCtx, newSeries)
	if err != nil {
		t.Fatalf("SeriesMetadataByID(s-r18-new): %v", err)
	}
	if !sm.IsNSFW {
		t.Fatalf("restored auto-scraped R18 series lost IsNSFW flag: %+v", sm)
	}
	if sm.NSFWLock {
		t.Fatalf("restored unlocked R18 series unexpectedly set NSFWLock=true: %+v", sm)
	}
	if sm.BgmSubjectID == nil || *sm.BgmSubjectID != 551818 {
		t.Fatalf("restored BgmSubjectID = %v, want 551818", sm.BgmSubjectID)
	}
	if sm.MatchOrigin != "auto" {
		t.Fatalf("restored MatchOrigin = %q, want %q", sm.MatchOrigin, "auto")
	}
	if sm.ScrapeStatus != ScrapeStatusMatched {
		t.Fatalf("restored ScrapeStatus = %q, want %q", sm.ScrapeStatus, ScrapeStatusMatched)
	}

	// 5. Restored R18 series MUST be invisible to UserScope{AllowNSFW: false}, visible to AllowNSFW+ShowNSFW=true.
	childCtx := WithUserScope(ctx, UserScope{
		UserID:       "u-child",
		AllLibraries: true,
		AllowNSFW:    false,
		ShowNSFW:     false,
	})
	if _, childByIDErr := store.SeriesByID(childCtx, "s-r18-new"); !errors.Is(childByIDErr, sql.ErrNoRows) {
		t.Fatalf("SeriesByID(child, s-r18-new) err = %v, want sql.ErrNoRows", childByIDErr)
	}
	childSeries, childTotal, err := store.SeriesPage(childCtx, SeriesQuery{
		LibraryIDs: []string{"lib-r18-new"},
		Size:       50,
	})
	if err != nil {
		t.Fatalf("SeriesPage(child): %v", err)
	}
	for _, s := range childSeries {
		if s.ID == "s-r18-new" {
			t.Fatalf("R18 series %q leaked to UserScope{AllowNSFW: false} (total=%d)", s.ID, childTotal)
		}
	}
	adultSeries, _, err := store.SeriesPage(adultCtx, SeriesQuery{
		LibraryIDs: []string{"lib-r18-new"},
		Size:       50,
	})
	if err != nil {
		t.Fatalf("SeriesPage(adult): %v", err)
	}
	foundForAdult := false
	for _, s := range adultSeries {
		if s.ID == "s-r18-new" {
			foundForAdult = true
		}
	}
	if !foundForAdult {
		t.Fatalf("restored R18 series missing for adult UserScope")
	}

	// 6. Automatic re-scrape MUST succeed (must NOT fail with ErrMetadataChanged due to empty match_origin).
	if _, err := store.UpsertSeriesScrapedMetadata(WithAutomaticMetadata(ctx), newSeries, ScrapedMetadata{
		SubjectID:   551818,
		Title:       "秘密漫画（自动重刮刷新）",
		IsNSFW:      true,
		MatchOrigin: "auto",
	}); err != nil {
		t.Fatalf("automatic re-scrape after retained restore failed (wedged match_origin): %v", err)
	}

	// 7. Sibling book check: auto-scraped book metadata restored onto blank target keeps MatchOrigin="auto"
	//    so UpsertBookScrapedMetadata(WithAutomaticMetadata) succeeds without ErrMetadataChanged.
	bm, foundBM, err := store.BookMetadataByID(ctx, "b-r18-new")
	if err != nil || !foundBM {
		t.Fatalf("BookMetadataByID(b-r18-new): found=%v err=%v", foundBM, err)
	}
	if bm.MatchOrigin != "auto" || !bm.BgmIsNSFW || bm.BgmSubjectID != 551819 {
		t.Fatalf("restored auto book metadata mismatch: %+v", bm)
	}
	if err := store.UpsertBookScrapedMetadata(WithAutomaticMetadata(ctx), "b-r18-new", BookScrapedMetadata{
		BgmSubjectID: 551819,
		BgmIsNSFW:    true,
		Summary:      "自动重刮单册简介",
		MatchOrigin:  "auto",
	}); err != nil {
		t.Fatalf("automatic book re-scrape after retained restore failed: %v", err)
	}

	// 8. Existing manual binding on a live target MUST NOT be overwritten by an auto-scraped retained record.
	manualSeries, err := store.SeriesByID(ctx, "s-manual-live")
	if err != nil {
		t.Fatalf("SeriesByID(s-manual-live): %v", err)
	}
	smManual, err := store.SeriesMetadataByID(ctx, manualSeries)
	if err != nil {
		t.Fatalf("SeriesMetadataByID(s-manual-live): %v", err)
	}
	if smManual.MatchOrigin != "manual" || smManual.ExtEntryID != "manual-entry-1" ||
		(smManual.BgmSubjectID != nil && *smManual.BgmSubjectID != 0) || smManual.IsNSFW || !smManual.NSFWLock {
		t.Fatalf("auto retained restore clobbered existing manual binding: %+v", smManual)
	}
}
