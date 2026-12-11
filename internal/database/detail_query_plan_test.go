package database

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
)

func TestSingleSeriesDetailQueryPlans(t *testing.T) {
	t.Parallel()
	store := openR1AStore(t)
	requireNoPlannerStats(t, store)
	r1aLibrary(t, store, "visible", true)
	r1aLibrary(t, store, "hidden", false)
	insertCatalogSeries(t, store, "visible", "work", "Work", make([]catalogBookTime, 2))
	insertCatalogSeries(t, store, "visible", "adult", "Adult", make([]catalogBookTime, 1))
	insertCatalogSeries(t, store, "hidden", "hidden-work", "Hidden", make([]catalogBookTime, 1))
	r1aExec(t, store, `INSERT INTO series_metadata(series_id,is_nsfw,updated_at) VALUES('adult',1,'time')`)
	r1aExec(t, store, `
INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,updated_at)
VALUES ('reader','work-book-b','work',0,3,'2026-06-11T00:00:00Z'),
       ('other','work-book-a','work',1,5,'2026-06-12T00:00:00Z')`)

	for _, showNSFW := range []bool{false, true} {
		name := "hide NSFW"
		if showNSFW {
			name = "show NSFW"
		}
		t.Run(name, func(t *testing.T) {
			scope := UserScope{UserID: "reader", AllowedLibraryIDs: []string{"visible"}, AllowNSFW: true, ShowNSFW: showNSFW}
			ctx := WithUserScope(t.Context(), scope)
			q := BookQuery{SeriesID: "work", LibraryIDs: []string{"visible"}, Size: 1}
			source := bookPageSource(q.SeriesID)
			where, args, empty := buildBookFilters(q, []string{"visible"}, !showNSFW, scope.UserID, false, false)
			if empty {
				t.Fatal("book filters are empty")
			}
			for _, query := range []string{
				"SELECT count(*)" + source + where,
				bookPageSelect(source, where, bookNumberOrder) + " LIMIT 1 OFFSET 0",
				bookPageSelect(source, where, "b.name COLLATE NOCASE ASC,b.id ASC") + " LIMIT 1 OFFSET 0",
			} {
				checkDetailPlan(t, explainR1A(t, store, query, args...), "idx_books_series_", "idx_books_library_size", "idx_series_metadata_nsfw_series")
			}

			books, total, err := store.BooksPage(ctx, q)
			if err != nil || total != 2 || len(books) != 1 || books[0].ID != "work-book-a" {
				t.Fatalf("BooksPage = %v, %d, %v", books, total, err)
			}
			books, total, err = store.BooksPage(ctx, BookQuery{SeriesID: "work", ReadStatus: []string{"IN_PROGRESS"}, Sort: "readProgress.readDate,desc"})
			if err != nil || total != 1 || len(books) != 1 || books[0].ID != "work-book-b" {
				t.Fatalf("in-progress BooksPage = %v, %d, %v", books, total, err)
			}
			_, total, err = store.BooksPage(ctx, BookQuery{SeriesID: "adult"})
			if err != nil || (total == 1) != showNSFW {
				t.Fatalf("NSFW BooksPage total = %d, %v", total, err)
			}
		})
	}

	checkDetailPlan(t, explainR1A(t, store, seriesDetailSummaryQuery, "reader", "work", "visible"), "idx_books_series_", "idx_books_library_size")
	ctx := WithUserScope(t.Context(), UserScope{UserID: "reader", AllowedLibraryIDs: []string{"visible", "hidden"}})
	summary, err := store.SeriesDetailSummary(ctx, "work")
	if err != nil || summary.Size != 2 || summary.Progress.BooksReadCount != 0 || summary.Progress.BooksInProgressCount != 1 ||
		summary.Progress.BooksUnreadCount != 1 || summary.BookID != "work-book-b" || !summary.InProgress || summary.Page != 3 {
		t.Fatalf("SeriesDetailSummary = %+v, %v", summary, err)
	}
	for _, q := range []BookQuery{{SeriesID: "hidden-work"}, {SeriesID: "work", LibraryIDs: []string{"hidden"}}} {
		if _, total, err := store.BooksPage(ctx, q); err != nil || total != 0 {
			t.Fatalf("BooksPage(%+v) total = %d, %v", q, total, err)
		}
	}
	for _, id := range []string{"hidden-work", "adult"} {
		if _, err := store.SeriesDetailSummary(ctx, id); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("SeriesDetailSummary(%s) error = %v", id, err)
		}
	}
	denied := WithUserScope(t.Context(), UserScope{UserID: "other"})
	if _, total, err := store.BooksPage(denied, BookQuery{SeriesID: "work"}); err != nil || total != 0 {
		t.Fatalf("BooksPage with empty allowlist total = %d, %v", total, err)
	}
}

func TestBooksWithExternalCoverQueryPlan(t *testing.T) {
	t.Parallel()
	store := openR1AStore(t)
	requireNoPlannerStats(t, store)
	r1aLibrary(t, store, "visible", true)
	insertCatalogSeries(t, store, "visible", "work", "Work", make([]catalogBookTime, 5))
	r1aExec(t, store, `
INSERT INTO book_cover_candidates(book_id,source_id,cover_kind,cover_ref,nsfw_known,is_nsfw,updated_at)
VALUES ('work-book-a','external','http_url','cover-a',1,0,'time'),
       ('work-book-b','external','imported_file','cover-b',1,1,'time'),
       ('work-book-c','external','http_url','cover-c',0,0,'time'),
       ('work-book-d','bangumi','http_url','cover-d',1,0,'time'),
       ('work-book-e','external','imported_file','',1,0,'time')`)
	bookIDs := []string{"work-book-a", "work-book-b", "work-book-c", "work-book-d", "work-book-e"}
	args := []any{false, CoverKindImportedFile, CoverKindHTTPURL}
	for _, id := range bookIDs {
		args = append(args, id)
	}
	// SQLite can choose a multi-index OR plan over cover_kind for a full chunk.
	for len(args) < 3+sqlInChunkSize {
		args = append(args, "absent-book")
	}
	checkDetailPlan(t, explainR1A(t, store, booksWithExternalCoverQuery(sqlInChunkSize), args...), "USING PRIMARY KEY (book_id=?)", "idx_book_cover_candidates_ref")
	for _, showNSFW := range []bool{false, true} {
		flags, err := store.BooksWithExternalCover(t.Context(), bookIDs, showNSFW)
		if err != nil || !flags[bookIDs[0]] || flags[bookIDs[1]] != showNSFW || flags[bookIDs[2]] != showNSFW || flags[bookIDs[3]] || flags[bookIDs[4]] {
			t.Fatalf("external cover flags (showNSFW=%v) = %v, %v", showNSFW, flags, err)
		}
	}
}

func requireNoPlannerStats(t *testing.T, store *Store) {
	t.Helper()
	var stats int
	err := store.DB().QueryRowContext(t.Context(), "SELECT count(*) FROM sqlite_schema WHERE name='sqlite_stat1'").Scan(&stats)
	if err != nil || stats != 0 {
		t.Fatalf("expected a fresh database without sqlite_stat1, got %d, %v", stats, err)
	}
}

func checkDetailPlan(t *testing.T, plan, required string, forbidden ...string) {
	t.Helper()
	if !strings.Contains(plan, required) {
		t.Errorf("missing %q in query plan:\n%s", required, plan)
	}
	for _, detail := range forbidden {
		if strings.Contains(plan, detail) {
			t.Errorf("unexpected %q in query plan:\n%s", detail, plan)
		}
	}
}
