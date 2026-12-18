package database

import (
	"context"
	"database/sql"
	"errors"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/id"
)

const regroupTestTime = "2026-01-03T00:00:00Z"

func seedRegroupSeries(t *testing.T, store *Store, library, cid, dir string, names ...string) (string, []string) {
	t.Helper()
	seriesID := id.Series(library, cid)
	r1aExec(t, store, `
INSERT INTO series(id,library_id,cid,name,relative_path,file_modified_at,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,'2026-01-01T00:00:00Z',?,?,'scan')`, seriesID, library, cid, path.Base(dir), dir, regroupTestTime, regroupTestTime)
	bookIDs := make([]string, 0, len(names))
	for i, name := range names {
		fileID := cid + "/" + name
		bookID := id.Book(library, fileID)
		bookIDs = append(bookIDs, bookID)
		r1aExec(t, store, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_created_at,file_modified_at,number_sort,
 created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,100,'pick','sha','2026-01-02T00:00:00Z',?,?,?,?,'scan')`,
			bookID, seriesID, library, fileID, cid, name, regroupTestTime, i+1, regroupTestTime, regroupTestTime)
	}
	return seriesID, bookIDs
}

func seedRegroupState(t *testing.T, store *Store, bookID, seriesID, version string) {
	t.Helper()
	for _, record := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,updated_at) VALUES('admin',?,?,0,3,'time')`, []any{bookID, seriesID}},
		{`INSERT INTO book_read_progress_tombstones(user_id,book_id,series_id,deleted_at) VALUES('reader',?,?,'time')`, []any{bookID, seriesID}},
		{`INSERT INTO book_page_progress(user_id,book_id,series_id,last_loaded_page,max_loaded_page,page_count,updated_at) VALUES('reader',?,?,4,8,9,'time')`, []any{bookID, seriesID}},
		{`INSERT INTO book_download_stats(book_id,series_id,bytes,duration_ns,samples,updated_at) VALUES(?,?,123,456,2,'time')`, []any{bookID, seriesID}},
		{`INSERT OR IGNORE INTO archive_passwords(id,password,created_at,updated_at) VALUES('test-key','fixture-only','time','time')`, nil},
		{`INSERT INTO archive_password_bindings(book_id,password_id,series_id,library_id,parent_cid,created_at,updated_at)
 SELECT id,'test-key',series_id,library_id,parent_cid,'time','time' FROM books WHERE id=?`, []any{bookID}},
		{`INSERT INTO book_metadata(book_id,title,title_lock,custom_cover_path,comicinfo_version,updated_at) VALUES(?,'Volume',1,'fixture.jpg',?,'time')`, []any{bookID, version}},
		{`INSERT INTO book_source_bindings(book_id,source_id,entry_id,updated_at) VALUES(?,'catalog','volume','time')`, []any{bookID}},
		{`INSERT INTO book_cover_candidates(book_id,source_id,cover_kind,cover_ref,updated_at) VALUES(?,'catalog','imported_file','volume-cover','time')`, []any{bookID}},
		{`INSERT INTO book_thumbnails(book_id,source_version,path,media_type,width,height,size,created_at,updated_at)
 VALUES(?,?,'book.jpg','image/jpeg',1,1,1,'time','time')`, []any{bookID, version}},
		{`INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at) VALUES(?,?,9,'[]','time','time')`, []any{bookID, version}},
		{`INSERT INTO readlists(id,user_id,name,created_at,updated_at) VALUES('list','reader','List','time','time')`, nil},
		{`INSERT INTO readlist_books(readlist_id,book_id,position) VALUES('list',?,23)`, []any{bookID}},
		{`INSERT INTO series_metadata(series_id,title,title_lock,match_origin,updated_at) VALUES(?,'Series',1,'manual','time')`, []any{seriesID}},
		{`INSERT INTO series_genres(series_id,genre) VALUES(?,'Mystery')`, []any{seriesID}},
		{`INSERT INTO series_tags(series_id,tag) VALUES(?,'Tag')`, []any{seriesID}},
		{`INSERT INTO series_authors(series_id,name,role) VALUES(?,'Author','writer')`, []any{seriesID}},
		{`INSERT INTO series_source_bindings(series_id,source_id,entry_id,updated_at) VALUES(?,'catalog','work','time')`, []any{seriesID}},
		{`INSERT INTO series_cover_candidates(series_id,source_id,cover_kind,cover_ref,updated_at) VALUES(?,'catalog','imported_file','series-cover','time')`, []any{seriesID}},
		{`INSERT INTO collections(id,user_id,name,created_at,updated_at) VALUES('collection','reader','Collection','time','time')`, nil},
		{`INSERT INTO collection_series(collection_id,series_id,position) VALUES('collection',?,17)`, []any{seriesID}},
		{`INSERT INTO series_thumbnails(series_id,source_book_id,source_version,path,media_type,width,height,size,created_at,updated_at)
 VALUES(?,?,?,'series.jpg','image/jpeg',1,1,1,'time','time')`, []any{seriesID, bookID, version}},
		{`UPDATE books SET number_sort_override=7.5 WHERE id=?`, []any{bookID}},
		{`UPDATE series SET one_shot_override=1 WHERE id=?`, []any{seriesID}},
		{`INSERT INTO bangumi_tracker_records(user_id,bgm_subject_id,series_id,updated_at) VALUES('reader',42,?,'time')`, []any{seriesID}},
		{`INSERT INTO maintenance_runs(id,operation,target_type,target_id,series_id,book_id,status,created_at)
VALUES('series-run','index','series',?,?,NULL,'success','time'),('book-run','index','book',?,?,?,'success','time')`, []any{seriesID, seriesID, bookID, seriesID, bookID}},
	} {
		if _, err := store.DB().ExecContext(t.Context(), record.query, record.args...); err != nil {
			t.Fatalf("seed %q: %v", record.query, err)
		}
	}
}

func assertRegroupState(t *testing.T, store *Store, bookID, seriesID, parentCID, version string) {
	t.Helper()
	for _, check := range []struct {
		query string
		args  []any
	}{
		{`SELECT 1 FROM book_read_progress WHERE book_id=? AND series_id=? AND user_id='admin' AND page=3`, []any{bookID, seriesID}},
		{`SELECT 1 FROM book_read_progress_tombstones WHERE book_id=? AND series_id=? AND user_id='reader'`, []any{bookID, seriesID}},
		{`SELECT 1 FROM book_page_progress WHERE book_id=? AND series_id=? AND user_id='reader' AND max_loaded_page=8`, []any{bookID, seriesID}},
		{`SELECT 1 FROM book_download_stats WHERE book_id=? AND series_id=? AND bytes=123`, []any{bookID, seriesID}},
		{`SELECT 1 FROM archive_password_bindings WHERE book_id=? AND series_id=? AND parent_cid=? AND password_id='test-key'`, []any{bookID, seriesID, parentCID}},
		{`SELECT 1 FROM books WHERE id=? AND series_id=? AND number_sort_override=7.5`, []any{bookID, seriesID}},
		{`SELECT 1 FROM book_metadata WHERE book_id=? AND comicinfo_version=? AND title='Volume' AND title_lock=1 AND custom_cover_path='fixture.jpg'`, []any{bookID, version}},
		{`SELECT 1 FROM book_source_bindings WHERE book_id=? AND entry_id='volume'`, []any{bookID}},
		{`SELECT 1 FROM book_cover_candidates WHERE book_id=? AND cover_ref='volume-cover'`, []any{bookID}},
		{`SELECT 1 FROM book_thumbnails WHERE book_id=? AND source_version=? AND path='book.jpg'`, []any{bookID, version}},
		{`SELECT 1 FROM zip_indexes WHERE book_id=? AND version=? AND page_count=9`, []any{bookID, version}},
		{`SELECT 1 FROM readlist_books WHERE book_id=? AND readlist_id='list' AND position=23`, []any{bookID}},
		{`SELECT 1 FROM series_metadata WHERE series_id=? AND title='Series' AND title_lock=1 AND match_origin='manual'`, []any{seriesID}},
		{`SELECT 1 FROM series_genres WHERE series_id=? AND genre='Mystery'`, []any{seriesID}},
		{`SELECT 1 FROM series_tags WHERE series_id=? AND tag='Tag'`, []any{seriesID}},
		{`SELECT 1 FROM series_authors WHERE series_id=? AND name='Author' AND role='writer'`, []any{seriesID}},
		{`SELECT 1 FROM series_source_bindings WHERE series_id=? AND entry_id='work'`, []any{seriesID}},
		{`SELECT 1 FROM series_cover_candidates WHERE series_id=? AND cover_ref='series-cover'`, []any{seriesID}},
		{`SELECT 1 FROM collection_series WHERE series_id=? AND collection_id='collection' AND position=17`, []any{seriesID}},
		{`SELECT 1 FROM series_thumbnails WHERE series_id=? AND source_book_id=? AND source_version=? AND path='series.jpg'`, []any{seriesID, bookID, version}},
		{`SELECT 1 FROM series WHERE id=? AND one_shot_override=1`, []any{seriesID}},
		{`SELECT 1 FROM bangumi_tracker_records WHERE series_id=? AND user_id='reader' AND bgm_subject_id=42`, []any{seriesID}},
		{`SELECT 1 FROM maintenance_runs WHERE id='series-run' AND target_id=? AND series_id=?`, []any{seriesID, seriesID}},
		{`SELECT 1 FROM maintenance_runs WHERE id='book-run' AND target_id=? AND book_id=? AND series_id=?`, []any{bookID, bookID, seriesID}},
	} {
		var found int
		if err := store.DB().QueryRowContext(t.Context(), check.query, check.args...).Scan(&found); err != nil || found != 1 {
			t.Errorf("state check %q with %q: %v", check.query, check.args, err)
		}
	}
}

func TestRegroupLibraryOneShotRoundTrip(t *testing.T) {
	t.Parallel()
	store := openR1AStore(t)
	ctx := t.Context()
	lib := Library{ID: "regroup", Name: "Root", RootCID: "root", Enabled: true}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}
	empty, err := store.RegroupLibraryOneShot(ctx, lib.ID)
	if err != nil || empty != (RegroupResult{}) {
		t.Fatalf("empty regroup = %+v, %v", empty, err)
	}
	single, books := seedRegroupSeries(t, store, lib.ID, "single", "Root/Special/Short", "Story.cbz")
	multiple, volumes := seedRegroupSeries(t, store, lib.ID, "multiple", "Root/Special/Volumes", "Vol 10.cbz", "Vol 2.cbz")
	unaffected, _ := seedRegroupSeries(t, store, lib.ID, "other", "Root/Special Edition", "Other.cbz")
	seedRegroupState(t, store, books[0], single, "fixture-version")
	r1aExec(t, store, `INSERT INTO series_metadata(series_id,is_nsfw,updated_at) VALUES(?,1,'time')`, multiple)

	setting := " sPeCiAl "
	_, result, err := store.UpdatePhysicalLibrary(ctx, lib.ID, nil, nil, nil, &setting)
	if err != nil || result != (RegroupResult{Regrouped: true, MovedBooks: 3}) {
		t.Fatalf("regroup = %+v, %v", result, err)
	}
	oneShotID := mustSeriesIDByCID(t, store, lib.ID, id.OneShotCID("single/Story.cbz"))
	assertRegroupState(t, store, books[0], oneShotID, "single", "fixture-version")
	var title, relative, lastModified string
	var oneShot bool
	var count int
	wantSortMod := "2026-01-03T00:00:00.000Z|2026-01-03T00:00:00.000Z"
	if err := store.DB().QueryRow(`SELECT name,relative_path,one_shot,books_count,sort_modified_at FROM series WHERE id=?`,
		oneShotID).Scan(&title, &relative, &oneShot, &count, &lastModified); err != nil || title != "Story" ||
		relative != "Root/Special/Short/Story.cbz" || !oneShot || count != 1 || lastModified != wantSortMod {
		t.Fatalf("single series = %q %q %t %d %q, %v", title, relative, oneShot, count, lastModified, err)
	}
	if err := store.DB().QueryRow(`SELECT count(*) FROM series s JOIN series_metadata sm ON sm.series_id=s.id
WHERE s.library_id=? AND s.one_shot=1 AND sm.is_nsfw=1`, lib.ID).Scan(&count); err != nil || count != 2 {
		t.Fatalf("NSFW classification on split = %d, %v", count, err)
	}
	again, err := store.RegroupLibraryOneShot(ctx, lib.ID)
	if err != nil || !again.Regrouped || again.MovedBooks != 0 {
		t.Fatalf("idempotent regroup = %+v, %v", again, err)
	}

	setting = ""
	_, result, err = store.UpdatePhysicalLibrary(ctx, lib.ID, nil, nil, nil, &setting)
	if err != nil || result.MovedBooks != 3 {
		t.Fatalf("regroup back = %+v, %v", result, err)
	}
	singleAfter := mustSeriesIDByCID(t, store, lib.ID, "single")
	multipleAfter := mustSeriesIDByCID(t, store, lib.ID, "multiple")
	assertRegroupState(t, store, books[0], singleAfter, "single", "fixture-version")
	rows, err := store.DB().Query(`SELECT id FROM books WHERE series_id=? ORDER BY number_sort`, multipleAfter)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ordered []string
	for rows.Next() {
		var bid string
		if err := rows.Scan(&bid); err != nil {
			t.Fatal(err)
		}
		ordered = append(ordered, bid)
	}
	if err := rows.Err(); err != nil || !slices.Equal(ordered, []string{volumes[1], volumes[0]}) {
		t.Fatalf("natural volume order = %v, %v", ordered, err)
	}
	var dirModified string
	if err := store.DB().QueryRow(`SELECT file_modified_at FROM series WHERE id=?`, unaffected).Scan(&dirModified); err != nil ||
		dirModified != "2026-01-01T00:00:00Z" {
		t.Fatalf("unchanged directory date = %q, %v", dirModified, err)
	}
}

func TestRegroupLibraryOneShotLegacyAndRollback(t *testing.T) {
	t.Parallel()
	store := openR1AStore(t)
	ctx := t.Context()
	lib := Library{ID: "legacy", Name: "Root", RootCID: "root", Enabled: true}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}
	seriesID, books := seedRegroupSeries(t, store, lib.ID, "root", "Root", "One.cbz", "Two.cbz")
	r1aExec(t, store, `UPDATE books SET parent_cid='' WHERE id=?`, books[1])
	enabled := true
	_, result, err := store.UpdatePhysicalLibrary(ctx, lib.ID, nil, nil, &enabled, nil)
	if err != nil || result != (RegroupResult{NeedsRescan: true}) {
		t.Fatalf("legacy regroup = %+v, %v", result, err)
	}
	var count int
	if err := store.DB().QueryRow(`SELECT count(*) FROM books WHERE series_id=?`, seriesID).Scan(&count); err != nil || count != 2 {
		t.Fatalf("incomplete legacy catalog changed: count=%d, %v", count, err)
	}
	r1aExec(t, store, `UPDATE books SET parent_cid='root' WHERE id=?`, books[1])
	r1aExec(t, store, `CREATE TRIGGER stop_regroup BEFORE UPDATE OF series_id ON books BEGIN SELECT RAISE(ABORT,'fixture failure'); END`)
	enabled = false
	directory := "Any"
	if _, _, err := store.UpdatePhysicalLibrary(ctx, lib.ID, nil, nil, &enabled, &directory); err != nil {
		t.Fatal(err)
	}
	enabled = true
	if _, _, err := store.UpdatePhysicalLibrary(ctx, lib.ID, nil, nil, &enabled, nil); err == nil {
		t.Fatal("regroup with failing write succeeded")
	}
	config, err := store.LibraryBasic(ctx, lib.ID)
	if err != nil || config.OneShot {
		t.Fatalf("failed regroup committed the setting: %+v, %v", config, err)
	}
	if err := store.DB().QueryRow(`SELECT count(*) FROM series WHERE library_id=?`, lib.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("failed regroup inserted series: %d, %v", count, err)
	}
	r1aExec(t, store, `DROP TRIGGER stop_regroup`)
	if _, result, err := store.UpdatePhysicalLibrary(ctx, lib.ID, nil, nil, &enabled, nil); err != nil || result.MovedBooks != 2 {
		t.Fatalf("retry regroup = %+v, %v", result, err)
	}
}

func TestUnionRegroupMovesCatalogStateByStablePhysicalBook(t *testing.T) {
	t.Parallel()
	store := openR1AStore(t)
	ctx := t.Context()
	for _, lib := range []Library{
		{ID: "primary", Name: "Primary", RootCID: "primary", Enabled: true, OneshotsDirectory: "Short"},
		{ID: "replica", Name: "Replica", RootCID: "replica", Enabled: true, OneshotsDirectory: "SHORT"},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
		seedRegroupSeries(t, store, lib.ID, "dir", lib.Name+"/Dir", "Single.cbz")
	}
	lib, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{"primary", "replica"})
	if err != nil || lib.OneShot || lib.OneshotsDirectory != "Short" {
		t.Fatalf("create union = %+v, %v", lib, err)
	}
	dirSeries := mustSeriesIDByCID(t, store, lib.ID, "Dir")
	dirFile := "Dir\x00Single.cbz"
	oneShotFile := "Dir/Single.cbz"
	dirBook := mustBookIDByFileID(t, store, lib.ID, dirFile)
	const versionTail = ":zip:100:sha:" + regroupTestTime
	seedRegroupState(t, store, dirBook, dirSeries, dirFile+versionTail)
	var collected []string
	store.SetImportedCoverCleanup(func(_ context.Context, refs []string) {
		collected = append(collected, refs...)
	})
	enabled := true
	setting := "Other"
	r1aExec(t, store, `INSERT INTO scan_runs(id,library_id,status,trigger_type,created_at) VALUES('busy','replica','queued','manual','time')`)
	if _, _, _, err := store.UpdateUnionLibraryWithOneShot(ctx, lib.ID, nil, nil, nil, &enabled, &setting); !errors.Is(err, ErrLibraryScanActive) {
		t.Fatalf("queued member scan allowed regroup: %v", err)
	}
	r1aExec(t, store, `DELETE FROM scan_runs WHERE id='busy'`)
	updated, _, result, err := store.UpdateUnionLibraryWithOneShot(ctx, lib.ID, nil, nil, nil, &enabled, &setting)
	if err != nil || !updated.OneShot || updated.OneshotsDirectory != "Other" ||
		result != (RegroupResult{Regrouped: true, MovedBooks: 2}) {
		t.Fatalf("union regroup = %+v, %+v, %v", updated, result, err)
	}
	singleSeries := mustSeriesIDByCID(t, store, lib.ID, id.OneShotCID(oneShotFile))
	singleBook := mustBookIDByFileID(t, store, lib.ID, oneShotFile)
	assertRegroupState(t, store, singleBook, singleSeries, id.OneShotCID(oneShotFile), oneShotFile+versionTail)
	if _, err := store.BookByIDAny(ctx, dirBook); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("old book remains: %v", err)
	}
	if len(collected) != 0 {
		t.Fatalf("cover cleanup received migrated references %v", collected)
	}

	enabled = false
	updated, _, result, err = store.UpdateUnionLibraryWithOneShot(ctx, lib.ID, nil, nil, nil, &enabled, nil)
	if err != nil || updated.OneShot || result.MovedBooks != 2 {
		t.Fatalf("reverse union regroup = %+v, %+v, %v", updated, result, err)
	}
	dirSeriesAfter := mustSeriesIDByCID(t, store, lib.ID, "Dir")
	dirBookAfter := mustBookIDByFileID(t, store, lib.ID, dirFile)
	assertRegroupState(t, store, dirBookAfter, dirSeriesAfter, "Dir", dirFile+versionTail)
	if len(collected) != 0 {
		t.Fatalf("cover cleanup received migrated references %v", collected)
	}
}

func TestCommitLibraryScanRejectsStaleOneShotShape(t *testing.T) {
	t.Parallel()
	store := openR1AStore(t)
	ctx := t.Context()
	if err := store.UpsertLibrary(ctx, Library{ID: "lib", RootCID: "root", Enabled: true, OneshotsDirectory: "Short"}); err != nil {
		t.Fatal(err)
	}
	r1aExec(t, store, `
INSERT INTO scan_runs(id,library_id,status,trigger_type,created_at,started_at) VALUES('stale','lib','running','manual','time','time');
INSERT INTO scan_series_staging(run_id,id,library_id,cid,name,relative_path,one_shot,created_at,updated_at)
VALUES('stale','wrong-shape','lib','dir','Short','Root/Short',0,'time','time');`)
	if err := store.CommitLibraryScan(ctx, "lib", "stale"); err == nil || !strings.Contains(err.Error(), "One-Shot rule changed") {
		t.Fatalf("publishing a stale scan returned %v", err)
	}
	var count int
	if err := store.DB().QueryRow(`SELECT count(*) FROM series`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("stale scan published: %d series, %v", count, err)
	}
}

func TestUnionRegroupMatchesSharedReplicaAfterWinnerChanges(t *testing.T) {
	t.Parallel()
	store := openR1AStore(t)
	ctx := t.Context()
	for _, name := range []string{"First", "Backup", "New"} {
		if err := store.UpsertLibrary(ctx, Library{ID: name, Name: name, RootCID: name, Enabled: true}); err != nil {
			t.Fatal(err)
		}
		seedRegroupSeries(t, store, name, "dir", name+"/Work", "Chapter.cbz")
	}
	union, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{"First", "Backup"})
	if err != nil {
		t.Fatal(err)
	}
	oldSeries := mustSeriesIDByCID(t, store, union.ID, "Work")
	oldBook := mustBookIDByFileID(t, store, union.ID, "Work\x00Chapter.cbz")
	oldVersion := "Work\x00Chapter.cbz:zip:100:sha:" + regroupTestTime
	seedRegroupState(t, store, oldBook, oldSeries, oldVersion)
	r1aExec(t, store, `UPDATE series_metadata SET is_nsfw=1 WHERE series_id=?`, oldSeries)
	r1aExec(t, store, `INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at)
VALUES(?,'backup-index',23,'[]','time','time')`, id.Book("Backup", "dir/Chapter.cbz"))

	allOneShot := true
	_, _, result, err := store.UpdateUnionLibraryWithOneShot(ctx, union.ID, nil, nil, []string{"Backup", "New"}, &allOneShot, nil)
	if err != nil || result.MovedBooks != 2 {
		t.Fatalf("regroup and change overlay preference = %+v, %v", result, err)
	}
	newKey := "Work/Chapter.cbz"
	newBook := mustBookIDByFileID(t, store, union.ID, newKey)
	newSeries := mustSeriesIDByCID(t, store, union.ID, id.OneShotCID(newKey))
	newVersion := newKey + ":zip:100:sha:" + regroupTestTime
	assertRegroupRecord(t, store, `SELECT 1 FROM zip_indexes WHERE book_id=? AND version=? AND page_count=23`, newBook, newVersion)
	assertRegroupRecord(t, store, `SELECT 1 FROM series_metadata WHERE series_id=? AND title='Series' AND title_lock AND is_nsfw`, newSeries)
	assertRegroupRecord(t, store, `SELECT 1 FROM collection_series WHERE series_id=? AND collection_id='collection' AND position=17`, newSeries)
	assertRegroupRecord(t, store, `SELECT 1 FROM series_cover_candidates WHERE series_id=? AND cover_ref='series-cover'`, newSeries)
	assertRegroupRecord(t, store, `SELECT 1 FROM book_metadata WHERE book_id=? AND custom_cover_path='fixture.jpg'`, newBook)
	assertRegroupRecord(t, store, `SELECT 1 FROM book_read_progress WHERE book_id=? AND page=3`, newBook)
}

func assertRegroupRecord(t *testing.T, store *Store, query string, args ...any) {
	t.Helper()
	var one int
	if err := store.DB().QueryRowContext(t.Context(), query, args...).Scan(&one); err != nil || one != 1 {
		t.Fatalf("state check %q with %v: %v", query, args, err)
	}
}

func TestRegroupLiteralBackslashInFilename(t *testing.T) {
	t.Parallel()
	store := openR1AStore(t)
	ctx := t.Context()
	lib := Library{ID: "files", RootCID: "files", Name: "Root", Enabled: true}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}
	_, normal := seedRegroupSeries(t, store, lib.ID, "root", "Root", `Shorts\Story.cbz`)
	_, special := seedRegroupSeries(t, store, lib.ID, "shorts", "Root/Shorts", "Actual.cbz")
	yes, no, dir := true, false, "Shorts"
	if _, _, err := store.UpdatePhysicalLibrary(ctx, lib.ID, nil, nil, &yes, nil); err != nil {
		t.Fatal(err)
	}
	if _, result, err := store.UpdatePhysicalLibrary(ctx, lib.ID, nil, nil, &no, &dir); err != nil || result.MovedBooks != 1 {
		t.Fatalf("regroup = %+v, %v", result, err)
	}
	normalSeriesAfter := mustSeriesIDByCID(t, store, lib.ID, "root")
	assertRegroupRecord(t, store, `SELECT 1 FROM books WHERE id=? AND series_id=?`, normal[0], normalSeriesAfter)
	assertRegroupRecord(t, store, `SELECT 1 FROM books b JOIN series s ON s.id=b.series_id WHERE b.id=? AND s.one_shot`, special[0])
}

func TestUnionRegroupMixedRuleAndExistingBookState(t *testing.T) {
	t.Parallel()
	store := openR1AStore(t)
	ctx := t.Context()
	for _, name := range []string{"Upper", "Lower"} {
		if err := store.UpsertLibrary(ctx, Library{ID: name, Name: name, RootCID: name, Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	seedRegroupSeries(t, store, "Upper", "work", "Upper/Work", "A.cbz", "B.cbz")
	_, lower := seedRegroupSeries(t, store, "Lower", "work", "Lower/Work", "A.cbz")
	yes, no, empty := true, false, ""
	members := []string{"Upper", "Lower"}
	lib, _, err := store.CreateUnionLibrary(ctx, "Union", true, members)
	if err != nil {
		t.Fatal(err)
	}
	r1aExec(t, store, `UPDATE libraries SET one_shot=1 WHERE id='Lower'`)
	if _, err := store.RegroupLibraryOneShot(ctx, "Lower"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RefreshUnionLibrary(ctx, lib.ID); err != nil {
		t.Fatal(err)
	}
	name := "Renamed mixed union"
	updated, _, result, err := store.UpdateUnionLibraryWithOneShot(ctx, lib.ID, &name, &no, members, nil, nil)
	if err != nil || updated.Name != name || updated.Enabled || result != (RegroupResult{}) {
		t.Fatalf("mixed rename/hide = %+v, %+v, %v", updated, result, err)
	}
	updated, _, result, err = store.UpdateUnionLibraryWithOneShot(ctx, lib.ID, nil, &yes, members, &no, &empty)
	if err != nil || !updated.Enabled || result.MovedBooks != 1 {
		t.Fatalf("explicit default rule = %+v, %+v, %v", updated, result, err)
	}
	assertRegroupRecord(t, store, `SELECT 1 FROM libraries WHERE id='Lower' AND one_shot=0 AND oneshots_directory=''`)

	// Simulate a legacy volume without a parent and the later first member rescan.
	r1aExec(t, store, `UPDATE books SET parent_cid='' WHERE id=?`, lower[0])
	_, _, result, err = store.UpdateUnionLibraryWithOneShot(ctx, lib.ID, nil, nil, nil, &yes, nil)
	if err != nil || result != (RegroupResult{NeedsRescan: true}) {
		t.Fatalf("legacy preflight = %+v, %v", result, err)
	}
	assertRegroupRecord(t, store, `SELECT count(*)=0 FROM series WHERE one_shot=1`)
	assertRegroupRecord(t, store, `SELECT count(*)=3 FROM libraries WHERE one_shot=1`)
	r1aExec(t, store, `UPDATE books SET parent_cid='work' WHERE id=?`, lower[0])
	if _, err := store.RegroupLibraryOneShot(ctx, "Lower"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RefreshUnionLibrary(ctx, lib.ID); err != nil {
		t.Fatal(err)
	}

	oldSeries := mustSeriesIDByCID(t, store, lib.ID, "Work")
	oldBook := mustBookIDByFileID(t, store, lib.ID, "Work\x00A.cbz")
	targetSeries := mustSeriesIDByCID(t, store, lib.ID, id.OneShotCID("Work/A.cbz"))
	targetBook := mustBookIDByFileID(t, store, lib.ID, "Work/A.cbz")
	seedRegroupState(t, store, oldBook, oldSeries, "old-index")
	r1aExec(t, store, `UPDATE series_metadata SET is_nsfw=1 WHERE series_id=?`, oldSeries)
	r1aExec(t, store, `INSERT INTO series_metadata(series_id,title,updated_at) VALUES(?,'Existing','time')`, targetSeries)
	r1aExec(t, store, `INSERT INTO book_metadata(book_id,title,updated_at) VALUES(?,'Existing volume','time')`, targetBook)
	r1aExec(t, store, `UPDATE book_read_progress SET updated_at='2026-01-04T00:00:00.1Z' WHERE book_id=?`, oldBook)
	r1aExec(t, store, `UPDATE book_read_progress_tombstones SET deleted_at='2026-01-04T00:00:00.1Z' WHERE book_id=?`, oldBook)
	r1aExec(t, store, `INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,updated_at)
VALUES('admin',?,?,0,1,'2026-01-04T00:00:00Z'),('reader',?,?,0,2,'2026-01-04T00:00:00Z')`, targetBook, targetSeries, targetBook, targetSeries)
	r1aExec(t, store, `INSERT INTO readlist_books(readlist_id,book_id,position) VALUES('list',?,37)`, targetBook)
	if _, err := store.RegroupLibraryOneShot(ctx, "Upper"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RefreshUnionLibrary(ctx, lib.ID); err != nil {
		t.Fatal(err)
	}
	otherSeries := mustSeriesIDByCID(t, store, lib.ID, id.OneShotCID("Work/B.cbz"))
	assertRegroupRecord(t, store, `SELECT 1 FROM series_metadata WHERE series_id=? AND is_nsfw=1 AND title='Existing'`, targetSeries)
	assertRegroupRecord(t, store, `SELECT 1 FROM series_metadata WHERE series_id=? AND is_nsfw=1`, otherSeries)
	assertRegroupRecord(t, store, `SELECT 1 FROM book_metadata WHERE book_id=? AND title='Existing volume' AND custom_cover_path='fixture.jpg'`, targetBook)
	assertRegroupRecord(t, store, `SELECT 1 FROM book_read_progress WHERE book_id=? AND user_id='admin' AND page=3`, targetBook)
	assertRegroupRecord(t, store, `SELECT count(*)=0 FROM book_read_progress WHERE book_id=? AND user_id='reader'`, targetBook)
	assertRegroupRecord(t, store, `SELECT 1 FROM book_read_progress_tombstones WHERE book_id=? AND user_id='reader'`, targetBook)
	assertRegroupRecord(t, store, `SELECT count(*)=1 AND min(position)=37 FROM readlist_books WHERE readlist_id='list' AND book_id=?`, targetBook)
	assertRegroupRecord(t, store, `SELECT 1 FROM maintenance_runs WHERE id='book-run' AND target_id=? AND series_id=?`, targetBook, targetSeries)

	r1aExec(t, store, `UPDATE series_metadata SET is_nsfw=0 WHERE series_id=?`, targetSeries)
	if _, _, _, err := store.UpdateUnionLibraryWithOneShot(ctx, lib.ID, nil, nil, nil, &no, nil); err != nil {
		t.Fatal(err)
	}
	restoredWorkSeries := mustSeriesIDByCID(t, store, lib.ID, "Work")
	assertRegroupRecord(t, store, `SELECT 1 FROM series_metadata WHERE series_id=? AND is_nsfw=1`, restoredWorkSeries)
}

func TestUnionRegroupKeepsDistinctFileAndDirectorySeriesIDs(t *testing.T) {
	t.Parallel()
	store := openR1AStore(t)
	ctx := t.Context()
	lib := Library{ID: "source", Name: "Root", RootCID: "root", Enabled: true}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}
	seedRegroupSeries(t, store, lib.ID, "directory", "Root/file:A.cbz", "Inside.cbz")
	seedRegroupSeries(t, store, lib.ID, "root", "Root", "A.cbz")
	union, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{lib.ID})
	if err != nil {
		t.Fatal(err)
	}
	legacy := mustSeriesIDByCID(t, store, union.ID, "file:A.cbz")
	r1aExec(t, store, `INSERT INTO series_metadata(series_id,title,title_lock,updated_at) VALUES(?,'Directory',1,'time')`, legacy)
	yes := true
	if _, _, _, err := store.UpdateUnionLibraryWithOneShot(ctx, union.ID, nil, nil, nil, &yes, nil); err != nil {
		t.Fatal(err)
	}
	file := mustSeriesIDByCID(t, store, union.ID, "\x00file\x00A.cbz")
	inside := mustSeriesIDByCID(t, store, union.ID, id.OneShotCID("file:A.cbz/Inside.cbz"))
	if file == legacy || inside == legacy || file == inside {
		t.Fatalf("expected distinct series IDs, got legacy=%s file=%s inside=%s", legacy, file, inside)
	}
	assertRegroupRecord(t, store, `SELECT 1 FROM series_metadata WHERE series_id=? AND title='Directory'`, inside)
	assertRegroupRecord(t, store, `SELECT 1 FROM series WHERE id=? AND one_shot=1`, file)
	assertRegroupRecord(t, store, `SELECT count(*)=0 FROM series WHERE id=?`, legacy)
	assertRegroupRecord(t, store, `SELECT count(*)=0 FROM series_metadata WHERE series_id=? AND title='Directory'`, file)
	if _, err := store.RefreshUnionLibrary(ctx, union.ID); err != nil {
		t.Fatal(err)
	}
	assertRegroupRecord(t, store, `SELECT 1 FROM series WHERE id=? AND cid=? AND one_shot=1`, file, "\x00file\x00A.cbz")
}

func TestUnionRegroupMigratesKoboDeviceDismissedItems(t *testing.T) {
	t.Parallel()
	store := openR1AStore(t)
	ctx := t.Context()
	if _, err := store.ClaimAdmin(ctx, "admin-regroup", t.Name()+"-admin"); err != nil {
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

	dev1, err := store.CreateKoboDevice(ctx, "Kobo One", "hash-regroup-1", "rg1")
	if err != nil {
		t.Fatal(err)
	}
	dev2, err := store.CreateKoboDevice(ctx, "Kobo Two", "hash-regroup-2", "rg2")
	if err != nil {
		t.Fatal(err)
	}

	// Put replica in one_shot mode first so both the directory book and the one-shot target book
	// exist simultaneously in the union, allowing us to seed conflicting dismissed rows and verify
	// MAX(existing, excluded) merge during moveUnionRegroupState.
	r1aExec(t, store, `UPDATE libraries SET one_shot=1 WHERE id='replica'`)
	if _, err := store.RegroupLibraryOneShot(ctx, "replica"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RefreshUnionLibrary(ctx, union.ID); err != nil {
		t.Fatal(err)
	}

	dirBook := mustBookIDByFileID(t, store, union.ID, "Dir\x00Single.cbz")
	oneShotBook := mustBookIDByFileID(t, store, union.ID, "Dir/Single.cbz")

	// Seed dismissed rows on old union book ID; also pre-seed a conflicting row on target ID
	// for dev2 with a higher timestamp (and lower for dev1) to verify MAX(existing, excluded).
	r1aExec(t, store, `INSERT INTO kobo_device_dismissed_items(device_id,item_type,item_id,dismissed_at) VALUES
(?, 'comic', ?, 2000),
(?, 'comic', ?, 1000),
(?, 'comic', ?, 1500),
(?, 'comic', ?, 3000)`,
		dev1.ID, dirBook,
		dev1.ID, oneShotBook,
		dev2.ID, dirBook,
		dev2.ID, oneShotBook,
	)

	// Toggle one_shot -> true across the union (invokes moveUnionRegroupState).
	enabled := true
	if _, _, result, err := store.UpdateUnionLibraryWithOneShot(ctx, union.ID, nil, nil, nil, &enabled, nil); err != nil || !result.Regrouped {
		t.Fatalf("union regroup to one_shot = %+v, %v", result, err)
	}
	assertRegroupRecord(t, store, `SELECT 1 FROM kobo_device_dismissed_items WHERE device_id=? AND item_type='comic' AND item_id=? AND dismissed_at=2000`, dev1.ID, oneShotBook)
	assertRegroupRecord(t, store, `SELECT 1 FROM kobo_device_dismissed_items WHERE device_id=? AND item_type='comic' AND item_id=? AND dismissed_at=3000`, dev2.ID, oneShotBook)
	assertRegroupRecord(t, store, `SELECT count(*)=0 FROM kobo_device_dismissed_items WHERE item_type='comic' AND item_id=?`, dirBook)

	// Toggle one_shot true -> false: must immediately migrate dismissed rows back to recreated dirBook.
	enabled = false
	if _, _, result, err := store.UpdateUnionLibraryWithOneShot(ctx, union.ID, nil, nil, nil, &enabled, nil); err != nil || !result.Regrouped {
		t.Fatalf("reverse union regroup = %+v, %v", result, err)
	}
	dirBookAfter := mustBookIDByFileID(t, store, union.ID, "Dir\x00Single.cbz")
	assertRegroupRecord(t, store, `SELECT 1 FROM kobo_device_dismissed_items WHERE device_id=? AND item_type='comic' AND item_id=? AND dismissed_at=2000`, dev1.ID, dirBookAfter)
	assertRegroupRecord(t, store, `SELECT 1 FROM kobo_device_dismissed_items WHERE device_id=? AND item_type='comic' AND item_id=? AND dismissed_at=3000`, dev2.ID, dirBookAfter)
	assertRegroupRecord(t, store, `SELECT count(*)=0 FROM kobo_device_dismissed_items WHERE item_type='comic' AND item_id=?`, oneShotBook)
}
