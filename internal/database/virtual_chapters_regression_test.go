package database

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/id"
)

func TestVirtualChaptersUnionRegroupAndInPlaceSeriesSync(t *testing.T) {
	t.Parallel()
	store := openR1AStore(t)
	ctx := t.Context()
	if _, err := store.ClaimAdmin(ctx, "admin-vc-rg", t.Name()+"-admin"); err != nil {
		t.Fatal(err)
	}
	for _, lib := range []Library{
		{ID: "primary", Name: "Primary", RootCID: "primary", Enabled: true},
		{ID: "replica", Name: "Replica", RootCID: "replica", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
		seedRegroupSeries(t, store, lib.ID, "dir", lib.Name+"/Dir", "Single.cbz")
	}
	union, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{"primary", "replica"})
	if err != nil {
		t.Fatal(err)
	}

	// Put primary (winning source) in one_shot mode first so oneShotBook keeps its winning source
	// (archiveChanged=false) while dirBook (from replica) merges into oneShotBook during regroup,
	// exercising both conflicting-destination progress merge AND clean same_archive reverse move!
	r1aExec(t, store, `UPDATE libraries SET one_shot=1 WHERE id='primary'`)
	if _, err := store.RegroupLibraryOneShot(ctx, "primary"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RefreshUnionLibrary(ctx, union.ID); err != nil {
		t.Fatal(err)
	}

	dirBookID := mustBookIDByFileID(t, store, union.ID, "Dir\x00Single.cbz")
	oneShotBookID := mustBookIDByFileID(t, store, union.ID, "Dir/Single.cbz")

	dirBook, err := store.BookByID(ctx, dirBookID)
	if err != nil {
		t.Fatalf("BookByID(dirBook): %v", err)
	}
	oneShotBook, err := store.BookByID(ctx, oneShotBookID)
	if err != nil {
		t.Fatalf("BookByID(oneShotBook): %v", err)
	}
	inputs := []VirtualChapterInput{
		{ChapterIndex: 1, FolderPrefix: "Dir/Ch01", Title: "Ch01", NumberLabel: "1", NumberSort: 1, StartPage: 1, PageCount: 3},
		{ChapterIndex: 2, FolderPrefix: "Dir/Ch02", Title: "Ch02", NumberLabel: "2", NumberSort: 2, StartPage: 4, PageCount: 3},
	}
	dirVCs, err := store.ReplaceBookVirtualChapters(ctx, dirBook, VirtualChaptersStateParsed, inputs)
	if err != nil || len(dirVCs) != 2 {
		t.Fatalf("ReplaceBookVirtualChapters(dirBook): %v", err)
	}
	oneShotVCs, err := store.ReplaceBookVirtualChapters(ctx, oneShotBook, VirtualChaptersStateParsed, inputs)
	if err != nil || len(oneShotVCs) != 2 {
		t.Fatalf("ReplaceBookVirtualChapters(oneShotBook): %v", err)
	}

	// Seed conflicting per-chapter progress: dirBook has newer Ch01, oneShotBook has newer Ch02.
	tOld := "2026-01-01T00:00:00Z"
	tNew := "2026-01-02T00:00:00Z"
	r1aExec(t, store, `
INSERT INTO virtual_chapter_progress(user_id,chapter_id,parent_book_id,page,completed,read_date,updated_at) VALUES
 ('admin',?,?,3,1,?,?),
 ('admin',?,?,1,0,?,?),
 ('admin',?,?,1,0,?,?),
 ('admin',?,?,2,0,?,?)`,
		dirVCs[0].ID, dirBookID, tNew, tNew,
		oneShotVCs[0].ID, oneShotBookID, tOld, tOld,
		dirVCs[1].ID, dirBookID, tOld, tOld,
		oneShotVCs[1].ID, oneShotBookID, tNew, tNew,
	)
	r1aExec(t, store, `
INSERT INTO virtual_chapter_progress_write_order(user_id,chapter_id,writer_id,sequence,updated_at) VALUES
 ('admin',?,'writer-a',5,?)`, dirVCs[0].ID, tNew)

	// Toggle union one_shot -> true (merges dirBook into existing oneShotBook via moveUnionRegroupState).
	enabled := true
	if _, _, res, err := store.UpdateUnionLibraryWithOneShot(ctx, union.ID, nil, nil, nil, &enabled, nil); err != nil || !res.Regrouped {
		t.Fatalf("UpdateUnionLibraryWithOneShot(true): res=%+v err=%v", res, err)
	}
	gotCh1, ok1, err := store.VirtualChapterReadProgress(ctx, oneShotVCs[0].ID)
	if err != nil || !ok1 || !gotCh1.Completed || gotCh1.Page == nil || *gotCh1.Page != 3 {
		t.Fatalf("merged Ch01 progress = %+v ok=%v err=%v, want completed page=3", gotCh1, ok1, err)
	}
	gotCh2, ok2, err := store.VirtualChapterReadProgress(ctx, oneShotVCs[1].ID)
	if err != nil || !ok2 || gotCh2.Completed || gotCh2.Page == nil || *gotCh2.Page != 2 {
		t.Fatalf("merged Ch02 progress = %+v ok=%v err=%v, want in-progress page=2", gotCh2, ok2, err)
	}
	var seq int
	if err := store.DB().QueryRowContext(ctx, `SELECT sequence FROM virtual_chapter_progress_write_order WHERE user_id='admin' AND chapter_id=? AND writer_id='writer-a'`, oneShotVCs[0].ID).Scan(&seq); err != nil || seq != 5 {
		t.Fatalf("merged write_order seq = %d err=%v, want 5", seq, err)
	}

	// Toggle union one_shot true -> false (clean move from oneShotBook to newly recreated dirBookAfter).
	enabled = false
	if _, _, res, err := store.UpdateUnionLibraryWithOneShot(ctx, union.ID, nil, nil, nil, &enabled, nil); err != nil || !res.Regrouped {
		t.Fatalf("UpdateUnionLibraryWithOneShot(false): res=%+v err=%v", res, err)
	}
	dirBookAfterID := mustBookIDByFileID(t, store, union.ID, "Dir\x00Single.cbz")
	dirBookAfter, err := store.BookByID(ctx, dirBookAfterID)
	if err != nil {
		t.Fatalf("BookByID(dirBookAfter): %v", err)
	}
	if dirBookAfter.VirtualChaptersState != VirtualChaptersStateParsed || dirBookAfter.VirtualChaptersCount != 2 {
		t.Fatalf("migrated book virtual state = (%q, %d), want (parsed, 2)", dirBookAfter.VirtualChaptersState, dirBookAfter.VirtualChaptersCount)
	}
	// Clean move must preserve vc_id, series_id, and user progress after old_id cascade delete!
	movedTarget, err := store.VirtualChapterByID(ctx, oneShotVCs[0].ID)
	if err != nil || movedTarget.Parent.ID != dirBookAfterID || movedTarget.Chapter.SeriesID != dirBookAfter.SeriesID {
		t.Fatalf("moved vc target = %+v err=%v, want parent=%s series=%s", movedTarget, err, dirBookAfterID, dirBookAfter.SeriesID)
	}
	afterCh1, okAfter1, err := store.VirtualChapterReadProgress(ctx, oneShotVCs[0].ID)
	if err != nil || !okAfter1 || !afterCh1.Completed {
		t.Fatalf("moved Ch01 progress lost after cascade delete: %+v ok=%v err=%v", afterCh1, okAfter1, err)
	}

	// In-place writeUnionBookChanges series_id update must keep book_virtual_chapters.series_id in sync.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	r1aExec(t, store, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('ser-inplace-target',?,?,'cid-inplace','TargetSeries','TargetSeries',1,?,?,'union')`,
		id.NewTSID(), union.ID, now, now)
	if err := store.WithTx(ctx, func(tx *sql.Tx) error {
		mb := &unionMergedBook{
			ID: dirBookAfterID, ShortID: dirBookAfter.ShortID, FileID: dirBookAfter.FileID,
			Name: dirBookAfter.Name, Size: dirBookAfter.Size, CreatedAt: now,
			ContentUpdatedAt: now, SortCreatedAt: now, SortModifiedAt: now,
		}
		_, err := writeUnionBookChanges(ctx, tx, union.ID, now, []unionBookChange{{
			unionBookRow: unionBookRow{SeriesID: "ser-inplace-target", ParentCID: "cid-inplace", Book: mb},
			update:       true,
		}}, false)
		return err
	}); err != nil {
		t.Fatalf("writeUnionBookChanges in-place series update: %v", err)
	}
	flat, total, err := store.SeriesFlattenedBooksPage(ctx, "ser-inplace-target", BookQuery{Page: 0, Size: 10})
	if err != nil || total != 2 || len(flat) != 2 {
		t.Fatalf("flattened books after in-place union series move = total=%d len=%d err=%v, want 2", total, len(flat), err)
	}
}

func TestVirtualChapterByIDRejectsUnionAliasRedirect(t *testing.T) {
	t.Parallel()
	store := openR1AStore(t)
	ctx := t.Context()
	if err := store.UpsertLibrary(ctx, Library{ID: "phys", Name: "Phys", RootCID: "phys", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedRegroupSeries(t, store, "phys", "work", "Work", "Pack.cbz")
	physBookID := mustBookIDByFileID(t, store, "phys", "work/Pack.cbz")
	physBook, err := store.BookByID(ctx, physBookID)
	if err != nil {
		t.Fatalf("BookByID(phys): %v", err)
	}
	physVCs, err := store.ReplaceBookVirtualChapters(ctx, physBook, VirtualChaptersStateParsed, []VirtualChapterInput{
		{ChapterIndex: 1, FolderPrefix: "Ch1", Title: "Phys Ch1", NumberLabel: "1", NumberSort: 1, StartPage: 1, PageCount: 2},
		{ChapterIndex: 2, FolderPrefix: "Ch2", Title: "Phys Ch2", NumberLabel: "2", NumberSort: 2, StartPage: 3, PageCount: 2},
	})
	if err != nil || len(physVCs) != 2 {
		t.Fatalf("ReplaceBookVirtualChapters(phys): %v", err)
	}

	// Absorb phys into a union library and also parse the union book independently.
	union, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{"phys"})
	if err != nil {
		t.Fatal(err)
	}
	unionBooks, _, err := store.BooksPage(ctx, BookQuery{LibraryIDs: []string{union.ID}, Unpaged: true})
	if err != nil || len(unionBooks) != 1 {
		t.Fatalf("BooksPage(union) len=%d err=%v, want 1", len(unionBooks), err)
	}
	unionBook := unionBooks[0]
	unionBookID := unionBook.ID
	unionVCs, err := store.ReplaceBookVirtualChapters(ctx, unionBook, VirtualChaptersStateParsed, []VirtualChapterInput{
		{ChapterIndex: 1, FolderPrefix: "UCh1", Title: "Union Ch1", NumberLabel: "1", NumberSort: 1, StartPage: 1, PageCount: 4},
		{ChapterIndex: 2, FolderPrefix: "UCh2", Title: "Union Ch2", NumberLabel: "2", NumberSort: 2, StartPage: 5, PageCount: 4},
	})
	if err != nil || len(unionVCs) != 2 {
		t.Fatalf("ReplaceBookVirtualChapters(union): %v", err)
	}

	// Old physical vc_id MUST NOT alias-redirect onto unionBook!
	if _, err := store.VirtualChapterByID(ctx, physVCs[0].ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("VirtualChapterByID(absorbed phys vc_id) err = %v, want sql.ErrNoRows", err)
	}
	// Union book's own vc_id works normally.
	gotUnion, err := store.VirtualChapterByID(ctx, unionVCs[0].ID)
	if err != nil || gotUnion.Parent.ID != unionBookID {
		t.Fatalf("VirtualChapterByID(union vc_id) = %+v err=%v", gotUnion, err)
	}
}

func TestVirtualChapterProgressTombstonesAndParentIncompleteRollback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "vc_tombstone.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	_, seriesID := seedVirtualChapterTestSeries(t, store)
	packBook, err := store.BookByID(ctx, "b-pack")
	if err != nil {
		t.Fatal(err)
	}
	saved, err := store.ReplaceBookVirtualChapters(ctx, packBook, VirtualChaptersStateParsed, []VirtualChapterInput{
		{ChapterIndex: 1, FolderPrefix: "Ch1", Title: "Ch1", NumberLabel: "1", NumberSort: 1, StartPage: 1, PageCount: 2},
		{ChapterIndex: 2, FolderPrefix: "Ch2", Title: "Ch2", NumberLabel: "2", NumberSort: 2, StartPage: 3, PageCount: 3},
		{ChapterIndex: 3, FolderPrefix: "Ch3", Title: "Ch3", NumberLabel: "3", NumberSort: 3, StartPage: 6, PageCount: 2},
	})
	if err != nil || len(saved) != 3 {
		t.Fatalf("ReplaceBookVirtualChapters: %v", err)
	}
	vc1, _ := store.VirtualChapterByID(ctx, saved[0].ID)
	vc2, _ := store.VirtualChapterByID(ctx, saved[1].ID)
	vc3, _ := store.VirtualChapterByID(ctx, saved[2].ID)

	// 1. Single-chapter delete records tombstone while vc2 stays read -> stale replay on vc1 must be rejected!
	done := true
	if _, err := store.UpdateVirtualChapterReadProgressWithResult(ctx, vc1, &done, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateVirtualChapterReadProgressWithResult(ctx, vc2, &done, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteVirtualChapterReadProgress(ctx, vc1); err != nil {
		t.Fatal(err)
	}
	staleTime := time.Now().UTC().Add(-10 * time.Second)
	p1 := 2
	if _, err := store.UpdateVirtualChapterReadProgressWithResult(WithBookProgressClientUpdatedAt(ctx, staleTime), vc1, nil, &p1); !errors.Is(err, ErrStaleBookProgressWrite) {
		t.Fatalf("stale client replay after single-chapter delete err = %v, want ErrStaleBookProgressWrite", err)
	}
	if _, err := store.UpdateVirtualChapterReadProgressWithResult(WithBookProgressBaselineUpdatedAt(ctx, staleTime), vc1, nil, &p1); !errors.Is(err, ErrStaleBookProgressWrite) {
		t.Fatalf("stale baseline replay after single-chapter delete err = %v, want ErrStaleBookProgressWrite", err)
	}
	if _, ok, _ := store.VirtualChapterReadProgress(ctx, vc1.Chapter.ID); ok {
		t.Fatal("stale replay resurrected deleted vc1 progress")
	}

	// 2. Parent book / series delete records tombstones -> stale replay on vc2 must be rejected and NOT clear parent tombstone!
	if err := store.DeleteSeriesReadProgress(ctx, seriesID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateVirtualChapterReadProgressWithResult(WithBookProgressClientUpdatedAt(ctx, staleTime), vc2, nil, &p1); !errors.Is(err, ErrStaleBookProgressWrite) {
		t.Fatalf("stale replay after DeleteSeriesReadProgress err = %v, want ErrStaleBookProgressWrite", err)
	}
	if _, hasParent, _ := store.BookReadProgress(ctx, "b-pack"); hasParent {
		t.Fatal("stale virtual chapter replay resurrected parent book progress")
	}

	// 3. Complete parent pack -> all 3 chapters completed. Then revert parent to completed=false, page=4 (inside Ch2 [3..5]).
	if err := store.UpdateBookReadProgress(ctx, packBook, &done, nil); err != nil {
		t.Fatal(err)
	}
	notDone := false
	absPage4 := 4
	if err := store.UpdateBookReadProgress(ctx, packBook, &notDone, &absPage4); err != nil {
		t.Fatal(err)
	}
	c1, ok1, _ := store.VirtualChapterReadProgress(ctx, vc1.Chapter.ID)
	c2, ok2, _ := store.VirtualChapterReadProgress(ctx, vc2.Chapter.ID)
	_, ok3, _ := store.VirtualChapterReadProgress(ctx, vc3.Chapter.ID)
	if !ok1 || !c1.Completed {
		t.Fatalf("Ch1 should remain completed after parent page=4 rollback, got %+v ok=%v", c1, ok1)
	}
	if !ok2 || c2.Completed || c2.Page == nil || *c2.Page != 2 {
		t.Fatalf("Ch2 should be in-progress at relative page 2, got %+v ok=%v", c2, ok2)
	}
	if ok3 {
		t.Fatal("Ch3 (after parent page=4) should be rolled back to unread")
	}

	// 4. Complete parent pack again (page=7), then revert with completed=false & page=nil -> readCount < chapterCount!
	if err := store.UpdateBookReadProgress(ctx, packBook, &done, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateBookReadProgress(ctx, packBook, &notDone, nil); err != nil {
		t.Fatal(err)
	}
	sums, err := store.VirtualPackSummaries(ctx, []string{"b-pack"})
	if err != nil {
		t.Fatal(err)
	}
	if sums["b-pack"].ReadCount >= sums["b-pack"].ChapterCount {
		t.Fatalf("parent completed=false left all child chapters completed: %+v", sums["b-pack"])
	}
}

func TestVirtualChaptersFlattenedFiltersCJKAndReaderOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "vc_filters.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	libID, seriesID := seedVirtualChapterTestSeries(t, store)
	packBook, _ := store.BookByID(ctx, "b-pack")
	b199, _ := store.BookByID(ctx, "b-199")
	b203, _ := store.BookByID(ctx, "b-203")
	saved, err := store.ReplaceBookVirtualChapters(ctx, packBook, VirtualChaptersStateParsed, []VirtualChapterInput{
		{ChapterIndex: 1, FolderPrefix: "Ch200", Title: "第200话 启航", NumberLabel: "200", NumberSort: 200, StartPage: 1, PageCount: 2},
		{ChapterIndex: 2, FolderPrefix: "Ch201", Title: "第201话 决战", NumberLabel: "201", NumberSort: 201, StartPage: 3, PageCount: 3},
		{ChapterIndex: 3, FolderPrefix: "Ch202", Title: "第202话 终章", NumberLabel: "202", NumberSort: 202, StartPage: 6, PageCount: 2},
	})
	if err != nil || len(saved) != 3 {
		t.Fatalf("ReplaceBookVirtualChapters: %v", err)
	}

	// Reader order must account for preceding parsed pack chapters: 199=1, Ch200=2, Ch201=3, Ch202=4, 203=5.
	if ord, err := store.BookReaderOrder(ctx, b199); err != nil || ord != 1 {
		t.Fatalf("BookReaderOrder(199) = %d err=%v, want 1", ord, err)
	}
	vcTarget, _ := store.VirtualChapterByID(ctx, saved[1].ID)
	if ord, err := store.VirtualChapterReaderOrder(ctx, vcTarget); err != nil || ord != 3 {
		t.Fatalf("VirtualChapterReaderOrder(Ch201) = %d err=%v, want 3", ord, err)
	}
	if ord, err := store.BookReaderOrder(ctx, b203); err != nil || ord != 5 {
		t.Fatalf("BookReaderOrder(203) = %d err=%v, want 5", ord, err)
	}

	// Seed series tags/authors, book_metadata.title for 199.cbz, and a readlist containing b-199.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	r1aExec(t, store, `INSERT INTO series_tags(series_id,tag) VALUES(?,'冒险')`, seriesID)
	r1aExec(t, store, `INSERT INTO series_authors(series_id,name,role) VALUES(?,'尾田荣一郎','writer')`, seriesID)
	r1aExec(t, store, `INSERT INTO book_metadata(book_id,title,updated_at) VALUES('b-199','第199卷 特装版',?)`, now)
	r1aExec(t, store, `INSERT INTO readlists(id,user_id,name,created_at,updated_at) VALUES('rl-vc','admin','VC ReadList',?,?)`, now, now)
	r1aExec(t, store, `INSERT INTO readlist_books(readlist_id,book_id,position) VALUES('rl-vc','b-199',0)`)

	// Traditional Chinese search folds to Simplified chapter title & book_metadata.title!
	items, total, err := store.SeriesFlattenedBooksPage(ctx, seriesID, BookQuery{Search: "決戰", Page: 0, Size: 10})
	if err != nil || total != 1 || len(items) != 1 || items[0].VirtualChapter == nil || items[0].VirtualChapter.ID != saved[1].ID {
		t.Fatalf("CJK search '決戰' = total=%d items=%+v err=%v", total, items, err)
	}
	itemsMeta, totalMeta, err := store.SeriesFlattenedBooksPage(ctx, seriesID, BookQuery{Search: "特裝", Page: 0, Size: 10})
	if err != nil || totalMeta != 1 || len(itemsMeta) != 1 || itemsMeta[0].Book.ID != "b-199" {
		t.Fatalf("book_metadata.title CJK search '特裝' = total=%d items=%+v err=%v", totalMeta, itemsMeta, err)
	}

	// Series-level filters: Tags, Authors, LibraryIDs, OneShot, ReadListIDs, Filter.
	if _, tot, err := store.SeriesFlattenedBooksPage(ctx, seriesID, BookQuery{Tags: []string{"冒險"}, Authors: []string{"尾田榮一郎"}, LibraryIDs: []string{libID}, Size: 10}); err != nil || tot != 5 {
		t.Fatalf("matching tag/author/lib filter total = %d err=%v, want 5", tot, err)
	}
	if _, tot, err := store.SeriesFlattenedBooksPage(ctx, seriesID, BookQuery{Tags: []string{"不存在"}, Size: 10}); err != nil || tot != 0 {
		t.Fatalf("non-matching tag filter total = %d err=%v, want 0", tot, err)
	}
	if _, tot, err := store.SeriesFlattenedBooksPage(ctx, seriesID, BookQuery{LibraryIDs: []string{"other-lib"}, Size: 10}); err != nil || tot != 0 {
		t.Fatalf("non-matching library filter total = %d err=%v, want 0", tot, err)
	}
	oneShotTrue := true
	if _, tot, err := store.SeriesFlattenedBooksPage(ctx, seriesID, BookQuery{OneShot: &oneShotTrue, Size: 10}); err != nil || tot != 0 {
		t.Fatalf("oneshot=true filter total = %d err=%v, want 0", tot, err)
	}
	if rlItems, tot, err := store.SeriesFlattenedBooksPage(ctx, seriesID, BookQuery{ReadListIDs: []string{"rl-vc"}, Size: 10}); err != nil || tot != 1 || rlItems[0].Book.ID != "b-199" {
		t.Fatalf("readlist filter = total=%d items=%+v err=%v", tot, rlItems, err)
	}
	if _, tot, err := store.SeriesFlattenedBooksPage(ctx, seriesID, BookQuery{
		Filter: &FilterNode{AllOf: []FilterNode{
			{Field: "tag", Op: "is", Value: "冒險"},
			{Field: "title", Op: "contains", Value: "啟航"},
		}},
		Size: 10,
	}); err != nil || tot != 1 {
		t.Fatalf("FilterNode tag+title CJK total = %d err=%v, want 1", tot, err)
	}

	// SeriesFlattenedReadProgress matches 5 total, 1 read (b-199), 1 in-progress (Ch201), 3 unread.
	done := true
	if err := store.UpdateBookReadProgress(ctx, b199, &done, nil); err != nil {
		t.Fatal(err)
	}
	p1 := 1
	if _, err := store.UpdateVirtualChapterReadProgressWithResult(ctx, vcTarget, nil, &p1); err != nil {
		t.Fatal(err)
	}
	flatProg, err := store.SeriesFlattenedReadProgress(ctx, seriesID)
	if err != nil {
		t.Fatal(err)
	}
	if flatProg.BooksCount != 5 || flatProg.BooksReadCount != 1 || flatProg.BooksInProgressCount != 1 || flatProg.BooksUnreadCount != 3 {
		t.Fatalf("SeriesFlattenedReadProgress = %+v, want total=5 read=1 inProg=1 unread=3", flatProg)
	}
}

func TestVirtualChaptersScanPruneIndexAndQueryPlan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "vc_prune_plan.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate an older single-column idx_book_virtual_chapters_library and verify reopen upgrades it in place.
	r1aExec(t, store, `DROP INDEX idx_book_virtual_chapters_library;
CREATE INDEX idx_book_virtual_chapters_library ON book_virtual_chapters(library_id);`)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	var idxSQL string
	if err := store.DB().QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='index' AND name='idx_book_virtual_chapters_library'`).Scan(&idxSQL); err != nil {
		t.Fatalf("query upgraded index: %v", err)
	}
	if !strings.Contains(strings.ToLower(idxSQL), "parent_book_id") {
		t.Fatalf("idx_book_virtual_chapters_library was not upgraded to composite (library_id, parent_book_id): %s", idxSQL)
	}

	// Verify EXPLAIN QUERY PLAN for pruneUnparsedVirtualChaptersInLibraryTx uses idx_books_seen_scan + idx_book_virtual_chapters_library.
	rows, err := store.DB().QueryContext(ctx, `
EXPLAIN QUERY PLAN
DELETE FROM book_virtual_chapters
WHERE library_id='lib-1'
  AND parent_book_id IN (
    SELECT b.id FROM books b INDEXED BY idx_books_seen_scan
    WHERE b.library_id='lib-1' AND b.seen_scan_id='scan-2' AND b.virtual_chapters_state='unparsed'
  )`)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN: %v", err)
	}
	defer rows.Close()
	var details []string
	for rows.Next() {
		var idCol, parent, notused int
		var detail string
		if err := rows.Scan(&idCol, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		details = append(details, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(details, "\n")
	if !strings.Contains(joined, "idx_books_seen_scan") || !strings.Contains(joined, "idx_book_virtual_chapters_library") {
		t.Fatalf("unexpected prune query plan (want idx_books_seen_scan + idx_book_virtual_chapters_library):\n%s", joined)
	}
	if strings.Contains(joined, "SCAN books") || strings.Contains(joined, "SCAN book_virtual_chapters") {
		t.Fatalf("prune query plan performed full table SCAN:\n%s", joined)
	}

	// End-to-end CommitLibraryScan check: unchanged pack survives, changed pack's virtual chapters are pruned.
	libID := "lib-scan-vc"
	if err := store.UpsertLibrary(ctx, Library{
		ID: libID, Name: "Scan VC", ProviderType: ProviderLocal, RootCID: "local:/scanvc", RootPath: "/scanvc", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	mod1 := "2026-01-01T00:00:00.000Z"
	stageAndCommit := func(runID string, sizeA, sizeB int64) {
		t.Helper()
		r1aExec(t, store, `INSERT INTO scan_runs(id,library_id,trigger_type,status,created_at,started_at) VALUES(?,?,'manual','running',?,?)`,
			runID, libID, mod1, mod1)
		r1aExec(t, store, `INSERT INTO scan_series_staging(run_id,id,library_id,cid,name,relative_path,one_shot,file_modified_at,created_at,updated_at) VALUES(?,'ser-scan-vc',?,'cid-s','ScanSeries','ScanSeries',0,?,?,?)`,
			runID, libID, mod1, mod1, mod1)
		r1aExec(t, store, `INSERT INTO scan_books_staging(run_id,id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_created_at,file_modified_at,number_sort,created_at,updated_at) VALUES
 (?,'b-keep','ser-scan-vc',?,'ScanSeries/keep.cbz','cid-s','keep.cbz',?,'ScanSeries/keep.cbz','',?,?,1,?,?),
 (?,'b-change','ser-scan-vc',?,'ScanSeries/change.cbz','cid-s','change.cbz',?,'ScanSeries/change.cbz','',?,?,2,?,?)`,
			runID, libID, sizeA, mod1, mod1, mod1, mod1,
			runID, libID, sizeB, mod1, mod1, mod1, mod1)
		if err := store.CommitLibraryScan(ctx, libID, runID); err != nil {
			t.Fatalf("CommitLibraryScan(%s): %v", runID, err)
		}
	}
	stageAndCommit("scan-1", 5000, 6000)
	bKeep, _ := store.BookByID(ctx, "b-keep")
	bChange, _ := store.BookByID(ctx, "b-change")
	vcInputs := []VirtualChapterInput{
		{ChapterIndex: 1, FolderPrefix: "Ch1", Title: "Ch1", NumberLabel: "1", NumberSort: 1, StartPage: 1, PageCount: 2},
		{ChapterIndex: 2, FolderPrefix: "Ch2", Title: "Ch2", NumberLabel: "2", NumberSort: 2, StartPage: 3, PageCount: 2},
	}
	if _, err := store.ReplaceBookVirtualChapters(ctx, bKeep, VirtualChaptersStateParsed, vcInputs); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReplaceBookVirtualChapters(ctx, bChange, VirtualChaptersStateParsed, vcInputs); err != nil {
		t.Fatal(err)
	}

	// 0-change re-scan preserves both packs.
	stageAndCommit("scan-2", 5000, 6000)
	if vcs, _ := store.ListBookVirtualChapters(ctx, "b-keep"); len(vcs) != 2 {
		t.Fatalf("0-change scan dropped b-keep chapters: len=%d", len(vcs))
	}
	if vcs, _ := store.ListBookVirtualChapters(ctx, "b-change"); len(vcs) != 2 {
		t.Fatalf("0-change scan dropped b-change chapters: len=%d", len(vcs))
	}

	// Changing only b-change size prunes ONLY b-change virtual chapters.
	stageAndCommit("scan-3", 5000, 7777)
	if vcs, _ := store.ListBookVirtualChapters(ctx, "b-keep"); len(vcs) != 2 {
		t.Fatalf("unchanged b-keep chapters should survive: len=%d", len(vcs))
	}
	if vcs, _ := store.ListBookVirtualChapters(ctx, "b-change"); len(vcs) != 0 {
		t.Fatalf("changed b-change chapters should be pruned: len=%d", len(vcs))
	}
}
