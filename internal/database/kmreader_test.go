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
)

func TestOnDeckBooksQueryPlanAndSemantics(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)
	for _, lib := range []Library{
		{ID: "lib1", Name: "Lib 1", RootCID: "lib1", Enabled: true},
		{ID: "lib2", Name: "Lib 2", RootCID: "lib2", Enabled: true},
		{ID: "layer-phys", Name: "Union Physical Layer", RootCID: "layer-phys", Enabled: true},
		{ID: "hidden", Name: "Hidden", RootCID: "hidden", Enabled: false},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	// Regular series in lib1, lib2, hidden, plus NSFW, in-progress, fully-read, and union layer.
	insertCatalogSeries(t, store, "lib1", "s-ready-old", "Ready Old", []catalogBookTime{{}, {}, {}})
	insertCatalogSeries(t, store, "lib1", "s-ready-new", "Ready New", []catalogBookTime{{}, {}})
	insertCatalogSeries(t, store, "lib1", "s-inprog", "In Progress", []catalogBookTime{{}, {}})
	insertCatalogSeries(t, store, "lib1", "s-done", "All Done", []catalogBookTime{{}, {}})
	insertCatalogSeries(t, store, "lib1", "s-nsfw", "Adult Series", []catalogBookTime{{}, {}})
	insertCatalogSeries(t, store, "lib2", "s-lib2", "Lib2 Series", []catalogBookTime{{}, {}})
	insertCatalogSeries(t, store, "hidden", "s-hidden", "Hidden Series", []catalogBookTime{{}, {}})
	insertCatalogSeries(t, store, "layer-phys", "s-phys", "Union Work", []catalogBookTime{{}, {}})
	r1aExec(t, store, `UPDATE books SET name=printf('Vol %d.cbz', number_sort) WHERE library_id='layer-phys'`)

	unionLib, _, err := store.CreateUnionLibrary(ctx, "Union Top", true, []string{"layer-phys"})
	if err != nil {
		t.Fatal(err)
	}
	var unionSeriesID string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=? LIMIT 1`, unionLib.ID).Scan(&unionSeriesID); err != nil {
		t.Fatal(err)
	}
	unionBooks, _, err := store.BooksPage(ctx, BookQuery{SeriesID: unionSeriesID})
	if err != nil || len(unionBooks) != 2 {
		t.Fatalf("union books = %d, err=%v", len(unionBooks), err)
	}

	r1aExec(t, store, `INSERT INTO series_metadata(series_id,is_nsfw,updated_at) VALUES('s-nsfw',1,'2026-01-01T00:00:00Z')`)

	// Seed progress for user u1:
	// - s-ready-old: vol 1 completed at Jan 10 -> vol 2 on deck
	// - s-ready-new: vol 1 completed at Jan 20 -> vol 2 on deck
	// - s-inprog: vol 1 completed, vol 2 in-progress (completed=0) -> NOT on deck
	// - s-done: vol 1 & vol 2 completed -> NOT on deck
	// - s-nsfw: vol 1 completed at Jan 25 -> only when ShowNSFW=true
	// - s-lib2: vol 1 completed at Jan 15 -> on deck when lib2 visible
	// - s-hidden: vol 1 completed at Jan 26 -> never visible
	// - s-phys (union physical member): vol 1 completed at Jan 27 -> hidden as member layer
	// - unionSeriesID: vol 1 completed at Jan 18 -> visible via union top-level library
	for _, p := range []struct {
		bid, sid  string
		completed int
		ts        string
	}{
		{"s-ready-old-book-a", "s-ready-old", 1, "2026-01-10T00:00:00Z"},
		{"s-ready-new-book-a", "s-ready-new", 1, "2026-01-20T00:00:00Z"},
		{"s-inprog-book-a", "s-inprog", 1, "2026-01-21T00:00:00Z"},
		{"s-inprog-book-b", "s-inprog", 0, "2026-01-22T00:00:00Z"},
		{"s-done-book-a", "s-done", 1, "2026-01-23T00:00:00Z"},
		{"s-done-book-b", "s-done", 1, "2026-01-24T00:00:00Z"},
		{"s-nsfw-book-a", "s-nsfw", 1, "2026-01-25T00:00:00Z"},
		{"s-lib2-book-a", "s-lib2", 1, "2026-01-15T00:00:00Z"},
		{"s-hidden-book-a", "s-hidden", 1, "2026-01-26T00:00:00Z"},
		{"s-phys-book-a", "s-phys", 1, "2026-01-27T00:00:00Z"},
		{unionBooks[0].ID, unionSeriesID, 1, "2026-01-18T00:00:00Z"},
	} {
		r1aExec(t, store, `INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,updated_at) VALUES('u1',?,?,?,10,?)`,
			p.bid, p.sid, p.completed, p.ts)
	}

	// Add zip_indexes entries to verify page_count join via idx_zip_indexes_summary.
	r1aExec(t, store, `INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at)
VALUES('s-ready-new-book-b','v1',42,'[]','2026-01-01','2026-01-01')`)

	// Instrument store.db to inspect SQL plans and query counts.
	original := store.db
	traced := sql.OpenDB(perfPlanConnector{original.Driver(), SQLiteFileURI(store.Path(), "")})
	defer func() {
		store.db = original
		_ = traced.Close()
	}()
	store.db = traced

	uCtx := WithUserScope(ctx, UserScope{UserID: "u1", AllLibraries: true, AllowNSFW: true, ShowNSFW: false})
	var stmts []perfPlanStatement
	books, total, err := store.OnDeckBooks(context.WithValue(uCtx, perfPlanContextKey{}, &stmts), OnDeckQuery{Page: 0, Size: 20})
	if err != nil {
		t.Fatal(err)
	}
	wantIDs := []string{"s-ready-new-book-b", unionBooks[1].ID, "s-lib2-book-b", "s-ready-old-book-b"}
	gotIDs := make([]string, len(books))
	for i, b := range books {
		gotIDs[i] = b.ID
	}
	if total != 4 || !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("OnDeckBooks SFW = %v (total=%d), want %v (total=4)", gotIDs, total, wantIDs)
	}
	if books[0].PageCount != 42 {
		t.Fatalf("expected zip_indexes page_count=42 on first on-deck book, got %d", books[0].PageCount)
	}
	if len(stmts) > 2 {
		t.Fatalf("OnDeckBooks ran %d queries, want <= 2", len(stmts))
	}

	// Verify EXPLAIN QUERY PLAN for the main OnDeck SQL obeys §2.3 and avoids full table scans on books/series.
	var mainStmt *perfPlanStatement
	for i := range stmts {
		if strings.Contains(stmts[i].sql, "candidate_series") {
			mainStmt = &stmts[i]
			break
		}
	}
	if mainStmt == nil {
		t.Fatal("failed to capture candidate_series SQL statement")
	}
	plan := explainR1A(t, store, mainStmt.sql, mainStmt.args...)
	if !strings.Contains(plan, "USING COVERING INDEX idx_zip_indexes_summary") {
		t.Fatalf("OnDeckBooks must use covering index idx_zip_indexes_summary:\n%s", plan)
	}
	if !strings.Contains(plan, "idx_books_series_eff_number") {
		t.Fatalf("OnDeckBooks must seek next unread book via idx_books_series_eff_number:\n%s", plan)
	}
	for _, forbidden := range []string{"SCAN books", "SCAN series", "SCAN zip_indexes"} {
		if strings.Contains(plan, forbidden) {
			t.Fatalf("OnDeckBooks plan contains forbidden full scan %q:\n%s", forbidden, plan)
		}
	}

	// Library filter restricts to lib1 only; hidden / union member library returns empty.
	lib1Books, lib1Total, err := store.OnDeckBooks(uCtx, OnDeckQuery{LibraryIDs: []string{"lib1"}, Size: 20})
	if err != nil || lib1Total != 2 || len(lib1Books) != 2 || lib1Books[0].ID != "s-ready-new-book-b" || lib1Books[1].ID != "s-ready-old-book-b" {
		t.Fatalf("OnDeckBooks(lib1) = %+v total=%d err=%v", lib1Books, lib1Total, err)
	}
	for _, blocked := range []string{"hidden", "layer-phys"} {
		res, n, err := store.OnDeckBooks(uCtx, OnDeckQuery{LibraryIDs: []string{blocked}, Size: 20})
		if err != nil || n != 0 || len(res) != 0 {
			t.Fatalf("OnDeckBooks(%q) leaked %d/%d err=%v", blocked, len(res), n, err)
		}
	}

	// ShowNSFW=true includes s-nsfw at the top (Jan 25).
	nsfwCtx := WithUserScope(ctx, UserScope{UserID: "u1", AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
	nsfwBooks, nsfwTotal, err := store.OnDeckBooks(nsfwCtx, OnDeckQuery{Size: 1})
	if err != nil || nsfwTotal != 5 || len(nsfwBooks) != 1 || nsfwBooks[0].ID != "s-nsfw-book-b" {
		t.Fatalf("OnDeckBooks NSFW = %+v total=%d err=%v", nsfwBooks, nsfwTotal, err)
	}

	// Empty library allowlist is strictly fail-closed.
	emptyCtx := WithUserScope(ctx, UserScope{UserID: "u1"})
	emptyBooks, emptyTotal, err := store.OnDeckBooks(emptyCtx, OnDeckQuery{Size: 20})
	if err != nil || emptyTotal != 0 || len(emptyBooks) != 0 {
		t.Fatalf("empty allowlist OnDeckBooks = %d/%d err=%v", len(emptyBooks), emptyTotal, err)
	}

	// Out-of-range page preserves exact total.
	oor, oorTotal, err := store.OnDeckBooks(uCtx, OnDeckQuery{Page: 5, Size: 20})
	if err != nil || len(oor) != 0 || oorTotal != 4 {
		t.Fatalf("out-of-range OnDeckBooks = %d/%d err=%v, want 0/4", len(oor), oorTotal, err)
	}

	// Unpaged cap preserves exact total while truncating returned slice.
	restore := SetUnpagedLimitsForTest(2, 2)
	defer restore()
	capped, cappedTotal, err := store.OnDeckBooks(uCtx, OnDeckQuery{Unpaged: true})
	if err != nil || cappedTotal != 4 || len(capped) != 2 {
		t.Fatalf("capped unpaged OnDeckBooks = %d/%d err=%v, want 2/4", len(capped), cappedTotal, err)
	}
}

func TestAPIKeyAtomicUserEnabledAndUniqueComment(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "apikey-atomic.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if _, err := store.ClaimAdmin(ctx, "owner", "AdminPass123!"); err != nil {
		t.Fatal(err)
	}
	alice, err := store.CreateUser(ctx, CreateUserInput{Username: "alice", Password: "AlicePass123!", AllLibraries: true})
	if err != nil {
		t.Fatal(err)
	}
	bob, err := store.CreateUser(ctx, CreateUserInput{Username: "bob", Password: "BobPass123!", AllLibraries: true})
	if err != nil {
		t.Fatal(err)
	}

	// CreateUniqueNamedAPIKeyForUserIfSession rejects duplicate comment (case-insensitive) for same user,
	// while allowing another user to use the same comment.
	raw1, info1, err := store.CreateUniqueNamedAPIKeyForUserIfSession(ctx, alice.ID, "", "KMReader iPad")
	if err != nil || raw1 == "" || info1.Name != "KMReader iPad" {
		t.Fatalf("create unique key 1 = (%q, %+v, %v)", raw1, info1, err)
	}
	if _, _, err := store.CreateUniqueNamedAPIKeyForUserIfSession(ctx, alice.ID, "", "kmreader ipad"); !errors.Is(err, ErrDuplicateAPIKeyName) {
		t.Fatalf("expected ErrDuplicateAPIKeyName for case-insensitive duplicate, got %v", err)
	}
	if _, _, err := store.CreateUniqueNamedAPIKeyForUserIfSession(ctx, bob.ID, "", "KMReader iPad"); err != nil {
		t.Fatalf("different user should be allowed same comment: %v", err)
	}

	// Revoked session is rejected.
	sessTok, _, err := store.CreateSessionForUser(ctx, alice.ID, alice.Username, true, "KMReader/1.0")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteSession(ctx, sessTok); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CreateUniqueNamedAPIKeyForUserIfSession(ctx, alice.ID, sessTok, "KMReader Mac"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials for revoked session, got %v", err)
	}

	// Disabled user is rejected atomically in BOTH CreateAPIKeyForUserIfSession (rawSessionToken == "")
	// and CreateUniqueNamedAPIKeyForUserIfSession.
	disabled := false
	if _, err := store.UpdateUser(ctx, alice.ID, UpdateUserInput{Enabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CreateAPIKeyForUserIfSession(ctx, alice.ID, "", "Disabled Key"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("CreateAPIKeyForUserIfSession on disabled user err=%v, want ErrInvalidCredentials", err)
	}
	if _, _, err := store.CreateUniqueNamedAPIKeyForUserIfSession(ctx, alice.ID, "", "Disabled Unique Key"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("CreateUniqueNamedAPIKeyForUserIfSession on disabled user err=%v, want ErrInvalidCredentials", err)
	}
	// Nonexistent user is also rejected atomically.
	if _, _, err := store.CreateAPIKeyForUser(ctx, "no-such-user", "Ghost Key"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("CreateAPIKeyForUser on missing user err=%v, want ErrInvalidCredentials", err)
	}
}

func TestKMReaderCatalogSortAliasAndUnpagedCaps(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "sort-alias-cap.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := store.UpsertLibrary(ctx, Library{ID: "lib1", Name: "Lib 1", RootCID: "lib1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	// Notice book numbers vs modified timestamps intentionally disagree so falling back
	// to reverseBookNumberOrder on sort=lastModified,desc would be caught immediately.
	insertCatalogSeries(t, store, "lib1", "s1", "Series 1", []catalogBookTime{
		{created: "2024-01-01T00:00:00Z", modified: "2024-03-01T00:00:00Z"}, // book-a: #1, newest modified
		{created: "2024-03-01T00:00:00Z", modified: "2024-01-01T00:00:00Z"}, // book-b: #2, oldest modified
		{created: "2024-02-01T00:00:00Z", modified: "2024-02-01T00:00:00Z"}, // book-c: #3, middle modified
	})
	for i := 2; i <= 5; i++ {
		insertCatalogSeries(t, store, "lib1", fmt.Sprintf("s%d", i), fmt.Sprintf("Series %d", i), []catalogBookTime{
			{created: fmt.Sprintf("2023-01-0%dT00:00:00Z", i), modified: fmt.Sprintf("2023-02-0%dT00:00:00Z", i)},
		})
	}

	gotDesc, _, err := store.BooksPage(ctx, BookQuery{SeriesID: "s1", Sort: "lastModified,desc", Size: 10})
	if err != nil || len(gotDesc) != 3 {
		t.Fatalf("BooksPage(lastModified,desc) = %d, err=%v", len(gotDesc), err)
	}
	if ids := []string{gotDesc[0].ID, gotDesc[1].ID, gotDesc[2].ID}; !slices.Equal(ids, []string{"s1-book-a", "s1-book-c", "s1-book-b"}) {
		t.Fatalf("BooksPage(lastModified,desc) order = %v, want [s1-book-a s1-book-c s1-book-b]", ids)
	}

	gotAsc, _, err := store.BooksPage(ctx, BookQuery{SeriesID: "s1", Sort: "lastModified,asc", Size: 10})
	if err != nil || len(gotAsc) != 3 {
		t.Fatalf("BooksPage(lastModified,asc) = %d, err=%v", len(gotAsc), err)
	}
	if ids := []string{gotAsc[0].ID, gotAsc[1].ID, gotAsc[2].ID}; !slices.Equal(ids, []string{"s1-book-b", "s1-book-c", "s1-book-a"}) {
		t.Fatalf("BooksPage(lastModified,asc) order = %v, want [s1-book-b s1-book-c s1-book-a]", ids)
	}

	gotCreatedDesc, _, err := store.BooksPage(ctx, BookQuery{SeriesID: "s1", Sort: "created,desc", Size: 10})
	if err != nil || len(gotCreatedDesc) != 3 {
		t.Fatalf("BooksPage(created,desc) = %d, err=%v", len(gotCreatedDesc), err)
	}
	if ids := []string{gotCreatedDesc[0].ID, gotCreatedDesc[1].ID, gotCreatedDesc[2].ID}; !slices.Equal(ids, []string{"s1-book-b", "s1-book-c", "s1-book-a"}) {
		t.Fatalf("BooksPage(created,desc) order = %v, want [s1-book-b s1-book-c s1-book-a]", ids)
	}

	// Unpaged hard caps truncate content while preserving exact totalElements.
	restore := SetUnpagedLimitsForTest(3, 4)
	defer restore()

	seriesItems, seriesTotal, err := store.SeriesPage(ctx, SeriesQuery{Unpaged: true})
	if err != nil || seriesTotal != 5 || len(seriesItems) != 3 {
		t.Fatalf("capped unpaged SeriesPage = %d/%d err=%v, want 3/5", len(seriesItems), seriesTotal, err)
	}
	bookItems, bookTotal, err := store.BooksPage(ctx, BookQuery{Unpaged: true})
	if err != nil || bookTotal != 7 || len(bookItems) != 4 {
		t.Fatalf("capped unpaged BooksPage = %d/%d err=%v, want 4/7", len(bookItems), bookTotal, err)
	}
}
