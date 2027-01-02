package database

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/id"
)

func seedVirtualChapterTestSeries(t *testing.T, store *Store) (libID, seriesID string) {
	t.Helper()
	ctx := context.Background()
	libID = "lib-vc"
	seriesID = "ser-vc"
	if err := store.UpsertLibrary(ctx, Library{
		ID: libID, Name: "VC Local", ProviderType: ProviderLocal,
		RootCID: "local:/vc", RootPath: "/vc", Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,3,?,?,'scan1')`,
		seriesID, id.NewTSID(), libID, "cid-vc", "SegmentedManga", "SegmentedManga", now, now); err != nil {
		t.Fatalf("seed series: %v", err)
	}
	for _, b := range []struct {
		id, name string
		num      float64
		size     int64
	}{
		{"b-199", "199.cbz", 199, 1000},
		{"b-pack", "200-202.cbz", 200, 9000},
		{"b-203", "203.cbz", 203, 1200},
	} {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,?,?,'',?,?,?,?,'scan1')`,
			b.id, id.NewTSID(), seriesID, libID, "SegmentedManga/"+b.name, "cid-vc", b.name, b.size, "SegmentedManga/"+b.name, now, b.num, now, now); err != nil {
			t.Fatalf("seed book %s: %v", b.id, err)
		}
	}
	// Seed zip_indexes summary for parent pack (total 7 pages across 3 chapters: 2+3+2).
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO zip_indexes(book_id,version,index_json,page_count,created_at,updated_at) VALUES('b-pack','v1','[]',7,?,?)`, now, now); err != nil {
		t.Fatalf("seed zip_indexes: %v", err)
	}
	return libID, seriesID
}

func TestVirtualChaptersPersistenceProgressAndCrossPackSiblings(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "vc.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	_, seriesID := seedVirtualChapterTestSeries(t, store)

	// 1. ReplaceBookVirtualChapters must NOT bump shelf_revision.catalog.
	revBefore, err := store.CatalogRevision(ctx)
	if err != nil {
		t.Fatalf("CatalogRevision before: %v", err)
	}
	packBook, err := store.BookByID(ctx, "b-pack")
	if err != nil {
		t.Fatalf("BookByID(b-pack): %v", err)
	}
	inputs := []VirtualChapterInput{
		{ChapterIndex: 1, FolderPrefix: "OnePiece/第200话", Title: "第200话", NumberLabel: "200", NumberSort: 200, StartPage: 1, PageCount: 2},
		{ChapterIndex: 2, FolderPrefix: "OnePiece/第201话", Title: "第201话", NumberLabel: "201", NumberSort: 201, StartPage: 3, PageCount: 3},
		{ChapterIndex: 3, FolderPrefix: "OnePiece/第202话", Title: "第202话", NumberLabel: "202", NumberSort: 202, StartPage: 6, PageCount: 2},
	}
	saved, err := store.ReplaceBookVirtualChapters(ctx, packBook, VirtualChaptersStateParsed, inputs)
	if err != nil {
		t.Fatalf("ReplaceBookVirtualChapters: %v", err)
	}
	if len(saved) != 3 {
		t.Fatalf("saved len = %d, want 3", len(saved))
	}
	for _, vc := range saved {
		if !id.IsCanonicalTSID(vc.ID) {
			t.Fatalf("vc.ID = %q, want canonical 13-char TSID", vc.ID)
		}
	}
	revAfter, err := store.CatalogRevision(ctx)
	if err != nil {
		t.Fatalf("CatalogRevision after: %v", err)
	}
	if revAfter != revBefore {
		t.Fatalf("ReplaceBookVirtualChapters bumped catalog revision from %d to %d", revBefore, revAfter)
	}

	// 2. SeedTSIDFloor must advance above book_virtual_chapters IDs without error.
	if err := store.SeedTSIDFloor(ctx); err != nil {
		t.Fatalf("SeedTSIDFloor: %v", err)
	}

	// 3. SaveBookVirtualChaptersIfUnparsed is a no-op once already parsed.
	if _, err := store.SaveBookVirtualChaptersIfUnparsed(ctx, packBook, VirtualChaptersStateSingle, nil); err != nil {
		t.Fatalf("SaveBookVirtualChaptersIfUnparsed: %v", err)
	}
	refreshedPack, err := store.BookByID(ctx, "b-pack")
	if err != nil || refreshedPack.VirtualChaptersState != VirtualChaptersStateParsed || refreshedPack.VirtualChaptersCount != 3 {
		t.Fatalf("SaveBookVirtualChaptersIfUnparsed overwrote parsed state: %+v err=%v", refreshedPack, err)
	}

	// 4. VirtualChapterByID lookup (including case-insensitive TSID).
	vc0, err := store.VirtualChapterByID(ctx, saved[0].ID)
	if err != nil || vc0.Chapter.Title != "第200话" || vc0.Parent.ID != "b-pack" {
		t.Fatalf("VirtualChapterByID = %+v err=%v", vc0, err)
	}

	// 5. Cross-pack seamless sibling navigation:
	//    199.cbz -> 第200话 -> 第201话 -> 第202话 -> 203.cbz (and reverse!).
	b199, _ := store.BookByID(ctx, "b-199")
	b203, _ := store.BookByID(ctx, "b-203")

	n1, err := store.NextBookOrVirtualChapter(ctx, BookOrVirtualChapterTarget{Book: b199})
	if err != nil || n1.VirtualChapter == nil || n1.VirtualChapter.ID != saved[0].ID {
		t.Fatalf("199.cbz next = %+v err=%v, want 第200话 (%s)", n1, err, saved[0].ID)
	}
	n2, err := store.NextBookOrVirtualChapter(ctx, n1)
	if err != nil || n2.VirtualChapter == nil || n2.VirtualChapter.ID != saved[1].ID {
		t.Fatalf("第200话 next = %+v err=%v, want 第201话", n2, err)
	}
	n3, err := store.NextBookOrVirtualChapter(ctx, n2)
	if err != nil || n3.VirtualChapter == nil || n3.VirtualChapter.ID != saved[2].ID {
		t.Fatalf("第201话 next = %+v err=%v, want 第202话", n3, err)
	}
	n4, err := store.NextBookOrVirtualChapter(ctx, n3)
	if err != nil || n4.VirtualChapter != nil || n4.Book.ID != "b-203" {
		t.Fatalf("第202话 next = %+v err=%v, want 203.cbz", n4, err)
	}
	if _, err := store.NextBookOrVirtualChapter(ctx, BookOrVirtualChapterTarget{Book: b203}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("203.cbz next err = %v, want sql.ErrNoRows", err)
	}
	p3, err := store.PreviousBookOrVirtualChapter(ctx, BookOrVirtualChapterTarget{Book: b203})
	if err != nil || p3.VirtualChapter == nil || p3.VirtualChapter.ID != saved[2].ID {
		t.Fatalf("203.cbz prev = %+v err=%v, want 第202话", p3, err)
	}
	p0, err := store.PreviousBookOrVirtualChapter(ctx, n1)
	if err != nil || p0.VirtualChapter != nil || p0.Book.ID != "b-199" {
		t.Fatalf("第200话 prev = %+v err=%v, want 199.cbz", p0, err)
	}

	// 6. Virtual chapter progress writes + parent book aggregate progress + VirtualPackSummaries.
	page1 := 1
	vc1Target, _ := store.VirtualChapterByID(ctx, saved[0].ID)
	res, err := store.UpdateVirtualChapterReadProgressWithResult(ctx, vc1Target, nil, &page1)
	if err != nil || res.Completed || res.ParentCompleted {
		t.Fatalf("chapter 1 page 1 progress = %+v err=%v", res, err)
	}
	parentProg, hasParentProg, err := store.BookReadProgress(ctx, "b-pack")
	if err != nil || !hasParentProg || parentProg.Completed || parentProg.Page == nil || *parentProg.Page != 1 {
		t.Fatalf("parent aggregate progress after ch1 p1 = %+v (has=%v) err=%v", parentProg, hasParentProg, err)
	}

	// Complete chapter 1 (page 2 of 2) -> parent stays in-progress, resume target moves to chapter 2!
	page2 := 2
	res, err = store.UpdateVirtualChapterReadProgressWithResult(ctx, vc1Target, nil, &page2)
	if err != nil || !res.Completed || res.ParentCompleted {
		t.Fatalf("chapter 1 page 2 progress = %+v err=%v", res, err)
	}
	summaries, err := store.VirtualPackSummaries(ctx, []string{"b-pack"})
	if err != nil {
		t.Fatalf("VirtualPackSummaries: %v", err)
	}
	sum := summaries["b-pack"]
	if sum.ChapterCount != 3 || sum.ReadCount != 1 || sum.ResumeChapterID != saved[1].ID {
		t.Fatalf("summary = %+v, want count=3 read=1 resume=%s", sum, saved[1].ID)
	}

	// Force re-parse preserving folder_prefix MUST keep the same vc_id and user reading progress!
	resaved, err := store.ReplaceBookVirtualChapters(ctx, refreshedPack, VirtualChaptersStateParsed, inputs)
	if err != nil {
		t.Fatalf("force re-parse: %v", err)
	}
	if resaved[0].ID != saved[0].ID {
		t.Fatalf("force re-parse did not reuse vc_id for matching folder_prefix: %q != %q", resaved[0].ID, saved[0].ID)
	}
	ch1Prog, hasCh1, err := store.VirtualChapterReadProgress(ctx, saved[0].ID)
	if err != nil || !hasCh1 || !ch1Prog.Completed {
		t.Fatalf("chapter 1 progress lost across force re-parse: %+v has=%v err=%v", ch1Prog, hasCh1, err)
	}

	// Complete remaining chapters 2 and 3 -> parent book becomes completed=true!
	doneTrue := true
	vc2Target, _ := store.VirtualChapterByID(ctx, saved[1].ID)
	vc3Target, _ := store.VirtualChapterByID(ctx, saved[2].ID)
	if _, err := store.UpdateVirtualChapterReadProgressWithResult(ctx, vc2Target, &doneTrue, nil); err != nil {
		t.Fatalf("complete ch2: %v", err)
	}
	res3, err := store.UpdateVirtualChapterReadProgressWithResult(ctx, vc3Target, &doneTrue, nil)
	if err != nil || !res3.ParentCompleted || !res3.ParentNewlyCompleted {
		t.Fatalf("complete ch3 result = %+v err=%v, want ParentCompleted && ParentNewlyCompleted", res3, err)
	}
	parentProg, hasParentProg, _ = store.BookReadProgress(ctx, "b-pack")
	if !hasParentProg || !parentProg.Completed || parentProg.Page == nil || *parentProg.Page != 7 {
		t.Fatalf("parent progress after all chapters done = %+v (has=%v), want completed=true page=7", parentProg, hasParentProg)
	}

	// Monotonic write ordering stale guard on virtual chapter progress.
	writer := "0123456789abcdef0123456789abcdef"
	ordCtx2 := WithBookProgressOrder(ctx, writer, 2)
	if _, err := store.UpdateVirtualChapterReadProgressWithResult(ordCtx2, vc1Target, &doneTrue, nil); err != nil {
		t.Fatalf("ordered seq=2 failed: %v", err)
	}
	ordCtx1 := WithBookProgressOrder(ctx, writer, 1)
	if _, err := store.UpdateVirtualChapterReadProgressWithResult(ordCtx1, vc1Target, &doneTrue, nil); !errors.Is(err, ErrStaleBookProgressWrite) {
		t.Fatalf("stale seq=1 err = %v, want ErrStaleBookProgressWrite", err)
	}

	// 7. Flattened series listing (5 items: 199.cbz, 第200话, 第201话, 第202话, 203.cbz).
	flat, total, err := store.SeriesFlattenedBooksPage(ctx, seriesID, BookQuery{Page: 0, Size: 10})
	if err != nil || total != 5 || len(flat) != 5 {
		t.Fatalf("SeriesFlattenedBooksPage total=%d len=%d err=%v, want 5", total, len(flat), err)
	}
	if flat[0].Book.ID != "b-199" || flat[0].VirtualChapter != nil ||
		flat[1].VirtualChapter == nil || flat[1].VirtualChapter.ID != saved[0].ID ||
		flat[2].VirtualChapter == nil || flat[2].VirtualChapter.ID != saved[1].ID ||
		flat[3].VirtualChapter == nil || flat[3].VirtualChapter.ID != saved[2].ID ||
		flat[4].Book.ID != "b-203" || flat[4].VirtualChapter != nil {
		t.Fatalf("unexpected flattened order: %+v", flat)
	}
	// Filter UNREAD -> only 199.cbz and 203.cbz!
	unreadFlat, unreadTotal, err := store.SeriesFlattenedBooksPage(ctx, seriesID, BookQuery{ReadStatus: []string{"UNREAD"}, Page: 0, Size: 10})
	if err != nil || unreadTotal != 2 || len(unreadFlat) != 2 {
		t.Fatalf("UNREAD flattened = total %d len %d err=%v, want 2", unreadTotal, len(unreadFlat), err)
	}

	// 8. Delete all virtual chapter progresses -> parent book progress cleared!
	for _, target := range []VirtualChapterWithParent{vc1Target, vc2Target, vc3Target} {
		if err := store.DeleteVirtualChapterReadProgress(ctx, target); err != nil {
			t.Fatalf("DeleteVirtualChapterReadProgress(%s): %v", target.Chapter.ID, err)
		}
	}
	if _, has, err := store.BookReadProgress(ctx, "b-pack"); err != nil || has {
		t.Fatalf("parent book progress should be cleared after deleting all chapter progress, got has=%v err=%v", has, err)
	}
}

func TestVirtualChaptersInvalidatedOnFileChangeAndIsolatedByScope(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "vc_scope.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	libID, _ := seedVirtualChapterTestSeries(t, store)
	packBook, _ := store.BookByID(ctx, "b-pack")
	saved, err := store.ReplaceBookVirtualChapters(ctx, packBook, VirtualChaptersStateParsed, []VirtualChapterInput{
		{ChapterIndex: 1, FolderPrefix: "Ch1", Title: "Ch1", NumberLabel: "1", NumberSort: 1, StartPage: 1, PageCount: 2},
		{ChapterIndex: 2, FolderPrefix: "Ch2", Title: "Ch2", NumberLabel: "2", NumberSort: 2, StartPage: 3, PageCount: 2},
	})
	if err != nil || len(saved) != 2 {
		t.Fatalf("ReplaceBookVirtualChapters: %v", err)
	}

	// Restricted sub-user without libID access must get sql.ErrNoRows on VirtualChapterByID.
	restrictedCtx := WithUserScope(ctx, UserScope{
		UserID: "u-restricted", IsAdmin: false, AllLibraries: false, AllowedLibraryIDs: []string{},
	})
	if _, err := store.VirtualChapterByID(restrictedCtx, saved[0].ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("restricted user VirtualChapterByID err=%v, want sql.ErrNoRows", err)
	}

	// MarkSeriesCompleted and DeleteSeriesReadProgress must cascade to virtual_chapter_progress.
	if err := store.MarkSeriesCompleted(ctx, "ser-vc"); err != nil {
		t.Fatalf("MarkSeriesCompleted: %v", err)
	}
	for _, vc := range saved {
		p, ok, err := store.VirtualChapterReadProgress(ctx, vc.ID)
		if err != nil || !ok || !p.Completed {
			t.Fatalf("chapter %s should be completed after MarkSeriesCompleted: %+v ok=%v err=%v", vc.ID, p, ok, err)
		}
	}
	if err := store.DeleteSeriesReadProgress(ctx, "ser-vc"); err != nil {
		t.Fatalf("DeleteSeriesReadProgress: %v", err)
	}
	for _, vc := range saved {
		if _, ok, err := store.VirtualChapterReadProgress(ctx, vc.ID); err != nil || ok {
			t.Fatalf("chapter %s progress should be deleted after DeleteSeriesReadProgress: ok=%v err=%v", vc.ID, ok, err)
		}
	}

	// DeleteUser must clean virtual_chapter_progress and virtual_chapter_progress_write_order.
	subUser, err := store.CreateUser(ctx, CreateUserInput{
		Username: "vc-sub", Password: "strong-pass-123",
		AllLibraries: false, AllowedLibraryIDs: []string{libID}, AllowNSFW: false,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	subCtx := WithUserScope(ctx, UserScope{
		UserID: subUser.ID, Username: subUser.Username, IsAdmin: false,
		AllLibraries: false, AllowedLibraryIDs: []string{libID},
	})
	vc0Sub, err := store.VirtualChapterByID(subCtx, saved[0].ID)
	if err != nil {
		t.Fatalf("sub-user VirtualChapterByID: %v", err)
	}
	p1 := 1
	ordSubCtx := WithBookProgressOrder(subCtx, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", 1)
	if _, err := store.UpdateVirtualChapterReadProgressWithResult(ordSubCtx, vc0Sub, nil, &p1); err != nil {
		t.Fatalf("sub-user virtual progress: %v", err)
	}
	if err := store.DeleteUser(ctx, subUser.ID); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}
	var leftover int
	if err := store.DB().QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM virtual_chapter_progress WHERE user_id=?) + (SELECT COUNT(*) FROM virtual_chapter_progress_write_order WHERE user_id=?)`, subUser.ID, subUser.ID).Scan(&leftover); err != nil || leftover != 0 {
		t.Fatalf("DeleteUser left %d virtual chapter progress rows (err=%v)", leftover, err)
	}

	// CommitScopedRefresh with changed file size must invalidate virtual chapters back to unparsed!
	res, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{
		LibraryID: libID,
		Dirs: []ScopedRefreshDir{{
			ParentCID:    "cid-vc",
			DirName:      "SegmentedManga",
			RelativePath: "SegmentedManga",
			Files: []ScopedRefreshFile{
				{FileID: "SegmentedManga/199.cbz", Name: "199.cbz", Size: 1000, PickCode: "SegmentedManga/199.cbz"},
				{FileID: "SegmentedManga/200-202.cbz", Name: "200-202.cbz", Size: 9999, PickCode: "SegmentedManga/200-202.cbz"},
				{FileID: "SegmentedManga/203.cbz", Name: "203.cbz", Size: 1200, PickCode: "SegmentedManga/203.cbz"},
			},
		}},
	})
	if err != nil || !res.Changed {
		t.Fatalf("CommitScopedRefresh: res=%+v err=%v", res, err)
	}
	updatedPack, err := store.BookByID(ctx, "b-pack")
	if err != nil {
		t.Fatalf("BookByID after refresh: %v", err)
	}
	if updatedPack.VirtualChaptersState != VirtualChaptersStateUnparsed || updatedPack.VirtualChaptersCount != 0 {
		t.Fatalf("file size change must reset virtual chapters to unparsed/0, got state=%q count=%d",
			updatedPack.VirtualChaptersState, updatedPack.VirtualChaptersCount)
	}
	remaining, err := store.ListBookVirtualChapters(ctx, "b-pack")
	if err != nil || len(remaining) != 0 {
		t.Fatalf("stale book_virtual_chapters rows not pruned: len=%d err=%v", len(remaining), err)
	}
}
