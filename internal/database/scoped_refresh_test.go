package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/id"
)

func mustSeriesIDByCID(t *testing.T, store *Store, libraryID, cid string) string {
	t.Helper()
	var sid string
	if err := store.DB().QueryRowContext(t.Context(), `SELECT id FROM series WHERE library_id=? AND cid=?`, libraryID, cid).Scan(&sid); err != nil {
		t.Fatalf("lookup series (%s, %s): %v", libraryID, cid, err)
	}
	return sid
}

func mustBookIDByFileID(t *testing.T, store *Store, libraryID, fileID string) string {
	t.Helper()
	var bid string
	if err := store.DB().QueryRowContext(t.Context(), `SELECT id FROM books WHERE library_id=? AND file_id=?`, libraryID, fileID).Scan(&bid); err != nil {
		t.Fatalf("lookup book (%s, %s): %v", libraryID, fileID, err)
	}
	return bid
}

func TestCommitScopedRefreshAddUpdateRemoveNatsortAndIsolation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)
	r1aLibrary(t, store, "lib", true)

	var cleanedRefs []string
	store.SetImportedCoverCleanup(func(_ context.Context, refs []string) {
		cleanedRefs = append(cleanedRefs, refs...)
	})

	t1 := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 2, 10, 12, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)

	// Seed two directories: SeriesA and UnrelatedSeries.
	res, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{
		LibraryID: "lib",
		Dirs: []ScopedRefreshDir{
			{
				ParentCID: "dir-a", DirName: "SeriesA", RelativePath: "Root/SeriesA", ModifiedAt: t1,
				Files: []ScopedRefreshFile{
					{FileID: "fa-10", Name: "Vol10.cbz", Size: 1000, FileCreatedAt: t1, FileModifiedAt: t1},
					{FileID: "fa-1", Name: "Vol1.cbz", Size: 900, FileCreatedAt: t1, FileModifiedAt: t1},
				},
			},
			{
				ParentCID: "dir-other", DirName: "Unrelated", RelativePath: "Root/Unrelated", ModifiedAt: t1,
				Files: []ScopedRefreshFile{
					{FileID: "fo-1", Name: "Keep.cbz", Size: 500, FileCreatedAt: t1, FileModifiedAt: t1},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("initial CommitScopedRefresh: %v", err)
	}
	if !res.Changed || res.SeriesAdded != 2 || res.BooksAdded != 3 {
		t.Fatalf("unexpected initial result: %+v", res)
	}

	// Verify natsort order: Vol1 -> 1, Vol10 -> 2.
	seriesAID := mustSeriesIDByCID(t, store, "lib", "dir-a")
	otherSeriesID := mustSeriesIDByCID(t, store, "lib", "dir-other")
	books, _, err := store.BooksPage(ctx, BookQuery{SeriesID: seriesAID, Size: 20})
	if err != nil || len(books) != 2 || books[0].Name != "Vol1.cbz" || books[0].NumberSort != 1 || books[1].Name != "Vol10.cbz" || books[1].NumberSort != 2 {
		t.Fatalf("initial books = %+v err=%v", books, err)
	}

	// Re-running identical refresh for SeriesA must be a zero-mutation no-op (no shelf_revision bump).
	revBefore, err := store.shelfRevision(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	noopRes, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{
		LibraryID: "lib",
		Dirs: []ScopedRefreshDir{
			{
				ParentCID: "dir-a", DirName: "SeriesA", RelativePath: "Root/SeriesA", ModifiedAt: t1,
				Files: []ScopedRefreshFile{
					{FileID: "fa-1", Name: "Vol1.cbz", Size: 900, FileCreatedAt: t1, FileModifiedAt: t1},
					{FileID: "fa-10", Name: "Vol10.cbz", Size: 1000, FileCreatedAt: t1, FileModifiedAt: t1},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("noop CommitScopedRefresh: %v", err)
	}
	revAfter, err := store.shelfRevision(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if noopRes.Changed || revBefore != revAfter {
		t.Fatalf("noop refresh mutated catalog: res=%+v rev %+v -> %+v", noopRes, revBefore, revAfter)
	}

	// Add Vol2.cbz to SeriesA only -> Vol1(1), Vol2(2), Vol10(3), rollups updated, Unrelated untouched.
	addRes, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{
		LibraryID: "lib",
		Dirs: []ScopedRefreshDir{
			{
				ParentCID: "dir-a", DirName: "SeriesA", RelativePath: "Root/SeriesA", ModifiedAt: t2,
				Files: []ScopedRefreshFile{
					{FileID: "fa-10", Name: "Vol10.cbz", Size: 1000, FileCreatedAt: t1, FileModifiedAt: t1},
					{FileID: "fa-2", Name: "Vol2.cbz", Size: 950, FileCreatedAt: t2, FileModifiedAt: t2},
					{FileID: "fa-1", Name: "Vol1.cbz", Size: 900, FileCreatedAt: t1, FileModifiedAt: t1},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("add Vol2 CommitScopedRefresh: %v", err)
	}
	if !addRes.Changed || addRes.BooksAdded != 1 || addRes.BooksUpdated != 1 || !slices.Equal(addRes.AffectedSeriesIDs, []string{seriesAID}) {
		t.Fatalf("unexpected addRes: %+v", addRes)
	}
	books, _, err = store.BooksPage(ctx, BookQuery{SeriesID: seriesAID, Size: 20})
	if err != nil || len(books) != 3 || books[0].Name != "Vol1.cbz" || books[1].Name != "Vol2.cbz" || books[2].Name != "Vol10.cbz" || books[2].NumberSort != 3 {
		t.Fatalf("natsorted books = %+v err=%v", books, err)
	}
	var booksCount int
	var latestMod, sortMod string
	if err := store.DB().QueryRowContext(ctx, `SELECT books_count, coalesce(latest_book_modified_at,''), sort_modified_at FROM series WHERE id=?`, seriesAID).Scan(&booksCount, &latestMod, &sortMod); err != nil {
		t.Fatal(err)
	}
	if booksCount != 3 || latestMod != FormatBatchMillis(t2) || !strings.HasSuffix(sortMod, "|"+FormatBatchMillis(t2)) || len(sortMod) != 49 {
		t.Fatalf("rollups mismatch: count=%d latestMod=%q sortMod=%q", booksCount, latestMod, sortMod)
	}

	// Attach imported cover candidates to SeriesA and its book, then delete SeriesA via empty Files.
	seriesRef := strings.Repeat("a", 64) + ".png"
	bookRef := strings.Repeat("b", 64) + ".png"
	if err := store.UpsertSeriesCoverCandidates(ctx, []SeriesCoverCandidate{{
		SeriesID: seriesAID, SourceID: "ext", CoverKind: CoverKindImportedFile, CoverRef: seriesRef,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertBookCoverCandidates(ctx, []BookCoverCandidate{{
		BookID: mustBookIDByFileID(t, store, "lib", "fa-1"), SourceID: "ext", CoverKind: CoverKindImportedFile, CoverRef: bookRef,
	}}); err != nil {
		t.Fatal(err)
	}

	delRes, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{
		LibraryID: "lib",
		Dirs: []ScopedRefreshDir{
			{ParentCID: "dir-a", DirName: "SeriesA", RelativePath: "Root/SeriesA", ModifiedAt: t3, Files: nil},
		},
	})
	if err != nil {
		t.Fatalf("delete SeriesA CommitScopedRefresh: %v", err)
	}
	if !delRes.Changed || delRes.BooksRemoved != 3 || delRes.SeriesRemoved != 1 {
		t.Fatalf("unexpected delRes: %+v", delRes)
	}
	if !slices.Contains(cleanedRefs, seriesRef) || !slices.Contains(cleanedRefs, bookRef) {
		t.Fatalf("expected imported cover cleanup refs %q and %q, got %v", seriesRef, bookRef, cleanedRefs)
	}
	// Unrelated series must remain completely intact!
	otherSeries, err := store.SeriesByID(ctx, otherSeriesID)
	if err != nil || otherSeries.BooksCount != 1 {
		t.Fatalf("unrelated series damaged: %+v err=%v", otherSeries, err)
	}
}

func TestCommitScopedRefreshOneShotAndOneshotsDirectory(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)
	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib-os", Name: "Mixed", RootCID: "root-os", Enabled: true, OneshotsDirectory: "Oneshots",
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 4, 1, 8, 0, 0, 0, time.UTC)
	res, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{
		LibraryID:           "lib-os",
		ExpectedOneShot:     false,
		ExpectedOneshotsDir: "Oneshots",
		Dirs: []ScopedRefreshDir{
			{
				ParentCID: "cid-os", DirName: "Oneshots", RelativePath: "Mixed/Oneshots", ModifiedAt: now,
				Files: []ScopedRefreshFile{
					{FileID: "f1", Name: "Short Alpha.cbz", Size: 100, FileModifiedAt: now},
					{FileID: "f2", Name: "Short Beta.kepub.epub", Size: 200, FileModifiedAt: now},
				},
			},
			{
				ParentCID: "cid-normal", DirName: "NormalSeries", RelativePath: "Mixed/NormalSeries", ModifiedAt: now,
				Files: []ScopedRefreshFile{
					{FileID: "f3", Name: "Vol01.cbz", Size: 300, FileModifiedAt: now},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("CommitScopedRefresh: %v", err)
	}
	if res.SeriesAdded != 3 || res.BooksAdded != 3 {
		t.Fatalf("expected 3 series (2 oneshots + 1 normal), got %+v", res)
	}
	s1, err := store.SeriesByID(ctx, mustSeriesIDByCID(t, store, "lib-os", id.OneShotCID("f1")))
	if err != nil || !s1.OneShot || s1.CID != "file:f1" || s1.Name != "Short Alpha" || s1.RelativePath != "Mixed/Oneshots/Short Alpha.cbz" {
		t.Fatalf("unexpected oneshot s1: %+v err=%v", s1, err)
	}
	s2, err := store.SeriesByID(ctx, mustSeriesIDByCID(t, store, "lib-os", id.OneShotCID("f2")))
	if err != nil || !s2.OneShot || s2.CID != "file:f2" || s2.Name != "Short Beta" {
		t.Fatalf("unexpected oneshot s2: %+v err=%v", s2, err)
	}
	s3, err := store.SeriesByID(ctx, mustSeriesIDByCID(t, store, "lib-os", "cid-normal"))
	if err != nil || s3.OneShot || s3.CID != "cid-normal" {
		t.Fatalf("unexpected normal series s3: %+v err=%v", s3, err)
	}
}

func TestCommitScopedRefreshCrossDirectoryMovePreservesStateAndRollups(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)
	r1aLibrary(t, store, "lib", true)

	t1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	if _, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{
		LibraryID: "lib",
		Dirs: []ScopedRefreshDir{
			{
				ParentCID: "dir-partial", DirName: "Partial", RelativePath: "Root/Partial", ModifiedAt: t1,
				Files: []ScopedRefreshFile{
					{FileID: "fid-stay", Name: "01.cbz", Size: 100, FileCreatedAt: t1, FileModifiedAt: t1},
					{FileID: "fid-move-1", Name: "02.cbz", Size: 200, FileCreatedAt: t2, FileModifiedAt: t2},
				},
			},
			{
				ParentCID: "dir-whole", DirName: "WholeOld", RelativePath: "Root/WholeOld", ModifiedAt: t1,
				Files: []ScopedRefreshFile{
					{FileID: "fid-move-all", Name: "01.cbz", Size: 300, FileCreatedAt: t1, FileModifiedAt: t1},
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	partialSeriesID := mustSeriesIDByCID(t, store, "lib", "dir-partial")
	wholeOldSeriesID := mustSeriesIDByCID(t, store, "lib", "dir-whole")
	movedBook1 := mustBookIDByFileID(t, store, "lib", "fid-move-1")
	movedBookAll := mustBookIDByFileID(t, store, "lib", "fid-move-all")

	// Seed reading progress, NSFW metadata, password binding, and series metadata.
	r1aExec(t, store, `INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,updated_at) VALUES('admin',?,?,1,15,'2026-03-01T00:00:00Z')`, movedBook1, partialSeriesID)
	r1aExec(t, store, `INSERT INTO archive_passwords(id,password,created_at,updated_at) VALUES('pw1','secret-pw','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`)
	r1aExec(t, store, `INSERT INTO archive_password_bindings(book_id,password_id,series_id,library_id,parent_cid,created_at,updated_at) VALUES(?,'pw1',?,'lib','dir-partial','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, movedBook1, partialSeriesID)
	r1aExec(t, store, `INSERT INTO series_metadata(series_id,title,is_nsfw,updated_at) VALUES(?,'Partial NSFW',1,'2026-01-01T00:00:00Z')`, partialSeriesID)
	r1aExec(t, store, `INSERT INTO series_metadata(series_id,title,summary,genres_json,updated_at) VALUES(?,'Whole Carried Title','Carried Summary','["Action"]','2026-01-01T00:00:00Z')`, wholeOldSeriesID)
	r1aExec(t, store, `INSERT INTO series_genres(series_id,genre) VALUES(?,'Action')`, wholeOldSeriesID)

	revBefore, err := store.shelfRevision(ctx, true)
	if err != nil {
		t.Fatal(err)
	}

	// Move fid-move-1 into dir-dest-1 (partial move from dir-partial) and fid-move-all into dir-dest-2 (full move from dir-whole),
	// passing ONLY the new destination directories!
	moveRes, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{
		LibraryID: "lib",
		Dirs: []ScopedRefreshDir{
			{
				ParentCID: "dir-dest-1", DirName: "Dest1", RelativePath: "Root/Dest1", ModifiedAt: t2,
				Files: []ScopedRefreshFile{
					{FileID: "fid-move-1", Name: "02.cbz", Size: 200, FileCreatedAt: t2, FileModifiedAt: t2},
				},
			},
			{
				ParentCID: "dir-dest-2", DirName: "Dest2", RelativePath: "Root/Dest2", ModifiedAt: t2,
				Files: []ScopedRefreshFile{
					{FileID: "fid-move-all", Name: "01.cbz", Size: 300, FileCreatedAt: t1, FileModifiedAt: t1},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("move CommitScopedRefresh: %v", err)
	}
	if moveRes.BooksMoved != 2 || moveRes.SeriesRemoved != 1 {
		t.Fatalf("unexpected moveRes: %+v", moveRes)
	}
	revAfter, err := store.shelfRevision(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if revAfter.progress <= revBefore.progress || revAfter.catalog <= revBefore.catalog {
		t.Fatalf("expected both catalog and progress revisions bumped: %+v -> %+v", revBefore, revAfter)
	}

	dest1SeriesID := mustSeriesIDByCID(t, store, "lib", "dir-dest-1")
	dest2SeriesID := mustSeriesIDByCID(t, store, "lib", "dir-dest-2")

	// Check moved book progress & password binding updated to dest1SeriesID / dir-dest-1.
	var progSeries, pwSeries, pwParent string
	if err := store.DB().QueryRowContext(ctx, `SELECT series_id FROM book_read_progress WHERE book_id=?`, movedBook1).Scan(&progSeries); err != nil || progSeries != dest1SeriesID {
		t.Fatalf("progress series_id = %q want %q err=%v", progSeries, dest1SeriesID, err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT series_id,parent_cid FROM archive_password_bindings WHERE book_id=?`, movedBook1).Scan(&pwSeries, &pwParent); err != nil || pwSeries != dest1SeriesID || pwParent != "dir-dest-1" {
		t.Fatalf("password binding = %q/%q err=%v", pwSeries, pwParent, err)
	}
	// Check NSFW propagated conservatively to dest1SeriesID.
	dest1Meta, err := store.SeriesMetadataByID(ctx, Series{ID: dest1SeriesID, Name: "Dest1"})
	if err != nil || !dest1Meta.IsNSFW {
		t.Fatalf("NSFW not preserved on partial move: %+v err=%v", dest1Meta, err)
	}
	// Check old partial series survived with recomputed rollup (books_count=1, latest_book_modified_at=t1).
	var oldCount int
	var oldLatestMod string
	if err := store.DB().QueryRowContext(ctx, `SELECT books_count, coalesce(latest_book_modified_at,'') FROM series WHERE id=?`, partialSeriesID).Scan(&oldCount, &oldLatestMod); err != nil {
		t.Fatal(err)
	}
	if oldCount != 1 || oldLatestMod != FormatBatchMillis(t1) {
		t.Fatalf("old partial series rollup not recomputed: count=%d latestMod=%q", oldCount, oldLatestMod)
	}
	// Check unambiguous full move carried series_metadata + genres onto dest2SeriesID and deleted wholeOldSeriesID.
	dest2Meta, err := store.SeriesMetadataByID(ctx, Series{ID: dest2SeriesID, Name: "Dest2"})
	if err != nil || dest2Meta.Title != "Whole Carried Title" || !slices.Equal(dest2Meta.Genres, []string{"Action"}) {
		t.Fatalf("unambiguous successor metadata not carried: %+v err=%v", dest2Meta, err)
	}
	var oldWholeExists int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM series WHERE id=?`, wholeOldSeriesID).Scan(&oldWholeExists); err != nil || oldWholeExists != 0 {
		t.Fatalf("empty old series was not deleted: count=%d err=%v", oldWholeExists, err)
	}
	// AffectedUnionKeys must include both old and new paths so parent union stays consistent.
	for _, wantKey := range []string{"Partial", "WholeOld", "Dest1", "Dest2"} {
		if !slices.Contains(moveRes.AffectedUnionKeys, wantKey) {
			t.Fatalf("AffectedUnionKeys missing %q: %v", wantKey, moveRes.AffectedUnionKeys)
		}
	}
	_ = movedBookAll
}

func TestCommitScopedRefreshPreconditionGuards(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)
	r1aLibrary(t, store, "vis", true)
	r1aLibrary(t, store, "hid", false)
	union, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{"vis"})
	if err != nil {
		t.Fatal(err)
	}

	dir := []ScopedRefreshDir{{ParentCID: "c1", DirName: "S", RelativePath: "Root/S"}}
	if _, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{LibraryID: "hid", Dirs: dir}); !errors.Is(err, ErrScopedRefreshLibraryHidden) {
		t.Fatalf("hidden err = %v, want ErrScopedRefreshLibraryHidden", err)
	}
	if _, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{LibraryID: union.ID, Dirs: dir}); !errors.Is(err, ErrScopedRefreshUnionNotAllowed) {
		t.Fatalf("union err = %v, want ErrScopedRefreshUnionNotAllowed", err)
	}
	if _, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{LibraryID: "vis", ExpectedOneShot: true, Dirs: dir}); !errors.Is(err, ErrScopedRefreshRuleChanged) {
		t.Fatalf("rule mismatch err = %v, want ErrScopedRefreshRuleChanged", err)
	}

	r1aExec(t, store, `INSERT INTO scan_runs(id,library_id,status,trigger_type,created_at) VALUES('run-1','vis','running','manual','2026-01-01T00:00:00Z')`)
	if _, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{LibraryID: "vis", Dirs: dir}); !errors.Is(err, ErrScopedRefreshScanActive) {
		t.Fatalf("active scan err = %v, want ErrScopedRefreshScanActive", err)
	}
}

func TestExternalIngestLogsRingBuffer200AndSanitization(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)

	for i := 1; i <= 215; i++ {
		if err := store.UpsertExternalIngestLog(ctx, ExternalIngestLog{
			IngestID:     fmt.Sprintf("ing_%03d", i),
			Source:       "clouddrive2",
			LibraryID:    "lib-1",
			LibraryName:  "Manga",
			ProviderType: Provider115,
			Action:       "refresh",
			PathsSummary: SanitizeIngestPathsSummary([]string{"/mnt/private/host/SeriesA", "SeriesB/Vol01.cbz"}),
			Status:       "success",
			BooksAdded:   i,
			Error:        "failed https://api.example.test/download?token=secret-token-value from 10.0.0.5",
		}); err != nil {
			t.Fatalf("UpsertExternalIngestLog(%d): %v", i, err)
		}
	}

	logs, err := store.ListExternalIngestLogs(ctx, 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) != 200 {
		t.Fatalf("ring buffer kept %d rows, want exactly 200", len(logs))
	}
	if logs[0].IngestID != "ing_215" || logs[199].IngestID != "ing_016" {
		t.Fatalf("unexpected ring bounds: newest=%s oldest=%s", logs[0].IngestID, logs[199].IngestID)
	}
	if strings.Contains(logs[0].PathsSummary, "/mnt/private") {
		t.Fatalf("PathsSummary leaked absolute host path: %q", logs[0].PathsSummary)
	}
	if strings.Contains(logs[0].Error, "secret-token-value") || strings.Contains(logs[0].Error, "10.0.0.5") {
		t.Fatalf("Error leaked sensitive token or private IP: %q", logs[0].Error)
	}
}

func TestExternalIngestLogsCancelActiveTransitionsOnlyActiveAndSanitizesReason(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)

	seed := []ExternalIngestLog{
		{IngestID: "ing_queued", Status: "queued"},
		{IngestID: "ing_running", Status: "running"},
		{IngestID: "ing_retrying", Status: "retrying"},
		{IngestID: "ing_waiting", Status: "waiting_scan"},
		{IngestID: "ing_success", Status: "success", CompletedAt: "2026-01-01T00:00:00Z"},
		{IngestID: "ing_partial", Status: "partial", Error: "partial note", CompletedAt: "2026-01-01T00:00:01Z"},
		{IngestID: "ing_failed", Status: "failed", Error: "boom", CompletedAt: "2026-01-01T00:00:02Z"},
		{IngestID: "ing_canceled", Status: "canceled", Error: "prior cancel", CompletedAt: "2026-01-01T00:00:03Z"},
	}
	for _, item := range seed {
		if err := store.UpsertExternalIngestLog(ctx, item); err != nil {
			t.Fatalf("seed %s: %v", item.IngestID, err)
		}
	}

	n, err := store.CancelActiveExternalIngestLogs(ctx, "service restarted https://u:pass@10.0.0.9/secret")
	if err != nil {
		t.Fatalf("CancelActiveExternalIngestLogs: %v", err)
	}
	if n != 4 {
		t.Fatalf("affected = %d, want 4", n)
	}

	for _, id := range []string{"ing_queued", "ing_running", "ing_retrying", "ing_waiting"} {
		got, err := store.GetExternalIngestLog(ctx, id)
		if err != nil {
			t.Fatalf("GetExternalIngestLog(%s): %v", id, err)
		}
		if got.Status != "canceled" || got.CompletedAt == "" {
			t.Fatalf("%s not transitioned to terminal canceled: %+v", id, got)
		}
		if !strings.Contains(got.Error, "service restarted") || strings.Contains(got.Error, "u:pass") || strings.Contains(got.Error, "10.0.0.9") {
			t.Fatalf("%s error not properly sanitized: %q", id, got.Error)
		}
	}

	// Terminal entries must remain untouched.
	for _, want := range seed[4:] {
		got, err := store.GetExternalIngestLog(ctx, want.IngestID)
		if err != nil {
			t.Fatalf("GetExternalIngestLog(%s): %v", want.IngestID, err)
		}
		if got.Status != want.Status || got.Error != want.Error || got.CompletedAt != want.CompletedAt {
			t.Fatalf("terminal entry %s mutated: got %+v want %+v", want.IngestID, got, want)
		}
	}

	// Calling a second time is a zero-row no-op.
	if n2, err := store.CancelActiveExternalIngestLogs(ctx, "again"); err != nil || n2 != 0 {
		t.Fatalf("second CancelActiveExternalIngestLogs = (%d, %v), want (0, nil)", n2, err)
	}
}

func TestCommitScopedRefreshCrossDirectoryMoveEmitsBothOldAndNewUnionKeys(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)

	if err := store.UpsertLibrary(ctx, Library{
		ID: "phys_move", Name: "PhysMove", ProviderType: ProviderLocal,
		RootCID: "local:/mnt/phys", RootPath: "/mnt/phys", Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}
	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	if _, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{
		LibraryID: "phys_move",
		Dirs: []ScopedRefreshDir{
			{
				ParentCID: "cid_old", DirName: "OldDir", RelativePath: "PhysMove/OldDir", ModifiedAt: t0,
				Files: []ScopedRefreshFile{{FileID: "fid_moved", Name: "Vol01.cbz", Size: 4096, FileModifiedAt: t0}},
			},
			{
				ParentCID: "cid_new", DirName: "NewDir", RelativePath: "PhysMove/NewDir", ModifiedAt: t0,
				Files: []ScopedRefreshFile{{FileID: "fid_stay", Name: "Vol02.cbz", Size: 4096, FileModifiedAt: t0}},
			},
		},
	}); err != nil {
		t.Fatalf("seed CommitScopedRefresh: %v", err)
	}
	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionMove", true, []string{"phys_move"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}

	// Single-sided scoped refresh targeting ONLY NewDir (OldDir is NOT in targetParentCIDs):
	// fid_moved moves from OldDir -> NewDir, leaving OldDir empty.
	res, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{
		LibraryID: "phys_move",
		Dirs: []ScopedRefreshDir{
			{
				ParentCID: "cid_new", DirName: "NewDir", RelativePath: "PhysMove/NewDir", ModifiedAt: t0.Add(time.Minute),
				Files: []ScopedRefreshFile{
					{FileID: "fid_moved", Name: "Vol01.cbz", Size: 4096, FileModifiedAt: t0},
					{FileID: "fid_stay", Name: "Vol02.cbz", Size: 4096, FileModifiedAt: t0},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("single-sided move CommitScopedRefresh: %v", err)
	}
	if !res.Changed || res.BooksMoved != 1 || res.SeriesRemoved != 1 {
		t.Fatalf("unexpected move result: %+v", res)
	}
	wantOld := NormalizeUnionSeriesPath("PhysMove/OldDir")
	wantNew := NormalizeUnionSeriesPath("PhysMove/NewDir")
	if !slices.Contains(res.AffectedUnionKeys, wantOld) || !slices.Contains(res.AffectedUnionKeys, wantNew) {
		t.Fatalf("AffectedUnionKeys = %v, must contain both old=%q and new=%q", res.AffectedUnionKeys, wantOld, wantNew)
	}

	if _, err := store.RefreshUnionSeriesKeys(ctx, unionLib.ID, res.AffectedUnionKeys); err != nil {
		t.Fatalf("RefreshUnionSeriesKeys: %v", err)
	}
	uSeries, _, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: []string{unionLib.ID}, Unpaged: true})
	if err != nil {
		t.Fatalf("SeriesPage(union): %v", err)
	}
	if len(uSeries) != 1 || uSeries[0].Name != "NewDir" || uSeries[0].BooksCount != 2 {
		t.Fatalf("union series after scoped refresh = %+v, want single NewDir(books=2) with zero zombie OldDir", uSeries)
	}
}

func TestCommitScopedRefreshRejectsUnsupportedProvidersFailClosed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)

	gdAcct, err := store.UpsertGDriveAccount(ctx, GDriveAccountSecret{
		GDriveAccount: GDriveAccount{Name: "GD", AuthMode: GDriveAuthModeTokenJSON},
		TokenJSON:     `{"access_token":"tok"}`,
	}, false)
	if err != nil {
		t.Fatalf("UpsertGDriveAccount: %v", err)
	}
	rmAcct, err := store.UpsertRemoteAccount(ctx, RemoteAccount{
		Name: "MA", Kind: RemoteAccountKindMangaAlpha, BaseURL: "https://ma.example.invalid",
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount(ma): %v", err)
	}
	suwAcct, err := store.UpsertRemoteAccount(ctx, RemoteAccount{
		Name: "SUW", Kind: RemoteAccountKindSuwayomi, BaseURL: "https://suw.example.invalid",
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount(suw): %v", err)
	}

	for _, lib := range []Library{
		{ID: "loc_crypt", Name: "CryptLoc", ProviderType: ProviderLocal, RootCID: "local:/c", RootPath: "/c", Enabled: true},
		{ID: "gd_lib", Name: "GDLib", ProviderType: ProviderGDrive, GDriveAccountID: gdAcct.ID, RootCID: "gdrive:" + gdAcct.ID + ":/", RootPath: "/", Enabled: true},
		{ID: "rma_lib", Name: "RMALib", ProviderType: ProviderRemoteMA, RemoteAccountID: rmAcct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + rmAcct.ID + ":L1", Enabled: true},
		{ID: "suw_lib", Name: "SuwLib", ProviderType: ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatalf("UpsertLibrary(%s): %v", lib.ID, err)
		}
	}
	if err := store.UpdateLibraryCryptSecret(ctx, "loc_crypt", LibraryCryptSecret{Enabled: true, Password: "pw"}, false); err != nil {
		t.Fatalf("UpdateLibraryCryptSecret: %v", err)
	}

	dir := []ScopedRefreshDir{{ParentCID: "p1", DirName: "S1", RelativePath: "Root/S1"}}
	for _, libID := range []string{"loc_crypt", "gd_lib", "rma_lib", "suw_lib"} {
		if _, err := store.CommitScopedRefresh(ctx, ScopedRefreshRequest{LibraryID: libID, Dirs: dir}); !errors.Is(err, ErrScopedRefreshUnsupportedProvider) {
			t.Fatalf("CommitScopedRefresh(%s) err = %v, want ErrScopedRefreshUnsupportedProvider", libID, err)
		}
	}
}
