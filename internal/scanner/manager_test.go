package scanner

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/testutil/fixturetime"
)

func TestIsComicArchive(t *testing.T) {
	tests := map[string]bool{
		"book.cbz":        true,
		"book.zip":        true,
		"book.cbr":        true,
		"book.RAR":        true,
		"book.part1.rar":  true,
		"book.part01.rar": true,
		"book.part2.rar":  false,
		"book.part10.rar": false,
		"book.r00":        false,
		"book.7z":         false,
		"book.pdf":        true,
		"book.PDF":        true,
		"book.pdf.tmp":    false,
		"book.epub":       true,
		"book.EPUB":       true,
		"book.kepub.epub": true,
		"book.KEPUB.EPUB": true,
		"book.epub.tmp":   false,
	}
	for name, want := range tests {
		if got := isComic(name); got != want {
			t.Fatalf("isComic(%q)=%v want %v", name, got, want)
		}
	}
}

func mustSeriesByCID(t *testing.T, store *database.Store, libraryID, cid string) database.Series {
	t.Helper()
	var sid string
	if err := store.DB().QueryRowContext(context.Background(), `SELECT id FROM series WHERE library_id=? AND cid=?`, libraryID, cid).Scan(&sid); err != nil {
		t.Fatalf("lookup series (%s, %s): %v", libraryID, cid, err)
	}
	s, err := store.SeriesByIDAny(context.Background(), sid, true)
	if err != nil {
		t.Fatalf("SeriesByIDAny(%s): %v", sid, err)
	}
	return s
}

func mustBookByFileID(t *testing.T, store *database.Store, libraryID, fileID string) database.Book {
	t.Helper()
	var bid string
	if err := store.DB().QueryRowContext(context.Background(), `SELECT id FROM books WHERE library_id=? AND file_id=?`, libraryID, fileID).Scan(&bid); err != nil {
		t.Fatalf("lookup book (%s, %s): %v", libraryID, fileID, err)
	}
	b, err := store.BookByID(context.Background(), bid)
	if err != nil {
		t.Fatalf("BookByID(%s): %v", bid, err)
	}
	return b
}

func TestSaveOneShotStripsKEPUBDoubleExtension(t *testing.T) {
	store, library, item := scannerTestStore(t, true)
	manager := &Manager{store: store}
	now := time.Now().UTC()
	files := []oneonefive.File{
		{
			ID: "file-kepub", Name: "Light Novel Vol.1.kepub.epub", Size: 100, PickCode: "p1", SHA1: "s1",
			CreatedAt: now, ModifiedAt: now,
		},
		{
			ID: "file-epub", Name: "Manga Vol.2.EPUB", Size: 200, PickCode: "p2", SHA1: "s2",
			CreatedAt: now, ModifiedAt: now,
		},
	}
	if err := manager.saveOneShots(context.Background(), item, queueDir{
		CID: "parent", Name: "Folder", RelativePath: "Root/Folder", ModifiedAt: now,
	}, files); err != nil {
		t.Fatal(err)
	}
	if err := store.CommitLibraryScan(context.Background(), library.ID, item.runID); err != nil {
		t.Fatal(err)
	}
	s1 := mustSeriesByCID(t, store, library.ID, id.OneShotCID("file-kepub"))
	if !id.IsCanonicalTSID(s1.ID) || s1.ShortID != s1.ID {
		t.Fatalf("expected new series to receive canonical TSID, got id=%q short_id=%q", s1.ID, s1.ShortID)
	}
	if s1.Name != "Light Novel Vol.1" {
		t.Fatalf("kepub series name=%q want %q", s1.Name, "Light Novel Vol.1")
	}
	s2 := mustSeriesByCID(t, store, library.ID, id.OneShotCID("file-epub"))
	if s2.Name != "Manga Vol.2" {
		t.Fatalf("epub series name=%q want %q", s2.Name, "Manga Vol.2")
	}
}

func TestSaveOneShotCreatesOneSeriesPerFile(t *testing.T) {
	store, library, item := scannerTestStore(t, true)
	manager := &Manager{store: store}
	now := time.Now().UTC()
	file := oneonefive.File{
		ID: "file-1", Name: "My Comic.cbz", Size: 42, PickCode: "pick", SHA1: "sha",
		CreatedAt: now.Add(-time.Hour), ModifiedAt: now,
	}
	second := file
	second.ID = "file-2"
	second.PickCode = "pick-2"
	if err := manager.saveOneShots(context.Background(), item, queueDir{
		CID: "parent", Name: "Folder", RelativePath: "Root/Folder", ModifiedAt: now,
	}, []oneonefive.File{file, second}); err != nil {
		t.Fatal(err)
	}

	if err := store.CommitLibraryScan(context.Background(), library.ID, item.runID); err != nil {
		t.Fatal(err)
	}

	series := mustSeriesByCID(t, store, library.ID, id.OneShotCID(file.ID))
	if !series.OneShot || series.Name != "My Comic" ||
		series.RelativePath != "Root/Folder/My Comic.cbz" || series.BooksCount != 1 {
		t.Fatalf("unexpected series: %+v", series)
	}
	book := mustBookByFileID(t, store, library.ID, file.ID)
	if !id.IsCanonicalTSID(book.ID) || book.ShortID != book.ID {
		t.Fatalf("expected new book to receive canonical TSID, got id=%q short_id=%q", book.ID, book.ShortID)
	}
	if book.Name != file.Name || book.ParentCID != "parent" || book.SeriesID != series.ID {
		t.Fatalf("unexpected book: %+v", book)
	}
	secondSeries := mustSeriesByCID(t, store, library.ID, id.OneShotCID(second.ID))
	if secondSeries.Name != series.Name || secondSeries.ID == series.ID {
		t.Fatalf("same-name file was not kept as a distinct series: %+v", secondSeries)
	}
}

func TestModeConversionIsStagedUntilSuccessfulCommit(t *testing.T) {
	store, library, item := scannerTestStore(t, true)
	manager := &Manager{store: store}
	ctx := context.Background()
	now := time.Now().UTC()
	oldSeriesID := id.Series(library.ID, "old-folder")
	oldBookID := id.Book(library.ID, "file-1")
	nowText := now.Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,one_shot,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,0,?,?,?)`,
		oldSeriesID, library.ID, "old-folder", "Old", "Root/Old", nowText, nowText, "old-scan"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(
 id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,
 created_at,updated_at,seen_scan_id
) VALUES(?,?,?,?,?,?,?,?,1,?,?,?)`,
		oldBookID, oldSeriesID, library.ID, "file-1", "old-folder", "My Comic.cbz", 42, "pick",
		nowText, nowText, "old-scan"); err != nil {
		t.Fatal(err)
	}
	collection, err := store.CreateCollection(ctx, "Fixture collection", true, []string{oldSeriesID})
	if err != nil {
		t.Fatal(err)
	}
	readList, err := store.CreateReadList(ctx, "Fixture reading list", "", true, []string{oldBookID})
	if err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO series_metadata(series_id,title,title_lock,updated_at) VALUES(?,'Catalog title',1,?)`, []any{oldSeriesID, nowText}},
		{`INSERT INTO series_tags(series_id,tag) VALUES(?,'fixture')`, []any{oldSeriesID}},
		{`INSERT INTO book_read_progress(user_id,book_id,series_id,page,updated_at)
			VALUES('reader-a',?,?,3,?),('reader-b',?,?,8,?)`, []any{oldBookID, oldSeriesID, nowText, oldBookID, oldSeriesID, nowText}},
		{`INSERT INTO book_read_progress_tombstones(user_id,book_id,series_id,deleted_at)
			VALUES('reader-c',?,?,?)`, []any{oldBookID, oldSeriesID, nowText}},
		{`INSERT INTO book_page_progress(user_id,book_id,series_id,last_loaded_page,max_loaded_page,page_count,updated_at)
			VALUES('reader-a',?,?,3,3,12,?)`, []any{oldBookID, oldSeriesID, nowText}},
		{`INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at)
			VALUES(?,'fixture',12,'[]',?,?)`, []any{oldBookID, nowText, nowText}},
		{`INSERT INTO book_metadata(book_id,title) VALUES(?,'Volume title')`, []any{oldBookID}},
		{`INSERT INTO book_thumbnails(book_id,source_version,path,media_type,width,height,size,created_at,updated_at)
			VALUES(?,'fixture','first.jpg','image/jpeg',10,20,30,?,?)`, []any{oldBookID, nowText, nowText}},
	} {
		if _, err := store.DB().ExecContext(ctx, fixture.sql, fixture.args...); err != nil {
			t.Fatalf("seed scan state: %s: %v", fixture.sql, err)
		}
	}
	file := oneonefive.File{
		ID: "file-1", Name: "My Comic.cbz", Size: 42, PickCode: "pick",
		CreatedAt: now, ModifiedAt: now,
	}
	dir := queueDir{CID: "old-folder", RelativePath: "Root/Old", ModifiedAt: now}
	if err := manager.saveOneShots(ctx, item, dir, []oneonefive.File{file}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SeriesByID(ctx, oldSeriesID); err != nil {
		t.Fatalf("old series changed before commit: %v", err)
	}
	if book, err := store.BookByID(ctx, oldBookID); err != nil || book.SeriesID != oldSeriesID {
		t.Fatalf("old book changed before commit: %+v, %v", book, err)
	}

	if err := manager.discardStaging(item); err != nil {
		t.Fatalf("discardStaging: %v", err)
	}
	if _, err := store.SeriesByID(ctx, oldSeriesID); err != nil {
		t.Fatalf("discard removed old series: %v", err)
	}
	if err := manager.saveOneShots(ctx, item, dir, []oneonefive.File{file}); err != nil {
		t.Fatal(err)
	}
	if err := store.CommitLibraryScan(ctx, library.ID, item.runID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SeriesByID(ctx, oldSeriesID); err != sql.ErrNoRows {
		t.Fatalf("old series remains after conversion: %v", err)
	}
	newSeries := mustSeriesByCID(t, store, library.ID, id.OneShotCID(file.ID))
	if !newSeries.OneShot {
		t.Fatalf("new one-shot series: %+v", newSeries)
	}
	book, err := store.BookByID(ctx, oldBookID)
	if err != nil || book.SeriesID != newSeries.ID || !book.CreatedAt.Equal(now) || book.PageCount != 12 {
		t.Fatalf("converted book = %+v, %v", book, err)
	}
	meta, ok, err := store.BookMetadataByID(ctx, oldBookID)
	if err != nil || !ok || meta.Title != "Volume title" {
		t.Fatalf("converted book metadata = %+v, %t, %v", meta, ok, err)
	}
	seriesMeta, err := store.SeriesMetadataByID(ctx, newSeries)
	if err != nil || seriesMeta.Title != "Catalog title" || !seriesMeta.TitleLock {
		t.Fatalf("converted series metadata = %+v, %v", seriesMeta, err)
	}
	gotCollection, err := store.CollectionByID(ctx, collection.ID)
	if err != nil || len(gotCollection.SeriesIDs) != 1 || gotCollection.SeriesIDs[0] != newSeries.ID {
		t.Fatalf("converted collection = %+v, %v", gotCollection, err)
	}
	gotReadList, err := store.ReadListByID(ctx, readList.ID)
	if err != nil || len(gotReadList.BookIDs) != 1 || gotReadList.BookIDs[0] != oldBookID {
		t.Fatalf("converted reading list = %+v, %v", gotReadList, err)
	}
	for query, want := range map[string]int{
		`SELECT count(*) FROM book_read_progress WHERE series_id=? AND page IN (3,8)`:                 2,
		`SELECT count(*) FROM book_read_progress_tombstones WHERE series_id=? AND user_id='reader-c'`: 1,
		`SELECT count(*) FROM book_page_progress WHERE series_id=? AND max_loaded_page=3`:             1,
		`SELECT count(*) FROM series_tags WHERE series_id=? AND tag='fixture'`:                        1,
	} {
		var count int
		if err := store.DB().QueryRowContext(ctx, query, newSeries.ID).Scan(&count); err != nil || count != want {
			t.Fatalf("%s returned %d, want %d, err=%v", query, count, want, err)
		}
	}
	var cover string
	if err := store.DB().QueryRowContext(ctx, `SELECT path FROM book_thumbnails WHERE book_id=?`, oldBookID).Scan(&cover); err != nil || cover != "first.jpg" {
		t.Fatalf("converted thumbnail = %q, %v", cover, err)
	}
}

func scannerTestStore(t *testing.T, oneShot bool) (*database.Store, database.Library, job) {
	t.Helper()
	store, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	library := database.Library{
		ID: id.Library("root"), Name: "Library", RootCID: "root", Enabled: true, OneShot: oneShot,
	}
	if err := store.UpsertLibrary(context.Background(), library); err != nil {
		t.Fatal(err)
	}
	runID := "scan-run"
	if _, err := store.DB().ExecContext(context.Background(), `
INSERT INTO scan_runs(id,library_id,status,trigger_type,created_at)
VALUES(?,?,'running','test',?)`, runID, library.ID, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	return store, library, job{runID: runID, library: library}
}

func TestMatchesOneshotsDirectoryAndStagesMixedCatalog(t *testing.T) {
	for _, tt := range []struct {
		dir, configured string
		want            bool
	}{
		{"_oneshots", "_oneshots", true},
		{"manga/_ONESHOTS/作者/合集", "_oneshots", true},
		{"manga\\_Oneshots\\nested", "_oneshots", true},
		{"manga/my_oneshots/作者", "_oneshots", false},
		{"manga/_oneshots_extra", "_oneshots", false},
		{"海贼王", "_oneshots", false},
		{"_oneshots", "", false},
		{"", "_oneshots", false},
	} {
		if got := matchesOneshotsDirectory(tt.dir, tt.configured); got != tt.want {
			t.Errorf("matchesOneshotsDirectory(%q,%q)=%t, want %t", tt.dir, tt.configured, got, tt.want)
		}
	}
	store, lib, item := scannerTestStore(t, false)
	manager := &Manager{store: store}
	ctx := t.Context()
	regular := queueDir{CID: "regular", Name: "Regular", RelativePath: "Root/Regular"}
	mixed := queueDir{CID: "mixed", Name: "Author", RelativePath: "Root/_ONESHOTS/Author"}
	scan := func() {
		t.Helper()
		var count counters
		for _, dir := range []queueDir{regular, mixed} {
			files := []oneonefive.File{{ID: dir.CID + "-1", Name: "A.cbz"}, {ID: dir.CID + "-2", Name: "B.cbz"}}
			if err := manager.persistDirComics(ctx, item, dir, files, &count); err != nil {
				t.Fatal(err)
			}
		}
		if err := store.CommitLibraryScan(ctx, lib.ID, item.runID); err != nil {
			t.Fatal(err)
		}
	}
	scan()
	mixedSeries := mustSeriesByCID(t, store, lib.ID, mixed.CID)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,title,is_nsfw,updated_at)
VALUES(?,'Old series title',1,?)`, mixedSeries.ID, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	item.library.OneshotsDirectory = "_oneshots"
	scan()
	wantByCID := map[string]int{
		regular.CID:                     2,
		id.OneShotCID(mixed.CID + "-1"): 1,
		id.OneShotCID(mixed.CID + "-2"): 1,
	}
	for cidVal, volumes := range wantByCID {
		series := mustSeriesByCID(t, store, lib.ID, cidVal)
		if series.BooksCount != volumes || series.EffectiveOneShot() != (volumes == 1) {
			t.Fatalf("mixed series (%s) = %+v", cidVal, series)
		}
		meta, err := store.SeriesMetadataByID(ctx, series)
		if err != nil || meta.IsNSFW != (volumes == 1) || meta.Title != series.Name {
			t.Errorf("mixed series metadata = %+v, %v", meta, err)
		}
	}
}

func TestReadLocalScanFSReturnsOnCancelWhileReadIsBlocked(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	slot := make(chan struct{}, 1)
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	done := make(chan error, 1)
	go func() {
		_, err := readLocalScanFS(ctx, slot, func() (int, error) {
			close(started)
			<-release
			return 1, nil
		})
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("filesystem read did not start")
	}
	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatalf("expected cancellation, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("scanner waited for the blocked filesystem read")
	}
}

func TestScannerCoalescesUnionMembersAndRunsRefreshBeforeUnrelatedScan(t *testing.T) {
	for _, secondStatus := range []string{"success", "failed", "canceled"} {
		t.Run(secondStatus, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			store, _, _ := scannerTestStore(t, false)
			first := scannerLocalLibrary(t, store, "first", true)
			second := scannerLocalLibrary(t, store, "second", true)
			account, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
				WebDAVAccount: database.WebDAVAccount{Name: "Example DAV", BaseURL: "unsupported://example.invalid"},
			}, false)
			if err != nil {
				t.Fatal(err)
			}
			dav := database.Library{ID: "dav", Name: "Fixture library", ProviderType: database.ProviderWebDAV,
				RootCID: "dav", RootPath: "/comics", WebDAVAccountID: account.ID, Enabled: true}
			if err := store.UpsertLibrary(ctx, dav); err != nil {
				t.Fatal(err)
			}
			unrelated := dav
			if secondStatus == "failed" {
				unrelated, second = second, dav
			}
			union, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{first.ID, second.ID})
			if err != nil {
				t.Fatal(err)
			}
			manager := New(store, nil, nil)
			defer manager.Close()
			// Hold the first scan until the full batch (and any queued cancellation) is installed.
			manager.localIOSlot <- struct{}{}
			completed := make(chan string, 10)
			manager.AddCompletionListener(func(_, runID, _, _ string) { completed <- runID })
			runs, alreadyQueued, failed := manager.StartLibraries(ctx, []string{first.ID, second.ID, unrelated.ID}, "manual")
			if len(runs) != 3 || alreadyQueued+failed != 0 {
				t.Fatalf("submission returned %d runs, %d already queued, %d failed", len(runs), alreadyQueued, failed)
			}
			if secondStatus == "canceled" {
				if err := manager.Cancel(ctx, runs[1].ID); err != nil {
					t.Fatal(err)
				}
			}
			<-manager.localIOSlot

			var ordered []database.ScanRun
			for len(ordered) < 4 {
				select {
				case runID := <-completed:
					run, err := manager.Run(ctx, runID)
					if err != nil {
						t.Fatal(err)
					}
					ordered = append(ordered, run)
				case <-ctx.Done():
					t.Fatalf("only %d tasks completed", len(ordered))
				}
			}
			refresh := ordered[2]
			wantBooks := int64(1)
			if secondStatus == "success" {
				wantBooks = 2
			}
			if ordered[0].ID != runs[0].ID || ordered[0].Status != "success" ||
				ordered[1].ID != runs[1].ID || ordered[1].Status != secondStatus ||
				ordered[3].ID != runs[2].ID ||
				refresh.LibraryID == nil || *refresh.LibraryID != union.ID ||
				refresh.TriggerType != "union_refresh" || refresh.Status != "success" ||
				refresh.ProviderType != database.ProviderUnion || refresh.SeriesSeen != 1 || refresh.BooksSeen != wantBooks {
				t.Fatalf("unexpected serial task order or result: %+v", ordered)
			}

			var previousEnd time.Time
			for _, run := range ordered {
				if run.StartedAt != nil {
					start, err := time.Parse(time.RFC3339Nano, *run.StartedAt)
					if err != nil || start.Before(previousEnd) {
						t.Fatalf("overlapping scan jobs: %+v", ordered)
					}
				}
				var err error
				previousEnd, err = time.Parse(time.RFC3339Nano, *run.CompletedAt)
				if err != nil {
					t.Fatal(err)
				}
			}
			all, err := manager.Runs(ctx, 20)
			if err != nil {
				t.Fatal(err)
			}
			var unionRuns, davRuns int
			for _, run := range all {
				if run.TriggerType == "union_refresh" {
					unionRuns++
				}
				if run.LibraryID != nil && *run.LibraryID == dav.ID {
					davRuns++
					if run.ProviderType != database.ProviderWebDAV || run.WebDAVAccountName != account.Name {
						t.Fatalf("WebDAV run source = %+v", run)
					}
				}
			}
			if unionRuns != 1 || davRuns != 1 {
				t.Fatalf("union jobs=%d, WebDAV jobs=%d, runs=%+v", unionRuns, davRuns, all)
			}
		})
	}
}

func TestScannerQueueExceeds64WhileWorkerIsBlocked(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	store, _, _ := scannerTestStore(t, false)
	blocker := scannerLocalLibrary(t, store, "blocker", false)
	lib := scannerLocalLibrary(t, store, "fixture", false)
	var ids []string
	for i := range 70 {
		lib.ID = fmt.Sprintf("library-%02d", i)
		lib.RootCID = lib.ID
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, lib.ID)
	}
	manager := New(store, nil, nil)
	defer manager.Close()
	manager.localIOSlot <- struct{}{}
	if _, err := manager.StartLibrary(ctx, blocker.ID, "manual"); err != nil {
		t.Fatal(err)
	}
	var last database.ScanRun
	for _, id := range ids {
		var err error
		last, err = manager.StartLibrary(ctx, id, "manual")
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := manager.ActiveOrQueuedRunID(ids[len(ids)-1]); got != last.ID {
		t.Fatalf("last queued ID = %q, want %q", got, last.ID)
	}
	<-manager.localIOSlot
	drainCtx, stopDrain := context.WithTimeout(t.Context(), 3*time.Minute)
	defer stopDrain()
	run := waitScannerRun(t, drainCtx, manager, last.ID)
	if run.Status != "success" {
		t.Fatalf("last queued scan = %+v", run)
	}
}

func TestScannerRecoversAndCancelsUnionRefreshRuns(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	store, _, _ := scannerTestStore(t, false)
	member := scannerLocalLibrary(t, store, "member", false)
	union, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{member.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO scan_runs(id,library_id,status,trigger_type,created_at)
VALUES('interrupted',?,'running','union_refresh','2025-01-01'),('old-physical',?,'running','manual','2025-01-01')`,
		union.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	manager := New(store, nil, nil)
	defer manager.Close()
	if run := waitScannerRun(t, ctx, manager, "interrupted"); run.Status != "success" || run.ProviderType != database.ProviderUnion {
		t.Fatalf("recovered union run = %+v", run)
	}
	if run := waitScannerRun(t, ctx, manager, "old-physical"); run.Status != "failed" || !strings.Contains(run.Error, "restarted") {
		t.Fatalf("interrupted physical scan = %+v", run)
	}

	manager.localIOSlot <- struct{}{}
	if _, err := manager.StartLibrary(ctx, member.ID, "pipeline"); err != nil {
		t.Fatal(err)
	}
	run, err := manager.StartUnionRefresh(ctx, union.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.StartUnionRefresh(ctx, union.ID, "pipeline"); !errors.Is(err, ErrAlreadyQueued) {
		t.Fatalf("duplicate union run: %v", err)
	}
	if err := manager.Cancel(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	<-manager.localIOSlot
	if canceled := waitScannerRun(t, ctx, manager, run.ID); canceled.Status != "canceled" || canceled.StartedAt != nil {
		t.Fatalf("canceled queued union run = %+v", canceled)
	}
}

func scannerLocalLibrary(t *testing.T, store *database.Store, libraryID string, withBook bool) database.Library {
	t.Helper()
	root := t.TempDir()
	if withBook {
		work := filepath.Join(root, "Work")
		if err := os.Mkdir(work, 0o755); err != nil {
			t.Fatal(err)
		}
		bookPath := filepath.Join(work, libraryID+".cbz")
		if err := os.WriteFile(bookPath, []byte("directory scan only"), 0o600); err != nil {
			t.Fatal(err)
		}
		fixturetime.ApplyRealisticFileMtime(t, bookPath, 0)
	}
	library := database.Library{ID: libraryID, Name: "Fixture library", ProviderType: database.ProviderLocal,
		RootCID: libraryID, RootPath: root, Enabled: true}
	if err := store.UpsertLibrary(t.Context(), library); err != nil {
		t.Fatal(err)
	}
	return library
}

func waitScannerRun(t *testing.T, ctx context.Context, manager *Manager, runID string) database.ScanRun {
	t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		run, err := manager.Run(ctx, runID)
		if err != nil {
			t.Fatal(err)
		}
		if run.Status != "queued" && run.Status != "running" {
			return run
		}
		select {
		case <-ctx.Done():
			t.Fatalf("scan %s did not finish", runID)
		case <-ticker.C:
		}
	}
}

func TestScannerDiscardsStagingWhenProgressWriteFails(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	store, _, _ := scannerTestStore(t, false)
	library := scannerLocalLibrary(t, store, "member", true)
	manager := New(store, nil, nil)
	defer manager.Close()
	if _, err := store.DB().ExecContext(ctx, `
CREATE TRIGGER fixture_fail_scan_progress BEFORE UPDATE OF current_path ON scan_runs
WHEN NEW.books_seen>0
BEGIN SELECT RAISE(ABORT,'fixture progress write failed'); END`); err != nil {
		t.Fatal(err)
	}
	run, err := manager.StartLibrary(ctx, library.ID, "manual")
	if err != nil {
		t.Fatal(err)
	}
	done := waitScannerRun(t, ctx, manager, run.ID)
	if done.Status != "failed" || !strings.Contains(done.Error, "fixture progress write failed") {
		t.Fatalf("failed scan = %+v", done)
	}
	var stagedSeries, stagedBooks int
	if err := store.DB().QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM scan_series_staging WHERE run_id=?),
 (SELECT count(*) FROM scan_books_staging WHERE run_id=?)`, run.ID, run.ID).Scan(&stagedSeries, &stagedBooks); err != nil {
		t.Fatal(err)
	}
	if stagedSeries != 0 || stagedBooks != 0 {
		t.Fatalf("failed scan left %d staged series and %d staged books", stagedSeries, stagedBooks)
	}
}

func TestScannerSaveScannedSeriesTxDuplicateCIDReusesStagedID(t *testing.T) {
	ctx := t.Context()
	store, _, _ := scannerTestStore(t, false)
	library := scannerLocalLibrary(t, store, "dup-cid-lib", true)
	manager := New(store, nil, nil)
	defer manager.Close()

	runID := "scan_dup_cid_test"
	batchTime := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	now := database.FormatBatchMillis(batchTime)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO scan_runs(id,library_id,status,trigger_type,created_at,started_at)
VALUES(?,?,'running','manual',?,?)`, runID, library.ID, now, now); err != nil {
		t.Fatal(err)
	}

	item := job{runID: runID, library: library, batchTime: batchTime}
	firstID := id.NewTSID()
	secondID := id.NewTSID()
	if firstID == secondID {
		t.Fatalf("expected distinct freshly minted TSIDs, got %q", firstID)
	}

	// Stage the same (run_id, library_id, cid) twice with different freshly minted TSIDs.
	if err := manager.saveScannedSeries(ctx, item, scannedSeries{
		ID:           firstID,
		CID:          "cid-dup",
		Name:         "DupSeries",
		RelativePath: "DupSeries",
		ModifiedAt:   batchTime,
		ParentCID:    "cid-dup",
		Files: []oneonefive.File{
			{ID: "f-dup-1", Name: "01.cbz", Size: 100, ModifiedAt: batchTime},
		},
	}); err != nil {
		t.Fatalf("first saveScannedSeries: %v", err)
	}
	if err := manager.saveScannedSeries(ctx, item, scannedSeries{
		ID:           secondID,
		CID:          "cid-dup",
		Name:         "DupSeries Updated",
		RelativePath: "DupSeries",
		ModifiedAt:   batchTime,
		ParentCID:    "cid-dup",
		Files: []oneonefive.File{
			{ID: "f-dup-1", Name: "01.cbz", Size: 100, ModifiedAt: batchTime},
			{ID: "f-dup-2", Name: "02.cbz", Size: 200, ModifiedAt: batchTime},
		},
	}); err != nil {
		t.Fatalf("second saveScannedSeries: %v", err)
	}

	// CommitLibraryScan must succeed with zero FOREIGN KEY errors and attach both books to the surviving series.
	if err := store.CommitLibraryScan(ctx, library.ID, runID); err != nil {
		t.Fatalf("CommitLibraryScan after duplicate CID staging failed: %v", err)
	}
	seriesList, total, err := store.SeriesPage(ctx, database.SeriesQuery{LibraryIDs: []string{library.ID}, Size: 20})
	if err != nil || total != 1 || len(seriesList) != 1 {
		t.Fatalf("SeriesPage = total=%d len=%d err=%v, want 1", total, len(seriesList), err)
	}
	if seriesList[0].ID != firstID || seriesList[0].Name != "DupSeries Updated" {
		t.Fatalf("committed series = %+v, want ID=%q Name=%q", seriesList[0], firstID, "DupSeries Updated")
	}
	books, bTotal, err := store.BooksPage(ctx, database.BookQuery{SeriesID: seriesList[0].ID, Size: 20})
	if err != nil || bTotal != 2 || len(books) != 2 {
		t.Fatalf("BooksPage = total=%d len=%d err=%v, want 2 books on surviving series", bTotal, len(books), err)
	}
}
