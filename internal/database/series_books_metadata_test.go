package database

import (
	"path/filepath"
	"slices"
	"testing"
)

func requireSeriesBooksMetadata(t *testing.T, store *Store, seriesID string, want SeriesBooksMetadata) {
	t.Helper()
	got, err := store.SeriesBooksMetadataByID(t.Context(), seriesID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Summary != want.Summary || got.SummaryNumber != want.SummaryNumber || got.ReleaseDate != want.ReleaseDate ||
		!slices.Equal(got.Authors, want.Authors) || !slices.Equal(got.Tags, want.Tags) {
		t.Fatalf("series %s metadata = %+v, want %+v", seriesID, got, want)
	}
	rows, err := store.DB().QueryContext(t.Context(), "SELECT tag FROM series_book_tags WHERE series_id=? ORDER BY tag", seriesID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var tags []string
	for rows.Next() {
		var tag string
		if err := rows.Scan(&tag); err != nil {
			t.Fatal(err)
		}
		tags = append(tags, tag)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	indexed := slices.Clone(want.Tags)
	slices.Sort(indexed)
	if !slices.Equal(tags, indexed) {
		t.Fatalf("series %s indexed tags = %v, want %v", seriesID, tags, indexed)
	}
}

func TestSeriesBooksMetadataWritesAndOrdering(t *testing.T) {
	t.Parallel()
	store := openR1AStore(t)
	r1aLibrary(t, store, "lib", true)
	series, books := seedRegroupSeries(t, store, "lib", "series", "Root/Series", "Zero.cbz", "Zulu.cbz", "Alpha.cbz", "Alpha.cbz.copy")
	ctx := t.Context()
	if err := store.SaveSeriesMetadata(ctx, SeriesMetadata{SeriesID: series, Summary: "Independent series synopsis",
		Authors: []Author{{Name: "Series Author", Role: "writer"}}, Tags: []string{"Series Tag"}, ReleaseDate: "1990-01-01"}); err != nil {
		t.Fatal(err)
	}
	requireSeriesBooksMetadata(t, store, series, SeriesBooksMetadata{})

	r1aExec(t, store, "UPDATE books SET number_sort=2 WHERE id IN (?,?)", books[2], books[3])
	// Use a distinct file ID with the same display name to exercise the final ID tie break.
	r1aExec(t, store, "UPDATE books SET name='Alpha.cbz' WHERE id=?", books[3])
	if books[2] > books[3] {
		books[2], books[3] = books[3], books[2]
	}
	author := Author{Name: "Creator", Role: "writer"}
	artist := Author{Name: "Creator", Role: "penciller"}
	for _, item := range []struct {
		index int
		meta  BookScrapedMetadata
	}{
		{0, BookScrapedMetadata{Summary: "    ", ReleaseDate: "2001-02-29", Authors: []Author{author}, Tags: []string{"Common"}}},
		{1, BookScrapedMetadata{Summary: "Later", Number: "2Z", ReleaseDate: "2021-01-02", Tags: []string{"Late", "Common"}}},
		{2, BookScrapedMetadata{Summary: "First synopsis", Number: " 2A ", ReleaseDate: "2022-01-02", Authors: []Author{author, artist}, Tags: []string{"common", "First"}}},
		{3, BookScrapedMetadata{Summary: "Second synopsis", ReleaseDate: "2020-02-29", Authors: []Author{artist}, Tags: []string{"Second"}}},
	} {
		if err := store.UpsertBookScrapedMetadata(ctx, books[item.index], item.meta); err != nil {
			t.Fatal(err)
		}
	}
	// The natural scan order, rather than an edited numberSort override, selects the synopsis.
	override := 50.0
	if err := store.PatchBookMetadata(ctx, books[2], BookMetadataPatch{NumberSort: &override}); err != nil {
		t.Fatal(err)
	}
	want := SeriesBooksMetadata{Summary: "First synopsis", SummaryNumber: "2A", ReleaseDate: "2020-02-29",
		Authors: []Author{author, artist}, Tags: []string{"Common", "First", "Second", "Late"}}
	requireSeriesBooksMetadata(t, store, series, want)

	batch, err := store.SeriesBooksMetadataMap(ctx, []string{series, "missing"})
	if err != nil || len(batch) != 1 || batch[series].Summary != want.Summary || batch[series].UpdatedAt.IsZero() {
		t.Fatalf("batch=%+v, err=%v", batch, err)
	}

	empty := ""
	emptyTags := []string{}
	if err := store.PatchBookMetadata(ctx, books[2], BookMetadataPatch{Summary: &empty, Tags: &emptyTags}); err != nil {
		t.Fatal(err)
	}
	want.Summary, want.SummaryNumber, want.Tags = "Second synopsis", "2", []string{"Common", "Second", "Late"}
	requireSeriesBooksMetadata(t, store, series, want)

	r1aExec(t, store, "DELETE FROM book_metadata WHERE book_id=?", books[3])
	want.Summary, want.SummaryNumber, want.ReleaseDate, want.Tags = "Later", "2Z", "2021-01-02", []string{"Common", "Late"}
	requireSeriesBooksMetadata(t, store, series, want)

	// Raw writers can batch direct book_metadata writes within the existing bulk transaction.
	tx, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{"UPDATE shelf_revision SET bulk_mode=1 WHERE id=1", nil},
		{"UPDATE book_metadata SET summary='Updated',tags_json='[\"Batch\"]' WHERE book_id=?", []any{books[1]}},
		{"UPDATE shelf_revision SET bulk_mode=0,catalog=catalog+1 WHERE id=1", nil},
	} {
		if _, err := tx.ExecContext(ctx, statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	want.Summary, want.Tags = "Updated", []string{"Common", "Batch"}
	requireSeriesBooksMetadata(t, store, series, want)

	// Reference the chain's aligned volume writer as well as the direct patch path.
	seriesRow, err := store.SeriesByID(ctx, series)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.ApplyMetadataChain(ctx, seriesRow, ChainSeriesMatch{
		Metadata: ScrapedMetadata{ExtSourceID: "source", ExtEntryID: "work"},
		Books:    []ChainBookMatch{{BookID: books[1], Metadata: BookScrapedMetadata{Tags: []string{"Chain"}}}},
	}); err != nil {
		t.Fatal(err)
	}
	want.Tags = []string{"Common", "Chain"}
	requireSeriesBooksMetadata(t, store, series, want)
}

func TestSeriesBooksMetadataRegroupAndScanDeletion(t *testing.T) {
	t.Parallel()
	store := openR1AStore(t)
	r1aLibrary(t, store, "lib", true)
	original, books := seedRegroupSeries(t, store, "lib", "parent", "Root/Series", "01.cbz", "02.cbz")
	ctx := t.Context()
	for i, bookID := range books {
		tag := []string{"One", "Two"}[i]
		if err := store.BackfillBookComicInfo(ctx, bookID, BookScrapedMetadata{Summary: tag, Tags: []string{tag}}, false); err != nil {
			t.Fatal(err)
		}
	}
	oneShot := true
	if _, result, err := store.UpdatePhysicalLibrary(ctx, "lib", nil, nil, &oneShot, nil); err != nil || result.MovedBooks != 2 {
		t.Fatalf("regroup=%+v, err=%v", result, err)
	}
	requireSeriesBooksMetadata(t, store, original, SeriesBooksMetadata{})
	for i, bookID := range books {
		book, err := store.BookByID(ctx, bookID)
		if err != nil {
			t.Fatal(err)
		}
		tag := []string{"One", "Two"}[i]
		requireSeriesBooksMetadata(t, store, book.SeriesID, SeriesBooksMetadata{Summary: tag, SummaryNumber: "1", Tags: []string{tag}})
	}

	oneShot = false
	if _, _, err := store.UpdatePhysicalLibrary(ctx, "lib", nil, nil, &oneShot, nil); err != nil {
		t.Fatal(err)
	}
	recreatedSeriesID := mustSeriesIDByCID(t, store, "lib", "parent")
	requireSeriesBooksMetadata(t, store, recreatedSeriesID, SeriesBooksMetadata{Summary: "One", SummaryNumber: "1", Tags: []string{"One", "Two"}})

	r1aExec(t, store, "INSERT INTO scan_runs(id,library_id,trigger_type,status,created_at) VALUES('next','lib','manual','running','time')")
	r1aExec(t, store, `
INSERT INTO scan_series_staging(run_id,id,library_id,cid,name,relative_path,one_shot,file_modified_at,created_at,updated_at)
SELECT 'next',id,library_id,cid,name,relative_path,one_shot,file_modified_at,created_at,updated_at FROM series WHERE id=?`, recreatedSeriesID)
	r1aExec(t, store, `
INSERT INTO scan_books_staging(run_id,id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,
 file_created_at,file_modified_at,number_sort,created_at,updated_at)
SELECT 'next',id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,
 file_created_at,file_modified_at,1,created_at,updated_at FROM books WHERE id=?`, books[1])
	if err := store.CommitLibraryScan(ctx, "lib", "next"); err != nil {
		t.Fatal(err)
	}
	requireSeriesBooksMetadata(t, store, recreatedSeriesID, SeriesBooksMetadata{Summary: "Two", SummaryNumber: "1", Tags: []string{"Two"}})
	r1aExec(t, store, "DELETE FROM books WHERE id=?", books[1])
	requireSeriesBooksMetadata(t, store, recreatedSeriesID, SeriesBooksMetadata{})
}

// dropSeriesBooksMetadataFixture restores the catalog shape before v3.6.
func dropSeriesBooksMetadataFixture(t *testing.T, store *Store) {
	t.Helper()
	rows, err := store.DB().QueryContext(t.Context(),
		"SELECT name FROM sqlite_schema WHERE type='trigger' AND name GLOB 'trg_series_books_metadata_*'")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var triggers []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		triggers = append(triggers, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	_ = rows.Close()
	for _, name := range triggers {
		r1aExec(t, store, "DROP TRIGGER "+name)
	}
	r1aExec(t, store, `
DROP TABLE series_books_metadata_dirty;
DROP TABLE series_book_tags;
DROP TABLE series_books_metadata;
DELETE FROM settings WHERE key=?`, seriesBooksMetadataMigrationKey)
}

func TestSeriesBooksMetadataMigration(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	r1aLibrary(t, store, "lib", true)
	series, books := seedRegroupSeries(t, store, "lib", "series", "Root/Series", "Missing.cbz")
	dropSeriesBooksMetadataFixture(t, store)
	r1aExec(t, store, `
INSERT INTO book_metadata(book_id,summary,number,release_date,authors_json,tags_json,updated_at)
VALUES(?,'Legacy synopsis',' V-1 ','2020-02-29','not JSON','["Legacy",42,null]','old')`, books[0])
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	var timestamp string
	for i := range 2 {
		store, err = Open(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		requireSeriesBooksMetadata(t, store, series, SeriesBooksMetadata{
			Summary: "Legacy synopsis", SummaryNumber: "V-1", ReleaseDate: "2020-02-29", Tags: []string{"Legacy"},
		})
		var got string
		if err := store.DB().QueryRow("SELECT value FROM settings WHERE key=?", seriesBooksMetadataMigrationKey).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			timestamp = got
		} else if got != timestamp {
			t.Fatalf("migration marker changed: %q -> %q", timestamp, got)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSeriesBooksMetadataUsesVirtualUnionVolumes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)
	for _, layer := range []string{"top", "middle", "bottom"} {
		r1aLibrary(t, store, layer, true)
	}
	_, top := seedRegroupSeries(t, store, "top", "top", "Top/Work", "01.cbz")
	_, middle := seedRegroupSeries(t, store, "middle", "middle", "Middle/Work", "01.cbz", "02.cbz")
	_, bottom := seedRegroupSeries(t, store, "bottom", "bottom", "Bottom/Work", "01.cbz", "03.cbz")

	winner := Author{Name: "Winner", Role: "writer"}
	backup := Author{Name: "Backup", Role: "writer"}
	for _, item := range []struct {
		book string
		meta BookScrapedMetadata
	}{
		{top[0], BookScrapedMetadata{Summary: "Winning synopsis", ReleaseDate: "2022-02-01", Authors: []Author{winner}, Tags: []string{"Winning"}}},
		{middle[0], BookScrapedMetadata{Summary: "Alternate synopsis", ReleaseDate: "1900-01-01", Authors: []Author{backup}, Tags: []string{"Alternate"}}},
		{middle[1], BookScrapedMetadata{ReleaseDate: "2021-02-01", Tags: []string{"Middle"}}},
		{bottom[0], BookScrapedMetadata{ReleaseDate: "1910-01-01", Tags: []string{"Another alternate"}}},
	} {
		if err := store.UpsertBookScrapedMetadata(ctx, item.book, item.meta); err != nil {
			t.Fatal(err)
		}
	}
	union, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{"top", "middle", "bottom"})
	if err != nil {
		t.Fatal(err)
	}
	items, total, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: []string{union.ID}, Size: 10})
	if err != nil || total != 1 || len(items) != 1 {
		t.Fatalf("union series=%+v total=%d err=%v", items, total, err)
	}
	want := SeriesBooksMetadata{Summary: "Winning synopsis", SummaryNumber: "1", ReleaseDate: "2021-02-01",
		Authors: []Author{winner}, Tags: []string{"Winning", "Middle"}}
	requireSeriesBooksMetadata(t, store, items[0].ID, want)
	if err := store.UpsertBookScrapedMetadata(ctx, bottom[1], BookScrapedMetadata{Tags: []string{"Added"}, ReleaseDate: "2020-01-01"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RefreshUnionLibrary(ctx, union.ID); err != nil {
		t.Fatal(err)
	}
	want.Tags, want.ReleaseDate = []string{"Winning", "Middle", "Added"}, "2020-01-01"
	requireSeriesBooksMetadata(t, store, items[0].ID, want)

	r1aExec(t, store, "DELETE FROM books WHERE id=?", middle[1])
	if _, err := store.RefreshUnionLibrary(ctx, union.ID); err != nil {
		t.Fatal(err)
	}
	want.Tags = []string{"Winning", "Added"}
	requireSeriesBooksMetadata(t, store, items[0].ID, want)
}

func TestSeriesBooksMetadataScopedTagsAndFilters(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)
	for _, library := range []string{"visible", "restricted", "disabled"} {
		r1aLibrary(t, store, library, library != "disabled")
	}
	works := []struct {
		lib, name, tag string
		nsfw           bool
	}{
		{"visible", "safe", "Volume", false},
		{"visible", "adult", "Adult", true},
		{"restricted", "restricted", "Restricted", false},
		{"disabled", "hidden", "Hidden", false},
	}
	for _, work := range works {
		series, books := seedRegroupSeries(t, store, work.lib, work.name, "Root/"+work.name, "Volume.cbz")
		if err := store.UpsertBookScrapedMetadata(ctx, books[0], BookScrapedMetadata{Tags: []string{work.tag}}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveSeriesMetadata(ctx, SeriesMetadata{
			SeriesID: series, IsNSFW: work.nsfw, Tags: []string{work.tag, "Series-" + work.tag},
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		scope UserScope
		want  []string
		count int64
	}{
		{UserScope{UserID: "empty", ShowNSFW: true, AllowNSFW: true}, nil, 0},
		{UserScope{UserID: "reader", AllowedLibraryIDs: []string{"visible", "disabled"}, ShowNSFW: true}, []string{"Series-Volume", "Volume"}, 1},
		{UserScope{UserID: "reader", AllowedLibraryIDs: []string{"visible", "disabled"}, AllowNSFW: true}, []string{"Series-Volume", "Volume"}, 1},
		{UserScope{UserID: "reader", AllowedLibraryIDs: []string{"visible", "disabled"}, AllowNSFW: true, ShowNSFW: true},
			[]string{"Adult", "Series-Adult", "Series-Volume", "Volume"}, 2},
	} {
		scoped := WithUserScope(ctx, c.scope)
		tags, err := store.Tags(scoped, nil)
		if err != nil || !slices.Equal(tags, c.want) {
			t.Fatalf("scope %+v tags=%v want=%v err=%v", c.scope, tags, c.want, err)
		}
		items, total, err := store.SeriesPage(scoped, SeriesQuery{Tags: []string{"volume", "Adult", "Restricted", "Hidden"}, Size: 1})
		if err != nil || total != c.count || int64(len(items)) != min(c.count, 1) {
			t.Fatalf("scope %+v filtered series=%+v total=%d want=%d err=%v", c.scope, items, total, c.count, err)
		}
	}
}

func TestSeriesBooksMetadataUnionRegroupUpdatesAggregates(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "union-regroup.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	r1aLibrary(t, store, "member", true)
	seedRegroupSeries(t, store, "member", "work", "Member/Work", "01.cbz", "02.cbz")
	seedRegroupSeries(t, store, "member", "short", "Member/Short", "03.cbz")
	// Put 02.cbz inside Member/Work/Short so setting oneshotsDirectory="Short" splits a single union series partially.
	r1aExec(t, store, `UPDATE series SET relative_path='Member/Work/Short' WHERE id='short'`)

	union, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{"member"})
	if err != nil {
		t.Fatal(err)
	}
	uSeries, total, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: []string{union.ID}, Size: 10})
	if err != nil || total != 2 {
		t.Fatalf("initial union series=%+v total=%d err=%v", uSeries, total, err)
	}
	uBooks, bTotal, err := store.BooksPage(ctx, BookQuery{LibraryIDs: []string{union.ID}, Size: 10})
	if err != nil || bTotal != 3 {
		t.Fatalf("initial union books=%+v total=%d err=%v", uBooks, bTotal, err)
	}

	// Attach union-only book_metadata so physical inheritance will not rewrite it;
	// moveUnionRegroupState moves book_metadata.book_id directly.
	var workSeriesID, shortSeriesID string
	for _, b := range uBooks {
		switch b.Name {
		case "01.cbz":
			workSeriesID = b.SeriesID
			if err := store.UpsertBookScrapedMetadata(ctx, b.ID, BookScrapedMetadata{Summary: "One", Tags: []string{"TagOne"}}); err != nil {
				t.Fatal(err)
			}
		case "02.cbz":
			if err := store.UpsertBookScrapedMetadata(ctx, b.ID, BookScrapedMetadata{Summary: "Two", Tags: []string{"TagTwo"}}); err != nil {
				t.Fatal(err)
			}
		case "03.cbz":
			shortSeriesID = b.SeriesID
			if err := store.UpsertBookScrapedMetadata(ctx, b.ID, BookScrapedMetadata{Summary: "Three", Tags: []string{"TagThree"}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	requireSeriesBooksMetadata(t, store, workSeriesID, SeriesBooksMetadata{
		Summary: "One", SummaryNumber: "1", Tags: []string{"TagOne", "TagTwo"},
	})
	requireSeriesBooksMetadata(t, store, shortSeriesID, SeriesBooksMetadata{
		Summary: "Three", SummaryNumber: "1", Tags: []string{"TagThree"},
	})

	// 1. Toggle full one-shot mode on the union library: splits Work into 2 one-shot series and moves Short to one-shot.
	yes := true
	if _, _, res, err := store.UpdateUnionLibraryWithOneShot(ctx, union.ID, nil, nil, nil, &yes, nil); err != nil || res.MovedBooks != 3 {
		t.Fatalf("enable union oneshot regroup=%+v err=%v", res, err)
	}
	requireSeriesBooksMetadata(t, store, workSeriesID, SeriesBooksMetadata{})
	requireSeriesBooksMetadata(t, store, shortSeriesID, SeriesBooksMetadata{})

	splitBooks, splitTotal, err := store.BooksPage(ctx, BookQuery{LibraryIDs: []string{union.ID}, Size: 10})
	if err != nil || splitTotal != 3 {
		t.Fatalf("split union books=%+v total=%d err=%v", splitBooks, splitTotal, err)
	}
	wantByName := map[string]SeriesBooksMetadata{
		"01.cbz": {Summary: "One", SummaryNumber: "1", Tags: []string{"TagOne"}},
		"02.cbz": {Summary: "Two", SummaryNumber: "1", Tags: []string{"TagTwo"}},
		"03.cbz": {Summary: "Three", SummaryNumber: "1", Tags: []string{"TagThree"}},
	}
	splitSeriesIDs := map[string]string{}
	for _, b := range splitBooks {
		splitSeriesIDs[b.Name] = b.SeriesID
		requireSeriesBooksMetadata(t, store, b.SeriesID, wantByName[b.Name])
	}

	// 2. Toggle back to normal mode: old one-shot series clear and Work regains combined TagOne+TagTwo.
	no := false
	emptyDir := ""
	if _, _, res, err := store.UpdateUnionLibraryWithOneShot(ctx, union.ID, nil, nil, nil, &no, &emptyDir); err != nil || res.MovedBooks != 3 {
		t.Fatalf("disable union oneshot regroup=%+v err=%v", res, err)
	}
	for _, sid := range splitSeriesIDs {
		requireSeriesBooksMetadata(t, store, sid, SeriesBooksMetadata{})
	}
	workSeriesID = mustSeriesIDByCID(t, store, union.ID, "Work")
	shortSeriesID = mustSeriesIDByCID(t, store, union.ID, "Short")
	requireSeriesBooksMetadata(t, store, workSeriesID, SeriesBooksMetadata{
		Summary: "One", SummaryNumber: "1", Tags: []string{"TagOne", "TagTwo"},
	})
	requireSeriesBooksMetadata(t, store, shortSeriesID, SeriesBooksMetadata{
		Summary: "Three", SummaryNumber: "1", Tags: []string{"TagThree"},
	})

	// 3. Partial regroup via oneshotsDirectory: Short splits into a one-shot series while Work remains intact.
	dir := "Short"
	if _, _, res, err := store.UpdateUnionLibraryWithOneShot(ctx, union.ID, nil, nil, nil, &no, &dir); err != nil || res.MovedBooks != 1 {
		t.Fatalf("oneshotsDirectory regroup=%+v err=%v", res, err)
	}
	requireSeriesBooksMetadata(t, store, shortSeriesID, SeriesBooksMetadata{})
	requireSeriesBooksMetadata(t, store, workSeriesID, SeriesBooksMetadata{
		Summary: "One", SummaryNumber: "1", Tags: []string{"TagOne", "TagTwo"},
	})
	dirBooks, _, err := store.BooksPage(ctx, BookQuery{LibraryIDs: []string{union.ID}, Size: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range dirBooks {
		if b.Name == "03.cbz" {
			requireSeriesBooksMetadata(t, store, b.SeriesID, SeriesBooksMetadata{
				Summary: "Three", SummaryNumber: "1", Tags: []string{"TagThree"},
			})
		}
	}

	// 4. Simulate pre-fix v3.6 DB (migration marker already set, trg_series_books_metadata_book_id absent)
	// and verify reopening installs the trigger idempotently and handles non-bulk book_id updates.
	r1aExec(t, store, `DROP TRIGGER trg_series_books_metadata_book_id`)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var hasTrigger bool
	if err := store.DB().QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='trigger' AND name='trg_series_books_metadata_book_id')`).Scan(&hasTrigger); err != nil || !hasTrigger {
		t.Fatalf("trg_series_books_metadata_book_id not reinstalled on upgrade: has=%v err=%v", hasTrigger, err)
	}
	// Create a target series with an empty book and move book_metadata.book_id into it outside bulk_mode.
	targetSeries, targetBooks := seedRegroupSeries(t, store, "member", "target", "Member/Target", "Dest.cbz")
	workBooks, _, err := store.BooksPage(ctx, BookQuery{SeriesID: workSeriesID, Size: 10})
	if err != nil || len(workBooks) != 2 {
		t.Fatalf("work books=%+v err=%v", workBooks, err)
	}
	var movedBookID string
	for _, b := range workBooks {
		if b.Name == "02.cbz" {
			movedBookID = b.ID
		}
	}
	r1aExec(t, store, `UPDATE book_metadata SET book_id=? WHERE book_id=?`, targetBooks[0], movedBookID)
	requireSeriesBooksMetadata(t, store, workSeriesID, SeriesBooksMetadata{
		Summary: "One", SummaryNumber: "1", Tags: []string{"TagOne"},
	})
	requireSeriesBooksMetadata(t, store, targetSeries, SeriesBooksMetadata{
		Summary: "Two", SummaryNumber: "1", Tags: []string{"TagTwo"},
	})
}

func TestSeriesBooksMetadataCJKFoldedTagsAndBooksPageFilter(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "cjk-book-tags.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	r1aLibrary(t, store, "lib", true)
	tradSeries, tradBooks := seedRegroupSeries(t, store, "lib", "trad", "Root/Trad", "Vol1.cbz")
	subSeries, subBooks := seedRegroupSeries(t, store, "lib", "sub", "Root/Sub", "Vol1.cbz")

	// Volume-only tags (zero series-level tags): Traditional Chinese + mixed case + superstring tag.
	if err := store.UpsertBookScrapedMetadata(ctx, tradBooks[0], BookScrapedMetadata{
		Tags: []string{"籃球", "Sci-Fi"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertBookScrapedMetadata(ctx, subBooks[0], BookScrapedMetadata{
		Tags: []string{"女子籃球"},
	}); err != nil {
		t.Fatal(err)
	}

	// Exact CJK-folded & case-insensitive tag filtering on SeriesPage and BooksPage.
	for _, queryTag := range []string{"篮球", "籃球", "sci-fi", "SCI-FI"} {
		seriesItems, total, err := store.SeriesPage(ctx, SeriesQuery{Tags: []string{queryTag}, Size: 10})
		if err != nil || total != 1 || len(seriesItems) != 1 || seriesItems[0].ID != tradSeries {
			t.Fatalf("SeriesPage(tag=%q) = %+v total=%d err=%v, want only %s", queryTag, seriesItems, total, err, tradSeries)
		}
		bookItems, bTotal, err := store.BooksPage(ctx, BookQuery{Tags: []string{queryTag}, Size: 10})
		if err != nil || bTotal != 1 || len(bookItems) != 1 || bookItems[0].ID != tradBooks[0] {
			t.Fatalf("BooksPage(tag=%q) = %+v total=%d err=%v, want only %s", queryTag, bookItems, bTotal, err, tradBooks[0])
		}
	}

	// Tag search syntax (tag:篮球) matches both exact and substring volume tags via FTS.
	searchSeries, sTotal, err := store.SeriesPage(ctx, SeriesQuery{Search: "tag:篮球", Size: 10})
	if err != nil || sTotal != 2 || len(searchSeries) != 2 {
		t.Fatalf("SeriesPage(search='tag:篮球') = %+v total=%d err=%v, want 2", searchSeries, sTotal, err)
	}
	searchBooks, sbTotal, err := store.BooksPage(ctx, BookQuery{Search: "tag:篮球", Size: 10})
	if err != nil || sbTotal != 2 || len(searchBooks) != 2 {
		t.Fatalf("BooksPage(search='tag:篮球') = %+v total=%d err=%v, want 2", searchBooks, sbTotal, err)
	}
	_ = subSeries

	// Quote/stripped-only tag filter fails closed (0 results).
	if _, total, err := store.SeriesPage(ctx, SeriesQuery{Tags: []string{`""`}, Size: 10}); err != nil || total != 0 {
		t.Fatalf("SeriesPage(empty folded tag) total=%d err=%v, want 0", total, err)
	}
	if _, total, err := store.BooksPage(ctx, BookQuery{Tags: []string{`""`}, Size: 10}); err != nil || total != 0 {
		t.Fatalf("BooksPage(empty folded tag) total=%d err=%v, want 0", total, err)
	}

	// Simulate an existing v3.6 DB upgraded from before trg_sfts_book_tags_ai existed:
	// wipe FTS tags column and migration marker, then reopen and verify folded book tag filter immediately works.
	if err := store.WaitSearchIndexReady(ctx); err != nil {
		t.Fatal(err)
	}
	r1aExec(t, store, `
DROP TRIGGER trg_sfts_book_tags_ai;
DROP TRIGGER trg_sfts_book_tags_ad;
DELETE FROM settings WHERE key=?;
DELETE FROM series_search_fts;`, seriesBookTagsFTSMigrationKey)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	seriesItems, total, err := store.SeriesPage(ctx, SeriesQuery{Tags: []string{"篮球"}, Size: 10})
	if err != nil || total != 1 || len(seriesItems) != 1 || seriesItems[0].ID != tradSeries {
		t.Fatalf("upgraded SeriesPage(tag='篮球') = %+v total=%d err=%v", seriesItems, total, err)
	}
	bookItems, bTotal, err := store.BooksPage(ctx, BookQuery{Tags: []string{"篮球"}, Size: 10})
	if err != nil || bTotal != 1 || len(bookItems) != 1 || bookItems[0].ID != tradBooks[0] {
		t.Fatalf("upgraded BooksPage(tag='篮球') = %+v total=%d err=%v", bookItems, bTotal, err)
	}
}
